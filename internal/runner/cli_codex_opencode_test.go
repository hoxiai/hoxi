package runner

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/sqlitecli"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/testutil/execstub"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestBuildCodexAndOpenCodeCLIArgs(t *testing.T) {
	gotFresh := BuildCodexArgs("build", "gpt-5.4", "high", "")
	wantFresh := []string{"exec", "--json", "--skip-git-repo-check", "-s", "workspace-write", "-m", "gpt-5.4", "-c", `model_reasoning_effort="high"`, "-"}
	if !reflect.DeepEqual(gotFresh, wantFresh) {
		t.Fatalf("BuildCodexArgs fresh = %v, want %v", gotFresh, wantFresh)
	}
	for _, arg := range gotFresh {
		if arg == "--full-auto" {
			t.Fatalf("BuildCodexArgs must not emit removed --full-auto flag: %v", gotFresh)
		}
	}

	gotPlan := BuildCodexArgs("plan", "o3", "", "")
	wantPlan := []string{"exec", "--json", "--skip-git-repo-check", "-s", "read-only", "-m", "o3", "-"}
	if !reflect.DeepEqual(gotPlan, wantPlan) {
		t.Fatalf("BuildCodexArgs plan = %v, want %v", gotPlan, wantPlan)
	}

	gotResume := BuildCodexArgs("build", "gpt-5.4", "medium", "thr_123")
	wantResume := []string{"exec", "resume", "thr_123", "--json", "--skip-git-repo-check", "-m", "gpt-5.4", "-c", `model_reasoning_effort="medium"`, "-"}
	if !reflect.DeepEqual(gotResume, wantResume) {
		t.Fatalf("BuildCodexArgs resume = %v, want %v", gotResume, wantResume)
	}

	gotOC := BuildOpenCodeCLIArgs("plan", "anthropic", "claude-sonnet-4-5", "high", "ses_ext_9")
	wantOC := []string{"run", "--format", "json", "--agent", "plan", "-m", "anthropic/claude-sonnet-4-5", "--variant", "high", "-s", "ses_ext_9"}
	if !reflect.DeepEqual(gotOC, wantOC) {
		t.Fatalf("BuildOpenCodeCLIArgs = %v, want %v", gotOC, wantOC)
	}
}

func TestTranslateCodexAndOpenCodeCLIStreams(t *testing.T) {
	trCdx := NewTurnTranslator("ses_cdx_1", string(RuntimeCodex), "msg_a_1", "msg_u_1", "codex", "gpt-5.4", "build", "")
	trCdx.FeedLine(`{"type":"thread.started","thread_id":"thr_abc"}`)
	if trCdx.ExternalID() != "thr_abc" {
		t.Fatalf("expected externalID thr_abc, got %q", trCdx.ExternalID())
	}
	evtsCmd := trCdx.FeedLine(`{"type":"item.completed","item":{"id":"cmd_1","type":"command_execution","command":"go test ./...","aggregated_output":"ok","exit_code":0}}`)
	if len(evtsCmd) != 1 || evtsCmd[0].Type != "message.part.updated" {
		t.Fatalf("unexpected codex cmd events: %+v", evtsCmd)
	}
	evtsMsg := trCdx.FeedLine(`{"type":"item.completed","item":{"id":"msg_1","type":"agent_message","text":"All tests passed."}}`)
	if len(evtsMsg) != 1 {
		t.Fatalf("unexpected codex msg events: %+v", evtsMsg)
	}
	evtsDone := trCdx.FeedLine(`{"type":"turn.completed","usage":{"input_tokens":1200,"cached_input_tokens":400,"output_tokens":80}}`)
	if !trCdx.IsTurnFinished() || len(evtsDone) != 3 {
		t.Fatalf("expected codex turn finished with 3 terminal events, got finished=%v evts=%d", trCdx.IsTurnFinished(), len(evtsDone))
	}
	if tok := trCdx.MsgInfo.Tokens; tok == nil || tok.Input != 800 || tok.Cache.Read != 400 || tok.Output != 80 || tok.Reasoning != 0 || tok.Total != 1280 {
		t.Fatalf("codex tokens must subtract cached_input_tokens from input_tokens: got %+v", tok)
	}

	trCdxReason := NewTurnTranslator("ses_cdx_2", string(RuntimeCodex), "msg_a_r", "msg_u_r", "codex", "o3", "build", "")
	trCdxReason.FeedLine(`{"type":"turn.completed","usage":{"input_tokens":1200,"cached_input_tokens":400,"output_tokens":80,"reasoning_output_tokens":30}}`)
	if tok := trCdxReason.MsgInfo.Tokens; tok == nil || tok.Input != 800 || tok.Cache.Read != 400 || tok.Output != 50 || tok.Reasoning != 30 || tok.Total != 1280 {
		t.Fatalf("codex tokens must subtract reasoning_output_tokens from output_tokens: got %+v", tok)
	}

	trCdxReasonOnly := NewTurnTranslator("ses_cdx_3", string(RuntimeCodex), "msg_a_ro", "msg_u_ro", "codex", "o3", "build", "")
	trCdxReasonOnly.FeedLine(`{"type":"turn.completed","usage":{"input_tokens":500,"cached_input_tokens":200,"output_tokens":0,"reasoning_output_tokens":45}}`)
	if tok := trCdxReasonOnly.MsgInfo.Tokens; tok == nil || tok.Input != 300 || tok.Cache.Read != 200 || tok.Output != 0 || tok.Reasoning != 45 || tok.Total != 545 {
		t.Fatalf("codex reasoning-only turn must retain reasoning_output_tokens when output_tokens=0: got %+v", tok)
	}

	trOC := NewTurnTranslator("ses_hoxi_1", string(RuntimeOpenCode), "msg_a_2", "msg_u_2", "opencode", "openai/gpt-5", "build", "")
	trOC.FeedLine(`{"type":"text","sessionID":"ses_oc_99","part":{"id":"prt_1","type":"text","text":"Done from OpenCode CLI"}}`)
	if trOC.ExternalID() != "ses_oc_99" {
		t.Fatalf("expected externalID ses_oc_99, got %q", trOC.ExternalID())
	}
	// Intermediate step_finish with tool-calls must NOT close the turn.
	if evts := trOC.FeedLine(`{"type":"step_finish","sessionID":"ses_oc_99","part":{"reason":"tool-calls","tokens":{"input":100,"output":20,"cache":{"read":500,"write":50}}}}`); len(evts) != 0 || trOC.IsTurnFinished() {
		t.Fatalf("tool-calls step_finish should not finish turn: %+v", evts)
	}
	evtsOCDone := trOC.FeedLine(`{"type":"step_finish","sessionID":"ses_oc_99","part":{"reason":"stop","cost":0.01,"tokens":{"input":200,"output":40,"reasoning":10,"cache":{"read":800,"write":0}}}}`)
	if !trOC.IsTurnFinished() || len(evtsOCDone) != 3 {
		t.Fatalf("expected opencode CLI turn finished, got finished=%v len=%d", trOC.IsTurnFinished(), len(evtsOCDone))
	}
	// Context/Total must reflect only the latest step's occupancy (200+40+10+800=1050),
	// while Input/Output/Reasoning/Cache retain cumulative turn billing buckets.
	tok := trOC.MsgInfo.Tokens
	if tok == nil || tok.Context != 1050 || tok.Total != 1050 || tok.Input != 300 || tok.Output != 60 || tok.Reasoning != 10 || tok.Cache.Read != 1300 || tok.Cache.Write != 50 {
		t.Fatalf("unexpected opencode CLI tokens: %+v", tok)
	}
}

func TestDaemonlessDefaultNativeAndSQLiteMigration(t *testing.T) {
	projDir := t.TempDir()
	storeDir := filepath.Join(t.TempDir(), "sessions")
	svc := NewService(projDir, nil, nil, storeDir)
	defer svc.CloseAll()

	// 1. Without an OpenCode daemon, empty runtime defaults to "native" (ses_nat_).
	infoNat, status, err := svc.CreateConversation(context.Background(), CreateSessionRequest{
		Directory: projDir,
		Title:     "Default Native Chat",
	}, projDir)
	if err != nil || status != 200 {
		t.Fatalf("CreateConversation default failed: status=%d err=%v", status, err)
	}
	if infoNat.Runtime != string(RuntimeNative) || !strings.HasPrefix(infoNat.ID, "ses_nat_") {
		t.Fatalf("expected default native runtime & ses_nat_ ID, got runtime=%q id=%q", infoNat.Runtime, infoNat.ID)
	}

	// 2. Explicit "opencode" runtime creates a standalone Hoxi-managed CLI session without daemon HTTP calls.
	infoOC, status, err := svc.CreateConversation(context.Background(), CreateSessionRequest{
		Runtime:   "opencode",
		Directory: projDir,
		Title:     "Single-Turn OpenCode CLI",
	}, projDir)
	if err != nil || status != 200 || infoOC.Runtime != "opencode" {
		t.Fatalf("CreateConversation opencode CLI failed: status=%d err=%v info=%+v", status, err, infoOC)
	}
	if infoOC.Capabilities == nil || infoOC.Capabilities.Compact || infoOC.Capabilities.Approval {
		t.Fatalf("daemonless OpenCode CLI session must report Compact=false and Approval=false, got %+v", infoOC.Capabilities)
	}
	if infoNat.Capabilities == nil || !infoNat.Capabilities.Compact || !infoNat.Capabilities.Approval {
		t.Fatalf("native session must report Compact=true and Approval=true, got %+v", infoNat.Capabilities)
	}

	// 3. Explicit "codex" runtime creates a ses_cdx_ CLI session.
	infoCdx, status, err := svc.CreateConversation(context.Background(), CreateSessionRequest{
		Runtime:   "codex",
		Directory: projDir,
		Title:     "Single-Turn Codex CLI",
	}, projDir)
	if err != nil || status != 200 || infoCdx.Runtime != "codex" || !strings.HasPrefix(infoCdx.ID, "ses_cdx_") {
		t.Fatalf("CreateConversation codex CLI failed: status=%d err=%v info=%+v", status, err, infoCdx)
	}

	// 4. Legacy opencode.db SQLite sessions migrate losslessly into runner.Store.
	dbPath := filepath.Join(t.TempDir(), "opencode.db")
	initSQL := `
CREATE TABLE session (id TEXT PRIMARY KEY, parent_id TEXT, directory TEXT, title TEXT, time_created INTEGER, time_updated INTEGER, model TEXT, metadata TEXT);
CREATE TABLE message (id TEXT PRIMARY KEY, session_id TEXT, time_created INTEGER, data TEXT);
CREATE TABLE part (id TEXT PRIMARY KEY, session_id TEXT, message_id TEXT, time_created INTEGER, data TEXT);
INSERT INTO session VALUES ('ses_legacy_42', NULL, '` + strings.ReplaceAll(projDir, "'", "''") + `', 'Legacy Architecture Thread', 1700000000000, 1700000005000, 'anthropic/claude-sonnet-4-5', '{}');
INSERT INTO message VALUES ('msg_u_legacy', 'ses_legacy_42', 1700000001000, '{"id":"msg_u_legacy","role":"user","time":{"created":1700000001000}}');
INSERT INTO part VALUES ('prt_u_1', 'ses_legacy_42', 'msg_u_legacy', 1700000001000, '{"id":"prt_u_1","type":"text","text":"Explain the gateway architecture"}');
INSERT INTO message VALUES ('msg_a_legacy', 'ses_legacy_42', 1700000003000, '{"id":"msg_a_legacy","role":"assistant","providerID":"anthropic","modelID":"claude-sonnet-4-5","time":{"created":1700000003000,"completed":1700000005000}}');
INSERT INTO part VALUES ('prt_a_1', 'ses_legacy_42', 'msg_a_legacy', 1700000004000, '{"id":"prt_a_1","type":"text","text":"The gateway routes sessions natively in Go."}');
`
	if err := sqlitecli.WithReadWrite(context.Background(), dbPath, 5*time.Second, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, initSQL)
		return err
	}); err != nil {
		t.Fatalf("seed sqlite db failed: %v", err)
	}

	count := svc.MigrateOpenCodeDB(dbPath)
	if count != 1 {
		t.Fatalf("expected 1 migrated session, got %d", count)
	}
	migrated, ok := svc.Store().Get("ses_legacy_42")
	if !ok {
		t.Fatal("expected ses_legacy_42 in runner store")
	}
	if migrated.Runtime != string(RuntimeNative) || migrated.ProviderID != "anthropic" || migrated.ModelID != "claude-sonnet-4-5" || len(migrated.Turns) != 2 {
		t.Fatalf("unexpected migrated record: runtime=%q provider=%q model=%q turns=%d", migrated.Runtime, migrated.ProviderID, migrated.ModelID, len(migrated.Turns))
	}
}

func TestQoderModelsReportsUnauthenticatedWhenNotLoggedIn(t *testing.T) {
	binDir := t.TempDir()
	unauthQoder := execstub.Write(t, binDir, "qoderclicn-unauth", "printf 'Not logged in\\n'\n")
	t.Setenv("QODER_BIN", "")
	t.Setenv("QODER_CN_BIN", unauthQoder)

	svc := NewService(t.TempDir(), nil, nil, filepath.Join(t.TempDir(), "store.json"))
	defer svc.CloseAll()
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/hoxi/runner/qoder/models?refresh=1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("qoder unauth models returned %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Installed     bool `json:"installed"`
		Authenticated bool `json:"authenticated"`
		Available     bool `json:"available"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("qoder unauth invalid JSON: %v", err)
	}
	if !payload.Installed || payload.Authenticated || payload.Available {
		t.Fatalf("expected installed=true, authenticated=false, available=false for unlogged Qoder, got %+v", payload)
	}
}

func TestDaemonlessOpenCodeCapabilitiesAndHTTPProjection(t *testing.T) {
	cliCaps := RuntimeCapabilitiesForMode(string(RuntimeOpenCode), false, false)
	if cliCaps.Compact || cliCaps.Approval || !cliCaps.Steer || !cliCaps.Resume || !cliCaps.Attachments {
		t.Fatalf("unexpected daemonless OpenCode CLI capabilities: %+v", cliCaps)
	}
	daemonCaps := RuntimeCapabilitiesForMode(string(RuntimeOpenCode), false, true)
	if !daemonCaps.Compact || !daemonCaps.Approval {
		t.Fatalf("unexpected OpenCode daemon capabilities: %+v", daemonCaps)
	}

	projDir := t.TempDir()
	svc := NewService(projDir, nil, nil, filepath.Join(t.TempDir(), "sessions"))
	defer svc.CloseAll()

	info, status, err := svc.CreateConversation(context.Background(), CreateSessionRequest{
		Runtime:   string(RuntimeOpenCode),
		Directory: projDir,
		Title:     "Daemonless OC",
	}, projDir)
	if err != nil || status != http.StatusOK {
		t.Fatalf("CreateConversation: status=%d err=%v", status, err)
	}

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	checkEndpoint := func(wantCompact, wantApproval bool) {
		t.Helper()
		wSingle := httptest.NewRecorder()
		mux.ServeHTTP(wSingle, httptest.NewRequest(http.MethodGet, "/api/hoxi/runner/sessions/"+info.ID, nil))
		if wSingle.Code != http.StatusOK {
			t.Fatalf("GET single session: %d %s", wSingle.Code, wSingle.Body.String())
		}
		var got SessionInfo
		if err := json.Unmarshal(wSingle.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Capabilities == nil || got.Capabilities.Compact != wantCompact || got.Capabilities.Approval != wantApproval {
			t.Fatalf("single session capabilities = %+v, want compact=%v approval=%v", got.Capabilities, wantCompact, wantApproval)
		}

		wList := httptest.NewRecorder()
		mux.ServeHTTP(wList, httptest.NewRequest(http.MethodGet, "/api/hoxi/runner/sessions", nil))
		if wList.Code != http.StatusOK {
			t.Fatalf("GET sessions list: %d %s", wList.Code, wList.Body.String())
		}
		var list []SessionInfo
		if err := json.Unmarshal(wList.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		if len(list) != 1 || list[0].Capabilities == nil || list[0].Capabilities.Compact != wantCompact || list[0].Capabilities.Approval != wantApproval {
			t.Fatalf("list session capabilities = %+v, want compact=%v approval=%v", list, wantCompact, wantApproval)
		}
	}

	// Without daemon, HTTP responses report Compact=false and Approval=false.
	checkEndpoint(false, false)

	// Once an OpenCode daemon endpoint is configured, capabilities reflect daemon support.
	ocSrv := httptest.NewServer(http.NotFoundHandler())
	defer ocSrv.Close()
	svc.ConfigureOpenCode(ocSrv.URL, "secret")
	checkEndpoint(true, true)
}

func TestResolveCLIBinaryAndPostRestartResumeCodexAndDaemonlessOpenCode(t *testing.T) {
	binDir := t.TempDir()
	codexStub := execstub.Write(t, binDir, "codex", `printf '{"type":"thread.started","thread_id":"thr_codex_resumed"}\n'
printf '{"type":"item.completed","item":{"id":"msg_1","type":"agent_message","text":"CODEX_RESUMED_OK"}}\n'
printf '{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}\n'
`)
	ocStub := execstub.Write(t, binDir, "opencode", `printf '{"type":"text","sessionID":"ses_oc_cli_resumed","part":{"id":"prt_1","type":"text","text":"OPENCODE_CLI_RESUMED_OK"}}\n'
printf '{"type":"step_finish","sessionID":"ses_oc_cli_resumed","part":{"reason":"stop","tokens":{"input":10,"output":5}}}\n'
`)
	t.Setenv("HOXI_CODEX_BIN", codexStub)
	t.Setenv("HOXI_OPENCODE_BIN", ocStub)

	if got, err := resolveCLIBinaryForRuntime(string(RuntimeCodex), "gpt-5.4"); err != nil || got != codexStub {
		t.Fatalf("resolveCLIBinaryForRuntime(codex) = %q, %v; want %q", got, err, codexStub)
	}
	if got, err := resolveCLIBinaryForRuntime(string(RuntimeOpenCode), "openai/gpt-5"); err != nil || got != ocStub {
		t.Fatalf("resolveCLIBinaryForRuntime(opencode) = %q, %v; want %q", got, err, ocStub)
	}

	// Missing Codex binary must fail with a Codex-specific error instead of falling back to agy.
	t.Setenv("HOXI_CODEX_BIN", filepath.Join(binDir, "missing-codex"))
	if got, err := resolveCLIBinaryForRuntime(string(RuntimeCodex), "gpt-5.4"); err == nil || !strings.Contains(strings.ToLower(err.Error()), "codex") {
		t.Fatalf("expected Codex binary error, got bin=%q err=%v", got, err)
	}
	t.Setenv("HOXI_CODEX_BIN", codexStub)

	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	now := time.Now().UnixMilli()

	seed := NewStore(storeDir)
	for _, rec := range []SessionRecord{
		{
			ID: "ses_cdx_restart", Runtime: string(RuntimeCodex), ExternalID: "thr_codex_prev",
			ProjectDir: repoDir, WorktreePath: repoDir, SandboxMode: "local",
			ProviderID: "codex", ModelID: "gpt-5.4", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "ses_oc_cli_restart", Runtime: string(RuntimeOpenCode), ExternalID: "ses_oc_cli_prev",
			ProjectDir: repoDir, WorktreePath: repoDir, SandboxMode: "local",
			ProviderID: "openai", ModelID: "gpt-5", CreatedAt: now, UpdatedAt: now,
		},
	} {
		if err := seed.Put(rec); err != nil {
			t.Fatal(err)
		}
	}
	rawLedger, _ := json.Marshal(taskLedgerDoc{
		Version: taskLedgerVersion,
		Entries: []InflightTurnEntry{
			{
				SessionID: "ses_cdx_restart", Runtime: string(RuntimeCodex), ExternalID: "thr_codex_prev",
				UserMsgID: "msg_u_cdx", Mode: "build", ProviderID: "codex", ModelID: "gpt-5.4",
				PromptText: "finish codex work", StartedAt: now, UpdatedAt: now, GracefulRestart: true,
			},
			{
				SessionID: "ses_oc_cli_restart", Runtime: string(RuntimeOpenCode), ExternalID: "ses_oc_cli_prev",
				UserMsgID: "msg_u_oc_cli", Mode: "build", ProviderID: "openai", ModelID: "gpt-5",
				PromptText: "finish opencode cli work", StartedAt: now, UpdatedAt: now, GracefulRestart: true,
			},
		},
	})
	if err := os.WriteFile(filepath.Join(stateRoot, taskLedgerFile), rawLedger, 0o600); err != nil {
		t.Fatal(err)
	}

	// Daemonless Service (no ConfigureOpenCode): OpenCode CLI must resume via CLI
	// immediately without waiting 25s polling /global/health.
	svc := NewService(repoDir, worktree.NewManager(repoDir), statusbar.NewTracker(), storeDir)
	defer svc.CloseAll()

	start := time.Now()
	svc.ResumeInterruptedTurns(context.Background())

	deadline := time.Now().Add(5 * time.Second)
	for len(svc.busySessionIDs()) > 0 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if elapsed := time.Since(start); elapsed >= 5*time.Second {
		t.Fatalf("daemonless OpenCode/Codex resume took too long (%s); likely stalled polling /global/health", elapsed)
	}

	assertHasText := func(sessionID, wantText string) {
		t.Helper()
		rec, ok := svc.store.Get(sessionID)
		if !ok {
			t.Fatalf("missing session %s", sessionID)
		}
		for _, turn := range rec.Turns {
			for _, part := range turn.Parts {
				if part.Type == "text" && strings.Contains(part.Text, wantText) {
					return
				}
			}
		}
		t.Fatalf("session %s did not record %q after resume; turns=%+v", sessionID, wantText, rec.Turns)
	}
	assertHasText("ses_cdx_restart", "CODEX_RESUMED_OK")
	assertHasText("ses_oc_cli_restart", "OPENCODE_CLI_RESUMED_OK")
}

func TestCLIFirstPromptPersistsDerivedTitle(t *testing.T) {
	ws, storeDir := t.TempDir(), t.TempDir()
	binDir := t.TempDir()
	stubBin := execstub.Write(t, binDir, "codex-stub",
		`printf '{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}\n'`+"\n",
	)
	svc := NewService(ws, nil, nil, storeDir)
	t.Cleanup(svc.CloseAll)

	for _, tc := range []struct {
		name         string
		runtime      string
		initialTitle string
	}{
		{"chinese placeholder", string(RuntimeCodex), "新会话"},
		{"runtime default placeholder", string(RuntimeClaudeCode), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, status, err := svc.CreateSession(CreateSessionRequest{
				Runtime:     tc.runtime,
				Title:       tc.initialTitle,
				Directory:   ws,
				SandboxMode: "local",
			}, ws)
			if err != nil || status != http.StatusOK {
				t.Fatalf("CreateSession: %d %v", status, err)
			}
			ch, unsub := svc.Subscribe(info.ID)
			t.Cleanup(unsub)

			rec, ok := svc.store.Get(info.ID)
			if !ok {
				t.Fatalf("session %s missing", info.ID)
			}
			const wantTitle = "排查手机端新建话题标题"
			userInfo := MessageInfo{ID: "msg_u_1", SessionID: info.ID, Role: "user", Time: MessageTime{Created: 1}}
			parts := []MessagePart{{ID: "prt_u_1", SessionID: info.ID, MessageID: "msg_u_1", Type: "text", Text: wantTitle + "\n细节说明"}}
			if err := svc.startTurnProcess(rec, stubBin, "build", "m", "", wantTitle, userInfo, parts, parts, "msg_a_1"); err != nil {
				t.Fatalf("startTurnProcess: %v", err)
			}
			if persisted, ok := NewStore(storeDir).Meta(info.ID); !ok || persisted.Title != wantTitle {
				t.Fatalf("persisted title = %q, want %q", persisted.Title, wantTitle)
			}
			gotUpdate := false
			deadline := time.After(5 * time.Second)
			for idle := false; !idle; {
				select {
				case event := <-ch:
					switch event.Type {
					case "session.updated":
						si, _ := event.Properties["info"].(SessionInfo)
						gotUpdate = gotUpdate || si.Title == wantTitle
					case "session.status":
						st, _ := event.Properties["status"].(SessionStatus)
						idle = st.Type == "idle"
					}
				case <-deadline:
					t.Fatal("CLI turn never reached idle")
				}
			}
			if !gotUpdate {
				t.Fatal("first CLI prompt did not broadcast session.updated with derived title")
			}
		})
	}
}
