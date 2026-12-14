package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

func TestSessionExecRootsPreserveDenialsAndEnforceDenyWrite(t *testing.T) {
	home := resolvePathSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", "")

	workspace := resolvePathSymlinks(t.TempDir())
	versionDir := filepath.Join(home, ".hoxi", "work", "packages", "ecom-ops", "versions", "1.0.0")
	currentLink := filepath.Join(home, ".hoxi", "work", "packages", "ecom-ops", "current")
	runtimeDir := filepath.Join(home, ".hoxi", "work", "runtimes", "ecom-ops")
	storesDir := filepath.Join(home, ".hoxi", "work", "stores")
	envProfile := filepath.Join(home, ".hoxi", "work", "env-profile.json")

	for _, d := range []string{versionDir, runtimeDir, storesDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(versionDir, currentLink); err != nil {
		t.Fatal(err)
	}

	// A writable alias for a selected directory must not survive the overlay.
	base, err := DefaultProfile(workspace, NetworkDeny, currentLink, runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an upstream profile that broadly denied reading ~/.hoxi/work/packages.
	base.Filesystem.DenyRead = append(base.Filesystem.DenyRead, PathRule{
		Path: filepath.Join(home, ".hoxi", "work", "packages"),
		Kind: PathSubtree,
	})

	base.Filesystem.DenyRead = append(base.Filesystem.DenyRead, PathRule{Path: runtimeDir, Kind: PathLiteral})
	profile, err := WithReadOnlyExecRoots(base, versionDir, runtimeDir)
	if err != nil {
		t.Fatal(err)
	}

	for _, stripped := range []string{currentLink, versionDir, runtimeDir} {
		if hasPathRule(profile.Filesystem.AllowWrite, stripped, PathSubtree) {
			t.Errorf("AllowWrite must not keep app bundle/runtime root %s", stripped)
		}
	}
	for _, mustDenyWrite := range []string{
		currentLink,
		versionDir,
		runtimeDir,
		filepath.Join(home, ".hoxi", "work", "packages"),
		filepath.Join(home, ".hoxi", "work", "runtimes"),
		filepath.Join(home, ".hoxi", "work", "toolchains"),
		storesDir,
	} {
		if !hasPathRule(profile.Filesystem.DenyWrite, mustDenyWrite, PathSubtree) {
			t.Errorf("DenyWrite missing subtree %s", mustDenyWrite)
		}
	}
	if !hasPathRule(profile.Filesystem.DenyWrite, envProfile, PathLiteral) {
		t.Errorf("DenyWrite missing literal %s", envProfile)
	}
	if !hasPathRule(profile.Filesystem.DenyRead, storesDir, PathSubtree) {
		t.Errorf("DenyRead missing stores subtree %s", storesDir)
	}
	if !hasPathRule(profile.Filesystem.DenyRead, envProfile, PathLiteral) {
		t.Errorf("DenyRead missing env-profile.json literal %s", envProfile)
	}
	if !hasPathRule(profile.Filesystem.DenyRead, filepath.Join(home, ".hoxi", "work", "packages"), PathSubtree) ||
		!hasPathRule(profile.Filesystem.DenyRead, runtimeDir, PathLiteral) {
		t.Error("bundle removed an inherited read denial")
	}

	text, err := ProfileText(profile)
	if err != nil {
		t.Fatalf("ProfileText failed: %v", err)
	}
	for _, want := range []string{
		"(allow process-exec)",
		"(allow file-read*)",
		strings.ReplaceAll(versionDir, `\`, `\\`),
		strings.ReplaceAll(runtimeDir, `\`, `\\`),
		strings.ReplaceAll(storesDir, `\`, `\\`),
	} {
		if !strings.Contains(text, want) {
			t.Errorf("rendered profile missing %q:\n%s", want, text)
		}
	}
}

func TestExecRootsAndInstallerRejectInvalidInputsAndSymlinkEscapes(t *testing.T) {
	home := resolvePathSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", "")

	if _, err := WithReadOnlyExecRoots(Profile{}); err == nil {
		t.Fatal("expected empty root list to fail")
	}
	scratch := resolvePathSymlinks(t.TempDir())
	for _, bad := range []string{"", " ", "../stores", "a/b", ".git", "current", "hoxi.json"} {
		if _, err := WithReadOnlyExecRoots(Profile{}, bad); err == nil {
			t.Errorf("expected invalid root %q to be rejected", bad)
		}
		if _, err := InstallerProfile(NetworkDeny, scratch, bad); err == nil {
			t.Errorf("expected installer invalid root %q to be rejected", bad)
		}
	}

	// Symlink escape: packages/evil-app/current -> ~/.ssh
	sshDir := filepath.Join(home, ".ssh")
	pkgAppDir := filepath.Join(home, ".hoxi", "work", "packages", "evil-app")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallerProfile(NetworkAllow, scratch, sshDir); err == nil {
		t.Fatal("credential directory must not become an installation root")
	}
	if err := os.MkdirAll(pkgAppDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sshDir, filepath.Join(pkgAppDir, "current")); err != nil {
		t.Fatal(err)
	}
	if _, err := WithReadOnlyExecRoots(Profile{}, filepath.Join(pkgAppDir, "current")); err == nil {
		t.Fatal("expected symlink escape from packages/<appId>/current to ~/.ssh to fail")
	}

	// Symlink escape: runtimes/evil-rt -> ~/.hoxi
	runtimesRoot := filepath.Join(home, ".hoxi", "work", "runtimes")
	if err := os.MkdirAll(runtimesRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, ".hoxi"), filepath.Join(runtimesRoot, "evil-rt")); err != nil {
		t.Fatal(err)
	}
	if _, err := WithReadOnlyExecRoots(Profile{}, filepath.Join(runtimesRoot, "evil-rt")); err == nil {
		t.Fatal("expected symlink escape from runtimes/<appId> to fail")
	}
	if _, err := InstallerProfile(NetworkDeny, scratch, filepath.Join(runtimesRoot, "evil-rt")); err == nil {
		t.Fatal("expected installer profile to reject symlinked runtime escaping runtimes root")
	}
	alias := filepath.Join(runtimesRoot, "alias")
	sibling := filepath.Join(runtimesRoot, "other")
	if err := os.Symlink(sibling, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallerProfile(NetworkDeny, scratch, alias); err == nil {
		t.Fatal("installer accepted a dangling runtime link")
	}
	if err := os.Mkdir(sibling, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallerProfile(NetworkDeny, scratch, alias); err == nil {
		t.Fatal("installer granted writes to another runtime")
	}
}

func TestWithReadOnlyExecRootsValidatesAndDeniesWrites(t *testing.T) {
	home := resolvePathSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", "")

	workspace := resolvePathSymlinks(t.TempDir())
	base, err := DefaultProfile(workspace, NetworkDeny)
	if err != nil {
		t.Fatal(err)
	}

	pkgCurrent := filepath.Join(home, ".hoxi", "work", "packages", "analytics", "current")
	rtDir := filepath.Join(home, ".hoxi", "work", "runtimes", "analytics")
	for _, d := range []string{pkgCurrent, rtDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	updated, err := WithReadOnlyExecRoots(base, pkgCurrent, rtDir)
	if err != nil {
		t.Fatalf("WithReadOnlyExecRoots failed: %v", err)
	}
	if !hasPathRule(updated.Filesystem.DenyWrite, pkgCurrent, PathSubtree) ||
		!hasPathRule(updated.Filesystem.DenyWrite, rtDir, PathSubtree) {
		t.Fatalf("expected DenyWrite on read-only exec roots, got %+v", updated.Filesystem.DenyWrite)
	}

	rejected := []string{
		"",
		"relative/path",
		"~/bin",
		"/",
		home,
		"/private/tmp",
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".hoxi", "work", "stores"),
		filepath.Join(home, ".hoxi", "sessions"),
		filepath.Join(workspace, ".git"),
		filepath.Join(pkgCurrent, "missing-subdir"),
		pkgCurrent + "/../current",
	}
	for _, bad := range rejected {
		if _, err := WithReadOnlyExecRoots(base, bad); err == nil {
			t.Errorf("expected WithReadOnlyExecRoots(%q) to fail", bad)
		}
	}
}

func TestInstallerProfileStrictlyConfinesWritesAndHardDeniesTargets(t *testing.T) {
	home := resolvePathSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", "")

	toolchains := resolvePathSymlinks(hoxipaths.WorkToolchainsDir())
	appRuntime := resolvePathSymlinks(filepath.Join(hoxipaths.WorkRuntimesDir(), "demo"))
	scratch := resolvePathSymlinks(t.TempDir())
	for _, dir := range []string{toolchains, appRuntime, hoxipaths.WorkStoresDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	profile, err := InstallerProfile(NetworkAllow, scratch, toolchains, appRuntime)
	if err != nil {
		t.Fatal(err)
	}
	if len(profile.Filesystem.AllowWrite) != 3 || profile.Filesystem.TemporaryDirectory != scratch {
		t.Fatal("expected only the explicit writable roots and the run scratch directory")
	}

	if !hasPathRule(profile.Filesystem.AllowWrite, toolchains, PathSubtree) {
		t.Fatalf("installer AllowWrite missing toolchains %s", toolchains)
	}
	if !hasPathRule(profile.Filesystem.AllowWrite, appRuntime, PathSubtree) {
		t.Fatalf("installer AllowWrite missing app runtime %s", appRuntime)
	}
	for _, rule := range profile.Filesystem.AllowWrite {
		if rule.Kind != PathSubtree {
			t.Fatalf("unexpected AllowWrite rule kind: %+v", rule)
		}
		if rule.Path != toolchains && rule.Path != appRuntime && rule.Path != scratch {
			t.Fatalf("installer AllowWrite contains unauthorized path: %s", rule.Path)
		}
	}
	if len(profile.Filesystem.NameDenyExemptions) != 0 {
		t.Fatalf("installer profile must not grant NameDenyExemptions: %+v", profile.Filesystem.NameDenyExemptions)
	}
	for _, name := range []string{".git", "hoxi.json"} {
		if !containsString(profile.Filesystem.DenyNames, name) {
			t.Errorf("installer DenyNames missing %q", name)
		}
	}

	// Verify hard-denies: ~/.hoxi protected files, packages/stores, home shell rc files, global system dirs.
	for _, protectedLiteral := range []string{
		filepath.Join(home, ".hoxi", "models.json"),
		filepath.Join(home, ".hoxi", "work-apps.json"),
		filepath.Join(home, ".hoxi", "work", "env-profile.json"),
		filepath.Join(home, ".zshrc"),
		filepath.Join(home, ".bashrc"),
		filepath.Join(home, ".bash_profile"),
		filepath.Join(home, ".zprofile"),
		filepath.Join(home, ".profile"),
	} {
		if !hasPathRule(profile.Filesystem.DenyWrite, protectedLiteral, PathLiteral) {
			t.Errorf("installer DenyWrite missing literal %s", protectedLiteral)
		}
	}
	for _, protectedSubtree := range []string{
		filepath.Join(home, ".hoxi", "sessions"),
		filepath.Join(home, ".hoxi", "work", "packages"),
		filepath.Join(home, ".hoxi", "work", "stores"),
		filepath.Join(home, ".hoxi", "work", "workspace"),
		filepath.Join(home, ".config", "fish"),
		"/System",
		"/Library",
		"/Applications",
		"/usr",
		"/bin",
		"/sbin",
		"/etc",
		"/private/etc",
		"/opt",
	} {
		if !hasPathRule(profile.Filesystem.DenyWrite, protectedSubtree, PathSubtree) {
			t.Errorf("installer DenyWrite missing subtree %s", protectedSubtree)
		}
	}

	text, err := ProfileText(profile)
	if err != nil {
		t.Fatalf("ProfileText(installer) failed: %v", err)
	}
	for _, want := range []string{
		"(allow network-outbound)",
		`(^|/)\.git(/|$)`,
		`(^|/)hoxi\.json(/|$)`,
		".zshrc",
		`"` + strings.ReplaceAll(filepath.Clean("/usr"), `\`, `\\`) + `"`,
		`"` + strings.ReplaceAll(filepath.Clean("/etc"), `\`, `\\`) + `"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("installer Seatbelt text missing %q:\n%s", want, text)
		}
	}

	for _, dir := range []string{home, hoxipaths.Home(), hoxipaths.WorkRuntimesDir(), hoxipaths.WorkStoresDir(), resolvePathSymlinks(os.TempDir()), ""} {
		if _, err := InstallerProfile(NetworkDeny, scratch, dir); err == nil {
			t.Fatalf("accepted unsafe root %q", dir)
		}
	}
	probe, err := InstallerProfile("", scratch)
	if err != nil || probe.Network.Mode != NetworkDeny || len(probe.Filesystem.AllowWrite) != 1 || probe.Filesystem.AllowWrite[0].Path != scratch {
		t.Fatalf("probe should have scratch-only access: %+v %v", probe, err)
	}
}

func TestWorkSandboxRulesEnforcedWhenSeatbeltAvailable(t *testing.T) {
	if !CanApply() {
		t.Skip("seatbelt sandbox_apply unavailable or blocked by outer sandbox")
	}
	home := resolvePathSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", "")

	workspace := resolvePathSymlinks(t.TempDir())
	pkgCurrent := filepath.Join(home, ".hoxi", "work", "packages", "demo-app", "current")
	rtDir := filepath.Join(home, ".hoxi", "work", "runtimes", "demo-app")
	toolchains := filepath.Join(home, ".hoxi", "work", "toolchains")
	storesDir := filepath.Join(home, ".hoxi", "work", "stores")
	for _, d := range []string{pkgCurrent, filepath.Join(rtDir, "venv"), filepath.Join(toolchains, "bin"), storesDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	toolScript := filepath.Join(pkgCurrent, "run.sh")
	if err := os.WriteFile(toolScript, []byte("#!/bin/sh\necho bundle-ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	storeSecret := filepath.Join(storesDir, "amz.json")
	if err := os.WriteFile(storeSecret, []byte(`{"token":"secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	base, err := DefaultProfile(workspace, NetworkDeny)
	if err != nil {
		t.Fatal(err)
	}
	sessProfile, err := WithReadOnlyExecRoots(base, pkgCurrent, rtDir)
	if err != nil {
		t.Fatal(err)
	}
	execCheck := func(p Profile, cmd string) error {
		bin, args, err := WrapShell(p, cmd)
		if err != nil {
			t.Fatal(err)
		}
		return runCommand(bin, args...)
	}
	if err := execCheck(sessProfile, shellQuote(toolScript)); err != nil {
		t.Fatalf("session could not execute bound package script: %v", err)
	}
	if err := execCheck(sessProfile, "echo tamper > "+shellQuote(filepath.Join(pkgCurrent, "tamper.txt"))); err == nil {
		t.Fatal("session mutated bound package bundle")
	}
	if err := execCheck(sessProfile, "echo tamper > "+shellQuote(filepath.Join(rtDir, "tamper.txt"))); err == nil {
		t.Fatal("session mutated bound runtime dir")
	}
	if err := execCheck(sessProfile, "cat "+shellQuote(storeSecret)); err == nil {
		t.Fatal("session read protected work store secret")
	}
	if err := execCheck(base, "cat "+shellQuote(storeSecret)); err == nil {
		t.Fatal("unbound session read protected state")
	}
	if err := execCheck(base, "echo tamper > "+shellQuote(filepath.Join(rtDir, "unbound.txt"))); err == nil {
		t.Fatal("unbound session modified an installed runtime")
	}

	scratch := resolvePathSymlinks(t.TempDir())
	instProfile, err := InstallerProfile(NetworkDeny, scratch, toolchains, rtDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := execCheck(instProfile, "echo ok > "+shellQuote(filepath.Join(toolchains, "bin", "uv.txt"))); err != nil {
		t.Fatalf("installer could not write toolchains: %v", err)
	}
	if err := execCheck(instProfile, "echo ok > "+shellQuote(filepath.Join(rtDir, "venv", "venv.txt"))); err != nil {
		t.Fatalf("installer could not write app runtime: %v", err)
	}
	for _, blocked := range []string{
		filepath.Join(workspace, "other-temp.txt"),
		filepath.Join(pkgCurrent, "evil.txt"),
		filepath.Join(storesDir, "evil.txt"),
		filepath.Join(home, ".zshrc"),
		filepath.Join(home, ".hoxi", "models.json"),
		filepath.Join(rtDir, "hoxi.json"),
	} {
		if err := execCheck(instProfile, "echo bad > "+shellQuote(blocked)); err == nil {
			t.Fatalf("installer unexpectedly wrote to %s", blocked)
		}
	}
}

func hasPathRule(rules []PathRule, target string, kind PathKind) bool {
	want := resolvePathSymlinks(target)
	for _, r := range rules {
		if r.Kind != kind {
			continue
		}
		if r.Path == target || r.Path == want || resolvePathSymlinks(r.Path) == want {
			return true
		}
	}
	return false
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func TestCloneProfilePreservesDenyExecAndWriteRestrictions(t *testing.T) {
	home := resolvePathSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", "")

	workspace := resolvePathSymlinks(t.TempDir())
	roDir := filepath.Join(workspace, "locked")
	rwDir := filepath.Join(workspace, "allowed")
	pkgCurrent := filepath.Join(home, ".hoxi", "work", "packages", "demo-app", "current")
	rtDir := filepath.Join(home, ".hoxi", "work", "runtimes", "demo-app")
	for _, d := range []string{roDir, rwDir, pkgCurrent, rtDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	base, err := DefaultProfile(workspace, NetworkDeny)
	if err != nil {
		t.Fatal(err)
	}
	scoped, err := ApplyPathScope(base, workspace, PathScope{
		ReadOnlyPaths: []string{"locked"},
		WritablePaths: []string{"allowed"},
	})
	if err != nil {
		t.Fatalf("ApplyPathScope failed: %v", err)
	}
	if len(scoped.Filesystem.DenyExec) == 0 || len(scoped.Filesystem.WriteRestrictions) == 0 {
		t.Fatalf("expected ApplyPathScope to populate DenyExec and WriteRestrictions, got %+v", scoped.Filesystem)
	}

	// Direct clone must preserve both fields and deep-copy WriteRestrictions slices.
	idx := len(base.Filesystem.WriteRestrictions)
	if len(scoped.Filesystem.WriteRestrictions) <= idx || scoped.Filesystem.WriteRestrictions[idx].Root.Path != workspace {
		t.Fatal("missing workspace restriction")
	}
	cloned := cloneProfile(scoped)
	if !hasPathRule(cloned.Filesystem.DenyExec, roDir, PathSubtree) {
		t.Fatalf("cloneProfile dropped DenyExec for %s: %+v", roDir, cloned.Filesystem.DenyExec)
	}
	if len(cloned.Filesystem.WriteRestrictions) != len(scoped.Filesystem.WriteRestrictions) ||
		!hasPathRule(cloned.Filesystem.WriteRestrictions[idx].AllowWrite, rwDir, PathSubtree) {
		t.Fatalf("cloneProfile dropped WriteRestrictions: %+v", cloned.Filesystem.WriteRestrictions)
	}
	cloned.Filesystem.DenyExec[0].Path = "/mutated/deny-exec"
	cloned.Filesystem.WriteRestrictions[idx].AllowWrite[0].Path = "/mutated/allow-write"
	if hasPathRule(scoped.Filesystem.DenyExec, "/mutated/deny-exec", PathSubtree) ||
		hasPathRule(scoped.Filesystem.WriteRestrictions[idx].AllowWrite, "/mutated/allow-write", PathSubtree) {
		t.Fatal("mutating cloned DenyExec or WriteRestrictions aliased original profile")
	}

	// Higher-level wrappers using cloneProfile must also retain DenyExec and WriteRestrictions.
	withExec, err := WithReadOnlyExecRoots(scoped, pkgCurrent)
	if err != nil {
		t.Fatalf("WithReadOnlyExecRoots failed: %v", err)
	}
	for name, p := range map[string]Profile{"clone": cloneProfile(scoped), "WithReadOnlyExecRoots": withExec} {
		if !hasPathRule(p.Filesystem.DenyExec, roDir, PathSubtree) {
			t.Errorf("%s dropped DenyExec for %s: %+v", name, roDir, p.Filesystem.DenyExec)
		}
		if len(p.Filesystem.WriteRestrictions) != len(scoped.Filesystem.WriteRestrictions) ||
			!hasPathRule(p.Filesystem.WriteRestrictions[idx].AllowWrite, rwDir, PathSubtree) {
			t.Errorf("%s dropped WriteRestrictions: %+v", name, p.Filesystem.WriteRestrictions)
		}
		text, err := ProfileText(p)
		if err != nil {
			t.Fatalf("ProfileText(%s) failed: %v", name, err)
		}
		if !strings.Contains(text, "(deny process-exec") || !strings.Contains(text, strings.ReplaceAll(roDir, `\`, `\\`)) {
			t.Errorf("%s rendered profile lost DenyExec:\n%s", name, text)
		}
		if !strings.Contains(text, "(require-not (require-all") || !strings.Contains(text, strings.ReplaceAll(rwDir, `\`, `\\`)) {
			t.Errorf("%s rendered profile lost WriteRestrictions:\n%s", name, text)
		}
	}
}
