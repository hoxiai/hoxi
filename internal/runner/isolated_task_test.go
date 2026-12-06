package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsolatedTaskScopePrecedesApprovalsAndCannotFallBackToCheckout(t *testing.T) {
	base := t.TempDir()
	project := filepath.Join(base, "repo")
	worktree := filepath.Join(project, ".hoxi", "worktrees", "ses_task")
	ref := filepath.Join(base, "reference")
	for _, dir := range []string{worktree, ref} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rec := SessionRecord{ID: "ses_task", Runtime: "native", SandboxMode: "worktree", ProjectDir: project, WorktreePath: worktree, WorktreeWritesOnly: true}
	if err := validateSessionDirectory(rec); err != nil {
		t.Fatal(err)
	}
	for _, dst := range []string{filepath.Join(ref, "main.go"), filepath.Join(project, "main.go")} {
		if _, denied := sessionWriteTargetViolation(rec, ref, dst); !denied {
			t.Fatalf("write outside the task worktree accepted: %s", dst)
		}
	}
	if why, denied := sessionWriteTargetViolation(rec, worktree, filepath.Join(worktree, "main.go")); denied {
		t.Fatalf("worktree edit was denied: %s", why)
	}
	if err := os.Symlink(ref, filepath.Join(worktree, "reference-link")); err == nil {
		if _, denied := sessionWriteTargetViolation(rec, worktree, filepath.Join(worktree, "reference-link", "main.go")); !denied {
			t.Fatal("allowed a worktree link to write into the reference")
		}
	}
	if action, _ := sessionShellPolicyCheck(rec, worktree, "go test ./..."); action != "deny" {
		t.Fatalf("uncertain shell without command sandbox was not denied: %q", action)
	}
	if action, reason := sessionShellPolicyCheck(rec, worktree, `bash "`+filepath.Join(ref, "task.sh")+`"`, ref); action != "deny" || !strings.Contains(reason, "reference folder") {
		t.Fatalf("read-only reference script did not hit the targeted execution guard: %q, %q", action, reason)
	}
	openCode := rec
	openCode.Runtime, openCode.CommandSandbox = "opencode", true
	if _, denied := sessionOpenCodeItemViolation(openCode, worktree, map[string]interface{}{
		"permission": "bash", "patterns": []string{"go test ./..."},
	}); !denied {
		t.Fatal("OpenCode write-capable shell was not denied without the task sandbox")
	}
	local := rec
	local.WorktreePath, local.SandboxMode = project, "local"
	if err := validateSessionDirectory(local); err == nil {
		t.Fatal("task could run in the base checkout")
	}

	svc := NewService(project, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	bin, args, err := svc.confineNativeCommandWithOnDemand(rec, filepath.Join(base, "obsolete.sb"), "echo", []string{"ok"})
	if !errors.Is(err, errIsolatedTaskNeedsCommandSandbox) || bin != "" || len(args) != 0 {
		t.Fatalf("a stale on-demand ticket affected the task profile: %q, %v, %v", bin, args, err)
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(worktree, filepath.Join(base, "detached")); err != nil {
		t.Fatal(err)
	}
	if svc.reconcileRemovedWorktree(rec.ID) {
		t.Fatal("missing task worktree was reconciled to a live checkout")
	}
	current, _ := svc.store.Meta(rec.ID)
	if current.SandboxModeValue() != "worktree" || current.WorktreePath != worktree {
		t.Fatalf("the detached QA session lost its worktree binding: %+v", current)
	}
}

func TestIsolatedTaskDoesNotRefreshScopeWhileBusy(t *testing.T) {
	project := initPathGuardTestRepo(t)
	svc := NewService(project, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	info, _, err := svc.CreateSession(CreateSessionRequest{Directory: project, SandboxMode: "worktree"}, project)
	if err != nil {
		t.Fatal(err)
	}
	active := &activeProcess{done: make(chan struct{})}
	svc.mu.Lock()
	svc.procs[info.ID] = active
	svc.mu.Unlock()
	t.Cleanup(func() { svc.releaseActiveProcess(info.ID, active) })
	_, err = svc.RunIsolatedTaskAndWait(context.Background(), info.ID, IsolatedTaskRequest{
		ProjectDir: project, ReadOnlyPaths: []string{"internal/auth"}, Prompt: PromptRequest{Text: "retry"},
	})
	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("unexpected busy session response: %v", err)
	}
	rec, _ := svc.store.Meta(info.ID)
	if rec.HasPathScope() {
		t.Fatalf("busy session scope changed: %+v", rec)
	}
	// Completing and cancelling a different turn cannot touch the active one.
	svc.abortIsolatedTaskTurn(info.ID, &activeProcess{})
	if active.wasAborted() {
		t.Fatal("a prior task cancelled the next conversation turn")
	}
}
