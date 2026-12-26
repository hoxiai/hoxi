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

type trackingFinalizeFakeSessions struct {
	*finalizingFakeSessions

	tmu            sync.Mutex
	headByDir      map[string]string
	createdReqs    []SessionRequest
	prereqMergeErr error
	turnOutcomeErr error
	turnGate       chan struct{}
	turnStarted    chan string
	msgSeq         int
}

func newTrackingFinalizeFakeSessions(dir, initialHead string) *trackingFinalizeFakeSessions {
	canon, err := canonicalDirectory(dir)
	if err == nil && canon != "" {
		dir = canon
	}
	return &trackingFinalizeFakeSessions{
		finalizingFakeSessions: newFinalizingFakeSessions(true),
		headByDir:              map[string]string{dir: initialHead},
	}
}

func (f *trackingFinalizeFakeSessions) ResolveBaseCommit(directory string) string {
	if canon, err := canonicalDirectory(directory); err == nil && canon != "" {
		directory = canon
	}
	f.tmu.Lock()
	defer f.tmu.Unlock()
	for dir, commit := range f.headByDir {
		if sameWorkspaceRoot(dir, directory) {
			return commit
		}
	}
	return ""
}

func (f *trackingFinalizeFakeSessions) setHead(dir, commit string) {
	if canon, err := canonicalDirectory(dir); err == nil && canon != "" {
		dir = canon
	}
	f.tmu.Lock()
	f.headByDir[dir] = commit
	f.tmu.Unlock()
}

func (f *trackingFinalizeFakeSessions) Create(ctx context.Context, req SessionRequest) (string, error) {
	f.tmu.Lock()
	f.createdReqs = append(f.createdReqs, req)
	f.tmu.Unlock()
	return f.finalizingFakeSessions.Create(ctx, req)
}

func (f *trackingFinalizeFakeSessions) Merge(targetSessionID string, sourceSessionIDs []string) error {
	f.tmu.Lock()
	prereqErr := f.prereqMergeErr
	f.tmu.Unlock()
	if prereqErr != nil && !strings.HasPrefix(targetSessionID, "ses_parent") {
		return prereqErr
	}
	return f.finalizingFakeSessions.Merge(targetSessionID, sourceSessionIDs)
}

func (f *trackingFinalizeFakeSessions) DispatchIfIdleWithID(ctx context.Context, sessionID, prompt string, req PlanRequest) (bool, string, error) {
	dispatched, err := f.finalizingFakeSessions.DispatchIfIdle(ctx, sessionID, prompt, req)
	if !dispatched || err != nil {
		return dispatched, "", err
	}
	f.tmu.Lock()
	f.msgSeq++
	msgID := "msg_u_wrap_" + string(rune('0'+f.msgSeq))
	f.tmu.Unlock()
	return true, msgID, nil
}

func (f *trackingFinalizeFakeSessions) WaitTurnOutcome(ctx context.Context, _ string, msgID string) (string, error) {
	f.tmu.Lock()
	gate := f.turnGate
	started := f.turnStarted
	outcomeErr := f.turnOutcomeErr
	f.tmu.Unlock()
	if started != nil {
		select {
		case started <- msgID:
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
	if outcomeErr != nil {
		return "", outcomeErr
	}
	return "wrapped up", nil
}

func waitTurnSettled(t *testing.T, svc *Service, id string) Plan {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if plan, ok := svc.Get(id); ok && terminal(plan.Status) &&
			plan.FinalizeStatus != FinalizePending &&
			plan.FinalizeTurnStatus != FinalizeTurnRunning {
			return plan
		}
		time.Sleep(10 * time.Millisecond)
	}
	plan, _ := svc.Get(id)
	t.Fatalf("plan wrap-up turn did not settle: %#v", plan)
	return plan
}

func TestBaseCommitsPinnedOnCreateAndPreservedOnRetry(t *testing.T) {
	dir := t.TempDir()
	const c1 = "1111111111111111111111111111111111111111"
	const c2 = "2222222222222222222222222222222222222222"

	fake := newTrackingFinalizeFakeSessions(dir, c1)
	fake.failPromptSubstr = "step two"
	fake.failRemaining = 1
	svc := NewService(fake)

	plan, err := svc.Create(PlanRequest{
		Directory:       dir,
		ParentSessionID: "ses_parent_pin",
		Title:           "Pinned base",
		Concurrency:     2,
		Tasks: []TaskSpec{
			{ID: "a", Prompt: "step one"},
			{ID: "b", Prompt: "step two", DependsOn: []string{"a"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := plan.baseCommitForDir(plan.Directory); got != c1 {
		t.Fatalf("plan BaseCommit = %q, want %q", got, c1)
	}

	// Simulate another session advancing main HEAD mid-convoy.
	fake.setHead(dir, c2)
	failed := waitTurnSettled(t, svc, plan.ID)
	if failed.Status != StatusFailed {
		t.Fatalf("expected failed status, got %s", failed.Status)
	}

	// Retry while task "a" already succeeded must keep c1 so retried "b" matches "a"'s base.
	retried, err := svc.Retry(plan.ID)
	if err != nil {
		t.Fatalf("Retry: %v", err)
	}
	if got := retried.baseCommitForDir(retried.Directory); got != c1 {
		t.Fatalf("retried BaseCommit = %q, want preserved %q", got, c1)
	}
	settled := waitTurnSettled(t, svc, plan.ID)
	if settled.Status != StatusSucceeded {
		t.Fatalf("retried plan status = %s, want succeeded", settled.Status)
	}

	fake.tmu.Lock()
	reqs := append([]SessionRequest(nil), fake.createdReqs...)
	fake.tmu.Unlock()
	if len(reqs) < 3 {
		t.Fatalf("expected at least 3 created task sessions, got %d", len(reqs))
	}
	for i, req := range reqs {
		if req.BaseCommit != c1 {
			t.Fatalf("task session[%d] BaseCommit = %q, want %q", i, req.BaseCommit, c1)
		}
	}
}

func TestPrerequisiteMergeConflictUsesConflictPromptAndCleansEmptyWorktree(t *testing.T) {
	dir := t.TempDir()
	const c1 = "133345d000000000000000000000000000000000"
	fake := newTrackingFinalizeFakeSessions(dir, c1)
	fake.prereqMergeErr = errors.New("merge conflict: ses_1: U FishingFooter.vue: exit status 1")
	svc := NewService(fake)

	plan, err := svc.Create(PlanRequest{
		Directory:       dir,
		ParentSessionID: "ses_parent_prereq",
		Title:           "Site declutter",
		Concurrency:     2,
		Tasks: []TaskSpec{
			{ID: "chrome", Title: "Chrome declutter", Prompt: "update footer"},
			{ID: "verify", Title: "Build & verify", Prompt: "run build-theme-css.sh and verify.sh", DependsOn: []string{"chrome"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	settled := waitTurnSettled(t, svc, plan.ID)
	if settled.Status != StatusFailed {
		t.Fatalf("status = %s, want failed", settled.Status)
	}
	if settled.FinalizeStatus != FinalizeDispatched || settled.FinalizeTurnStatus != FinalizeTurnCompleted {
		t.Fatalf("unexpected finalize state: status=%s turnStatus=%s err=%s", settled.FinalizeStatus, settled.FinalizeTurnStatus, settled.FinalizeTurnError)
	}

	verifyTask := taskByID(settled, "verify")
	chromeTask := taskByID(settled, "chrome")
	cleaned := fake.cleanedList()
	if len(cleaned) != 1 || len(cleaned[0]) != 1 || cleaned[0][0] != verifyTask.SessionID {
		t.Fatalf("expected only empty failed worktree %q to be cleaned, got %v", verifyTask.SessionID, cleaned)
	}
	if cleaned[0][0] == chromeTask.SessionID {
		t.Fatal("succeeded subtask worktree must NOT be cleaned up on prerequisite conflict")
	}

	dispatches := fake.dispatchedList()
	if len(dispatches) != 1 {
		t.Fatalf("expected 1 parent dispatch, got %d", len(dispatches))
	}
	prompt := dispatches[0].prompt
	for _, want := range []string{
		"<convoy_merge_conflict>",
		"FishingFooter.vue",
		"base `133345d00000`",
		"NEVER blindly copy whole files",
		"run build-theme-css.sh and verify.sh",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prerequisite conflict prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestParentTurnTrackerLifecycleFailureAndRestartRecovery(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "plans"))
	dir := t.TempDir()
	const c1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	// 1. Track running -> completed and running -> failed.
	fake1 := newTrackingFinalizeFakeSessions(dir, c1)
	fake1.turnGate = make(chan struct{})
	fake1.turnStarted = make(chan string, 1)
	fake1.turnOutcomeErr = errors.New("parent turn aborted")
	svc1 := NewService(fake1, WithStore(store))

	plan, err := svc1.Create(PlanRequest{
		Directory:       dir,
		ParentSessionID: "ses_parent_track",
		Title:           "Track wrap-up",
		Tasks:           []TaskSpec{{ID: "t1", Prompt: "work"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	select {
	case msgID := <-fake1.turnStarted:
		if msgID == "" {
			t.Fatal("expected non-empty finalize message ID")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("parent wrap-up turn tracker did not start")
	}

	cur, _ := svc1.Get(plan.ID)
	if cur.FinalizeStatus != FinalizeDispatched || cur.FinalizeTurnStatus != FinalizeTurnRunning || cur.FinalizeMessageID == "" {
		t.Fatalf("expected running finalize turn state, got %#v", cur)
	}

	// Cancel on an already-dispatched terminal plan must not kill the active parent turn tracker.
	if afterCancel, err := svc1.Cancel(plan.ID); err != nil || afterCancel.FinalizeTurnStatus != FinalizeTurnRunning {
		t.Fatalf("Cancel must preserve active FinalizeTurnRunning tracker, got plan=%#v err=%v", afterCancel, err)
	}

	// Graceful restart checkpoint while parent wrap-up turn is still running.
	svc1.PrepareForRestart()
	close(fake1.turnGate)
	svc1.WaitIdle()

	// Boot a fresh service and verify ResumeAfterRestart completes tracking.
	fake2 := newTrackingFinalizeFakeSessions(dir, c1)
	fake2.turnOutcomeErr = errors.New("parent turn failed after resume")
	svc2 := NewService(fake2, WithStore(store))
	restored, ok := svc2.Get(plan.ID)
	if !ok || !restored.RestartPending || restored.FinalizeTurnStatus != FinalizeTurnRunning {
		t.Fatalf("expected restored RestartPending + FinalizeTurnRunning, got %#v", restored)
	}
	svc2.ResumeAfterRestart(context.Background())

	settled := waitTurnSettled(t, svc2, plan.ID)
	if settled.FinalizeTurnStatus != FinalizeTurnFailed || !strings.Contains(settled.FinalizeTurnError, "parent turn failed after resume") || settled.FinalizeCompletedAt == 0 {
		t.Fatalf("expected FinalizeTurnFailed after resumed error, got %#v", settled)
	}

	// 2. Ungraceful crash while FinalizeTurnRunning must fail closed on restore (no infinite spinner).
	crashStore := NewStore(filepath.Join(t.TempDir(), "crash-plans"))
	_ = crashStore.SaveSeq(Plan{
		ID:                 "plan_crashed_wrap",
		ParentSessionID:    "ses_parent_crash",
		Title:              "Crashed wrap-up",
		Directory:          dir,
		Epoch:              1,
		Status:             StatusFailed,
		AutoFinalize:       true,
		FinalizeStatus:     FinalizeDispatched,
		FinalizeTurnStatus: FinalizeTurnRunning,
		FinalizeMessageID:  "msg_u_1",
		UpdatedAt:          time.Now().UnixMilli(),
		Tasks:              []TaskState{{ID: "t1", Prompt: "x", Status: StatusFailed}},
	}, 1)
	crashSvc := NewService(newTrackingFinalizeFakeSessions(dir, c1), WithStore(crashStore))
	crashed, ok := crashSvc.Get("plan_crashed_wrap")
	if !ok || crashed.FinalizeTurnStatus != FinalizeTurnFailed || crashed.FinalizeTurnError != interruptedError {
		t.Fatalf("expected crashed FinalizeTurnRunning to settle as failed, got %#v", crashed)
	}
}
