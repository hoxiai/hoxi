package sandbox

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

func TestLSPProfileValidationAndConfinementRules(t *testing.T) {
	ws := resolvePathSymlinks(t.TempDir())
	scratch := resolvePathSymlinks(t.TempDir())
	nestedEnvDir := filepath.Join(ws, "apps", "api")
	if err := os.MkdirAll(nestedEnvDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rootEnv := filepath.Join(ws, ".env")
	nestedEnv := filepath.Join(nestedEnvDir, ".env.local")
	exampleEnv := filepath.Join(ws, ".env.example")
	for _, f := range []string{rootEnv, nestedEnv, exampleEnv} {
		if err := os.WriteFile(f, []byte("SECRET=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Reject scratch dir overlapping workspace.
	insideWS := filepath.Join(ws, "tmp-lsp")
	if err := os.MkdirAll(insideWS, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := LSPProfile(ws, insideWS, LSPOptions{}); err == nil {
		t.Fatal("expected LSPProfile to reject scratchDir inside workspace")
	}

	// Reject scratch dir inside Hoxi home.
	fakeHome := resolvePathSymlinks(t.TempDir())
	t.Setenv("HOXI_HOME", fakeHome)
	insideHoxi := filepath.Join(fakeHome, "lsp-tmp")
	if err := os.MkdirAll(insideHoxi, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := LSPProfile(ws, insideHoxi, LSPOptions{}); err == nil {
		t.Fatal("expected LSPProfile to reject scratchDir inside HOXI_HOME")
	}

	denyExecDir := filepath.Join(ws, "untrusted-bin")
	if err := os.MkdirAll(denyExecDir, 0o755); err != nil {
		t.Fatal(err)
	}

	profile, err := LSPProfile(ws, scratch, LSPOptions{
		DenyExecRoots: []string{denyExecDir},
	})
	if err != nil {
		t.Fatalf("LSPProfile failed: %v", err)
	}

	if profile.Network.Mode != NetworkDeny {
		t.Fatalf("expected NetworkDeny, got %q", profile.Network.Mode)
	}
	if profile.Filesystem.TemporaryDirectory != scratch {
		t.Fatalf("expected TemporaryDirectory=%q, got %q", scratch, profile.Filesystem.TemporaryDirectory)
	}
	if len(profile.Filesystem.AllowWrite) != 2 || profile.Filesystem.AllowWrite[0].Path != scratch || profile.Filesystem.AllowWrite[1].Path != "/dev" {
		t.Fatalf("unexpected AllowWrite for LSPProfile: %+v", profile.Filesystem.AllowWrite)
	}

	text, err := ProfileText(profile)
	if err != nil {
		t.Fatalf("ProfileText failed: %v", err)
	}
	for _, want := range []string{
		"(deny network-outbound",
		strings.ReplaceAll(scratch, `\`, `\\`),
		strings.ReplaceAll(rootEnv, `\`, `\\`),
		strings.ReplaceAll(nestedEnv, `\`, `\\`),
		strings.ReplaceAll(filepath.Join(hoxipaths.Home(), "sessions"), `\`, `\\`),
		strings.ReplaceAll(denyExecDir, `\`, `\\`),
		"(deny process-exec",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("Seatbelt LSP profile missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "(literal \""+strings.ReplaceAll(exampleEnv, `\`, `\\`)+"\")") {
		t.Fatalf(".env.example should stay readable, got:\n%s", text)
	}

	// Verify Linux bwrap argument generation (works on both macOS and Linux).
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		bwrapArgs, err := BuildBwrapArgs(profile)
		if err != nil {
			t.Fatalf("BuildBwrapArgs(LSPProfile) failed: %v", err)
		}
		joined := strings.Join(bwrapArgs, " ")
		if !strings.Contains(joined, "--unshare-net") {
			t.Fatalf("expected --unshare-net in bwrap LSP args: %v", bwrapArgs)
		}
		if !strings.Contains(joined, "--bind "+scratch+" "+scratch) {
			t.Fatalf("expected scratchDir read-write bind in bwrap LSP args: %v", bwrapArgs)
		}
		if strings.Contains(joined, "--bind "+ws+" "+ws) {
			t.Fatalf("workspace must stay read-only in bwrap LSP args: %v", bwrapArgs)
		}
		if !strings.Contains(joined, "--ro-bind /dev/null "+rootEnv) || !strings.Contains(joined, "--ro-bind /dev/null "+nestedEnv) {
			t.Fatalf("expected workspace .env files to be masked in bwrap LSP args: %v", bwrapArgs)
		}
	}
}

func TestLSPProfileEnforcesLiveConfinement(t *testing.T) {
	if !CanApply() {
		t.Skip("OS sandbox backend unavailable or blocked by outer sandbox")
	}
	ws := resolvePathSymlinks(t.TempDir())
	scratch := resolvePathSymlinks(t.TempDir())
	srcFile := filepath.Join(ws, "main.go")
	envFile := filepath.Join(ws, ".env")
	if err := os.WriteFile(srcFile, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envFile, []byte("SECRET_KEY=topsecret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	profile, err := LSPProfile(ws, scratch, LSPOptions{})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Reading ordinary source file succeeds.
	bin, args, err := WrapShell(profile, "cat "+shellQuote(srcFile)+" >/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	if err := runCommand(bin, args...); err != nil {
		t.Fatalf("expected workspace source read to succeed under LSPProfile: %v", err)
	}

	// 2. Writing into scratchDir succeeds.
	scratchProbe := filepath.Join(scratch, "ok.tmp")
	bin, args, err = WrapShell(profile, "echo ok > "+shellQuote(scratchProbe))
	if err != nil {
		t.Fatal(err)
	}
	if err := runCommand(bin, args...); err != nil {
		t.Fatalf("expected scratchDir write to succeed under LSPProfile: %v", err)
	}

	// 3. Writing into workspace MUST be denied.
	wsProbe := filepath.Join(ws, "mutated.go")
	bin, args, err = WrapShell(profile, "echo bad > "+shellQuote(wsProbe))
	if err != nil {
		t.Fatal(err)
	}
	if err := runCommand(bin, args...); err == nil {
		t.Fatalf("expected workspace write %s to be denied under LSPProfile", wsProbe)
	}

	// 4. Reading workspace .env MUST be denied.
	bin, args, err = WrapShell(profile, "cat "+shellQuote(envFile)+" >/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	if err := runCommand(bin, args...); err == nil {
		t.Fatalf("expected .env read %s to be denied under LSPProfile", envFile)
	}
}
