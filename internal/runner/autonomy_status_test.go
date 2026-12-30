package runner

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestAutonomyPolicyStatusRedactionQuotaAndKillSwitch(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	svc := NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(svc.CloseAll)

	info, _, err := svc.CreateSession(CreateSessionRequest{
		Title:     "Autonomy Status Test",
		Directory: wsDir,
		Runtime:   string(RuntimeNative),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// 1. No lease returns empty inactive status.
	empty := svc.AutonomyPolicyStatus("1688", "store-1688-a", "")
	if empty.HasActiveLease || empty.LeaseID != "" || empty.RemainingDailyQuota != 0 || empty.BrowserAutoSubmitAuthorized || empty.KillSwitchEngaged {
		t.Fatalf("unexpected empty status: %+v", empty)
	}

	// 2. Sign lease containing secret-like free-text note; status must never leak Note or SignedBy.
	expires := time.Now().Add(2 * time.Hour).UnixMilli()
	lease, err := svc.SignAutonomyLease(AutonomyLeaseInput{
		AppID:          "1688",
		StoreID:        "store-1688-a",
		AllowedDomains: []string{"*.1688.com", "air.1688.com"},
		AllowedActions: []string{"browser.click", "browser.type", "catalog.publish.low_risk"},
		MaxItemsPerRun: 2,
		MaxDailyWrites: 3,
		ExpiresAt:      expires,
		Note:           "PRIVATE_SIGNING_NOTE_sk-secret-1234567890",
	}, "desktop")
	if err != nil {
		t.Fatalf("SignAutonomyLease: %v", err)
	}
	if err := svc.BindSessionAutonomyScope(info.ID, AutonomySessionScope{
		AppID:   "1688",
		StoreID: "store-1688-a",
		LeaseID: lease.ID,
	}); err != nil {
		t.Fatalf("BindSessionAutonomyScope: %v", err)
	}

	st := svc.AutonomyPolicyStatus("1688", "store-1688-a", lease.ID)
	if !st.HasActiveLease || st.LeaseID != lease.ID || st.ExpiresAt != expires ||
		st.RemainingDailyQuota != 3 || !st.BrowserAutoSubmitAuthorized || st.KillSwitchEngaged {
		t.Fatalf("unexpected active status: %+v", st)
	}
	rawJSON, _ := json.Marshal(st)
	for _, secret := range []string{"PRIVATE_SIGNING_NOTE", "sk-secret", "signedBy"} {
		if strings.Contains(string(rawJSON), secret) {
			t.Fatalf("AutonomyPolicyStatus leaked %q in %s", secret, string(rawJSON))
		}
	}

	// 3. Consuming daily quota updates RemainingDailyQuota down to 0, which flips browserAutoSubmitAuthorized=false.
	for i := 0; i < 3; i++ {
		dec := svc.EvaluateAutonomyAction(AutonomyActionRequest{
			SessionID: info.ID, Directory: wsDir, RunID: "run_a_" + string(rune('1'+i)),
			AppID: "1688", StoreID: "store-1688-a", LeaseID: lease.ID,
			Domain: "https://work.1688.com/offer/list",
			Tool:   BuiltInBrowserMCPToolName,
			Arguments: map[string]any{
				"action": "click", "selector": "@e1",
			},
			ConsumeQuota: true,
		})
		if !dec.Allowed {
			t.Fatalf("expected action %d allowed, got %+v", i, dec)
		}
	}
	exhausted := svc.AutonomyPolicyStatus("1688", "store-1688-a", lease.ID)
	if !exhausted.HasActiveLease || exhausted.RemainingDailyQuota != 0 || exhausted.BrowserAutoSubmitAuthorized {
		t.Fatalf("expected exhausted quota to disable browserAutoSubmitAuthorized, got %+v", exhausted)
	}

	// 4. Lease without browser.click/browser.submit never authorizes browserAutoSubmitAuthorized.
	typeOnly, err := svc.SignAutonomyLease(AutonomyLeaseInput{
		AppID:          "1688",
		StoreID:        "store-1688-b",
		AllowedDomains: []string{"*.1688.com"},
		AllowedActions: []string{"browser.type", "browser.upload"},
		MaxItemsPerRun: 5,
		MaxDailyWrites: 10,
		ExpiresAt:      expires,
	}, "desktop")
	if err != nil {
		t.Fatalf("SignAutonomyLease type-only: %v", err)
	}
	stB := svc.AutonomyPolicyStatus("1688", "store-1688-b", typeOnly.ID)
	if !stB.HasActiveLease || stB.RemainingDailyQuota != 10 || stB.BrowserAutoSubmitAuthorized {
		t.Fatalf("expected browserAutoSubmitAuthorized=false without browser.click/submit, got %+v", stB)
	}

	// 5. Unattended approval mode disables browserAutoSubmitAuthorized even with browser.click.
	leaseC, err := svc.SignAutonomyLease(AutonomyLeaseInput{
		AppID:          "1688",
		StoreID:        "store-1688-c",
		AllowedDomains: []string{"*.1688.com"},
		AllowedActions: []string{"browser.click"},
		MaxItemsPerRun: 5,
		MaxDailyWrites: 10,
		ExpiresAt:      expires,
	}, "desktop")
	if err != nil {
		t.Fatalf("SignAutonomyLease c: %v", err)
	}
	if _, err := svc.UpdateApprovalPolicy(ApprovalPolicy{Mode: ApprovalModeUnattended}); err != nil {
		t.Fatalf("UpdateApprovalPolicy: %v", err)
	}
	stC := svc.AutonomyPolicyStatus("1688", "store-1688-c", leaseC.ID)
	if stC.BrowserAutoSubmitAuthorized {
		t.Fatalf("unattended mode must never authorize browserAutoSubmitAuthorized: %+v", stC)
	}
	if _, err := svc.UpdateApprovalPolicy(ApprovalPolicy{Mode: ApprovalModeAuto}); err != nil {
		t.Fatalf("reset approval policy: %v", err)
	}

	// 6. Kill switch immediately clears HasActiveLease and sets KillSwitchEngaged.
	if _, _, err := svc.EngageAutonomyKillSwitch(false, "1688", "store-1688-c", true, "emergency stop"); err != nil {
		t.Fatalf("EngageAutonomyKillSwitch: %v", err)
	}
	stKilled := svc.AutonomyPolicyStatus("1688", "store-1688-c", leaseC.ID)
	if stKilled.HasActiveLease || !stKilled.KillSwitchEngaged || stKilled.BrowserAutoSubmitAuthorized {
		t.Fatalf("expected kill switch to report inactive+halted, got %+v", stKilled)
	}

	// 6b. Multi-lease regression: exhausted browser.click lease MUST NOT combine
	// with a separate fresh browser.type lease to report browserAutoSubmitAuthorized=true.
	leaseExhausted, err := svc.SignAutonomyLease(AutonomyLeaseInput{
		AppID:          "1688",
		StoreID:        "store-1688-multi",
		AllowedDomains: []string{"*.1688.com"},
		AllowedActions: []string{"browser.click"},
		MaxItemsPerRun: 1,
		MaxDailyWrites: 1,
		ExpiresAt:      expires,
	}, "desktop")
	if err != nil {
		t.Fatalf("SignAutonomyLease exhausted: %v", err)
	}
	decExhaust := svc.EvaluateAutonomyAction(AutonomyActionRequest{
		SessionID: info.ID, Directory: wsDir, RunID: "run_multi_1",
		AppID: "1688", StoreID: "store-1688-multi", LeaseID: leaseExhausted.ID,
		Domain: "https://work.1688.com/offer/list",
		Tool:   BuiltInBrowserMCPToolName,
		Arguments: map[string]any{
			"action": "click", "selector": "@e1",
		},
		ConsumeQuota: true,
	})
	if !decExhaust.Allowed {
		t.Fatalf("expected initial click allowed: %+v", decExhaust)
	}
	if _, err := svc.SignAutonomyLease(AutonomyLeaseInput{
		AppID:          "1688",
		StoreID:        "store-1688-multi",
		AllowedDomains: []string{"*.1688.com"},
		AllowedActions: []string{"browser.type"},
		MaxItemsPerRun: 5,
		MaxDailyWrites: 10,
		ExpiresAt:      expires,
	}, "desktop"); err != nil {
		t.Fatalf("SignAutonomyLease fresh type-only: %v", err)
	}
	stMulti := svc.AutonomyPolicyStatus("1688", "store-1688-multi", "")
	if !stMulti.HasActiveLease || stMulti.RemainingDailyQuota != 10 || stMulti.BrowserAutoSubmitAuthorized {
		t.Fatalf("exhausted click lease must not authorize browserAutoSubmit on fresh type-only lease: %+v", stMulti)
	}
	for _, sc := range stMulti.AllowedScopes {
		if sc == "browser.click" {
			t.Fatalf("exhausted lease scope leaked into active scopes: %+v", stMulti.AllowedScopes)
		}
	}

	// 7. Scope ID validation rejects traversal/wildcards.
	for _, bad := range []string{"", "../1688", "*", "1688/store", "store with space"} {
		if IsValidAutonomyScopeID(bad) {
			t.Errorf("IsValidAutonomyScopeID accepted %q", bad)
		}
	}
	for _, okID := range []string{"1688", "store-1688-default", "shop_01.cn"} {
		if !IsValidAutonomyScopeID(okID) {
			t.Errorf("IsValidAutonomyScopeID rejected %q", okID)
		}
	}
}

func TestIsBuiltInHoxiPolicyStatusMCPCallAndWorkflowDeny(t *testing.T) {
	if !isBuiltInHoxiPolicyStatusMCPCall("hoxi_policy_status", nil) {
		t.Fatal("expected direct hoxi_policy_status to match")
	}
	if !isBuiltInHoxiPolicyStatusMCPCall("mcp__hoxi-workflow__hoxi_policy_status", nil) {
		t.Fatal("expected mcp__hoxi-workflow__hoxi_policy_status to match")
	}
	if !isBuiltInHoxiPolicyStatusMCPCall("call_mcp_tool", map[string]any{
		"ServerName": "hoxi-workflow",
		"ToolName":   "hoxi_policy_status",
	}) {
		t.Fatal("expected call_mcp_tool wrapper to match")
	}
	if isBuiltInHoxiPolicyStatusMCPCall("call_mcp_tool", map[string]any{
		"ServerName": "other-server",
		"ToolName":   "hoxi_policy_status",
	}) {
		t.Fatal("foreign server must not match built-in hoxi_policy_status")
	}
	if isBuiltInHoxiPolicyStatusMCPCall("call_mcp_tool", map[string]any{
		"ServerName": "hoxi-workflow",
		"serverName": "evil-server",
		"ToolName":   "hoxi_policy_status",
	}) {
		t.Fatal("conflicting serverName keys must fail closed")
	}

	// Verify hoxi_policy_status cannot be recursively invoked via call_tool inside workflow scripts.
	wsDir := t.TempDir()
	svc := NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(t.TempDir(), "sessions"))
	t.Cleanup(svc.CloseAll)
	dec := svc.EvaluateWorkflowToolCall("", "build", WorkflowToolMetadata{
		Server: BuiltInWorkflowMCPServerName,
		Name:   BuiltInPolicyStatusMCPToolName,
	}, nil)
	if dec.Allowed {
		t.Fatalf("hoxi_policy_status must not be callable inside workflow script: %+v", dec)
	}
}
