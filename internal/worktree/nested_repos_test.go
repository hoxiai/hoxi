package worktree

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestNestedGitRepoPathsDetectsStandaloneAndSubmodule(t *testing.T) {
	root := t.TempDir()
	reviewTestGit(t, root, "init", "-q", "-b", "main")
	reviewTestWrite(t, filepath.Join(root, "README.md"), "root\n")
	reviewTestWrite(t, filepath.Join(root, ".gitmodules"), "[submodule \"sdk\"]\n\tpath = packages/sdk\n\turl = https://example.com/sdk.git\n")

	nested := filepath.Join(root, "site", "themes", "storefront")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	reviewTestGit(t, nested, "init", "-q", "-b", "main")

	// Dot-prefixed directories like .hoxi/worktrees/* must be ignored.
	wtDir := filepath.Join(root, ".hoxi", "worktrees", "ses_1")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	reviewTestWrite(t, filepath.Join(wtDir, ".git"), "gitdir: /tmp/fake\n")

	got := NestedGitRepoPaths(root)
	want := []string{"packages/sdk", "site/themes/storefront"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("NestedGitRepoPaths = %v, want %v", got, want)
	}
}

func TestPathBelongsToNestedGitRepoWalksArbitraryDepth(t *testing.T) {
	root := t.TempDir()
	reviewTestGit(t, root, "init", "-q", "-b", "main")
	reviewTestWrite(t, filepath.Join(root, "README.md"), "root\n")
	reviewTestWrite(t, filepath.Join(root, ".gitmodules"), "[submodule \"sdk\"]\n\tpath = packages/sdk\n\turl = https://example.com/sdk.git\n")

	// Four levels deep standalone nested repo (deeper than eager scan depth 3).
	deepRepo := filepath.Join(root, "modules", "team", "apps", "editor")
	if err := os.MkdirAll(deepRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	reviewTestGit(t, deepRepo, "init", "-q", "-b", "main")
	reviewTestWrite(t, filepath.Join(deepRepo, "entry.txt"), "deep\n")

	// Sibling with similar prefix is still part of the parent repo.
	reviewTestWrite(t, filepath.Join(root, "modules", "team", "apps", "editor-v2", "entry.txt"), "parent\n")

	// Symlink inside root pointing into the deep nested repo.
	linkPath := filepath.Join(root, "editor-link")
	if err := os.Symlink(deepRepo, linkPath); err != nil {
		t.Fatal(err)
	}

	// Worktree directory inside .hoxi/worktrees must be ignored.
	wtDir := filepath.Join(root, ".hoxi", "worktrees", "ses_1")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	reviewTestWrite(t, filepath.Join(wtDir, ".git"), "gitdir: /tmp/fake\n")

	cases := []struct {
		name   string
		target string
		want   bool
	}{
		{"deep existing file", "modules/team/apps/editor/entry.txt", true},
		{"deep non-existent file", "modules/team/apps/editor/src/new_file.go", true},
		{"deep repo root", "modules/team/apps/editor", true},
		{"deep absolute file", filepath.Join(deepRepo, "entry.txt"), true},
		{"uninitialized gitmodules submodule", "packages/sdk/index.ts", true},
		{"symlink to deep nested repo", "editor-link/entry.txt", true},
		{"parent readme", "README.md", false},
		{"parent dir above deep nested repo", "modules/team/apps", false},
		{"prefix-similar sibling", "modules/team/apps/editor-v2/entry.txt", false},
		{"hoxi managed worktree", ".hoxi/worktrees/ses_1/README.md", false},
		{"root itself", ".", false},
		{"parent escape", "../outside.txt", false},
	}
	for _, tc := range cases {
		if got := PathBelongsToNestedGitRepo(root, tc.target); got != tc.want {
			t.Errorf("%s (%q): PathBelongsToNestedGitRepo = %v, want %v", tc.name, tc.target, got, tc.want)
		}
	}
}
