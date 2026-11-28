package orchestration

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// controlledSessions lets tests gate each convoy task independently by task ID
// to deterministically verify sliding-window backfilling and DAG ordering.
type controlledSessions struct {
	mu      sync.Mutex
	nextID  int
	running int
	peak    int
	started map[string]chan struct{}
	release map[string]chan struct{}
	failErr map[string]error
	merges  map[string][]string
}

func newControlledSessions(taskIDs ...string) *controlledSessions {
	cs := &controlledSessions{
		started: make(map[string]chan struct{}, len(taskIDs)),
		release: make(map[string]chan struct{}, len(taskIDs)),
		failErr: make(map[string]error),
		merges:  make(map[string][]string),
	}
	for _, id := range taskIDs {
		cs.started[id] = make(chan struct{})
		cs.release[id] = make(chan struct{})
	}
	return cs
}

func (c *controlledSessions) CanIsolate(string) bool { return true }

func (c *controlledSessions) Create(_ context.Context, _ SessionRequest) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	return fmt.Sprintf("ses_ctrl_%d", c.nextID), nil
}

func (c *controlledSessions) Run(ctx context.Context, sessionID, prompt string, _ PlanRequest) (string, error) {
	taskID := parseConvoyPromptTaskID(prompt)
	c.mu.Lock()
	c.running++
	if c.running > c.peak {
		c.peak = c.running
	}
	startedCh := c.started[taskID]
	releaseCh := c.release[taskID]
	err := c.failErr[taskID]
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		c.running--
		c.mu.Unlock()
	}()

	if startedCh != nil {
		close(startedCh)
	}
	if releaseCh != nil {
		select {
		case <-releaseCh:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if err != nil {
		return "", err
	}
	return "finished " + taskID + " (" + sessionID + ")", nil
}

func (c *controlledSessions) Merge(target string, sources []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.merges[target] = append([]string(nil), sources...)
	return nil
}

func (c *controlledSessions) Abort(string) {}

func (c *controlledSessions) waitStarted(t *testing.T, taskID string) {
	t.Helper()
	select {
	case <-c.started[taskID]:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for task %q to start", taskID)
	}
}

func (c *controlledSessions) assertNotStarted(t *testing.T, taskID string) {
	t.Helper()
	select {
	case <-c.started[taskID]:
		t.Fatalf("task %q started unexpectedly", taskID)
	case <-time.After(40 * time.Millisecond):
	}
}

func (c *controlledSessions) finish(taskID string) {
	close(c.release[taskID])
}

func parseConvoyPromptTaskID(prompt string) string {
	const prefix = "Hoxi convoy task `"
	if !strings.HasPrefix(prompt, prefix) {
		return ""
	}
	rest := strings.TrimPrefix(prompt, prefix)
	end := strings.IndexByte(rest, '`')
	if end < 0 {
		return ""
	}
	return rest[:end]
}

func TestSchedulerBackfillsSlotImmediatelyWithoutWaitingForBatch(t *testing.T) {
	ctrl := newControlledSessions("t1", "t2", "t3", "t4", "t5")
	svc := NewService(ctrl)

	plan, err := svc.Create(PlanRequest{
		Directory:   t.TempDir(),
		Concurrency: 3,
		Tasks: []TaskSpec{
			{ID: "t1", Prompt: "work 1"},
			{ID: "t2", Prompt: "work 2"},
			{ID: "t3", Prompt: "work 3"},
			{ID: "t4", Prompt: "work 4"},
			{ID: "t5", Prompt: "work 5"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctrl.waitStarted(t, "t1")
	ctrl.waitStarted(t, "t2")
	ctrl.waitStarted(t, "t3")
	ctrl.assertNotStarted(t, "t4")
	ctrl.assertNotStarted(t, "t5")

	// Finishing only t2 while t1 and t3 remain blocked must immediately backfill
	// the freed slot with t4, without waiting for the rest of the initial 3.
	ctrl.finish("t2")
	ctrl.waitStarted(t, "t4")
	ctrl.assertNotStarted(t, "t5")

	// Finishing t4 while t1 and t3 are still running must immediately start t5.
	ctrl.finish("t4")
	ctrl.waitStarted(t, "t5")

	ctrl.finish("t1")
	ctrl.finish("t3")
	ctrl.finish("t5")

	done := waitTerminal(t, svc, plan.ID)
	if done.Status != StatusSucceeded {
		t.Fatalf("plan status = %s, want succeeded", done.Status)
	}
	ctrl.mu.Lock()
	peak := ctrl.peak
	ctrl.mu.Unlock()
	if peak != 3 {
		t.Fatalf("peak concurrency = %d, want 3", peak)
	}
}

func TestSchedulerStartsDependentTaskWhileUnrelatedSiblingRuns(t *testing.T) {
	ctrl := newControlledSessions("a", "b", "c", "d")
	svc := NewService(ctrl)

	plan, err := svc.Create(PlanRequest{
		Directory:   t.TempDir(),
		Concurrency: 3,
		Tasks: []TaskSpec{
			{ID: "a", Prompt: "fast upstream"},
			{ID: "b", Prompt: "depends on a", DependsOn: []string{"a"}},
			{ID: "c", Prompt: "slow unrelated sibling"},
			{ID: "d", Prompt: "join b and c", DependsOn: []string{"b", "c"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctrl.waitStarted(t, "a")
	ctrl.waitStarted(t, "c")
	ctrl.assertNotStarted(t, "b")
	ctrl.assertNotStarted(t, "d")

	// Once a finishes, b's only dependency is satisfied and must start even
	// though unrelated sibling c is still running.
	ctrl.finish("a")
	ctrl.waitStarted(t, "b")
	ctrl.assertNotStarted(t, "d")

	// Finishing b must still NOT start d until explicit dependency c finishes.
	ctrl.finish("b")
	ctrl.assertNotStarted(t, "d")

	ctrl.finish("c")
	ctrl.waitStarted(t, "d")
	ctrl.finish("d")

	done := waitTerminal(t, svc, plan.ID)
	if done.Status != StatusSucceeded {
		t.Fatalf("plan status = %s, want succeeded", done.Status)
	}
	a, b, c, d := taskByID(done, "a"), taskByID(done, "b"), taskByID(done, "c"), taskByID(done, "d")
	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()
	if got := strings.Join(ctrl.merges[b.SessionID], ","); got != a.SessionID {
		t.Fatalf("b merged %q, want %q", got, a.SessionID)
	}
	if got := strings.Join(ctrl.merges[d.SessionID], ","); got != b.SessionID+","+c.SessionID {
		t.Fatalf("d merged %q, want %q", got, b.SessionID+","+c.SessionID)
	}
}

func TestSchedulerPropagatesMultiHopBlockedImmediatelyWhileSiblingRuns(t *testing.T) {
	ctrl := newControlledSessions("slow", "fail", "hop1", "hop2")
	ctrl.failErr["fail"] = errors.New("boom")
	store := NewStore(filepath.Join(t.TempDir(), "plans"))
	svc := NewService(ctrl, WithStore(store))

	plan, err := svc.Create(PlanRequest{
		Directory:   t.TempDir(),
		Concurrency: 2,
		Tasks: []TaskSpec{
			{ID: "slow", Prompt: "slow sibling"},
			{ID: "fail", Prompt: "failing root"},
			{ID: "hop2", Prompt: "second hop", DependsOn: []string{"hop1"}},
			{ID: "hop1", Prompt: "first hop", DependsOn: []string{"fail"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctrl.waitStarted(t, "slow")
	ctrl.waitStarted(t, "fail")
	ctrl.finish("fail")

	// While slow is still running, both hop1 and hop2 must become blocked.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		current, ok := svc.Get(plan.ID)
		if ok && taskByID(current, "hop1").Status == StatusBlocked && taskByID(current, "hop2").Status == StatusBlocked {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mid, _ := svc.Get(plan.ID)
	if taskByID(mid, "slow").Status != StatusRunning {
		t.Fatalf("slow task status = %s, want running while checking live propagation", taskByID(mid, "slow").Status)
	}
	if taskByID(mid, "hop1").Status != StatusBlocked || taskByID(mid, "hop2").Status != StatusBlocked {
		t.Fatalf("expected multi-hop dependents blocked immediately: hop1=%s hop2=%s",
			taskByID(mid, "hop1").Status, taskByID(mid, "hop2").Status)
	}

	ctrl.finish("slow")
	done := waitTerminal(t, svc, plan.ID)
	if done.Status != StatusFailed {
		t.Fatalf("plan status = %s, want failed", done.Status)
	}
	if taskByID(done, "slow").Status != StatusSucceeded ||
		taskByID(done, "fail").Status != StatusFailed ||
		taskByID(done, "hop1").Status != StatusBlocked ||
		taskByID(done, "hop2").Status != StatusBlocked {
		t.Fatalf("unexpected final task states: %#v", done.Tasks)
	}
}
