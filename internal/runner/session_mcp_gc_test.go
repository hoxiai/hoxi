package runner

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestGCExpiredSessionMCPDirsReclaimsOrphansAndStaleIdleWhileProtectingActive(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	svc := NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(svc.CloseAll)

	idleFresh, _, err := svc.CreateSession(CreateSessionRequest{Title: "Idle Fresh", Directory: wsDir}, "")
	if err != nil {
		t.Fatal(err)
	}
	idleOld, _, err := svc.CreateSession(CreateSessionRequest{Title: "Idle Old", Directory: wsDir}, "")
	if err != nil {
		t.Fatal(err)
	}
	busyOld, _, err := svc.CreateSession(CreateSessionRequest{Title: "Busy Old", Directory: wsDir}, "")
	if err != nil {
		t.Fatal(err)
	}
	// Mark busyOld as having an active running process.
	svc.mu.Lock()
	svc.procs[busyOld.ID] = &activeProcess{}
	svc.mu.Unlock()
	t.Cleanup(func() {
		svc.mu.Lock()
		delete(svc.procs, busyOld.ID)
		svc.mu.Unlock()
	})

	sandboxDir := filepath.Join(hoxiHome, "sandbox")
	if err := os.MkdirAll(sandboxDir, 0o700); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	setTreeTime := func(dir string, ts time.Time) {
		t.Helper()
		_ = os.Chtimes(filepath.Join(dir, "shared"), ts, ts)
		_ = os.Chtimes(filepath.Join(dir, ".agents"), ts, ts)
		_ = os.Chtimes(dir, ts, ts)
	}
	mkSessionDir := func(name string, ts time.Time) string {
		t.Helper()
		p := filepath.Join(sandboxDir, name)
		if err := os.MkdirAll(filepath.Join(p, "shared"), 0o700); err != nil {
			t.Fatal(err)
		}
		setTreeTime(p, ts)
		return p
	}

	// 1. Deleted/orphaned session older than orphan grace -> MUST BE RECLAIMED.
	orphanOldDir := mkSessionDir("session-mcp-ses_deleted_old", now.Add(-2*time.Hour))
	// 2. Deleted/orphaned session younger than orphan grace -> MUST BE KEPT.
	orphanFreshDir := mkSessionDir("session-mcp-ses_deleted_fresh", now.Add(-2*time.Minute))
	// 3. Known idle session older than 7 days -> MUST BE RECLAIMED.
	idleOldDir := mkSessionDir("session-mcp-"+sanitizeSessionMCPPathToken(idleOld.ID, "session"), now.Add(-10*24*time.Hour))
	// 4. Known idle session younger than 7 days -> MUST BE KEPT.
	idleFreshDir := mkSessionDir("session-mcp-"+sanitizeSessionMCPPathToken(idleFresh.ID, "session"), now.Add(-2*24*time.Hour))
	// 5. Busy session even with old mtime -> MUST BE KEPT.
	busyOldDir := mkSessionDir("session-mcp-"+sanitizeSessionMCPPathToken(busyOld.ID, "session"), now.Add(-15*24*time.Hour))
	// 6. Orphan dir with freshly active .agents/mcp_config.json -> MUST BE KEPT.
	activeCfgDir := mkSessionDir("session-mcp-ses_other_instance", now.Add(-12*24*time.Hour))
	if err := os.MkdirAll(filepath.Join(activeCfgDir, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(activeCfgDir, ".agents", "mcp_config.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// 7. Symlink masquerading as session-mcp-* -> MUST BE SKIPPED (target untouched).
	outsideTarget := t.TempDir()
	symlinkDir := filepath.Join(sandboxDir, "session-mcp-ses_symlink_trap")
	if err := os.Symlink(outsideTarget, symlinkDir); err != nil {
		t.Fatal(err)
	}
	// 8. Non-session-mcp directory -> MUST BE KEPT.
	unrelatedDir := filepath.Join(sandboxDir, "other-tool-cache")
	if err := os.MkdirAll(unrelatedDir, 0o700); err != nil {
		t.Fatal(err)
	}

	removed := svc.gcExpiredSessionMCPDirs(sandboxDir, now, 7*24*time.Hour, 10*time.Minute)
	if removed != 2 {
		t.Fatalf("expected exactly 2 expired dirs removed, got %d", removed)
	}

	for _, gone := range []string{orphanOldDir, idleOldDir} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected %s to be reclaimed, stat err=%v", gone, err)
		}
	}
	for _, kept := range []string{orphanFreshDir, idleFreshDir, busyOldDir, activeCfgDir, symlinkDir, outsideTarget, unrelatedDir} {
		if _, err := os.Lstat(kept); err != nil {
			t.Errorf("expected %s to remain untouched, err=%v", kept, err)
		}
	}
}
