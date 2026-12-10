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
