package hoxipaths

import (
	"path/filepath"
	"testing"
)

func TestWorkPathHelpersRespectHomeAndHOXIHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", "")

	base := filepath.Join(home, ".hoxi", "work")
	if got := WorkDir(); got != base {
		t.Fatalf("WorkDir() = %q, want %q", got, base)
	}
	if got, want := WorkPackagesDir(), filepath.Join(base, "packages"); got != want {
		t.Fatalf("WorkPackagesDir() = %q, want %q", got, want)
	}
	if got, want := WorkToolchainsDir(), filepath.Join(base, "toolchains"); got != want {
		t.Fatalf("WorkToolchainsDir() = %q, want %q", got, want)
	}
	if got, want := WorkRuntimesDir(), filepath.Join(base, "runtimes"); got != want {
		t.Fatalf("WorkRuntimesDir() = %q, want %q", got, want)
	}
	if got, want := WorkWorkspaceDir(), filepath.Join(base, "workspace"); got != want {
		t.Fatalf("WorkWorkspaceDir() = %q, want %q", got, want)
	}
	if got, want := WorkStoresDir(), filepath.Join(base, "stores"); got != want {
		t.Fatalf("WorkStoresDir() = %q, want %q", got, want)
	}
	if got, want := WorkEnvProfilePath(), filepath.Join(base, "env-profile.json"); got != want {
		t.Fatalf("WorkEnvProfilePath() = %q, want %q", got, want)
	}
	if got, want := WorkAppRegistryPath(), filepath.Join(home, ".hoxi", "work-apps.json"); got != want {
		t.Fatalf("WorkAppRegistryPath() = %q, want %q", got, want)
	}

	customHome := t.TempDir()
	t.Setenv("HOXI_HOME", customHome)
	customWork := filepath.Join(customHome, "work")
	if got := WorkDir(); got != customWork {
		t.Fatalf("WorkDir() with HOXI_HOME = %q, want %q", got, customWork)
	}
	for name, got := range map[string]string{
		"packages": WorkPackagesDir(), "runtimes": WorkRuntimesDir(), "workspace": WorkWorkspaceDir(),
		"stores": WorkStoresDir(), "toolchains": WorkToolchainsDir(), "env-profile.json": WorkEnvProfilePath(),
	} {
		if want := filepath.Join(customWork, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestWorkIdentifierValidationRejectsTraversalAndReservedNames(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())

	valid := []string{"ecom-ops", "analytics_v2", "com.acme.ops", "app1"}
	for _, id := range valid {
		got, err := ValidateWorkAppID(id)
		if err != nil || got != id {
			t.Fatalf("ValidateWorkAppID(%q) = (%q, %v), want (%q, nil)", id, got, err, id)
		}
	}

	invalid := []string{
		"",
		" ",
		" ecom",
		"ecom ",
		".",
		"..",
		"../stores",
		"a..b",
		"foo/bar",
		`foo\bar`,
		".git",
		".hidden",
		"-flag",
		"current",
		"versions",
		"hoxi.json",
		"env-profile.json",
		"work-apps.json",
		"models.json",
		"app\x00id",
		"app\nid",
	}
	for _, bad := range invalid {
		if _, err := ValidateWorkAppID(bad); err == nil {
			t.Errorf("ValidateWorkAppID(%q) unexpectedly succeeded", bad)
		}
	}
	if _, err := ValidateWorkSegment("../1.0.0"); err == nil {
		t.Fatal("accepted a traversal segment")
	}
}

func TestSensitiveWorkStateFilesRemainProtected(t *testing.T) {
	customHome := t.TempDir()
	t.Setenv("HOXI_HOME", customHome)

	mustProtectNames := []string{
		"work-apps.json",
		"work-apps.json.lock",
		"env-profile.json",
		"env-profile.json.lock",
		"work/env-profile.json",
		"work/env-profile.json.lock",
		"credentials.json",
		"credentials.json.lock",
		"credentials.key",
		"credentials.key.lock",
		"work/credentials.json",
		"work/credentials.json.lock",
		"work/credentials.key",
		"work/credentials.key.lock",
		"work-stores.json",
		"work/stores.json",
		"work/packages.json",
	}
	for _, name := range mustProtectNames {
		if !IsProtectedStateFile(name) {
			t.Errorf("expected %q to be registered in ProtectedStateFiles", name)
		}
	}

	protectedPaths := []string{
		WorkAppRegistryPath(),
		WorkAppRegistryPath() + ".lock",
		WorkEnvProfilePath(),
		WorkEnvProfilePath() + ".lock",
		WorkCredentialsPath(),
		WorkCredentialsPath() + ".lock",
		WorkCredentialsKeyPath(),
		WorkCredentialsKeyPath() + ".lock",
		WorkStoresDir(),
		filepath.Join(WorkStoresDir(), "demo"),
		filepath.Join(WorkStoresDir(), "demo.json"),
		filepath.Join(WorkStoresDir(), "nested", "token.json"),
		filepath.Join("/Users/alice/.hoxi/work/env-profile.json"),
		filepath.Join("/Users/alice/.hoxi/work/credentials.json"),
		filepath.Join("/Users/alice/.hoxi/work/credentials.key"),
		filepath.Join("/Users/alice/.hoxi/work/stores/amz.json"),
		".hoxi/work/stores/secret.json",
	}
	for _, p := range protectedPaths {
		if !IsProtectedWorkStatePath(p) {
			t.Errorf("expected IsProtectedWorkStatePath(%q) = true", p)
		}
		if !IsDeniedDocOrSpreadsheetPath(p) && customHome == "" {
			t.Errorf("expected IsDeniedDocOrSpreadsheetPath(%q) = true", p)
		}
	}
	// Paths under ~/.hoxi (not custom non-dot HOXI_HOME) are also denied by doc/spreadsheet guard.
	for _, dotHoxiPath := range []string{
		"/Users/alice/.hoxi/work/env-profile.json",
		"/Users/alice/.hoxi/work/stores/amz.json",
		"/Users/alice/.hoxi/work-apps.json",
	} {
		if !IsDeniedDocOrSpreadsheetPath(dotHoxiPath) {
			t.Errorf("expected IsDeniedDocOrSpreadsheetPath(%q) = true", dotHoxiPath)
		}
	}

	nonProtectedPaths := []string{
		"",
		WorkWorkspaceDir(),
		filepath.Join(WorkWorkspaceDir(), "draft.md"),
		filepath.Join(WorkPackagesDir(), "demo"),
		filepath.Join(WorkPackagesDir(), "demo", "SKILL.md"),
		filepath.Join(WorkRuntimesDir(), "demo"),
		WorkToolchainsDir(),
	}
	for _, p := range nonProtectedPaths {
		if IsProtectedWorkStatePath(p) {
			t.Errorf("expected IsProtectedWorkStatePath(%q) = false", p)
		}
	}
}

func TestIsDeniedDocOrSpreadsheetPathAllowsWorkWorkspacesAndBlocksSensitivePaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", "")

	hoxiDir := filepath.Join(home, ".hoxi")
	storeWS := filepath.Join(hoxiDir, "workspaces", "default", "storeapp", "10")

	allowed := []string{
		filepath.Join(storeWS, "images", "hero.png"),
		filepath.Join(storeWS, "catalog.xlsx"),
		filepath.Join(storeWS, "brief.docx"),
		filepath.Join(storeWS, ".hoxi", "attachments", "upload.png"),
		filepath.Join(hoxiDir, "workspaces", "default", "storeapp", "~3130", "assets", "cover.webp"),
		filepath.Join(hoxiDir, "workspaces", "default", "notes", "plan.md"),
		filepath.Join(hoxiDir, "workspaces", "tenant-a", "storeapp", "10", "report.pdf"),
		"/Users/alice/.hoxi/workspaces/default/storeapp/10/banner.png",
		"~/.hoxi/workspaces/default/storeapp/10/export.xlsx",
		`C:\Users\alice\.hoxi\workspaces\default\storeapp\10\banner.png`,
	}
	for _, p := range allowed {
		if IsDeniedDocOrSpreadsheetPath(p) {
			t.Errorf("expected Work workspace path %q to be allowed, but got denied", p)
		}
	}

	denied := []string{
		// Workspace-internal sensitive paths
		filepath.Join(storeWS, ".hoxi", "config.json"),
		filepath.Join(storeWS, ".hoxi", "workspaces", "default", "storeapp", "10", "nested.png"),
		filepath.Join(storeWS, ".git", "config"),
		filepath.Join(storeWS, ".env"),
		filepath.Join(storeWS, ".env.production"),
		filepath.Join(storeWS, ".envrc"),
		filepath.Join(storeWS, "server.pem"),
		filepath.Join(storeWS, "private.key"),
		filepath.Join(storeWS, ".vscode", "settings.json"),
		filepath.Join(storeWS, ".claude", "settings.json"),
		// Parent traversal inside or out of workspace
		storeWS + "/../11/other.png",
		storeWS + "/../../../../auth.json",
		"/Users/alice/.hoxi/workspaces/default/storeapp/10/sub/../file.png",
		// Host ~/.hoxi protected state
		filepath.Join(hoxiDir, "auth.json"),
		filepath.Join(hoxiDir, "hoxi.db"),
		filepath.Join(hoxiDir, "work-apps.json"),
		filepath.Join(hoxiDir, "work", "stores", "storeapp.json"),
		filepath.Join(hoxiDir, "work", "credentials.json"),
		filepath.Join(hoxiDir, "work", "credentials.key"),
		filepath.Join(hoxiDir, "credentials.json"),
		filepath.Join(hoxiDir, "workspaces"),
		filepath.Join(hoxiDir, "workspaces", "default", "auth.json"),
		// Root-owned or non-global project .hoxi/workspaces must NOT be exempted
		"/root/.hoxi/workspaces/default/storeapp/10/file.png",
		"/var/root/.hoxi/workspaces/default/storeapp/10/file.png",
		"/Users/alice/projects/demo/.hoxi/workspaces/default/storeapp/10/file.png",
	}
	for _, p := range denied {
		if !IsDeniedDocOrSpreadsheetPath(p) {
			t.Errorf("expected sensitive/escape path %q to be DENIED, but got allowed", p)
		}
	}
}
