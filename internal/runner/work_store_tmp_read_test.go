package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/statusbar"
)

type workStoreTmpFixture struct {
	hoxiHome         string
	wsDir            string
	boundTmpDir      string
	boundGridPNG     string
	boundNestedPNG   string
	sameStoreCatalog string
	sameStoreConfig  string
	sameStoreHoxiCfg string
	otherStoreTmpPNG string
	otherAppTmpPNG   string
	globalCreds      string
	globalAuth       string
	escapeLinkPNG    string
	dirLinkTarget    string
	danglingLinkPNG  string
	secretEnvInTmp   string
	secretCredsInTmp string
	secretKeyInTmp   string
	secretGitInTmp   string
	secretHoxiJSON   string
}

func setupWorkStoreTmpFixture(t *testing.T, appID, boundStoreID, otherStoreID string) workStoreTmpFixture {
	t.Helper()
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)

	wsDir := filepath.Join(hoxiHome, "workspaces", "default", appID, boundStoreID)
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	mustWrite := func(p, content string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	boundHash := workStoreHash(boundStoreID)
	otherHash := workStoreHash(otherStoreID)

	boundStoreRoot := filepath.Join(hoxiHome, "work", "stores", appID, boundHash)
	boundTmpDir := filepath.Join(boundStoreRoot, ".hoxi", "tmp")
	otherStoreTmpDir := filepath.Join(hoxiHome, "work", "stores", appID, otherHash, ".hoxi", "tmp")
	otherAppTmpDir := filepath.Join(hoxiHome, "work", "stores", "shopark", boundHash, ".hoxi", "tmp")

	f := workStoreTmpFixture{
		hoxiHome:         hoxiHome,
		wsDir:            wsDir,
		boundTmpDir:      boundTmpDir,
		boundGridPNG:     mustWrite(filepath.Join(boundTmpDir, "compare-grid-"+boundStoreID, "grid.png"), "PNG"),
		boundNestedPNG:   mustWrite(filepath.Join(boundTmpDir, "nested", "preview.png"), "PNG"),
		sameStoreCatalog: mustWrite(filepath.Join(boundStoreRoot, "catalog-"+boundStoreID+".json"), "{}"),
		sameStoreConfig:  mustWrite(filepath.Join(boundStoreRoot, appID+"-config-"+boundStoreID+".json"), "{}"),
		sameStoreHoxiCfg: mustWrite(filepath.Join(boundStoreRoot, ".hoxi", "config.json"), "{}"),
		otherStoreTmpPNG: mustWrite(filepath.Join(otherStoreTmpDir, "other.png"), "PNG"),
		otherAppTmpPNG:   mustWrite(filepath.Join(otherAppTmpDir, "other-app.png"), "PNG"),
		globalCreds:      mustWrite(filepath.Join(hoxiHome, "work", "credentials.json"), `{"secret":true}`),
		globalAuth:       mustWrite(filepath.Join(hoxiHome, "auth.json"), `{"token":"secret"}`),
		secretEnvInTmp:   mustWrite(filepath.Join(boundTmpDir, ".env"), "SECRET=1"),
		secretCredsInTmp: mustWrite(filepath.Join(boundTmpDir, "credentials.json"), "{}"),
		secretKeyInTmp:   mustWrite(filepath.Join(boundTmpDir, "server.key"), "KEY"),
		secretGitInTmp:   mustWrite(filepath.Join(boundTmpDir, ".git", "config"), "[core]"),
		secretHoxiJSON:   mustWrite(filepath.Join(boundTmpDir, "hoxi.json"), "{}"),
	}

	f.escapeLinkPNG = filepath.Join(boundTmpDir, "escape-link.png")
	if err := os.Symlink(f.sameStoreCatalog, f.escapeLinkPNG); err != nil {
		t.Fatal(err)
	}
	dirLink := filepath.Join(boundTmpDir, "other-store-dir")
	if err := os.Symlink(otherStoreTmpDir, dirLink); err != nil {
		t.Fatal(err)
	}
	f.dirLinkTarget = filepath.Join(dirLink, "other.png")
	f.danglingLinkPNG = filepath.Join(boundTmpDir, "dangling-link.png")
	if err := os.Symlink(filepath.Join(hoxiHome, "work", "nonexistent-secret.json"), f.danglingLinkPNG); err != nil {
		t.Fatal(err)
	}
	return f
}

func newBoundStoreGateFixture(t *testing.T, wsDir string) *gateFixture {
	t.Helper()
	tracker := statusbar.NewTracker()
	svc := NewService(wsDir, nil, tracker, filepath.Join(t.TempDir(), "sessions.json"))
	svc.gate.waitLimit = 20 * time.Second
	// Even in Manual mode, bound store .hoxi/tmp read_file should auto-approve
	// while every unauthorized target still requires explicit approval.
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeManual})
	if err := svc.store.Put(SessionRecord{
		ID:           "ses_work_store_tmp",
		Runtime:      string(RuntimeAntigravity),
		ProjectDir:   wsDir,
		WorktreePath: wsDir,
		ExternalID:   "conv-work-1",
	}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(func() { srv.CloseClientConnections(); svc.CloseAll(); srv.Close() })
	svc.SetHookBaseURL(srv.URL)
	envList, revoke := svc.issueHookEnv("ses_work_store_tmp", "msg_work_1")
	env := map[string]string{}
	for _, kv := range envList {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	return &gateFixture{svc: svc, srv: srv, tracker: tracker, dir: wsDir, env: env, revoke: revoke}
}

func TestBoundWorkStoreTmpReadFileAllowedAndIsolated(t *testing.T) {
	const (
		appID        = "1688"
		boundStoreID = "store-1688-default"
		otherStoreID = "store-1688-other"
	)

	// Verify store hash matches production ~/.hoxi/work/stores/1688/<sha256(storeId)> layout.
	if got := workStoreHash(boundStoreID); got != "1f4b6f70f0a4e904ff98e701ec4059705a480954480b92809a48fe543219562e" {
		t.Fatalf("workStoreHash(%q) = %q, unexpected", boundStoreID, got)
	}

	bindingModes := []struct {
		name string
		bind func(t *testing.T, svc *Service, sid string)
	}{
		{
			name: "autonomy_scope_binding",
			bind: func(t *testing.T, svc *Service, sid string) {
				if err := svc.BindSessionAutonomyScope(sid, AutonomySessionScope{
					AppID:   appID,
					StoreID: boundStoreID,
				}); err != nil {
					t.Fatalf("BindSessionAutonomyScope: %v", err)
				}
			},
		},
		{
			name: "work_local_mcp_binding",
			bind: func(_ *testing.T, svc *Service, sid string) {
				svc.SetSessionMCPResolver(func(sessionID, _ string) map[string]any {
					if sessionID != sid {
						return nil
					}
					return map[string]any{
						"work-local-1688": map[string]any{
							"type":    "remote",
							"url":     "http://127.0.0.1:5400/api/hoxi/work/apps/1688/mcp?sessionID=" + sessionID + "&storeId=" + boundStoreID,
							"enabled": true,
						},
					}
				})
			},
		},
	}

	for _, mode := range bindingModes {
		t.Run(mode.name, func(t *testing.T) {
			fx := setupWorkStoreTmpFixture(t, appID, boundStoreID, otherStoreID)
			gate := newBoundStoreGateFixture(t, fx.wsDir)
			mode.bind(t, gate.svc, "ses_work_store_tmp")
			events, unsub := gate.svc.Subscribe("ses_work_store_tmp")
			defer unsub()

			toolPayload := func(tool string, args map[string]any) []byte {
				raw, _ := json.Marshal(map[string]any{
					"conversationId": "conv-work-1",
					"stepIdx":        2,
					"workspacePaths": []string{fx.wsDir},
					"toolCall": map[string]any{
						"name": tool,
						"args": args,
					},
				})
				return raw
			}

			// 1. Bound store .hoxi/tmp/*.png is auto-approved for read_file and view_file (including file:// URI).
			for _, tc := range []struct {
				tool string
				path string
			}{
				{"read_file", fx.boundGridPNG},
				{"view_file", fx.boundNestedPNG},
				{"read_file", "file://" + fx.boundGridPNG},
			} {
				if d := gate.callHook(t, toolPayload(tc.tool, map[string]any{"Path": tc.path})); d.Decision != "auto_approve" {
					t.Fatalf("%s(%q) = %q (%s), want auto_approve", tc.tool, tc.path, d.Decision, d.Reason)
				}
			}

			// 2. Unauthorized targets and non-read tools MUST remain intercepted (ask/deny, never auto_approve).
			assertIntercepted := func(label, tool string, args map[string]any) {
				t.Helper()
				ch := gate.asyncHook(t, toolPayload(tool, args))
				deadline := time.After(5 * time.Second)
				for {
					select {
					case d := <-ch:
						if d.Decision == "auto_approve" {
							t.Fatalf("%s: expected intercept/deny, got auto_approve", label)
						}
						return
					case evt := <-events:
						if evt.Type != "permission.asked" {
							continue
						}
						id, _ := evt.Properties["id"].(string)
						gate.reply(t, id, "reject", "blocked in test")
						if d := waitDecision(t, ch, label); d.Decision != "deny" {
							t.Fatalf("%s: expected deny after reject, got %q", label, d.Decision)
						}
						return
					case <-deadline:
						t.Fatalf("%s: timed out waiting for hook intercept", label)
					}
				}
			}

			for _, tc := range []struct {
				label string
				tool  string
				args  map[string]any
			}{
				{"other store tmp", "read_file", map[string]any{"Path": fx.otherStoreTmpPNG}},
				{"other app same hash tmp", "read_file", map[string]any{"Path": fx.otherAppTmpPNG}},
				{"same store catalog outside tmp", "read_file", map[string]any{"Path": fx.sameStoreCatalog}},
				{"same store config outside tmp", "read_file", map[string]any{"Path": fx.sameStoreConfig}},
				{"same store .hoxi/config.json", "read_file", map[string]any{"Path": fx.sameStoreHoxiCfg}},
				{"bare .hoxi/tmp dir", "read_file", map[string]any{"Path": fx.boundTmpDir}},
				{"global work credentials", "read_file", map[string]any{"Path": fx.globalCreds}},
				{"global auth.json", "read_file", map[string]any{"Path": fx.globalAuth}},
				{"parent traversal to catalog", "read_file", map[string]any{"Path": fx.boundTmpDir + "/../catalog-" + boundStoreID + ".json"}},
				{"internal dotdot inside tmp", "read_file", map[string]any{"Path": fx.boundTmpDir + "/nested/../nested/preview.png"}},
				{"traversal to other store", "read_file", map[string]any{"Path": fx.boundTmpDir + "/../../../" + workStoreHash(otherStoreID) + "/.hoxi/tmp/other.png"}},
				{"symlink escape file", "read_file", map[string]any{"Path": fx.escapeLinkPNG}},
				{"symlink escape dir", "read_file", map[string]any{"Path": fx.dirLinkTarget}},
				{"dangling symlink", "read_file", map[string]any{"Path": fx.danglingLinkPNG}},
				{".env inside tmp", "read_file", map[string]any{"Path": fx.secretEnvInTmp}},
				{"credentials.json inside tmp", "read_file", map[string]any{"Path": fx.secretCredsInTmp}},
				{"server.key inside tmp", "read_file", map[string]any{"Path": fx.secretKeyInTmp}},
				{".git/config inside tmp", "read_file", map[string]any{"Path": fx.secretGitInTmp}},
				{"hoxi.json inside tmp", "read_file", map[string]any{"Path": fx.secretHoxiJSON}},
				{"secondary key smuggling", "read_file", map[string]any{"Path": fx.boundGridPNG, "filePath": fx.otherStoreTmpPNG}},
				{"write_file to bound tmp", "write_file", map[string]any{"Path": fx.boundGridPNG, "Content": "x"}},
				{"edit_file on bound tmp", "edit_file", map[string]any{"Path": fx.boundGridPNG, "Target": "a", "Replacement": "b"}},
				{"list_dir on bound tmp", "list_dir", map[string]any{"DirectoryPath": fx.boundTmpDir}},
				{"grep_search on bound tmp", "grep_search", map[string]any{"SearchPath": fx.boundTmpDir, "Query": "PNG"}},
			} {
				assertIntercepted(tc.label, tc.tool, tc.args)
			}

			// 3. Native engine permission hook allows read on bound .hoxi/tmp/*.png and blocks others/writes.
			rec, _ := gate.svc.store.Meta("ses_work_store_tmp")
			nativeHook := gate.svc.nativePermissionHook(rec, "msg_native_1")
			readInput, _ := json.Marshal(map[string]any{"filePath": fx.boundGridPNG})
			if err := nativeHook(context.Background(), NativePermissionRequest{
				ToolName: "read",
				Input:    readInput,
				CallID:   "call_n_1",
				IsRead:   true,
			}); err != nil {
				t.Fatalf("native read on bound store tmp failed: %v", err)
			}

			// Verify other store and write fail/block under short context deadline in native hook.
			for _, bad := range []struct {
				label  string
				tool   string
				isRead bool
				path   string
			}{
				{"native other store read", "read", true, fx.otherStoreTmpPNG},
				{"native same store non-tmp read", "read", true, fx.sameStoreCatalog},
				{"native write to bound tmp", "write", false, fx.boundGridPNG},
			} {
				rawIn, _ := json.Marshal(map[string]any{"filePath": bad.path})
				ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
				err := nativeHook(ctx, NativePermissionRequest{
					ToolName: bad.tool,
					Input:    rawIn,
					CallID:   "call_bad_" + bad.label,
					IsRead:   bad.isRead,
				})
				cancel()
				if err == nil {
					t.Fatalf("%s: expected native hook to block/require approval, got nil", bad.label)
				}
			}

			// 4. OpenCode helper allows strictly scoped read / read_file and rejects broadened always/other store/write.
			if !gate.svc.isOpenCodeReadAllowedInBoundWorkStoreTmp("ses_work_store_tmp", map[string]any{
				"permission": "read",
				"patterns":   []string{fx.boundGridPNG},
				"metadata":   map[string]any{"filepath": fx.boundGridPNG},
			}) {
				t.Fatal("expected OpenCode read permission for bound store tmp to be allowed")
			}
			for _, badItem := range []map[string]any{
				{"permission": "read", "patterns": []string{fx.otherStoreTmpPNG}},
				{"permission": "read", "patterns": []string{fx.sameStoreCatalog}},
				{"permission": "read", "patterns": []string{fx.boundGridPNG}, "always": []string{filepath.Join(fx.hoxiHome, "work", "stores", "*")}},
				{"permission": "edit", "patterns": []string{fx.boundGridPNG}},
				{"permission": "external_directory", "patterns": []string{fx.boundGridPNG}}, // missing verified read tool
				{"permission": "external_directory", "patterns": []string{fx.boundGridPNG}, "metadata": map[string]any{"tool": "read_file", "command": "cat x"}},
			} {
				if gate.svc.isOpenCodeReadAllowedInBoundWorkStoreTmp("ses_work_store_tmp", badItem) {
					t.Fatalf("expected OpenCode item to be rejected: %+v", badItem)
				}
			}
		})
	}
}

func TestBoundWorkStoreTmpReadFailClosedWhenUnboundAmbiguousOrSymlinked(t *testing.T) {
	const (
		appID        = "1688"
		boundStoreID = "store-1688-default"
		otherStoreID = "store-1688-other"
	)

	t.Run("unbound_session_and_explicit_unbound_store", func(t *testing.T) {
		fx := setupWorkStoreTmpFixture(t, appID, boundStoreID, otherStoreID)
		svc := NewService(fx.wsDir, nil, statusbar.NewTracker(), filepath.Join(t.TempDir(), "sessions.json"))
		t.Cleanup(svc.CloseAll)
		rec := SessionRecord{ID: "ses_unbound", Runtime: string(RuntimeAntigravity), ProjectDir: fx.wsDir, WorktreePath: fx.wsDir}
		_ = svc.store.Put(rec)

		if svc.isReadToolAllowedInBoundWorkStoreTmp(rec, fx.wsDir, []string{fx.wsDir}, "read_file", map[string]any{"Path": fx.boundGridPNG}) {
			t.Fatal("unbound session must not read work store tmp")
		}

		// Explicitly storeId=unbound must NOT default to "default" store.
		defaultTmpPNG := filepath.Join(fx.hoxiHome, "work", "stores", appID, workStoreHash("default"), ".hoxi", "tmp", "a.png")
		if err := os.MkdirAll(filepath.Dir(defaultTmpPNG), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(defaultTmpPNG, []byte("PNG"), 0o600); err != nil {
			t.Fatal(err)
		}
		svc.SetSessionMCPResolver(func(sessionID, _ string) map[string]any {
			return map[string]any{
				"work-local-1688": map[string]any{
					"type":    "remote",
					"url":     "http://127.0.0.1:5400/api/hoxi/work/apps/1688/mcp?sessionID=" + sessionID + "&storeId=unbound",
					"enabled": true,
				},
			}
		})
		if svc.isReadToolAllowedInBoundWorkStoreTmp(rec, fx.wsDir, []string{fx.wsDir}, "read_file", map[string]any{"Path": defaultTmpPNG}) {
			t.Fatal("storeId=unbound must not grant access to default store tmp")
		}
	})

	t.Run("ambiguous_multi_app_and_mismatched_session_mcp", func(t *testing.T) {
		fx := setupWorkStoreTmpFixture(t, appID, boundStoreID, otherStoreID)
		svc := NewService(fx.wsDir, nil, statusbar.NewTracker(), filepath.Join(t.TempDir(), "sessions.json"))
		t.Cleanup(svc.CloseAll)
		rec := SessionRecord{ID: "ses_multi", Runtime: string(RuntimeAntigravity), ProjectDir: fx.wsDir, WorktreePath: fx.wsDir}
		_ = svc.store.Put(rec)

		// Two work-local-* servers mounted -> ambiguous -> fail closed.
		svc.SetSessionMCPResolver(func(sessionID, _ string) map[string]any {
			return map[string]any{
				"work-local-1688": map[string]any{
					"type": "remote", "enabled": true,
					"url": "http://127.0.0.1:5400/api/hoxi/work/apps/1688/mcp?sessionID=" + sessionID + "&storeId=" + boundStoreID,
				},
				"work-local-shopark": map[string]any{
					"type": "remote", "enabled": true,
					"url": "http://127.0.0.1:5400/api/hoxi/work/apps/shopark/mcp?sessionID=" + sessionID + "&storeId=default",
				},
			}
		})
		if svc.isReadToolAllowedInBoundWorkStoreTmp(rec, fx.wsDir, []string{fx.wsDir}, "read_file", map[string]any{"Path": fx.boundGridPNG}) {
			t.Fatal("ambiguous multi-app session must fail closed")
		}

		// URL sessionID belongs to another session -> fail closed.
		svc.SetSessionMCPResolver(func(_, _ string) map[string]any {
			return map[string]any{
				"work-local-1688": map[string]any{
					"type": "remote", "enabled": true,
					"url": "http://127.0.0.1:5400/api/hoxi/work/apps/1688/mcp?sessionID=ses_other&storeId=" + boundStoreID,
				},
			}
		})
		if svc.isReadToolAllowedInBoundWorkStoreTmp(rec, fx.wsDir, []string{fx.wsDir}, "read_file", map[string]any{"Path": fx.boundGridPNG}) {
			t.Fatal("mismatched MCP sessionID must fail closed")
		}
	})

	t.Run("symlinked_tmp_directory_fails_closed", func(t *testing.T) {
		fx := setupWorkStoreTmpFixture(t, appID, boundStoreID, otherStoreID)
		svc := NewService(fx.wsDir, nil, statusbar.NewTracker(), filepath.Join(t.TempDir(), "sessions.json"))
		t.Cleanup(svc.CloseAll)
		rec := SessionRecord{ID: "ses_sym", Runtime: string(RuntimeAntigravity), ProjectDir: fx.wsDir, WorktreePath: fx.wsDir}
		_ = svc.store.Put(rec)
		if err := svc.BindSessionAutonomyScope(rec.ID, AutonomySessionScope{AppID: appID, StoreID: boundStoreID}); err != nil {
			t.Fatal(err)
		}
		// Replace .hoxi/tmp with a symlink pointing outside.
		if err := os.RemoveAll(fx.boundTmpDir); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "leak.png"), []byte("PNG"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, fx.boundTmpDir); err != nil {
			t.Fatal(err)
		}
		if svc.isReadToolAllowedInBoundWorkStoreTmp(rec, fx.wsDir, []string{fx.wsDir}, "read_file", map[string]any{"Path": filepath.Join(fx.boundTmpDir, "leak.png")}) {
			t.Fatal("symlinked .hoxi/tmp root must fail closed")
		}
	})

	t.Run("claude_and_gemini_hooks_honor_bound_store_tmp_readonly", func(t *testing.T) {
		fx := setupWorkStoreTmpFixture(t, appID, boundStoreID, otherStoreID)
		svc := NewService(fx.wsDir, nil, statusbar.NewTracker(), filepath.Join(t.TempDir(), "sessions.json"))
		t.Cleanup(svc.CloseAll)
		setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeManual})
		rec := SessionRecord{ID: "ses_cli_hooks", Runtime: string(RuntimeClaudeCode), ProjectDir: fx.wsDir, WorktreePath: fx.wsDir}
		_ = svc.store.Put(rec)
		if err := svc.BindSessionAutonomyScope(rec.ID, AutonomySessionScope{AppID: appID, StoreID: boundStoreID}); err != nil {
			t.Fatal(err)
		}

		// Claude Read on bound store tmp -> allowed (empty decision = pass through cleanly).
		rawAllowed, _ := json.Marshal(map[string]any{"file_path": fx.boundGridPNG})
		rawOtherStore, _ := json.Marshal(map[string]any{"file_path": fx.otherStoreTmpPNG})
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		cred := hookCredential{runtime: string(RuntimeClaudeCode), sessionID: rec.ID, messageID: "msg_c_1"}
		dec, reason := svc.decideClaudeHookCall(req, cred, claudeHookPayload{
			ToolName: "Read",
			rawInput: rawAllowed,
			Cwd:      fx.wsDir,
		})
		if dec != "" || reason != "" {
			t.Fatalf("Claude Read bound store tmp: dec=%q reason=%q, want allow passthrough", dec, reason)
		}
		ctxC, cancelC := context.WithTimeout(context.Background(), 120*time.Millisecond)
		decBad, _ := svc.decideClaudeHookCall(req.WithContext(ctxC), cred, claudeHookPayload{
			ToolName: "Read",
			rawInput: rawOtherStore,
			Cwd:      fx.wsDir,
		})
		cancelC()
		if decBad != "deny" {
			t.Fatalf("Claude Read other store tmp: dec=%q, want deny", decBad)
		}

		// Gemini read_file on bound store tmp -> allowed; other store -> denied.
		credGem := hookCredential{runtime: string(RuntimeGeminiCLI), sessionID: rec.ID, messageID: "msg_g_1"}
		gDec, gReason := svc.decideGeminiHookCall(req, credGem, geminiHookPayload{
			ToolName:  "read_file",
			ToolInput: rawAllowed,
			Cwd:       fx.wsDir,
		})
		if gDec != "allow" || gReason != "" {
			t.Fatalf("Gemini read_file bound store tmp: dec=%q reason=%q, want allow", gDec, gReason)
		}
		ctxG, cancelG := context.WithTimeout(context.Background(), 120*time.Millisecond)
		gDecBad, _ := svc.decideGeminiHookCall(req.WithContext(ctxG), credGem, geminiHookPayload{
			ToolName:  "read_file",
			ToolInput: rawOtherStore,
			Cwd:       fx.wsDir,
		})
		cancelG()
		if gDecBad != "deny" {
			t.Fatalf("Gemini read_file other store tmp: dec=%q, want deny", gDecBad)
		}
	})
}
