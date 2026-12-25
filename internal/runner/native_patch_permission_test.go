package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNativePatchWorkspaceApproval(t *testing.T) {
	base := t.TempDir()
	primary, sibling := filepath.Join(base, "main"), filepath.Join(base, "other")
	isolated := filepath.Join(primary, ".hoxi", "worktrees", "topic")
	for _, d := range []string{isolated, sibling} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	svc := NewService(primary, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	resolver := &multiRootStubResolver{id: "proj_multi", roots: []string{primary}}
	svc.SetProjectResolver(resolver)
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeTrusted})
	svc.gate.waitLimit = 30 * time.Millisecond
	local := SessionRecord{ID: "ses_localpatch", ProjectID: resolver.id, Runtime: string(RuntimeNative), ProjectDir: primary, WorktreePath: primary, SandboxMode: "local"}
	iso := local
	iso.ID, iso.WorktreePath, iso.SandboxMode = "ses_isopatch", isolated, "worktree"
	for _, rec := range []SessionRecord{local, iso} {
		if err := svc.store.Put(rec); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	check := func(rec SessionRecord, reason string, force, removes bool, targets ...string) {
		t.Helper()
		n++
		args, _ := json.Marshal(map[string]string{"patch": fmt.Sprintf("patch body %d", n)})
		var realTargets []string
		for _, p := range targets {
			real, ok := resolvePathWithSymlinks(p, 0)
			if !ok {
				t.Fatal(p)
			}
			realTargets = append(realTargets, real)
		}
		err := svc.nativePermissionHook(rec, "msg_test")(context.Background(), NativePermissionRequest{ToolName: "apply_patch", CallID: fmt.Sprint(n), Input: args, PatchBody: fmt.Sprintf("patch body %d", n), PatchTargets: targets, PatchRealTargets: realTargets, ForceAsk: force, PatchRemoves: removes})
		if (err == nil) != (reason == "") {
			t.Fatalf("targets %v: %v (expected reason %q)", targets, err, reason)
		}
		if reason != "" {
			rows := svc.audit.list(rec.ID, 1)
			if len(rows) != 1 || rows[0].Category != reason || rows[0].Decision != "timeout" {
				t.Fatalf("unexpected audit row %+v; want %s", rows, reason)
			}
		}
	}
	inside := filepath.Join(primary, "src.go")
	other := filepath.Join(sibling, "src.go")
	check(local, "patch_external", false, false, inside, other)
	// The user adds exactly this folder using the workspace editor. No grant
	// hash changes and no need to restart the already-open session.
	resolver.roots = append(resolver.roots, sibling)
	for i := 0; i < 3; i++ {
		check(local, "", false, false, inside, other)
		check(iso, "", false, false, filepath.Join(isolated, "src.go"))
	}
	check(iso, "patch_external", false, false, other)
	check(iso, "patch_external", false, true, filepath.Join(isolated, "src.go"), other)
	check(local, "patch_secret", false, false, inside, filepath.Join(sibling, ".env"))
	check(local, "patch_protected", false, false, inside, filepath.Join(sibling, ".git", "config"))
	check(local, "patch_policy", true, false, inside)
	// Full Trust auto-approves verified workspace-scoped patch removals, while
	// ForceAsk, secret/protected targets, cross-boundary targets, and Auto mode keep asking.
	check(local, "", false, true, inside, other)
	check(local, "patch_remove", true, true, inside, other)
	check(local, "patch_secret", false, true, inside, filepath.Join(sibling, ".env"))
	check(local, "patch_protected", false, true, inside, filepath.Join(sibling, ".git", "config"))
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})
	check(local, "patch_remove", false, true, inside, other)
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeManual})
	check(local, "patch_policy", false, false, inside)
}

func TestNativePatchWaitPinsTargetsAndRejectsBlanketGrant(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	link := filepath.Join(dir, "linked")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	svc := NewService(dir, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeTrusted})
	rec := SessionRecord{ID: "ses_pinnedpatch", Runtime: string(RuntimeNative), WorktreePath: dir, ProjectDir: dir, SandboxMode: "local"}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	events, unsub := svc.Subscribe(rec.ID)
	defer unsub()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		target := filepath.Join(link, "file.txt")
		real, _ := resolvePathWithSymlinks(target, 0)
		done <- svc.nativePermissionHook(rec, "msg_wait")(ctx, NativePermissionRequest{ToolName: "apply_patch", Input: json.RawMessage(`{"patch":"private patch body"}`), PatchBody: "private patch body", PatchTargets: []string{target}, PatchRealTargets: []string{real}})
	}()
	item := waitForEvent(t, events, "permission.asked").Properties
	if firstString(item["hoxiCategory"]) != "patch_external" || firstString(itemMetadata(item)["patchWorkspace"]) != "local" {
		t.Fatalf("missing workspace boundary: %v", item["hoxiCategory"])
	}
	svc.reconcilePendingApprovals()
	reply := func(body string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/hoxi/permission/"+firstString(item["id"])+"/reply", strings.NewReader(body))
		q := req.URL.Query()
		q.Set("directory", dir)
		req.URL.RawQuery = q.Encode()
		mux.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("reply %s: %d %s", body, w.Code, w.Body.String())
		}
	}
	reply(`{"reply":"always"}`, http.StatusBadRequest)
	reply(`{"reply":"once","grantClass":true}`, http.StatusBadRequest)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	reply(`{"reply":"once"}`, http.StatusOK)
	if err := <-done; err == nil || !strings.Contains(err.Error(), "target changed") {
		t.Fatalf("expected changed target refusal: %v", err)
	}
	rows := svc.audit.list(rec.ID, 1)
	if len(rows) != 1 || strings.Contains(rows[0].Summary, "private patch body") {
		t.Fatal("unexpected patch audit summary")
	}
}

func TestNativePatchTrustedTempAndProjectHoxiScratch(t *testing.T) {
	base := t.TempDir()
	primary := filepath.Join(base, "repo")
	sibling := filepath.Join(base, "sibling")
	isolated := filepath.Join(primary, ".hoxi", "worktrees", "topic")
	for _, d := range []string{isolated, sibling} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	svc := NewService(primary, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeTrusted})
	svc.gate.waitLimit = 30 * time.Millisecond

	local := SessionRecord{ID: "ses_patch_local_tmp", Runtime: string(RuntimeNative), ProjectDir: primary, WorktreePath: primary, SandboxMode: "local"}
	iso := SessionRecord{ID: "ses_patch_iso_tmp", Runtime: string(RuntimeNative), ProjectDir: primary, WorktreePath: isolated, SandboxMode: "worktree"}
	sandboxed := SessionRecord{ID: "ses_patch_sbx_tmp", Runtime: string(RuntimeNative), ProjectDir: primary, WorktreePath: primary, SandboxMode: "local", CommandSandbox: true}
	for _, rec := range []SessionRecord{local, iso, sandboxed} {
		if err := svc.store.Put(rec); err != nil {
			t.Fatal(err)
		}
	}

	tmpDir := filepath.Join(os.TempDir(), fmt.Sprintf("hoxi-patch-trusted-%d", time.Now().UnixNano()))
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	tmpFile := filepath.Join(tmpDir, "SKILL.md")
	tmpEnv := filepath.Join(tmpDir, ".env")
	tmpGitCfg := filepath.Join(tmpDir, ".git", "config")
	tmpHoxiCfg := filepath.Join(tmpDir, "hoxi.json")
	tmpHoxiSkill := filepath.Join(tmpDir, ".hoxi", "skills", "demo", "SKILL.md")
	tmpEscape := filepath.Join(tmpDir, "etc-link")
	hasEtcLink := os.Symlink(systemConfigFixture(t), tmpEscape) == nil
	wsLink := filepath.Join(primary, "tmp-link")
	hasWsLink := os.Symlink(tmpDir, wsLink) == nil

	n := 0
	check := func(rec SessionRecord, wantReason string, force bool, targets ...string) {
		t.Helper()
		n++
		args, _ := json.Marshal(map[string]string{"patch": fmt.Sprintf("patch %d", n)})
		realTargets := make([]string, 0, len(targets))
		for _, p := range targets {
			real, ok := resolvePathWithSymlinks(p, 0)
			if !ok {
				t.Fatalf("resolve failed: %s", p)
			}
			realTargets = append(realTargets, real)
		}
		err := svc.nativePermissionHook(rec, "msg_tmp")(context.Background(), NativePermissionRequest{
			ToolName:         "apply_patch",
			CallID:           fmt.Sprintf("call_%d", n),
			Input:            args,
			PatchBody:        fmt.Sprintf("patch %d", n),
			PatchTargets:     targets,
			PatchRealTargets: realTargets,
			ForceAsk:         force,
		})
		if (err == nil) != (wantReason == "") {
			t.Fatalf("targets %v (rec=%s force=%v): err=%v wantReason=%q", targets, rec.ID, force, err, wantReason)
		}
		if wantReason != "" {
			rows := svc.audit.list(rec.ID, 1)
			if len(rows) != 1 || rows[0].Category != wantReason {
				t.Fatalf("targets %v: got audit %+v, want category %q", targets, rows, wantReason)
			}
		}
	}

	// Allowed: trusted local apply_patch to an unrelated OS temp directory and
	// to project-local .hoxi scratch artifacts.
	check(local, "", false, tmpFile)
	check(local, "", false, filepath.Join(primary, ".hoxi", "alerts-smoke", "smoke.mjs"))
	check(local, "", false, filepath.Join(primary, ".hoxi", "homepage-preview.png"))

	// Rejected bypasses: project .hoxi protected/state subpaths still ask.
	check(local, "patch_protected", false, filepath.Join(primary, ".hoxi", "skills", "evil", "SKILL.md"))
	check(local, "patch_protected", false, filepath.Join(primary, ".hoxi", "commands", "run.md"))
	check(local, "patch_secret", false, filepath.Join(primary, ".hoxi", "hooks", "pre.sh"))
	check(local, "patch_secret", false, filepath.Join(primary, ".hoxi", "approval-policy.json"))

	// Rejected bypasses: temp secrets, temp protected/git/hoxi files, symlinks,
	// sibling repo mixed with temp, isolated/sandboxed sessions, ForceAsk,
	// non-trusted modes, and explicit edit=ask overrides.
	check(local, "patch_secret", false, tmpEnv)
	check(local, "patch_protected", false, tmpGitCfg)
	check(local, "patch_protected", false, tmpHoxiCfg)
	check(local, "patch_protected", false, tmpHoxiSkill)
	if hasEtcLink {
		check(local, "patch_protected", false, filepath.Join(tmpEscape, "hosts"))
	}
	if hasWsLink {
		check(local, "patch_external", false, filepath.Join(wsLink, "SKILL.md"))
	}
	check(local, "patch_external", false, tmpFile, filepath.Join(sibling, "src.go"))
	check(iso, "patch_external", false, tmpFile)
	check(sandboxed, "patch_external", false, tmpFile)
	check(local, "patch_external", true, tmpFile)

	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeTrusted, Edit: "ask"})
	check(local, "patch_policy", false, tmpFile)

	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})
	check(local, "patch_external", false, tmpFile)

	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeManual})
	check(local, "patch_external", false, tmpFile)
}
