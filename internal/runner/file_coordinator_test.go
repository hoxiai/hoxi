package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/agyhook"
)

type coordTestNativeEngine struct {
	mu   sync.Mutex
	runs map[string]func(ctx context.Context, req NativeTurnRequest) error
}

func (e *coordTestNativeEngine) RunTurn(ctx context.Context, req NativeTurnRequest) error {
	e.mu.Lock()
	fn := e.runs[req.SessionID]
	e.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(ctx, req)
}

func (e *coordTestNativeEngine) Summarize(_ context.Context, _, _, _ string) (string, error) {
	return "", nil
}

func TestFileCoordinatorSerializesConcurrentLocalEditsAndProtectsDifferentFiles(t *testing.T) {
	repo := initTestGitRepo(t)
	sharedFile := filepath.Join(repo, "shared.go")
	otherFile := filepath.Join(repo, "other.go")
	if err := os.WriteFile(sharedFile, []byte("package main\nvar A = 1\nvar B = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherFile, []byte("package main\nvar Other = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	infoA, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime: "native", Directory: repo, SandboxMode: "local", ProviderID: "openai", ModelID: "gpt-5",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}
	infoB, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime: "native", Directory: repo, SandboxMode: "local", ProviderID: "openai", ModelID: "gpt-5",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}
	infoC, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime: "native", Directory: repo, SandboxMode: "local", ProviderID: "openai", ModelID: "gpt-5",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}

	step1Done := make(chan struct{})
	allowStep2 := make(chan struct{})
	bWaitedNotice := make(chan struct{})
	notifyWait := sync.OnceFunc(func() { close(bWaitedNotice) })
	var bFinishedAfterA atomic.Bool
	var aFinished atomic.Bool

	eng := &coordTestNativeEngine{
		runs: map[string]func(ctx context.Context, req NativeTurnRequest) error{
			infoA.ID: func(ctx context.Context, req NativeTurnRequest) error {
				coord1, err := req.CoordinateFileEdit(ctx, []string{sharedFile}, nil)
				if err != nil {
					return err
				}
				if err := os.WriteFile(sharedFile, []byte("package main\nvar A = 2\nvar B = 1\n"), 0o644); err != nil {
					coord1.Release()
					return err
				}
				req.RecordFileEdit([]string{sharedFile})
				coord1.Release()
				close(step1Done)

				select {
				case <-allowStep2:
				case <-ctx.Done():
					return ctx.Err()
				}
				coord2, err := req.CoordinateFileEdit(ctx, []string{sharedFile}, nil)
				if err != nil {
					return err
				}
				if err := os.WriteFile(sharedFile, []byte("package main\nvar A = 3\nvar B = 1\n"), 0o644); err != nil {
					coord2.Release()
					return err
				}
				req.RecordFileEdit([]string{sharedFile})
				coord2.Release()
				aFinished.Store(true)
				return nil
			},
			infoB.ID: func(ctx context.Context, req NativeTurnRequest) error {
				coord, err := req.CoordinateFileEdit(ctx, []string{sharedFile}, func(waitedPath string) {
					if strings.HasSuffix(waitedPath, "shared.go") {
						notifyWait()
					}
				})
				if err != nil {
					return err
				}
				defer coord.Release()
				if aFinished.Load() {
					bFinishedAfterA.Store(true)
				}
				if !coord.Waited || !coord.ModifiedByPeer[sharedFile] {
					t.Errorf("expected session B to wait and see ModifiedByPeer=true, got waited=%v map=%v", coord.Waited, coord.ModifiedByPeer)
				}
				raw, err := os.ReadFile(sharedFile)
				if err != nil {
					return err
				}
				updated := strings.Replace(string(raw), "var B = 1", "var B = 9", 1)
				if err := os.WriteFile(sharedFile, []byte(updated), 0o644); err != nil {
					return err
				}
				req.RecordFileEdit([]string{sharedFile})
				return nil
			},
			infoC.ID: func(ctx context.Context, req NativeTurnRequest) error {
				coord, err := req.CoordinateFileEdit(ctx, []string{otherFile}, func(string) {
					t.Errorf("unrelated file other.go must never wait on shared.go")
				})
				if err != nil {
					return err
				}
				defer coord.Release()
				if coord.Waited {
					t.Errorf("expected zero wait on other.go")
				}
				if err := os.WriteFile(otherFile, []byte("package main\nvar Other = 99\n"), 0o644); err != nil {
					return err
				}
				req.RecordFileEdit([]string{otherFile})
				return nil
			},
		},
	}
	svc.SetNativeEngine(eng)

	var wg sync.WaitGroup
	errCh := make(chan error, 3)
	ctx, cancel := context.WithTimeout(t.Context(), 3*runTestTurnTimeout())
	defer func() {
		cancel()
		wg.Wait()
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := svc.RunPromptAndWait(ctx, infoA.ID, PromptRequest{Text: "edit shared in 2 steps"})
		errCh <- err
	}()

	select {
	case <-step1Done:
	case err := <-errCh:
		t.Fatalf("session A exited before acquiring shared.go: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// Unrelated file in session C finishes immediately while session A is still mid-turn!
	if _, err := svc.RunPromptAndWait(ctx, infoC.ID, PromptRequest{Text: "edit other.go"}); err != nil {
		t.Fatalf("session C on unrelated file failed: %v", err)
	}

	// Start session B on shared.go while session A holds the turn lease.
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := svc.RunPromptAndWait(ctx, infoB.ID, PromptRequest{Text: "edit shared"})
		errCh <- err
	}()

	select {
	case <-bWaitedNotice:
	case err := <-errCh:
		t.Fatalf("turn exited before the shared.go wait notice: %v", err)
	case <-time.After(runTestTurnTimeout()):
		t.Fatal("expected session B to emit wait notice while session A owns shared.go lease")
	}

	// Stall watchdog must NOT treat B as stalled while waiting on healthy active A.
	svc.mu.Lock()
	apB := svc.procs[infoB.ID]
	svc.mu.Unlock()
	if apB == nil || !svc.isWaitingOnPeerFileLease(infoB.ID) {
		t.Fatal("expected isWaitingOnPeerFileLease(infoB) to report true while blocked on healthy peer A")
	}

	close(allowStep2)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("concurrent local session turn failed: %v", err)
		}
	}

	if !bFinishedAfterA.Load() {
		t.Fatal("expected session B to acquire shared.go only after session A completed its turn")
	}
	finalBytes, err := os.ReadFile(sharedFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(finalBytes) != "package main\nvar A = 3\nvar B = 9\n" {
		t.Fatalf("expected both sessions' edits preserved sequentially, got:\n%s", string(finalBytes))
	}
}

func TestFileCoordinatorCycleDetectionSubagentInheritanceAndCleanup(t *testing.T) {
	repo := initTestGitRepo(t)
	fileA := filepath.Join(repo, "a.go")
	fileB := filepath.Join(repo, "b.go")
	_ = os.WriteFile(fileA, []byte("package main\n"), 0o644)
	_ = os.WriteFile(fileB, []byte("package main\n"), 0o644)

	svc := NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	s1, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime: "claude-code", Directory: repo, SandboxMode: "local", ModelID: "claude-sonnet-4-5",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}
	s2, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime: "claude-code", Directory: repo, SandboxMode: "local", ModelID: "claude-sonnet-4-5",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}

	// Register active processes for s1 and s2 so turn-scoped leases are retained.
	ap1 := &activeProcess{sessionID: s1.ID, runtime: "claude-code", done: make(chan struct{}), abortCh: make(chan struct{})}
	ap2 := &activeProcess{sessionID: s2.ID, runtime: "claude-code", done: make(chan struct{}), abortCh: make(chan struct{})}
	svc.mu.Lock()
	svc.procs[s1.ID] = ap1
	svc.procs[s2.ID] = ap2
	svc.mu.Unlock()
	svc.beginSessionFileTurn(s1.ID)
	svc.beginSessionFileTurn(s2.ID)

	// 1. s1 claims fileA, s2 claims fileB.
	if ok, reason := svc.acquireHookFileLease(context.Background(), s1.ID, fileA); !ok {
		t.Fatalf("s1 claim fileA failed: %s", reason)
	}
	if ok, reason := svc.acquireHookFileLease(context.Background(), s2.ID, fileB); !ok {
		t.Fatalf("s2 claim fileB failed: %s", reason)
	}

	// 2. Synchronous subagent child of s1 shares s1's lease owner and does NOT block on fileA!
	parentRec, _ := svc.store.Get(s1.ID)
	childInfo, ok := svc.childSessionFactory(parentRec, "claude-sonnet-4-5", "build")(ChildSessionSpec{
		ExternalID: "sub-1", Title: "Subagent",
	})
	if !ok {
		t.Fatal("failed to create subagent child session")
	}
	if ok, reason := svc.acquireHookFileLease(context.Background(), childInfo.ID, fileA); !ok {
		t.Fatalf("expected synchronous subagent child to inherit parent lease on fileA, got deny: %s", reason)
	}

	// 3. AB-BA deadlock cycle: s1 starts waiting on fileB; s2 then requests fileA -> must fail immediately!
	s1Waiting := make(chan struct{})
	s1Done := make(chan bool, 1)
	go func() {
		rel, _, _, lErr := svc.fileCoord.AcquireAndLock(context.Background(), s1.ID, []string{fileB}, 5*time.Second, func(string) {
			close(s1Waiting)
		})
		if rel != nil {
			rel()
		}
		s1Done <- (lErr == nil)
	}()
	<-s1Waiting

	okCycle, reasonCycle := svc.acquireHookFileLease(context.Background(), s2.ID, fileA)
	if okCycle || !strings.Contains(reasonCycle, "concurrent file edit conflict") {
		t.Fatalf("expected AB-BA cycle to be rejected immediately with conflict reason, got ok=%v reason=%q", okCycle, reasonCycle)
	}

	// 4. Releasing s2 unblocks s1 cleanly; deleting s1 leaves zero residual coordinator entries.
	svc.releaseActiveProcess(s2.ID, ap2)
	close(ap2.done)
	if !<-s1Done {
		t.Fatal("expected s1 to unblock and acquire fileB once s2 finished")
	}

	// Verify Claude HTTP PreToolUse hook waits on s1's active lease on fileA and unblocks when s1 aborts.
	svc.SetHookBaseURL("http://127.0.0.1:5410")
	ap3 := &activeProcess{sessionID: s2.ID, runtime: "claude-code", done: make(chan struct{}), abortCh: make(chan struct{})}
	svc.mu.Lock()
	svc.procs[s2.ID] = ap3
	svc.mu.Unlock()
	_, env, revoke := svc.issueClaudeHook("build", s2.ID, "msg_hook_1")
	defer revoke()
	var token string
	for _, kv := range env {
		if strings.HasPrefix(kv, claudeHookTokenEnv+"=") {
			token = strings.TrimPrefix(kv, claudeHookTokenEnv+"=")
		}
	}

	hookDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		body, _ := json.Marshal(map[string]any{
			"tool_name":  "Edit",
			"tool_input": map[string]any{"file_path": fileA},
			"cwd":        repo,
		})
		req := httptest.NewRequest(http.MethodPost, claudeHookPreToolPath, bytes.NewReader(body))
		req.RemoteAddr = "127.0.0.1:55123"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(agyhook.HeaderSession, s2.ID)
		w := httptest.NewRecorder()
		svc.handleClaudeHookPreTool(w, req)
		hookDone <- w
	}()

	deadline := time.Now().Add(2 * time.Second)
	for !svc.isWaitingOnPeerFileLease(s2.ID) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !svc.isWaitingOnPeerFileLease(s2.ID) {
		t.Fatal("expected Claude PreToolUse hook for s2 to wait on s1's active lease")
	}

	svc.AbortSession(s1.ID)
	recW := <-hookDone
	if recW.Code != http.StatusOK || strings.Contains(recW.Body.String(), `"deny"`) {
		t.Fatalf("expected Claude PreToolUse hook to proceed after s1 aborted, got %d %s", recW.Code, recW.Body.String())
	}

	svc.releaseActiveProcess(s1.ID, ap1)
	close(ap1.done)
	svc.releaseActiveProcess(s2.ID, ap3)
	close(ap3.done)
	if err := svc.deleteConversation(context.Background(), s1.ID); err != nil {
		t.Fatalf("deleteConversation s1: %v", err)
	}
	if err := svc.deleteConversation(context.Background(), s2.ID); err != nil {
		t.Fatalf("deleteConversation s2: %v", err)
	}

	svc.fileCoord.mu.Lock()
	leakedOwners := len(svc.fileCoord.ownerTurns)
	leakedLeases := len(svc.fileCoord.leases)
	leakedWaits := len(svc.fileCoord.waitingOn)
	leakedSeqs := len(svc.fileCoord.turnStartSeq)
	svc.fileCoord.mu.Unlock()
	if leakedOwners != 0 || leakedLeases != 0 || leakedWaits != 0 || leakedSeqs != 0 {
		t.Fatalf("expected zero leaked coordinator maps after turn release + session delete, got owners=%d leases=%d waits=%d seqs=%d",
			leakedOwners, leakedLeases, leakedWaits, leakedSeqs)
	}
}

func TestFileCoordinatorDistinguishesAbortedUnmodifiedLeaseFromDirectCLIDiskEdit(t *testing.T) {
	dir := t.TempDir()
	unchangedPath := filepath.Join(dir, "unchanged.go")
	cliEditedPath := filepath.Join(dir, "cli_edited.go")
	_ = os.WriteFile(unchangedPath, []byte("package p\nvar X = 1\n"), 0o644)
	_ = os.WriteFile(cliEditedPath, []byte("package p\nvar Y = 1\n"), 0o644)

	active := map[string]bool{"ses_old": true, "ses_a": true, "ses_b": true}
	var activeMu sync.Mutex
	coord := newFileEditCoordinator(func(id string) bool {
		activeMu.Lock()
		defer activeMu.Unlock()
		return active[id]
	})

	// Historical edit before ses_a / ses_b turns started must NOT trigger false ModifiedByPeer on aborted lease.
	coord.RecordModified("ses_old", []string{unchangedPath})
	coord.ReleaseTurn("ses_old")
	activeMu.Lock()
	active["ses_old"] = false
	activeMu.Unlock()

	coord.BeginTurn("ses_a")
	coord.BeginTurn("ses_b")

	// ses_a claims both files via PreToolUse lease, edits ONLY cliEditedPath directly on disk (without RecordModified), then aborts.
	relA, _, _, err := coord.AcquireAndLock(context.Background(), "ses_a", []string{unchangedPath, cliEditedPath}, time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	relA()
	if err := os.WriteFile(cliEditedPath, []byte("package p\nvar Y = 2 // written by CLI subprocess\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	bWaiting := make(chan struct{})
	type bResult struct {
		waited  bool
		modPeer map[string]bool
		err     error
	}
	resCh := make(chan bResult, 1)
	go func() {
		relB, waited, modPeer, bErr := coord.AcquireAndLock(context.Background(), "ses_b", []string{unchangedPath, cliEditedPath}, 2*time.Second, func(string) {
			select {
			case <-bWaiting:
			default:
				close(bWaiting)
			}
		})
		if relB != nil {
			relB()
		}
		resCh <- bResult{waited: waited, modPeer: modPeer, err: bErr}
	}()

	<-bWaiting
	coord.ReleaseTurn("ses_a")
	got := <-resCh
	if got.err != nil || !got.waited {
		t.Fatalf("expected ses_b to wait and succeed, got waited=%v err=%v", got.waited, got.err)
	}
	if got.modPeer[unchangedPath] {
		t.Fatalf("unchanged.go was NOT modified during ses_b's turn; got false-positive ModifiedByPeer=%v", got.modPeer)
	}
	if !got.modPeer[cliEditedPath] {
		t.Fatalf("cli_edited.go WAS modified on disk by ses_a subprocess while ses_b waited; expected ModifiedByPeer=true, got %v", got.modPeer)
	}
}

func TestFileCoordinatorParallelHookWaitersKeepRefcountAndActivity(t *testing.T) {
	if defaultHookFileLeaseMaxWait < defaultFileLeaseMaxWait {
		t.Fatalf("defaultHookFileLeaseMaxWait=%v must match or exceed defaultFileLeaseMaxWait=%v", defaultHookFileLeaseMaxWait, defaultFileLeaseMaxWait)
	}

	repo := initTestGitRepo(t)
	fileA := filepath.Join(repo, "a.go")
	fileB := filepath.Join(repo, "b.go")
	fileC := filepath.Join(repo, "c.go")
	for _, p := range []string{fileA, fileB, fileC} {
		if err := os.WriteFile(p, []byte("package main\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	svc := NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	s1, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime: "antigravity", Directory: repo, SandboxMode: "local", ModelID: "gemini-3.8-flash-low",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}
	s2, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime: "antigravity", Directory: repo, SandboxMode: "local", ModelID: "gemini-3.8-flash-low",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}

	ap1 := &activeProcess{sessionID: s1.ID, runtime: "antigravity", done: make(chan struct{}), abortCh: make(chan struct{})}
	ap2 := &activeProcess{sessionID: s2.ID, runtime: "antigravity", done: make(chan struct{}), abortCh: make(chan struct{})}
	ap2.stall.lastActivity.Store(1)
	svc.mu.Lock()
	svc.procs[s1.ID] = ap1
	svc.procs[s2.ID] = ap2
	svc.mu.Unlock()
	svc.beginSessionFileTurn(s1.ID)
	svc.beginSessionFileTurn(s2.ID)

	if ok, reason := svc.acquireHookFileLease(context.Background(), s1.ID, fileA); !ok {
		t.Fatalf("s1 claim fileA failed: %s", reason)
	}
	if ok, reason := svc.acquireHookFileLease(context.Background(), s1.ID, fileB); !ok {
		t.Fatalf("s1 claim fileB failed: %s", reason)
	}
	if ok, reason := svc.acquireHookFileLease(context.Background(), s2.ID, fileC); !ok {
		t.Fatalf("s2 claim fileC failed: %s", reason)
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	type leaseRes struct {
		ok     bool
		reason string
	}
	wait1 := make(chan leaseRes, 1)
	wait2 := make(chan leaseRes, 1)
	go func() {
		ok, reason := svc.acquireHookFileLease(ctx1, s2.ID, fileA)
		wait1 <- leaseRes{ok: ok, reason: reason}
	}()
	go func() {
		ok, reason := svc.acquireHookFileLease(context.Background(), s2.ID, fileB)
		wait2 <- leaseRes{ok: ok, reason: reason}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		svc.fileCoord.mu.Lock()
		cnt := svc.fileCoord.waitingOn[s2.ID][s1.ID]
		svc.fileCoord.mu.Unlock()
		if cnt == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	svc.fileCoord.mu.Lock()
	cnt := svc.fileCoord.waitingOn[s2.ID][s1.ID]
	svc.fileCoord.mu.Unlock()
	if cnt != 2 {
		t.Fatalf("expected waitingOn refcount=2 for parallel hook waiters, got %d", cnt)
	}
	if ap2.stall.lastActivity.Load() <= 1 {
		t.Fatal("expected acquireHookFileLease onWait to refresh active process activity timestamp")
	}
	if !svc.isWaitingOnPeerFileLease(s2.ID) {
		t.Fatal("expected isWaitingOnPeerFileLease(s2) to be true while both waiters are blocked")
	}

	// Cancelling one parallel waiter must NOT drop waitingOn for the sibling waiter.
	cancel1()
	if r1 := <-wait1; r1.ok {
		t.Fatalf("expected cancelled waiter 1 to fail, got ok=true")
	}
	if !svc.isWaitingOnPeerFileLease(s2.ID) {
		t.Fatal("expected isWaitingOnPeerFileLease(s2) to remain true while second parallel waiter is still blocked")
	}
	if okCycle, reasonCycle := svc.acquireHookFileLease(context.Background(), s1.ID, fileC); okCycle || !strings.Contains(reasonCycle, "concurrent file edit conflict") {
		t.Fatalf("expected AB-BA cycle detection to remain active for remaining waiter, got ok=%v reason=%q", okCycle, reasonCycle)
	}

	// Releasing s1 unblocks the remaining waiter cleanly and leaves zero waitingOn entries.
	svc.releaseActiveProcess(s1.ID, ap1)
	close(ap1.done)
	if r2 := <-wait2; !r2.ok {
		t.Fatalf("expected second waiter to acquire fileB after s1 finished, got %q", r2.reason)
	}
	if svc.isWaitingOnPeerFileLease(s2.ID) {
		t.Fatal("expected isWaitingOnPeerFileLease(s2) to clear after waiter unblocked")
	}
	svc.releaseActiveProcess(s2.ID, ap2)
	close(ap2.done)
	svc.fileCoord.mu.Lock()
	leakedWaits := len(svc.fileCoord.waitingOn)
	svc.fileCoord.mu.Unlock()
	if leakedWaits != 0 {
		t.Fatalf("expected zero leaked waitingOn entries, got %d", leakedWaits)
	}
}

func TestFileCoordinatorSerializesParallelSiblingSubagentsAndDetectsCycle(t *testing.T) {
	t.Parallel()
	repo := initTestGitRepo(t)
	fileA := filepath.Join(repo, "a.go")
	fileB := filepath.Join(repo, "b.go")
	_ = os.WriteFile(fileA, []byte("package main\n"), 0o644)
	_ = os.WriteFile(fileB, []byte("package main\n"), 0o644)

	svc := NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})
	parent, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime: "claude-code", Directory: repo, SandboxMode: "local", ModelID: "claude-sonnet-4-5",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}
	parentRec, _ := svc.store.Get(parent.ID)
	child1, ok := svc.childSessionFactory(parentRec, "claude-sonnet-4-5", "build")(ChildSessionSpec{
		ExternalID: "agent_sub_1", Title: "Worker 1",
	})
	if !ok {
		t.Fatal("failed to create child1")
	}
	child2, ok := svc.childSessionFactory(parentRec, "claude-sonnet-4-5", "build")(ChildSessionSpec{
		ExternalID: "agent_sub_2", Title: "Worker 2",
	})
	if !ok {
		t.Fatal("failed to create child2")
	}

	ap := &activeProcess{sessionID: parent.ID, runtime: "claude-code", done: make(chan struct{}), abortCh: make(chan struct{})}
	svc.mu.Lock()
	svc.procs[parent.ID] = ap
	svc.mu.Unlock()
	svc.beginSessionFileTurn(parent.ID)
	svc.setChildBusy(child1.ID, true)
	svc.setChildBusy(child2.ID, true)

	// Parent edits fileA first; child1 still inherits parent's lease without blocking.
	if ok, reason := svc.acquireHookFileLease(context.Background(), parent.ID, fileA); !ok {
		t.Fatalf("parent claim fileA failed: %s", reason)
	}
	// Via Claude hook, child1 edits fileA and child2 edits fileB concurrently.
	cred := hookCredential{runtime: string(RuntimeClaudeCode), sessionID: parent.ID, messageID: "msg_sib_1"}
	editCall := func(agentID, target string) (string, string) {
		raw, _ := json.Marshal(map[string]any{"file_path": target})
		return svc.decideClaudeHookCall(httptest.NewRequest(http.MethodPost, "/", nil), cred, claudeHookPayload{
			Cwd:            repo,
			AgentID:        agentID,
			PermissionMode: "acceptEdits",
			HookEventName:  "PreToolUse",
			ToolName:       "Edit",
			ToolUseID:      "tu_" + agentID,
			rawInput:       raw,
		})
	}
	if d, reason := editCall("agent_sub_1", fileA); d == "deny" {
		t.Fatalf("child1 edit fileA unexpectedly denied: %s", reason)
	}
	if d, reason := editCall("agent_sub_2", fileB); d == "deny" {
		t.Fatalf("child2 edit fileB unexpectedly denied: %s", reason)
	}

	// Parallel sibling child2 trying to edit fileA must block until child1 finishes!
	child2Res := make(chan string, 1)
	go func() {
		d, reason := editCall("agent_sub_2", fileA)
		child2Res <- d + "|" + reason
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		svc.subFileCoord.mu.Lock()
		waiting := svc.subFileCoord.waitingOn[child2.ID][child1.ID] > 0
		svc.subFileCoord.mu.Unlock()
		if waiting || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case got := <-child2Res:
		t.Fatalf("sibling child2 bypassed child1's active fileA lease: %q", got)
	default:
	}

	// AB-BA deadlock cycle: while child2 waits on child1 (fileA), child1 requests fileB -> immediate conflict deny!
	if d, reason := editCall("agent_sub_1", fileB); d != "deny" || !strings.Contains(reason, "concurrent file edit conflict") {
		t.Fatalf("expected sibling AB-BA cycle deny, got d=%q reason=%q", d, reason)
	}

	// Nested grandchild of child1 inherits child1's lease on fileA without deadlocking or prematurely releasing it.
	child1Rec, _ := svc.store.Get(child1.ID)
	grandchild, ok := svc.childSessionFactory(child1Rec, "claude-sonnet-4-5", "build")(ChildSessionSpec{
		ExternalID: "agent_grandchild_1", Title: "Grandchild",
	})
	if !ok {
		t.Fatal("failed to create grandchild")
	}
	svc.setChildBusy(grandchild.ID, true)
	if okGC, reasonGC := svc.acquireHookFileLease(context.Background(), grandchild.ID, fileA); !okGC {
		t.Fatalf("expected grandchild to inherit child1 lease on fileA, got deny: %s", reasonGC)
	}
	svc.setChildBusy(grandchild.ID, false)
	select {
	case got := <-child2Res:
		t.Fatalf("grandchild finishing must not prematurely release child1's fileA lease: %q", got)
	default:
	}

	// Once child1 completes (setChildBusy false), child2 unblocks and proceeds!
	svc.setChildBusy(child1.ID, false)
	select {
	case got := <-child2Res:
		if strings.HasPrefix(got, "deny|") {
			t.Fatalf("expected child2 to proceed after child1 completed, got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for child2 to unblock after child1 finished")
	}

	// Clean turn end leaves zero leaked entries in both fileCoord and subFileCoord.
	svc.setChildBusy(child2.ID, false)
	svc.releaseActiveProcess(parent.ID, ap)
	close(ap.done)
	svc.subFileCoord.mu.Lock()
	leakedSub := len(svc.subFileCoord.ownerTurns) + len(svc.subFileCoord.leases) + len(svc.subFileCoord.waitingOn)
	svc.subFileCoord.mu.Unlock()
	if leakedSub != 0 {
		t.Fatalf("expected zero leaked subFileCoord state, got %d", leakedSub)
	}
}

func TestConcurrentLocalSessionNoticeDetectsSameAndNestedDirsOnly(t *testing.T) {
	parentRepo := initTestGitRepo(t)
	nestedRepo := filepath.Join(parentRepo, "site", "themes", "storefront")
	if err := os.MkdirAll(nestedRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	siblingPrefixRepo := parentRepo + "-other"
	if err := os.MkdirAll(siblingPrefixRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(siblingPrefixRepo) })

	svc := NewService(parentRepo, nil, nil, filepath.Join(t.TempDir(), "sessions"))
	infoParent, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime: "native", Directory: parentRepo, SandboxMode: "local", Title: "Theme Split",
		ProviderID: "openai", ModelID: "gpt-5",
	}, parentRepo)
	if err != nil {
		t.Fatal(err)
	}
	infoNested, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime: "native", Directory: nestedRepo, SandboxMode: "local", Title: "Direct Upload",
		ProviderID: "openai", ModelID: "gpt-5",
	}, nestedRepo)
	if err != nil {
		t.Fatal(err)
	}
	infoSibling, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime: "native", Directory: siblingPrefixRepo, SandboxMode: "local", Title: "Unrelated Sibling",
		ProviderID: "openai", ModelID: "gpt-5",
	}, siblingPrefixRepo)
	if err != nil {
		t.Fatal(err)
	}
	infoIsolated, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime: "native", Directory: parentRepo, SandboxMode: "worktree", Title: "Isolated Worktree",
		ProviderID: "openai", ModelID: "gpt-5",
	}, parentRepo)
	if err != nil {
		t.Fatal(err)
	}

	// Mark parentRepo local session and isolated worktree session as active.
	apParent := &activeProcess{sessionID: infoParent.ID, done: make(chan struct{})}
	apIsolated := &activeProcess{sessionID: infoIsolated.ID, done: make(chan struct{})}
	svc.mu.Lock()
	svc.procs[infoParent.ID] = apParent
	svc.procs[infoIsolated.ID] = apIsolated
	svc.mu.Unlock()
	t.Cleanup(func() {
		svc.mu.Lock()
		delete(svc.procs, infoParent.ID)
		delete(svc.procs, infoIsolated.ID)
		svc.mu.Unlock()
	})

	nestedRec, _ := svc.store.Meta(infoNested.ID)
	gotNested := svc.prependConcurrentLocalSessionNotice(nestedRec, []NativeContentBlock{{Type: "text", Text: "implement upload"}}, nil)
	if len(gotNested) != 2 || !strings.Contains(gotNested[0].Text, "<hoxi_concurrent_local_sessions>") ||
		!strings.Contains(gotNested[0].Text, "1 other active Hoxi local-mode session") {
		t.Fatalf("expected nested local session to receive anonymous concurrent notice for parent session, got %+v", gotNested)
	}
	for _, forbidden := range []string{"Theme Split", infoParent.ID, parentRepo, "Isolated Worktree", infoIsolated.ID} {
		if strings.Contains(gotNested[0].Text, forbidden) {
			t.Fatalf("concurrent local notice must not leak peer session metadata %q: %s", forbidden, gotNested[0].Text)
		}
	}

	// Sibling with shared path prefix (/repo vs /repo-other) must NOT be treated as nested.
	siblingRec, _ := svc.store.Meta(infoSibling.ID)
	gotSibling := svc.prependConcurrentLocalSessionNotice(siblingRec, []NativeContentBlock{{Type: "text", Text: "unrelated"}}, nil)
	if len(gotSibling) != 1 || gotSibling[0].Text != "unrelated" {
		t.Fatalf("prefix-colliding sibling must not receive concurrent local notice, got %+v", gotSibling)
	}
}
