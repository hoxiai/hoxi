package intake

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
