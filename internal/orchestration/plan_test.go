package orchestration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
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

func TestNormalizePlanValidatesTaskScopePaths(t *testing.T) {
	req, err := normalizePlan(PlanRequest{
		Directory: "/repo",
		Tasks: []TaskSpec{
			{
				ID:          "a",
				Directory:   "./client/",
				TargetPaths: []string{"client/lib/main.dart", "client/lib/main.dart"},
				Prompt:      "Edit client",
			},
			{
				ID:        "b",
				Directory: "/repo/modules/editor",
				Prompt:    "Edit editor",
			},
		},
	})
	if err != nil {
		t.Fatalf("valid task scope paths rejected: %v", err)
	}
	if req.Tasks[0].Directory != "client" {
		t.Fatalf("task directory = %q, want client", req.Tasks[0].Directory)
	}
	if len(req.Tasks[0].TargetPaths) != 1 || req.Tasks[0].TargetPaths[0] != "client/lib/main.dart" {
		t.Fatalf("task targetPaths = %v", req.Tasks[0].TargetPaths)
	}
	if req.Tasks[1].Directory != "modules/editor" {
		t.Fatalf("absolute task directory was not relativized: got %q, want modules/editor", req.Tasks[1].Directory)
	}

	invalidCases := []struct {
		name string
		task TaskSpec
	}{
		{"relative directory escape", TaskSpec{ID: "a", Directory: "../outside", Prompt: "x"}},
		{"relative targetPath escape", TaskSpec{ID: "a", TargetPaths: []string{"../../etc/passwd"}, Prompt: "x"}},
		{"absolute outside plan directory", TaskSpec{ID: "a", Directory: "/other/repo", Prompt: "x"}},
		{"absolute sibling prefix outside plan directory", TaskSpec{ID: "a", TargetPaths: []string{"/repo-other/README.md"}, Prompt: "x"}},
		{"empty targetPath entry", TaskSpec{ID: "a", TargetPaths: []string{"   "}, Prompt: "x"}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := normalizePlan(PlanRequest{
				Directory: "/repo",
				Tasks:     []TaskSpec{tc.task},
			}); err == nil {
				t.Fatalf("expected invalid task scope %+v to be rejected", tc.task)
			}
		})
	}
}

func TestIsolatedPlanRelativizesAbsoluteTargetPathsInTaskPrompt(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	docsDir := filepath.Join(repo, "docs")
	if err := os.MkdirAll(docsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	docFile := filepath.Join(docsDir, "guide.md")
	if err := os.WriteFile(docFile, []byte("# Guide\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "repo-alias")
	if err := os.Symlink(repo, alias); err != nil {
		t.Fatal(err)
	}

	sessions := newFakeSessions(true)
	svc := NewService(sessions)
	plan, err := svc.Create(PlanRequest{
		Directory: repo,
		Tasks: []TaskSpec{
			{
				ID:          "docs",
				Directory:   filepath.Join(alias, "docs"),
				TargetPaths: []string{docFile, filepath.Join(alias, "docs", "new-file.md"), "docs/guide.md"},
				Prompt:      "Update the documentation",
			},
		},
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if !plan.Isolated {
		t.Fatal("expected plan to remain isolated")
	}
	if plan.Tasks[0].Directory != "docs" {
		t.Fatalf("plan task directory = %q, want docs", plan.Tasks[0].Directory)
	}
	if len(plan.Tasks[0].TargetPaths) != 2 ||
		plan.Tasks[0].TargetPaths[0] != "docs/guide.md" ||
		plan.Tasks[0].TargetPaths[1] != "docs/new-file.md" {
		t.Fatalf("plan task targetPaths = %v, want [docs/guide.md docs/new-file.md]", plan.Tasks[0].TargetPaths)
	}

	done := waitTerminal(t, svc, plan.ID)
	if done.Status != StatusSucceeded {
		t.Fatalf("expected plan to succeed, got %+v", done)
	}
	sessions.mu.Lock()
	prompt := sessions.prompts[done.Tasks[0].SessionID]
	sessions.mu.Unlock()
	if !strings.Contains(prompt, "Target directory: `docs`.") {
		t.Fatalf("expected relative target directory in prompt, got: %q", prompt)
	}
	if !strings.Contains(prompt, "Target paths: docs/guide.md, docs/new-file.md.") {
		t.Fatalf("expected relative target paths in prompt, got: %q", prompt)
	}
	if strings.Contains(prompt, repo) || strings.Contains(prompt, alias) {
		t.Fatalf("isolated task prompt must not contain main workspace absolute path: %q", prompt)
	}
}

func TestSharedDirLocksDetectFilesystemIdentityOverlap(t *testing.T) {
	base := t.TempDir()
	upper := filepath.Join(base, "Workspace")
	child := filepath.Join(upper, "child")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}

	// Symlinked alias to parent must conflict with parent/child on all platforms.
	alias := filepath.Join(base, "workspace-alias")
	if err := os.Symlink(upper, alias); err != nil {
		t.Fatal(err)
	}
	var locks sharedDirLocks
	releaseUpper, ok := locks.acquire(context.Background(), upper)
	if !ok {
		t.Fatal("failed to acquire upper lock")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, ok := locks.acquire(ctx, filepath.Join(alias, "child")); ok {
		t.Fatal("symlinked child path must conflict with real parent lock")
	}

	// On case-insensitive volumes (e.g. macOS APFS), Workspace and workspace/child
	// refer to the same parent directory and must conflict; on case-sensitive
	// volumes, distinct directories must NOT conflict.
	lowerParent := filepath.Join(base, "workspace")
	lowerChild := filepath.Join(lowerParent, "child")
	upperInfo, err := os.Stat(upper)
	if err != nil {
		t.Fatal(err)
	}
	lowerInfo, lowerErr := os.Stat(lowerParent)
	caseInsensitive := lowerErr == nil && os.SameFile(upperInfo, lowerInfo)
	if caseInsensitive {
		ciCtx, ciCancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer ciCancel()
		if _, ok := locks.acquire(ciCtx, lowerChild); ok {
			t.Fatalf("case-insensitive volume: %q must conflict with held lock %q", lowerChild, upper)
		}
		ciCtx2, ciCancel2 := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer ciCancel2()
		if _, ok := locks.acquire(ciCtx2, lowerParent); ok {
			t.Fatalf("case-insensitive volume: %q must conflict with held lock %q", lowerParent, upper)
		}
	} else {
		if err := os.MkdirAll(lowerChild, 0o755); err != nil {
			t.Fatal(err)
		}
		rel, ok := locks.acquire(context.Background(), lowerChild)
		if !ok {
			t.Fatalf("case-sensitive volume: distinct directory %q must not conflict with %q", lowerChild, upper)
		}
		rel()
	}
	releaseUpper()
}

func TestHandleNormalizeScopeResolvesSymlinkedProjectAlias(t *testing.T) {
	base := t.TempDir()
	realProject := filepath.Join(base, "real-project")
	clientDir := filepath.Join(realProject, "client", "src")
	if err := os.MkdirAll(clientDir, 0o755); err != nil {
		t.Fatal(err)
	}
	aliasProject := filepath.Join(base, "alias-project")
	if err := os.Symlink(realProject, aliasProject); err != nil {
		t.Fatal(err)
	}
	resolvedProject, err := canonicalDirectory(realProject)
	if err != nil {
		t.Fatal(err)
	}

	svc := NewService(newFakeSessions(true))
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	body, err := json.Marshal(scopeNormalizeRequest{
		Directory: resolvedProject,
		Tasks: []scopeNormalizeTaskInput{
			{
				Directory:   filepath.Join(aliasProject, "client"),
				TargetPaths: []string{filepath.Join(aliasProject, "client", "src", "main.ts"), "./client/src/main.ts"},
			},
			{
				Directory:   "/outside/elsewhere",
				TargetPaths: []string{"../escape.ts"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/hoxi/orchestration/normalize-scope", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var resp scopeNormalizeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Directory != resolvedProject {
		t.Fatalf("resp.Directory = %q, want %q", resp.Directory, resolvedProject)
	}
	if len(resp.Tasks) != 2 {
		t.Fatalf("len(resp.Tasks) = %d, want 2", len(resp.Tasks))
	}
	if !resp.Tasks[0].Valid || resp.Tasks[0].Directory != "client" {
		t.Fatalf("task[0] = %#v, want valid directory=client", resp.Tasks[0])
	}
	if strings.Join(resp.Tasks[0].TargetPaths, ",") != "client/src/main.ts" {
		t.Fatalf("task[0].TargetPaths = %#v, want [client/src/main.ts]", resp.Tasks[0].TargetPaths)
	}
	if resp.Tasks[1].Valid {
		t.Fatalf("task[1] outside project should be marked invalid, got %#v", resp.Tasks[1])
	}
}
