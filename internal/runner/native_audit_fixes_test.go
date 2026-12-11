package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestUnattendedIsolatedApplyPatchDeleteInWorktreeAllowed(t *testing.T) {
	projDir := t.TempDir()
	wtDir := filepath.Join(projDir, ".hoxi", "worktrees", "ses_unatt_del")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(wtDir, "obsolete.go")
	if err := os.WriteFile(target, []byte("package demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := NewService(projDir, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeUnattended})

	rec := SessionRecord{
		ID:             "ses_unatt_del",
		Runtime:        string(RuntimeNative),
		ProjectDir:     projDir,
		WorktreePath:   wtDir,
		SandboxMode:    "worktree",
		CommandSandbox: true,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	realTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	err = svc.nativePermissionHook(rec, "msg_1")(context.Background(), NativePermissionRequest{
		SessionID:        rec.ID,
		CallID:           "patch_del_1",
		ToolName:         "apply_patch",
		Input:            json.RawMessage(`{"patch":"*** Begin Patch\n*** Delete File: obsolete.go\n*** End Patch"}`),
		PatchBody:        "*** Begin Patch\n*** Delete File: obsolete.go\n*** End Patch",
		PatchTargets:     []string{target},
		PatchRealTargets: []string{realTarget},
		PatchRemoves:     true,
	})
	if err != nil {
		t.Fatalf("expected unattended isolated worktree apply_patch delete of ordinary file to be allowed, got: %v", err)
	}
}

func TestResolveHookToolPathResolvesParentSymlinkForNonExistentTarget(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	linkDir := filepath.Join(ws, "link_out")
	if err := os.Symlink(outside, linkDir); err != nil {
		t.Fatal(err)
	}
	got := resolveHookToolPath(ws, map[string]interface{}{"filePath": "link_out/new_secret.conf"})
	realOutside, err := filepath.EvalSymlinks(outside)
	if err != nil {
		realOutside = outside
	}
	want := filepath.Join(realOutside, "new_secret.conf")
	if normalizeComparePath(got) != normalizeComparePath(want) {
		t.Fatalf("resolveHookToolPath(nonexistent through symlink) = %q, want %q", got, want)
	}
}

func TestNativeBgRegistryRejectsStartAfterCloseAndVerifiesOwnedProcess(t *testing.T) {
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	rec := SessionRecord{
		ID:           "ses_bg_own",
		Runtime:      string(RuntimeNative),
		WorktreePath: ws,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}

	mgr := svc.nativeBackgroundManager(rec)
	if runtime.GOOS != "windows" {
		st, err := mgr.Start(context.Background(), ws, "sleep 30")
		if err != nil {
			t.Fatalf("bg Start failed: %v", err)
		}
		defer func() { _, _ = mgr.Stop(context.Background(), st.ProcID) }()
		if st.PID <= 0 {
			t.Fatalf("expected positive bg PID, got %d", st.PID)
		}
		if !svc.ownedProcessVerifier(rec.ID)(processControlTarget{PIDs: []int{st.PID}}) {
			t.Fatalf("expected live native background shell pid=%d to pass ownedProcessVerifier", st.PID)
		}
	}

	svc.CloseAll()
	if _, err := mgr.Start(context.Background(), ws, "echo late"); err == nil {
		t.Fatal("expected bg Start after CloseAll to be rejected")
	}
}

func TestImplicitSteerRecallDoesNotRollbackPromotedBuildMode(t *testing.T) {
	q := &nativeSteerQueue{}
	if !q.BeginPush() {
		t.Fatal("BeginPush failed")
	}
	if !q.CommitPush(NativeSteerItem{
		UserMsgID:    "msg_steer_implicit",
		Prompt:       "also check logs",
		Mode:         "",
		ExplicitMode: false,
		PrevMode:     "plan",
	}) {
		t.Fatal("CommitPush failed")
	}
	res := q.RemoveByMsgIDDetailed("msg_steer_implicit")
	if !res.Found {
		t.Fatal("expected steer item to be found")
	}
	if res.RollbackMode {
		t.Fatal("recalling an implicit (non-ExplicitMode) steer must NOT rollback session mode")
	}
}

func TestCheckpointRecoverableAllowsDoublePipeAndSymlinkRoot(t *testing.T) {
	if hasSinglePipe("rm tmp.txt || true") {
		t.Fatal("expected `||` not to be misclassified as a single pipe")
	}
	if !hasSinglePipe("rm tmp.txt | cat") {
		t.Fatal("expected `|` to be detected as a single pipe")
	}
	realParent := t.TempDir()
	realRoot := filepath.Join(realParent, "real-ws")
	if err := os.MkdirAll(filepath.Join(realRoot, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	linkRoot := filepath.Join(realParent, "link-ws")
	if err := os.Symlink(realRoot, linkRoot); err != nil {
		t.Fatal(err)
	}
	if !validateSafeWorkspaceTargetAncestors(linkRoot, filepath.Join(linkRoot, "sub", "file.txt")) {
		t.Fatal("expected validateSafeWorkspaceTargetAncestors to allow targets under a symlinked workspace root")
	}
}

func TestPrepareFailedTurnRetryReturnsRemovedIDsAndCleansSnapshots(t *testing.T) {
	rec := SessionRecord{
		ID: "ses_retry_clean",
		Snapshots: map[string]string{
			"msg_u1": "h1",
		},
		Turns: []MessageTurn{
			{Info: MessageInfo{ID: "msg_u1", Role: "user"}, Parts: []MessagePart{{Type: "text", Text: "fix bug"}}},
			{Info: MessageInfo{ID: "msg_a1", Role: "assistant", Error: &MessageError{Name: "UnknownError"}}},
		},
	}
	_, _, removed := prepareFailedTurnRetryWithRemovedLocked(&rec, true, true, false, "fix bug")
	if len(removed) != 2 || removed[0] != "msg_u1" || removed[1] != "msg_a1" {
		t.Fatalf("unexpected removed IDs: %v", removed)
	}
	if _, exists := rec.Snapshots["msg_u1"]; exists {
		t.Fatal("expected removed user message snapshot to be cleaned up")
	}
}
