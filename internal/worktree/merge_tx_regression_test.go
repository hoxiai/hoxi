package worktree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkingTreeTransactionRollbackFailsWhenIndexLockPresent(t *testing.T) {
	t.Parallel()
	repo := initTempGitRepo(t)
	reviewTestWrite(t, filepath.Join(repo, "a.txt"), "orig\n")
	reviewTestGit(t, repo, "add", "a.txt")
	reviewTestGit(t, repo, "commit", "-q", "-m", "add a")

	tx, err := beginWorkingTreeTransaction(repo, []string{"a.txt"})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()

	reviewTestWrite(t, filepath.Join(repo, "a.txt"), "mutated\n")
	lockPath := tx.indexPath + ".lock"
	reviewTestWrite(t, lockPath, "foreign lock\n")
	defer os.Remove(lockPath)

	if err := tx.Rollback(); err == nil || !strings.Contains(err.Error(), "index.lock") {
		t.Fatalf("expected Rollback to return explicit index.lock error, got %v", err)
	}
	if got := readMergeFile(t, filepath.Join(repo, "a.txt")); got != "orig\n" {
		t.Fatalf("expected working tree file to still be restored, got %q", got)
	}
	if got := readMergeFile(t, lockPath); got != "foreign lock\n" {
		t.Fatalf("expected foreign index.lock to remain untouched, got %q", got)
	}
}

func TestWorkingTreeTransactionRollbackDirReplacedByFileRestoresOriginalFile(t *testing.T) {
	t.Parallel()
	repo := initTempGitRepo(t)
	reviewTestWrite(t, filepath.Join(repo, "foo", "bar.txt"), "precious\n")
	reviewTestGit(t, repo, "add", "foo/bar.txt")
	reviewTestGit(t, repo, "commit", "-q", "-m", "add foo/bar.txt")

	tx, err := beginWorkingTreeTransaction(repo, []string{"foo/bar.txt", "foo"})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()

	// Simulate an aborted patch that removed directory foo/bar.txt and created regular file foo.
	if err := os.RemoveAll(filepath.Join(repo, "foo")); err != nil {
		t.Fatal(err)
	}
	reviewTestWrite(t, filepath.Join(repo, "foo"), "replacing file\n")

	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback failed: %v", err)
	}
	if got := readMergeFile(t, filepath.Join(repo, "foo", "bar.txt")); got != "precious\n" {
		t.Fatalf("expected foo/bar.txt restored after dir->file rollback, got %q", got)
	}
}

func TestPatchApplyPreservesTargetIndexAndHandlesUnstagedTargetEdits(t *testing.T) {
	t.Parallel()
	dirs := newMergeFixture(t)
	repo := dirs["repo"]
	mgr := NewManager(repo)
	meta, err := mgr.Create("ses_patch_unstaged")
	if err != nil {
		t.Fatal(err)
	}

	// Session modifies line 2 of f.txt and adds newfile.txt.
	reviewTestWrite(t, filepath.Join(meta.Directory, "f.txt"), "a\nB-sandbox\nc\nd\ne\nf\ng\n")
	reviewTestWrite(t, filepath.Join(meta.Directory, "newfile.txt"), "hello\n")

	// Main repo has an unstaged non-overlapping edit to line 6 of f.txt.
	reviewTestWrite(t, filepath.Join(repo, "f.txt"), "a\nb\nc\nd\ne\nF-local\ng\n")

	if err := mgr.Apply("ses_patch_unstaged", "patch"); err != nil {
		t.Fatalf("patch apply should merge cleanly with unstaged target edits, got %v", err)
	}
	if got := readMergeFile(t, filepath.Join(repo, "f.txt")); got != "a\nB-sandbox\nc\nd\ne\nF-local\ng\n" {
		t.Fatalf("unexpected merged f.txt: %q", got)
	}
	if got := readMergeFile(t, filepath.Join(repo, "newfile.txt")); got != "hello\n" {
		t.Fatalf("unexpected newfile.txt: %q", got)
	}
	if staged := reviewTestGit(t, repo, "diff", "--cached", "--name-only"); staged != "" {
		t.Fatalf("expected patch apply not to pollute target real staging index, got %q", staged)
	}
}

func TestMergeWorkingStateDiamondSubmoduleBumpMergesCleanly(t *testing.T) {
	t.Parallel()
	subOrigin := initTempGitRepo(t)
	reviewTestWrite(t, filepath.Join(subOrigin, "lib.txt"), "v1\n")
	reviewTestGit(t, subOrigin, "add", "lib.txt")
	reviewTestGit(t, subOrigin, "commit", "-q", "-m", "sub v1")

	root := initTempGitRepo(t)
	reviewTestGit(t, root, "-c", "protocol.file.allow=always", "submodule", "add", subOrigin, "deps/sub")
	reviewTestGit(t, root, "commit", "-q", "-m", "add submodule")

	reviewTestWrite(t, filepath.Join(subOrigin, "lib.txt"), "v2\n")
	reviewTestGit(t, subOrigin, "add", "lib.txt")
	reviewTestGit(t, subOrigin, "commit", "-q", "-m", "sub v2")
	subCommit2 := strings.TrimSpace(reviewTestGit(t, subOrigin, "rev-parse", "HEAD"))

	mgr := NewManager(root)
	wtA, err := mgr.Create("ses_diamond_a")
	if err != nil {
		t.Fatal(err)
	}
	wtB, err := mgr.Create("ses_diamond_b")
	if err != nil {
		t.Fatal(err)
	}

	// Both branches inherit/apply the same submodule bump plus disjoint files.
	reviewTestGit(t, wtA.Directory, "update-index", "--cacheinfo", "160000,"+subCommit2+",deps/sub")
	reviewTestWrite(t, filepath.Join(wtA.Directory, "a.txt"), "from A\n")
	reviewTestGit(t, wtB.Directory, "update-index", "--cacheinfo", "160000,"+subCommit2+",deps/sub")
	reviewTestWrite(t, filepath.Join(wtB.Directory, "b.txt"), "from B\n")

	if err := MergeWorkingState(root, wtA.Directory, wtB.Directory); err != nil {
		t.Fatalf("expected diamond submodule bump to merge cleanly, got %v", err)
	}
	if got := readMergeFile(t, filepath.Join(root, "a.txt")); got != "from A\n" {
		t.Fatalf("a.txt = %q", got)
	}
	if got := readMergeFile(t, filepath.Join(root, "b.txt")); got != "from B\n" {
		t.Fatalf("b.txt = %q", got)
	}
	if stage := reviewTestGit(t, root, "ls-files", "--stage", "deps/sub"); !strings.Contains(stage, subCommit2) {
		t.Fatalf("expected target real index to record bumped submodule %s, got %q", subCommit2, stage)
	}
}

func TestRepoDiffCacheIsolatesStandaloneAndNestedRelPrefix(t *testing.T) {
	t.Parallel()
	root := initTempGitRepo(t)
	sub := initSubGitRepo(t, root, "packages/sub", "main")
	reviewTestWrite(t, filepath.Join(sub, "main.go"), "package main\n// changed\n")

	standalone := diffSingleRepo(gitRepoTarget{Dir: sub, RelPrefix: ""}, "HEAD", nil)
	nested := diffSingleRepo(gitRepoTarget{Dir: sub, RelPrefix: "packages/sub"}, "HEAD", nil)

	if len(standalone) != 1 || standalone[0].File != "main.go" || standalone[0].Repo != "" {
		t.Fatalf("unexpected standalone diff: %+v", standalone)
	}
	if len(nested) != 1 || nested[0].File != "packages/sub/main.go" || nested[0].Repo != "packages/sub" {
		t.Fatalf("unexpected nested diff (cache poisoned by standalone entry?): %+v", nested)
	}
}

func TestPathBelongsToNestedGitRepoDetectsExternalSymlinkRepo(t *testing.T) {
	t.Parallel()
	root := initTempGitRepo(t)
	externalRepo := initTempGitRepo(t)
	reviewTestWrite(t, filepath.Join(externalRepo, "ext.go"), "package ext\n")

	linkPath := filepath.Join(root, "linked-ext")
	if err := os.Symlink(externalRepo, linkPath); err != nil {
		t.Skip(err)
	}
	if !PathBelongsToNestedGitRepo(root, "linked-ext/ext.go") {
		t.Fatal("expected symlink pointing to external Git repository to be detected as nested repo")
	}
}
