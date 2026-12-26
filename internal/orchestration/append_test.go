package orchestration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type appendTestSessions struct {
	*finalizingFakeSessions

	cmu          sync.Mutex
	parentBrief  string
	blockPrompts map[string]chan struct{}
	startedCh    map[string]chan struct{}
	seenPrompts  map[string]string
	rejectIsoDir string
}

func newAppendTestSessions(isolate bool) *appendTestSessions {
	return &appendTestSessions{
		finalizingFakeSessions: newFinalizingFakeSessions(isolate),
		blockPrompts:           make(map[string]chan struct{}),
		startedCh:              make(map[string]chan struct{}),
		seenPrompts:            make(map[string]string),
	}
}

func (a *appendTestSessions) ParentContextBrief(parentSessionID string) string {
	a.cmu.Lock()
	defer a.cmu.Unlock()
	if strings.TrimSpace(parentSessionID) == "" {
		return ""
	}
	return a.parentBrief
}

func (a *appendTestSessions) CanIsolatePlan(req PlanRequest) bool {
	if !a.fakeSessions.CanIsolate(req.Directory) {
		return false
	}
	a.cmu.Lock()
	reject := a.rejectIsoDir
	a.cmu.Unlock()
	if reject == "" {
		return true
	}
	for _, task := range req.Tasks {
		if strings.TrimSpace(task.Directory) == reject {
			return false
		}
	}
	return true
}

func (a *appendTestSessions) Run(ctx context.Context, sessionID, prompt string, req PlanRequest) (string, error) {
	a.cmu.Lock()
	a.seenPrompts[sessionID] = prompt
	var gate chan struct{}
	var started chan struct{}
	for key, ch := range a.blockPrompts {
		if strings.Contains(prompt, key) {
			gate = ch
			started = a.startedCh[key]
			break
		}
	}
	a.cmu.Unlock()
	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return a.finalizingFakeSessions.Run(ctx, sessionID, prompt, req)
}

func TestAppendTasksWhileRunningStartsImmediatelyAndHonorsDependencies(t *testing.T) {
	dir := t.TempDir()
	fake := newAppendTestSessions(true)
	fake.parentBrief = "Parent session: Refactor API\nFiles recently modified: api.go"
	gate1 := make(chan struct{})
	started1 := make(chan struct{}, 1)
	started2 := make(chan struct{}, 1)
	fake.blockPrompts["alpha-work"] = gate1
	fake.startedCh["alpha-work"] = started1
	fake.blockPrompts["beta-parallel"] = make(chan struct{})
	close(fake.blockPrompts["beta-parallel"])
	fake.startedCh["beta-parallel"] = started2

	svc := NewService(fake, WithStore(NewStore(filepath.Join(t.TempDir(), "plans"))))
	defer svc.Close(2 * time.Second)

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	plan, err := svc.Create(PlanRequest{
		Directory:       dir,
		ParentSessionID: "ses_parent",
		Title:           "Initial task",
		Concurrency:     1,
		AutoFinalize:    boolPtr(false),
		Tasks: []TaskSpec{
			{ID: "subtask-1", Title: "Alpha", Prompt: "run alpha-work"},
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	select {
	case <-started1:
	case <-time.After(3 * time.Second):
		t.Fatal("subtask-1 did not start")
	}

	// Dynamically append one parallel task (empty ID -> auto subtask-2) and one
	// dependent task (subtask-3 depends on subtask-1) via the HTTP endpoint,
	// bumping concurrency to 3 so subtask-2 runs IMMEDIATELY while subtask-1 is still blocked.
	body, _ := json.Marshal(AppendTasksRequest{
		Concurrency: 3,
		Tasks: []TaskSpec{
			{Title: "Beta", Prompt: "run beta-parallel"},
			{ID: "subtask-3", Title: "Gamma", Prompt: "run gamma-after-alpha", DependsOn: []string{"subtask-1"}},
		},
	})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/hoxi/orchestration/plans/"+plan.ID+"/tasks", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST append tasks = %d %s", rec.Code, rec.Body.String())
	}
	var updated Plan
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(updated.Tasks) != 3 || updated.Tasks[1].ID != "subtask-2" || updated.Concurrency != 3 {
		t.Fatalf("unexpected appended plan: tasks=%d secondID=%q concurrency=%d", len(updated.Tasks), updated.Tasks[1].ID, updated.Concurrency)
	}

	// subtask-2 must wake and start BEFORE gate1 is released!
	select {
	case <-started2:
	case <-time.After(3 * time.Second):
		t.Fatal("appended parallel subtask-2 did not wake immediately while subtask-1 was running")
	}

	// Release subtask-1 so subtask-3 runs and merges subtask-1's changes.
	close(gate1)

	settled := waitTerminal(t, svc, plan.ID)
	if settled.Status != StatusSucceeded {
		t.Fatalf("plan status = %s (%s), want succeeded", settled.Status, settled.Error)
	}
	if len(settled.Tasks) != 3 {
		t.Fatalf("expected 3 tasks, got %d", len(settled.Tasks))
	}
	for _, task := range settled.Tasks {
		if task.Status != StatusSucceeded {
			t.Fatalf("task %s status = %s (%s)", task.ID, task.Status, task.Error)
		}
	}
	if !settled.Tasks[2].PrerequisitesMerged {
		t.Fatal("expected subtask-3 to have merged prerequisite subtask-1")
	}

	// Verify ParentContextBrief was injected into subtask prompts.
	fake.cmu.Lock()
	defer fake.cmu.Unlock()
	if len(fake.seenPrompts) != 3 {
		t.Fatalf("expected 3 executed prompts, got %d", len(fake.seenPrompts))
	}
	for sid, prompt := range fake.seenPrompts {
		if !strings.Contains(prompt, "<parent_session_context>") || !strings.Contains(prompt, "Refactor API") {
			t.Fatalf("session %s prompt missing parent context brief: %q", sid, prompt)
		}
	}
}

func TestAppendTasksReopensFinalizePendingWithoutDoubleFinalize(t *testing.T) {
	dir := t.TempDir()
	fake := newAppendTestSessions(true)
	fake.setParentBusy(true)

	svc := NewService(fake, WithStore(NewStore(filepath.Join(t.TempDir(), "plans"))))
	defer svc.Close(2 * time.Second)

	plan, err := svc.Create(PlanRequest{
		Directory:       dir,
		ParentSessionID: "ses_parent",
		Title:           "Reopen before finalize",
		Concurrency:     2,
		Tasks: []TaskSpec{
			{ID: "subtask-1", Prompt: "first task"},
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Wait until subtask-1 finishes and plan enters FinalizePending while parent stays busy.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		p, _ := svc.Get(plan.ID)
		if p.Status == StatusSucceeded && p.FinalizeStatus == FinalizePending {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	beforeAppend, _ := svc.Get(plan.ID)
	if beforeAppend.FinalizeStatus != FinalizePending {
		t.Fatalf("expected FinalizePending before append, got status=%s finalize=%s", beforeAppend.Status, beforeAppend.FinalizeStatus)
	}

	// Append subtask-2 depending on subtask-1 while still in FinalizePending.
	reopened, err := svc.AppendTasks(plan.ID, AppendTasksRequest{
		Tasks: []TaskSpec{
			{ID: "subtask-2", Prompt: "second task", DependsOn: []string{"subtask-1"}},
		},
	})
	if err != nil {
		t.Fatalf("AppendTasks during FinalizePending: %v", err)
	}
	if reopened.Status != StatusRunning || reopened.FinalizeStatus != FinalizeNone {
		t.Fatalf("expected reopened running plan, got status=%s finalize=%s", reopened.Status, reopened.FinalizeStatus)
	}

	// Let parent finish its current turn so finalization can settle once subtask-2 completes.
	fake.setParentBusy(false)

	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		p, _ := svc.Get(plan.ID)
		if p.Status == StatusSucceeded && p.FinalizeStatus == FinalizeDispatched {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	final, _ := svc.Get(plan.ID)
	if final.Status != StatusSucceeded || final.FinalizeStatus != FinalizeDispatched {
		t.Fatalf("final plan = status:%s finalize:%s err:%s", final.Status, final.FinalizeStatus, final.FinalizeError)
	}
	if len(final.Tasks) != 2 || final.Tasks[1].Status != StatusSucceeded {
		t.Fatalf("expected subtask-2 to succeed, got %+v", final.Tasks)
	}

	fake.fmu.Lock()
	dispatches := len(fake.dispatches)
	fake.fmu.Unlock()
	if dispatches != 1 {
		t.Fatalf("expected exactly 1 unified parent finalize dispatch, got %d", dispatches)
	}
}

type dispatchBarrierSessions struct {
	*appendTestSessions
	started chan struct{}
	resume  chan struct{}
}

func (f *dispatchBarrierSessions) DispatchIfIdle(ctx context.Context, id, prompt string, req PlanRequest) (bool, error) {
	close(f.started)
	select {
	case <-f.resume:
		return f.appendTestSessions.DispatchIfIdle(ctx, id, prompt, req)
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func TestAppendTasksCannotReopenDuringParentDispatch(t *testing.T) {
	fake := &dispatchBarrierSessions{newAppendTestSessions(false), make(chan struct{}), make(chan struct{})}
	svc := NewService(fake)
	defer svc.Close(time.Second)
	plan, err := svc.Create(PlanRequest{Directory: t.TempDir(), ParentSessionID: "ses_parent", Tasks: []TaskSpec{{ID: "a", Prompt: "first"}}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-fake.started:
	case <-time.After(3 * time.Second):
		t.Fatal("wrap-up dispatch did not start")
	}
	if _, err := svc.AppendTasks(plan.ID, AppendTasksRequest{Tasks: []TaskSpec{{ID: "b", Prompt: "late"}}}); !errors.Is(err, ErrPlanStopping) {
		t.Fatalf("expected conflict while dispatch was in flight, got %v", err)
	}
	close(fake.resume)
	svc.WaitIdle()
	final, _ := svc.Get(plan.ID)
	if final.FinalizeStatus != FinalizeDispatched || len(fake.dispatchedList()) != 1 || len(final.Tasks) != 1 {
		t.Fatalf("unexpected final plan: %+v", final)
	}
}

func TestAppendTasksFailedSavePreservesConcurrentChanges(t *testing.T) {
	for _, action := range []string{"complete", "cancel"} {
		t.Run(action, func(t *testing.T) {
			dir := t.TempDir()
			// A file in place of a directory forces an atomic save failure after
			// the store lock is released, even when tests run as root.
			badDir := filepath.Join(dir, "not-a-directory")
			if err := os.WriteFile(badDir, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			store := NewStore(badDir)
			svc := NewService(newAppendTestSessions(true), WithStore(store))
			defer svc.Close(time.Second)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			const id = "plan_failed_append"
			run := &planRun{epoch: 1, cancel: cancel, plan: Plan{
				ID: id, Directory: dir, Epoch: 1, Status: StatusRunning, Concurrency: 1,
				Tasks: []TaskState{{ID: "a", Prompt: "original", Status: StatusRunning}},
			}}
			svc.plans[id] = run
			store.mu.Lock()
			appendDone := make(chan error, 1)
			go func() {
				_, err := svc.AppendTasks(id, AppendTasksRequest{Tasks: []TaskSpec{{ID: "b", Prompt: "new"}}})
				appendDone <- err
			}()
			deadline := time.Now().Add(3 * time.Second)
			for {
				svc.mu.Lock()
				saving := run.seq > 0
				svc.mu.Unlock()
				if saving {
					break
				}
				if time.Now().After(deadline) {
					store.mu.Unlock()
					t.Fatal("append never reached persistence")
				}
				time.Sleep(time.Millisecond)
			}
			if pending, _ := svc.Get(id); len(pending.Tasks) != 1 {
				t.Error("uncommitted task visible while save is blocked")
			}
			changed := make(chan struct{})
			go func() {
				defer close(changed)
				if action == "cancel" {
					_, _ = svc.Cancel(id)
				} else {
					svc.completeTask(id, 1, "a", "ses_a", "finished", nil)
				}
			}()
			store.mu.Unlock()
			if err := <-appendDone; err == nil || !strings.Contains(err.Error(), "persist") {
				t.Fatalf("expected failed append, got %v", err)
			}
			<-changed
			plan, _ := svc.Get(id)
			if len(plan.Tasks) != 1 || plan.Tasks[0].ID != "a" {
				t.Fatalf("failed append leaked into plan: %+v", plan)
			}
			if action == "cancel" && (plan.Status != StatusCancelled || ctx.Err() == nil) {
				t.Fatalf("lost cancellation: %+v", plan)
			}
			if action == "complete" && (plan.Tasks[0].Status != StatusSucceeded || plan.Tasks[0].Summary != "finished") {
				t.Fatalf("lost completion: %+v", plan)
			}
		})
	}
}

func TestAppendTasksValidationAndConflicts(t *testing.T) {
	dir := t.TempDir()
	nestedDir := filepath.Join(dir, "nested-repo")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}

	fake := newAppendTestSessions(true)
	fake.rejectIsoDir = "nested-repo"
	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	fake.blockPrompts["hold-open"] = gate
	fake.startedCh["hold-open"] = started

	svc := NewService(fake)
	defer func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
		svc.Close(2 * time.Second)
	}()

	plan, err := svc.Create(PlanRequest{
		Directory:    dir,
		Concurrency:  2,
		AutoFinalize: boolPtr(false),
		Tasks:        []TaskSpec{{ID: "t1", Prompt: "hold-open"}},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	<-started

	// Duplicate ID
	if _, err := svc.AppendTasks(plan.ID, AppendTasksRequest{
		Tasks: []TaskSpec{{ID: "t1", Prompt: "dup"}},
	}); err == nil || !strings.Contains(err.Error(), "duplicate task id") {
		t.Fatalf("expected duplicate task id error, got %v", err)
	}

	// Cycle across newly appended tasks
	if _, err := svc.AppendTasks(plan.ID, AppendTasksRequest{
		Tasks: []TaskSpec{
			{ID: "a", Prompt: "a", DependsOn: []string{"b"}},
			{ID: "b", Prompt: "b", DependsOn: []string{"a"}},
		},
	}); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected cycle error, got %v", err)
	}

	// Out-of-workspace path returns structured ScopeError
	outside := t.TempDir()
	_, err = svc.AppendTasks(plan.ID, AppendTasksRequest{
		Tasks: []TaskSpec{{ID: "bad-scope", Prompt: "outside", Directory: outside}},
	})
	var scopeErr *ScopeError
	if !errors.As(err, &scopeErr) {
		t.Fatalf("expected ScopeError for outside directory, got %v", err)
	}

	// Isolation-incompatible task returns ErrPlanIsolationIncompatible
	if _, err := svc.AppendTasks(plan.ID, AppendTasksRequest{
		Tasks: []TaskSpec{{ID: "nested", Prompt: "edit nested", Directory: "nested-repo"}},
	}); !errors.Is(err, ErrPlanIsolationIncompatible) {
		t.Fatalf("expected ErrPlanIsolationIncompatible, got %v", err)
	}

	// Settled plan rejects append with ErrPlanCannotAppend
	close(gate)
	waitTerminal(t, svc, plan.ID)
	if _, err := svc.AppendTasks(plan.ID, AppendTasksRequest{
		Tasks: []TaskSpec{{ID: "late", Prompt: "too late"}},
	}); !errors.Is(err, ErrPlanCannotAppend) {
		t.Fatalf("expected ErrPlanCannotAppend on settled plan, got %v", err)
	}
}
