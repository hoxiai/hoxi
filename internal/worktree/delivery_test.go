package worktree

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDeliveryRequiresWorktreeChanges(t *testing.T) {
	for _, mode := range []string{"patch", "merge"} {
		t.Run(mode, func(t *testing.T) {
			root := initTempGitRepo(t)
			mgr := NewManager(root)
			const sid = "ses_delivery"
			wt, err := mgr.Create(sid)
			if err != nil {
				t.Fatal(err)
			}
			if err := mgr.ApplyChangesWithMessage(sid, mode, "delivery"); !errors.Is(err, ErrNoWorktreeChanges) {
				t.Fatalf("clean delivery = %v", err)
			}
			if err := mgr.Apply(sid, mode); err != nil {
				t.Fatalf("ordinary clean apply = %v", err)
			}
			if err := os.WriteFile(filepath.Join(wt.Directory, "delivery.txt"), []byte("ready"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := mgr.ApplyChangesWithMessage(sid, mode, "delivery"); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(filepath.Join(root, "delivery.txt")); err != nil || string(data) != "ready" {
				t.Fatalf("workspace delivery = %q, %v", data, err)
			}
		})
	}
}

func TestDeliveryRejectsNoOpWhenTargetAlreadyHasIdenticalContent(t *testing.T) {
	for _, mode := range []string{"patch", "merge"} {
		t.Run(mode, func(t *testing.T) {
			root := initTempGitRepo(t)
			mgr := NewManager(root)
			const sid = "ses_identical"
			wt, err := mgr.Create(sid)
			if err != nil {
				t.Fatal(err)
			}
			// Both target and worktree independently commit the exact same file content.
			if err := os.WriteFile(filepath.Join(root, "same.txt"), []byte("identical content\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "unrelated.txt"), []byte("keep me\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := runGit(root, "add", "same.txt", "unrelated.txt"); err != nil {
				t.Fatal(err)
			}
			if _, err := runGit(root, "commit", "-m", "target already has same content"); err != nil {
				t.Fatal(err)
			}
			headBefore, err := runGit(root, "rev-parse", "HEAD")
			if err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(filepath.Join(wt.Directory, "same.txt"), []byte("identical content\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := runGit(wt.Directory, "add", "same.txt"); err != nil {
				t.Fatal(err)
			}
			if _, err := runGit(wt.Directory, "commit", "-m", "worktree writes identical content"); err != nil {
				t.Fatal(err)
			}

			if err := mgr.ApplyChangesWithMessage(sid, mode, "delivery"); !errors.Is(err, ErrNoWorktreeChanges) {
				t.Fatalf("mode %s: expected ErrNoWorktreeChanges when target already has identical content, got %v", mode, err)
			}
			headAfter, err := runGit(root, "rev-parse", "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			if headAfter != headBefore {
				t.Fatalf("mode %s: target HEAD moved on no-op delivery: %s -> %s", mode, headBefore, headAfter)
			}
			if status, err := runGit(root, "status", "--porcelain"); err != nil || status != "" {
				t.Fatalf("mode %s: expected clean target status after rejected no-op delivery, got %q (err=%v)", mode, status, err)
			}
			if got, err := os.ReadFile(filepath.Join(root, "unrelated.txt")); err != nil || string(got) != "keep me\n" {
				t.Fatalf("mode %s: unrelated target file disturbed: %q (%v)", mode, got, err)
			}
		})
	}
}
