package orchestration

import (
	"strings"
	"testing"
)

func TestNormalizePlanValidatesDependencies(t *testing.T) {
	base := PlanRequest{
		Directory: "/repo",
		Tasks: []TaskSpec{
			{ID: "a", Prompt: "first"},
			{ID: "b", Prompt: "second", DependsOn: []string{"a"}},
		},
	}
	if _, err := normalizePlan(base); err != nil {
		t.Fatalf("valid plan rejected: %v", err)
	}

	cases := []struct {
		name string
		req  PlanRequest
		want string
	}{
		{"empty", PlanRequest{}, "at least one task"},
		{"duplicate", PlanRequest{Tasks: []TaskSpec{{ID: "a", Prompt: "x"}, {ID: "a", Prompt: "y"}}}, "duplicate"},
		{"unknown dep", PlanRequest{Tasks: []TaskSpec{{ID: "a", Prompt: "x", DependsOn: []string{"missing"}}}}, "unknown task"},
		{"self dep", PlanRequest{Tasks: []TaskSpec{{ID: "a", Prompt: "x", DependsOn: []string{"a"}}}}, "itself"},
		{"cycle", PlanRequest{Tasks: []TaskSpec{
			{ID: "a", Prompt: "x", DependsOn: []string{"b"}},
			{ID: "b", Prompt: "y", DependsOn: []string{"a"}},
		}}, "cycle"},
		{"bad id", PlanRequest{Tasks: []TaskSpec{{ID: "a b", Prompt: "x"}}}, "may only contain"},
		{"empty prompt", PlanRequest{Tasks: []TaskSpec{{ID: "a", Prompt: "  "}}}, "requires a prompt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := normalizePlan(tc.req)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestNormalizePlanClampsConcurrency(t *testing.T) {
	req, err := normalizePlan(PlanRequest{Tasks: []TaskSpec{{ID: "a", Prompt: "x"}}, Concurrency: 99})
	if err != nil {
		t.Fatal(err)
	}
	if req.Concurrency != 8 {
		t.Fatalf("concurrency = %d, want 8", req.Concurrency)
	}
	req, _ = normalizePlan(PlanRequest{Tasks: []TaskSpec{{ID: "a", Prompt: "x"}}})
	if req.Concurrency != 3 {
		t.Fatalf("default concurrency = %d, want 3", req.Concurrency)
	}
}

func TestSortedReadyBlocksDependentTasks(t *testing.T) {
	plan := Plan{Tasks: []TaskState{
		{ID: "a", Status: StatusFailed},
		{ID: "b", Status: StatusQueued, DependsOn: []string{"a"}},
		{ID: "c", Status: StatusQueued},
		{ID: "d", Status: StatusQueued, DependsOn: []string{"c"}},
	}}
	ready, blockedAny := sortedReady(&plan)
	if !blockedAny {
		t.Fatal("expected blockedAny = true when dependent transitions to blocked")
	}
	if len(ready) != 1 || plan.Tasks[ready[0]].ID != "c" {
		t.Fatalf("unexpected ready tasks: %#v", ready)
	}
	if plan.Tasks[1].Status != StatusBlocked {
		t.Fatalf("dependent task should be blocked: %#v", plan.Tasks[1])
	}
}

func TestSortedReadyPropagatesBlockedTransitively(t *testing.T) {
	// Place downstream tasks before their upstream prerequisites to verify
	// fixed-point propagation does not depend on task slice ordering.
	plan := Plan{Tasks: []TaskState{
		{ID: "c", Status: StatusQueued, DependsOn: []string{"b"}},
		{ID: "b", Status: StatusQueued, DependsOn: []string{"a"}},
		{ID: "a", Status: StatusFailed},
	}}
	ready, blockedAny := sortedReady(&plan)
	if !blockedAny {
		t.Fatal("expected blockedAny = true")
	}
	if len(ready) != 0 {
		t.Fatalf("expected no ready tasks, got %#v", ready)
	}
	for _, id := range []string{"b", "c"} {
		if got := taskByID(plan, id).Status; got != StatusBlocked {
			t.Fatalf("task %s status = %s, want blocked", id, got)
		}
	}
	// Calling sortedReady again after propagation should report no new blocks.
	if _, again := sortedReady(&plan); again {
		t.Fatal("expected blockedAny = false on subsequent pass with no new blocks")
	}
}

func TestNormalizePlanValidatesTaskAgent(t *testing.T) {
	req, err := normalizePlan(PlanRequest{
		Directory: "/repo",
		Tasks: []TaskSpec{
			{ID: "a", Agent: "@review", Prompt: "Audit diff"},
			{ID: "b", Agent: "sec-audit", Prompt: "Check auth"},
		},
	})
	if err != nil {
		t.Fatalf("valid task agents rejected: %v", err)
	}
	if req.Tasks[0].Agent != "review" || req.Tasks[1].Agent != "sec-audit" {
		t.Fatalf("task agents not normalized: %+v", req.Tasks)
	}

	for _, bad := range []string{"bad agent", "../escape", strings.Repeat("a", 65)} {
		if _, err := normalizePlan(PlanRequest{
			Tasks: []TaskSpec{{ID: "a", Agent: bad, Prompt: "Work"}},
		}); err == nil {
			t.Fatalf("expected invalid task agent %q to be rejected", bad)
		}
	}
}

func TestConvoyPromptIncludesDelegatedRoleGuidance(t *testing.T) {
	p := convoyPrompt(TaskSpec{ID: "review-1", Agent: "review", Prompt: "Audit API routes"}, false)
	if !strings.Contains(p, "Delegated role: @review.") || !strings.Contains(p, "Audit API routes") {
		t.Fatalf("expected delegated role guidance in convoyPrompt, got: %q", p)
	}
}
