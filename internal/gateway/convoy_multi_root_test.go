package gateway

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/orchestration"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/worktree"
)

type stubConvoyWorkspaceResolver struct {
	byDir   map[string]string
	rootsBy map[string][]string
}

func (s stubConvoyWorkspaceResolver) ProjectIDForDirectory(directory string) (string, bool) {
	id, ok := s.byDir[canonPathKey(directory)]
	return id, ok
}

func (s stubConvoyWorkspaceResolver) EnsureProjectForDirectory(directory string) (string, error) {
	if id, ok := s.byDir[canonPathKey(directory)]; ok {
		return id, nil
	}
	return "ws_fallback", nil
}

func (s stubConvoyWorkspaceResolver) CanonicalProjectID(projectID string) (string, bool) {
	if _, ok := s.rootsBy[projectID]; ok {
		return projectID, true
	}
	return "", false
}

func (s stubConvoyWorkspaceResolver) ProjectRoots(projectID string) []string {
	return append([]string(nil), s.rootsBy[projectID]...)
}

func initCommittedGitRepo(t *testing.T, dir, filename, content string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	convoyTestGit(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	convoyTestGit(t, dir, "add", ".")
	convoyTestGit(t, dir, "commit", "-q", "-m", "base")
	return dir
}

func TestConvoyMultiFolderWorkspaceAttributionIsolationAndAtomicMerge(t *testing.T) {
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	repoA := initCommittedGitRepo(t, filepath.Join(base, "cutark"), "web.txt", "line1\nline2\nline3\n")
	repoB := initCommittedGitRepo(t, filepath.Join(base, "apps", "cutark"), "app.txt", "alpha\nbeta\ngamma\n")
	repoC := initCommittedGitRepo(t, filepath.Join(base, "shared-addon"), "addon.txt", "a\nb\nc\n")
	repoUnauthorized := initCommittedGitRepo(t, filepath.Join(base, "external"), "ext.txt", "ext\n")
	plainExtra := filepath.Join(base, "plain-docs")
	if err := os.MkdirAll(plainExtra, 0o755); err != nil {
		t.Fatal(err)
	}
	nestedInB := initCommittedGitRepo(t, filepath.Join(repoB, "nested-sub"), "sub.txt", "sub\n")
	_ = nestedInB

	// repoC belongs to BOTH ws_cutark (secondary) AND ws_addon (primary) to verify
	// child sessions created under ws_cutark inherit ws_cutark rather than ws_addon.
	resolver := stubConvoyWorkspaceResolver{
		byDir: map[string]string{
			canonPathKey(repoA):            "ws_cutark",
			canonPathKey(repoB):            "ws_cutark",
			canonPathKey(repoC):            "ws_addon",
			canonPathKey(repoUnauthorized): "ws_other",
		},
		rootsBy: map[string][]string{
			"ws_cutark": {repoA, repoB, repoC},
			"ws_addon":  {repoC},
			"ws_other":  {repoUnauthorized},
		},
	}

	svc := runner.NewService(repoA, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	svc.SetProjectResolver(resolver)
	backend := convoySessions{runner: svc, workspaces: resolver}

	ctx := context.Background()
	parentInfo, _, err := svc.CreateConversation(ctx, runner.CreateSessionRequest{
		Title:       "CutArk Main",
		Directory:   repoA,
		Runtime:     string(runner.RuntimeNative),
		SandboxMode: "local",
	}, repoA)
	if err != nil {
		t.Fatalf("create parent session: %v", err)
	}
	parentRec, _ := svc.Store().Get(parentInfo.ID)
	if parentRec.ProjectID != "ws_cutark" {
		t.Fatalf("parent ProjectID = %q, want ws_cutark", parentRec.ProjectID)
	}

	// 1. WorkspaceFolders returns all configured folders of ws_cutark only.
	folders := backend.WorkspaceFolders(repoA, parentInfo.ID)
	if len(folders) != 3 {
		t.Fatalf("WorkspaceFolders = %v, want 3 folders", folders)
	}
	// Stale/wrong parentSessionID from ws_other must NOT leak ws_other into repoA.
	unauthParent, _, err := svc.CreateConversation(ctx, runner.CreateSessionRequest{
		Title:       "External Main",
		Directory:   repoUnauthorized,
		Runtime:     string(runner.RuntimeNative),
		SandboxMode: "local",
	}, repoUnauthorized)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range backend.WorkspaceFolders(repoA, unauthParent.ID) {
		if sameCanonPath(f, repoUnauthorized) {
			t.Fatalf("WorkspaceFolders leaked unauthorized repo %q", f)
		}
	}

	// 2. CanIsolatePlan checks every targeted root and nested repos inside additional roots.
	if !backend.CanIsolatePlan(orchestration.PlanRequest{
		Directory: repoA,
		Tasks: []orchestration.TaskSpec{
			{ID: "t1", TargetPaths: []string{"web.txt"}},
			{ID: "t2", WorkspaceDir: repoB, Directory: repoB, TargetPaths: []string{"app.txt"}},
		},
	}) {
		t.Fatal("expected committed repoA + repoB plan to allow isolation")
	}
	if backend.CanIsolatePlan(orchestration.PlanRequest{
		Directory: repoA,
		Tasks: []orchestration.TaskSpec{
			{ID: "t1", WorkspaceDir: repoB, Directory: filepath.Join(repoB, "nested-sub")},
		},
	}) {
		t.Fatal("expected nested Git repo inside additional workspace folder to disable isolation")
	}
	if backend.CanIsolatePlan(orchestration.PlanRequest{
		Directory: repoA,
		Tasks: []orchestration.TaskSpec{
			{ID: "t1", WorkspaceDir: plainExtra, Directory: plainExtra},
		},
	}) {
		t.Fatal("expected non-git additional folder to disable isolation")
	}

	// 3. Creating child sessions in repoB and repoC inherits ws_cutark and creates per-repo worktrees.
	sesA, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory: repoA, PlanDirectory: repoA, ParentSessionID: parentInfo.ID,
		Title: "Convoy · web", Isolated: true,
	})
	if err != nil {
		t.Fatalf("create sesA: %v", err)
	}
	sesB, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory: repoB, PlanDirectory: repoA, ParentSessionID: parentInfo.ID,
		Title: "Convoy · app", Isolated: true,
	})
	if err != nil {
		t.Fatalf("create sesB: %v", err)
	}
	sesC, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory: repoC, PlanDirectory: repoA, ParentSessionID: parentInfo.ID,
		Title: "Convoy · addon", Isolated: true,
	})
	if err != nil {
		t.Fatalf("create sesC: %v", err)
	}
	recA, _ := svc.Store().Get(sesA)
	recB, _ := svc.Store().Get(sesB)
	recC, _ := svc.Store().Get(sesC)

	if recB.ProjectID != "ws_cutark" || recC.ProjectID != "ws_cutark" {
		t.Fatalf("child sessions in additional folders must inherit parent ProjectID ws_cutark, got B=%q C=%q", recB.ProjectID, recC.ProjectID)
	}
	if !strings.HasPrefix(recB.WorktreePath, filepath.Join(repoB, ".hoxi", "worktrees")) {
		t.Fatalf("sesB worktree must live under repoB, got %q", recB.WorktreePath)
	}
	if !strings.HasPrefix(recC.WorktreePath, filepath.Join(repoC, ".hoxi", "worktrees")) {
		t.Fatalf("sesC worktree must live under repoC, got %q", recC.WorktreePath)
	}

	// 4. Child session prerequisite merge MUST reject cross-repo sources even within the same workspace.
	if err := backend.Merge(sesB, []string{sesA}); err == nil || !strings.Contains(err.Error(), "different project") {
		t.Fatalf("child prerequisite merge across repos must fail, got %v", err)
	}

	// 5. Final merge into parent session atomically merges BOTH repoA and repoB!
	if err := os.WriteFile(filepath.Join(recA.WorktreePath, "web.txt"), []byte("LINE1\nline2\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recB.WorktreePath, "app.txt"), []byte("ALPHA\nbeta\ngamma\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := backend.Merge(parentInfo.ID, []string{sesA, sesB}); err != nil {
		t.Fatalf("multi-root Merge failed: %v", err)
	}
	gotA, _ := os.ReadFile(filepath.Join(repoA, "web.txt"))
	gotB, _ := os.ReadFile(filepath.Join(repoB, "app.txt"))
	if string(gotA) != "LINE1\nline2\nline3\n" {
		t.Fatalf("repoA web.txt = %q", string(gotA))
	}
	if string(gotB) != "ALPHA\nbeta\ngamma\n" {
		t.Fatalf("repoB app.txt = %q", string(gotB))
	}

	// 6. Unauthorized repo outside workspace profile MUST still be rejected on Merge.
	sesUnauth, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory: repoUnauthorized, Title: "External", Isolated: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.Merge(parentInfo.ID, []string{sesUnauth}); err == nil || !strings.Contains(err.Error(), "different project") {
		t.Fatalf("unauthorized repo merge must fail, got %v", err)
	}

	// 7. Atomic rollback across repos when repoB hits a merge conflict.
	sesA2, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory: repoA, PlanDirectory: repoA, ParentSessionID: parentInfo.ID,
		Title: "Convoy · web2", Isolated: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sesB2, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory: repoB, PlanDirectory: repoA, ParentSessionID: parentInfo.ID,
		Title: "Convoy · app2", Isolated: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	recA2, _ := svc.Store().Get(sesA2)
	recB2, _ := svc.Store().Get(sesB2)
	if err := os.WriteFile(filepath.Join(recA2.WorktreePath, "web.txt"), []byte("LINE1\nline2\nLINE3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recB2.WorktreePath, "app.txt"), []byte("CONFLICT\nbeta\ngamma\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := backend.Merge(parentInfo.ID, []string{sesA2, sesB2}); !errors.Is(err, worktree.ErrMergeConflict) {
		t.Fatalf("expected ErrMergeConflict on repoB conflict, got %v", err)
	}
	gotAAfterRollback, _ := os.ReadFile(filepath.Join(repoA, "web.txt"))
	if string(gotAAfterRollback) != "LINE1\nline2\nline3\n" {
		t.Fatalf("repoA must roll back when repoB conflicts, got %q", string(gotAAfterRollback))
	}
}
