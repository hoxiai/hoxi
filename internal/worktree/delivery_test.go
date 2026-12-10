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
