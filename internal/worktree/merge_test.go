package worktree

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func reviewTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	// Windows installs Git with core.autocrlf=true; pin it off so the fixture
	// blobs, working files and patches share one line ending and --3way applies.
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)...)
	cmd.Env = nonInteractiveGitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func reviewTestWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newMergeFixture creates a repo with a committed seven-line file and the
// given sibling worktrees, all on the same base commit.
func newMergeFixture(t *testing.T, names ...string) map[string]string {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	reviewTestGit(t, repo, "init", "-q", "-b", "main")
	// Snapshot and merge helpers run git through the production path, which
	// does not pass -c user.name. CI runners have no global identity, so pin a
	// local identity in the fixture repo that every worktree inherits.
	reviewTestGit(t, repo, "config", "user.name", "Test")
	reviewTestGit(t, repo, "config", "user.email", "test@example.com")
	reviewTestGit(t, repo, "config", "commit.gpgsign", "false")
	reviewTestWrite(t, filepath.Join(repo, "f.txt"), "a\nb\nc\nd\ne\nf\ng\n")
	reviewTestGit(t, repo, "add", ".")
	reviewTestGit(t, repo, "commit", "-q", "-m", "base")
	dirs := map[string]string{"repo": repo}
	for _, name := range names {
		dir := filepath.Join(root, name)
		reviewTestGit(t, repo, "worktree", "add", "-q", "-b", name, dir)
		dirs[name] = dir
	}
	return dirs
}

func readMergeFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestMergeWorkingStateCombinesTransitiveChanges(t *testing.T) {
	t.Parallel()
	dirs := newMergeFixture(t, "a", "b", "c")
	// b depends on a, so its working tree already carries a's edit.
	reviewTestWrite(t, filepath.Join(dirs["a"], "f.txt"), "a\nB-from-a\nc\nd\ne\nf\ng\n")
	reviewTestWrite(t, filepath.Join(dirs["b"], "f.txt"), "a\nB-from-a\nc\nd\ne\nF-from-b\ng\n")
	reviewTestWrite(t, filepath.Join(dirs["b"], "pkg", "new.go"), "package pkg\n")

	if err := MergeWorkingState(dirs["c"], dirs["a"], dirs["b"]); err != nil {
		t.Fatalf("MergeWorkingState: %v", err)
	}
	if got := readMergeFile(t, filepath.Join(dirs["c"], "f.txt")); got != "a\nB-from-a\nc\nd\ne\nF-from-b\ng\n" {
		t.Fatalf("merged file = %q", got)
	}
	if got := readMergeFile(t, filepath.Join(dirs["c"], "pkg", "new.go")); got != "package pkg\n" {
		t.Fatalf("new file = %q", got)
	}
}

func TestMergeWorkingStateRestoresTargetOnConflict(t *testing.T) {
	t.Parallel()
	dirs := newMergeFixture(t, "a", "b", "d")
	reviewTestWrite(t, filepath.Join(dirs["a"], "f.txt"), "a\nb\nc\nd\ne\nf\nG-from-a\n")
	reviewTestWrite(t, filepath.Join(dirs["b"], "f.txt"), "a\nB-from-b\nc\nd\ne\nf\ng\n")
	original := "a\nB-from-d\nc\nd\ne\nf\ng\n"
	reviewTestWrite(t, filepath.Join(dirs["d"], "f.txt"), original)
	reviewTestWrite(t, filepath.Join(dirs["d"], "own.txt"), "kept\n")

	err := MergeWorkingState(dirs["d"], dirs["a"], dirs["b"])
	if !errors.Is(err, ErrMergeConflict) {
		t.Fatalf("expected ErrMergeConflict, got %v", err)
	}
	if got := readMergeFile(t, filepath.Join(dirs["d"], "f.txt")); got != original {
		t.Fatalf("target not restored after conflict: %q", got)
	}
	if got := readMergeFile(t, filepath.Join(dirs["d"], "own.txt")); got != "kept\n" {
		t.Fatalf("target's own untracked file lost: %q", got)
	}
	if status := reviewTestGit(t, dirs["d"], "status", "--porcelain"); strings.Contains(status, "UU") {
		t.Fatalf("conflict markers left in index:\n%s", status)
	}
}

func TestMergeWorkingStateRejectsDivergentNewFiles(t *testing.T) {
	t.Parallel()
	dirs := newMergeFixture(t, "a", "b")
	reviewTestWrite(t, filepath.Join(dirs["a"], "same.txt"), "from a\n")
	reviewTestWrite(t, filepath.Join(dirs["b"], "same.txt"), "from b\n")

	if err := MergeWorkingState(dirs["b"], dirs["a"]); !errors.Is(err, ErrMergeConflict) {
		t.Fatalf("expected ErrMergeConflict for divergent new files, got %v", err)
	}
	if got := readMergeFile(t, filepath.Join(dirs["b"], "same.txt")); got != "from b\n" {
		t.Fatalf("target file overwritten: %q", got)
	}
}

func TestMergeWorkingStateRejectsIncompleteUntrackedCapture(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, wantError string
		prepare         func(*testing.T, string)
	}{
		{"file budget", "diagram.bin", func(t *testing.T, dir string) {
			reviewTestWrite(t, filepath.Join(dir, "diagram.bin"), strings.Repeat("x", maxSnapshotUntrackedFileSize+1))
		}},
		{"file count", "too many untracked files", func(t *testing.T, dir string) {
			for i := 0; i <= maxDiffUntrackedFiles; i++ {
				reviewTestWrite(t, filepath.Join(dir, "generated", strconv.Itoa(i)), "data")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dirs := newMergeFixture(t, "a", "b")
			reviewTestWrite(t, filepath.Join(dirs["a"], "f.txt"), "changed\n")
			tc.prepare(t, dirs["a"])
			err := MergeWorkingState(dirs["b"], dirs["a"])
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("merge error = %v, want %q", err, tc.wantError)
			}
			if got := reviewTestGit(t, dirs["b"], "status", "--porcelain"); got != "" {
				t.Fatalf("target changed despite incomplete source capture: %s", got)
			}
		})
	}
}

func TestMergeWorkingStateIncludesCommittedSourceChanges(t *testing.T) {
	t.Parallel()
	dirs := newMergeFixture(t, "a", "b")
	reviewTestWrite(t, filepath.Join(dirs["a"], "f.txt"), "a\nB-committed-in-a\nc\nd\ne\nf\ng\n")
	reviewTestWrite(t, filepath.Join(dirs["a"], "committed.go"), "package main\n")
	reviewTestGit(t, dirs["a"], "add", ".")
	reviewTestGit(t, dirs["a"], "commit", "-q", "-m", "feat: subtask a commit")

	if err := MergeWorkingState(dirs["b"], dirs["a"]); err != nil {
		t.Fatalf("MergeWorkingState with committed source changes: %v", err)
	}
	if got := readMergeFile(t, filepath.Join(dirs["b"], "f.txt")); got != "a\nB-committed-in-a\nc\nd\ne\nf\ng\n" {
		t.Fatalf("merged f.txt = %q", got)
	}
	if got := readMergeFile(t, filepath.Join(dirs["b"], "committed.go")); got != "package main\n" {
		t.Fatalf("merged committed.go = %q", got)
	}
}

func TestApplyAbortsCleanlyOnMergeOrPatchConflict(t *testing.T) {
	t.Parallel()
	dirs := newMergeFixture(t)
	repo := dirs["repo"]
	mgr := NewManager(repo)

	meta, err := mgr.Create("ses_conflict")
	if err != nil {
		t.Fatalf("Create worktree: %v", err)
	}
	// Edit line 2 in the isolated worktree
	reviewTestWrite(t, filepath.Join(meta.Directory, "f.txt"), "a\nB-sandbox\nc\nd\ne\nf\ng\n")
	// Diverge line 2 on main in the primary repo and commit
	reviewTestWrite(t, filepath.Join(repo, "f.txt"), "a\nB-main\nc\nd\ne\nf\ng\n")
	reviewTestGit(t, repo, "add", "f.txt")
	reviewTestGit(t, repo, "commit", "-q", "-m", "main edit")

	if err := mgr.Apply("ses_conflict", "merge"); !errors.Is(err, ErrMergeConflict) {
		t.Fatalf("expected ErrMergeConflict from merge mode, got %v", err)
	}
	if status := reviewTestGit(t, repo, "status", "--porcelain"); status != "" {
		t.Fatalf("expected clean repo after aborted merge, got:\n%s", status)
	}
	if got := readMergeFile(t, filepath.Join(repo, "f.txt")); got != "a\nB-main\nc\nd\ne\nf\ng\n" {
		t.Fatalf("repo file altered after failed merge: %q", got)
	}

	if err := mgr.Apply("ses_conflict", "patch"); !errors.Is(err, ErrMergeConflict) {
		t.Fatalf("expected ErrMergeConflict from patch mode, got %v", err)
	}
	if status := reviewTestGit(t, repo, "status", "--porcelain"); status != "" {
		t.Fatalf("expected clean repo after aborted patch apply, got:\n%s", status)
	}
	if got := readMergeFile(t, filepath.Join(repo, "f.txt")); got != "a\nB-main\nc\nd\ne\nf\ng\n" {
		t.Fatalf("repo file altered after failed patch apply: %q", got)
	}
}

func TestPatchConflictPreservesLargeStagedAdditionAndExistingStaging(t *testing.T) {
	t.Parallel()
	dirs := newMergeFixture(t)
	repo := dirs["repo"]
	mgr := NewManager(repo)

	meta, err := mgr.Create("ses_patch_large_staged")
	if err != nil {
		t.Fatal(err)
	}
	reviewTestWrite(t, filepath.Join(meta.Directory, "f.txt"), "a\nB-sandbox\nc\nd\ne\nf\ng\n")
	reviewTestWrite(t, filepath.Join(repo, "f.txt"), "a\nB-main\nc\nd\ne\nf\ng\n")
	reviewTestGit(t, repo, "add", "f.txt")
	reviewTestGit(t, repo, "commit", "-q", "-m", "main divergence")

	large := filepath.Join(repo, "user-staged-large.bin")
	largeContent := strings.Repeat("x", maxSnapshotUntrackedFileSize+1)
	reviewTestWrite(t, large, largeContent)
	reviewTestWrite(t, filepath.Join(repo, "user-staged.txt"), "user work\n")
	reviewTestGit(t, repo, "add", "user-staged-large.bin", "user-staged.txt")

	beforeIndex := reviewTestGit(t, repo, "diff", "--cached", "--name-only")
	if err := mgr.Apply("ses_patch_large_staged", "patch"); !errors.Is(err, ErrMergeConflict) {
		t.Fatalf("expected ErrMergeConflict, got %v", err)
	}
	info, err := os.Stat(large)
	if err != nil {
		t.Fatalf("large staged user file lost after failed patch apply: %v", err)
	}
	if info.Size() != int64(len(largeContent)) {
		t.Fatalf("large staged user file size = %d, want %d", info.Size(), len(largeContent))
	}
	if got := readMergeFile(t, filepath.Join(repo, "user-staged.txt")); got != "user work\n" {
		t.Fatalf("user-staged.txt content = %q", got)
	}
	if after := reviewTestGit(t, repo, "diff", "--cached", "--name-only"); after != beforeIndex {
		t.Fatalf("user staged index lost after failed patch apply: before=%q after=%q", beforeIndex, after)
	}
}

func TestPatchConflictRollbackRestoresAllGitChangedPaths(t *testing.T) {
	t.Parallel()
	for _, name := range []string{".opencode/config.js", " spaced.txt", "trailing.txt "} {
		name := name
		t.Run(strings.TrimSpace(name), func(t *testing.T) {
			t.Parallel()
			if runtime.GOOS == "windows" && strings.HasSuffix(name, " ") {
				// NTFS strips trailing spaces, so git cannot even stage the file.
				t.Skip("Windows filesystems do not keep trailing spaces in names")
			}
			dirs := newMergeFixture(t)
			repo := dirs["repo"]
			p := filepath.Join(repo, name)
			reviewTestWrite(t, p, "user original config\n")
			reviewTestGit(t, repo, "add", "--", name)
			reviewTestGit(t, repo, "commit", "-q", "-m", "config base")

			mgr := NewManager(repo)
			meta, err := mgr.Create("ses_audit_tx")
			if err != nil {
				t.Fatal(err)
			}
			reviewTestWrite(t, filepath.Join(meta.Directory, "f.txt"), "a\nB-sandbox\nc\nd\ne\nf\ng\n")
			if err := os.Remove(filepath.Join(meta.Directory, name)); err != nil {
				t.Fatal(err)
			}
			reviewTestWrite(t, filepath.Join(repo, "f.txt"), "a\nB-main\nc\nd\ne\nf\ng\n")
			reviewTestGit(t, repo, "add", "f.txt")
			reviewTestGit(t, repo, "commit", "-q", "-m", "main divergence")

			if err := mgr.Apply("ses_audit_tx", "patch"); !errors.Is(err, ErrMergeConflict) {
				t.Fatalf("expected ErrMergeConflict, got %v", err)
			}
			got, err := os.ReadFile(p)
			if err != nil || string(got) != "user original config\n" {
				t.Fatalf("rollback lost %q: content=%q err=%v", name, got, err)
			}
		})
	}
}

func TestBeginWorkingTreeTransactionRejectsEscapingOrDotGitPath(t *testing.T) {
	t.Parallel()
	dirs := newMergeFixture(t)
	repo := dirs["repo"]
	for _, bad := range []string{"../outside.txt", ".git/config", "sub/.git/hooks/pre-commit"} {
		if _, err := beginWorkingTreeTransaction(repo, []string{"f.txt", bad}); err == nil {
			t.Fatalf("expected beginWorkingTreeTransaction to reject %q", bad)
		}
	}
}

func TestRollbackDoesNotOverwriteTxTmpFileOrFollowTxTmpSymlink(t *testing.T) {
	t.Parallel()
	dirs := newMergeFixture(t, "a", "b")
	targetDir := dirs["b"]
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside-secret.txt")
	reviewTestWrite(t, outsideFile, "outside-untouched\n")

	// 1. Existing regular file named f.txt.hoxi-tx-tmp must not be deleted or overwritten on rollback.
	txTmpRegular := filepath.Join(targetDir, "f.txt.hoxi-tx-tmp")
	reviewTestWrite(t, txTmpRegular, "keep-tx-tmp-file\n")

	reviewTestWrite(t, filepath.Join(dirs["a"], "f.txt"), "a\nB-from-a\nc\nd\ne\nf\ng\n")
	reviewTestWrite(t, filepath.Join(targetDir, "f.txt"), "a\nB-from-b\nc\nd\ne\nf\ng\n")

	if err := MergeWorkingState(targetDir, dirs["a"]); !errors.Is(err, ErrMergeConflict) {
		t.Fatalf("expected ErrMergeConflict, got %v", err)
	}
	if got := readMergeFile(t, txTmpRegular); got != "keep-tx-tmp-file\n" {
		t.Fatalf("f.txt.hoxi-tx-tmp modified or deleted: %q", got)
	}

	// 2. If f.txt.hoxi-tx-tmp is a symlink pointing outside the repo, rollback must not clobber the outside target.
	if err := os.Remove(txTmpRegular); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, txTmpRegular); err != nil {
		t.Skip(err)
	}
	if err := MergeWorkingState(targetDir, dirs["a"]); !errors.Is(err, ErrMergeConflict) {
		t.Fatalf("expected ErrMergeConflict, got %v", err)
	}
	if got := readMergeFile(t, outsideFile); got != "outside-untouched\n" {
		t.Fatalf("outside target overwritten through .hoxi-tx-tmp symlink: %q", got)
	}
	if linkTarget, err := os.Readlink(txTmpRegular); err != nil || linkTarget != outsideFile {
		t.Fatalf("expected symlink f.txt.hoxi-tx-tmp to remain intact, target=%q err=%v", linkTarget, err)
	}
}

func TestDeepPatchPreservesIndexLockOwnedByAnotherGit(t *testing.T) {
	t.Parallel()
	dirs := newMergeFixture(t)
	repo := dirs["repo"]
	mgr := NewManager(repo)
	meta, err := mgr.Create("ses_audit_index_lock")
	if err != nil {
		t.Fatal(err)
	}
	reviewTestWrite(t, filepath.Join(meta.Directory, "f.txt"), "a\nB-sandbox\nc\nd\ne\nf\ng\n")
	index, err := resolveGitIndexFile(repo)
	if err != nil {
		t.Fatal(err)
	}
	lock := index + ".lock"
	reviewTestWrite(t, lock, "other git writer\n")
	err = mgr.Apply("ses_audit_index_lock", "patch")
	if err == nil {
		t.Fatal("expected apply to fail while another git writer holds index.lock")
	}
	got, readErr := os.ReadFile(lock)
	if readErr != nil || string(got) != "other git writer\n" {
		t.Fatalf("git apply returned %v but deleted foreign index.lock: contents=%q read=%v", err, got, readErr)
	}
}

func TestVerifyMergeRefusalPreservesUnrelatedInProgressMerge(t *testing.T) {
	t.Parallel()
	dirs := newMergeFixture(t, "a")
	repo := dirs["repo"]
	mgr := NewManager(repo)
	meta, err := mgr.Create("ses_audit_merge_in_progress")
	if err != nil {
		t.Fatal(err)
	}
	reviewTestWrite(t, filepath.Join(meta.Directory, "extra.txt"), "from-session\n")
	reviewTestWrite(t, filepath.Join(dirs["a"], "f.txt"), "a\nB-from-a\nc\nd\ne\nf\ng\n")
	reviewTestGit(t, dirs["a"], "commit", "-am", "branch a change")
	reviewTestWrite(t, filepath.Join(repo, "f.txt"), "a\nB-from-main\nc\nd\ne\nf\ng\n")
	reviewTestGit(t, repo, "commit", "-am", "main change")
	branchA := reviewTestGit(t, dirs["a"], "rev-parse", "HEAD")
	_, _ = runGit(repo, "merge", "--no-ff", branchA)
	beforeHead, err := runGit(repo, "rev-parse", "MERGE_HEAD")
	if err != nil {
		t.Fatalf("expected pre-existing MERGE_HEAD: %v", err)
	}
	if err := mgr.Apply("ses_audit_merge_in_progress", "merge"); !errors.Is(err, ErrMergeConflict) {
		t.Fatalf("expected ErrMergeConflict when another merge is in progress, got %v", err)
	}
	afterHead, afterErr := runGit(repo, "rev-parse", "MERGE_HEAD")
	if afterErr != nil || strings.TrimSpace(afterHead) != strings.TrimSpace(beforeHead) {
		t.Fatalf("Hoxi refusal aborted unrelated pre-existing merge: MERGE_HEAD before=%q after=%q err=%v", strings.TrimSpace(beforeHead), strings.TrimSpace(afterHead), afterErr)
	}
}

func TestMergeWorkingStatePreservesTargetIndexAndStaging(t *testing.T) {
	t.Parallel()
	dirs := newMergeFixture(t, "a", "b", "c")
	// Add two tracked files to base commit so target can hold one staged edit and one intentionally unstaged edit.
	reviewTestWrite(t, filepath.Join(dirs["repo"], "staged.txt"), "base-staged\n")
	reviewTestWrite(t, filepath.Join(dirs["repo"], "unstaged.txt"), "base-unstaged\n")
	reviewTestGit(t, dirs["repo"], "add", "staged.txt", "unstaged.txt")
	reviewTestGit(t, dirs["repo"], "commit", "-q", "-m", "add staging fixtures")
	for _, name := range []string{"a", "b", "c"} {
		reviewTestGit(t, dirs[name], "reset", "--hard", "main")
	}

	// Target has one explicitly staged file and one intentionally unstaged edit.
	reviewTestWrite(t, filepath.Join(dirs["c"], "staged.txt"), "user-staged-edit\n")
	reviewTestGit(t, dirs["c"], "add", "staged.txt")
	reviewTestWrite(t, filepath.Join(dirs["c"], "unstaged.txt"), "user-unstaged-edit\n")

	// Two leaf worktrees modify different regions of f.txt.
	reviewTestWrite(t, filepath.Join(dirs["a"], "f.txt"), "a\nB-from-a\nc\nd\ne\nf\ng\n")
	reviewTestWrite(t, filepath.Join(dirs["b"], "f.txt"), "a\nb\nc\nd\ne\nF-from-b\ng\n")

	if err := MergeWorkingState(dirs["c"], dirs["a"], dirs["b"]); err != nil {
		t.Fatalf("MergeWorkingState: %v", err)
	}
	if got := readMergeFile(t, filepath.Join(dirs["c"], "f.txt")); got != "a\nB-from-a\nc\nd\ne\nF-from-b\ng\n" {
		t.Fatalf("merged f.txt = %q", got)
	}
	if got := readMergeFile(t, filepath.Join(dirs["c"], "unstaged.txt")); got != "user-unstaged-edit\n" {
		t.Fatalf("unstaged.txt altered: %q", got)
	}
	// Real git index must contain ONLY staged.txt; neither unstaged.txt nor f.txt should be auto-staged.
	if cached := reviewTestGit(t, dirs["c"], "diff", "--cached", "--name-only"); cached != "staged.txt" {
		t.Fatalf("target git staging area was polluted: cached=%q, want %q", cached, "staged.txt")
	}
	// Both f.txt and unstaged.txt must appear as unstaged working-tree diffs.
	wtDiff := reviewTestGit(t, dirs["c"], "diff", "--name-only")
	if !strings.Contains(wtDiff, "f.txt") || !strings.Contains(wtDiff, "unstaged.txt") {
		t.Fatalf("expected f.txt and unstaged.txt in unstaged diff, got:\n%s", wtDiff)
	}
}
