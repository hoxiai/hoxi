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

	updateMeta := WorkflowToolMetadata{Server: "shopark-mcp", Name: "shopark_product_update"}
	publishMeta := WorkflowToolMetadata{Server: "shopark-mcp", Name: "shopark_product_publish"}
	deleteMeta := WorkflowToolMetadata{Server: "shopark-mcp", Name: "shopark_product_delete"}
	billingMeta := WorkflowToolMetadata{Server: "shopark-mcp", Name: "shopark_billing_charge"}
	destructiveMeta := WorkflowToolMetadata{Server: "shopark-mcp", Name: "shopark_custom_op", DestructiveHint: true}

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
	svc.gate.addToolAlways(info.ID, "tool:call_mcp_tool:server:shopark-mcp", "call_mcp_tool", "call_mcp_tool (shopark-mcp)", "desktop")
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
		"shopark_order_cancel",
		"shopark_order_fulfill",
		"shopark_product_status_set",
		"shopark_product_status_batch_set",
		"shopark_webhook_save",
		"shopark_api_key_create",
		"shopark_customer_ban",
		"query_sql",
	} {
		hd := svc.EvaluateWorkflowToolCall(info.ID, "build", WorkflowToolMetadata{Server: "shopark-mcp", Name: name}, nil)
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
