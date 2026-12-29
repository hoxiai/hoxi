package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTunnelRouteAllowlist(t *testing.T) {
	get, post := http.MethodGet, http.MethodPost
	type route struct{ method, path string }
	allowed := []route{
		{get, "/healthz"}, {get, "/api/hoxi/bootstrap"}, {get, "/api/hoxi/system-info"},
		{get, "/api/hoxi/provider/models"}, {get, "/api/hoxi/runner/claude-code/models"},
		{get, "/api/hoxi/runner/antigravity/models"}, {get, "/api/hoxi/runner/gemini-cli/models"},
		{get, "/api/hoxi/runner/qoder/models"},
		{get, "/api/hoxi/runner/codebuddy/models"},
		{get, "/api/hoxi/runner/codex/models"},
		{get, "/api/hoxi/sessions"}, {post, "/api/hoxi/sessions"}, {get, "/api/hoxi/sessions/status"},
		{get, "/api/hoxi/sessions/ses_1"}, {http.MethodPatch, "/api/hoxi/sessions/ses_1"}, {get, "/api/hoxi/sessions/ses_1/message"},
		{get, "/api/hoxi/sessions/ses_1/diff"},
		{post, "/api/hoxi/sessions/ses_1/prompt"}, {post, "/api/hoxi/sessions/ses_1/prompt_async"},
		{post, "/api/hoxi/sessions/ses_1/runtime"},
		{post, "/api/hoxi/sessions/ses_1/abort"}, {post, "/api/hoxi/sessions/ses_1/stop-tool"},
		{post, "/api/hoxi/sessions/ses_1/recall-steer"},
		{post, "/api/hoxi/sessions/ses_1/revert"}, {post, "/api/hoxi/sessions/ses_1/unrevert"},
		{post, "/api/hoxi/sessions/ses_1/fork"},
		{get, "/api/hoxi/event"}, {get, "/api/hoxi/requests/req_1"}, {get, "/api/hoxi/permission"}, {post, "/api/hoxi/permission/per_1/reply"},
		{get, "/api/hoxi/question"}, {post, "/api/hoxi/question/que_1/reply"}, {post, "/api/hoxi/question/que_1/reject"},
		{get, "/api/hoxi/worktree/status"}, {get, "/api/hoxi/worktree/diff"}, {get, "/api/hoxi/worktree/branches"},
		{get, "/api/hoxi/worktree/verify-status"}, {post, "/api/hoxi/worktree/commit"}, {post, "/api/hoxi/worktree/apply"},
		{post, "/api/hoxi/attachments"}, {get, "/api/hoxi/attachments/att_1"}, {get, "/api/hoxi/attachments/att_1/content"},
		{get, "/api/hoxi/skills/list"}, {get, "/api/hoxi/skills/marketplace"}, {get, "/api/hoxi/workspaces"},
		{get, "/api/hoxi/work/apps-summary"},
		{get, "/api/hoxi/work/apps-overview"},
		{get, "/api/hoxi/work/app-sessions/demo"},
		{post, "/api/hoxi/work/app-sessions/demo"},
		{get, "/file/content"}, {get, "/api/file/content"}, {get, "/api/hoxi/file/content"},
		{get, "/api/hoxi/file/list"}, {get, "/api/hoxi/file/search"},
		{post, "/api/hoxi/file/upload"},
	}
	for _, r := range allowed {
		if !tunnelRouteAllowed(r.method, r.path) {
			t.Errorf("%s %s should be reachable over the tunnel", r.method, r.path)
		}
	}
	denied := []route{
		{get, "/api/hoxi/cap/v1/discovery"}, {post, "/api/hoxi/cap/v1/auth/token"},
		{post, "/api/hoxi/mcp"}, {get, "/api/hoxi/app-grants"}, {post, "/api/hoxi/app-grants/approvals/apr_1/decision"},
		{get, "/api/hoxi/computer/apps"}, {get, "/api/hoxi/computer/badges"}, {get, "/api/hoxi/computer/badges/watch"}, {get, "/api/hoxi/computer/active"}, {get, "/api/hoxi/computer/permissions"}, {get, "/api/hoxi/computer/state"}, {post, "/api/hoxi/computer/action"}, {post, "/api/hoxi/computer/mcp"}, {get, "/api/hoxi/computer/mcp"}, {post, "/api/hoxi/computer/grant"}, {post, "/api/hoxi/computer/revoke"}, {post, "/api/hoxi/computer/pause"}, {post, "/api/hoxi/computer/stop"}, {post, "/api/hoxi/computer/background-only"}, {get, "/api/hoxi/computer/grounding"}, {http.MethodPut, "/api/hoxi/computer/grounding"}, {get, "/api/hoxi/computer/virtual-desktop"}, {post, "/api/hoxi/computer/virtual-desktop"},
		{get, "/api/hoxi/browser/extension"}, {post, "/api/hoxi/browser/action"}, {get, "/api/hoxi/browser/stream"},
		{post, "/api/hoxi/browser/mcp"}, {get, "/api/hoxi/browser/mcp"},
		{get, "/api/hoxi/browser/workflows"}, {post, "/api/hoxi/browser/workflows"}, {get, "/api/hoxi/browser/diagnostics"}, {post, "/api/hoxi/browser/diagnostics"},
		{get, "/api/hoxi/browser/metrics"}, {post, "/api/hoxi/browser/metrics"},
		{post, "/api/hoxi/browser/upload"}, {post, "/api/hoxi/browser/download-save"}, {post, "/api/hoxi/browser/download-open"},
		{post, "/api/hoxi/browser/download-reveal"}, {post, "/api/hoxi/browser/download-cancel"},
		{get, "/"}, {get, "/api/hoxi/tunnel/status"}, {post, "/api/hoxi/tunnel/pair"}, {post, "/api/hoxi/tunnel/disable"},
		{post, "/api/hoxi/tunnel/pair/request"}, {post, "/api/hoxi/tunnel/pair/cancel"}, {get, "/api/hoxi/tunnel/pair/request/req_1"},
		// The LAN pairing token must never be readable from a paired GoPanel.
		{get, "/api/hoxi/pairing/qr"}, {post, "/api/hoxi/pairing/qr"}, {post, "/api/hoxi/pairing/rotate"},
		// The Cloudflare connector token and control must stay desktop-only.
		{get, "/api/hoxi/cloudflared/status"}, {post, "/api/hoxi/cloudflared/enable"}, {post, "/api/hoxi/cloudflared/disable"},
		{get, "/api/hoxi/auth"}, {post, "/api/hoxi/auth/cancel"}, {get, "/api/hoxi/models-config"},
		{get, "/api/hoxi/auth/status"}, {post, "/api/hoxi/auth/exchange"}, {post, "/api/hoxi/auth/mcp-token"},
		{get, "/api/hoxi/provider/official/models"}, {post, "/api/hoxi/provider/official/connect"},
		{post, "/api/hoxi/tools/discover"}, {post, "/api/hoxi/tools/inspect"}, {post, "/api/hoxi/tools/run"},
		{get, "/api/hoxi/dataprofiles"}, {post, "/api/hoxi/dataprofiles"}, {http.MethodDelete, "/api/hoxi/dataprofiles/p1"}, {get, "/api/hoxi/dataprofiles/ssh-hosts"},
		{get, "/api/hoxi/mcp-auth/status"}, {post, "/api/hoxi/mcp-auth/discover"}, {post, "/api/hoxi/mcp-auth/start"}, {get, "/api/hoxi/mcp-auth/poll"}, {post, "/api/hoxi/mcp-auth/token"}, {http.MethodDelete, "/api/hoxi/mcp-auth/token"},
		// Operations collaboration management and portal planes stay off the GoPanel tunnel.
		{get, "/api/hoxi/ops/links"}, {post, "/api/hoxi/ops/links"}, {get, "/api/hoxi/ops/items"},
		{post, "/api/hoxi/ops/items/handoff"}, {get, "/api/hoxi/ops/portal/info"}, {post, "/api/hoxi/ops/portal/app-service"},
		// Scheduled tasks control plane stays desktop/local-host only.
		{get, "/api/hoxi/schedules"}, {post, "/api/hoxi/schedules"}, {get, "/api/hoxi/schedules/sch_1"},
		// Cross-workspace delegations and orchestration plans stay desktop-only.
		{get, "/api/hoxi/delegations"}, {post, "/api/hoxi/delegations"}, {get, "/api/hoxi/delegations/del_1"},
		{http.MethodDelete, "/api/hoxi/delegations/del_1"}, {post, "/api/hoxi/delegations/del_1/mark-sent-back"},
		{get, "/api/hoxi/orchestration/plans"}, {post, "/api/hoxi/orchestration/plans"},
		{post, "/api/hoxi/orchestration/plans/plan_1/tasks"},
		{http.MethodPatch, "/api/hoxi/schedules/sch_1"}, {http.MethodDelete, "/api/hoxi/schedules/sch_1"},
		{post, "/api/hoxi/schedules/sch_1/run"}, {post, "/api/hoxi/schedules/sch_1/stop"},
		{post, "/api/hoxi/schedules/sch_1/ack"}, {get, "/api/hoxi/schedules/sch_1/runs"},
		{post, "/api/hoxi/schedules/preview-cron"},
		{post, "/api/hoxi/schedules/declarative"}, {post, "/api/hoxi/schedules/events"},
		// Scoped autonomy policy leases, kill switch, audit, durable workflows, browser handoff, and media MCP stay desktop-only.
		{get, "/api/hoxi/permission/autonomy/leases"}, {post, "/api/hoxi/permission/autonomy/leases"},
		{http.MethodDelete, "/api/hoxi/permission/autonomy/leases/lease_1"},
		{get, "/api/hoxi/permission/autonomy/kill-switch"}, {post, "/api/hoxi/permission/autonomy/kill-switch"},
		{get, "/api/hoxi/permission/autonomy/audit"},
		{get, "/api/hoxi/permission/autonomy/session-scope"}, {post, "/api/hoxi/permission/autonomy/session-scope"},
		{get, "/api/hoxi/workflows/runs"}, {post, "/api/hoxi/workflows/runs"},
		{get, "/api/hoxi/workflows/runs/wfr_1"}, {post, "/api/hoxi/workflows/runs/wfr_1/resume"}, {post, "/api/hoxi/workflows/runs/wfr_1/cancel"},
		{get, "/api/hoxi/workflows/locks"},
		{get, "/api/hoxi/browser/handoff"}, {get, "/api/hoxi/browser/handoff/bhf_1"},
		{post, "/api/hoxi/browser/handoff/bhf_1/resume"}, {post, "/api/hoxi/browser/handoff/bhf_1/cancel"},
		{post, "/api/hoxi/media/mcp"}, {get, "/api/hoxi/media/mcp"},
		{get, "/api/hoxi/provider/keys"}, {post, "/api/hoxi/provider/fetch-models"}, {post, "/api/hoxi/provider/test-model"},
		{get, "/api/hoxi/provider/auto-pools"}, {get, "/api/hoxi/provider/orchestrator"}, {http.MethodPut, "/api/hoxi/provider/orchestrator"}, {http.MethodPatch, "/api/hoxi/provider/orchestrator"}, {get, "/api/hoxi/provider/models/x"}, {get, "/provider"}, {get, "/global/config"},
		{get, "/api/hoxi/provider/catalog"}, {get, "/api/hoxi/provider/auth-methods"}, {post, "/api/hoxi/provider/oauth/openrouter/authorize"},
		{http.MethodPut, "/api/hoxi/provider/credentials/openai"}, {http.MethodDelete, "/api/hoxi/provider/credentials/openai"},
		{post, "/api/hoxi/provider/disconnect"}, {post, "/api/hoxi/local-cli/disconnect"},
		{get, "/api/hoxi/local-cli/quota"},
		{get, "/api/hoxi/provider/config"}, {http.MethodPatch, "/api/hoxi/provider/config"}, {post, "/api/hoxi/provider/dispose"},
		{get, "/api/hoxi/pty"}, {post, "/api/hoxi/pty"}, {get, "/api/hoxi/pty/1/connect"},
		{get, "/api/hoxi/agents"}, {get, "/api/hoxi/commands"}, {get, "/api/hoxi/lsp"}, {get, "/api/hoxi/recall/search"},
		{get, "/api/hoxi/browser"}, {get, "/api/hoxi/clipboard/images"}, {post, "/api/hoxi/clipboard/image"}, {get, "/api/hoxi/clipboard/image"}, {post, "/api/hoxi/clipboard/files"}, {get, "/api/hoxi/clipboard/files"}, {get, "/api/hoxi/sessionsx"},
		{get, "/api/hoxi/sessions/../tunnel/pair"}, {get, "/session"}, {get, "/pty/1/connect"}, {get, "/config"}, {get, "/auth/openai"},
		{post, "/api/hoxi/desktop/notify"}, {post, "/api/hoxi/desktop/focus"}, {get, "/api/hoxi/dev-pulse"},
		{post, "/api/hoxi/desktop/window/close"}, {get, "/api/hoxi/desktop/window/close"},
		{get, "/api/hoxi/dialog/open-directory"}, {post, "/api/hoxi/dialog/open-directory"},
		{get, "/api/hoxi/dialog/open-file"}, {post, "/api/hoxi/dialog/open-file"},
		{get, "/api/hoxi/desktop/notify/permission"}, {post, "/api/hoxi/desktop/notify/permission"},
		{get, "/api/hoxi/dev-pulse/history"}, {get, "/api/hoxi/request-log"}, {get, "/api/hoxi/request-log/content"}, {get, "/api/hoxi/request-log"}, {get, "/api/hoxi/request-log"}, {get, "/api/hoxi/request-log"}, {get, "/api/hoxi/request-log"}, {get, "/api/hoxi/request-log"},
		// The local OpenAI-compatible relay plane mints and consumes provider
		// credentials, so neither its data routes nor its key admin route may
		// ever be reachable from a paired GoPanel.
		{get, "/v1/models"}, {post, "/v1/chat/completions"}, {get, "/api/hoxi/provider/relay/keys"},
		{post, "/api/hoxi/provider/relay/keys"}, {http.MethodDelete, "/api/hoxi/provider/relay/keys"},
		// Raw OpenCode passthrough and command-running local helpers.
		{get, "/file"}, {post, "/file"}, {get, "/api/file"}, {post, "/api/hoxi/file/open"}, {post, "/api/hoxi/file/validate"},
		// Worktree routes that execute commands, write config, push, check out or delete.
		{post, "/api/hoxi/worktree/verify-run"}, {post, "/api/hoxi/worktree/verify-config"}, {post, "/api/hoxi/worktree/verify-stop"},
		{post, "/api/hoxi/worktree/review"}, {get, "/api/hoxi/worktree/review"},
		{post, "/api/hoxi/worktree/push"}, {post, "/api/hoxi/worktree/checkout"}, {post, "/api/hoxi/worktree/prune-sandboxes"},
		{post, "/api/hoxi/worktree/setup-retry"}, {post, "/api/hoxi/worktree/create"}, {post, "/api/hoxi/worktree/sync"},
		{post, "/api/hoxi/worktree/revert-file"}, {post, "/api/hoxi/worktree/rename-branch"},
		{http.MethodDelete, "/api/hoxi/worktree/ses_1"}, {get, "/api/hoxi/worktree/unknown"},
		// Runner hooks and legacy runner planes.
		{post, "/api/hoxi/runner/antigravity/hook"}, {get, "/api/hoxi/runner/antigravity/hook"},
		{post, "/api/hoxi/runner/hook/pretool"}, {post, "/api/hoxi/runner/hook/claude-pretool"},
		{post, "/api/hoxi/runner/hook/gemini-pretool"},
		{get, "/api/hoxi/runner/sessions"}, {post, "/api/hoxi/runner/sessions/ses_1/prompt"},
		{get, "/api/hoxi/runner/permission"}, {post, "/api/hoxi/runner/permission/per_1/reply"}, {get, "/api/hoxi/runner/event"},
		{get, "/api/hoxi/runner/unknown/models"},
		// Workspaces are read-only remotely.
		{post, "/api/hoxi/workspaces"}, {post, "/api/hoxi/workspaces/archive"}, {http.MethodPut, "/api/hoxi/workspaces/ws_1"},
		{http.MethodDelete, "/api/hoxi/workspaces"}, {get, "/api/hoxi/workspaces/ws_1"}, {get, "/api/hoxi/projects/resolve"},
		// Unknown sub-routes under allowed domains default to deny.
		{post, "/api/hoxi/sessions/ses_1/summarize"},
		{get, "/api/hoxi/sessions/ses_1/recall-steer"}, {post, "/api/hoxi/sessions/ses_1/recall-steer/extra"},
		{get, "/api/hoxi/sessions/ses_1/event"}, {get, "/api/hoxi/sessions/ses_1/message/extra"},
		{get, "/api/hoxi/sessions/ses_1/unknown"}, {get, "/api/hoxi/skills/detail"}, {get, "/api/hoxi/attachments/a/b/c"},
		// Installing a skill writes ~/.hoxi and changes agent capability.
		{post, "/api/hoxi/skills/marketplace/install"}, {post, "/api/hoxi/skills/marketplace"},
		{get, "/api/hoxi/permission/per_1"}, {get, "/api/hoxi/permission/audit"}, {http.MethodDelete, "/api/hoxi/permission/audit"},
		{get, "/api/hoxi/permission/grants"}, {http.MethodDelete, "/api/hoxi/permission/grants"},
		{get, "/api/hoxi/permission/project-grants"}, {post, "/api/hoxi/permission/project-grants"}, {http.MethodDelete, "/api/hoxi/permission/project-grants"},
		{get, "/api/hoxi/permission/policy"}, {http.MethodPut, "/api/hoxi/permission/policy"},
		{get, "/api/hoxi/permission/deferred"}, {post, "/api/hoxi/permission/deferred"},
		{get, "/question"}, {post, "/question/que_1/reply"}, {post, "/question/que_1/reject"},
		{get, "/api/hoxi/question/que_1"}, {get, "/api/hoxi/question/que_1/reply"}, {post, "/api/hoxi/question"},
		{post, "/api/hoxi/question/que_1/unknown"},
		// Commit attribution is a desktop preference, never remotely toggled.
		{get, "/api/hoxi/git/attribution"}, {http.MethodPut, "/api/hoxi/git/attribution"},
		// Optional desktop extension profiles, proxy probes, and calculation endpoints stay desktop-only.
		{get, "/api/hoxi/work/apps"}, {http.MethodPut, "/api/hoxi/work/apps"}, {post, "/api/hoxi/work/apps"},
		{post, workAppRegistryPath}, {http.MethodHead, workAppRegistryPath}, {http.MethodPut, workAppRegistryPath}, {http.MethodDelete, workAppRegistryPath},
		{get, workAppRegistryPath + "/"}, {get, workAppRegistryPath + "/demo"}, {get, "/api/hoxi/work/packages"},
		{post, workAppOverviewPath}, {http.MethodHead, workAppOverviewPath}, {http.MethodPut, workAppOverviewPath}, {http.MethodDelete, workAppOverviewPath},
		{get, workAppOverviewPath + "/"}, {get, workAppOverviewPath + "/demo"},
		{http.MethodPut, "/api/hoxi/work/app-sessions/demo"}, {http.MethodDelete, "/api/hoxi/work/app-sessions/demo"},
		{get, "/api/hoxi/work/app-sessions/"}, {post, "/api/hoxi/work/app-sessions/"},
		{get, "/api/hoxi/work/app-sessions/demo/extra"}, {post, "/api/hoxi/work/app-sessions/demo/extra"},
		{get, "/api/hoxi/work/apps/demo/service/info"}, {post, "/api/hoxi/work/packages/install"},
		{get, "/api/hoxi/work/stores"}, {post, "/api/hoxi/work/proxy-check"},
		{post, "/api/hoxi/work/store-browser"}, {post, "/api/hoxi/work/store-browser-metadata"},
		{post, "/api/hoxi/work/ext/calc"}, {post, "/api/hoxi/work/ext/audit"},
		{get, "/api/hoxi/sessions//message"}, {get, "/api/hoxi/sessions/"},
		// Methods are part of the allow-list.
		{http.MethodPatch, "/api/hoxi/sessions"}, {http.MethodPatch, "/api/hoxi/sessions/"},
		{http.MethodPatch, "/api/hoxi/sessions/ses_1/message"}, {http.MethodPut, "/api/hoxi/sessions/ses_1"},
		{http.MethodDelete, "/api/hoxi/sessions/ses_1"},
		{post, "/api/hoxi/sessions/ses_1/message"}, {get, "/api/hoxi/permission/per_1/reply"},
		{post, "/api/hoxi/event"}, {post, "/file/content"}, {post, "/api/hoxi/file/list"},
		{get, "/api/hoxi/file/upload"}, {http.MethodPut, "/api/hoxi/file/upload"}, {http.MethodDelete, "/api/hoxi/file/upload"},
		{post, "/api/hoxi/file/upload/extra"}, {post, "/file/upload"}, {post, "/api/file/upload"},
		{get, "/api/hoxi/file/assets"}, {post, "/api/hoxi/file/assets"}, {post, "/api/hoxi/file/stage"},
		{post, "/api/hoxi/file/inspect-dropped"}, {get, "/api/hoxi/file/inspect-dropped"},
		{http.MethodOptions, "/api/hoxi/sessions"}, {http.MethodHead, "/healthz"}, {get, "/api/hoxi/worktree/commit"},
		{post, "/api/hoxi/requests/req_1"}, {get, "/api/hoxi/requests/req_1/extra"}, {get, "/api/hoxi/requests/"},
	}
	for _, r := range denied {
		if tunnelRouteAllowed(r.method, r.path) {
			t.Errorf("%s %s must stay desktop-only", r.method, r.path)
		}
	}
}

func TestTunnelRejectsEncodedPathsAndBareFileContent(t *testing.T) {
	g := New(0, "test", t.TempDir(), nil, nil)
	g.SetGatewayToken("loopback-secret")
	for _, target := range []string{
		"/api/hoxi/sessions/ses_1%2F..%2F..%2Ftunnel%2Fpair",
		"/api/hoxi/permission/per%2F1/reply",
		workAppRegistryPath + "?include=manifest",
		workAppOverviewPath + "?include=manifest",
		workPackageSessionsPrefix + "demo?include=stores",
		"/file/content",
		"/api/file/content?directory=/tmp",
		"/api/hoxi/file/content?path=",
		"/file?path=.",
	} {
		rec := httptest.NewRecorder()
		g.serveTunnelRequest(rec, localRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusForbidden {
			t.Errorf("GET %s over tunnel = %d, want 403", target, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	g.serveTunnelRequest(rec, localRequest(http.MethodPost, "/file/content?path=a.go", strings.NewReader("{}")))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST /file/content over tunnel = %d, want 403", rec.Code)
	}
}

func TestTunnelCommitRejectsPush(t *testing.T) {
	for body, want := range map[string]bool{
		`{"sessionID":"ses_1","message":"m","push":false}`: true,
		`{"sessionID":"ses_1","message":"m"}`:              true,
		`{"sessionID":"ses_1","message":"m","push":true}`:  false,
		`{"push":tru`: false,
	} {
		r := localRequest(http.MethodPost, "/api/hoxi/worktree/commit", strings.NewReader(body))
		if got := tunnelBodyAllowed(r); got != want {
			t.Errorf("commit body %s allowed = %v, want %v", body, got, want)
		}
		if want {
			restored, _ := io.ReadAll(r.Body)
			if string(restored) != body {
				t.Errorf("commit body not restored: %q", restored)
			}
		}
	}
	g := New(0, "test", t.TempDir(), nil, nil)
	rec := httptest.NewRecorder()
	g.serveTunnelRequest(rec, localRequest(http.MethodPost, "/api/hoxi/worktree/commit", strings.NewReader(`{"push":true}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("commit+push over tunnel = %d, want 403", rec.Code)
	}
}

func TestTunnelPermissionReplyRejectsAlways(t *testing.T) {
	for body, want := range map[string]bool{
		`{"reply":"once"}`:                      true,
		`{"reply":"reject","message":"reason"}`: true,
		`{"reply":"always"}`:                    false,
		`{"reply":"once","grantClass":true}`:    false,
		`{}`:                                    false,
		`{"reply":"once`:                        false,
	} {
		r := localRequest(http.MethodPost, "/api/hoxi/permission/per_rnr_1/reply", strings.NewReader(body))
		if got := tunnelBodyAllowed(r); got != want {
			t.Errorf("permission reply body %s allowed = %v, want %v", body, got, want)
		}
		if want {
			restored, _ := io.ReadAll(r.Body)
			if string(restored) != body {
				t.Errorf("permission reply body not restored: %q", restored)
			}
		}
	}
	g := New(0, "test", t.TempDir(), nil, nil)
	rec := httptest.NewRecorder()
	g.serveTunnelRequest(rec, localRequest(http.MethodPost, "/api/hoxi/permission/per_rnr_1/reply", strings.NewReader(`{"reply":"always"}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("permission reply=always over tunnel = %d, want 403", rec.Code)
	}
}

func TestTunnelRequestsAreFilteredAndNeverReceiveGatewayToken(t *testing.T) {
	g := New(0, "test", t.TempDir(), nil, nil)
	g.SetGatewayToken("loopback-secret")

	rec := httptest.NewRecorder()
	g.serveTunnelRequest(rec, localRequest(http.MethodGet, "/api/hoxi/tunnel/status", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("tunnel management over tunnel = %d, want 403", rec.Code)
	}

	rec = httptest.NewRecorder()
	g.serveTunnelRequest(rec, localRequest(http.MethodGet, "/api/hoxi/bootstrap", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("bootstrap over tunnel = %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["gatewayToken"]; ok || rec.Header().Get("Set-Cookie") != "" {
		t.Fatal("bootstrap must not expose the loopback gateway token over the tunnel")
	}

	rec = httptest.NewRecorder()
	g.ServeHTTP(rec, localRequest(http.MethodGet, "/api/hoxi/bootstrap", nil))
	if !json.Valid(rec.Body.Bytes()) || rec.Header().Get("Set-Cookie") == "" {
		t.Fatal("local bootstrap should still issue the gateway token")
	}
}

func TestTunnelModelListIsSanitized(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".hoxi"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `{"provider":{"custom":{"name":"Custom","options":{"apiKey":"sk-tunnel-secret","baseURL":"https://secret.example/v1"},"models":{"m1":{"name":"Model One"}}}}}`
	if err := os.WriteFile(filepath.Join(root, ".hoxi", "models.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	g := New(0, "test", root, nil, nil)

	rec := httptest.NewRecorder()
	g.serveTunnelRequest(rec, localRequest(http.MethodGet, "/api/hoxi/models-config", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("models-config over tunnel = %d, want 403", rec.Code)
	}

	rec = httptest.NewRecorder()
	g.serveTunnelRequest(rec, localRequest(http.MethodGet, "/api/hoxi/provider/models", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("provider/models over tunnel = %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, secret := range []string{"sk-tunnel-secret", "secret.example", "apiKey", "baseURL", "options"} {
		if strings.Contains(body, secret) {
			t.Fatalf("tunnel model list leaked %q: %s", secret, body)
		}
	}
	if !strings.Contains(body, `"id":"m1"`) || !strings.Contains(body, `"name":"Model One"`) {
		t.Fatalf("tunnel model list missing configured model: %s", body)
	}
}

func TestTunnelRoutesMatchContractDoc(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "gopanel-hoxi-remote-tunnel.md"))
	if err != nil {
		t.Fatalf("read tunnel contract doc: %v", err)
	}
	doc := string(raw)
	for _, r := range tunnelRoutes {
		exact := r.method + " " + r.pattern
		if strings.Contains(doc, "`"+exact+"`") {
			continue
		}
		// Check brace-expanded shorthand in the doc, e.g. `POST /api/hoxi/sessions/*/{prompt,...,stop-tool,...}`.
		matched := false
		for _, seg := range strings.Split(doc, "`") {
			if !strings.HasPrefix(seg, r.method+" /") {
				continue
			}
			open, close := strings.IndexByte(seg, '{'), strings.IndexByte(seg, '}')
			if open < 0 || close < open {
				continue
			}
			for _, item := range strings.Split(seg[open+1:close], ",") {
				if seg[:open]+strings.TrimSpace(item)+seg[close+1:] == exact {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if !matched {
			t.Errorf("tunnel route %q in tunnel.go is not documented in docs/gopanel-hoxi-remote-tunnel.md", exact)
		}
	}
}

// A JSON body labelled multipart/form-data must not skip the remote directory
// guard; only the attachment upload route actually parses multipart.
func TestTunnelMultipartLabelCannotSkipDirectoryGuard(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	root, outside := t.TempDir(), t.TempDir()
	g := New(0, "test", root, nil, nil)
	defer g.CloseBrowser()
	raw, _ := json.Marshal(map[string]interface{}{"runtime": "claude-code", "directory": outside, "sandboxMode": "local"})
	for _, contentType := range []string{"application/json", "multipart/form-data; boundary=audit"} {
		t.Run(contentType, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/hoxi/sessions", bytes.NewReader(raw))
			r.Header.Set("Content-Type", contentType)
			w := httptest.NewRecorder()
			g.serveTunnelRequest(w, r)
			if w.Code != http.StatusForbidden {
				t.Fatalf("outside directory accepted with content type %q: HTTP %d %s", contentType, w.Code, w.Body.String())
			}
		})
	}
}

func TestTunnelRejectsDanglingSymlinkOutsideWorkspace(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	danglingLink := filepath.Join(root, "dangling-outside.txt")
	if err := os.Symlink(filepath.Join(outside, "missing.txt"), danglingLink); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	dirLink := filepath.Join(root, "escape-dir")
	if err := os.Symlink(outside, dirLink); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if isPathWithinDir(root, danglingLink) {
		t.Fatal("dangling symlink pointing outside workspace must not be considered within root")
	}
	if isPathWithinDir(root, filepath.Join(dirLink, "nonexistent.txt")) {
		t.Fatal("nonexistent path through outside symlink directory must not be considered within root")
	}
	g := New(0, "test", root, nil, nil)
	defer g.CloseBrowser()
	for _, rel := range []string{"dangling-outside.txt", "escape-dir/nonexistent.txt"} {
		rec := httptest.NewRecorder()
		g.serveTunnelRequest(rec, localRequest(http.MethodGet, "/api/hoxi/file/content?path="+rel, nil))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("GET %s over tunnel = %d (%s), want 403", rel, rec.Code, rec.Body.String())
		}
	}
}

func TestTunnelRelayTokenAuthAndBootstrapRelay(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	g := New(0, "test", t.TempDir(), nil, nil)
	defer g.CloseBrowser()

	relayToken, err := g.pairing.RelayToken()
	if err != nil || len(relayToken) != 64 {
		t.Fatalf("RelayToken() = %q, err = %v", relayToken, err)
	}

	// Token-authenticated tunnel request with wrong token must be rejected with 401.
	badReq := localRequest(http.MethodGet, "/api/hoxi/bootstrap", nil)
	badReq.Header.Set("X-Hoxi-Relay-Auth", "token")
	badReq.Header.Set("X-Hoxi-Relay-Token", "wrong-token")
	badRec := httptest.NewRecorder()
	g.serveTunnelRequest(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong relay token status = %d, want 401", badRec.Code)
	}

	// Token-authenticated tunnel request with valid relayToken succeeds.
	goodReq := localRequest(http.MethodGet, "/api/hoxi/bootstrap", nil)
	goodReq.Header.Set("X-Hoxi-Relay-Auth", "token")
	goodReq.Header.Set("X-Hoxi-Relay-Token", relayToken)
	goodRec := httptest.NewRecorder()
	g.serveTunnelRequest(goodRec, goodReq)
	if goodRec.Code != http.StatusOK {
		t.Fatalf("valid relay token status = %d, want 200", goodRec.Code)
	}
}

type stubTunnelRelayPolicyExt struct {
	defaultURL          string
	retiredURLs         []string
	defaultShortCodeURL string
}

func (stubTunnelRelayPolicyExt) HasSessionContext(string) bool      { return false }
func (stubTunnelRelayPolicyExt) ForgetSession(string)               {}
func (stubTunnelRelayPolicyExt) RegisterRoutes(*http.ServeMux)      {}
func (stubTunnelRelayPolicyExt) Close()                             {}
func (s stubTunnelRelayPolicyExt) DefaultTunnelRelayURL() string    { return s.defaultURL }
func (s stubTunnelRelayPolicyExt) RetiredAutoRelayURLs() []string   { return s.retiredURLs }
func (s stubTunnelRelayPolicyExt) DefaultShortCodeRelayURL() string { return s.defaultShortCodeURL }

func TestExtensionTunnelRelayPolicyIsEmptyInOSSAndSuppliedByExtension(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	t.Setenv("HOXI_PAIRING_RELAY_URL", "")
	g := New(0, "test", t.TempDir(), nil, nil)
	defer g.CloseBrowser()

	if got := g.extensionDefaultTunnelRelayURL(); got != "" {
		t.Fatalf("extensionDefaultTunnelRelayURL() without extension = %q, want empty", got)
	}
	if got := g.extensionRetiredAutoRelayURLs(); len(got) != 0 {
		t.Fatalf("extensionRetiredAutoRelayURLs() without extension = %v, want empty", got)
	}
	if got := g.extensionDefaultShortCodeRelayURL(); got != "" {
		t.Fatalf("extensionDefaultShortCodeRelayURL() without extension = %q, want empty", got)
	}
	if code, err := g.pairing.Code(); err != nil || code.ShortCodeRelayURL != "" {
		t.Fatalf("pairing.Code().ShortCodeRelayURL without extension = %q (err=%v), want empty", code.ShortCodeRelayURL, err)
	}

	g.AttachExtension(stubTunnelRelayPolicyExt{
		defaultURL:          "https://relay.example.test///",
		retiredURLs:         []string{" https://legacy-relay.example.test/ ", ""},
		defaultShortCodeURL: "https://relay.example.test/",
	})
	if got := g.extensionDefaultTunnelRelayURL(); got != "https://relay.example.test" {
		t.Fatalf("extensionDefaultTunnelRelayURL() = %q, want https://relay.example.test", got)
	}
	gotRetired := g.extensionRetiredAutoRelayURLs()
	if len(gotRetired) != 1 || gotRetired[0] != "https://legacy-relay.example.test" {
		t.Fatalf("extensionRetiredAutoRelayURLs() = %v, want [https://legacy-relay.example.test]", gotRetired)
	}
	if code, err := g.pairing.Code(); err != nil || code.ShortCodeRelayURL != "https://relay.example.test" {
		t.Fatalf("pairing.Code().ShortCodeRelayURL with extension = %q (err=%v), want https://relay.example.test", code.ShortCodeRelayURL, err)
	}
}

func TestNormalizeRemoteLegacyCoreRuntimeWhenDaemonless(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	ws := t.TempDir()
	g := New(0, "test", ws, nil, nil)
	defer g.CloseBrowser()

	// 1. Daemonless remote POST /api/hoxi/sessions with legacy runtime:"opencode"
	//    normalizes to "native" and creates a native session.
	createBody, _ := json.Marshal(map[string]interface{}{
		"title":       "Legacy Mobile Chat",
		"directory":   ws,
		"runtime":     "opencode",
		"sandboxMode": "local",
		"providerID":  "subapi",
		"modelID":     "openai-codex-gpt-6.2-sol",
	})
	createRec := httptest.NewRecorder()
	g.serveTunnelRequest(createRec, localRequest(http.MethodPost, "/api/hoxi/sessions", bytes.NewReader(createBody)))
	if createRec.Code != http.StatusOK {
		t.Fatalf("remote create session = %d %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		ID      string `json:"id"`
		Runtime string `json:"runtime"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("invalid create response: %s (%v)", createRec.Body.String(), err)
	}
	if created.Runtime != "native" {
		t.Fatalf("remote create runtime = %q, want native", created.Runtime)
	}

	// 2. Daemonless remote POST /api/hoxi/sessions/{id}/runtime with legacy
	//    runtime:"opencode" keeps the session on "native" instead of switching to OpenCode CLI.
	switchBody, _ := json.Marshal(map[string]interface{}{
		"runtime":    "opencode",
		"providerID": "subapi",
		"modelID":    "openai-codex-gpt-6.2-sol",
	})
	switchRec := httptest.NewRecorder()
	g.serveTunnelRequest(switchRec, localRequest(http.MethodPost, "/api/hoxi/sessions/"+created.ID+"/runtime?directory="+ws, bytes.NewReader(switchBody)))
	if switchRec.Code != http.StatusOK {
		t.Fatalf("remote runtime switch = %d %s", switchRec.Code, switchRec.Body.String())
	}
	var switched struct {
		Runtime string `json:"runtime"`
	}
	if err := json.Unmarshal(switchRec.Body.Bytes(), &switched); err != nil || switched.Runtime != "native" {
		t.Fatalf("remote runtime switch result = %s (err=%v), want runtime=native", switchRec.Body.String(), err)
	}

	// 3. Explicit CLI runtimes (e.g. claude-code) over remote tunnel are NOT rewritten.
	claudeBody, _ := json.Marshal(map[string]interface{}{
		"runtime":    "claude-code",
		"providerID": "claude-code",
		"modelID":    "claude-sonnet-4-6",
	})
	claudeRec := httptest.NewRecorder()
	g.serveTunnelRequest(claudeRec, localRequest(http.MethodPost, "/api/hoxi/sessions/"+created.ID+"/runtime?directory="+ws, bytes.NewReader(claudeBody)))
	if claudeRec.Code != http.StatusOK {
		t.Fatalf("remote claude-code switch = %d %s", claudeRec.Code, claudeRec.Body.String())
	}
	if err := json.Unmarshal(claudeRec.Body.Bytes(), &switched); err != nil || switched.Runtime != "claude-code" {
		t.Fatalf("remote claude-code switch result = %s (err=%v), want runtime=claude-code", claudeRec.Body.String(), err)
	}

	// 4. Local desktop POST /api/hoxi/sessions with explicit runtime:"opencode" stays "opencode".
	localRec := httptest.NewRecorder()
	localReq := localRequest(http.MethodPost, "/api/hoxi/sessions", bytes.NewReader(createBody))
	g.ServeHTTP(localRec, localReq)
	if localRec.Code != http.StatusOK {
		t.Fatalf("local create session = %d %s", localRec.Code, localRec.Body.String())
	}
	var localCreated struct {
		Runtime string `json:"runtime"`
	}
	if err := json.Unmarshal(localRec.Body.Bytes(), &localCreated); err != nil || localCreated.Runtime != "opencode" {
		t.Fatalf("local explicit opencode create = %s (err=%v), want runtime=opencode", localRec.Body.String(), err)
	}

	// 5. Daemonless prompt_async normalizes legacy runtime:"opencode" -> "native",
	//    while an OpenCode-daemon host preserves runtime:"opencode".
	promptRaw := []byte(`{"text":"continue","runtime":"opencode","model":{"providerID":"subapi","modelID":"openai-codex-gpt-6.2-sol"}}`)
	promptReq := localRequest(http.MethodPost, "/api/hoxi/sessions/"+created.ID+"/prompt_async", bytes.NewReader(promptRaw))
	g.normalizeRemoteLegacyCoreRuntime(promptReq)
	gotNormalized, _ := io.ReadAll(promptReq.Body)
	var normalizedBody struct {
		Runtime string `json:"runtime"`
	}
	if err := json.Unmarshal(gotNormalized, &normalizedBody); err != nil || normalizedBody.Runtime != "native" {
		t.Fatalf("daemonless prompt_async normalize = %s (err=%v), want runtime=native", string(gotNormalized), err)
	}

	gDaemon := New(4096, "pass", ws, nil, nil)
	defer gDaemon.CloseBrowser()
	daemonReq := localRequest(http.MethodPost, "/api/hoxi/sessions/"+created.ID+"/prompt_async", bytes.NewReader(promptRaw))
	gDaemon.normalizeRemoteLegacyCoreRuntime(daemonReq)
	gotDaemon, _ := io.ReadAll(daemonReq.Body)
	if err := json.Unmarshal(gotDaemon, &normalizedBody); err != nil || normalizedBody.Runtime != "opencode" {
		t.Fatalf("daemon-enabled prompt_async normalize = %s (err=%v), want runtime=opencode", string(gotDaemon), err)
	}

	// 6. Remote Work App session creation also normalizes legacy runtime:"opencode" -> "native" when daemonless.
	workRaw := []byte(`{"title":"Work Task","runtime":"opencode"}`)
	workReq := localRequest(http.MethodPost, "/api/hoxi/work/app-sessions/demo", bytes.NewReader(workRaw))
	g.normalizeRemoteLegacyCoreRuntime(workReq)
	gotWork, _ := io.ReadAll(workReq.Body)
	if err := json.Unmarshal(gotWork, &normalizedBody); err != nil || normalizedBody.Runtime != "native" {
		t.Fatalf("daemonless work app-sessions normalize = %s (err=%v), want runtime=native", string(gotWork), err)
	}
}

func TestTunnelSessionPatchAllowsTitleOnly(t *testing.T) {
	tooLong := strings.Repeat("字", maxRemoteSessionTitleRunes+1)
	cases := []struct {
		name string
		body string
		want bool
		out  string
	}{
		{"valid cjk", `{"title":"修复移动端会话标题"}`, true, `{"title":"修复移动端会话标题"}`},
		{"trimmed title", `{"title":"  Renamed from mobile  "}`, true, `{"title":"Renamed from mobile"}`},
		{"max length", `{"title":"` + strings.Repeat("a", maxRemoteSessionTitleRunes) + `"}`, true, `{"title":"` + strings.Repeat("a", maxRemoteSessionTitleRunes) + `"}`},
		{"clear awaitingReply", `{"awaitingReply":false}`, true, `{"awaitingReply":false}`},
		{"clear awaitingReply spaced", `{ "awaitingReply" : false }`, true, `{"awaitingReply":false}`},
		{"set awaitingReply true denied", `{"awaitingReply":true}`, false, ""},
		{"string awaitingReply denied", `{"awaitingReply":"false"}`, false, ""},
		{"null awaitingReply denied", `{"awaitingReply":null}`, false, ""},
		{"uppercase awaitingReply denied", `{"AWAITINGREPLY":false}`, false, ""},
		{"mixed title and awaitingReply denied", `{"title":"ok","awaitingReply":false}`, false, ""},
		{"duplicate awaitingReply denied", `{"awaitingReply":false,"awaitingReply":false}`, false, ""},
		{"sandboxMode denied", `{"title":"ok","sandboxMode":"local"}`, false, ""},
		{"sandboxMode only denied", `{"sandboxMode":"worktree"}`, false, ""},
		{"commandSandbox denied", `{"title":"ok","commandSandbox":false}`, false, ""},
		{"archive denied", `{"title":"ok","time":{"archived":1700000000}}`, false, ""},
		{"force flag denied", `{"title":"ok","force":true}`, false, ""},
		{"unknown field denied", `{"title":"ok","extra":1}`, false, ""},
		{"uppercase key denied", `{"TITLE":"ok"}`, false, ""},
		{"duplicate title denied", `{"title":"a","title":"b"}`, false, ""},
		{"trailing json denied", `{"title":"a"}{"sandboxMode":"local"}`, false, ""},
		{"empty title denied", `{"title":""}`, false, ""},
		{"blank title denied", `{"title":"   "}`, false, ""},
		{"null title denied", `{"title":null}`, false, ""},
		{"non-string title denied", `{"title":123}`, false, ""},
		{"newline denied", `{"title":"line1\nline2"}`, false, ""},
		{"control char denied", `{"title":"bad\u0000char"}`, false, ""},
		{"over length denied", `{"title":"` + tooLong + `"}`, false, ""},
		{"empty object denied", `{}`, false, ""},
		{"empty body denied", ``, false, ""},
		{"malformed json denied", `{"title":"broken`, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := localRequest(http.MethodPatch, "/api/hoxi/sessions/ses_nat_1", strings.NewReader(tc.body))
			if got := tunnelBodyAllowed(r); got != tc.want {
				t.Fatalf("tunnelBodyAllowed(%s) = %v, want %v", tc.body, got, tc.want)
			}
			if tc.want {
				restored, _ := io.ReadAll(r.Body)
				if string(restored) != tc.out {
					t.Fatalf("sanitized body = %q, want %q", restored, tc.out)
				}
			}
		})
	}

	ws, outside := t.TempDir(), t.TempDir()
	t.Setenv("HOXI_SESSION_STORE_DIR", t.TempDir())
	g := New(0, "", ws, nil, nil)
	t.Cleanup(g.CloseBrowser)
	t.Cleanup(g.runner.CloseAll)

	createRec := httptest.NewRecorder()
	createBody, _ := json.Marshal(map[string]any{"title": "新会话", "directory": ws, "sandboxMode": "local"})
	g.serveTunnelRequest(createRec, localRequest(http.MethodPost, "/api/hoxi/sessions", bytes.NewReader(createBody)))
	if createRec.Code != http.StatusOK {
		t.Fatalf("create session = %d %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("decode created session: %v %s", err, createRec.Body.String())
	}

	okRec := httptest.NewRecorder()
	g.serveTunnelRequest(okRec, localRequest(http.MethodPatch, "/api/hoxi/sessions/"+created.ID+"?directory="+ws, strings.NewReader(`{"title":"手机改的标题"}`)))
	var patched1 struct {
		Title          string `json:"title"`
		TitleUpdatedAt int64  `json:"titleUpdatedAt"`
	}
	if okRec.Code != http.StatusOK || json.Unmarshal(okRec.Body.Bytes(), &patched1) != nil || patched1.Title != "手机改的标题" || patched1.TitleUpdatedAt <= 0 {
		t.Fatalf("remote title PATCH #1 = %d %s", okRec.Code, okRec.Body.String())
	}

	okRec2 := httptest.NewRecorder()
	g.serveTunnelRequest(okRec2, localRequest(http.MethodPatch, "/api/hoxi/sessions/"+created.ID+"?directory="+ws, strings.NewReader(`{"title":"手机二次改名"}`)))
	var patched2 struct {
		Title          string `json:"title"`
		TitleUpdatedAt int64  `json:"titleUpdatedAt"`
	}
	if okRec2.Code != http.StatusOK || json.Unmarshal(okRec2.Body.Bytes(), &patched2) != nil || patched2.Title != "手机二次改名" || patched2.TitleUpdatedAt <= patched1.TitleUpdatedAt {
		t.Fatalf("remote title PATCH #2 = %d %s (prev ts=%d)", okRec2.Code, okRec2.Body.String(), patched1.TitleUpdatedAt)
	}

	for _, denied := range []struct {
		path        string
		body        string
		contentType string
	}{
		{"/api/hoxi/sessions/" + created.ID + "?directory=" + ws, `{"title":"hack","sandboxMode":"worktree"}`, "application/json"},
		{"/api/hoxi/sessions/" + created.ID + "?directory=" + ws, `{"title":"hack","time":{"archived":1}}`, "application/json"},
		{"/api/hoxi/sessions/" + created.ID + "?directory=" + ws, `{"awaitingReply":true}`, "application/json"},
		{"/api/hoxi/sessions/" + created.ID + "?directory=" + ws, `{"title":"hack","awaitingReply":false}`, "application/json"},
		{"/api/hoxi/sessions/" + created.ID + "?directory=" + ws, `{"sandboxMode":"local"}`, "multipart/form-data; boundary=x"},
		{"/api/hoxi/sessions/" + created.ID + "?directory=" + outside, `{"title":"outside"}`, "application/json"},
		{"/api/hoxi/sessions/status", `{"title":"nope"}`, "application/json"},
	} {
		rec := httptest.NewRecorder()
		req := localRequest(http.MethodPatch, denied.path, strings.NewReader(denied.body))
		req.Header.Set("Content-Type", denied.contentType)
		g.serveTunnelRequest(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("PATCH %s (%s) = %d %s, want 403", denied.path, denied.body, rec.Code, rec.Body.String())
		}
	}

	// Verify remote PATCH {"awaitingReply":false} succeeds end-to-end.
	clearRec := httptest.NewRecorder()
	g.serveTunnelRequest(clearRec, localRequest(http.MethodPatch, "/api/hoxi/sessions/"+created.ID+"?directory="+ws, strings.NewReader(`{"awaitingReply":false}`)))
	if clearRec.Code != http.StatusOK || strings.Contains(clearRec.Body.String(), `"awaitingReply":true`) {
		t.Fatalf("remote awaitingReply clear PATCH = %d %s", clearRec.Code, clearRec.Body.String())
	}

	getRec := httptest.NewRecorder()
	g.serveTunnelRequest(getRec, localRequest(http.MethodGet, "/api/hoxi/sessions/"+created.ID+"?directory="+ws, nil))
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), `"title":"手机二次改名"`) {
		t.Fatalf("session title altered by denied PATCH: %d %s", getRec.Code, getRec.Body.String())
	}
}

func TestTunnelJSONDirectoryGuardFailClosed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	ws, outside := t.TempDir(), t.TempDir()
	g := New(0, "test", ws, nil, nil)
	defer g.CloseBrowser()

	wsJSON, _ := json.Marshal(ws)
	outJSON, _ := json.Marshal(outside)
	denied := []struct{ name, body string }{
		{"non-string sessionID with outside dir", `{"sessionID":1,"directory":` + string(outJSON) + `}`},
		{"trailing token after JSON object", `{"directory":` + string(outJSON) + `} 0`},
		{"malformed JSON body", `{"directory":` + string(outJSON)},
		{"case-colliding directory key", `{"directory":` + string(wsJSON) + `,"Directory":` + string(outJSON) + `}`},
		{"duplicate directory key", `{"directory":` + string(wsJSON) + `,"directory":` + string(outJSON) + `}`},
		{"non-string directory value", `{"directory":["` + ws + `"]}`},
	}
	for _, tc := range denied {
		t.Run(tc.name, func(t *testing.T) {
			r := localRequest(http.MethodPost, "/api/hoxi/sessions", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			g.serveTunnelRequest(w, r)
			if w.Code != http.StatusForbidden {
				t.Fatalf("body %s: HTTP %d (%s), want 403", tc.body, w.Code, w.Body.String())
			}
		})
	}
	okReq := localRequest(http.MethodPost, "/api/hoxi/sessions", strings.NewReader(`{"title":"ok","directory":`+string(wsJSON)+`,"sandboxMode":"local"}`))
	okReq.Header.Set("Content-Type", "application/json")
	okW := httptest.NewRecorder()
	g.serveTunnelRequest(okW, okReq)
	if okW.Code == http.StatusForbidden {
		t.Fatalf("valid workspace JSON was rejected: HTTP %d %s", okW.Code, okW.Body.String())
	}
}
