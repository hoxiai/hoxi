//go:build linux

package sandbox

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyTrustedSystemBinaryRejectsUntrustedFiles(t *testing.T) {
	dir := t.TempDir()

	// Non-executable file is rejected.
	nonExec := filepath.Join(dir, "bwrap-noexec")
	if err := os.WriteFile(nonExec, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := os.Lstat(nonExec)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyTrustedSystemBinary(nonExec, st); err == nil {
		t.Fatal("expected non-executable file to fail trusted binary check")
	}

	// Group/world-writable file is rejected.
	writable := filepath.Join(dir, "bwrap-writable")
	if err := os.WriteFile(writable, []byte("#!/bin/sh\n"), 0o775); err != nil {
		t.Fatal(err)
	}
	st, err = os.Lstat(writable)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyTrustedSystemBinary(writable, st); err == nil {
		t.Fatal("expected group-writable binary to fail trusted binary check")
	}

	// Directory is rejected.
	st, err = os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyTrustedSystemBinary(dir, st); err == nil {
		t.Fatal("expected directory to fail trusted binary check")
	}

	// Non-root user binary is rejected when running unprivileged.
	if os.Geteuid() != 0 {
		userOwned := filepath.Join(dir, "bwrap-user")
		if err := os.WriteFile(userOwned, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		st, err = os.Lstat(userOwned)
		if err != nil {
			t.Fatal(err)
		}
		if err := verifyTrustedSystemBinary(userOwned, st); err == nil {
			t.Fatal("expected non-root binary to fail trusted binary check")
		}
	}
}

func TestBwrapLiveConfinementWhenAvailable(t *testing.T) {
	if !CanApply() {
		t.Skipf("bwrap live confinement unavailable in this environment: %s", UnavailableReason())
	}

	workspace := resolvePathSymlinks(t.TempDir())
	outside := resolvePathSymlinks(t.TempDir())
	envFile := filepath.Join(workspace, ".env")
	if err := os.WriteFile(envFile, []byte("TOP_SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	profile, err := OnDemandProfile(workspace, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Writes inside workspace succeed.
	insideFile := filepath.Join(workspace, "ok.txt")
	bin, args, err := WrapShell(profile, "echo ok > "+shellQuote(insideFile))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(bin, args...).CombinedOutput(); err != nil {
		t.Fatalf("expected workspace write to succeed: %v: %s", err, string(out))
	}

	// 2. Writes outside workspace fail.
	outsideFile := filepath.Join(outside, "escaped.txt")
	bin, args, err = WrapShell(profile, "echo bad > "+shellQuote(outsideFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.Command(bin, args...).Run(); err == nil {
		t.Fatal("expected write outside workspace to be blocked by bwrap")
	}

	// 3. Reading workspace .env returns empty (/dev/null) and never exposes secret.
	bin, args, err = WrapShell(profile, "cat "+shellQuote(envFile))
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(bin, args...).CombinedOutput()
	if err == nil && strings.Contains(string(out), "TOP_SECRET") {
		t.Fatalf("bwrap leaked .env contents: %q", string(out))
	}

	// 3b. Renaming an intermediate writable ancestor of a protected nested .git
	// or .env mount must fail with EBUSY thanks to ancestor mount pinning.
	nestedGit := filepath.Join(workspace, "nested", "repo", ".git")
	if err := os.MkdirAll(nestedGit, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nestedGit, "config"), []byte("[core]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pinProfile, err := OnDemandProfile(workspace, nil)
	if err != nil {
		t.Fatal(err)
	}
	bin, args, err = WrapShell(pinProfile, "mv "+shellQuote(filepath.Join(workspace, "nested"))+" "+shellQuote(filepath.Join(workspace, "moved")))
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.Command(bin, args...).Run(); err == nil {
		t.Fatal("expected mv of intermediate ancestor containing protected .git to fail with EBUSY")
	}

	// 4. Host loopback server is unreachable inside --unshare-net NetworkLocal.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr := ln.Addr().String()
	bin, args, err = WrapShell(profile, `python3 -c 'import socket,sys; s=socket.create_connection((sys.argv[1], int(sys.argv[2])), timeout=1)' `+shellQuote("127.0.0.1")+" "+shellQuote(strings.Split(addr, ":")[1]))
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.Command(bin, args...).Run(); err == nil {
		t.Fatalf("expected host loopback server %s to be unreachable inside bwrap --unshare-net", addr)
	}

	// 5. On-demand profile file round-trip via Manager + WrapProfileFile.
	mgr := NewManager(t.TempDir())
	profilePath, err := mgr.WriteOnDemand(workspace, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !mgr.OnDemandTrusted(profilePath, workspace) {
		t.Fatalf("expected on-demand bwrap profile %s to be trusted", profilePath)
	}
	bin, args, err = WrapProfileFile(profilePath, "/bin/sh", []string{"-c", "echo wrapped-ok"})
	if err != nil {
		t.Fatal(err)
	}
	out, err = exec.Command(bin, args...).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "wrapped-ok") {
		t.Fatalf("WrapProfileFile execution failed: err=%v out=%q", err, string(out))
	}
}
