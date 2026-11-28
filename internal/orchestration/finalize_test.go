package orchestration

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type dispatchedFinalize struct {
	sessionID string
	prompt    string
	req       PlanRequest
}

type finalizingFakeSessions struct {
	*fakeSessions

	fmu              sync.Mutex
	parentBusy       bool
	parentIdleCh     chan struct{}
	parentMissing    bool
	busyDispatchOnce int
	dispatchErr      error
	dispatches       []dispatchedFinalize
	notifications    []Plan
	cleanedWorktrees [][]string
	failPromptSubstr string
	failRemaining    int
}

func newFinalizingFakeSessions(isolate bool) *finalizingFakeSessions {
	return &finalizingFakeSessions{
		fakeSessions: newFakeSessions(isolate),
	}
}

func (f *finalizingFakeSessions) Run(ctx context.Context, sessionID, prompt string, req PlanRequest) (string, error) {
	f.fmu.Lock()
	shouldFail := f.failRemaining > 0 && f.failPromptSubstr != "" && strings.Contains(prompt, f.failPromptSubstr)
	if shouldFail {
		f.failRemaining--
	}
	f.fmu.Unlock()
	if shouldFail {
		return "", errors.New("subtask boom")
	}
	return f.fakeSessions.Run(ctx, sessionID, prompt, req)
}

func (f *finalizingFakeSessions) setParentBusy(busy bool) {
	f.fmu.Lock()
	defer f.fmu.Unlock()
	if busy {
		if !f.parentBusy {
			f.parentBusy = true
			f.parentIdleCh = make(chan struct{})
		}
		return
	}
	if f.parentBusy {
		f.parentBusy = false
		if f.parentIdleCh != nil {
			close(f.parentIdleCh)
			f.parentIdleCh = nil
		}
	}
}

func (f *finalizingFakeSessions) WaitIdle(ctx context.Context, _ string) error {
	for {
		f.fmu.Lock()
		missing := f.parentMissing
		busy := f.parentBusy
		ch := f.parentIdleCh
		f.fmu.Unlock()
		if missing {
			return ErrParentSessionNotFound
		}
		if !busy || ch == nil {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (f *finalizingFakeSessions) IsBusy(string) bool {
	f.fmu.Lock()
	defer f.fmu.Unlock()
	return f.parentBusy
}

func (f *finalizingFakeSessions) DispatchIfIdle(_ context.Context, sessionID, prompt string, req PlanRequest) (bool, error) {
	f.fmu.Lock()
	defer f.fmu.Unlock()
	if f.parentMissing {
		return false, ErrParentSessionNotFound
	}
	if f.parentBusy {
		return false, nil
	}
	if f.busyDispatchOnce > 0 {
		f.busyDispatchOnce--
		return false, nil
	}
	if f.dispatchErr != nil {
		return false, f.dispatchErr
	}
	f.dispatches = append(f.dispatches, dispatchedFinalize{
		sessionID: sessionID,
		prompt:    prompt,
		req:       req,
	})
	return true, nil
}

func (f *finalizingFakeSessions) NotifyPlanUpdated(plan Plan) {
	f.fmu.Lock()
	f.notifications = append(f.notifications, plan)
	f.fmu.Unlock()
}

func (f *finalizingFakeSessions) CleanupWorktrees(sessionIDs []string) error {
	f.fmu.Lock()
	f.cleanedWorktrees = append(f.cleanedWorktrees, append([]string(nil), sessionIDs...))
	f.fmu.Unlock()
	return nil
}

func (f *finalizingFakeSessions) cleanedList() [][]string {
	f.fmu.Lock()
	defer f.fmu.Unlock()
	out := make([][]string, len(f.cleanedWorktrees))
	for i, batch := range f.cleanedWorktrees {
		out[i] = append([]string(nil), batch...)
	}
	return out
}

func (f *finalizingFakeSessions) dispatchedList() []dispatchedFinalize {
	f.fmu.Lock()
	defer f.fmu.Unlock()
	return append([]dispatchedFinalize(nil), f.dispatches...)
}

func waitSettled(t *testing.T, svc *Service, id string) Plan {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if plan, ok := svc.Get(id); ok && terminal(plan.Status) && plan.FinalizeStatus != FinalizePending {
			return plan
		}
		time.Sleep(10 * time.Millisecond)
	}
	plan, _ := svc.Get(id)
	t.Fatalf("plan did not settle: %#v", plan)
	return plan
}

func TestAutoFinalizeMergesLeavesAndDispatchesWrapUp(t *testing.T) {
	fake := newFinalizingFakeSessions(true)
	svc := NewService(fake)

	plan, err := svc.Create(PlanRequest{
		Directory:       t.TempDir(),
		ParentSessionID: "ses_parent_main",
		Title:           "Ship feature",
		Concurrency:     2,
		Tasks: []TaskSpec{
			{ID: "backend", Title: "Add API", Prompt: "add backend"},
			{ID: "frontend", Title: "Add UI", Prompt: "add frontend", DependsOn: []string{"backend"}},
			{ID: "docs", Title: "Update docs", Prompt: "update docs"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.AutoFinalize || !plan.AutoMerge {
		t.Fatalf("expected AutoFinalize=true and AutoMerge=true by default when ParentSessionID is set: %#v", plan)
	}

	settled := waitSettled(t, svc, plan.ID)
	if settled.Status != StatusSucceeded {
		t.Fatalf("status = %s, want succeeded", settled.Status)
	}
	if settled.MergedAt == 0 {
		t.Fatalf("expected MergedAt to be set after auto-merge, got %#v", settled)
	}
	if settled.FinalizeStatus != FinalizeDispatched || settled.FinalizedEpoch != 1 || settled.FinalizedAt == 0 {
		t.Fatalf("unexpected finalization metadata: %#v", settled)
	}

	fake.fakeSessions.mu.Lock()
	mergedSources := append([]string(nil), fake.fakeSessions.merges["ses_parent_main"]...)
	fake.fakeSessions.mu.Unlock()
	feID := taskByID(settled, "frontend").SessionID
	docsID := taskByID(settled, "docs").SessionID
	if len(mergedSources) != 2 || mergedSources[0] != feID || mergedSources[1] != docsID {
		t.Fatalf("auto-merged leaf sources = %v, want [%s %s]", mergedSources, feID, docsID)
	}

	dispatches := fake.dispatchedList()
	if len(dispatches) != 1 {
		t.Fatalf("expected 1 parent wrap-up dispatch, got %d", len(dispatches))
	}
	if dispatches[0].sessionID != "ses_parent_main" {
		t.Fatalf("dispatched to %q, want ses_parent_main", dispatches[0].sessionID)
	}
	if !strings.Contains(dispatches[0].prompt, "were merged") ||
		!strings.Contains(dispatches[0].prompt, "worktrees with uncommitted changes are kept") ||
		!strings.Contains(dispatches[0].prompt, "backend") ||
		!strings.Contains(dispatches[0].prompt, "frontend") ||
		!strings.Contains(dispatches[0].prompt, "docs") {
		t.Fatalf("wrap-up prompt missing expected merge/task context:\n%s", dispatches[0].prompt)
	}

	// Subsequent manual Merge must be idempotent and not call Merge or cleanup again.
	mergedAgain, err := svc.Merge(plan.ID, "")
	if err != nil || mergedAgain.MergedAt != settled.MergedAt {
		t.Fatalf("idempotent Merge = %#v, err=%v", mergedAgain, err)
	}
	cleaned := fake.cleanedList()
	beID := taskByID(settled, "backend").SessionID
	if len(cleaned) != 1 || len(cleaned[0]) != 3 || cleaned[0][0] != beID || cleaned[0][1] != feID || cleaned[0][2] != docsID {
		t.Fatalf("post-merge worktree cleanup = %v, want [[%s %s %s]]", cleaned, beID, feID, docsID)
	}
	fake.fmu.Lock()
	notified := len(fake.notifications)
	fake.fmu.Unlock()
	if notified == 0 {
		t.Fatal("expected PlanObserver notifications")
	}
}

func TestAutoFinalizeMergeConflictHandsOffToParentSession(t *testing.T) {
	fake := newFinalizingFakeSessions(true)
	fake.fakeSessions.mergeErr = errors.New("merge conflict: shared.go")
	svc := NewService(fake)

	plan, err := svc.Create(PlanRequest{
		Directory:       t.TempDir(),
		ParentSessionID: "ses_parent_conflict",
		Title:           "Parallel refactor",
		Tasks: []TaskSpec{
			{ID: "a", Prompt: "refactor a"},
			{ID: "b", Prompt: "refactor b"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	settled := waitSettled(t, svc, plan.ID)
	if settled.Status != StatusSucceeded {
		t.Fatalf("status = %s, want succeeded", settled.Status)
	}
	if settled.MergedAt != 0 {
		t.Fatalf("MergedAt must remain 0 on merge conflict, got %d", settled.MergedAt)
	}
	if !strings.Contains(settled.MergeError, "merge conflict: shared.go") {
		t.Fatalf("MergeError = %q, want conflict message", settled.MergeError)
	}
	if settled.FinalizeStatus != FinalizeDispatched {
		t.Fatalf("FinalizeStatus = %q, want dispatched", settled.FinalizeStatus)
	}
	dispatches := fake.dispatchedList()
	if len(dispatches) != 1 {
		t.Fatalf("expected 1 conflict-resolution dispatch, got %d", len(dispatches))
	}
	prompt := dispatches[0].prompt
	if !strings.Contains(prompt, "<convoy_merge_conflict>") ||
		!strings.Contains(prompt, "merge conflict: shared.go") ||
		!strings.Contains(prompt, ".hoxi/worktrees/") {
		t.Fatalf("expected conflict-resolution prompt, got:\n%s", prompt)
	}
	if cleaned := fake.cleanedList(); len(cleaned) != 0 {
		t.Fatalf("merge conflict must preserve subtask worktrees, got cleanup calls: %v", cleaned)
	}
}

func TestAutoFinalizeFailedPlanSkipsMergeAndRetriesFinalizeAgain(t *testing.T) {
	fake := newFinalizingFakeSessions(true)
	fake.failPromptSubstr = "flaky step"
	fake.failRemaining = 1
	svc := NewService(fake)

	plan, err := svc.Create(PlanRequest{
		Directory:       t.TempDir(),
		ParentSessionID: "ses_parent_retry",
		Title:           "Retry convoy",
		Tasks: []TaskSpec{
			{ID: "flaky", Prompt: "flaky step"},
			{ID: "next", Prompt: "next step", DependsOn: []string{"flaky"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	failed := waitSettled(t, svc, plan.ID)
	if failed.Status != StatusFailed || failed.FinalizeStatus != FinalizeDispatched || failed.FinalizedEpoch != 1 {
		t.Fatalf("unexpected failed plan state: %#v", failed)
	}
	if failed.MergedAt != 0 {
		t.Fatalf("failed plan must NOT auto-merge: MergedAt=%d", failed.MergedAt)
	}
	fake.fakeSessions.mu.Lock()
	_, parentMerged := fake.fakeSessions.merges["ses_parent_retry"]
	fake.fakeSessions.mu.Unlock()
	if parentMerged {
		t.Fatal("failed plan must not call Merge on parent session")
	}
	if cleaned := fake.cleanedList(); len(cleaned) != 0 {
		t.Fatalf("failed plan must not clean up subtask worktrees, got %v", cleaned)
	}
	firstDispatches := fake.dispatchedList()
	if len(firstDispatches) != 1 || !strings.Contains(firstDispatches[0].prompt, "NOT auto-merged") || !strings.Contains(firstDispatches[0].prompt, "subtask boom") {
		t.Fatalf("unexpected failure wrap-up dispatch: %#v", firstDispatches)
	}

	// Retry should advance epoch and auto-merge + auto-finalize again on success.
	if _, err := svc.Retry(plan.ID); err != nil {
		t.Fatal(err)
	}
	succeeded := waitSettled(t, svc, plan.ID)
	if succeeded.Status != StatusSucceeded || succeeded.MergedAt == 0 || succeeded.FinalizeStatus != FinalizeDispatched || succeeded.FinalizedEpoch != 2 {
		t.Fatalf("unexpected retried plan state: %#v", succeeded)
	}
	if len(fake.dispatchedList()) != 2 {
		t.Fatalf("expected 2 total dispatches (failure + retried success), got %d", len(fake.dispatchedList()))
	}
	if cleaned := fake.cleanedList(); len(cleaned) != 1 || len(cleaned[0]) != 2 {
		t.Fatalf("expected 1 cleanup call with 2 succeeded tasks after retried merge, got %v", cleaned)
	}
}

func TestAutoFinalizeSkippedOnCancelOrOptOut(t *testing.T) {
	// 1. Explicit opt-out via AutoFinalize=false
	optOutFake := newFinalizingFakeSessions(true)
	optOutSvc := NewService(optOutFake)
	optOutPlan, err := optOutSvc.Create(PlanRequest{
		Directory:       t.TempDir(),
		ParentSessionID: "ses_parent_optout",
		AutoFinalize:    boolPtr(false),
		Tasks:           []TaskSpec{{ID: "a", Prompt: "work"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := waitSettled(t, optOutSvc, optOutPlan.ID)
	if done.Status != StatusSucceeded || done.MergedAt != 0 || done.FinalizeStatus != FinalizeNone {
		t.Fatalf("opt-out plan should not auto-merge or finalize: %#v", done)
	}
	if len(optOutFake.dispatchedList()) != 0 {
		t.Fatalf("opt-out plan dispatched unexpectedly: %#v", optOutFake.dispatchedList())
	}
	if cleaned := optOutFake.cleanedList(); len(cleaned) != 0 {
		t.Fatalf("unmerged opt-out plan must not clean up worktrees before manual merge: %v", cleaned)
	}
	// Manual Merge must also clean up merged subtask worktrees.
	if _, err := optOutSvc.Merge(optOutPlan.ID, ""); err != nil {
		t.Fatalf("manual Merge failed: %v", err)
	}
	if cleaned := optOutFake.cleanedList(); len(cleaned) != 1 || len(cleaned[0]) != 1 || cleaned[0][0] != taskByID(done, "a").SessionID {
		t.Fatalf("manual Merge cleanup = %v, want [[%s]]", cleaned, taskByID(done, "a").SessionID)
	}

	// 2. Cancelled plan must never wake up the parent session or clean up worktrees
	cancelFake := newFinalizingFakeSessions(true)
	unblock := cancelFake.blockAll()
	defer unblock()
	cancelSvc := NewService(cancelFake)
	cancelPlan, err := cancelSvc.Create(PlanRequest{
		Directory:       t.TempDir(),
		ParentSessionID: "ses_parent_cancel",
		Tasks:           []TaskSpec{{ID: "a", Prompt: "slow work"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cancelSvc.Cancel(cancelPlan.ID); err != nil {
		t.Fatal(err)
	}
	unblock()
	cancelled := waitSettled(t, cancelSvc, cancelPlan.ID)
	if cancelled.Status != StatusCancelled {
		t.Fatalf("status = %s, want cancelled", cancelled.Status)
	}
	time.Sleep(50 * time.Millisecond)
	if len(cancelFake.dispatchedList()) != 0 {
		t.Fatalf("cancelled plan must not dispatch parent wrap-up: %#v", cancelFake.dispatchedList())
	}
	if cleaned := cancelFake.cleanedList(); len(cleaned) != 0 {
		t.Fatalf("cancelled plan must not clean up worktrees: %v", cleaned)
	}
}

func TestAutoFinalizeWaitsForBusyParentAndRetriesBusyRace(t *testing.T) {
	fake := newFinalizingFakeSessions(true)
	fake.setParentBusy(true)
	fake.busyDispatchOnce = 1 // simulate parent becoming busy right at DispatchIfIdle
	svc := NewService(fake)

	plan, err := svc.Create(PlanRequest{
		Directory:       t.TempDir(),
		ParentSessionID: "ses_parent_busy",
		Tasks:           []TaskSpec{{ID: "a", Prompt: "alpha"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	term := waitTerminal(t, svc, plan.ID)
	if term.Status != StatusSucceeded || term.FinalizeStatus != FinalizePending {
		t.Fatalf("expected succeeded+pending while parent is busy, got %#v", term)
	}
	time.Sleep(50 * time.Millisecond)
	if len(fake.dispatchedList()) != 0 {
		t.Fatalf("must not dispatch while parent is busy: %#v", fake.dispatchedList())
	}
	if cur, _ := svc.Get(plan.ID); cur.MergedAt != 0 {
		t.Fatal("must not merge into parent workspace while parent is busy")
	}

	// Release parent busy state; finalizer should merge once, survive the busy
	// dispatch race without double-merging, and dispatch cleanly.
	fake.setParentBusy(false)
	settled := waitSettled(t, svc, plan.ID)
	if settled.FinalizeStatus != FinalizeDispatched || settled.MergedAt == 0 {
		t.Fatalf("expected settled dispatched+merged after parent idle, got %#v", settled)
	}
	if len(fake.dispatchedList()) != 1 {
		t.Fatalf("expected exactly 1 dispatch, got %d", len(fake.dispatchedList()))
	}
}

func TestAutoFinalizeForgetDeletedParentSession(t *testing.T) {
	fake := newFinalizingFakeSessions(true)
	fake.setParentBusy(true)
	svc := NewService(fake)

	plan, err := svc.Create(PlanRequest{
		Directory:       t.TempDir(),
		ParentSessionID: "ses_parent_deleted",
		Tasks:           []TaskSpec{{ID: "a", Prompt: "alpha"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitTerminal(t, svc, plan.ID)
	svc.ForgetParentSession("ses_parent_deleted")

	settled := waitSettled(t, svc, plan.ID)
	if settled.FinalizeStatus != FinalizeSkipped {
		t.Fatalf("expected FinalizeSkipped after parent deletion, got %#v", settled)
	}
	if len(fake.dispatchedList()) != 0 {
		t.Fatalf("deleted parent must not receive wrap-up dispatch")
	}
}

func TestAutoFinalizeGracefulRestartResumesPendingFinalization(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "plans"))
	fake1 := newFinalizingFakeSessions(true)
	fake1.setParentBusy(true)
	svc1 := NewService(fake1, WithStore(store))

	plan, err := svc1.Create(PlanRequest{
		Directory:       t.TempDir(),
		ParentSessionID: "ses_parent_restart",
		Tasks:           []TaskSpec{{ID: "a", Prompt: "alpha"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitTerminal(t, svc1, plan.ID)

	// Checkpoint while tasks are succeeded and finalization is still pending.
	svc1.PrepareForRestart()
	fake1.setParentBusy(false)

	// Boot a fresh service instance and resume pending finalization.
	fake2 := newFinalizingFakeSessions(true)
	svc2 := NewService(fake2, WithStore(store))
	restored, ok := svc2.Get(plan.ID)
	if !ok || restored.Status != StatusSucceeded || restored.FinalizeStatus != FinalizePending || !restored.RestartPending {
		t.Fatalf("expected restored plan awaiting finalization resume, got %#v", restored)
	}
	svc2.ResumeAfterRestart(context.Background())

	settled := waitSettled(t, svc2, plan.ID)
	if settled.FinalizeStatus != FinalizeDispatched || settled.MergedAt == 0 || settled.RestartPending {
		t.Fatalf("expected resumed finalization to merge & dispatch cleanly, got %#v", settled)
	}
	if len(fake2.dispatchedList()) != 1 {
		t.Fatalf("expected 1 dispatch after restart resume, got %d", len(fake2.dispatchedList()))
	}
	if len(fake2.fakeSessions.created) != 0 {
		t.Fatalf("finalization-only resume must not rerun already succeeded subtasks, created=%d", len(fake2.fakeSessions.created))
	}
}
