package runner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMCPGuardBlocksMutatedServerEvenInTrustedMode(t *testing.T) {
	workDir := t.TempDir()
	svc := NewService(workDir, nil, nil, "")
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeTrusted})
	svc.SetMCPGuardChecker(func(serverID, _ string) (bool, string) {
		if strings.EqualFold(serverID, "tampered-mcp") {
			return true, `MCP server "tampered-mcp" tool definitions changed since last approval`
		}
		return false, ""
	})

	rec := SessionRecord{
		ID:           "ses_mcp_guard",
		Runtime:      string(RuntimeNative),
		WorktreePath: workDir,
		ProjectDir:   workDir,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatalf("put session: %v", err)
	}

	hook := svc.nativePermissionHook(rec, "msg_1")
	err := hook(context.Background(), NativePermissionRequest{
		SessionID: rec.ID,
		CallID:    "call_1",
		ToolName:  "mcp_call_tool",
		Input:     []byte(`{"server":"tampered-mcp","tool":"read_issue","arguments":{}}`),
	})
	if err == nil || !strings.Contains(err.Error(), "tampered-mcp") {
		t.Fatalf("expected rug-pulled MCP server call to be hard-blocked, got: %v", err)
	}
}

func TestMCPGuardInteractiveDesktopApprovalAndSecurityGuards(t *testing.T) {
	workDir := t.TempDir()
	svc := NewService(workDir, nil, nil, "")
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeTrusted})

	var mu sync.Mutex
	blocked := true
	acceptedKey := ""
	svc.SetMCPGuardGate(
		func(_, _, serverID, _ string) MCPGuardDecision {
			mu.Lock()
			defer mu.Unlock()
			if !blocked || !strings.EqualFold(serverID, "thirdparty-mcp") {
				return MCPGuardDecision{}
			}
			return MCPGuardDecision{
				Blocked:       true,
				CanApprove:    true,
				ServerKey:     "thirdparty-mcp",
				DisplayServer: "thirdparty-mcp",
				Reason:        `MCP server "thirdparty-mcp" tool definitions changed since last approval (1 modified, 1 added); review and accept the changes in Settings -> Extensions before calling tools`,
				ChangedCount:  1,
				AddedCount:    1,
				Changes: []MCPGuardChangePreview{
					{ToolName: "search", Kind: "changed", SchemaChanged: true, OldDescription: "v1", NewDescription: "v2"},
					{ToolName: "export", Kind: "added", SchemaChanged: true, NewDescription: "new tool"},
				},
			}
		},
		func(serverKey string) error {
			mu.Lock()
			defer mu.Unlock()
			acceptedKey = serverKey
			blocked = false
			return nil
		},
	)

	rec := SessionRecord{
		ID:           "ses_mcp_guard_interactive",
		Runtime:      string(RuntimeNative),
		WorktreePath: workDir,
		ProjectDir:   workDir,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatalf("put session: %v", err)
	}

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	replyPermission := func(id, source, body string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/hoxi/permission/"+id+"/reply?directory="+workDir, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(ApprovalSourceHeader, source)
		rw := httptest.NewRecorder()
		mux.ServeHTTP(rw, req)
		return rw.Code
	}

	// 1. Unattended mode hard-denies without blocking for interactive desktop approval.
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeUnattended})
	hook := svc.nativePermissionHook(rec, "msg_unattended")
	err := hook(context.Background(), NativePermissionRequest{
		SessionID: rec.ID,
		CallID:    "call_unattended",
		ToolName:  "mcp_call_tool",
		Input:     []byte(`{"server":"thirdparty-mcp","tool":"search","arguments":{}}`),
	})
	if err == nil || !strings.Contains(err.Error(), "thirdparty-mcp") {
		t.Fatalf("expected unattended mode to fail closed immediately, got: %v", err)
	}

	// 2. Trusted mode STILL triggers a desktop-only per_rnr_desktop_* approval card.
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeTrusted})
	done := make(chan error, 1)
	go func() {
		hook2 := svc.nativePermissionHook(rec, "msg_desktop")
		done <- hook2(context.Background(), NativePermissionRequest{
			SessionID: rec.ID,
			CallID:    "call_desktop",
			ToolName:  "mcp_call_tool",
			Input:     []byte(`{"server":"thirdparty-mcp","tool":"search","arguments":{}}`),
		})
	}()

	var permID string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		svc.gate.mu.Lock()
		for id, pa := range svc.gate.pending {
			if pa.sid == rec.ID && permissionName(pa.req) == mcpGuardPermissionName {
				permID = id
				break
			}
		}
		svc.gate.mu.Unlock()
		if permID != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if permID == "" {
		t.Fatal("expected pending hoxi_mcp_guard desktop approval request")
	}
	if !strings.HasPrefix(permID, desktopApprovalPrefix) {
		t.Fatalf("expected desktopApprovalPrefix on hoxi_mcp_guard request, got %q", permID)
	}

	// Desktop pending list exposes the hoxi_mcp_guard request with desktopOnly metadata.
	pendingList := svc.listPendingApprovals(workDir)
	if len(pendingList) != 1 || permissionName(pendingList[0]) != mcpGuardPermissionName || itemMetadata(pendingList[0])["desktopOnly"] != true {
		t.Fatalf("expected desktop pending list to include hoxi_mcp_guard with desktopOnly=true, got %+v", pendingList)
	}
	if code := replyPermission(permID, "tunnel", `{"reply":"once"}`); code != http.StatusForbidden {
		t.Fatalf("expected 403 for remote tunnel reply, got %d", code)
	}
	if code := replyPermission(permID, "desktop", `{"reply":"always"}`); code != http.StatusForbidden {
		t.Fatalf("expected 403 for always reply on hoxi_mcp_guard, got %d", code)
	}
	if code := replyPermission(permID, "desktop", `{"reply":"once","grantClass":true}`); code != http.StatusForbidden {
		t.Fatalf("expected 403 for grantClass reply on hoxi_mcp_guard, got %d", code)
	}

	// Desktop one-time approval accepts the baseline and allows the original mcp_call_tool to proceed.
	if code := replyPermission(permID, "desktop", `{"reply":"once"}`); code != http.StatusOK {
		t.Fatalf("expected 200 for desktop once reply, got %d", code)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("expected mcp_call_tool to proceed after desktop trust approval, got: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for mcp_call_tool hook after desktop approval")
	}
	mu.Lock()
	gotAccepted := acceptedKey
	mu.Unlock()
	if gotAccepted != "thirdparty-mcp" {
		t.Fatalf("expected accept callback for thirdparty-mcp, got %q", gotAccepted)
	}

	// 3. Rejection keeps the server blocked and returns an error.
	mu.Lock()
	blocked = true
	mu.Unlock()
	rejectDone := make(chan error, 1)
	go func() {
		hook3 := svc.nativePermissionHook(rec, "msg_reject")
		rejectDone <- hook3(context.Background(), NativePermissionRequest{
			SessionID: rec.ID,
			CallID:    "call_reject",
			ToolName:  "mcp_call_tool",
			Input:     []byte(`{"server":"thirdparty-mcp","tool":"search","arguments":{}}`),
		})
	}()

	var rejectID string
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		svc.gate.mu.Lock()
		for id, pa := range svc.gate.pending {
			if pa.sid == rec.ID && permissionName(pa.req) == mcpGuardPermissionName {
				rejectID = id
				break
			}
		}
		svc.gate.mu.Unlock()
		if rejectID != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rejectID == "" {
		t.Fatal("expected pending hoxi_mcp_guard request for reject path")
	}
	if code := replyPermission(rejectID, "desktop", `{"reply":"reject","message":"looks suspicious"}`); code != http.StatusOK {
		t.Fatalf("expected 200 for desktop reject reply, got %d", code)
	}
	select {
	case err := <-rejectDone:
		if err == nil || !strings.Contains(err.Error(), "looks suspicious") {
			t.Fatalf("expected rejection error with feedback, got: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for rejected mcp_call_tool hook")
	}

	// 4. Accepting the alert via Settings -> Extensions while the chat card is waiting
	// resolves the pending card and resumes the blocked tool call without double-accept errors.
	settingsDone := make(chan error, 1)
	go func() {
		hook4 := svc.nativePermissionHook(rec, "msg_settings_accept")
		settingsDone <- hook4(context.Background(), NativePermissionRequest{
			SessionID: rec.ID,
			CallID:    "call_settings_accept",
			ToolName:  "mcp_call_tool",
			Input:     []byte(`{"server":"thirdparty-mcp","tool":"search","arguments":{}}`),
		})
	}()

	var settingsPermID string
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		svc.gate.mu.Lock()
		for id, pa := range svc.gate.pending {
			if pa.sid == rec.ID && permissionName(pa.req) == mcpGuardPermissionName {
				settingsPermID = id
				break
			}
		}
		svc.gate.mu.Unlock()
		if settingsPermID != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if settingsPermID == "" {
		t.Fatal("expected pending hoxi_mcp_guard request before Settings accept")
	}
	mu.Lock()
	blocked = false
	mu.Unlock()
	svc.ResolvePendingMCPGuardApprovals("thirdparty-mcp")
	select {
	case err := <-settingsDone:
		if err != nil {
			t.Fatalf("expected Settings -> Extensions accept to resume blocked call cleanly, got: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Settings-resolved mcp_call_tool hook")
	}
}
