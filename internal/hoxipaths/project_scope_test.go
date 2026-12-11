package hoxipaths

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestNormalizeRelScopePathSymlinkEscapeAndExternalLinkIntoProject(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outside := t.TempDir()
	clientDir := filepath.Join(root, "client", "src")
	if err := os.MkdirAll(clientDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Internal symlink escaping root MUST be rejected (both relative and absolute).
	escapeLink := filepath.Join(root, "escape")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Skip(err)
	}
	if got, err := NormalizeRelScopePath(root, "escape/secret.txt"); err == nil {
		t.Fatalf("expected relative internal symlink escape to be rejected, got %q", got)
	}
	if got, err := NormalizeRelScopePath(root, filepath.Join(root, "escape", "secret.txt")); err == nil {
		t.Fatalf("expected absolute internal symlink escape to be rejected, got %q", got)
	}

	// 2. External symlink pointing INTO root/client MUST be accepted and canonicalized.
	extLink := filepath.Join(outside, "client-link")
	if err := os.Symlink(filepath.Join(root, "client"), extLink); err != nil {
		t.Skip(err)
	}
	got, err := NormalizeRelScopePath(root, filepath.Join(extLink, "src", "app.ts"))
	if err != nil {
		t.Fatalf("expected external symlink pointing inside root to succeed, got %v", err)
	}
	if got != "client/src/app.ts" {
		t.Fatalf("NormalizeRelScopePath(extLink) = %q, want %q", got, "client/src/app.ts")
	}

	// 3. Dangling symlink escaping root MUST be rejected (fail closed).
	danglingLink := filepath.Join(root, "dangling")
	if err := os.Symlink(filepath.Join(outside, "does-not-exist"), danglingLink); err != nil {
		t.Skip(err)
	}
	if got, err := NormalizeRelScopePath(root, "dangling"); err == nil {
		t.Fatalf("expected dangling symlink escape to be rejected, got %q", got)
	}
	if got, err := NormalizeRelScopePath(root, "dangling/child.txt"); err == nil {
		t.Fatalf("expected child under dangling symlink escape to be rejected, got %q", got)
	}

	// 4. Windows drive prefix on POSIX MUST be rejected.
	if runtime.GOOS != "windows" {
		if got, err := NormalizeRelScopePath(root, `C:\Windows\System32\cmd.exe`); err == nil {
			t.Fatalf("expected Windows drive-letter path to be rejected on POSIX, got %q", got)
		}
	}
}
