package runner

import (
	"errors"
	"path/filepath"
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
