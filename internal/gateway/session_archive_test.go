package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/runner"
)

func TestSessionArchiveSettingsRoutePersistsValidatesAndRejectsTunnel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)

	g := New(0, "test", t.TempDir(), nil, nil)
	defer g.CloseBrowser()

	getSettings := func(gw *Gateway) sessionArchiveSettingsResponse {
		t.Helper()
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, localRequest(http.MethodGet, "/api/hoxi/system/session-archive", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/hoxi/system/session-archive = %d: %s", rec.Code, rec.Body.String())
		}
		var cfg sessionArchiveSettingsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	putSettings := func(gw *Gateway, body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, localRequest(http.MethodPut, "/api/hoxi/system/session-archive", strings.NewReader(body)))
		return rec
	}

	// Default must be 7 days.
	if cfg := getSettings(g); cfg.AutoArchiveDays != DefaultAutoArchiveDays {
		t.Fatalf("default autoArchiveDays = %d, want %d", cfg.AutoArchiveDays, DefaultAutoArchiveDays)
	}

	// Update to 14 days and verify bootstrap + system-info reflect it.
	if rec := putSettings(g, `{"autoArchiveDays":14}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT 14 = %d: %s", rec.Code, rec.Body.String())
	}
	for _, endpoint := range []string{"/api/hoxi/bootstrap", "/api/hoxi/system-info"} {
		rec := httptest.NewRecorder()
		g.ServeHTTP(rec, localRequest(http.MethodGet, endpoint, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", endpoint, rec.Code, rec.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload["autoArchiveDays"] != float64(14) {
			t.Fatalf("%s autoArchiveDays = %v, want 14", endpoint, payload["autoArchiveDays"])
		}
	}

	// Restart a fresh Gateway over the same HOXI_HOME and confirm persistence.
	g2 := New(0, "test", t.TempDir(), nil, nil)
	defer g2.CloseBrowser()
	if cfg := getSettings(g2); cfg.AutoArchiveDays != 14 {
		t.Fatalf("reloaded autoArchiveDays = %d, want 14", cfg.AutoArchiveDays)
	}

	// Reject malformed / out-of-range payloads.
	for _, bad := range []string{`{}`, `{"autoArchiveDays":-1}`, `{"autoArchiveDays":366}`, `{"autoArchiveDays":"7"}`, `{"autoArchiveDays":7,"extra":1}`} {
		if rec := putSettings(g2, bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("PUT %s = %d, want 400: %s", bad, rec.Code, rec.Body.String())
		}
	}

	// Remote tunnel callers must be rejected with 403.
	remoteRec := httptest.NewRecorder()
	g2.serveTunnelRequest(remoteRec, localRequest(http.MethodPut, "/api/hoxi/system/session-archive", strings.NewReader(`{"autoArchiveDays":7}`)))
	if remoteRec.Code != http.StatusForbidden {
		t.Fatalf("tunnel PUT /api/hoxi/system/session-archive = %d, want 403", remoteRec.Code)
	}

	// Corrupt settings file is backed up and safely falls back to default 7 days.
	cfgPath := sessionArchiveSettingsPath()
	if err := os.WriteFile(cfgPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := loadSessionArchiveSettingsFrom(cfgPath); got != DefaultAutoArchiveDays {
		t.Fatalf("corrupt fallback = %d, want %d", got, DefaultAutoArchiveDays)
	}
	backups, _ := filepath.Glob(cfgPath + ".corrupt-*")
	if len(backups) != 1 {
		t.Fatalf("expected 1 corrupt settings backup, got %v", backups)
	}
}

func initTestGitRepo(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
			"GIT_TERMINAL_PROMPT=0",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "initial")
}

func TestAutoArchiveSweepRespectsDirtyWorktreeActiveRecentAndReversibility(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)
	repo := t.TempDir()
	initTestGitRepo(t, repo)

	g := New(0, "test", repo, nil, nil)
	defer g.CloseBrowser()

	now := time.Now()
	tenDaysAgo := now.Add(-10 * 24 * time.Hour).UnixMilli()
	threeDaysAgo := now.Add(-3 * 24 * time.Hour).UnixMilli()
	store := g.runner.Store()

	// Create two real isolated worktrees: one clean, one with uncommitted edits.
	cleanWT, err := g.worktrees.ForDirectory(repo).Create("ses_nat_clean_wt")
	if err != nil {
		t.Fatal(err)
	}
	dirtyWT, err := g.worktrees.ForDirectory(repo).Create("ses_nat_dirty_wt")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirtyWT.Directory, "README.md"), []byte("uncommitted edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	seed := []runner.SessionRecord{
		{ID: "ses_nat_old_local", Runtime: string(runner.RuntimeNative), ProjectDir: repo, WorktreePath: repo, CreatedAt: tenDaysAgo, UpdatedAt: tenDaysAgo},
		{ID: "ses_nat_active_old", Runtime: string(runner.RuntimeNative), ProjectDir: repo, WorktreePath: repo, CreatedAt: tenDaysAgo, UpdatedAt: tenDaysAgo},
		{ID: "ses_nat_recent", Runtime: string(runner.RuntimeNative), ProjectDir: repo, WorktreePath: repo, CreatedAt: threeDaysAgo, UpdatedAt: threeDaysAgo},
		{ID: "ses_nat_unarchived", Runtime: string(runner.RuntimeNative), ProjectDir: repo, WorktreePath: repo, CreatedAt: tenDaysAgo, UpdatedAt: tenDaysAgo, UnarchivedAt: threeDaysAgo},
		{ID: "ses_nat_manual_arch", Runtime: string(runner.RuntimeNative), ProjectDir: repo, WorktreePath: repo, CreatedAt: tenDaysAgo, UpdatedAt: tenDaysAgo, ArchivedAt: threeDaysAgo},
		{ID: "ses_nat_clean_wt", Runtime: string(runner.RuntimeNative), ProjectDir: repo, WorktreePath: cleanWT.Directory, BaseCommit: cleanWT.BaseCommit, SandboxMode: "worktree", CreatedAt: tenDaysAgo, UpdatedAt: tenDaysAgo},
		{ID: "ses_nat_dirty_wt", Runtime: string(runner.RuntimeNative), ProjectDir: repo, WorktreePath: dirtyWT.Directory, BaseCommit: dirtyWT.BaseCommit, SandboxMode: "worktree", CreatedAt: tenDaysAgo, UpdatedAt: tenDaysAgo},
	}
	for _, rec := range seed {
		if err := store.Put(rec); err != nil {
			t.Fatal(err)
		}
		// Evict freshly put records so LastAccessAt doesn't look recently opened.
		store.EvictSession(rec.ID)
	}
	// Open one old session in memory to simulate a user actively reading it.
	if err := store.Put(runner.SessionRecord{
		ID: "ses_nat_reading", Runtime: string(runner.RuntimeNative), ProjectDir: repo, WorktreePath: repo, CreatedAt: tenDaysAgo, UpdatedAt: tenDaysAgo,
	}); err != nil {
		t.Fatal(err)
	}

	archived, unarchived := g.runAutoArchiveSweep(context.Background(), "ses_nat_active_old", now)
	if len(unarchived) != 0 {
		t.Fatalf("unexpected unarchived on first sweep: %v", unarchived)
	}
	archivedSet := map[string]bool{}
	for _, id := range archived {
		archivedSet[id] = true
	}
	if !archivedSet["ses_nat_old_local"] || !archivedSet["ses_nat_clean_wt"] || len(archived) != 2 {
		t.Fatalf("archived = %v, want [ses_nat_old_local, ses_nat_clean_wt]", archived)
	}

	// Clean worktree directory must remain intact on disk (archiving never deletes worktrees).
	if info, statErr := os.Stat(cleanWT.Directory); statErr != nil || !info.IsDir() {
		t.Fatalf("clean worktree should stay intact after archive: err=%v", statErr)
	}

	// Dirty worktree, active, recent, recently-unarchived, and recently-read sessions stay unarchived.
	for _, keepID := range []string{"ses_nat_dirty_wt", "ses_nat_active_old", "ses_nat_recent", "ses_nat_unarchived", "ses_nat_reading"} {
		meta, ok := store.Meta(keepID)
		if !ok || meta.ArchivedAt > 0 {
			t.Fatalf("session %s should stay active, got meta=%+v", keepID, meta)
		}
	}

	// Widening threshold to 30 days reverses auto-archived sessions but preserves manual archive.
	g.setAutoArchiveDays(30)
	archived2, unarchived2 := g.runAutoArchiveSweep(context.Background(), "", now)
	if len(archived2) != 0 || len(unarchived2) != 2 {
		t.Fatalf("widening threshold: archived=%v unarchived=%v, want 0 archived / 2 unarchived", archived2, unarchived2)
	}
	if meta, _ := store.Meta("ses_nat_manual_arch"); meta.ArchivedAt == 0 {
		t.Fatal("manual archive must not be unarchived when auto-archive window widens")
	}

	// Re-archive at 7 days, then disable (0) and confirm auto-archived sessions restore cleanly.
	g.setAutoArchiveDays(7)
	g.runAutoArchiveSweep(context.Background(), "ses_nat_active_old", now)
	g.setAutoArchiveDays(0)
	_, unarchivedOff := g.runAutoArchiveSweep(context.Background(), "", now)
	if len(unarchivedOff) != 2 {
		t.Fatalf("disabling auto-archive restored %v, want 2 auto-archived sessions", unarchivedOff)
	}
	if meta, _ := store.Meta("ses_nat_manual_arch"); meta.ArchivedAt == 0 {
		t.Fatal("disabling auto-archive must keep manually archived sessions archived")
	}
}
