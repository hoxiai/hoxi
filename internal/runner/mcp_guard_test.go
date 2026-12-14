package runner

import (
	"context"
	"strings"
	"testing"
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
