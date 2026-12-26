package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runBaseCommitTestGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Hoxi Test", "GIT_AUTHOR_EMAIL=test@hoxi.local",
		"GIT_COMMITTER_NAME=Hoxi Test", "GIT_COMMITTER_EMAIL=test@hoxi.local",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestCreateOnBranchAtPinsBaseCommitAndRejectsInvalidRef(t *testing.T) {
	repo := t.TempDir()
	runBaseCommitTestGit(t, repo, "init", "-b", "main")

	if err := os.WriteFile(filepath.Join(repo, "footer.vue"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runBaseCommitTestGit(t, repo, "add", ".")
	runBaseCommitTestGit(t, repo, "commit", "-m", "commit-1")
	c1 := HeadCommit(repo)
	if len(c1) < 7 {
		t.Fatalf("HeadCommit(c1) = %q", c1)
	}

	if err := os.WriteFile(filepath.Join(repo, "footer.vue"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runBaseCommitTestGit(t, repo, "add", ".")
	runBaseCommitTestGit(t, repo, "commit", "-m", "commit-2")
	c2 := HeadCommit(repo)
	if c2 == "" || c2 == c1 {
		t.Fatalf("expected distinct c2, got c1=%q c2=%q", c1, c2)
	}

	// HeadCommit must fail closed for a subdirectory rather than returning the parent repo's HEAD.
	subDir := filepath.Join(repo, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := HeadCommit(subDir); got != "" {
		t.Fatalf("HeadCommit on subdir = %q, want empty", got)
	}

	mgr := NewManager(repo)
	meta, err := mgr.CreateOnBranchAt("ses_pinned_base", "", c1)
	if err != nil {
		t.Fatalf("CreateOnBranchAt(c1): %v", err)
	}
	if !meta.Isolated {
		t.Fatalf("expected isolated worktree, got %+v", meta)
	}
	if meta.BaseCommit != c1 {
		t.Fatalf("meta.BaseCommit = %q, want %q", meta.BaseCommit, c1)
	}
	wtHead, err := RunGit(meta.Directory, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(wtHead) != c1 {
		t.Fatalf("worktree HEAD = %q (err=%v), want %q", wtHead, err, c1)
	}
	gotContent, err := os.ReadFile(filepath.Join(meta.Directory, "footer.vue"))
	if err != nil || string(gotContent) != "v1\n" {
		t.Fatalf("pinned worktree footer.vue = %q (err=%v), want v1", gotContent, err)
	}

	// Invalid refs and nonexistent commits must fail closed instead of silently falling back to HEAD.
	for _, bad := range []string{"--upload-pack=evil", "HEAD~1", "not-a-sha", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"} {
		if _, err := mgr.CreateOnBranchAt("ses_bad_"+strings.ReplaceAll(bad, "~", "_"), "", bad); err == nil {
			t.Fatalf("CreateOnBranchAt(%q) unexpectedly succeeded", bad)
		}
	}
}
