package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/codeindex"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/sqlitecli"
	"github.com/hoxiai/hoxi/internal/workspace"
)

func execFixtureSQL(t *testing.T, path, query string) {
	t.Helper()
	if err := sqlitecli.WithReadWrite(t.Context(), path, 0, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, query)
		return err
	}); err != nil {
		t.Fatalf("seed sqlite fixture: %v", err)
	}
}

func TestSystemStorageInspectAndClean(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)
	// DBPath() prefers OPENCODE_DB/HOXI_DB_PATH, which the dev/test shell may
	// export and point at the real ~/.hoxi/hoxi.db. Pin both so the test can
	// never seed or clean the developer's live database.
	t.Setenv("OPENCODE_DB", filepath.Join(home, "hoxi.db"))
	t.Setenv("HOXI_DB_PATH", filepath.Join(home, "hoxi.db"))
	wsRoot := t.TempDir()

	// 1. Seed SQLite hoxi.db with transient event bloat + durable session/message rows.
	dbPath := hoxipaths.DBPath()
	seedSQL := `
CREATE TABLE session (id TEXT PRIMARY KEY, title TEXT);
CREATE TABLE message (id TEXT PRIMARY KEY, session_id TEXT, data TEXT);
CREATE TABLE event (id INTEGER PRIMARY KEY AUTOINCREMENT, type TEXT, data TEXT);
CREATE TABLE event_sequence (seq INTEGER);
INSERT INTO session (id, title) VALUES ('ses_keep', 'Keep Me');
INSERT INTO message (id, session_id, data) VALUES ('msg_keep', 'ses_keep', '{"role":"assistant"}');
`
	execFixtureSQL(t, dbPath, seedSQL)
	var insertEvents strings.Builder
	insertEvents.WriteString("BEGIN;")
	// Seed enough transient event bloat (well past ocstate's 8 MiB VACUUM
	// threshold) that deleting it leaves a free list worth rewriting.
	for i := 0; i < 512; i++ {
		insertEvents.WriteString("INSERT INTO event (type, data) VALUES ('message.updated.1', hex(zeroblob(32768)));")
	}
	insertEvents.WriteString("INSERT INTO event_sequence (seq) VALUES (512); COMMIT;")
	execFixtureSQL(t, dbPath, insertEvents.String())

	// 2. Seed runner session store with redundant turns.jsonl upserts + leftover .tmp file.
	sessionsDir := filepath.Join(home, "sessions")
	runnerSvc := runner.NewService(wsRoot, nil, nil, sessionsDir)
	sessID := "ses_cld_storage_test"
	if err := runnerSvc.Store().Put(runner.SessionRecord{ID: sessID, Runtime: "claude-code", Title: "Storage"}); err != nil {
		t.Fatal(err)
	}
	runnerSvc.Store().UpsertTurnInfo(sessID, runner.MessageInfo{ID: "m1", SessionID: sessID, Role: "assistant"})
	for i := 0; i < 12; i++ {
		runnerSvc.Store().UpsertTurnPart(sessID, runner.MessagePart{
			ID:        "p1",
			SessionID: sessID,
			MessageID: "m1",
			Type:      "text",
			Text:      strings.Repeat("T", 2048*(i+1)),
		})
	}
	runnerSvc.Store().Flush()
	if err := os.WriteFile(filepath.Join(sessionsDir, sessID, "turns.jsonl.tmp"), []byte(strings.Repeat("X", 4096)), 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Seed engine logs & tool-output, plus a bare Git snapshot repo that MUST NOT be pruned.
	logFile := filepath.Join(home, "engine-data", "opencode", "log", "2026-01-01.log")
	toolFile := filepath.Join(home, "engine-data", "opencode", "tool-output", "tool_abc")
	snapshotHead := filepath.Join(home, "engine-data", "opencode", "snapshot", "proj_1", "HEAD")
	snapshotPack := filepath.Join(home, "engine-data", "opencode", "snapshot", "proj_1", "objects", "pack", "pack-123.pack")
	if err := os.MkdirAll(filepath.Dir(logFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(toolFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(snapshotPack), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logFile, []byte(strings.Repeat("L", 16*1024)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(toolFile, []byte(strings.Repeat("O", 16*1024)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapshotHead, []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapshotPack, []byte(strings.Repeat("S", 4096)), 0o600); err != nil {
		t.Fatal(err)
	}

	// 4. Seed code-index cache + read-only git tmp_pack_* in workspace.
	codeIndexDir := filepath.Join(home, "code-index")
	if err := os.MkdirAll(codeIndexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codeIndexDir, "cached.json"), []byte(strings.Repeat("C", 8192)), 0o600); err != nil {
		t.Fatal(err)
	}
	packDir := filepath.Join(wsRoot, ".git", "objects", "pack")
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tmpPack := filepath.Join(packDir, "tmp_pack_aborted123")
	if err := os.WriteFile(tmpPack, []byte(strings.Repeat("P", 32*1024)), 0o444); err != nil {
		t.Fatal(err)
	}

	g := &Gateway{
		rootDir:    wsRoot,
		mux:        http.NewServeMux(),
		runner:     runnerSvc,
		workspaces: workspace.NewStore(wsRoot),
		codeIndex:  codeindex.NewService(codeIndexDir),
	}
	g.mux.HandleFunc("/api/hoxi/system/storage", g.handleSystemStorage)
	g.mux.HandleFunc("/api/hoxi/system/storage/clean", g.handleSystemStorageClean)

	// Inspect before clean.
	req := httptest.NewRequest(http.MethodGet, "/api/hoxi/system/storage", nil)
	rec := httptest.NewRecorder()
	g.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/hoxi/system/storage status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var before SystemStorageStats
	if err := json.Unmarshal(rec.Body.Bytes(), &before); err != nil {
		t.Fatal(err)
	}
	if before.DatabaseBytes < 2*1024*1024 {
		t.Fatalf("expected DatabaseBytes >= 2MB before clean, got %d", before.DatabaseBytes)
	}
	if before.EngineLogsBytes < 32*1024 {
		t.Fatalf("expected EngineLogsBytes >= 32KB before clean, got %d", before.EngineLogsBytes)
	}
	if before.CacheIndexBytes < 40*1024 {
		t.Fatalf("expected CacheIndexBytes >= 40KB before clean, got %d", before.CacheIndexBytes)
	}

	// Execute clean.
	cleanReq := httptest.NewRequest(http.MethodPost, "/api/hoxi/system/storage/clean", nil)
	cleanRec := httptest.NewRecorder()
	g.mux.ServeHTTP(cleanRec, cleanReq)
	if cleanRec.Code != http.StatusOK {
		t.Fatalf("POST /api/hoxi/system/storage/clean status = %d, body = %s", cleanRec.Code, cleanRec.Body.String())
	}
	var result SystemStorageCleanResult
	if err := json.Unmarshal(cleanRec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.FreedBytes < 1500*1024 {
		t.Fatalf("expected FreedBytes >= 1.5MB, got %d", result.FreedBytes)
	}
	if result.CompactedSessions != 1 {
		t.Fatalf("expected CompactedSessions = 1, got %d", result.CompactedSessions)
	}
	if result.Storage.EngineLogsBytes != 0 {
		t.Fatalf("expected EngineLogsBytes = 0 after clean, got %d", result.Storage.EngineLogsBytes)
	}
	if result.Storage.CacheIndexBytes != 0 {
		t.Fatalf("expected CacheIndexBytes = 0 after clean, got %d", result.Storage.CacheIndexBytes)
	}
	if _, err := os.Stat(tmpPack); !os.IsNotExist(err) {
		t.Fatalf("expected read-only tmp_pack_* removed, stat err = %v", err)
	}
	if _, err := os.Stat(snapshotHead); err != nil {
		t.Fatalf("expected OpenCode bare snapshot HEAD preserved after clean, stat err = %v", err)
	}
	if _, err := os.Stat(snapshotPack); err != nil {
		t.Fatalf("expected OpenCode bare snapshot pack preserved after clean, stat err = %v", err)
	}

	// Verify durable session & message rows in hoxi.db are preserved.
	var sessions, messages, events int
	const counts = `SELECT (SELECT COUNT(*) FROM session), (SELECT COUNT(*) FROM message), (SELECT COUNT(*) FROM event)`
	if err := sqlitecli.QueryRowReadOnly(t.Context(), dbPath, 0, counts, nil, &sessions, &messages, &events); err != nil {
		t.Fatalf("verify sqlite after clean: %v", err)
	}
	if sessions != 1 || messages != 1 || events != 0 {
		t.Fatalf("expected session=1, message=1, event=0 after clean, got %d, %d, %d", sessions, messages, events)
	}

	// Verify runner session turn content is preserved after compaction.
	gotRec, ok := runnerSvc.Store().Get(sessID)
	if !ok || len(gotRec.Turns) != 1 || len(gotRec.Turns[0].Parts) != 1 || len(gotRec.Turns[0].Parts[0].Text) != 12*2048 {
		t.Fatalf("expected compacted session turn preserved intact, got ok=%v turns=%d", ok, len(gotRec.Turns))
	}

	// Verify remote callers are rejected with 403 Forbidden (both allow-list and handler defense-in-depth).
	tunnelReq := httptest.NewRequest(http.MethodPost, "/api/hoxi/system/storage/clean", nil)
	tunnelRec := httptest.NewRecorder()
	g.serveTunnelRequest(tunnelRec, tunnelReq)
	if tunnelRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 from tunnel allow-list, got %d", tunnelRec.Code)
	}

	remoteReq := httptest.NewRequest(http.MethodPost, "/api/hoxi/system/storage/clean", nil)
	remoteReq = remoteReq.WithContext(context.WithValue(remoteReq.Context(), remoteSourceKey{}, remoteSourceTunnel))
	remoteRec := httptest.NewRecorder()
	g.handleSystemStorageClean(remoteRec, remoteReq)
	if remoteRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for remote storage clean, got %d", remoteRec.Code)
	}
}

func TestPruneStaleRootTempFiles(t *testing.T) {
	home := t.TempDir()
	staleTmp := filepath.Join(home, "model-pricing-cache.json.tmp-12345")
	freshTmp := filepath.Join(home, "model-pricing-cache.json.tmp-67890")
	liveCfg := filepath.Join(home, "model-pricing-cache.json")
	for _, p := range []string{staleTmp, freshTmp, liveCfg} {
		if err := os.WriteFile(p, []byte(`{"ok":true}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(staleTmp, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(liveCfg, old, old); err != nil {
		t.Fatal(err)
	}

	pruned, freed := pruneStaleRootTempFiles(home, 24*time.Hour)
	if pruned != 1 || freed <= 0 {
		t.Fatalf("pruneStaleRootTempFiles = (%d, %d), want (1, >0)", pruned, freed)
	}
	if _, err := os.Stat(staleTmp); !os.IsNotExist(err) {
		t.Fatalf("expected stale tmp file removed, stat err=%v", err)
	}
	if _, err := os.Stat(freshTmp); err != nil {
		t.Fatalf("expected fresh tmp file preserved, stat err=%v", err)
	}
	if _, err := os.Stat(liveCfg); err != nil {
		t.Fatalf("expected non-tmp config file preserved, stat err=%v", err)
	}
}
