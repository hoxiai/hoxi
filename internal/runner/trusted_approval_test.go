package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Resolve a real directory on both platforms. On Windows a symlink to
// /etc can be created, but points at a nonexistent drive-relative target.
func systemConfigFixture(t *testing.T) string {
	t.Helper()
	if filepath.Separator == '\\' {
		dir := filepath.Join(os.Getenv("SystemRoot"), "System32", "drivers", "etc")
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			t.Fatalf("system configuration directory unavailable: %s", dir)
		}
		return dir
	}
	return "/etc"
}

func TestNativeTrustedTempEditAndBypassRejection(t *testing.T) {
	base := t.TempDir()
	proj := filepath.Join(base, "repo")
	isolated := filepath.Join(proj, ".hoxi", "worktrees", "topic")
	if err := os.MkdirAll(isolated, 0755); err != nil {
		t.Fatal(err)
	}
	svc := NewService(proj, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeTrusted})
	svc.gate.waitLimit = 30 * time.Millisecond

	local := SessionRecord{ID: "ses_local_tmp", Runtime: string(RuntimeNative), ProjectDir: proj, WorktreePath: proj, SandboxMode: "local"}
	iso := SessionRecord{ID: "ses_iso_tmp", Runtime: string(RuntimeNative), ProjectDir: proj, WorktreePath: isolated, SandboxMode: "worktree"}
	for _, rec := range []SessionRecord{local, iso} {
		if err := svc.store.Put(rec); err != nil {
			t.Fatal(err)
		}
	}
	tmpFile := filepath.Join(os.TempDir(), fmt.Sprintf("hoxi-trusted-probe-%d.json", time.Now().UnixNano()))
	tmpSecret := filepath.Join(os.TempDir(), ".env")
	tmpEscape := filepath.Join(os.TempDir(), fmt.Sprintf("hoxi-trusted-escape-%d", time.Now().UnixNano()))
	if err := os.Symlink(systemConfigFixture(t), tmpEscape); err == nil {
		t.Cleanup(func() { _ = os.Remove(tmpEscape) })
	}

	writeInput := func(p string) json.RawMessage {
		raw, _ := json.Marshal(map[string]string{"filePath": p, "content": "ok"})
		return raw
	}
	if err := svc.nativePermissionHook(local, "m1")(context.Background(), NativePermissionRequest{ToolName: "write_file", CallID: "c1", Input: writeInput(tmpFile)}); err != nil {
		t.Fatalf("trusted local write_file to temp dir should auto-approve, got: %v", err)
	}
	if err := svc.nativePermissionHook(iso, "m2")(context.Background(), NativePermissionRequest{ToolName: "write_file", CallID: "c2", Input: writeInput(tmpFile)}); err == nil {
		t.Fatal("isolated worktree session must still ask before writing outside worktree to temp dir")
	}
	if err := svc.nativePermissionHook(local, "m3")(context.Background(), NativePermissionRequest{ToolName: "write_file", CallID: "c3", Input: writeInput(tmpSecret)}); err == nil {
		t.Fatal("writing /tmp/.env must still ask even in trusted mode")
	}
	if _, lerr := os.Lstat(tmpEscape); lerr == nil {
		if err := svc.nativePermissionHook(local, "m4")(context.Background(), NativePermissionRequest{ToolName: "write_file", CallID: "c4", Input: writeInput(filepath.Join(tmpEscape, "hosts"))}); err == nil {
			t.Fatal("symlink escaping temp dir to /etc must still ask even in trusted mode")
		}
	}
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})
	if err := svc.nativePermissionHook(local, "m5")(context.Background(), NativePermissionRequest{ToolName: "write_file", CallID: "c5", Input: writeInput(tmpFile)}); err == nil {
		t.Fatal("auto mode must still ask for external write_file to temp dir")
	}
}

func TestMCPServerScopedSessionGrant(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(dir, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeTrusted})
	svc.gate.waitLimit = 30 * time.Millisecond
	rec := SessionRecord{ID: "ses_mcp_grant", Runtime: string(RuntimeNative), ProjectDir: dir, WorktreePath: dir, SandboxMode: "local"}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	events, unsub := svc.Subscribe(rec.ID)
	defer unsub()

	// First ForceAsk call to repo-local MCP server "demo" must prompt.
	svc.gate.waitLimit = 2 * time.Second
	done := make(chan error, 1)
	go func() {
		done <- svc.nativePermissionHook(rec, "m1")(context.Background(), NativePermissionRequest{
			ToolName: "mcp_call_tool",
			CallID:   "c1",
			ForceAsk: true,
			Input:    json.RawMessage(`{"server":"demo","tool":"query","arguments":{"id":1}}`),
		})
	}()
	asked := waitForEvent(t, events, "permission.asked").Properties
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/hoxi/permission/"+firstString(asked["id"])+"/reply", strings.NewReader(`{"reply":"always"}`))
	q := req.URL.Query()
	q.Set("directory", dir)
	req.URL.RawQuery = q.Encode()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("always reply failed: %d %s", w.Code, w.Body.String())
	}
	if err := <-done; err != nil {
		t.Fatalf("approved mcp_call_tool failed: %v", err)
	}

	svc.gate.waitLimit = 30 * time.Millisecond
	// Different tool and arguments on the same MCP server reuse the server grant.
	if err := svc.nativePermissionHook(rec, "m2")(context.Background(), NativePermissionRequest{
		ToolName: "mcp_call_tool",
		CallID:   "c2",
		ForceAsk: true,
		Input:    json.RawMessage(`{"server":"demo","tool":"update","arguments":{"id":2}}`),
	}); err != nil {
		t.Fatalf("second mcp_call_tool on same server should reuse grant, got: %v", err)
	}
	// Different MCP server must still ask.
	if err := svc.nativePermissionHook(rec, "m3")(context.Background(), NativePermissionRequest{
		ToolName: "mcp_call_tool",
		CallID:   "c3",
		ForceAsk: true,
		Input:    json.RawMessage(`{"server":"other","tool":"query","arguments":{"id":1}}`),
	}); err == nil {
		t.Fatal("mcp_call_tool on a different server must still ask")
	}
	// Granting mcp_call_tool must not silently grant mcp_list_tools (and empty server stays exact).
	if err := svc.nativePermissionHook(rec, "m4")(context.Background(), NativePermissionRequest{
		ToolName: "mcp_list_tools",
		CallID:   "c4",
		ForceAsk: true,
		Input:    json.RawMessage(`{"server":"demo"}`),
	}); err == nil {
		t.Fatal("mcp_call_tool grant must not cover mcp_list_tools")
	}
	grants := svc.listApprovalGrants(rec.ID, "")
	if len(grants) != 1 || grants[0].Pattern != "mcp_call_tool (demo)" {
		t.Fatalf("unexpected MCP grants list: %+v", grants)
	}

	// Antigravity call_mcp_tool and Claude Code mcp__<server>__<tool> share server-scoped grants,
	// while built-in hoxi-browser never gets a blanket server-wide MCP grant.
	if got := hookToolGrantKey("call_mcp_tool", map[string]interface{}{"ServerName": "github", "ToolName": "list_issues"}); got != "tool:call_mcp_tool:server:github" {
		t.Fatalf("unexpected call_mcp_tool grant key: %q", got)
	}
	if got := hookToolGrantKey("mcp__github__list_issues", nil); got != "tool:mcp:server:github" {
		t.Fatalf("unexpected Claude MCP grant key: %q", got)
	}
	if got := hookToolGrantKey("mcp__github__get_issue", nil); got != "tool:mcp:server:github" {
		t.Fatalf("expected same server grant key for second github MCP tool, got: %q", got)
	}
	if got := mcpServerGrantName("call_mcp_tool", map[string]interface{}{"ServerName": "hoxi-browser", "ToolName": "hoxi_browser"}); got != "" {
		t.Fatalf("hoxi-browser must not get a blanket MCP server grant, got: %q", got)
	}
	if got := mcpServerGrantName("mcp__hoxi-browser__hoxi_browser", nil); got != "" {
		t.Fatalf("mcp__hoxi-browser must not get a blanket MCP server grant, got: %q", got)
	}
	if got := mcpServerGrantName("call_mcp_tool", map[string]interface{}{"ServerName": "hoxi-computer", "ToolName": "hoxi_computer"}); got != "" {
		t.Fatalf("hoxi-computer must not get a blanket MCP server grant, got: %q", got)
	}
	if got := mcpServerGrantName("mcp__hoxi-computer__hoxi_computer", nil); got != "" {
		t.Fatalf("mcp__hoxi-computer must not get a blanket MCP server grant, got: %q", got)
	}
}
