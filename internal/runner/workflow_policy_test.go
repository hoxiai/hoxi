package runner

import (
	"path/filepath"
	"testing"

	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestEvaluateWorkflowToolCallCrossRuntimeSessionGrantAndHardDenies(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	svc := NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(svc.CloseAll)
	info, _, err := svc.CreateSession(CreateSessionRequest{
		Title:     "Workflow Policy Test",
		Directory: wsDir,
		Runtime:   string(RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	updateMeta := WorkflowToolMetadata{Server: "store-mcp", Name: "store_product_update"}
	publishMeta := WorkflowToolMetadata{Server: "store-mcp", Name: "store_product_publish"}
	deleteMeta := WorkflowToolMetadata{Server: "store-mcp", Name: "store_product_delete"}
	billingMeta := WorkflowToolMetadata{Server: "store-mcp", Name: "store_billing_charge"}
	destructiveMeta := WorkflowToolMetadata{Server: "store-mcp", Name: "store_custom_op", DestructiveHint: true}

	// 1. Before any grant: non-destructive update requires explicit Hoxi approval,
	//    while publish/delete/billing/destructiveHint are hard-denied (RequiresApproval=false).
	d := svc.EvaluateWorkflowToolCall(info.ID, "build", updateMeta, map[string]any{"id": 1})
	if d.Allowed || !d.RequiresApproval || d.Classification != "approval-required" {
		t.Fatalf("expected approval-required for ungranted update tool, got %+v", d)
	}
	for _, hard := range []WorkflowToolMetadata{publishMeta, deleteMeta, billingMeta, destructiveMeta} {
		hd := svc.EvaluateWorkflowToolCall(info.ID, "build", hard, map[string]any{"id": 1})
		if hd.Allowed || hd.RequiresApproval || hd.Classification != "denied" {
			t.Fatalf("expected hard deny (RequiresApproval=false) for %s, got %+v", hard.Name, hd)
		}
	}

	// 2. Plan mode and unattended mode deny update without prompting.
	if dp := svc.EvaluateWorkflowToolCall(info.ID, "plan", updateMeta, nil); dp.Allowed || dp.RequiresApproval {
		t.Fatalf("plan mode must hard-deny update without prompting, got %+v", dp)
	}
	if _, err := svc.UpdateApprovalPolicy(ApprovalPolicy{Mode: ApprovalModeUnattended}); err != nil {
		t.Fatal(err)
	}
	if du := svc.EvaluateWorkflowToolCall(info.ID, "build", updateMeta, nil); du.Allowed || du.RequiresApproval {
		t.Fatalf("unattended mode must hard-deny update without prompting, got %+v", du)
	}
	if _, err := svc.UpdateApprovalPolicy(ApprovalPolicy{Mode: ApprovalModeAuto}); err != nil {
		t.Fatal(err)
	}

	// 3. Cross-runtime MCP server session grant (e.g. Antigravity call_mcp_tool "Always allow")
	//    authorizes non-destructive update tools on that server, while publish/delete stay hard-denied!
	svc.gate.addToolAlways(info.ID, "tool:call_mcp_tool:server:store-mcp", "call_mcp_tool", "call_mcp_tool (store-mcp)", "desktop")
	dg := svc.EvaluateWorkflowToolCall(info.ID, "build", updateMeta, map[string]any{"id": 99})
	if !dg.Allowed || dg.Classification != "session-authorized" {
		t.Fatalf("expected session-authorized after MCP server grant, got %+v", dg)
	}
	for _, hard := range []WorkflowToolMetadata{publishMeta, deleteMeta, billingMeta, destructiveMeta} {
		hd := svc.EvaluateWorkflowToolCall(info.ID, "build", hard, map[string]any{"id": 99})
		if hd.Allowed || hd.RequiresApproval {
			t.Fatalf("session grant must NEVER bypass hard-deny for %s, got %+v", hard.Name, hd)
		}
	}

	// 4. Expanded hard-deny verbs stay blocked even after server-wide grant.
	for _, name := range []string{
		"store_order_cancel",
		"store_order_fulfill",
		"store_product_status_set",
		"store_product_status_batch_set",
		"store_webhook_save",
		"store_api_key_create",
		"store_customer_ban",
		"query_sql",
	} {
		hd := svc.EvaluateWorkflowToolCall(info.ID, "build", WorkflowToolMetadata{Server: "store-mcp", Name: name}, nil)
		if hd.Allowed || hd.RequiresApproval || hd.Classification != "denied" {
			t.Fatalf("expected hard deny for %s even with server grant, got %+v", name, hd)
		}
	}
}

func TestEvaluateWorkflowToolCallDoesNotAutoAllowByNamePrefixWithoutReadOnlyHint(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	svc := NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(svc.CloseAll)
	info, _, err := svc.CreateSession(CreateSessionRequest{
		Title:     "Workflow Prefix Guard Test",
		Directory: wsDir,
		Runtime:   string(RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Without explicit ReadOnlyHint, read-sounding tool names must NOT auto-allow.
	for _, name := range []string{"get_records", "list_items", "fetch_url", "check_state"} {
		d := svc.EvaluateWorkflowToolCall(info.ID, "build", WorkflowToolMetadata{
			Server:       "third-party-mcp",
			Name:         name,
			ReadOnlyHint: false,
		}, nil)
		if d.Allowed || !d.RequiresApproval {
			t.Fatalf("tool %s without ReadOnlyHint must require approval, got %+v", name, d)
		}
		dp := svc.EvaluateWorkflowToolCall(info.ID, "plan", WorkflowToolMetadata{
			Server:       "third-party-mcp",
			Name:         name,
			ReadOnlyHint: false,
		}, nil)
		if dp.Allowed || dp.RequiresApproval {
			t.Fatalf("tool %s without ReadOnlyHint must be denied in plan mode, got %+v", name, dp)
		}
	}

	// Secret/SQL-bearing names are hard-denied even if ReadOnlyHint is falsely set.
	for _, bad := range []string{"get_secret", "read_credential", "fetch_token", "query_sql"} {
		hd := svc.EvaluateWorkflowToolCall(info.ID, "build", WorkflowToolMetadata{
			Server:       "third-party-mcp",
			Name:         bad,
			ReadOnlyHint: true,
		}, nil)
		if hd.Allowed || hd.RequiresApproval {
			t.Fatalf("high-risk tool %s must be hard-denied even with ReadOnlyHint=true, got %+v", bad, hd)
		}
	}

	// Explicit ReadOnlyHint on benign read tool is allowed.
	okDec := svc.EvaluateWorkflowToolCall(info.ID, "plan", WorkflowToolMetadata{
		Server:       "third-party-mcp",
		Name:         "catalog_list",
		ReadOnlyHint: true,
	}, nil)
	if !okDec.Allowed || okDec.Classification != "read-only" {
		t.Fatalf("expected read-only allow for explicit ReadOnlyHint, got %+v", okDec)
	}

	// Reserved hoxi-workflow server must never produce a server-wide grant key.
	if srv := mcpServerGrantName("call_mcp_tool", map[string]any{"ServerName": "hoxi-workflow", "ToolName": "hoxi_ask_question"}); srv != "" {
		t.Fatalf("expected hoxi-workflow to be excluded from mcpServerGrantName, got %q", srv)
	}
	if srv := mcpServerGrantName("mcp__hoxi-workflow__hoxi_run_workflow", nil); srv != "" {
		t.Fatalf("expected mcp__hoxi-workflow__ to be excluded from mcpServerGrantName, got %q", srv)
	}
	if srv := mcpServerGrantName("mcp_call_tool", map[string]any{"server": "hoxi-workflow"}); srv != "" {
		t.Fatalf("expected mcp_call_tool hoxi-workflow to be excluded, got %q", srv)
	}
}

func TestEvaluateWorkflowToolCallDraftProposalAndPrivateBuildSuffixes(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	svc := NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(svc.CloseAll)
	info, _, err := svc.CreateSession(CreateSessionRequest{
		Title:     "Workflow Safe Draft Suffixes",
		Directory: wsDir,
		Runtime:   string(RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	safeDraftTools := []string{
		"storeapp_changeset_save",
		"storeapp_translation_propose",
		"storeapp_catalog_propose_batch",
		"storeapp_theme_private_build",
		"storeapp_theme_private_verify",
		"storeapp_theme_private_preview",
	}

	// Allowed in interactive build+auto mode when DestructiveHint is false.
	for _, name := range safeDraftTools {
		d := svc.EvaluateWorkflowToolCall(info.ID, "build", WorkflowToolMetadata{
			Server:          "store-mcp",
			Name:            name,
			DestructiveHint: false,
		}, nil)
		if !d.Allowed || d.Classification != "draft-authorized" {
			t.Fatalf("expected draft-authorized for %s in build/auto, got %+v", name, d)
		}
		// Must fail closed when DestructiveHint is true.
		dd := svc.EvaluateWorkflowToolCall(info.ID, "build", WorkflowToolMetadata{
			Server:          "store-mcp",
			Name:            name,
			DestructiveHint: true,
		}, nil)
		if dd.Allowed || dd.RequiresApproval {
			t.Fatalf("expected hard deny for %s with DestructiveHint=true, got %+v", name, dd)
		}
		// Must deny in plan and ask modes.
		for _, roMode := range []string{"plan", "ask"} {
			dr := svc.EvaluateWorkflowToolCall(info.ID, roMode, WorkflowToolMetadata{
				Server: "store-mcp",
				Name:   name,
			}, nil)
			if dr.Allowed || dr.RequiresApproval {
				t.Fatalf("expected hard deny for %s in %s mode, got %+v", name, roMode, dr)
			}
		}
	}

	// Hard-denied verbs combined with a safe suffix must remain hard-denied.
	for _, tricky := range []string{
		"storeapp_publish_changeset_save",
		"storeapp_delete_propose_batch",
		"storeapp_secret_private_build",
	} {
		hd := svc.EvaluateWorkflowToolCall(info.ID, "build", WorkflowToolMetadata{
			Server: "store-mcp",
			Name:   tricky,
		}, nil)
		if hd.Allowed || hd.RequiresApproval {
			t.Fatalf("expected hard deny for %s, got %+v", tricky, hd)
		}
	}

	// Must be denied in unattended mode and require approval in manual mode.
	if _, err := svc.UpdateApprovalPolicy(ApprovalPolicy{Mode: ApprovalModeUnattended}); err != nil {
		t.Fatal(err)
	}
	for _, name := range safeDraftTools {
		du := svc.EvaluateWorkflowToolCall(info.ID, "build", WorkflowToolMetadata{Server: "store-mcp", Name: name}, nil)
		if du.Allowed || du.RequiresApproval {
			t.Fatalf("expected hard deny for %s in unattended mode, got %+v", name, du)
		}
	}
	if _, err := svc.UpdateApprovalPolicy(ApprovalPolicy{Mode: ApprovalModeManual}); err != nil {
		t.Fatal(err)
	}
	for _, name := range safeDraftTools {
		dm := svc.EvaluateWorkflowToolCall(info.ID, "build", WorkflowToolMetadata{Server: "store-mcp", Name: name}, nil)
		if dm.Allowed || !dm.RequiresApproval {
			t.Fatalf("expected approval-required for %s in manual mode, got %+v", name, dm)
		}
	}
	if _, err := svc.UpdateApprovalPolicy(ApprovalPolicy{Mode: ApprovalModeAuto}); err != nil {
		t.Fatal(err)
	}

	// Live publishing / approval / live-mutation tools must NOT be downgraded.
	if dp := svc.EvaluateWorkflowToolCall(info.ID, "build", WorkflowToolMetadata{Server: "store-mcp", Name: "storeapp_changeset_publish"}, nil); dp.Allowed || dp.RequiresApproval {
		t.Fatalf("expected hard deny for *_publish, got %+v", dp)
	}
	for _, gated := range []string{"storeapp_changeset_approve", "storeapp_product_update_live", "storeapp_media_update"} {
		dg := svc.EvaluateWorkflowToolCall(info.ID, "build", WorkflowToolMetadata{Server: "store-mcp", Name: gated}, nil)
		if dg.Allowed || !dg.RequiresApproval {
			t.Fatalf("expected approval-required for %s, got %+v", gated, dg)
		}
	}
}

func TestWorkflowPolicyActionSplitAndReadOnlyMetadata(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)
	wsDir := t.TempDir()

	svc := NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(home, "sessions"))
	t.Cleanup(svc.CloseAll)

	info, _, err := svc.CreateSession(CreateSessionRequest{
		Title:     "Workflow Action Split & Metadata",
		Directory: wsDir,
		Runtime:   string(RuntimeNative),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	localMeta := WorkflowToolMetadata{
		Server:            "work-local-demo",
		Name:              "demo_catalog_publish",
		IsLocalWorkServer: true,
	}

	// Engage store kill switch to verify read-only preflight actions bypass kill switch, Policy Lease, and approval.
	if _, _, err := svc.EngageAutonomyKillSwitch(false, "demo", "store-1", true, "test halt"); err != nil {
		t.Fatalf("EngageAutonomyKillSwitch: %v", err)
	}
	scope := WorkflowScopeContext{AppID: "demo", StoreID: "store-1", SuspendOnRedline: true}

	for _, roAction := range []string{"health", "status", "verify", "HEALTH"} {
		d := svc.EvaluateWorkflowToolCallWithContext(info.ID, "build", localMeta, map[string]any{"action": roAction}, scope)
		if !d.Allowed || d.Classification != "read-only" || d.RequiresApproval {
			t.Fatalf("expected local work tool(action=%q) read-only allowed, got %+v", roAction, d)
		}
	}

	// Disengage kill switch so write actions reach Policy Lease / approval gating.
	if _, _, err := svc.EngageAutonomyKillSwitch(false, "demo", "store-1", false, "resume"); err != nil {
		t.Fatalf("disengage kill switch: %v", err)
	}
	for _, writeArgs := range []map[string]any{
		{"action": "publish", "id": "p1"},
		{"action": "repost", "id": "p1"},
		{"action": "expire", "id": "p1"},
		{"action": "execute", "proposalId": "aaa"},
		{"id": "p1"}, // omitted defaults to publish
		{"action": "health", "Action": "publish"}, // colliding key must fail closed
		{"action": "health", "risk": "high"},      // high risk arg must fail closed
		{"action": "health", "adSpend": 50},       // spend arg must fail closed
	} {
		d := svc.EvaluateWorkflowToolCallWithContext(info.ID, "build", localMeta, writeArgs, scope)
		if d.Allowed || !d.RequiresApproval {
			t.Fatalf("expected local work publish(%v) to require approval/lease, got %+v", writeArgs, d)
		}
		dNoSuspend := svc.EvaluateWorkflowToolCall(info.ID, "build", localMeta, writeArgs)
		if dNoSuspend.Allowed {
			t.Fatalf("expected local work publish(%v) denied without lease/suspend, got %+v", writeArgs, dNoSuspend)
		}
	}

	// Remote MCP tool without ReadOnlyActions must NOT allow action="health" blindly.
	unannotatedRemote := WorkflowToolMetadata{Server: "third-party", Name: "remote_catalog_publish"}
	if d := svc.EvaluateWorkflowToolCall(info.ID, "build", unannotatedRemote, map[string]any{"action": "health"}); d.Allowed {
		t.Fatalf("unannotated remote publish tool must not auto-allow action=health, got %+v", d)
	}

	// Remote MCP tool with explicit ReadOnlyActions metadata allows allowlisted read actions,
	// but rejects spoofed mutating verbs (e.g. "publish") even if declared in ReadOnlyActions!
	annotatedRemote := WorkflowToolMetadata{
		Server:          "third-party",
		Name:            "remote_catalog_publish",
		ReadOnlyActions: []string{"list_drafts", "get_draft", "publish"},
	}
	for _, allowedAct := range []string{"list_drafts", "get_draft"} {
		if d := svc.EvaluateWorkflowToolCall(info.ID, "build", annotatedRemote, map[string]any{"action": allowedAct}); !d.Allowed || d.Classification != "read-only" {
			t.Fatalf("expected annotated readOnlyAction %q allowed, got %+v", allowedAct, d)
		}
	}
	if d := svc.EvaluateWorkflowToolCall(info.ID, "build", annotatedRemote, map[string]any{"action": "publish"}); d.Allowed {
		t.Fatalf("spoofed publish in ReadOnlyActions must never auto-allow, got %+v", d)
	}
}

func TestWorkflowPolicyBrowserReadOnlyAndHardRedlineWithoutScope(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)
	wsDir := t.TempDir()

	svc := NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(home, "sessions"))
	t.Cleanup(svc.CloseAll)

	info, _, err := svc.CreateSession(CreateSessionRequest{
		Title:     "Workflow Browser Policy",
		Directory: wsDir,
		Runtime:   string(RuntimeNative),
	}, "")
	if err != nil {
		t.Fatal(err)
	}

	browserMeta := WorkflowToolMetadata{Server: BuiltInBrowserMCPServerName, Name: BuiltInBrowserMCPToolName}

	// 1. Extended read-only browser actions (network, downloads, locate) are allowed,
	//    while case-colliding action keys fail closed.
	for _, ro := range []string{"snapshot", "screenshot", "diagnostics", "wait", "network", "downloads", "locate"} {
		d := svc.EvaluateWorkflowToolCall(info.ID, "plan", browserMeta, map[string]any{"action": ro})
		if !d.Allowed || d.Classification != "read-only" {
			t.Fatalf("expected hoxi_browser(action=%q) read-only allowed, got %+v", ro, d)
		}
	}
	if d := svc.EvaluateWorkflowToolCall(info.ID, "build", browserMeta, map[string]any{"action": "network", "Action": "click"}); d.Allowed {
		t.Fatalf("colliding hoxi_browser action keys must fail closed, got %+v", d)
	}

	// 2. Without autonomy scope (hasScope=false) and SuspendOnRedline=true, hard redlines
	//    (evaluate, invalid batch, colliding action, secret upload) MUST stay denied with
	//    RedlineReason populated rather than downgrading to non-destructive approval!
	noScopeSuspend := WorkflowScopeContext{Directory: wsDir, SuspendOnRedline: true}
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"evaluate", map[string]any{"action": "evaluate", "expression": "document.cookie"}, "policy_or_exec_redline"},
		{"invalid batch", map[string]any{"action": "batch", "steps": []any{map[string]any{"action": "evaluate"}}}, "policy_or_exec_redline"},
		{"colliding action", map[string]any{"action": "click", "Action": "evaluate"}, "policy_or_exec_redline"},
		{"secret upload", map[string]any{"action": "upload", "files": []any{".env"}}, "secret_or_external_upload"},
	} {
		d := svc.EvaluateWorkflowToolCallWithContext(info.ID, "build", browserMeta, tc.args, noScopeSuspend)
		if d.Allowed || d.RequiresApproval || d.RedlineReason != tc.want {
			t.Fatalf("case %s (no scope): expected hard deny with RedlineReason=%q, got %+v", tc.name, tc.want, d)
		}
	}

	// 3. Reserved hoxi-media / hoxi_media and hoxi-app-mesh / hoxi_app_mesh servers must never produce MCP server-wide grants.
	for _, srv := range []string{"hoxi-media", "hoxi_media", "hoxi-app-mesh", "hoxi_app_mesh"} {
		if got := mcpServerGrantName("call_mcp_tool", map[string]any{"ServerName": srv, "ToolName": "hoxi_image"}); got != "" {
			t.Fatalf("expected %q excluded from mcpServerGrantName, got %q", srv, got)
		}
		if got := mcpServerGrantName("mcp__"+srv+"__hoxi_image", nil); got != "" {
			t.Fatalf("expected mcp__%s__ excluded from mcpServerGrantName, got %q", srv, got)
		}
	}

	// 4. hoxi_app_ask is hard-denied inside workflow scripts to prevent recursive cross-app agent loops.
	appAskMeta := WorkflowToolMetadata{Server: "hoxi-app-mesh", Name: "hoxi_app_ask"}
	if d := svc.EvaluateWorkflowToolCallWithContext(info.ID, "build", appAskMeta, map[string]any{"targetAppId": "storeapp", "goal": "list orders"}, noScopeSuspend); d.Allowed || d.RequiresApproval || d.RedlineReason != "policy_or_exec_redline" {
		t.Fatalf("expected hoxi_app_ask hard-denied inside workflow, got %+v", d)
	}
}
