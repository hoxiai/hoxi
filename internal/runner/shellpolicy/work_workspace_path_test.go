package shellpolicy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWorkAppDefaultWorkspaceMinimalExemptionAndSecurity(t *testing.T) {
	hoxiHome := filepath.Join(t.TempDir(), ".hoxi")
	t.Setenv("HOXI_HOME", hoxiHome)

	wsRoot := filepath.Join(hoxiHome, "workspaces", "default", "demo-app", "10")
	otherWSRoot := filepath.Join(hoxiHome, "workspaces", "default", "demo-app", "11")
	if err := os.MkdirAll(filepath.Join(wsRoot, "inputs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wsRoot, ".hoxi", "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wsRoot, ".hoxi", "attachments"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wsRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(otherWSRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(hoxiHome, "work"), 0o755); err != nil {
		t.Fatal(err)
	}

	writeDummy := func(p string) string {
		t.Helper()
		if err := os.WriteFile(p, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	goodImg := writeDummy(filepath.Join(wsRoot, "inputs", "a.png"))
	goodTmp := writeDummy(filepath.Join(wsRoot, ".hoxi", "tmp", "cache.json"))
	goodAtt := writeDummy(filepath.Join(wsRoot, ".hoxi", "attachments", "photo.png"))
	wsEnv := writeDummy(filepath.Join(wsRoot, ".env"))
	wsModels := writeDummy(filepath.Join(wsRoot, ".hoxi", "models.json"))
	wsGitCfg := writeDummy(filepath.Join(wsRoot, ".git", "config"))
	globalAuth := writeDummy(filepath.Join(hoxiHome, "auth.json"))
	globalCreds := writeDummy(filepath.Join(hoxiHome, "work", "credentials.json"))
	otherStoreFile := writeDummy(filepath.Join(otherWSRoot, "secret.png"))

	// Symlink escape fixtures inside the store workspace.
	linkToAuth := filepath.Join(wsRoot, "inputs", "escape-auth.png")
	if err := os.Symlink(globalAuth, linkToAuth); err != nil {
		t.Fatal(err)
	}
	linkToOtherStore := filepath.Join(wsRoot, "inputs", "escape-other-store.png")
	if err := os.Symlink(otherStoreFile, linkToOtherStore); err != nil {
		t.Fatal(err)
	}
	linkToWSModels := filepath.Join(wsRoot, "inputs", "escape-ws-models.png")
	if err := os.Symlink(wsModels, linkToWSModels); err != nil {
		t.Fatal(err)
	}
	outsideFile := writeDummy(filepath.Join(t.TempDir(), "outside.png"))
	linkToOutside := filepath.Join(wsRoot, "inputs", "escape-outside.png")
	if err := os.Symlink(outsideFile, linkToOutside); err != nil {
		t.Fatal(err)
	}

	// 1. Legitimate paths inside the isolated store workspace must be allowed.
	allowedPaths := []string{
		wsRoot,
		goodImg,
		goodTmp,
		goodAtt,
		"~/.hoxi/workspaces/default/demo-app/10/inputs/a.png",
		"/Users/alice/.hoxi/workspaces/default/demo-app/10/inputs/a.png",
		"/Users/alice/.hoxi/workspaces/default/demo-app/~53746f726541/inputs/a.png",
		"/Users/alice/.hoxi/workspaces/default/demo-app/10/.hoxi/tmp/run.log",
		"/Users/alice/.hoxi/workspaces/default/demo-app/10/.hoxi/attachments/a.png",
		`C:\Users\alice\.hoxi\workspaces\default\demo-app\10\inputs\a.png`,
	}
	for _, p := range allowedPaths {
		if isGlobalHoxiHomePath(p) {
			t.Errorf("expected isGlobalHoxiHomePath(%q) = false", p)
		}
		if IsSecretFilePath(p) {
			t.Errorf("expected IsSecretFilePath(%q) = false", p)
		}
		if IsSensitiveExternalPath(p) {
			t.Errorf("expected IsSensitiveExternalPath(%q) = false", p)
		}
		if IsSensitiveExternalReadPath(p) {
			t.Errorf("expected IsSensitiveExternalReadPath(%q) = false", p)
		}
		if IsProtectedRelPath(p) {
			t.Errorf("expected IsProtectedRelPath(%q) = false", p)
		}
	}
	for _, p := range []string{goodImg, goodTmp, goodAtt} {
		if IsProtectedWorktreePath(wsRoot, p) {
			t.Errorf("expected IsProtectedWorktreePath(%q, %q) = false", wsRoot, p)
		}
	}

	// 2. Protected/secret files INSIDE the workspace, workspace root itself,
	//    traversals, global ~/.hoxi state, and symlink escapes must ALL remain blocked.
	mustBlockAll := []string{
		wsEnv,
		wsModels,
		globalAuth,
		globalCreds,
		linkToAuth,
		linkToOtherStore,
		linkToWSModels,
		linkToOutside,
		"~/.hoxi/workspaces",
		"~/.hoxi/workspaces/",
		"~/.hoxi/workspaces/default",
		"~/.hoxi/workspaces/default/demo-app",
		"~/.hoxi/workspaces/../auth.json",
		"~/.hoxi/workspaces/default/demo-app/10/../11/a.png",
		"~/.hoxi/workspaces/default/demo-app/10/inputs/../../auth.json",
		"~/.hoxi/workspaces/default/demo-app/10/.hoxi/models.json",
		"~/.hoxi/workspaces/default/demo-app/10/.hoxi/hooks/pre.sh",
		"~/.hoxi/workspaces/default/demo-app/10/.env",
		"~/.hoxi/workspaces/default/demo-app/10/.env.production",
		"~/.hoxi/workspaces/default/demo-app/10/server.key",
		"~/.hoxi/workspaces/default/demo-app/10/cert.pem",
		"~/.hoxi/work/credentials.json",
		"~/.hoxi/auth.json",
		"~/.hoxi/models.json",
		"~/.hoxi/hoxi.db",
		"~/.hoxi/sessions/ses_other/turns.jsonl",
		"~/.hoxi/browser-profile/Cookies",
		"~/.hoxi/apple-signing/AuthKey.p8",
		"~/.hoxi/approval-policy.json",
		"/root/.hoxi/workspaces/default/demo-app/10/inputs/a.png",
	}
	for _, p := range mustBlockAll {
		if !IsSecretFilePath(p) && !IsSensitiveExternalPath(p) && !IsProtectedRelPath(p) {
			t.Errorf("expected path %q to be blocked by shellpolicy", p)
		}
		if !IsSensitiveExternalPath(p) {
			t.Errorf("expected IsSensitiveExternalPath(%q) = true", p)
		}
		if !IsSensitiveExternalReadPath(p) {
			t.Errorf("expected IsSensitiveExternalReadPath(%q) = true", p)
		}
	}

	// .git and hoxi.json inside the workspace remain protected for edits/writes.
	for _, p := range []string{
		wsGitCfg,
		"~/.hoxi/workspaces/default/demo-app/10/.git/config",
		"~/.hoxi/workspaces/default/demo-app/10/hoxi.json",
		"~/.hoxi/workspaces/default/demo-app/10/.vscode/settings.json",
	} {
		if !IsProtectedRelPath(p) {
			t.Errorf("expected IsProtectedRelPath(%q) = true", p)
		}
		if !IsSensitiveExternalPath(p) {
			t.Errorf("expected IsSensitiveExternalPath(%q) = true", p)
		}
	}
	for _, p := range []string{wsModels, wsGitCfg, linkToAuth, linkToOtherStore, linkToWSModels, linkToOutside} {
		if !IsProtectedWorktreePath(wsRoot, p) {
			t.Errorf("expected IsProtectedWorktreePath(%q, %q) = true", wsRoot, p)
		}
	}

	// 3. Trusted mode auto-approves read_file/edit_file/write_file on normal workspace files
	//    while still refusing protected/secret targets.
	trusted := ApprovalPolicy{Mode: ApprovalModeTrusted}
	for _, tool := range []string{"read_file", "edit_file", "write_file"} {
		okReq := map[string]interface{}{
			"permission": "tool",
			"patterns":   []string{tool},
			"metadata": map[string]interface{}{
				"tool":     tool,
				"filepath": goodImg,
				"args":     map[string]interface{}{"Path": goodImg},
			},
		}
		if isDestructivePermissionRequest(okReq) {
			t.Errorf("trusted %s on %s must be non-destructive", tool, goodImg)
		}
		if !approvalAutoApproves(okReq, trusted, nil, wsRoot) {
			t.Errorf("trusted mode must auto-approve %s on %s", tool, goodImg)
		}

		for _, bad := range []string{wsEnv, wsModels, globalAuth, globalCreds, linkToAuth} {
			badReq := map[string]interface{}{
				"permission": "tool",
				"patterns":   []string{tool},
				"metadata": map[string]interface{}{
					"tool":     tool,
					"filepath": bad,
					"args":     map[string]interface{}{"Path": bad},
				},
			}
			if !isDestructivePermissionRequest(badReq) {
				t.Errorf("%s on sensitive target %s must remain destructive", tool, bad)
			}
			if approvalAutoApproves(badReq, trusted, nil, wsRoot) {
				t.Errorf("trusted mode must NOT auto-approve %s on %s", tool, bad)
			}
		}
	}
}

func TestWorkAppWorkspaceTildeHomeAndSymlinkDotDotBlocked(t *testing.T) {
	fakeHome := t.TempDir()
	hoxiHome := filepath.Join(fakeHome, ".hoxi")
	t.Setenv("HOME", fakeHome)
	t.Setenv("HOXI_HOME", hoxiHome)

	wsRoot := filepath.Join(hoxiHome, "workspaces", "default", "demo-app", "10")
	if err := os.MkdirAll(filepath.Join(wsRoot, "inputs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(hoxiHome, "work"), 0o755); err != nil {
		t.Fatal(err)
	}
	globalAuth := filepath.Join(hoxiHome, "auth.json")
	if err := os.WriteFile(globalAuth, []byte(`{"token":"secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	goodImg := filepath.Join(wsRoot, "inputs", "ok.png")
	if err := os.WriteFile(goodImg, []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Symlink file pointing to ~/.hoxi/auth.json
	escapeFile := filepath.Join(wsRoot, "inputs", "escape-auth.png")
	if err := os.Symlink(globalAuth, escapeFile); err != nil {
		t.Fatal(err)
	}
	// Symlink directory pointing to ~/.hoxi/work so link/../auth.json resolves to ~/.hoxi/auth.json!
	escapeDir := filepath.Join(wsRoot, "link")
	if err := os.Symlink(filepath.Join(hoxiHome, "work"), escapeDir); err != nil {
		t.Fatal(err)
	}

	// Legitimate tilde and $HOME paths stay allowed.
	for _, allowed := range []string{
		"~/.hoxi/workspaces/default/demo-app/10/inputs/ok.png",
		"$HOME/.hoxi/workspaces/default/demo-app/10/inputs/ok.png",
		"${HOME}/.hoxi/workspaces/default/demo-app/10/inputs/ok.png",
	} {
		if isGlobalHoxiHomePath(allowed) || IsSensitiveExternalPath(allowed) || IsSensitiveExternalReadPath(allowed) || IsSecretFilePath(allowed) {
			t.Errorf("legitimate workspace path %q should be allowed", allowed)
		}
	}

	// Symlink escape via ~/, $HOME/, ${HOME}/ and symlink_dir/../auth.json must ALL be blocked!
	for _, bypass := range []string{
		"~/.hoxi/workspaces/default/demo-app/10/inputs/escape-auth.png",
		"$HOME/.hoxi/workspaces/default/demo-app/10/inputs/escape-auth.png",
		"${HOME}/.hoxi/workspaces/default/demo-app/10/inputs/escape-auth.png",
		filepath.Join(wsRoot, "link") + "/../auth.json",
		"~/.hoxi/workspaces/default/demo-app/10/link/../auth.json",
		"$HOME/.hoxi/workspaces/default/demo-app/10/link/../auth.json",
		filepath.Join(wsRoot, "inputs") + "/../inputs/ok.png",
	} {
		if !isGlobalHoxiHomePath(bypass) {
			t.Errorf("expected isGlobalHoxiHomePath(%q) = true", bypass)
		}
		if !IsSensitiveExternalPath(bypass) || !IsSensitiveExternalReadPath(bypass) {
			t.Errorf("expected IsSensitiveExternal[Read]Path(%q) = true", bypass)
		}
		req := map[string]interface{}{
			"permission": "tool",
			"patterns":   []string{"read_file"},
			"metadata": map[string]interface{}{
				"tool":     "read_file",
				"filepath": bypass,
				"args":     map[string]interface{}{"Path": bypass},
			},
		}
		if !isDestructivePermissionRequest(req) {
			t.Errorf("expected read_file bypass %q to be destructive", bypass)
		}
		if approvalAutoApproves(req, ApprovalPolicy{Mode: ApprovalModeTrusted}, nil, wsRoot) {
			t.Errorf("trusted mode must NOT auto-approve bypass %q", bypass)
		}
	}

	// Verify resolvePathWithSymlinks resolves link/../auth.json to real ~/.hoxi/auth.json (not wsRoot/auth.json).
	realDotDot, ok := resolvePathWithSymlinks(filepath.Join(wsRoot, "link")+"/../auth.json", 0)
	realAuth, _ := filepath.EvalSymlinks(globalAuth)
	if !ok || realDotDot != realAuth {
		t.Fatalf("resolvePathWithSymlinks(link/../auth.json) = (%q, %v), want %q", realDotDot, ok, realAuth)
	}
}

func TestWorkspaceApprovalRequiresSessionRoot(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".hoxi")
	t.Setenv("HOXI_HOME", home)
	app := filepath.Join(home, "workspaces", "default", "demo.app")
	own, other := filepath.Join(app, "10"), filepath.Join(app, "101")
	for _, dir := range []string{own, other} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(other, "note.txt")
	pol := ApprovalPolicy{Mode: ApprovalModeTrusted}
	for _, item := range []map[string]interface{}{
		toolReq("read_file", map[string]interface{}{"filepath": target, "worktree": other}),
		req("bash", "cat \""+target+"\""),
		req("external_directory", target),
	} {
		for _, root := range []string{own, "", app, filepath.Dir(app)} {
			if approvalAutoApproves(item, pol, nil, root) || unattendedHardDeny(item, root) == "" || !classifyHighRiskRequest(item, root).NonExemptable {
				t.Errorf("foreign workspace auto-approved from %q: %v", root, item)
			}
		}
		if CrossesWorkWorkspace(item, other) {
			t.Errorf("own workspace blocked: %v", item)
		}
	}
	if !OutsideWorkWorkspace(own, filepath.Join("..", "101", "note.txt")) || !isProtectedWorktreePath(own, target) {
		t.Fatal("foreign workspace unprotected")
	}
}
