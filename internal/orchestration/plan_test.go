package orchestration

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestNormalizePlanCapsSubscriptionCLIConcurrency(t *testing.T) {
	for _, provider := range []string{"antigravity", "gemini-cli", "claude-code", "codex", "codebuddy", "qoder"} {
		req, err := normalizePlan(PlanRequest{
			Provider:    provider,
			Concurrency: 8,
			Tasks:       []TaskSpec{{ID: "a", Prompt: "x"}},
		})
		if err != nil {
			t.Fatalf("provider %s: %v", provider, err)
		}
		if req.Concurrency != MaxLocalCLIConcurrency {
			t.Fatalf("provider %s: concurrency = %d, want %d", provider, req.Concurrency, MaxLocalCLIConcurrency)
		}

		// Default (0) is also capped to MaxLocalCLIConcurrency instead of 3.
		reqDefault, err := normalizePlan(PlanRequest{
			Provider: provider,
			Tasks:    []TaskSpec{{ID: "a", Prompt: "x"}},
		})
		if err != nil {
			t.Fatalf("provider %s default: %v", provider, err)
		}
		if reqDefault.Concurrency != MaxLocalCLIConcurrency {
			t.Fatalf("provider %s default concurrency = %d, want %d", provider, reqDefault.Concurrency, MaxLocalCLIConcurrency)
		}

		// Explicit concurrency of 1 is preserved.
		reqOne, err := normalizePlan(PlanRequest{
			Provider:    provider,
			Concurrency: 1,
			Tasks:       []TaskSpec{{ID: "a", Prompt: "x"}},
		})
		if err != nil {
			t.Fatalf("provider %s one: %v", provider, err)
		}
		if reqOne.Concurrency != 1 {
			t.Fatalf("provider %s explicit concurrency 1 = %d, want 1", provider, reqOne.Concurrency)
		}
	}

	// API-key and native providers retain full concurrency range.
	for _, provider := range []string{"", "native", "openai", "google", "anthropic"} {
		req, err := normalizePlan(PlanRequest{
			Provider:    provider,
			Concurrency: 6,
			Tasks:       []TaskSpec{{ID: "a", Prompt: "x"}},
		})
		if err != nil {
			t.Fatalf("provider %q: %v", provider, err)
		}
		if req.Concurrency != 6 {
			t.Fatalf("provider %q: concurrency = %d, want 6", provider, req.Concurrency)
		}
	}
}

func TestSharedDirLocksSerializeNestedDirectoriesAndHonorCancel(t *testing.T) {
	var locks sharedDirLocks
	root := t.TempDir()
	nested := filepath.Join(root, "subapp")
	sibling := root + "-other"

	releaseRoot, ok := locks.acquire(context.Background(), root)
	if !ok {
		t.Fatal("failed to acquire root lock")
	}

	// Prefix-similar sibling directory must NOT be blocked.
	releaseSibling, ok := locks.acquire(context.Background(), sibling)
	if !ok {
		t.Fatal("sibling directory must not conflict with root lock")
	}
	releaseSibling()

	// Non-path session IDs sharing a prefix must NOT conflict.
	releaseSes1, ok := locks.acquire(context.Background(), "ses_1")
	if !ok {
		t.Fatal("failed to acquire ses_1")
	}
	releaseSes12, ok := locks.acquire(context.Background(), "ses_12")
	if !ok {
		t.Fatal("ses_12 must not conflict with ses_1")
	}
	releaseSes12()
	releaseSes1()

	// Nested directory must block while parent is held and honor cancellation.
	cancelCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, ok := locks.acquire(cancelCtx, nested); ok {
		t.Fatal("nested directory must block while parent lock is held")
	}

	// Releasing root unblocks a waiting nested acquirer.
	acquired := make(chan func(), 1)
	go func() {
		rel, got := locks.acquire(context.Background(), nested)
		if got {
			acquired <- rel
		}
	}()
	time.Sleep(20 * time.Millisecond)
	releaseRoot()
	select {
	case rel := <-acquired:
		rel()
	case <-time.After(time.Second):
		t.Fatal("nested directory lock did not unblock after parent released")
	}
}

type planIsolatorStub struct {
	*fakeSessions
	isolatePlan bool
}

func (p *planIsolatorStub) CanIsolatePlan(PlanRequest) bool { return p.isolatePlan }

func TestPlanIsolatorOverridesCanIsolatePerRequest(t *testing.T) {
	dir := t.TempDir()
	stub := &planIsolatorStub{
		fakeSessions: newFakeSessions(true),
		isolatePlan:  false,
	}
	svc := NewService(stub)
	plan, err := svc.Create(PlanRequest{
		Directory:   dir,
		Concurrency: 4,
		Tasks: []TaskSpec{
			{ID: "a", Prompt: "edit nested repo"},
			{ID: "b", Prompt: "edit nested repo 2"},
		},
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if plan.Isolated || plan.Concurrency != 1 {
		t.Fatalf("expected PlanIsolator=false to serialize plan in shared dir, got isolated=%v concurrency=%d", plan.Isolated, plan.Concurrency)
	}
	got := waitTerminal(t, svc, plan.ID)
	if got.Status != StatusSucceeded {
		t.Fatalf("expected plan to succeed, got %s", got.Status)
	}
}
