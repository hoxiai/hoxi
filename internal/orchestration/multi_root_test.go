package orchestration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/llm"
)

type multiRootFakeSessions struct {
	*fakeSessions
	foldersByPlan map[string][]string
	isolateByDir  map[string]bool
}

func (f *multiRootFakeSessions) WorkspaceFolders(planDir, _ string) []string {
	if f.foldersByPlan == nil {
		return nil
	}
	return append([]string(nil), f.foldersByPlan[filepath.Clean(planDir)]...)
}

func (f *multiRootFakeSessions) CanIsolate(dir string) bool {
	if f.isolateByDir != nil {
		if ok, found := f.isolateByDir[filepath.Clean(dir)]; found {
			return ok
		}
	}
	return f.fakeSessions.CanIsolate(dir)
}

func makeMultiRootFixtureDirs(t *testing.T) (repoA, repoB, outside string) {
	t.Helper()
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	repoA = filepath.Join(base, "cutark")
	repoB = filepath.Join(base, "apps", "cutark")
	outside = filepath.Join(base, "other-repo")
	for _, d := range []string{
		filepath.Join(repoA, "web"),
		filepath.Join(repoB, "src"),
		filepath.Join(repoB, "sub"),
		outside,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return repoA, repoB, outside
}

func TestMultiRootPlanNormalizationAndSecurityRejections(t *testing.T) {
	repoA, repoB, outside := makeMultiRootFixtureDirs(t)
	aliasB := filepath.Join(filepath.Dir(repoB), "cutark-alias")
	if err := os.Symlink(repoB, aliasB); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(repoB, "escape-link")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatal(err)
	}
	siblingPrefix := repoB + "-other"
	if err := os.MkdirAll(siblingPrefix, 0o755); err != nil {
		t.Fatal(err)
	}

	req, err := normalizePlanWithRoots(PlanRequest{
		Directory: repoA,
		Tasks: []TaskSpec{
			{
				ID:          "web-task",
				Directory:   "",
				TargetPaths: []string{"web", filepath.Join(repoA, "web", "app.vue")},
				Prompt:      "Edit web",
			},
			{
				ID:          "app-root-task",
				Directory:   repoB,
				TargetPaths: []string{"src/media.ts", filepath.Join(repoB, "tests")},
				Prompt:      "Edit app",
			},
			{
				ID:        "app-subdir-symlink",
				Directory: filepath.Join(aliasB, "sub"),
				Prompt:    "Edit subdir via symlink",
			},
			{
				ID:          "inferred-from-abs-targets",
				TargetPaths: []string{filepath.Join(repoB, "src", "a.ts"), filepath.Join(aliasB, "src", "b.ts")},
				Prompt:      "Infer additional root",
			},
		},
	}, []string{repoB})
	if err != nil {
		t.Fatalf("valid multi-root plan rejected: %v", err)
	}

	if req.Tasks[0].WorkspaceDir != "" || req.Tasks[0].Directory != "" {
		t.Fatalf("primary task unexpected scope: ws=%q dir=%q", req.Tasks[0].WorkspaceDir, req.Tasks[0].Directory)
	}
	if !reflect.DeepEqual(req.Tasks[0].TargetPaths, []string{"web", "web/app.vue"}) {
		t.Fatalf("primary task targetPaths = %v", req.Tasks[0].TargetPaths)
	}

	if req.Tasks[1].WorkspaceDir != repoB || req.Tasks[1].Directory != repoB {
		t.Fatalf("additional task unexpected scope: ws=%q dir=%q", req.Tasks[1].WorkspaceDir, req.Tasks[1].Directory)
	}
	if !reflect.DeepEqual(req.Tasks[1].TargetPaths, []string{"src/media.ts", "tests"}) {
		t.Fatalf("additional task targetPaths = %v", req.Tasks[1].TargetPaths)
	}

	if req.Tasks[2].WorkspaceDir != repoB || req.Tasks[2].Directory != filepath.Join(repoB, "sub") {
		t.Fatalf("symlink subdir unexpected scope: ws=%q dir=%q", req.Tasks[2].WorkspaceDir, req.Tasks[2].Directory)
	}
	if gotRel := req.Tasks[2].RelativeDirectory(repoA); gotRel != "sub" {
		t.Fatalf("RelativeDirectory = %q, want sub", gotRel)
	}

	if req.Tasks[3].WorkspaceDir != repoB || req.Tasks[3].Directory != repoB {
		t.Fatalf("inferred task unexpected scope: ws=%q dir=%q", req.Tasks[3].WorkspaceDir, req.Tasks[3].Directory)
	}
	if !reflect.DeepEqual(req.Tasks[3].TargetPaths, []string{"src/a.ts", "src/b.ts"}) {
		t.Fatalf("inferred task targetPaths = %v", req.Tasks[3].TargetPaths)
	}

	rejected := []struct {
		name string
		task TaskSpec
	}{
		{
			name: "unconfigured external directory",
			task: TaskSpec{ID: "bad", Directory: outside, Prompt: "x"},
		},
		{
			name: "sibling prefix outside additional root",
			task: TaskSpec{ID: "bad", Directory: siblingPrefix, Prompt: "x"},
		},
		{
			name: "relative escape inside additional root targetPaths",
			task: TaskSpec{ID: "bad", Directory: repoB, TargetPaths: []string{"../escape.txt"}, Prompt: "x"},
		},
		{
			name: "cross-root targetPath inside additional root task",
			task: TaskSpec{ID: "bad", Directory: repoB, TargetPaths: []string{filepath.Join(repoA, "web")}, Prompt: "x"},
		},
		{
			name: "internal symlink escaping additional root",
			task: TaskSpec{ID: "bad", Directory: repoB, TargetPaths: []string{"escape-link/secret.txt"}, Prompt: "x"},
		},
		{
			name: "spoofed workspaceDir cannot bypass directory validation",
			task: TaskSpec{ID: "bad", WorkspaceDir: repoB, Directory: outside, Prompt: "x"},
		},
		{
			name: "mixed roots with empty directory rejected",
			task: TaskSpec{
				ID:          "bad",
				TargetPaths: []string{filepath.Join(repoA, "web"), filepath.Join(repoB, "src")},
				Prompt:      "x",
			},
		},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := normalizePlanWithRoots(PlanRequest{
				Directory: repoA,
				Tasks:     []TaskSpec{tc.task},
			}, []string{repoB}); err == nil {
				t.Fatalf("expected %s to be rejected", tc.name)
			}
		})
	}
}

func TestMultiRootPlanExecutionCrossRepoDependenciesAndLeafMerge(t *testing.T) {
	repoA, repoB, _ := makeMultiRootFixtureDirs(t)
	sessions := &multiRootFakeSessions{
		fakeSessions: newFakeSessions(true),
		foldersByPlan: map[string][]string{
			repoA: {repoA, repoB},
		},
	}
	svc := NewService(sessions)
	defer svc.Close(0)

	plan, err := svc.Create(PlanRequest{
		Directory:       repoA,
		ParentSessionID: "ses_parent",
		Title:           "CutArk Multi-Root",
		Concurrency:     4,
		Tasks: []TaskSpec{
			{ID: "a1", Directory: "", TargetPaths: []string{"web"}, Prompt: "Web step 1"},
			{ID: "b1", Directory: repoB, TargetPaths: []string{"src"}, Prompt: "Local step 1"},
			{ID: "b2", Directory: repoB, DependsOn: []string{"a1", "b1"}, Prompt: "Local step 2"},
			{ID: "a2", Directory: "", DependsOn: []string{"b2"}, Prompt: "Web step 2"},
		},
	})
	if err != nil {
		t.Fatalf("Create multi-root plan failed: %v", err)
	}
	if !plan.Isolated {
		t.Fatal("expected multi-root plan with isolatable roots to stay isolated")
	}
	done := waitTerminal(t, svc, plan.ID)
	if done.Status != StatusSucceeded {
		t.Fatalf("plan status = %q (err=%q), want succeeded", done.Status, done.Error)
	}

	sidByID := map[string]string{}
	for _, task := range done.Tasks {
		sidByID[task.ID] = task.SessionID
	}

	sessions.mu.Lock()
	created := append([]SessionRequest(nil), sessions.created...)
	merges := make(map[string][]string, len(sessions.merges))
	for k, v := range sessions.merges {
		merges[k] = append([]string(nil), v...)
	}
	prompts := make(map[string]string, len(sessions.prompts))
	for k, v := range sessions.prompts {
		prompts[k] = v
	}
	sessions.mu.Unlock()

	dirByTitle := map[string]SessionRequest{}
	for _, c := range created {
		dirByTitle[c.Title] = c
	}
	for id, wantDir := range map[string]string{"a1": repoA, "b1": repoB, "b2": repoB, "a2": repoA} {
		title := "Convoy · " + plan.ID + " · " + id
		req, ok := dirByTitle[title]
		if !ok {
			t.Fatalf("missing SessionRequest for %s", id)
		}
		if req.Directory != wantDir {
			t.Fatalf("task %s created in %q, want %q", id, req.Directory, wantDir)
		}
		if req.PlanDirectory != repoA {
			t.Fatalf("task %s PlanDirectory = %q, want %q", id, req.PlanDirectory, repoA)
		}
		if !req.Isolated {
			t.Fatalf("task %s expected Isolated=true", id)
		}
	}

	// b2 depends on a1 (Repo A) and b1 (Repo B): must only merge b1 into b2's worktree.
	if got := merges[sidByID["b2"]]; !reflect.DeepEqual(got, []string{sidByID["b1"]}) {
		t.Fatalf("b2 prerequisite merge = %v, want [%s]", got, sidByID["b1"])
	}
	// a2 depends on b2 (Repo B) which depended on a1 (Repo A): must transitively merge a1 into a2's worktree!
	if got := merges[sidByID["a2"]]; !reflect.DeepEqual(got, []string{sidByID["a1"]}) {
		t.Fatalf("a2 transitive prerequisite merge = %v, want [%s]", got, sidByID["a1"])
	}

	// Isolated prompt for b1/b2 must guard against editing the base checkout path directly.
	b2Prompt := prompts[sidByID["b2"]]
	if strings.Contains(b2Prompt, "Target directory: `"+repoB+"`") {
		t.Fatalf("isolated additional-root prompt must not emit base checkout as Target directory:\n%s", b2Prompt)
	}
	if !strings.Contains(b2Prompt, "not the base checkout path") {
		t.Fatalf("isolated additional-root prompt missing worktree safety notice:\n%s", b2Prompt)
	}
	if !strings.Contains(b2Prompt, "Completed prerequisites: b1") || !strings.Contains(b2Prompt, "Completed cross-repository prerequisites: a1") {
		t.Fatalf("b2 prompt must separate same-root and cross-root prerequisites:\n%s", b2Prompt)
	}

	// Manual merge must include BOTH per-root leaf sessions (b2 in Repo B, a2 in Repo A).
	merged, err := svc.Merge(plan.ID, "ses_parent")
	if err != nil {
		t.Fatalf("Merge failed: %v", err)
	}
	if merged.MergedAt == 0 {
		t.Fatal("expected MergedAt to be recorded")
	}
	sessions.mu.Lock()
	finalMerge := append([]string(nil), sessions.merges["ses_parent"]...)
	sessions.mu.Unlock()
	wantLeaves := []string{sidByID["b2"], sidByID["a2"]}
	if !reflect.DeepEqual(finalMerge, wantLeaves) {
		t.Fatalf("final leaf merge = %v, want %v", finalMerge, wantLeaves)
	}
}

func TestDependentMergesOnlyLatestVersionOfInheritedFile(t *testing.T) {
	sessions := newFakeSessions(true)
	svc := NewService(sessions)
	defer svc.Close(0)
	plan, err := svc.Create(PlanRequest{
		Directory: t.TempDir(),
		Tasks: []TaskSpec{
			{ID: "a", Prompt: "Create api.txt at v1"},
			{ID: "b", Prompt: "Update api.txt to v2", DependsOn: []string{"a"}},
			{ID: "c", Prompt: "Read api.txt", DependsOn: []string{"a", "b"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := waitTerminal(t, svc, plan.ID)
	svc.WaitIdle()
	a, b, c := taskByID(done, "a"), taskByID(done, "b"), taskByID(done, "c")
	if done.Status != StatusSucceeded || !reflect.DeepEqual(sessions.merges[b.SessionID], []string{a.SessionID}) {
		t.Fatalf("expected b to inherit a: %+v, merges=%v", done, sessions.merges)
	}
	if got := sessions.merges[c.SessionID]; !reflect.DeepEqual(got, []string{b.SessionID}) {
		t.Fatalf("c merged %v, want only %s; reapplying a would conflict with b's edit", got, b.SessionID)
	}
	if !strings.Contains(sessions.prompts[c.SessionID], "Completed prerequisites: a, b") {
		t.Fatalf("lost direct dependency in prompt: %q", sessions.prompts[c.SessionID])
	}
}

func TestPartitionPrerequisitesPrunesAncestorsAcrossRootsOnlyWithinDependencyGraph(t *testing.T) {
	plan := Plan{Directory: "/main", Tasks: []TaskState{
		{ID: "c", DependsOn: []string{"a", "via", "independent"}},
		{ID: "independent", SessionID: "ses_independent"},
		{ID: "via", WorkspaceDir: "/extra", DependsOn: []string{"b"}, SessionID: "ses_via"},
		{ID: "b", DependsOn: []string{"bridge"}, SessionID: "ses_b"},
		{ID: "bridge", WorkspaceDir: "/extra", DependsOn: []string{"a"}, SessionID: "ses_bridge"},
		{ID: "a", SessionID: "ses_a"},
		{ID: "unrelated", DependsOn: []string{"b"}, SessionID: "ses_unrelated"},
	}}
	same, cross, merge := partitionTaskPrerequisites(plan, 0)
	if !reflect.DeepEqual(same, []string{"a", "independent"}) || !reflect.DeepEqual(cross, []string{"via"}) {
		t.Fatalf("wrong direct dependencies: same=%v cross=%v", same, cross)
	}
	if !reflect.DeepEqual(merge, []string{"ses_independent", "ses_b"}) {
		t.Fatalf("wrong same-root leaves in plan order: %v", merge)
	}
}

func TestLeafSessionIDsPerRootPreservesCrossRepoParentLeaf(t *testing.T) {
	plan := Plan{
		Directory: "/ws/primary",
		Tasks: []TaskState{
			{ID: "a1", SessionID: "ses_a1"},
			{ID: "b1", WorkspaceDir: "/ws/extra", Directory: "/ws/extra", DependsOn: []string{"a1"}, SessionID: "ses_b1"},
		},
	}
	got := leafSessionIDs(plan)
	if !reflect.DeepEqual(got, []string{"ses_a1", "ses_b1"}) {
		t.Fatalf("leafSessionIDs = %v, want [ses_a1 ses_b1]", got)
	}
}

func TestMultiRootPlanDisablesIsolationWhenAnyRootCannotIsolate(t *testing.T) {
	repoA, repoB, _ := makeMultiRootFixtureDirs(t)
	sessions := &multiRootFakeSessions{
		fakeSessions: newFakeSessions(true),
		foldersByPlan: map[string][]string{
			repoA: {repoA, repoB},
		},
		isolateByDir: map[string]bool{
			repoA: true,
			repoB: false,
		},
	}
	svc := NewService(sessions)
	defer svc.Close(0)

	plan, err := svc.Create(PlanRequest{
		Directory:   repoA,
		Concurrency: 3,
		Tasks: []TaskSpec{
			{ID: "a1", Prompt: "Primary task"},
			{ID: "b1", Directory: repoB, Prompt: "Non-git additional folder task"},
		},
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if plan.Isolated || plan.Concurrency != 1 {
		t.Fatalf("expected non-isolatable additional root to serialize plan: isolated=%v concurrency=%d", plan.Isolated, plan.Concurrency)
	}
	done := waitTerminal(t, svc, plan.ID)
	if done.Status != StatusSucceeded {
		t.Fatalf("plan status = %q (err=%q), want succeeded", done.Status, done.Error)
	}
}

type fakeDraftLLM struct {
	lastPrompt string
	response   string
}

func (f *fakeDraftLLM) Resolve(_, _, _, _ string) llm.Target {
	return llm.Target{ProviderID: "test", ModelID: "test-model", HasEndpoint: true}
}

func (f *fakeDraftLLM) Complete(_ context.Context, _ llm.Target, req llm.Request) (string, error) {
	f.lastPrompt = req.Prompt
	return f.response, nil
}

func TestMultiRootNormalizeScopeAndDraftRoutes(t *testing.T) {
	repoA, repoB, outside := makeMultiRootFixtureDirs(t)
	sessions := &multiRootFakeSessions{
		fakeSessions: newFakeSessions(true),
		foldersByPlan: map[string][]string{
			repoA: {repoA, repoB},
		},
	}
	draftClient := &fakeDraftLLM{
		response: `{"title":"Cross repo","tasks":[{"id":"t1","title":"App","directory":"` + filepath.ToSlash(repoB) + `","targetPaths":["src/a.ts"],"prompt":"Edit app","dependsOn":[]}]}`,
	}
	svc := NewService(sessions, WithLLM(draftClient))
	defer svc.Close(0)
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	body, _ := json.Marshal(scopeNormalizeRequest{
		Directory:       repoA,
		ParentSessionID: "ses_parent",
		Tasks: []scopeNormalizeTaskInput{
			{Directory: repoB, TargetPaths: []string{filepath.Join(repoB, "src", "a.ts"), "tests"}},
			{Directory: outside, TargetPaths: []string{"x.ts"}},
		},
	})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/hoxi/orchestration/normalize-scope", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("normalize-scope status=%d body=%s", rec.Code, rec.Body.String())
	}
	var normResp scopeNormalizeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &normResp); err != nil {
		t.Fatal(err)
	}
	if len(normResp.Tasks) != 2 || !normResp.Tasks[0].Valid || normResp.Tasks[0].WorkspaceDir != repoB || normResp.Tasks[0].Directory != repoB || !reflect.DeepEqual(normResp.Tasks[0].TargetPaths, []string{"src/a.ts", "tests"}) {
		t.Fatalf("unexpected task 0 normalization: %+v", normResp.Tasks)
	}
	if normResp.Tasks[1].Valid {
		t.Fatalf("expected unconfigured outside path to be marked invalid: %+v", normResp.Tasks[1])
	}

	draftBody, _ := json.Marshal(draftRequest{
		Directory:       repoA,
		ParentSessionID: "ses_parent",
		Goal:            "Update CutArk app",
	})
	draftRec := httptest.NewRecorder()
	mux.ServeHTTP(draftRec, httptest.NewRequest(http.MethodPost, "/api/hoxi/orchestration/draft", bytes.NewReader(draftBody)))
	if draftRec.Code != http.StatusOK {
		t.Fatalf("draft status=%d body=%s", draftRec.Code, draftRec.Body.String())
	}
	if !strings.Contains(draftClient.lastPrompt, repoB) {
		t.Fatalf("draft prompt should include additional workspace folder %q:\n%s", repoB, draftClient.lastPrompt)
	}
	var drafted PlanRequest
	if err := json.Unmarshal(draftRec.Body.Bytes(), &drafted); err != nil {
		t.Fatal(err)
	}
	if len(drafted.Tasks) != 1 || drafted.Tasks[0].WorkspaceDir != repoB || drafted.Tasks[0].Directory != repoB {
		t.Fatalf("unexpected drafted multi-root task: %+v", drafted.Tasks)
	}
}
