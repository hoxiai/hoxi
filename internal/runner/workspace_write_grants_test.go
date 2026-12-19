package runner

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
	"time"

	"github.com/hoxiai/hoxi/internal/statusbar"
)

func TestIsolatedSiblingWorkspaceFolderWriteGrantLifecycle(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	primary := filepath.Join(base, "primary")
	siblingA := filepath.Join(base, "sibling-app")
	siblingB := filepath.Join(base, "portal")
	outside := filepath.Join(base, "outside")
	isolatedDir := filepath.Join(primary, ".hoxi", "worktrees", "ses_iso_sib")
	isolatedOther := filepath.Join(primary, ".hoxi", "worktrees", "ses_iso_other")
	for _, d := range []string{
		isolatedDir,
		isolatedOther,
		filepath.Join(siblingA, "admin", "src", "hooks"),
		filepath.Join(siblingA, ".git"),
		siblingB,
		outside,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{
		filepath.Join(primary, "main.go"),
		filepath.Join(siblingA, "admin", "src", "hooks", "useUser.ts"),
		filepath.Join(siblingA, "admin", "src", "hooks", "useOrder.ts"),
		filepath.Join(siblingA, "admin", "src", "hooks", "useCart.ts"),
		filepath.Join(siblingA, ".env"),
		filepath.Join(siblingA, ".git", "config"),
		filepath.Join(siblingA, "hoxi.json"),
		filepath.Join(siblingB, "index.ts"),
		filepath.Join(outside, "pwn.ts"),
	} {
		if err := os.WriteFile(f, []byte("ok\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	escapeLink := filepath.Join(siblingA, "escape_link")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	svc := NewService(primary, nil, statusbar.NewTracker(), filepath.Join(t.TempDir(), "sessions.json"))
	resolver := &multiRootStubResolver{id: "proj_multi", roots: []string{primary, siblingA, siblingB}}
	svc.SetProjectResolver(resolver)
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})
	svc.gate.waitLimit = 3 * time.Second

	rec := SessionRecord{
		ID: "ses_iso_sib", ProjectID: resolver.id, Runtime: string(RuntimeNative),
		SandboxMode: "worktree", ProjectDir: primary, WorktreePath: isolatedDir,
	}
	otherRec := SessionRecord{
		ID: "ses_iso_other", ProjectID: resolver.id, Runtime: string(RuntimeNative),
		SandboxMode: "worktree", ProjectDir: primary, WorktreePath: isolatedOther,
	}
	for _, r := range []SessionRecord{rec, otherRec} {
		if err := svc.store.Put(r); err != nil {
			t.Fatal(err)
		}
	}

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	reply := func(id string, body map[string]interface{}, source string) int {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/hoxi/permission/"+id+"/reply?directory="+isolatedDir, bytes.NewReader(raw))
		if source != "" {
			req.Header.Set(ApprovalSourceHeader, source)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w.Code
	}

	events, unsub := svc.Subscribe(rec.ID)
	defer unsub()
	hook := svc.nativePermissionHook(rec, "msg_1")

	editArgs := func(p string) json.RawMessage {
		raw, _ := json.Marshal(map[string]string{
			"filePath":  p,
			"oldString": "a",
			"newString": "b",
		})
		return raw
	}

	// 1. First edit in configured sibling folder asks, exposes clear scope metadata
	// and workspace-dir grant class, rejects remote tunnel grants and exact-call always.
	done1 := make(chan error, 1)
	go func() {
		done1 <- hook(context.Background(), NativePermissionRequest{
			SessionID: rec.ID, CallID: "e_sib_1", ToolName: "edit",
			Input: editArgs(filepath.Join(siblingA, "admin", "src", "hooks", "useUser.ts")),
		})
	}()
	asked1 := waitForEvent(t, events, "permission.asked").Properties
	id1 := firstString(asked1["id"])
	meta1 := itemMetadata(asked1)
	if firstString(meta1["externalEditScope"]) != "isolated_workspace_folder" {
		t.Fatalf("externalEditScope = %q, want isolated_workspace_folder", meta1["externalEditScope"])
	}
	if firstString(meta1["workspaceFolderRoot"]) != siblingA {
		t.Fatalf("workspaceFolderRoot = %q, want %q", meta1["workspaceFolderRoot"], siblingA)
	}
	wantClasses := []string{workspaceDirGrantPrefix + siblingA}
	if got := stringList(meta1[grantClassesMetaKey]); !reflect.DeepEqual(got, wantClasses) {
		t.Fatalf("hoxiGrantClasses = %v, want %v", got, wantClasses)
	}
	if code := reply(id1, map[string]interface{}{"reply": "once", "grantClass": true}, "tunnel"); code != http.StatusForbidden {
		t.Fatalf("remote tunnel grantClass must be 403, got %d", code)
	}
	if code := reply(id1, map[string]interface{}{"reply": "always"}, ""); code != http.StatusBadRequest {
		t.Fatalf("external edit exact always must be 400, got %d", code)
	}
	if code := reply(id1, map[string]interface{}{"reply": "reject", "grantClass": true}, ""); code != http.StatusBadRequest {
		t.Fatalf("reject+grantClass must be 400, got %d", code)
	}

	// 2. Queue a second edit in siblingA AND an unrelated edit in outside/ before approving.
	done2 := make(chan error, 1)
	go func() {
		done2 <- hook(context.Background(), NativePermissionRequest{
			SessionID: rec.ID, CallID: "e_sib_2", ToolName: "edit",
			Input: editArgs(filepath.Join(siblingA, "admin", "src", "hooks", "useOrder.ts")),
		})
	}()
	_ = waitForEvent(t, events, "permission.asked")

	doneOut := make(chan error, 1)
	go func() {
		doneOut <- hook(context.Background(), NativePermissionRequest{
			SessionID: rec.ID, CallID: "e_out_1", ToolName: "edit",
			Input: editArgs(filepath.Join(outside, "pwn.ts")),
		})
	}()
	askedOut := waitForEvent(t, events, "permission.asked").Properties
	idOut := firstString(askedOut["id"])
	metaOut := itemMetadata(askedOut)
	if firstString(metaOut["externalEditScope"]) != "isolated" {
		t.Fatalf("outside edit externalEditScope = %q, want isolated", metaOut["externalEditScope"])
	}
	if got := stringList(metaOut[grantClassesMetaKey]); len(got) != 0 {
		t.Fatalf("outside edit must not offer grant classes, got %v", got)
	}

	// Approve first request with grantClass=true -> both siblingA edits pass, outside/ stays pending!
	if code := reply(id1, map[string]interface{}{"reply": "once", "grantClass": true}, ""); code != http.StatusOK {
		t.Fatalf("desktop workspace-dir grant reply = %d, want 200", code)
	}
	if err := <-done1; err != nil {
		t.Fatalf("first sibling edit failed: %v", err)
	}
	select {
	case err := <-done2:
		if err != nil {
			t.Fatalf("queued sibling edit should auto-reconcile, got: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued sibling edit did not auto-reconcile after workspace-dir grant")
	}
	select {
	case err := <-doneOut:
		t.Fatalf("unconfigured outside edit must NOT be reconciled by sibling grant, got err=%v", err)
	case <-time.After(60 * time.Millisecond):
	}
	if code := reply(idOut, map[string]interface{}{"reply": "reject"}, ""); code != http.StatusOK {
		t.Fatalf("reject outside edit = %d", code)
	}
	if err := <-doneOut; err == nil {
		t.Fatal("outside edit should be rejected")
	}

	// Verify active grants list exposes the workspace_dir grant.
	grants := svc.listApprovalGrants(rec.ID, "")
	if len(grants) != 1 || grants[0].Kind != grantKindWorkspaceDir || grants[0].Pattern != siblingA {
		t.Fatalf("unexpected grants: %+v", grants)
	}
	if got := svc.GrantedSiblingWorkspaceRoots(rec.ID); !reflect.DeepEqual(got, []string{siblingA}) {
		t.Fatalf("GrantedSiblingWorkspaceRoots(rec) = %v, want [%s]", got, siblingA)
	}
	if got := svc.GrantedSiblingWorkspaceRoots(otherRec.ID); len(got) != 0 {
		t.Fatalf("GrantedSiblingWorkspaceRoots(otherRec) = %v, want empty", got)
	}

	// 3. Subsequent edits, writes, and apply_patch in siblingA run unprompted and audit as "grant".
	svc.gate.waitLimit = 40 * time.Millisecond
	if err := hook(context.Background(), NativePermissionRequest{
		SessionID: rec.ID, CallID: "e_sib_3", ToolName: "edit",
		Input: editArgs(filepath.Join(siblingA, "admin", "src", "hooks", "useCart.ts")),
	}); err != nil {
		t.Fatalf("subsequent edit in granted siblingA failed: %v", err)
	}
	writeInput, _ := json.Marshal(map[string]string{
		"filePath": filepath.Join(siblingA, "admin", "src", "hooks", "newFile.ts"),
		"content":  "export const x = 1\n",
	})
	if err := hook(context.Background(), NativePermissionRequest{
		SessionID: rec.ID, CallID: "w_sib_1", ToolName: "write", Input: writeInput,
	}); err != nil {
		t.Fatalf("subsequent write in granted siblingA failed: %v", err)
	}
	patchTarget := filepath.Join(siblingA, "admin", "src", "hooks", "useCart.ts")
	patchReal, _ := resolvePathWithSymlinks(patchTarget, 0)
	if err := hook(context.Background(), NativePermissionRequest{
		SessionID: rec.ID, CallID: "p_sib_1", ToolName: "apply_patch",
		Input:            json.RawMessage(`{"patch":"body"}`),
		PatchBody:        "body",
		PatchTargets:     []string{patchTarget},
		PatchRealTargets: []string{patchReal},
	}); err != nil {
		t.Fatalf("subsequent apply_patch in granted siblingA failed: %v", err)
	}
	auditRows := svc.audit.list(rec.ID, 5)
	foundGrantAudit := false
	for _, row := range auditRows {
		if row.Source == grantSourceSession {
			foundGrantAudit = true
			break
		}
	}
	if !foundGrantAudit {
		t.Fatalf("expected session grant audit entry, got %+v", auditRows)
	}

	// 4. Hard floors, base checkout ProjectDir, symlink escapes, ungranted siblingB,
	// and other sessions MUST still prompt!
	mustAsk := func(name string, targetHook func(context.Context, NativePermissionRequest) error, sid, callID, filePath string) {
		t.Helper()
		if err := targetHook(context.Background(), NativePermissionRequest{
			SessionID: sid, CallID: callID, ToolName: "edit", Input: editArgs(filePath),
		}); err == nil {
			t.Fatalf("%s (%s): MUST still prompt and time out", name, filePath)
		}
	}
	mustAsk("secret .env in granted sibling", hook, rec.ID, "bad_env", filepath.Join(siblingA, ".env"))
	mustAsk("protected .git/config in granted sibling", hook, rec.ID, "bad_git", filepath.Join(siblingA, ".git", "config"))
	mustAsk("protected hoxi.json in granted sibling", hook, rec.ID, "bad_hoxi_json", filepath.Join(siblingA, "hoxi.json"))
	mustAsk("symlink escape existing file", hook, rec.ID, "bad_sym_exist", filepath.Join(escapeLink, "pwn.ts"))
	mustAsk("symlink escape brand new file", hook, rec.ID, "bad_sym_new", filepath.Join(escapeLink, "brand_new.ts"))
	mustAsk("ungranted siblingB", hook, rec.ID, "bad_sib_b", filepath.Join(siblingB, "index.ts"))
	mustAsk("base checkout ProjectDir", hook, rec.ID, "bad_base", filepath.Join(primary, "main.go"))
	mustAsk("different session in same workspace", svc.nativePermissionHook(otherRec, "msg_other"), otherRec.ID, "bad_other_ses", filepath.Join(siblingA, "admin", "src", "hooks", "useCart.ts"))

	// Base checkout ProjectDir must NEVER offer workspace-dir grant.
	svc.gate.waitLimit = 2 * time.Second
	baseEvents, unsubBase := svc.Subscribe(rec.ID)
	defer unsubBase()
	doneBase := make(chan error, 1)
	go func() {
		doneBase <- hook(context.Background(), NativePermissionRequest{
			SessionID: rec.ID, CallID: "bad_base_prompt", ToolName: "edit",
			Input: editArgs(filepath.Join(primary, "main.go")),
		})
	}()
	askedBase := waitForEvent(t, baseEvents, "permission.asked").Properties
	idBase := firstString(askedBase["id"])
	if got := stringList(itemMetadata(askedBase)[grantClassesMetaKey]); len(got) != 0 {
		t.Fatalf("ProjectDir base checkout must never offer grant classes, got %v", got)
	}
	if code := reply(idBase, map[string]interface{}{"reply": "once", "grantClass": true}, ""); code != http.StatusBadRequest {
		t.Fatalf("grantClass on ProjectDir base checkout must be 400, got %d", code)
	}
	_ = reply(idBase, map[string]interface{}{"reply": "reject"}, "")
	<-doneBase

	// 5. Mode & configuration revocation checks.
	svc.gate.waitLimit = 40 * time.Millisecond
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeManual})
	if got := svc.GrantedSiblingWorkspaceRoots(rec.ID); len(got) != 0 {
		t.Fatalf("manual mode must suppress GrantedSiblingWorkspaceRoots, got %v", got)
	}
	mustAsk("manual mode overrides workspace-dir grant", hook, rec.ID, "bad_manual", filepath.Join(siblingA, "admin", "src", "hooks", "useCart.ts"))

	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeUnattended})
	if got := svc.GrantedSiblingWorkspaceRoots(rec.ID); len(got) != 0 {
		t.Fatalf("unattended mode must suppress GrantedSiblingWorkspaceRoots, got %v", got)
	}
	if err := hook(context.Background(), NativePermissionRequest{
		SessionID: rec.ID, CallID: "bad_unattended", ToolName: "edit",
		Input: editArgs(filepath.Join(siblingA, "admin", "src", "hooks", "useCart.ts")),
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "unattended") {
		t.Fatalf("unattended mode must hard-deny sibling edit even when granted, got: %v", err)
	}

	// Removing siblingA from ProjectRoots invalidates the grant immediately.
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})
	resolver.roots = []string{primary, siblingB}
	if got := svc.GrantedSiblingWorkspaceRoots(rec.ID); len(got) != 0 {
		t.Fatalf("removed root must disappear from GrantedSiblingWorkspaceRoots, got %v", got)
	}
	mustAsk("removed workspace folder invalidates grant", hook, rec.ID, "bad_removed", filepath.Join(siblingA, "admin", "src", "hooks", "useCart.ts"))

	// Restoring siblingA works until revoked, and after revoking asks again.
	resolver.roots = []string{primary, siblingA, siblingB}
	if got := svc.GrantedSiblingWorkspaceRoots(rec.ID); !reflect.DeepEqual(got, []string{siblingA}) {
		t.Fatalf("restored GrantedSiblingWorkspaceRoots = %v, want [%s]", got, siblingA)
	}
	if err := hook(context.Background(), NativePermissionRequest{
		SessionID: rec.ID, CallID: "ok_restored", ToolName: "edit",
		Input: editArgs(filepath.Join(siblingA, "admin", "src", "hooks", "useCart.ts")),
	}); err != nil {
		t.Fatalf("restored siblingA should still be covered before revoke, got: %v", err)
	}
	if n := svc.revokeApprovalGrants(grants[0].ID, "", false); n != 1 {
		t.Fatalf("revoked = %d, want 1", n)
	}
	if got := svc.GrantedSiblingWorkspaceRoots(rec.ID); len(got) != 0 {
		t.Fatalf("revoked grant must disappear from GrantedSiblingWorkspaceRoots, got %v", got)
	}
	mustAsk("revoked grant asks again", hook, rec.ID, "bad_revoked", filepath.Join(siblingA, "admin", "src", "hooks", "useCart.ts"))
}

func TestIsolatedSiblingWorkspaceFolderPatchGrantAndRestrictions(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	primary := filepath.Join(base, "primary")
	sibling := filepath.Join(base, "sibling-app")
	outside := filepath.Join(base, "outside")
	isolatedDir := filepath.Join(primary, ".hoxi", "worktrees", "ses_patch_sib")
	for _, d := range []string{isolatedDir, sibling, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sibA := filepath.Join(sibling, "a.ts")
	sibB := filepath.Join(sibling, "b.ts")
	outFile := filepath.Join(outside, "x.ts")
	for _, f := range []string{sibA, sibB, outFile} {
		if err := os.WriteFile(f, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	svc := NewService(primary, nil, statusbar.NewTracker(), filepath.Join(t.TempDir(), "sessions.json"))
	// Include `base` (parent overlapping primary!) to verify overlapping roots are ignored.
	resolver := &multiRootStubResolver{id: "proj_patch", roots: []string{primary, sibling, base}}
	svc.SetProjectResolver(resolver)
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})
	svc.gate.waitLimit = 3 * time.Second

	rec := SessionRecord{
		ID: "ses_patch_sib", ProjectID: resolver.id, Runtime: string(RuntimeNative),
		SandboxMode: "worktree", ProjectDir: primary, WorktreePath: isolatedDir,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	// Overlapping parent `base` must NEVER appear in eligible sibling roots.
	if eligible := svc.sessionGrantableSiblingRoots(rec); !reflect.DeepEqual(eligible, []string{sibling}) {
		t.Fatalf("eligible sibling roots = %v, want [%s]", eligible, sibling)
	}

	// CommandSandbox and PathScope sessions must never be eligible for sibling write grants.
	cmdSandboxRec := rec
	cmdSandboxRec.CommandSandbox = true
	if got := svc.sessionGrantableSiblingRoots(cmdSandboxRec); len(got) != 0 {
		t.Fatalf("CommandSandbox session must have no grantable sibling roots, got %v", got)
	}
	scopedRec := rec
	scopedRec.ReadOnlyPaths = []string{"docs"}
	if got := svc.sessionGrantableSiblingRoots(scopedRec); len(got) != 0 {
		t.Fatalf("PathScope session must have no grantable sibling roots, got %v", got)
	}

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	events, unsub := svc.Subscribe(rec.ID)
	defer unsub()
	hook := svc.nativePermissionHook(rec, "msg_patch")

	reply := func(id string, body map[string]interface{}, source string) int {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/hoxi/permission/"+id+"/reply?directory="+isolatedDir, bytes.NewReader(raw))
		if source != "" {
			req.Header.Set(ApprovalSourceHeader, source)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w.Code
	}

	// Mixed patch (sibling + unconfigured outside) must NOT offer workspace-dir grant.
	realA, _ := resolvePathWithSymlinks(sibA, 0)
	realOut, _ := resolvePathWithSymlinks(outFile, 0)
	doneMix := make(chan error, 1)
	go func() {
		doneMix <- hook(context.Background(), NativePermissionRequest{
			SessionID: rec.ID, CallID: "pmix", ToolName: "apply_patch",
			Input: json.RawMessage(`{"patch":"mix"}`), PatchBody: "mix",
			PatchTargets: []string{sibA, outFile}, PatchRealTargets: []string{realA, realOut},
		})
	}()
	askedMix := waitForEvent(t, events, "permission.asked").Properties
	if got := stringList(itemMetadata(askedMix)[grantClassesMetaKey]); len(got) != 0 {
		t.Fatalf("mixed external patch must not offer grant classes, got %v", got)
	}
	_ = reply(firstString(askedMix["id"]), map[string]interface{}{"reply": "reject"}, "")
	<-doneMix

	// Pure sibling patch offers workspace-dir grant; approving once grants subsequent patches and edits.
	donePatch := make(chan error, 1)
	go func() {
		donePatch <- hook(context.Background(), NativePermissionRequest{
			SessionID: rec.ID, CallID: "psib1", ToolName: "apply_patch",
			Input: json.RawMessage(`{"patch":"sib"}`), PatchBody: "sib",
			PatchTargets: []string{sibA}, PatchRealTargets: []string{realA},
		})
	}()
	askedPatch := waitForEvent(t, events, "permission.asked").Properties
	idPatch := firstString(askedPatch["id"])
	metaPatch := itemMetadata(askedPatch)
	if firstString(metaPatch["patchWorkspace"]) != "isolated" || firstString(metaPatch["externalEditScope"]) != "isolated_workspace_folder" {
		t.Fatalf("unexpected patch metadata: %+v", metaPatch)
	}
	if got := stringList(metaPatch[grantClassesMetaKey]); !reflect.DeepEqual(got, []string{workspaceDirGrantPrefix + sibling}) {
		t.Fatalf("patch grant classes = %v, want [%s]", got, workspaceDirGrantPrefix+sibling)
	}
	if code := reply(idPatch, map[string]interface{}{"reply": "once", "grantClass": true}, "tunnel"); code != http.StatusForbidden {
		t.Fatalf("remote tunnel patch grant must be 403, got %d", code)
	}
	if code := reply(idPatch, map[string]interface{}{"reply": "once", "grantClass": true}, ""); code != http.StatusOK {
		t.Fatalf("desktop patch grant = %d, want 200", code)
	}
	if err := <-donePatch; err != nil {
		t.Fatalf("first sibling patch failed: %v", err)
	}

	svc.gate.waitLimit = 40 * time.Millisecond
	realB, _ := resolvePathWithSymlinks(sibB, 0)
	if err := hook(context.Background(), NativePermissionRequest{
		SessionID: rec.ID, CallID: "psib2", ToolName: "apply_patch",
		Input: json.RawMessage(`{"patch":"sib2"}`), PatchBody: "sib2",
		PatchTargets: []string{sibB}, PatchRealTargets: []string{realB},
	}); err != nil {
		t.Fatalf("subsequent sibling patch should auto-approve via workspace-dir grant, got: %v", err)
	}
}
