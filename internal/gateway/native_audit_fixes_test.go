package gateway

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/hoxiai/hoxi/internal/scheduler"
)

func TestExtractCodeIndexTargetReadsContextInspectPayload(t *testing.T) {
	parsed := map[string]any{
		"directory": "/repo",
		"inspect": map[string]any{
			"path":      "pkg/billing.go",
			"symbol":    "ComputeTotal",
			"startLine": float64(42),
		},
	}
	rel, sym, line := extractCodeIndexTarget("", "", 0, parsed)
	if rel != "pkg/billing.go" || sym != "ComputeTotal" || line != 42 {
		t.Fatalf("extractCodeIndexTarget(context) = (%q, %q, %d), want (pkg/billing.go, ComputeTotal, 42)", rel, sym, line)
	}
}

func TestIsDisallowedCodeIndexPathBlocksSymlinksToSecrets(t *testing.T) {
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(ws, ".env")
	gitCfg := filepath.Join(ws, ".git", "config")
	for _, p := range []string{envPath, gitCfg} {
		if err := os.WriteFile(p, []byte("SECRET=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(envPath, filepath.Join(ws, "leak_env.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(gitCfg, filepath.Join(ws, "leak_git.go")); err != nil {
		t.Fatal(err)
	}
	if !isDisallowedCodeIndexPath(ws, "leak_env.go") {
		t.Fatal("expected symlink to .env to be disallowed")
	}
	if !isDisallowedCodeIndexPath(ws, "leak_git.go") {
		t.Fatal("expected symlink to .git/config to be disallowed")
	}
}

func TestScheduleBelongsToWorkspacePreventsCrossProjectAccess(t *testing.T) {
	schA := scheduler.Schedule{ID: "s1", ProjectID: "proj_a", Directory: "/ws/a"}
	if !scheduleBelongsToWorkspace(schA, "proj_a", "/ws/a") {
		t.Fatal("expected same project schedule to be accessible")
	}
	if scheduleBelongsToWorkspace(schA, "proj_b", "/ws/b") {
		t.Fatal("expected cross-project schedule access to be rejected")
	}
}

func TestRevisionTrackerForSessionUsesTrueLRU(t *testing.T) {
	g := &gatewayNativeAgent{}
	hot := g.revisionTrackerForSession("ses_hot")
	for i := 0; i < maxTrackedNativeRevisionSessions+10; i++ {
		_ = g.revisionTrackerForSession(fmt.Sprintf("ses_churn_%d", i))
		// Keep touching ses_hot so true LRU never evicts it.
		if got := g.revisionTrackerForSession("ses_hot"); got != hot {
			t.Fatalf("active session ses_hot was evicted at iteration %d (FIFO instead of LRU)", i)
		}
	}
}
