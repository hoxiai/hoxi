package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The coordinator runs after approval, before staging. Replacing an approved
// directory at this boundary must never apply an operation to the replacement.
func TestNativePatchRejectsReboundEntryAfterApproval(t *testing.T) {
	for _, tc := range []struct{ name, op string }{
		{"add", "*** Add File: src/new/file.txt\n+new"},
		{"edit", "*** Update File: src/old.txt\n@@\n-before\n+after"},
		{"delete", "*** Delete File: src/old.txt"},
		{"move", "*** Update File: src/old.txt\n*** Move to: src/to.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "src")
			moved := filepath.Join(dir, "original")
			seed := func() {
				t.Helper()
				if err := os.Mkdir(src, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(src, "old.txt"), []byte("before\n"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			seed()
			approved := false
			coord := func(context.Context, []string, func(string)) (FileEditCoordination, error) {
				if !approved {
					t.Fatal("expected approval before the coordinator")
				}
				if err := os.Rename(src, moved); err != nil {
					return FileEditCoordination{}, fmt.Errorf("directory handle prevents rename: %w", err)
				}
				seed()
				return FileEditCoordination{}, nil
			}
			raw, _ := json.Marshal(map[string]string{"patch": "*** Begin Patch\n" + tc.op + "\n*** End Patch"})
			_, err := newToolRegistry().Execute(context.Background(), ToolContext{WorktreeDir: dir, CoordinateFileEdit: coord}, ToolCall{Name: "apply_patch", Input: raw}, func(context.Context, PermissionRequest) error { approved = true; return nil })
			if !approved || err == nil || !strings.Contains(err.Error(), "directory") {
				t.Fatalf("expected changed directory refusal: %v", err)
			}
			for _, root := range []string{src, moved} {
				entries, e := os.ReadDir(root)
				if os.IsNotExist(e) && root == moved {
					continue
				}
				if e != nil || len(entries) != 1 || entries[0].Name() != "old.txt" {
					t.Fatalf("changed files in %s: %v %v", root, entries, e)
				}
				b, e := os.ReadFile(filepath.Join(root, "old.txt"))
				if e != nil || string(b) != "before\n" {
					t.Fatalf("changed contents %q: %v", b, e)
				}
			}
		})
	}
}

func TestPatchPinsMissingParentsAndLeaf(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	path := filepath.Join(dir, "new", "out.txt")
	files, _, err := bindPatchFiles([]string{path})
	if err != nil {
		t.Fatal(err)
	}
	defer files.close()
	if _, err = os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("binding created directories before approval")
	}
	if err = os.Symlink(outside, filepath.Dir(path)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err = files[path].write([]byte("new"), 0644); err == nil {
		t.Fatal("accepted substituted parent")
	}
	if _, err = os.Stat(filepath.Join(outside, "out.txt")); !os.IsNotExist(err) {
		t.Fatal("unexpected outside write")
	}
	leaf := filepath.Join(dir, "existing")
	if err = os.WriteFile(leaf, []byte("before"), 0644); err != nil {
		t.Fatal(err)
	}
	f, err := bindPatchFile(leaf)
	if err != nil {
		t.Fatal(err)
	}
	defer f.root.Close()
	if err = os.Rename(leaf, leaf+".bak"); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(leaf, []byte("replacement"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = f.read(); err == nil {
		t.Fatal("read replaced entry")
	}
	if err = f.remove(); err == nil {
		t.Fatal("removed replaced entry")
	}
	if err = f.write(nil, 0644); err == nil {
		t.Fatal("overwrote replaced entry")
	}
}

func TestBindPatchFileWorksUnderTraverseOnlyAncestor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX directory execute-only mode does not apply on Windows")
	}
	base := t.TempDir()
	restricted := filepath.Join(base, "traverse-only")
	work := filepath.Join(restricted, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(restricted, 0o111); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(restricted, 0o755) })

	target := filepath.Join(work, "nested", "note.txt")
	f, err := bindPatchFile(target)
	if err != nil {
		t.Fatalf("bindPatchFile under execute-only ancestor failed: %v", err)
	}
	defer f.root.Close()
	if err := f.write([]byte("ok\n"), 0o644); err != nil {
		t.Fatalf("write under execute-only ancestor failed: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "ok\n" {
		t.Fatalf("read back = %q, err = %v", got, err)
	}
}
