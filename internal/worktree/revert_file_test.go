package worktree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRevertFileTrackedUntrackedStagedAndSymlinkFile(t *testing.T) {
	t.Parallel()
	root := initTempGitRepo(t)
	nestedTracked := filepath.Join(root, "sub", "tracked.txt")
	if err := os.MkdirAll(filepath.Dir(nestedTracked), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nestedTracked, []byte("original nested\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("*.tmp\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(root, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(root, "commit", "-m", "seed tracked files"); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(root)

	// 1. Tracked modified file restores original content.
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("dirty readme\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := mgr.RevertFile("__root__", "README.md"); err != nil {
		t.Fatalf("RevertFile(README.md) failed: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "README.md")); err != nil || strings.Contains(string(data), "dirty readme") {
		t.Fatalf("README.md was not reverted: %q (%v)", string(data), err)
	}

	// 2. Deleted tracked file inside a deleted subdirectory is restored cleanly.
	if err := os.RemoveAll(filepath.Join(root, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := mgr.RevertFile("__root__", "sub/tracked.txt"); err != nil {
		t.Fatalf("RevertFile(sub/tracked.txt) failed: %v", err)
	}
	if data, err := os.ReadFile(nestedTracked); err != nil || string(data) != "original nested\n" {
		t.Fatalf("sub/tracked.txt was not restored: %q (%v)", string(data), err)
	}

	// 3. Positive control: .gitignore is not falsely blocked by .git segment guard.
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := mgr.RevertFile("__root__", ".gitignore"); err != nil {
		t.Fatalf("RevertFile(.gitignore) failed: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(root, ".gitignore")); err != nil || string(data) != "*.tmp\n" {
		t.Fatalf(".gitignore was not reverted: %q (%v)", string(data), err)
	}

	// 4. Untracked file is removed.
	untracked := filepath.Join(root, "untracked.txt")
	if err := os.WriteFile(untracked, []byte("temp\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := mgr.RevertFile("__root__", "untracked.txt"); err != nil {
		t.Fatalf("RevertFile(untracked.txt) failed: %v", err)
	}
	if _, err := os.Lstat(untracked); !os.IsNotExist(err) {
		t.Fatalf("expected untracked.txt to be removed, stat err=%v", err)
	}

	// 5. Newly staged file (not in HEAD) is both unstaged and removed.
	stagedNew := filepath.Join(root, "staged_new.txt")
	if err := os.WriteFile(stagedNew, []byte("newly staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(root, "add", "staged_new.txt"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.RevertFile("__root__", "staged_new.txt"); err != nil {
		t.Fatalf("RevertFile(staged_new.txt) failed: %v", err)
	}
	if _, err := os.Lstat(stagedNew); !os.IsNotExist(err) {
		t.Fatalf("expected staged_new.txt to be removed, stat err=%v", err)
	}
	if status, err := runGitRaw(root, "status", "--porcelain"); err != nil || strings.TrimSpace(status) != "" {
		t.Fatalf("expected clean status after reverting staged_new.txt, got %q (err=%v)", status, err)
	}

	// 6. Newly staged file on an unborn repository (no HEAD commit yet) is unstaged and removed.
	unborn := t.TempDir()
	initNestedGitRepo(t, unborn)
	unbornFile := filepath.Join(unborn, "first.txt")
	if err := os.WriteFile(unbornFile, []byte("unborn staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(unborn, "add", "first.txt"); err != nil {
		t.Fatal(err)
	}
	if err := NewManager(unborn).RevertFile("__root__", "first.txt"); err != nil {
		t.Fatalf("RevertFile on unborn staged file failed: %v", err)
	}
	if _, err := os.Lstat(unbornFile); !os.IsNotExist(err) {
		t.Fatalf("expected unborn staged file to be removed, stat err=%v", err)
	}
	if status, err := runGitRaw(unborn, "status", "--porcelain"); err != nil || strings.TrimSpace(status) != "" {
		t.Fatalf("expected clean status on unborn repo, got %q (err=%v)", status, err)
	}

	// 7. Symlink file itself directly inside repoDir can be unlinked without touching its external target.
	outsideTarget := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outsideTarget, []byte("keep outside target\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkFile := filepath.Join(root, "local-link.txt")
	if err := os.Symlink(outsideTarget, linkFile); err != nil {
		t.Fatal(err)
	}
	if err := mgr.RevertFile("__root__", "local-link.txt"); err != nil {
		t.Fatalf("RevertFile(local-link.txt) failed: %v", err)
	}
	if _, err := os.Lstat(linkFile); !os.IsNotExist(err) {
		t.Fatalf("expected symlink file inside repo to be removed, stat err=%v", err)
	}
	if data, err := os.ReadFile(outsideTarget); err != nil || string(data) != "keep outside target\n" {
		t.Fatalf("external symlink target must remain untouched: %q (%v)", string(data), err)
	}
}

func TestRevertFileRejectsSymlinkParentEscapeAndDotGitPaths(t *testing.T) {
	t.Parallel()
	root := initTempGitRepo(t)

	// Nested git repo inside root for testing nested/.git/HEAD rejection.
	nested := filepath.Join(root, "nested")
	initNestedGitRepo(t, nested)
	if err := os.WriteFile(filepath.Join(nested, "app.go"), []byte("package nested\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(nested, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(nested, "commit", "-m", "init nested"); err != nil {
		t.Fatal(err)
	}

	// External directory reachable through a symlinked parent inside root and inside nested.
	outsideDir := t.TempDir()
	outsideSecret := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("DO_NOT_DELETE\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(root, "linkdir")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(root, "sub", "linkdir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(nested, "linkdir")); err != nil {
		t.Fatal(err)
	}

	// Intra-repo symlinked parent directory must also be rejected (never unlink through symlink parent).
	realDir := filepath.Join(root, "realdir")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realFile := filepath.Join(realDir, "keep.txt")
	if err := os.WriteFile(realFile, []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, filepath.Join(root, "inlink")); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(root)

	rejectedPaths := []string{
		"linkdir/secret.txt",
		"sub/linkdir/secret.txt",
		"nested/linkdir/secret.txt",
		"inlink/keep.txt",
		".git/config",
		".GIT/config",
		".git/HEAD",
		"nested/.git/HEAD",
		"nested/.Git/config",
		"sub/../.git/config",
		"../outside.txt",
	}
	for _, p := range rejectedPaths {
		if err := mgr.RevertFile("__root__", p); err == nil {
			t.Errorf("RevertFile(%q) unexpectedly succeeded; want rejection", p)
		}
	}

	// Verify none of the protected files were deleted or modified.
	if data, err := os.ReadFile(outsideSecret); err != nil || string(data) != "DO_NOT_DELETE\n" {
		t.Fatalf("outside secret was deleted or modified: %q (%v)", string(data), err)
	}
	if data, err := os.ReadFile(realFile); err != nil || string(data) != "keep me\n" {
		t.Fatalf("intra-repo file behind symlink parent was disturbed: %q (%v)", string(data), err)
	}
	for _, gitFile := range []string{
		filepath.Join(root, ".git", "config"),
		filepath.Join(root, ".git", "HEAD"),
		filepath.Join(nested, ".git", "HEAD"),
		filepath.Join(nested, ".git", "config"),
	} {
		if _, err := os.Stat(gitFile); err != nil {
			t.Fatalf("git metadata file %s was removed or damaged: %v", gitFile, err)
		}
	}
}

func TestRevertFileDoesNotDeleteTrackedOrStagedFileOnGitFailure(t *testing.T) {
	t.Parallel()
	root := initTempGitRepo(t)
	readmePath := filepath.Join(root, "README.md")
	if err := os.WriteFile(readmePath, []byte("precious local edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	stagedNew := filepath.Join(root, "staged_new.txt")
	if err := os.WriteFile(stagedNew, []byte("precious staged file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(root, "add", "staged_new.txt"); err != nil {
		t.Fatal(err)
	}

	// Simulate an active Git index lock so `git checkout` and `git rm --cached` fail.
	lockPath := filepath.Join(root, ".git", "index.lock")
	if err := os.WriteFile(lockPath, []byte("locked"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(root)

	// 1. Tracked file must fail with error and MUST NOT be deleted via fallback os.Remove.
	if err := mgr.RevertFile("__root__", "README.md"); err == nil {
		t.Fatal("expected RevertFile on tracked file to fail while .git/index.lock exists")
	}
	if data, err := os.ReadFile(readmePath); err != nil || string(data) != "precious local edit\n" {
		t.Fatalf("tracked file was deleted or corrupted on git checkout failure: %q (%v)", string(data), err)
	}

	// 2. Staged new file must also fail with error and MUST NOT be deleted while index is locked.
	if err := mgr.RevertFile("__root__", "staged_new.txt"); err == nil {
		t.Fatal("expected RevertFile on staged new file to fail while .git/index.lock exists")
	}
	if data, err := os.ReadFile(stagedNew); err != nil || string(data) != "precious staged file\n" {
		t.Fatalf("staged new file was deleted on git rm --cached failure: %q (%v)", string(data), err)
	}

	// 3. Once the lock clears, reverting both files succeeds cleanly.
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if err := mgr.RevertFile("__root__", "README.md"); err != nil {
		t.Fatalf("RevertFile(README.md) after unlock failed: %v", err)
	}
	if data, err := os.ReadFile(readmePath); err != nil || strings.Contains(string(data), "precious local edit") {
		t.Fatalf("README.md was not reverted after unlock: %q (%v)", string(data), err)
	}
	if err := mgr.RevertFile("__root__", "staged_new.txt"); err != nil {
		t.Fatalf("RevertFile(staged_new.txt) after unlock failed: %v", err)
	}
	if _, err := os.Lstat(stagedNew); !os.IsNotExist(err) {
		t.Fatalf("expected staged_new.txt removed after unlock, err=%v", err)
	}
}
