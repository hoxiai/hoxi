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
