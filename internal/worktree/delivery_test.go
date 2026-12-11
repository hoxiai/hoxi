package worktree

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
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

func TestPatchDeliveryPreservesSubmodulePointerUpdateWhenRegularFileUnchanged(t *testing.T) {
	subOrigin := initTempGitRepo(t)
	if err := os.WriteFile(filepath.Join(subOrigin, "lib.txt"), []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(subOrigin, "add", "lib.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(subOrigin, "commit", "-m", "sub v1"); err != nil {
		t.Fatal(err)
	}
	subCommit1, err := runGit(subOrigin, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}

	root := initTempGitRepo(t)
	if _, err := runGit(root, "-c", "protocol.file.allow=always", "submodule", "add", subOrigin, "deps/sub"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(root, "commit", "-m", "add submodule"); err != nil {
		t.Fatal(err)
	}

	// Advance subOrigin to a second commit.
	if err := os.WriteFile(filepath.Join(subOrigin, "lib.txt"), []byte("v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(subOrigin, "add", "lib.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(subOrigin, "commit", "-m", "sub v2"); err != nil {
		t.Fatal(err)
	}
	subCommit2, err := runGit(subOrigin, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if subCommit1 == subCommit2 {
		t.Fatal("expected distinct submodule commits")
	}

	mgr := NewManager(root)
	const sid = "ses_submod"
	wt, err := mgr.Create(sid)
	if err != nil {
		t.Fatal(err)
	}

	// Target already has identical regular file content.
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("same\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(root, "add", "notes.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(root, "commit", "-m", "target already has notes"); err != nil {
		t.Fatal(err)
	}

	// Worktree writes the same regular file AND advances the submodule pointer.
	if err := os.WriteFile(filepath.Join(wt.Directory, "notes.txt"), []byte("same\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(wt.Directory, "update-index", "--cacheinfo", "160000,"+subCommit2+",deps/sub"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(wt.Directory, "add", "notes.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(wt.Directory, "commit", "-m", "bump submodule and touch notes"); err != nil {
		t.Fatal(err)
	}

	if err := mgr.ApplyChangesWithMessage(sid, "patch", "deliver submodule bump"); err != nil {
		t.Fatalf("patch delivery unexpectedly failed on valid submodule update: %v", err)
	}
	stageOut, err := runGit(root, "ls-files", "--stage", "--", "deps/sub")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stageOut, "160000 "+subCommit2) {
		t.Fatalf("expected target git index to point to %s, got %q", subCommit2, stageOut)
	}

	// Verify workingTreeTransaction reports no changes when a submodule index
	// entry is untouched, rather than blindly assuming directories changed.
	noopTx, err := beginWorkingTreeTransaction(root, []string{"deps/sub"})
	if err != nil {
		t.Fatal(err)
	}
	defer noopTx.Close()
	changed, err := noopTx.hasFileChanges()
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("expected hasFileChanges() = false when submodule index entry did not change")
	}
}

func TestPatchDeliveryHandlesIdenticalAndDivergentSubmoduleCommits(t *testing.T) {
	subOrigin := initTempGitRepo(t)
	if err := os.WriteFile(filepath.Join(subOrigin, "lib.txt"), []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(subOrigin, "add", "lib.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(subOrigin, "commit", "-m", "sub v1"); err != nil {
		t.Fatal(err)
	}

	root := initTempGitRepo(t)
	if _, err := runGit(root, "-c", "protocol.file.allow=always", "submodule", "add", subOrigin, "deps/sub"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(root, "commit", "-m", "add submodule"); err != nil {
		t.Fatal(err)
	}

	commitSubVersion := func(content, msg string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(subOrigin, "lib.txt"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := runGit(subOrigin, "add", "lib.txt"); err != nil {
			t.Fatal(err)
		}
		if _, err := runGit(subOrigin, "commit", "-m", msg); err != nil {
			t.Fatal(err)
		}
		sha, err := runGit(subOrigin, "rev-parse", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(sha)
	}
	subCommit2 := commitSubVersion("v2\n", "sub v2")
	subCommit3 := commitSubVersion("v3\n", "sub v3")

	mgr := NewManager(root)

	// Case 1: Both main repo and session branch commit the exact same submodule commit.
	const sidSame = "ses_submod_same"
	wtSame, err := mgr.Create(sidSame)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(root, "update-index", "--cacheinfo", "160000,"+subCommit2+",deps/sub"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(root, "commit", "-m", "main bumps submodule to v2"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(wtSame.Directory, "update-index", "--cacheinfo", "160000,"+subCommit2+",deps/sub"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(wtSame.Directory, "commit", "-m", "session bumps submodule to v2"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.ApplyChangesWithMessage(sidSame, "patch", "repeat submodule"); !errors.Is(err, ErrNoWorktreeChanges) {
		t.Fatalf("expected ErrNoWorktreeChanges when both sides point to same submodule commit, got %v", err)
	}
	if err := mgr.Apply(sidSame, "patch"); err != nil {
		t.Fatalf("ordinary Apply should succeed as no-op when both sides point to same submodule commit, got %v", err)
	}

	// Case 2: Session also modifies a regular file alongside the already-matching submodule commit.
	if err := os.WriteFile(filepath.Join(wtSame.Directory, "extra.txt"), []byte("delivered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(wtSame.Directory, "add", "extra.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(wtSame.Directory, "commit", "-m", "add extra file"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.ApplyChangesWithMessage(sidSame, "patch", "deliver extra"); err != nil {
		t.Fatalf("expected extra.txt to apply cleanly alongside matching submodule commit, got %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(root, "extra.txt")); err != nil || string(got) != "delivered\n" {
		t.Fatalf("extra.txt = %q (%v), want delivered", got, err)
	}

	// Case 3: Divergent submodule commits (main=v2, session=v3) must still report ErrMergeConflict.
	const sidConflict = "ses_submod_conflict"
	wtConflict, err := mgr.Create(sidConflict)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(wtConflict.Directory, "update-index", "--cacheinfo", "160000,"+subCommit3+",deps/sub"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(wtConflict.Directory, "commit", "-m", "session bumps submodule to v3"); err != nil {
		t.Fatal(err)
	}
	// Advance main to v4 so main=v4 and wtConflict=v3 both diverge from common base v2.
	subCommit4 := commitSubVersion("v4\n", "sub v4")
	if _, err := runGit(root, "update-index", "--cacheinfo", "160000,"+subCommit4+",deps/sub"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(root, "commit", "-m", "main bumps submodule to v4"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.ApplyChangesWithMessage(sidConflict, "patch", "conflicting submodule"); !errors.Is(err, ErrMergeConflict) {
		t.Fatalf("expected ErrMergeConflict when submodule commits diverge (main=v4, session=v3), got %v", err)
	}
	stageOut, err := runGit(root, "ls-files", "--stage", "--", "deps/sub")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stageOut, "160000 "+subCommit4) {
		t.Fatalf("expected rollback to preserve main submodule commit %s, got %q", subCommit4, stageOut)
	}
}
