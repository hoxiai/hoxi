package intake

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestOnTasksChangedFiresOnMutationsOnly(t *testing.T) {
	tmp := t.TempDir()
	proj := filepath.Join(tmp, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}

	svc := NewService(filepath.Join(tmp, "intake.json"), nil, nil, nil)
	defer svc.Close()

	type notice struct {
		dir    string
		taskID string
	}
	var mu sync.Mutex
	var events []notice
	svc.SetOnTasksChanged(func(directory, taskID string) {
		mu.Lock()
		events = append(events, notice{dir: directory, taskID: taskID})
		mu.Unlock()
	})
	popAll := func() []notice {
		mu.Lock()
		defer mu.Unlock()
		out := append([]notice(nil), events...)
		events = nil
		return out
	}

	pub, err := svc.CreateLink(CreateLinkInput{Directory: proj, Label: "QA"})
	if err != nil {
		t.Fatal(err)
	}
	link, err := svc.AuthorizePortalToken(stringsTrimPrefix(pub.PortalPath, "/qa/"))
	if err != nil {
		t.Fatal(err)
	}
	if got := popAll(); len(got) != 0 {
		t.Fatalf("creating a link must not fire onTasksChanged, got %+v", got)
	}

	task, err := svc.SubmitPortalTask(link, SubmitTaskInput{
		Title:       "Broken export",
		Description: "CSV button does nothing",
	})
	if err != nil {
		t.Fatal(err)
	}
	if task.Revision != 1 {
		t.Fatalf("expected initial task revision = 1, got %d", task.Revision)
	}
	if got := popAll(); len(got) != 1 || got[0].taskID != task.ID || got[0].dir == "" {
		t.Fatalf("expected 1 submit notification for %s, got %+v", task.ID, got)
	}

	retestTask, err := svc.UpdateTaskStatus(UpdateTaskStatusInput{
		TaskID: task.ID,
		Status: StatusAwaitingRetest,
	})
	if err != nil {
		t.Fatal(err)
	}
	if retestTask.Revision != 2 {
		t.Fatalf("expected revision = 2 after status update, got %d", retestTask.Revision)
	}
	if got := popAll(); len(got) != 1 || got[0].taskID != task.ID {
		t.Fatalf("expected 1 status notification, got %+v", got)
	}

	reopenedTask, err := svc.SubmitPortalFeedback(link, PortalFeedbackInput{
		TaskID: task.ID,
		Action: "reopen",
		Text:   "Still empty on Safari",
	})
	if err != nil {
		t.Fatal(err)
	}
	if reopenedTask.Revision != 3 {
		t.Fatalf("expected revision = 3 after tester reopen, got %d", reopenedTask.Revision)
	}
	if got := popAll(); len(got) != 1 || got[0].taskID != task.ID {
		t.Fatalf("expected 1 reopen notification, got %+v", got)
	}

	// Progress-only session events must never spam desktop SSE notifications.
	svc.mu.Lock()
	cur := svc.tasks[task.ID]
	cur.SessionID = "ses_progress_only"
	svc.tasks[task.ID] = cur
	svc.indexTaskSessionLocked(task.ID, "", cur.SessionID)
	svc.mu.Unlock()

	svc.HandleSessionEvent(SessionEvent{SessionID: "ses_progress_only", Kind: SessionEventProgress})
	if got := popAll(); len(got) != 0 {
		t.Fatalf("progress-only session events must not trigger onTasksChanged, got %+v", got)
	}
}

func stringsTrimPrefix(s, prefix string) string {
	if len(s) >= len(prefix) && s[:len(prefix)] == prefix {
		return s[len(prefix):]
	}
	return s
}
