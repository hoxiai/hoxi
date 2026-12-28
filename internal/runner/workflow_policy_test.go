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
}
