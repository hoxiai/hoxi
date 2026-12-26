package gateway

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/orchestration"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/worktree"
)

type concurrentCommitConvoyEngine struct {
	mu           sync.Mutex
	parentID     string
	taskAStarted chan struct{}
	taskARelease chan struct{}
	parentTurns  []runner.NativeTurnRequest
	parentErr    error
}

func (e *concurrentCommitConvoyEngine) RunTurn(ctx context.Context, req runner.NativeTurnRequest) error {
	e.mu.Lock()
	isParent := req.SessionID == e.parentID
	parentErr := e.parentErr
	if isParent {
		e.parentTurns = append(e.parentTurns, req)
	}
	e.mu.Unlock()

	if isParent {
		if parentErr != nil {
			req.Emit(runner.NativeEvent{Kind: "error", ErrorText: parentErr.Error()})
			req.Emit(runner.NativeEvent{Kind: "turn_finish", Finish: "error"})
			return parentErr
		}
		req.Emit(runner.NativeEvent{Kind: "text_end", Text: "parent resolved conflict"})
		req.Emit(runner.NativeEvent{Kind: "turn_finish", Finish: "stop"})
		return nil
	}

	switch {
	case strings.Contains(req.UserPrompt, "edit shared footer"):
		select {
		case <-e.taskAStarted:
		default:
			close(e.taskAStarted)
		}
		select {
		case <-e.taskARelease:
		case <-ctx.Done():
			return ctx.Err()
		}
		if err := os.WriteFile(filepath.Join(req.WorktreeDir, "footer.vue"), []byte("line1\nfrom-subtask-a\nline3\n"), 0o644); err != nil {
			return err
		}
		req.Emit(runner.NativeEvent{Kind: "text_end", Text: "Updated footer.vue in task-a"})
	case strings.Contains(req.UserPrompt, "build and verify"):
		content, err := os.ReadFile(filepath.Join(req.WorktreeDir, "footer.vue"))
		if err != nil {
			return err
		}
		if !strings.Contains(string(content), "from-subtask-a") {
			return errors.New("task-b did not receive task-a footer changes")
		}
		if err := os.WriteFile(filepath.Join(req.WorktreeDir, "dist.css"), []byte("compiled\n"), 0o644); err != nil {
			return err
		}
		req.Emit(runner.NativeEvent{Kind: "text_end", Text: "Built dist.css after verifying footer.vue"})
	default:
		req.Emit(runner.NativeEvent{Kind: "text_end", Text: "done"})
	}
	req.Emit(runner.NativeEvent{Kind: "turn_finish", Finish: "stop"})
	return nil
}

func (e *concurrentCommitConvoyEngine) Summarize(context.Context, string, string, string) (string, error) {
	return "summary", nil
}

// TestConvoyPinnedBaseCommitSurvivesConcurrentMainBranchCommit reproduces the
// haodiaoyu failure mode: a concurrent session advances main HEAD while task-a
// is running. Dependent task-b must still branch from the convoy's pinned base
// commit, combine task-a cleanly, run to completion, and then surface the real
// main-branch conflict to the parent session while tracking its wrap-up turn.
func TestConvoyPinnedBaseCommitSurvivesConcurrentMainBranchCommit(t *testing.T) {
	repo := t.TempDir()
	convoyTestGit(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "footer.vue"), []byte("line1\nbase-footer\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	convoyTestGit(t, repo, "add", ".")
	convoyTestGit(t, repo, "commit", "-q", "-m", "c1-base")
	baseCommit := worktree.HeadCommit(repo)
	if baseCommit == "" {
		t.Fatal("expected non-empty base commit")
	}

	svc := runner.NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	ctx := context.Background()
	parentInfo, _, err := svc.CreateConversation(ctx, runner.CreateSessionRequest{
		Title:       "Main Task",
		Directory:   repo,
		Runtime:     string(runner.RuntimeNative),
		Mode:        "build",
		ProviderID:  "anthropic",
		ModelID:     "claude-sonnet-4-5",
		SandboxMode: "local",
	}, repo)
	if err != nil {
		t.Fatalf("create parent session: %v", err)
	}

	eng := &concurrentCommitConvoyEngine{
		parentID:     parentInfo.ID,
		taskAStarted: make(chan struct{}),
		taskARelease: make(chan struct{}),
	}
	svc.SetNativeEngine(eng)

	orch := orchestration.NewService(convoySessions{runner: svc})
	plan, err := orch.Create(orchestration.PlanRequest{
		Directory:       repo,
		ParentSessionID: parentInfo.ID,
		Title:           "Site declutter",
		Concurrency:     2,
		Tasks: []orchestration.TaskSpec{
			{ID: "chrome", Title: "Declutter footer", Prompt: "edit shared footer"},
			{ID: "verify", Title: "Build & verify", Prompt: "build and verify", DependsOn: []string{"chrome"}},
		},
	})
	if err != nil {
		t.Fatalf("create convoy: %v", err)
	}
	if plan.BaseCommits[plan.Directory] != baseCommit {
		t.Fatalf("plan BaseCommits = %v, want %s", plan.BaseCommits, baseCommit)
	}

	select {
	case <-eng.taskAStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("task-a never started")
	}

	// Simulate a concurrent session committing an overlapping change to main.
	if err := os.WriteFile(filepath.Join(repo, "footer.vue"), []byte("line1\nfrom-concurrent-main-commit\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	convoyTestGit(t, repo, "add", "footer.vue")
	convoyTestGit(t, repo, "commit", "-q", "-m", "c2-concurrent-audit-fix")
	close(eng.taskARelease)

	deadline := time.Now().Add(30 * time.Second)
	var settled orchestration.Plan
	for time.Now().Before(deadline) {
		if cur, ok := orch.Get(plan.ID); ok &&
			cur.FinalizeStatus == orchestration.FinalizeDispatched &&
			cur.FinalizeTurnStatus == orchestration.FinalizeTurnCompleted {
			settled = cur
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if settled.Status != orchestration.StatusSucceeded {
		cur, _ := orch.Get(plan.ID)
		t.Fatalf("dependent task should succeed on pinned base commit instead of failing prerequisite merge, got %+v", cur)
	}
	if settled.MergedAt != 0 || !strings.Contains(settled.MergeError, "merge conflict") {
		t.Fatalf("expected final auto-merge conflict against c2 on main, got mergedAt=%d mergeError=%q", settled.MergedAt, settled.MergeError)
	}
	if settled.FinalizeTurnStatus != orchestration.FinalizeTurnCompleted || settled.FinalizeCompletedAt == 0 || settled.FinalizeMessageID == "" {
		t.Fatalf("expected completed parent wrap-up turn tracking, got %+v", settled)
	}

	eng.mu.Lock()
	turns := append([]runner.NativeTurnRequest(nil), eng.parentTurns...)
	eng.mu.Unlock()
	if len(turns) != 1 {
		t.Fatalf("expected 1 parent conflict-resolution turn, got %d", len(turns))
	}
	if !strings.Contains(turns[0].UserPrompt, "<convoy_merge_conflict>") ||
		!strings.Contains(turns[0].UserPrompt, "NEVER blindly overwrite workspace files") {
		t.Fatalf("unexpected parent conflict prompt:\n%s", turns[0].UserPrompt)
	}
}

func TestConvoyParentWrapUpFailureRecordsFinalizeTurnFailed(t *testing.T) {
	repo := t.TempDir()
	convoyTestGit(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	convoyTestGit(t, repo, "add", ".")
	convoyTestGit(t, repo, "commit", "-q", "-m", "base")

	svc := runner.NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	ctx := context.Background()
	parentInfo, _, err := svc.CreateConversation(ctx, runner.CreateSessionRequest{
		Title: "Main", Directory: repo, Runtime: string(runner.RuntimeNative),
		Mode: "build", ProviderID: "anthropic", ModelID: "claude-sonnet-4-5", SandboxMode: "local",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}
	eng := &concurrentCommitConvoyEngine{
		parentID:     parentInfo.ID,
		taskAStarted: make(chan struct{}),
		taskARelease: make(chan struct{}),
		parentErr:    errors.New("quota exceeded on parent"),
	}
	close(eng.taskARelease)
	svc.SetNativeEngine(eng)

	orch := orchestration.NewService(convoySessions{runner: svc})
	plan, err := orch.Create(orchestration.PlanRequest{
		Directory:       repo,
		ParentSessionID: parentInfo.ID,
		Title:           "Failing wrap-up",
		Tasks:           []orchestration.TaskSpec{{ID: "t1", Prompt: "simple step"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if cur, ok := orch.Get(plan.ID); ok && cur.FinalizeTurnStatus == orchestration.FinalizeTurnFailed {
			if !strings.Contains(cur.FinalizeTurnError, "quota exceeded on parent") || cur.FinalizeCompletedAt == 0 {
				t.Fatalf("unexpected failed turn details: %+v", cur)
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	cur, _ := orch.Get(plan.ID)
	t.Fatalf("expected FinalizeTurnFailed, got %+v", cur)
}

func TestConvoyCreateSessionRejectsInvalidBaseCommit(t *testing.T) {
	repo := t.TempDir()
	convoyTestGit(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	convoyTestGit(t, repo, "add", ".")
	convoyTestGit(t, repo, "commit", "-q", "-m", "base")

	svc := runner.NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)

	_, status, err := svc.CreateConversation(context.Background(), runner.CreateSessionRequest{
		Title:       "Bad Base",
		Directory:   repo,
		Runtime:     string(runner.RuntimeNative),
		SandboxMode: "worktree",
		BaseCommit:  "--upload-pack=evil",
	}, repo)
	if err == nil || status != http.StatusBadRequest {
		t.Fatalf("expected 400 error for invalid BaseCommit, got status=%d err=%v", status, err)
	}
}
