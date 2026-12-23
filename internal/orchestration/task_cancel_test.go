package orchestration

import (
	"context"
	"fmt"
	"testing"
)

type taskCancelSessions struct {
	*fakeSessions
	cancelPromptSubstr string
}

func (s *taskCancelSessions) Run(ctx context.Context, sessionID, prompt string, req PlanRequest) (string, error) {
	if s.cancelPromptSubstr != "" && containsSubstr(prompt, s.cancelPromptSubstr) {
		return "partial work", fmt.Errorf("%w: session stopped", ErrTaskCancelled)
	}
	return s.fakeSessions.Run(ctx, sessionID, prompt, req)
}

func containsSubstr(s, sub string) bool {
	return len(sub) > 0 && len(s) >= len(sub) && indexOf(s, sub) >= 0
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestSingleTaskCancellationMarksPlanCancelledNotSucceeded(t *testing.T) {
	sessions := &taskCancelSessions{fakeSessions: newFakeSessions(true), cancelPromptSubstr: "only work"}
	svc := NewService(sessions)
	plan, err := svc.Create(PlanRequest{
		Directory: t.TempDir(),
		Mode:      "build",
		Tasks:     []TaskSpec{{ID: "only", Prompt: "only work"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := waitTerminal(t, svc, plan.ID)
	if done.Status != StatusCancelled {
		t.Fatalf("plan status = %s, want %s", done.Status, StatusCancelled)
	}
	task := taskByID(done, "only")
	if task.Status != StatusCancelled || task.Error != "cancelled" {
		t.Fatalf("task = %+v, want cancelled", task)
	}
	// Plan must remain retryable and succeed once cancellation clears.
	sessions.cancelPromptSubstr = ""
	retried, err := svc.Retry(plan.ID)
	if err != nil {
		t.Fatalf("Retry cancelled plan: %v", err)
	}
	after := waitTerminal(t, svc, retried.ID)
	if after.Status != StatusSucceeded {
		t.Fatalf("retried plan status = %s, want succeeded", after.Status)
	}
}

func TestPartialTaskCancellationBlocksDependentsAndFailsPlan(t *testing.T) {
	sessions := &taskCancelSessions{fakeSessions: newFakeSessions(true), cancelPromptSubstr: "beta work"}
	svc := NewService(sessions)
	plan, err := svc.Create(PlanRequest{
		Directory:   t.TempDir(),
		Mode:        "build",
		Concurrency: 2,
		Tasks: []TaskSpec{
			{ID: "a", Prompt: "alpha work"},
			{ID: "b", Prompt: "beta work"},
			{ID: "c", Prompt: "gamma work", DependsOn: []string{"b"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := waitTerminal(t, svc, plan.ID)
	if done.Status != StatusFailed {
		t.Fatalf("plan status = %s, want %s (must never succeed when a task was cancelled)", done.Status, StatusFailed)
	}
	if got := taskByID(done, "a").Status; got != StatusSucceeded {
		t.Fatalf("task a = %s, want succeeded", got)
	}
	if got := taskByID(done, "b").Status; got != StatusCancelled {
		t.Fatalf("task b = %s, want cancelled", got)
	}
	if got := taskByID(done, "c").Status; got != StatusBlocked {
		t.Fatalf("task c = %s, want blocked", got)
	}
	if _, err := svc.Merge(plan.ID, "ses_parent"); err == nil {
		t.Fatal("Merge must reject a plan with cancelled tasks")
	}
}
