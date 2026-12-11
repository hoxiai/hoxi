package intake

import (
	"bytes"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestIntakeTaskStaysRunningUntilSnapshotPersistedAndCloseDrains(t *testing.T) {
	tmp := t.TempDir()
	proj := filepath.Join(tmp, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(tmp, "intake.json")
	att := newFakeAttachments()
	sess := &fakeSessions{}
	svc := NewService(storePath, att, sess, nil)
	defer svc.Close()

	pub, err := svc.CreateLink(CreateLinkInput{Directory: proj, Label: "QA-Persist"})
	if err != nil {
		t.Fatal(err)
	}
	link, err := svc.AuthorizePortalToken(strings.TrimPrefix(pub.PortalPath, "/qa/"))
	if err != nil {
		t.Fatal(err)
	}
	task, err := svc.SubmitPortalTask(link, SubmitTaskInput{
		Title:       "落盘排空验证",
		Description: "检查 Close 排空写盘",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Gate the post-turn saveSnapshot (2nd write after ApproveAndRun's initial write).
	var writes atomic.Int32
	saveEntered := make(chan struct{})
	releaseSave := make(chan struct{})
	var enterOnce sync.Once
	svc.store.writeHook = func() error {
		if writes.Add(1) == 2 {
			enterOnce.Do(func() { close(saveEntered) })
			<-releaseSave
		}
		return nil
	}

	if _, err := svc.ApproveAndRun(t.Context(), ApproveTaskInput{TaskID: task.ID}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-saveEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for executeApprovedTurn saveSnapshot to start")
	}

	svc.mu.Lock()
	stillRunning := svc.running[task.ID] != nil
	svc.mu.Unlock()
	if !stillRunning {
		t.Fatal("running marker cleared before executeApprovedTurn saveSnapshot completed")
	}

	closeDone := make(chan struct{})
	go func() {
		svc.Close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
		t.Fatal("Close() returned while executeApprovedTurn saveSnapshot was still in flight")
	case <-time.After(40 * time.Millisecond):
	}

	close(releaseSave)
	select {
	case <-closeDone:
	case <-time.After(3 * time.Second):
		t.Fatal("Close() did not drain after saveSnapshot was released")
	}

	reloaded := NewService(storePath, att, sess, nil)
	defer reloaded.Close()
	items := reloaded.ListDesktopTasks(proj)
	if len(items) != 1 || items[0].Status != StatusSucceeded {
		t.Fatalf("expected persisted succeeded task after Close drain, got %+v", items)
	}
}

func TestIntakeCommentDuringCompletionSnapshotPersistsSucceededAcrossRestart(t *testing.T) {
	tmp := t.TempDir()
	proj := filepath.Join(tmp, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(tmp, "intake.json")
	att := newFakeAttachments()
	sess := &fakeSessions{}
	svc := NewService(storePath, att, sess, nil)
	defer svc.Close()

	pub, err := svc.CreateLink(CreateLinkInput{Directory: proj, Label: "QA-Race"})
	if err != nil {
		t.Fatal(err)
	}
	link, err := svc.AuthorizePortalToken(strings.TrimPrefix(pub.PortalPath, "/qa/"))
	if err != nil {
		t.Fatal(err)
	}
	task, err := svc.SubmitPortalTask(link, SubmitTaskInput{
		Title:       "并发评论与完成落盘",
		Description: "验证完成落盘期间收到评论不会导致重启后变成失败",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Pause only the 2nd saveSnapshot (executeApprovedTurn's completion write),
	// letting the 3rd saveSnapshot (concurrent tester comment) overtake it with a
	// higher sequence number before the 2nd write is released.
	var writes atomic.Int32
	completionSaveEntered := make(chan struct{})
	releaseCompletionSave := make(chan struct{})
	var enterOnce sync.Once
	svc.store.writeHook = func() error {
		if writes.Add(1) == 2 {
			enterOnce.Do(func() { close(completionSaveEntered) })
			<-releaseCompletionSave
		}
		return nil
	}

	if _, err := svc.ApproveAndRun(t.Context(), ApproveTaskInput{TaskID: task.ID}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-completionSaveEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for executeApprovedTurn saveSnapshot to enter")
	}

	// Submit a tester comment while executeApprovedTurn's snapshot write is paused.
	feedback, err := svc.SubmitPortalFeedback(link, PortalFeedbackInput{
		TaskID: task.ID,
		Action: "comment",
		Text:   "补充复测说明",
	})
	if err != nil {
		t.Fatalf("SubmitPortalFeedback comment failed: %v", err)
	}
	if feedback.Status != StatusSucceeded {
		t.Fatalf("expected comment to observe committed succeeded status, got %q", feedback.Status)
	}

	close(releaseCompletionSave)
	svc.Close()

	// Verify both in-memory state and fresh restart recovery retain succeeded + comment.
	memItems := svc.ListDesktopTasks(proj)
	if len(memItems) != 1 || memItems[0].Status != StatusSucceeded || len(memItems[0].Comments) != 2 {
		t.Fatalf("unexpected in-memory state before restart: %+v", memItems)
	}

	reloaded := NewService(storePath, att, sess, nil)
	defer reloaded.Close()
	items := reloaded.ListDesktopTasks(proj)
	if len(items) != 1 {
		t.Fatalf("expected 1 task after restart, got %+v", items)
	}
	if items[0].Status != StatusSucceeded {
		t.Fatalf("expected succeeded task after restart (not failed), got status=%q error=%q", items[0].Status, items[0].Error)
	}
	if len(items[0].Comments) != 2 || items[0].Comments[1].Text != "补充复测说明" {
		t.Fatalf("expected comment to survive restart alongside succeeded status, got %+v", items[0].Comments)
	}
}

func TestIntakeCompletionSnapshotFailureRetriesAndSurfacesPersistentError(t *testing.T) {
	t.Run("transient_single_failure_recovers_succeeded", func(t *testing.T) {
		tmp := t.TempDir()
		proj := filepath.Join(tmp, "proj")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		storePath := filepath.Join(tmp, "intake.json")
		att := newFakeAttachments()
		sess := &fakeSessions{}
		svc := NewService(storePath, att, sess, nil)
		defer svc.Close()

		pub, err := svc.CreateLink(CreateLinkInput{Directory: proj, Label: "QA-Transient"})
		if err != nil {
			t.Fatal(err)
		}
		link, err := svc.AuthorizePortalToken(strings.TrimPrefix(pub.PortalPath, "/qa/"))
		if err != nil {
			t.Fatal(err)
		}
		task, err := svc.SubmitPortalTask(link, SubmitTaskInput{
			Title:       "单次落盘失败自动重试",
			Description: "验证单次完成快照写入失败后能重试成功并在重启后保持 succeeded",
		})
		if err != nil {
			t.Fatal(err)
		}

		// Fail only the first completion snapshot attempt (2nd write overall).
		var writes atomic.Int32
		failedOnce := make(chan struct{})
		var failOnce sync.Once
		svc.store.writeHook = func() error {
			if writes.Add(1) == 2 {
				failOnce.Do(func() { close(failedOnce) })
				return errors.New("transient rename lock")
			}
			return nil
		}

		if _, err := svc.ApproveAndRun(t.Context(), ApproveTaskInput{TaskID: task.ID}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-failedOnce:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for first completion snapshot attempt")
		}
		svc.Close()

		mem := svc.ListDesktopTasks(proj)
		if len(mem) != 1 || mem[0].Status != StatusSucceeded {
			t.Fatalf("expected succeeded after transient retry, got %+v", mem)
		}
		reloaded := NewService(storePath, att, sess, nil)
		defer reloaded.Close()
		disk := reloaded.ListDesktopTasks(proj)
		if len(disk) != 1 || disk[0].Status != StatusSucceeded {
			t.Fatalf("expected succeeded after restart, got %+v", disk)
		}
	})

	t.Run("persistent_failure_does_not_confirm_succeeded", func(t *testing.T) {
		tmp := t.TempDir()
		proj := filepath.Join(tmp, "proj")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		storePath := filepath.Join(tmp, "intake.json")
		att := newFakeAttachments()
		sess := &fakeSessions{}
		svc := NewService(storePath, att, sess, nil)
		defer svc.Close()

		pub, err := svc.CreateLink(CreateLinkInput{Directory: proj, Label: "QA-PersistFail"})
		if err != nil {
			t.Fatal(err)
		}
		link, err := svc.AuthorizePortalToken(strings.TrimPrefix(pub.PortalPath, "/qa/"))
		if err != nil {
			t.Fatal(err)
		}
		task, err := svc.SubmitPortalTask(link, SubmitTaskInput{
			Title:       "持续落盘失败不误报成功",
			Description: "验证持续写盘失败时内存显式报错而不确认 succeeded",
		})
		if err != nil {
			t.Fatal(err)
		}

		var writes atomic.Int32
		failedOnce := make(chan struct{})
		var failOnce sync.Once
		svc.store.writeHook = func() error {
			if writes.Add(1) >= 2 {
				failOnce.Do(func() { close(failedOnce) })
				return errors.New("read-only filesystem")
			}
			return nil
		}

		if _, err := svc.ApproveAndRun(t.Context(), ApproveTaskInput{TaskID: task.ID}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-failedOnce:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for completion snapshot write failure")
		}
		svc.Close()

		mem := svc.ListDesktopTasks(proj)
		if len(mem) != 1 || mem[0].Status != StatusFailed || !strings.Contains(mem[0].Error, "failed to persist task completion") {
			t.Fatalf("expected explicit failed persistence error in memory instead of unpersisted succeeded, got %+v", mem)
		}
		reloaded := NewService(storePath, att, sess, nil)
		defer reloaded.Close()
		disk := reloaded.ListDesktopTasks(proj)
		if len(disk) != 1 || disk[0].Status != StatusFailed {
			t.Fatalf("expected failed after restart on persistent write failure, got %+v", disk)
		}
	})

	t.Run("concurrent_comment_persists_succeeded_even_when_higher_retry_fails", func(t *testing.T) {
		tmp := t.TempDir()
		proj := filepath.Join(tmp, "proj")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		storePath := filepath.Join(tmp, "intake.json")
		att := newFakeAttachments()
		sess := &fakeSessions{}
		svc := NewService(storePath, att, sess, nil)
		defer svc.Close()

		pub, err := svc.CreateLink(CreateLinkInput{Directory: proj, Label: "QA-LowerSeqSucceeded"})
		if err != nil {
			t.Fatal(err)
		}
		link, err := svc.AuthorizePortalToken(strings.TrimPrefix(pub.PortalPath, "/qa/"))
		if err != nil {
			t.Fatal(err)
		}
		task, err := svc.SubmitPortalTask(link, SubmitTaskInput{
			Title:       "低序号并发评论已落盘终态",
			Description: "验证重试序号更高且失败时，不把已落盘的 succeeded 误报为 failed",
		})
		if err != nil {
			t.Fatal(err)
		}

		// Sequence:
		//   write 1: ApproveAndRun (succeeds)
		//   write 2: initial completion attempt (seq N) fails; test immediately starts a
		//            concurrent comment (seq N+1) whose write pauses until retry 1 enters
		//   write 3: comment's saveSnapshot (seq N+1) pauses until retry 1 (seq N+2) enters,
		//            then persists StatusSucceeded to disk
		//   write 4+: retry 1 (seq N+2) releases write 3, waits for write 3 to finish persisting,
		//             and then returns an I/O error
		var writes atomic.Int32
		initialFailed := make(chan struct{})
		commentEntered := make(chan struct{})
		releaseComment := make(chan struct{})
		commentDone := make(chan struct{})
		var initOnce, commentOnce, releaseOnce sync.Once
		svc.store.writeHook = func() error {
			n := writes.Add(1)
			switch n {
			case 1:
				return nil
			case 2:
				initOnce.Do(func() { close(initialFailed) })
				// Hold briefly until the concurrent comment grabs seq N+1 and enters writeHook
				// so retry 1 will definitely mint seq N+2 > commentSeq.
				<-commentEntered
				return errors.New("initial completion write failed")
			case 3:
				commentOnce.Do(func() { close(commentEntered) })
				<-releaseComment
				return nil
			default:
				releaseOnce.Do(func() { close(releaseComment) })
				<-commentDone
				return errors.New("retry completion write failed")
			}
		}

		if _, err := svc.ApproveAndRun(t.Context(), ApproveTaskInput{TaskID: task.ID}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-initialFailed:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for initial completion write attempt")
		}

		commentErrCh := make(chan error, 1)
		go func() {
			_, err := svc.SubmitPortalFeedback(link, PortalFeedbackInput{
				TaskID: task.ID,
				Action: "comment",
				Text:   "并发评论已携带成功终态",
			})
			close(commentDone)
			commentErrCh <- err
		}()
		select {
		case err := <-commentErrCh:
			if err != nil {
				t.Fatalf("concurrent comment failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for concurrent comment to persist")
		}

		svc.Close()

		mem := svc.ListDesktopTasks(proj)
		if len(mem) != 1 || mem[0].Status != StatusSucceeded {
			t.Fatalf("expected in-memory succeeded when comment snapshot already persisted terminal state, got %+v", mem)
		}
		reloaded := NewService(storePath, att, sess, nil)
		defer reloaded.Close()
		disk := reloaded.ListDesktopTasks(proj)
		if len(disk) != 1 || disk[0].Status != StatusSucceeded {
			t.Fatalf("expected disk succeeded after restart, got %+v", disk)
		}
	})
}

func TestIntakeFinalizingBlocksSessionEventAndStatusMutations(t *testing.T) {
	tmp := t.TempDir()
	proj := filepath.Join(tmp, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(tmp, "intake.json")
	att := newFakeAttachments()
	sess := &fakeSessions{}
	svc := NewService(storePath, att, sess, nil)
	defer svc.Close()

	pub, err := svc.CreateLink(CreateLinkInput{Directory: proj, Label: "QA-Finalizing"})
	if err != nil {
		t.Fatal(err)
	}
	link, err := svc.AuthorizePortalToken(strings.TrimPrefix(pub.PortalPath, "/qa/"))
	if err != nil {
		t.Fatal(err)
	}
	task, err := svc.SubmitPortalTask(link, SubmitTaskInput{
		Title:       "终态落盘期间防护",
		Description: "验证 finalizing 期间忽略 SessionEventBusy 且拒绝状态改写",
	})
	if err != nil {
		t.Fatal(err)
	}

	var writes atomic.Int32
	saveEntered := make(chan struct{})
	releaseSave := make(chan struct{})
	var enterOnce sync.Once
	svc.store.writeHook = func() error {
		if writes.Add(1) == 2 {
			enterOnce.Do(func() { close(saveEntered) })
			<-releaseSave
		}
		return nil
	}

	approved, err := svc.ApproveAndRun(t.Context(), ApproveTaskInput{TaskID: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-saveEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for finalizing saveSnapshot")
	}

	// SessionEventBusy during finalizing must not overwrite StatusSucceeded back to running.
	svc.HandleSessionEvent(SessionEvent{SessionID: approved.SessionID, Kind: SessionEventBusy})
	if _, err := svc.UpdateTaskStatus(UpdateTaskStatusInput{TaskID: task.ID, Status: "resolved"}); !errors.Is(err, ErrTaskBusy) {
		t.Fatalf("expected ErrTaskBusy from UpdateTaskStatus during finalizing, got %v", err)
	}
	if _, err := svc.SubmitPortalFeedback(link, PortalFeedbackInput{TaskID: task.ID, Action: "pass"}); !errors.Is(err, ErrTaskBusy) {
		t.Fatalf("expected ErrTaskBusy from status-changing SubmitPortalFeedback during finalizing, got %v", err)
	}

	close(releaseSave)
	svc.Close()

	reloaded := NewService(storePath, att, sess, nil)
	defer reloaded.Close()
	items := reloaded.ListDesktopTasks(proj)
	if len(items) != 1 || items[0].Status != StatusSucceeded {
		t.Fatalf("expected persisted StatusSucceeded after finalizing guards, got %+v", items)
	}
}

func TestIntakeUTF8LabelTruncationAndUploadBodyLimit(t *testing.T) {
	tmp := t.TempDir()
	proj := filepath.Join(tmp, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	att := newFakeAttachments()
	svc := NewService(filepath.Join(tmp, "intake.json"), att, nil, nil)
	defer svc.Close()

	longCJK := strings.Repeat("测", 80)
	pub, err := svc.CreateLink(CreateLinkInput{Directory: proj, Label: longCJK})
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(pub.Label) || utf8.RuneCountInString(pub.Label) != 64 {
		t.Fatalf("CreateLink truncated CJK label badly: valid=%v runes=%d label=%q", utf8.ValidString(pub.Label), utf8.RuneCountInString(pub.Label), pub.Label)
	}
	updated, err := svc.UpdateLink(UpdateLinkInput{ID: pub.ID, Label: &longCJK})
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(updated.Label) || utf8.RuneCountInString(updated.Label) != 64 {
		t.Fatalf("UpdateLink truncated CJK label badly: valid=%v runes=%d", utf8.ValidString(updated.Label), utf8.RuneCountInString(updated.Label))
	}

	// Build a multipart body exceeding MaxBytesReader (maxBytes + 2 MiB).
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "oversize.bin")
	if err != nil {
		t.Fatal(err)
	}
	chunk := bytes.Repeat([]byte("A"), 1<<20)
	for i := 0; i < 18; i++ {
		if _, err := fw.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	_ = mw.Close()

	tok := strings.TrimPrefix(pub.PortalPath, "/qa/")
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/hoxi/intake/portal/attachments?token="+tok, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 on oversized portal upload, got %d (%s)", rec.Code, rec.Body.String())
	}
}
