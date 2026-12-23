package gateway

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/orchestration"
	"github.com/hoxiai/hoxi/internal/runner"
)

func convoyTestGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=hoxi-test", "GIT_AUTHOR_EMAIL=test@hoxi.local",
		"GIT_COMMITTER_NAME=hoxi-test", "GIT_COMMITTER_EMAIL=test@hoxi.local",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// TestConvoySessionsIsolateTasksAndMergePrerequisites drives the gateway's
// orchestration backend against a real runner and git repository.
func TestConvoySessionsIsolateTasksAndMergePrerequisites(t *testing.T) {
	repo := t.TempDir()
	convoyTestGit(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	convoyTestGit(t, repo, "add", ".")
	convoyTestGit(t, repo, "commit", "-q", "-m", "base")

	var engineIDs atomic.Int32
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/session" && r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"ses_engine_%d"}`, engineIDs.Add(1))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer engine.Close()

	svc := runner.NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	svc.ConfigureOpenCode(engine.URL, "secret")
	backend := convoySessions{runner: svc}

	if !backend.CanIsolate(repo) {
		t.Fatal("a committed git repository should support isolation")
	}
	if backend.CanIsolate(t.TempDir()) {
		t.Fatal("a plain directory must not claim isolation")
	}

	ctx := context.Background()
	req := orchestration.SessionRequest{Directory: repo, Title: "Convoy · a", Provider: "provider", Model: "model", Isolated: true}
	first, err := backend.Create(ctx, req)
	if err != nil {
		t.Fatalf("create first task session: %v", err)
	}
	req.Title = "Convoy · b"
	second, err := backend.Create(ctx, req)
	if err != nil {
		t.Fatalf("create second task session: %v", err)
	}
	firstRec, _ := svc.Store().Get(first)
	secondRec, _ := svc.Store().Get(second)
	if firstRec.WorktreePath == repo || secondRec.WorktreePath == repo || firstRec.WorktreePath == secondRec.WorktreePath {
		t.Fatalf("tasks must run in distinct worktrees: %q %q", firstRec.WorktreePath, secondRec.WorktreePath)
	}

	if err := os.WriteFile(filepath.Join(firstRec.WorktreePath, "app.txt"), []byte("one\nTWO\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := backend.Merge(second, []string{first}); err != nil {
		t.Fatalf("merge prerequisite: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(secondRec.WorktreePath, "app.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "one\nTWO\nthree\n" {
		t.Fatalf("dependent worktree did not receive prerequisite changes: %q", got)
	}
	if main, _ := os.ReadFile(filepath.Join(repo, "app.txt")); string(main) != "one\ntwo\nthree\n" {
		t.Fatalf("convoy changes leaked into the main checkout: %q", main)
	}

	// Verify inheriting parent session provider/model and merging into a local parent session.
	parentInfo, _, err := svc.CreateConversation(ctx, runner.CreateSessionRequest{
		Title:       "Parent Local Session",
		Directory:   repo,
		Runtime:     "opencode",
		Mode:        "build",
		ProviderID:  "deepseek",
		ModelID:     "deepseek-chat",
		SandboxMode: "local",
	}, repo)
	if err != nil {
		t.Fatalf("create parent session: %v", err)
	}
	inheritedID, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory:       repo,
		ParentSessionID: parentInfo.ID,
		Title:           "Convoy · inherited",
		Provider:        "hoxi-auto",
		Model:           "free",
		Isolated:        true,
	})
	if err != nil {
		t.Fatalf("create inherited task session: %v", err)
	}
	inheritedRec, ok := svc.Store().Get(inheritedID)
	if !ok {
		t.Fatal("inherited session record missing")
	}
	if inheritedRec.ProviderID != "deepseek" || inheritedRec.ModelID != "deepseek-chat" {
		t.Fatalf("expected inherited provider/model deepseek/deepseek-chat, got %q/%q", inheritedRec.ProviderID, inheritedRec.ModelID)
	}
	if inheritedRec.ParentID != parentInfo.ID {
		t.Fatalf("expected inherited session ParentID %q, got %q", parentInfo.ID, inheritedRec.ParentID)
	}
	if err := backend.Merge(parentInfo.ID, []string{second}); err != nil {
		t.Fatalf("merge convoy task into local parent session: %v", err)
	}
	if main, _ := os.ReadFile(filepath.Join(repo, "app.txt")); string(main) != "one\nTWO\nthree\n" {
		t.Fatalf("expected merged changes in local parent checkout, got %q", main)
	}
}

func TestConvoyTopLevelDefaultsToNativeWithoutOpenCodeDaemon(t *testing.T) {
	repo := t.TempDir()
	svc := runner.NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	backend := convoySessions{runner: svc}

	ctx := context.Background()
	id, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory: repo,
		Title:     "Convoy · native default",
		Provider:  "hoxi-auto",
		Model:     "free",
	})
	if err != nil {
		t.Fatalf("create top-level convoy session without OpenCode daemon: %v", err)
	}
	rec, ok := svc.Store().Get(id)
	if !ok {
		t.Fatalf("session record %q missing", id)
	}
	if rec.Runtime != string(runner.RuntimeNative) {
		t.Fatalf("expected Runtime=%q without OpenCode daemon, got %q", runner.RuntimeNative, rec.Runtime)
	}
	if rec.ProviderID != "auto" {
		t.Fatalf("expected ProviderID=\"auto\" for native hoxi-auto convoy task, got %q", rec.ProviderID)
	}
}

type convoyNativeFakeEngine struct {
	mu           sync.Mutex
	parentID     string
	parentHold   chan struct{}
	parentActive chan struct{}
	parentTurns  []runner.NativeTurnRequest
}

func (e *convoyNativeFakeEngine) RunTurn(ctx context.Context, req runner.NativeTurnRequest) error {
	e.mu.Lock()
	isParent := req.SessionID == e.parentID
	hold := e.parentHold
	activeCh := e.parentActive
	if isParent {
		e.parentTurns = append(e.parentTurns, req)
		e.parentHold = nil
	}
	e.mu.Unlock()

	if isParent && hold != nil {
		if activeCh != nil {
			select {
			case <-activeCh:
			default:
				close(activeCh)
			}
		}
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
		req.Emit(runner.NativeEvent{Kind: "text_end", Text: "parent active turn done"})
		req.Emit(runner.NativeEvent{Kind: "turn_finish", Finish: "stop"})
		return nil
	}

	if !isParent {
		switch {
		case strings.Contains(req.UserPrompt, "write file a"):
			if err := os.WriteFile(filepath.Join(req.WorktreeDir, "a.txt"), []byte("from-a\n"), 0o644); err != nil {
				return err
			}
			req.Emit(runner.NativeEvent{Kind: "text_end", Text: "Created a.txt"})
		case strings.Contains(req.UserPrompt, "write file b"):
			if err := os.WriteFile(filepath.Join(req.WorktreeDir, "b.txt"), []byte("from-b\n"), 0o644); err != nil {
				return err
			}
			req.Emit(runner.NativeEvent{Kind: "text_end", Text: "Created b.txt"})
		case strings.Contains(req.UserPrompt, "conflict edit a"):
			if err := os.WriteFile(filepath.Join(req.WorktreeDir, "shared.txt"), []byte("line-from-a\n"), 0o644); err != nil {
				return err
			}
			req.Emit(runner.NativeEvent{Kind: "text_end", Text: "Edited shared.txt (A)"})
		case strings.Contains(req.UserPrompt, "conflict edit b"):
			if err := os.WriteFile(filepath.Join(req.WorktreeDir, "shared.txt"), []byte("line-from-b\n"), 0o644); err != nil {
				return err
			}
			req.Emit(runner.NativeEvent{Kind: "text_end", Text: "Edited shared.txt (B)"})
		default:
			req.Emit(runner.NativeEvent{Kind: "text_end", Text: "subtask done"})
		}
		req.Emit(runner.NativeEvent{Kind: "turn_finish", Finish: "stop"})
		return nil
	}

	req.Emit(runner.NativeEvent{Kind: "text_end", Text: "main task wrapped up"})
	req.Emit(runner.NativeEvent{Kind: "turn_finish", Finish: "stop"})
	return nil
}

func (e *convoyNativeFakeEngine) Summarize(context.Context, string, string, string) (string, error) {
	return "summary", nil
}

func TestConvoyAutoFinalizeMergesAndWakesParentSession(t *testing.T) {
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

	parentHold := make(chan struct{})
	engine := &convoyNativeFakeEngine{
		parentID:     parentInfo.ID,
		parentHold:   parentHold,
		parentActive: make(chan struct{}),
	}
	svc.SetNativeEngine(engine)

	// Hold the parent session busy while subtasks execute and finish.
	parentActiveDone := make(chan error, 1)
	go func() {
		_, err := svc.RunPromptAndWait(ctx, parentInfo.ID, runner.PromptRequest{
			Text:  "keep chatting in main thread",
			Agent: "build",
		})
		parentActiveDone <- err
	}()
	select {
	case <-engine.parentActive:
	case <-time.After(3 * time.Second):
		t.Fatal("parent active turn did not start")
	}

	orch := orchestration.NewService(convoySessions{runner: svc})
	plan, err := orch.Create(orchestration.PlanRequest{
		Directory:       repo,
		ParentSessionID: parentInfo.ID,
		Title:           "Parallel file writes",
		Concurrency:     2,
		Tasks: []orchestration.TaskSpec{
			{ID: "task-a", Title: "Write A", Prompt: "write file a"},
			{ID: "task-b", Title: "Write B", Prompt: "write file b"},
		},
	})
	if err != nil {
		t.Fatalf("create convoy plan: %v", err)
	}

	// Wait until all subtasks finish while parent is still busy.
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if cur, ok := orch.Get(plan.ID); ok && cur.Status == orchestration.StatusSucceeded {
			if cur.FinalizeStatus != orchestration.FinalizePending {
				t.Fatalf("expected FinalizePending while parent is busy, got %#v", cur)
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	// Subtask files must NOT be merged into the busy parent workspace yet.
	if _, err := os.Stat(filepath.Join(repo, "a.txt")); err == nil {
		t.Fatal("subtask file a.txt leaked into busy parent checkout before idle")
	}

	// Finish the active user turn in parent session; auto-finalize should now
	// merge both worktrees and wake the parent session for wrap-up.
	close(parentHold)
	if err := <-parentActiveDone; err != nil {
		t.Fatalf("parent active turn failed: %v", err)
	}

	deadline = time.Now().Add(5 * time.Second)
	var settled orchestration.Plan
	for time.Now().Before(deadline) {
		if cur, ok := orch.Get(plan.ID); ok && cur.FinalizeStatus == orchestration.FinalizeDispatched {
			settled = cur
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if settled.FinalizeStatus != orchestration.FinalizeDispatched || settled.MergedAt == 0 {
		cur, _ := orch.Get(plan.ID)
		t.Fatalf("convoy did not auto-merge and finalize parent session: %#v", cur)
	}
	if err := svc.WaitSessionIdle(ctx, parentInfo.ID); err != nil {
		t.Fatalf("WaitSessionIdle after wrap-up: %v", err)
	}

	// Verify both isolated leaf worktree files merged into parent's main checkout.
	if gotA, err := os.ReadFile(filepath.Join(repo, "a.txt")); err != nil || string(gotA) != "from-a\n" {
		t.Fatalf("merged a.txt = %q, err=%v", gotA, err)
	}
	if gotB, err := os.ReadFile(filepath.Join(repo, "b.txt")); err != nil || string(gotB) != "from-b\n" {
		t.Fatalf("merged b.txt = %q, err=%v", gotB, err)
	}

	// Verify the parent session ran a 2nd turn with the wrap-up prompt and its own model.
	engine.mu.Lock()
	turns := append([]runner.NativeTurnRequest(nil), engine.parentTurns...)
	engine.mu.Unlock()
	if len(turns) != 2 {
		t.Fatalf("expected 2 parent turns (active + wrap-up), got %d", len(turns))
	}
	wrapUp := turns[1]
	if wrapUp.ProviderID != "anthropic" || wrapUp.ModelID != "claude-sonnet-4-5" {
		t.Fatalf("wrap-up turn model = %s/%s, want anthropic/claude-sonnet-4-5", wrapUp.ProviderID, wrapUp.ModelID)
	}
	if !strings.Contains(wrapUp.UserPrompt, "were merged") ||
		!strings.Contains(wrapUp.UserPrompt, "Created a.txt") ||
		!strings.Contains(wrapUp.UserPrompt, "Created b.txt") {
		t.Fatalf("unexpected wrap-up prompt:\n%s", wrapUp.UserPrompt)
	}

	// Both source worktrees still contain uncommitted results. A successful copy
	// is not a license to discard the originals or their transcripts.
	for _, task := range settled.Tasks {
		wtDir := filepath.Join(repo, ".hoxi", "worktrees", task.SessionID)
		if _, statErr := os.Stat(wtDir); statErr != nil {
			t.Fatalf("expected dirty subtask worktree %q to be retained, statErr=%v", wtDir, statErr)
		}
		if out, refErr := exec.Command("git", "-C", repo, "show-ref", "--verify", "refs/heads/hoxi/"+task.SessionID).CombinedOutput(); refErr != nil {
			t.Fatalf("expected temporary branch hoxi/%s to be retained: %s (%v)", task.SessionID, out, refErr)
		}
		rec, ok := svc.Store().Get(task.SessionID)
		if !ok {
			t.Fatalf("merged subtask session %q disappeared from store", task.SessionID)
		}
		if rec.SandboxModeValue() != "worktree" || rec.Branch != "hoxi/"+task.SessionID {
			t.Fatalf("merged subtask %q lost its sandbox: mode=%q branch=%q", task.SessionID, rec.SandboxMode, rec.Branch)
		}
		recDir, _ := filepath.EvalSymlinks(rec.WorktreePath)
		canonicalWorktree, _ := filepath.EvalSymlinks(wtDir)
		if filepath.Clean(recDir) != filepath.Clean(canonicalWorktree) {
			t.Fatalf("merged subtask %q WorktreePath = %q, want %q", task.SessionID, recDir, canonicalWorktree)
		}
		if len(rec.Turns) < 2 {
			t.Fatalf("merged subtask %q lost conversation turns: %+v", task.SessionID, rec.Turns)
		}
		rawPage, ok := svc.Store().MarshalTurnsPage(task.SessionID, runner.HistoryPage{Limit: 50})
		if !ok || !strings.Contains(string(rawPage), task.Summary) {
			t.Fatalf("merged subtask %q transcript page missing summary %q: ok=%v raw=%s", task.SessionID, task.Summary, ok, rawPage)
		}
	}
}

func TestConvoyMergeConflictPreservesWorktreesAndBranches(t *testing.T) {
	repo := t.TempDir()
	convoyTestGit(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "shared.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	convoyTestGit(t, repo, "add", ".")
	convoyTestGit(t, repo, "commit", "-q", "-m", "base")

	svc := runner.NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	ctx := context.Background()
	parentInfo, _, err := svc.CreateConversation(ctx, runner.CreateSessionRequest{
		Title:       "Conflict Parent",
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
	engine := &convoyNativeFakeEngine{parentID: parentInfo.ID}
	svc.SetNativeEngine(engine)

	orch := orchestration.NewService(convoySessions{runner: svc})
	plan, err := orch.Create(orchestration.PlanRequest{
		Directory:       repo,
		ParentSessionID: parentInfo.ID,
		Title:           "Conflicting edits",
		Concurrency:     2,
		Tasks: []orchestration.TaskSpec{
			{ID: "task-a", Title: "Edit A", Prompt: "conflict edit a"},
			{ID: "task-b", Title: "Edit B", Prompt: "conflict edit b"},
		},
	})
	if err != nil {
		t.Fatalf("create convoy plan: %v", err)
	}

	deadline := time.Now().Add(30 * time.Second)
	var settled orchestration.Plan
	for time.Now().Before(deadline) {
		if cur, ok := orch.Get(plan.ID); ok && cur.FinalizeStatus == orchestration.FinalizeDispatched {
			settled = cur
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if settled.FinalizeStatus != orchestration.FinalizeDispatched || settled.MergedAt != 0 || settled.MergeError == "" {
		cur, _ := orch.Get(plan.ID)
		t.Fatalf("expected conflict handoff without merge, got %#v", cur)
	}
	if err := svc.WaitSessionIdle(ctx, parentInfo.ID); err != nil {
		t.Fatalf("WaitSessionIdle: %v", err)
	}

	// On merge conflict, subtask worktrees and branches MUST be preserved for resolution.
	for _, task := range settled.Tasks {
		wtDir := filepath.Join(repo, ".hoxi", "worktrees", task.SessionID)
		if _, statErr := os.Stat(wtDir); statErr != nil {
			t.Fatalf("conflict subtask worktree %q was deleted unexpectedly: %v", wtDir, statErr)
		}
		if out, refErr := exec.Command("git", "-C", repo, "show-ref", "--verify", "refs/heads/hoxi/"+task.SessionID).CombinedOutput(); refErr != nil {
			t.Fatalf("conflict subtask branch hoxi/%s was deleted unexpectedly: %v %s", task.SessionID, refErr, out)
		}
		rec, ok := svc.Store().Get(task.SessionID)
		if !ok || rec.SandboxModeValue() != "worktree" || len(rec.Turns) < 2 {
			t.Fatalf("conflict subtask %q record unexpected: ok=%v mode=%q turns=%d", task.SessionID, ok, rec.SandboxMode, len(rec.Turns))
		}
	}
}

func TestConvoyTaskAgentPersistedAndDedicatedModelApplied(t *testing.T) {
	repo := t.TempDir()
	agentsDir := filepath.Join(repo, ".hoxi", "agents")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	agentMD := `---
description: Dedicated security reviewer
mode: subagent
model: openai/gpt-5.4-mini
permission:
  edit: deny
---
Review security diffs only.
`
	if err := os.WriteFile(filepath.Join(agentsDir, "sec-review.md"), []byte(agentMD), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(repo, ".hoxi", "models.json"),
		[]byte(`{"agent":{"scout":{"disable":true}}}`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	svc := runner.NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	backend := convoySessions{runner: svc}
	ctx := context.Background()

	// 1. Delegatable subagent persists Agent and uses its dedicated model on Native runtime.
	id, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory: repo,
		Title:     "Convoy · sec-review",
		Mode:      "sec-review",
		Agent:     "sec-review",
		Provider:  "anthropic",
		Model:     "claude-sonnet-4-6",
	})
	if err != nil {
		t.Fatalf("create sec-review convoy session: %v", err)
	}
	rec, ok := svc.Store().Get(id)
	if !ok {
		t.Fatal("sec-review session missing")
	}
	if rec.Agent != "sec-review" {
		t.Fatalf("rec.Agent = %q, want sec-review", rec.Agent)
	}
	if rec.ProviderID != "openai" || rec.ModelID != "gpt-5.4-mini" {
		t.Fatalf("expected dedicated subagent model openai/gpt-5.4-mini, got %q/%q", rec.ProviderID, rec.ModelID)
	}
	planReq := orchestration.PlanRequest{
		Directory: repo,
		Mode:      "build",
		Provider:  "anthropic",
		Model:     "claude-sonnet-4-6",
	}
	secTurn := backend.buildPromptRequest(id, "Audit auth middleware", planReq)
	if secTurn.Agent != "sec-review" {
		t.Fatalf("buildPromptRequest(sec-review) Agent = %q, want sec-review", secTurn.Agent)
	}
	if secTurn.Model == nil || secTurn.Model.ProviderID != "openai" || secTurn.Model.ModelID != "gpt-5.4-mini" {
		t.Fatalf("buildPromptRequest(sec-review) Model = %+v, want openai/gpt-5.4-mini", secTurn.Model)
	}

	// 2. Primary mode preserves explicit plan provider/model.
	buildID, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory: repo,
		Title:     "Convoy · build",
		Mode:      "build",
		Provider:  "anthropic",
		Model:     "claude-sonnet-4-6",
	})
	if err != nil {
		t.Fatalf("create build convoy session: %v", err)
	}
	buildRec, _ := svc.Store().Get(buildID)
	if buildRec.ProviderID != "anthropic" || buildRec.ModelID != "claude-sonnet-4-6" {
		t.Fatalf("primary mode must keep explicit plan model, got %q/%q", buildRec.ProviderID, buildRec.ModelID)
	}

	// 3. Disabled subagent is rejected fail-closed.
	if _, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory: repo,
		Title:     "Convoy · disabled scout",
		Mode:      "scout",
		Agent:     "scout",
		Provider:  "anthropic",
		Model:     "claude-sonnet-4-6",
	}); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected disabled subagent error, got %v", err)
	}

	// 4. Unknown and primary-only agents are rejected fail-closed.
	if _, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory: repo,
		Title:     "Convoy · unknown",
		Agent:     "does-not-exist",
		Provider:  "anthropic",
		Model:     "claude-sonnet-4-6",
	}); err == nil || !strings.Contains(err.Error(), "not available or disabled") {
		t.Fatalf("expected unknown agent error, got %v", err)
	}
	if _, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory: repo,
		Title:     "Convoy · primary-only",
		Agent:     "build",
		Provider:  "anthropic",
		Model:     "claude-sonnet-4-6",
	}); err == nil || !strings.Contains(err.Error(), "cannot be delegated") {
		t.Fatalf("expected primary-only agent rejection, got %v", err)
	}

	// 5. PlanMode="plan" rejects write-capable subagent ("general") but permits read-only ("sec-review").
	if _, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory: repo,
		Title:     "Convoy · writable in plan",
		Agent:     "general",
		PlanMode:  "plan",
		Provider:  "anthropic",
		Model:     "claude-sonnet-4-6",
	}); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("expected plan-mode read-only rejection for general, got %v", err)
	}
	planSecID, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory: repo,
		Title:     "Convoy · read-only in plan",
		Agent:     "sec-review",
		PlanMode:  "plan",
		Provider:  "native",
		Model:     "claude-sonnet-4-6",
	})
	if err != nil {
		t.Fatalf("expected read-only sec-review to succeed in plan mode with provider=native, got %v", err)
	}
	planSecRec, _ := svc.Store().Get(planSecID)
	if planSecRec.ProviderID != "openai" || planSecRec.ModelID != "gpt-5.4-mini" {
		t.Fatalf("provider=native must apply dedicated subagent model openai/gpt-5.4-mini, got %q/%q", planSecRec.ProviderID, planSecRec.ModelID)
	}

	// 6. Project permission.task deny blocks delegated convoy subagent fail-closed.
	if err := os.WriteFile(
		filepath.Join(repo, ".hoxi", "models.json"),
		[]byte(`{"permission":{"task":{"*":"deny"}}}`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory: repo,
		Title:     "Convoy · denied by policy",
		Agent:     "sec-review",
		Provider:  "anthropic",
		Model:     "claude-sonnet-4-6",
	}); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("expected permission.task deny error, got %v", err)
	}

	// 7. External CLI runtimes (antigravity / claude-code) reject explicit subagent delegation fail-closed,
	//    while still permitting non-delegated convoy tasks.
	agyParent, _, err := svc.CreateConversation(ctx, runner.CreateSessionRequest{
		Title:       "AGY Parent",
		Directory:   repo,
		Runtime:     string(runner.RuntimeAntigravity),
		SandboxMode: "local",
	}, repo)
	if err != nil {
		t.Fatalf("create antigravity parent session: %v", err)
	}
	if _, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory:       repo,
		ParentSessionID: agyParent.ID,
		Title:           "Convoy · agy delegated",
		Agent:           "review",
	}); err == nil || !strings.Contains(err.Error(), "only supported on Native and OpenCode") {
		t.Fatalf("expected antigravity convoy subagent delegation rejection, got %v", err)
	}
	if _, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory: repo,
		Title:     "Convoy · claude-code delegated",
		Agent:     "review",
		Provider:  string(runner.RuntimeClaudeCode),
		Model:     "claude-sonnet-4-6",
	}); err == nil || !strings.Contains(err.Error(), "only supported on Native and OpenCode") {
		t.Fatalf("expected claude-code convoy subagent delegation rejection, got %v", err)
	}
	agyPlainID, err := backend.Create(ctx, orchestration.SessionRequest{
		Directory:       repo,
		ParentSessionID: agyParent.ID,
		Title:           "Convoy · agy plain",
	})
	if err != nil {
		t.Fatalf("expected non-delegated antigravity convoy task to succeed, got %v", err)
	}
	if agyRec, ok := svc.Store().Get(agyPlainID); !ok || agyRec.Runtime != string(runner.RuntimeAntigravity) {
		t.Fatalf("unexpected plain antigravity convoy record: ok=%v rec=%+v", ok, agyRec)
	}

	// 8. Convoy concurrency limiter caps inherited and explicit subscription CLI runtimes
	//    while leaving Native/API-key sessions uncapped.
	if got := backend.MaxConcurrency(orchestration.PlanRequest{ParentSessionID: agyParent.ID}); got != orchestration.MaxLocalCLIConcurrency {
		t.Fatalf("MaxConcurrency(inherited antigravity parent) = %d, want %d", got, orchestration.MaxLocalCLIConcurrency)
	}
	if got := backend.MaxConcurrency(orchestration.PlanRequest{ParentSessionID: agyParent.ID, Provider: "auto"}); got != orchestration.MaxLocalCLIConcurrency {
		t.Fatalf("MaxConcurrency(auto + antigravity parent) = %d, want %d", got, orchestration.MaxLocalCLIConcurrency)
	}
	if got := backend.MaxConcurrency(orchestration.PlanRequest{Provider: string(runner.RuntimeAntigravity)}); got != orchestration.MaxLocalCLIConcurrency {
		t.Fatalf("MaxConcurrency(explicit antigravity) = %d, want %d", got, orchestration.MaxLocalCLIConcurrency)
	}
	if got := backend.MaxConcurrency(orchestration.PlanRequest{ParentSessionID: id}); got != 0 {
		t.Fatalf("MaxConcurrency(native parent) = %d, want 0 (uncapped)", got)
	}
	if got := backend.MaxConcurrency(orchestration.PlanRequest{ParentSessionID: agyParent.ID, Provider: string(runner.RuntimeNative)}); got != 0 {
		t.Fatalf("MaxConcurrency(explicit native override) = %d, want 0 (uncapped)", got)
	}
}

type blockingConvoyNativeEngine struct {
	started chan string
	release chan struct{}
}

func (e *blockingConvoyNativeEngine) RunTurn(ctx context.Context, req runner.NativeTurnRequest) error {
	select {
	case e.started <- req.SessionID:
	default:
	}
	req.Emit(runner.NativeEvent{Kind: runner.NativeEventTextEnd, PartID: "text_1", Text: "working..."})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-e.release:
		req.Emit(runner.NativeEvent{Kind: runner.NativeEventTurnFinish, Finish: "stop"})
		return nil
	}
}

func (e *blockingConvoyNativeEngine) Summarize(context.Context, string, string, string) (string, error) {
	return "summary", nil
}

func TestAbortingConvoyTaskSessionCancelsTaskInsteadOfSucceeding(t *testing.T) {
	repo := t.TempDir()
	convoyTestGit(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	convoyTestGit(t, repo, "add", ".")
	convoyTestGit(t, repo, "commit", "-q", "-m", "base")

	svc := runner.NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	eng := &blockingConvoyNativeEngine{started: make(chan string, 2), release: make(chan struct{})}
	defer close(eng.release)
	svc.SetNativeEngine(eng)

	parentInfo, _, err := svc.CreateConversation(context.Background(), runner.CreateSessionRequest{
		Title: "Main", Directory: repo, Runtime: string(runner.RuntimeNative),
		Mode: "build", ProviderID: "anthropic", ModelID: "claude-sonnet-4-5", SandboxMode: "local",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}
	orch := orchestration.NewService(convoySessions{runner: svc})
	plan, err := orch.Create(orchestration.PlanRequest{
		Directory:       repo,
		ParentSessionID: parentInfo.ID,
		Title:           "Stuck subtask",
		Concurrency:     1,
		Tasks:           []orchestration.TaskSpec{{ID: "t1", Prompt: "stuck step"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var taskSessionID string
	select {
	case taskSessionID = <-eng.started:
	case <-time.After(10 * time.Second):
		t.Fatal("convoy task session never started")
	}

	// Stopping the stuck task session directly must cancel the task, never mark it succeeded.
	svc.AbortSession(taskSessionID)

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cur, ok := orch.Get(plan.ID); ok && (cur.Status == orchestration.StatusCancelled || cur.Status == orchestration.StatusFailed || cur.Status == orchestration.StatusSucceeded) {
			if cur.Status != orchestration.StatusCancelled || cur.Tasks[0].Status != orchestration.StatusCancelled {
				t.Fatalf("aborted convoy task must settle as cancelled, got plan=%s task=%+v", cur.Status, cur.Tasks[0])
			}
			if cur.MergedAt != 0 {
				t.Fatalf("aborted convoy task must never auto-merge, mergedAt=%d", cur.MergedAt)
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	cur, _ := orch.Get(plan.ID)
	t.Fatalf("timed out waiting for aborted convoy plan to settle: %+v", cur)
}
