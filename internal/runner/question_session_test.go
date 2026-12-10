package runner

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSessionQuestionsOwnershipPlanConsentGuardAndApprovalSeparation(t *testing.T) {
	t.Setenv("HOXI_HOME", filepath.Join(t.TempDir(), "hoxi-home"))
	dir := t.TempDir()
	svc := NewService(dir, nil, nil, "")
	svc.gate.waitLimit = 5 * time.Second

	infoA, _, err := svc.CreateConversation(t.Context(), CreateSessionRequest{
		Title:       "PM · Session A",
		Directory:   dir,
		SandboxMode: "local",
	}, dir)
	if err != nil {
		t.Fatal(err)
	}
	infoB, _, err := svc.CreateConversation(t.Context(), CreateSessionRequest{
		Title:       "PM · Session B",
		Directory:   dir,
		SandboxMode: "local",
	}, dir)
	if err != nil {
		t.Fatal(err)
	}
	recA, ok := svc.Store().Get(infoA.ID)
	if !ok {
		t.Fatal("missing session A")
	}
	recB, ok := svc.Store().Get(infoB.ID)
	if !ok {
		t.Fatal("missing session B")
	}

	eventsA, unsubA := svc.Subscribe(infoA.ID)
	defer unsubA()
	eventsB, unsubB := svc.Subscribe(infoB.ID)
	defer unsubB()

	// 1. Clarifying question on session A: HasPendingApproval is true, HasPendingToolApproval is false!
	askerA := svc.nativeQuestionAsker(recA, "msg_a_1", nil)
	resACh := make(chan struct {
		out string
		err error
	}, 1)
	go func() {
		out, _, qErr := askerA(t.Context(), "call_q_a", `{"questions":[{"header":"导出","question":"选择导出格式","options":[{"label":"CSV"},{"label":"Excel"}]}]}`)
		resACh <- struct {
			out string
			err error
		}{out: out, err: qErr}
	}()

	askedA := waitForEvent(t, eventsA, "question.asked")
	qIDA := firstString(askedA.Properties["id"])
	if qIDA == "" {
		t.Fatalf("missing question ID in event: %+v", askedA.Properties)
	}
	if !svc.HasPendingApproval(infoA.ID) {
		t.Fatal("expected HasPendingApproval=true while question is pending")
	}
	if svc.HasPendingToolApproval(infoA.ID) {
		t.Fatal("expected HasPendingToolApproval=false when only an interactive question is pending")
	}

	// Session B must NOT see session A's question and MUST be forbidden from replying/rejecting it.
	if listB := svc.ListSessionQuestions(t.Context(), infoB.ID); len(listB) != 0 {
		t.Fatalf("session B leaked session A's questions: %+v", listB)
	}
	if listA := svc.ListSessionQuestions(t.Context(), infoA.ID); len(listA) != 1 || firstString(listA[0]["id"]) != qIDA {
		t.Fatalf("session A expected 1 question %q, got %+v", qIDA, listA)
	}
	if err := svc.ReplySessionQuestion(t.Context(), infoB.ID, qIDA, [][]string{{"CSV"}}, "portal", false); !errors.Is(err, ErrQuestionForbidden) {
		t.Fatalf("cross-session reply = %v, want ErrQuestionForbidden", err)
	}
	if err := svc.RejectSessionQuestion(t.Context(), infoB.ID, qIDA, "portal", false); !errors.Is(err, ErrQuestionForbidden) {
		t.Fatalf("cross-session reject = %v, want ErrQuestionForbidden", err)
	}
	if err := svc.ReplySessionQuestion(t.Context(), infoA.ID, "que_rnr_missing", [][]string{{"CSV"}}, "portal", false); !errors.Is(err, ErrQuestionNotFound) {
		t.Fatalf("unknown question reply = %v, want ErrQuestionNotFound", err)
	}

	// Session A replies legitimately.
	if err := svc.ReplySessionQuestion(t.Context(), infoA.ID, qIDA, [][]string{{"CSV"}}, "portal", false); err != nil {
		t.Fatalf("session A reply failed: %v", err)
	}
	resA := <-resACh
	if resA.err != nil {
		t.Fatalf("askerA returned error: %v", resA.err)
	}
	if resA.out == "" {
		t.Fatal("expected formatted answer output")
	}
	if svc.HasPendingApproval(infoA.ID) {
		t.Fatal("expected HasPendingApproval=false after question replied")
	}

	// 2. plan_consent question on session B MUST be blocked when allowPlanConsent=false.
	askerB := svc.nativeQuestionAsker(recB, "msg_b_1", nil)
	resBCh := make(chan error, 1)
	go func() {
		_, _, qErr := askerB(t.Context(), "call_pc_b", `{"plan":{"title":"Migrate DB","steps":["Drop old table"]},"questions":[{"header":"Plan Consent","question":"Approve & Build?","options":[{"label":"Approve & Build"}]}]}`)
		resBCh <- qErr
	}()
	askedB := waitForEvent(t, eventsB, "question.asked")
	qIDB := firstString(askedB.Properties["id"])
	listB := svc.ListSessionQuestions(t.Context(), infoB.ID)
	if len(listB) != 1 || !IsPlanConsentQuestion(listB[0]) {
		t.Fatalf("expected plan_consent question on session B, got %+v", listB)
	}
	if err := svc.ReplySessionQuestion(t.Context(), infoB.ID, qIDB, [][]string{{"Approve & Build"}}, "portal", false); !errors.Is(err, ErrQuestionForbidden) {
		t.Fatalf("portal reply to plan_consent = %v, want ErrQuestionForbidden", err)
	}
	if err := svc.RejectSessionQuestion(t.Context(), infoB.ID, qIDB, "portal", false); !errors.Is(err, ErrQuestionForbidden) {
		t.Fatalf("portal reject of plan_consent = %v, want ErrQuestionForbidden", err)
	}
	// Owner with allowPlanConsent=true can reject/resolve it cleanly.
	if err := svc.RejectSessionQuestion(t.Context(), infoB.ID, qIDB, "desktop", true); err != nil {
		t.Fatalf("owner reject of plan_consent failed: %v", err)
	}
	if err := <-resBCh; err == nil {
		t.Fatal("expected rejected plan_consent to return error to caller")
	}

	// 3. Tool permission approval flips HasPendingToolApproval=true.
	permID := "per_rnr_test_1"
	svc.gate.mu.Lock()
	svc.gate.pending[permID] = &pendingApproval{sid: infoA.ID}
	svc.gate.mu.Unlock()
	if !svc.HasPendingToolApproval(infoA.ID) {
		t.Fatal("expected HasPendingToolApproval=true when tool permission is pending")
	}
	if svc.HasPendingToolApproval(infoB.ID) {
		t.Fatal("expected HasPendingToolApproval=false for unrelated session B")
	}
	svc.gate.mu.Lock()
	delete(svc.gate.pending, permID)
	svc.gate.mu.Unlock()
	if svc.HasPendingToolApproval(infoA.ID) {
		t.Fatal("expected HasPendingToolApproval=false after tool permission cleared")
	}
}

func TestQuestionReplyAndRejectAreMutuallyExclusiveOneShot(t *testing.T) {
	t.Setenv("HOXI_HOME", filepath.Join(t.TempDir(), "hoxi-home"))
	dir := t.TempDir()
	svc := NewService(dir, nil, nil, "")
	svc.gate.waitLimit = 5 * time.Second

	info, _, err := svc.CreateConversation(t.Context(), CreateSessionRequest{
		Title:       "OneShot",
		Directory:   dir,
		SandboxMode: "local",
	}, dir)
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := svc.Store().Get(info.ID)
	if !ok {
		t.Fatal("missing session")
	}
	events, unsub := svc.Subscribe(info.ID)
	defer unsub()

	// 1. Sequential: Reply followed immediately by Reject across 15 iterations
	// (including HTTP route + service method combinations) must NEVER allow both
	// to succeed; the second caller must always see ErrQuestionAlreadyAnswered / 409.
	for i := 0; i < 15; i++ {
		asker := svc.nativeQuestionAsker(rec, fmt.Sprintf("msg_seq_%d", i), nil)
		doneCh := make(chan struct{}, 1)
		go func(idx int) {
			_, _, _ = asker(t.Context(), fmt.Sprintf("call_seq_%d", idx), `{"questions":[{"header":"Q","question":"Pick?","options":[{"label":"Yes"}]}]}`)
			doneCh <- struct{}{}
		}(i)
		asked := waitForEvent(t, events, "question.asked")
		qid := firstString(asked.Properties["id"])

		if i%2 == 0 {
			if err := svc.ReplySessionQuestion(t.Context(), info.ID, qid, [][]string{{"Yes"}}, "desktop", true); err != nil {
				t.Fatalf("iter %d: first reply failed: %v", i, err)
			}
			// Immediately reject via both HTTP route and service method.
			rejRec := httptest.NewRecorder()
			svc.rejectRunnerQuestion(rejRec, httptest.NewRequest(http.MethodPost, "/api/hoxi/question/"+qid+"/reject", nil), qid)
			if rejRec.Code != http.StatusConflict {
				t.Fatalf("iter %d: immediate HTTP reject after reply got status %d (%s), want 409", i, rejRec.Code, rejRec.Body.String())
			}
			if err := svc.RejectSessionQuestion(t.Context(), info.ID, qid, "portal", true); !errors.Is(err, ErrQuestionAlreadyAnswered) {
				t.Fatalf("iter %d: immediate service reject after reply = %v, want ErrQuestionAlreadyAnswered", i, err)
			}
		} else {
			repRec := httptest.NewRecorder()
			repReq := httptest.NewRequest(http.MethodPost, "/api/hoxi/question/"+qid+"/reply", bytes.NewBufferString(`{"answers":[["Yes"]]}`))
			svc.replyRunnerQuestion(repRec, repReq, qid)
			if repRec.Code != http.StatusOK {
				t.Fatalf("iter %d: HTTP reply got status %d (%s), want 200", i, repRec.Code, repRec.Body.String())
			}
			if err := svc.RejectSessionQuestion(t.Context(), info.ID, qid, "portal", true); !errors.Is(err, ErrQuestionAlreadyAnswered) {
				t.Fatalf("iter %d: service reject after HTTP reply = %v, want ErrQuestionAlreadyAnswered", i, err)
			}
		}
		<-doneCh
		// After gateQuestion finishes and cleans up maps, a late reject still gets ErrQuestionAlreadyAnswered.
		if err := svc.RejectSessionQuestion(t.Context(), info.ID, qid, "portal", true); !errors.Is(err, ErrQuestionAlreadyAnswered) {
			t.Fatalf("iter %d: late reject after completion = %v, want ErrQuestionAlreadyAnswered", i, err)
		}
	}

	// 2. Concurrent race: Reply and Reject racing across goroutines over 20 rounds.
	for i := 0; i < 20; i++ {
		asker := svc.nativeQuestionAsker(rec, fmt.Sprintf("msg_race_%d", i), nil)
		doneCh := make(chan struct{}, 1)
		go func(idx int) {
			_, _, _ = asker(t.Context(), fmt.Sprintf("call_race_%d", idx), `{"questions":[{"header":"Q","question":"Race?","options":[{"label":"A"}]}]}`)
			doneCh <- struct{}{}
		}(i)
		asked := waitForEvent(t, events, "question.asked")
		qid := firstString(asked.Properties["id"])

		start := make(chan struct{})
		var wg sync.WaitGroup
		var replyErr, rejectErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			replyErr = svc.ReplySessionQuestion(t.Context(), info.ID, qid, [][]string{{"A"}}, "desktop", true)
		}()
		go func() {
			defer wg.Done()
			<-start
			rejectErr = svc.RejectSessionQuestion(t.Context(), info.ID, qid, "portal", true)
		}()
		close(start)
		wg.Wait()
		<-doneCh

		replyOK := replyErr == nil
		rejectOK := rejectErr == nil
		if replyOK == rejectOK {
			t.Fatalf("round %d: expected exactly one winner, got replyErr=%v rejectErr=%v", i, replyErr, rejectErr)
		}
		loserErr := rejectErr
		if rejectOK {
			loserErr = replyErr
		}
		if !errors.Is(loserErr, ErrQuestionAlreadyAnswered) {
			t.Fatalf("round %d: expected loser error ErrQuestionAlreadyAnswered, got %v", i, loserErr)
		}
	}
}
