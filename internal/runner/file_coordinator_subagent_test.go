package runner

import (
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

func TestNativeSubagentsSerializeFileEditsAndPropagatePeerModification(t *testing.T) {
	t.Parallel()
	repo := initTestGitRepo(t)
	fileA := filepath.Join(repo, "a.go")
	fileB := filepath.Join(repo, "b.go")
	if err := os.WriteFile(fileA, []byte("package main\nvar A = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("package main\nvar B = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})
	parent, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime: string(RuntimeNative), Directory: repo, SandboxMode: "local", ModelID: "gpt-5",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}
	parentRec, _ := svc.store.Get(parent.ID)
	child1, ok := svc.childSessionFactory(parentRec, "gpt-5", "build")(ChildSessionSpec{Title: "Native Worker 1"})
	if !ok {
		t.Fatal("failed to create child1")
	}
	child2, ok := svc.childSessionFactory(parentRec, "gpt-5", "build")(ChildSessionSpec{Title: "Native Worker 2"})
	if !ok {
		t.Fatal("failed to create child2")
	}

	ap := &activeProcess{sessionID: parent.ID, runtime: string(RuntimeNative), done: make(chan struct{}), abortCh: make(chan struct{})}
	svc.mu.Lock()
	svc.procs[parent.ID] = ap
	svc.mu.Unlock()
	svc.beginSessionFileTurn(parent.ID)
	svc.setChildBusy(child1.ID, true)
	svc.setChildBusy(child2.ID, true)

	hook := svc.nativePermissionHook(parentRec, "msg_native_1")
	writeArgsA, _ := json.Marshal(map[string]any{"filePath": fileA, "content": "package main\nvar A = 2\n"})
	writeArgsB, _ := json.Marshal(map[string]any{"filePath": fileB, "content": "package main\nvar B = 2\n"})

	// child1 edits fileA; child2 edits fileB (unrelated files run in parallel).
	if err := hook(context.Background(), NativePermissionRequest{
		SessionID: parent.ID, SubagentSessionID: child1.ID, CallID: "c1_a", ToolName: "write", Input: writeArgsA,
	}); err != nil {
		t.Fatalf("child1 write fileA failed: %v", err)
	}
	if err := hook(context.Background(), NativePermissionRequest{
		SessionID: parent.ID, SubagentSessionID: child2.ID, CallID: "c2_b", ToolName: "write", Input: writeArgsB,
	}); err != nil {
		t.Fatalf("child2 write fileB failed: %v", err)
	}

	// child2 attempting to write fileA via PermissionHook must wait until child1 completes.
	child2Done := make(chan error, 1)
	go func() {
		child2Done <- hook(context.Background(), NativePermissionRequest{
			SessionID: parent.ID, SubagentSessionID: child2.ID, CallID: "c2_a", ToolName: "write", Input: writeArgsA,
		})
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
	case err := <-child2Done:
		t.Fatalf("native child2 bypassed child1's active subFileCoord lease on fileA: err=%v", err)
	default:
	}

	// AB-BA deadlock cycle: while child2 waits on child1 (fileA), child1 requests fileB via apply_patch -> immediate deny!
	realB, _ := resolvePathWithSymlinks(fileB, 0)
	if err := hook(context.Background(), NativePermissionRequest{
		SessionID:         parent.ID,
		SubagentSessionID: child1.ID,
		CallID:            "c1_patch_b",
		ToolName:          "apply_patch",
		PatchBody:         "*** Begin Patch\n*** Update File: b.go\n*** End Patch\n",
		PatchTargets:      []string{fileB},
		PatchRealTargets:  []string{realB},
	}); err == nil || !strings.Contains(err.Error(), "concurrent file edit conflict") {
		t.Fatalf("expected AB-BA cycle deny on native apply_patch, got err=%v", err)
	}

	// child1 writes new bytes to disk before completing, then releases its subagent lease.
	if err := os.WriteFile(fileA, []byte("package main\nvar A = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc.setChildBusy(child1.ID, false)

	select {
	case err := <-child2Done:
		if err != nil {
			t.Fatalf("expected child2 to unblock after child1 completed, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for native child2 to unblock")
	}

	// nativeCoordinateFileEdit must surface ModifiedByPeer for fileA so hoxi-agent blocks stale overwrites.
	coordFn := svc.nativeCoordinateFileEdit(parentRec, ap)
	coord, err := coordFn(context.Background(), []string{fileA}, nil)
	if err != nil {
		t.Fatalf("nativeCoordinateFileEdit failed: %v", err)
	}
	if coord.Release != nil {
		coord.Release()
	}
	if !coord.ModifiedByPeer[fileA] && !coord.ModifiedByPeer[canonicalCoordFileKey(fileA)] {
		t.Fatalf("expected ModifiedByPeer[fileA]=true after sibling child1 mutated fileA, got %+v", coord.ModifiedByPeer)
	}

	svc.setChildBusy(child2.ID, false)
	svc.releaseActiveProcess(parent.ID, ap)
	close(ap.done)
	svc.mu.Lock()
	leakedPeerMods := len(svc.subPeerMods)
	svc.mu.Unlock()
	if leakedPeerMods != 0 {
		t.Fatalf("expected zero leaked subPeerMods after turn exit, got %d", leakedPeerMods)
	}
}

func TestEarlyClaudeAndAgySubagentHooksSerializeBeforeChildBindingAndTransferCleanly(t *testing.T) {
	t.Parallel()
	repo := initTestGitRepo(t)
	fileA := filepath.Join(repo, "a.go")
	if err := os.WriteFile(fileA, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Claude Code early PreToolUse hooks (before task_started binds agent_id -> child session ID).
	svc := NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})
	parent, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime: string(RuntimeClaudeCode), Directory: repo, SandboxMode: "local", ModelID: "claude-sonnet-4-5",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}
	ap := &activeProcess{sessionID: parent.ID, runtime: string(RuntimeClaudeCode), done: make(chan struct{}), abortCh: make(chan struct{})}
	svc.mu.Lock()
	svc.procs[parent.ID] = ap
	svc.mu.Unlock()
	svc.beginSessionFileTurn(parent.ID)

	cred := hookCredential{runtime: string(RuntimeClaudeCode), sessionID: parent.ID, messageID: "msg_early_cc"}
	editEarly := func(agentID string) (string, string) {
		raw, _ := json.Marshal(map[string]any{"file_path": fileA})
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

	// Neither agent_early_1 nor agent_early_2 has a bound SessionRecord yet.
	if d, reason := editEarly("agent_early_1"); d == "deny" {
		t.Fatalf("early agent_early_1 edit failed: %s", reason)
	}
	synthKey1 := subagentSyntheticLeaseKey(parent.ID, "claude", "agent_early_1")
	synthKey2 := subagentSyntheticLeaseKey(parent.ID, "claude", "agent_early_2")

	early2Done := make(chan string, 1)
	go func() {
		d, reason := editEarly("agent_early_2")
		early2Done <- d + "|" + reason
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		svc.subFileCoord.mu.Lock()
		waiting := svc.subFileCoord.waitingOn[synthKey2][synthKey1] > 0
		svc.subFileCoord.mu.Unlock()
		if waiting || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case got := <-early2Done:
		t.Fatalf("early Claude subagent 2 bypassed subagent 1's synthetic lease: %q", got)
	default:
	}

	// Now agent_early_1 binds to a real child session: transferring its synthetic lease must NOT self-deadlock on edit #2!
	parentRec, _ := svc.store.Get(parent.ID)
	child1, ok := svc.childSessionFactory(parentRec, "claude-sonnet-4-5", "build")(ChildSessionSpec{
		ExternalID: "agent_early_1", Title: "Early Worker 1",
	})
	if !ok {
		t.Fatal("failed to create bound child1")
	}
	svc.setChildBusy(child1.ID, true)
	if d, reason := editEarly("agent_early_1"); d == "deny" {
		t.Fatalf("bound agent_early_1 second edit self-blocked or failed: %s", reason)
	}
	// Finishing child1 immediately unblocks early agent_early_2!
	svc.setChildBusy(child1.ID, false)
	select {
	case got := <-early2Done:
		if strings.HasPrefix(got, "deny|") {
			t.Fatalf("expected early agent_early_2 to proceed after bound child1 finished, got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for early agent_early_2 after child1 finished")
	}
	// Verify TransferOwner did not leave any stale waitingOn entry after waiter unblocked.
	svc.subFileCoord.mu.Lock()
	staleWaitsAfterTransfer := len(svc.subFileCoord.waitingOn)
	svc.subFileCoord.mu.Unlock()
	if staleWaitsAfterTransfer != 0 {
		t.Fatalf("expected zero waitingOn entries immediately after transferred lease unblocked waiter, got %d", staleWaitsAfterTransfer)
	}

	// Releasing parent process cleans up remaining synthetic leases (agent_early_2) with zero leaks.
	svc.releaseActiveProcess(parent.ID, ap)
	close(ap.done)
	svc.subFileCoord.mu.Lock()
	leakedCC := len(svc.subFileCoord.ownerTurns) + len(svc.subFileCoord.leases) + len(svc.subFileCoord.waitingOn)
	svc.subFileCoord.mu.Unlock()
	if leakedCC != 0 {
		t.Fatalf("expected zero leaked Claude synthetic subFileCoord entries, got %d", leakedCC)
	}

	// 2. Antigravity synthetic origin leaseKey isolates parallel pre-record subagents.
	agyParent := "ses_agy_early_parent"
	if err := svc.store.Put(SessionRecord{
		ID: agyParent, Runtime: string(RuntimeAntigravity), ExternalID: "conv-p", ProjectDir: repo, WorktreePath: repo,
	}); err != nil {
		t.Fatal(err)
	}
	apAgy := &activeProcess{sessionID: agyParent, runtime: string(RuntimeAntigravity), done: make(chan struct{}), abortCh: make(chan struct{})}
	svc.mu.Lock()
	svc.procs[agyParent] = apAgy
	svc.mu.Unlock()
	svc.beginSessionFileTurn(agyParent)

	o1 := agyHookOrigin{convID: "conv-sub-1", childID: "agy_sub_conv-sub-1", synthetic: true}
	o2 := agyHookOrigin{convID: "conv-sub-2", childID: "agy_sub_conv-sub-2", synthetic: true}
	k1 := o1.leaseKey(agyParent)
	k2 := o2.leaseKey(agyParent)
	if k1 == agyParent || k2 == agyParent || k1 == k2 {
		t.Fatalf("expected distinct synthetic agy lease keys, got k1=%q k2=%q", k1, k2)
	}
	if ok, reason := svc.acquireHookFileLease(context.Background(), k1, fileA); !ok {
		t.Fatalf("synthetic agy sub1 acquire failed: %s", reason)
	}
	agy2Done := make(chan bool, 1)
	go func() {
		ok2, _ := svc.acquireHookFileLease(context.Background(), k2, fileA)
		agy2Done <- ok2
	}()
	deadline = time.Now().Add(2 * time.Second)
	for {
		svc.subFileCoord.mu.Lock()
		waiting := svc.subFileCoord.waitingOn[k2][k1] > 0
		svc.subFileCoord.mu.Unlock()
		if waiting || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case ok2 := <-agy2Done:
		t.Fatalf("synthetic agy sub2 bypassed sub1's lease: ok=%v", ok2)
	default:
	}

	// Binding conv-sub-1 to a real child and marking it idle releases k1 and unblocks sub2.
	agyParentRec, _ := svc.store.Get(agyParent)
	agyChild1, ok := svc.childSessionFactory(agyParentRec, "gemini", "build")(ChildSessionSpec{
		ExternalID: "conv-sub-1", Title: "Agy Early 1",
	})
	if !ok {
		t.Fatal("failed to create agyChild1")
	}
	svc.setChildBusy(agyChild1.ID, true)
	svc.setChildBusy(agyChild1.ID, false)
	select {
	case ok2 := <-agy2Done:
		if !ok2 {
			t.Fatal("expected synthetic agy sub2 to succeed after agyChild1 finished")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for synthetic agy sub2 to unblock")
	}
	svc.releaseActiveProcess(agyParent, apAgy)
	close(apAgy.done)
	svc.subFileCoord.mu.Lock()
	leakedAgy := len(svc.subFileCoord.ownerTurns) + len(svc.subFileCoord.leases) + len(svc.subFileCoord.waitingOn)
	svc.subFileCoord.mu.Unlock()
	if leakedAgy != 0 {
		t.Fatalf("expected zero leaked Agy synthetic subFileCoord entries, got %d", leakedAgy)
	}
}
