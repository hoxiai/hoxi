package runner

import (
	"net/http"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hoxiai/hoxi/internal/runner/shellpolicy"
)

func TestApprovalPolicyPersistsAndValidatesHighRiskExemptions(t *testing.T) {
	t.Parallel()
	storePath := filepath.Join(t.TempDir(), "sessions.json")
	_, srv := newPolicyServer(t, storePath)

	// Invalid exemption must return 400 and never overwrite disk.
	if code, _ := policyRequest(t, srv, http.MethodPut, "", map[string]interface{}{
		"mode":               ApprovalModeAuto,
		"highRiskExemptions": []string{"env_secrets", "nonexistent"},
	}); code != http.StatusBadRequest {
		t.Fatalf("invalid exemption accepted: %d", code)
	}

	// Tunnel cannot enable high-risk exemptions.
	if code, _ := policyRequest(t, srv, http.MethodPut, "tunnel", ApprovalPolicy{
		Mode:               ApprovalModeAuto,
		HighRiskExemptions: []string{shellpolicy.HighRiskExemptionEnvSecrets},
	}); code != http.StatusForbidden {
		t.Fatalf("tunnel PUT highRiskExemptions: %d", code)
	}

	// Valid exemptions persist canonically sorted & deduplicated across restart.
	code, got := policyRequest(t, srv, http.MethodPut, "", ApprovalPolicy{
		Mode: ApprovalModeAuto,
		HighRiskExemptions: []string{
			shellpolicy.HighRiskExemptionPublishDeploy,
			shellpolicy.HighRiskExemptionEnvSecrets,
			shellpolicy.HighRiskExemptionPublishDeploy,
		},
	})
	want := []string{shellpolicy.HighRiskExemptionEnvSecrets, shellpolicy.HighRiskExemptionPublishDeploy}
	if code != http.StatusOK || !got.Exists || !slices.Equal(got.Policy.HighRiskExemptions, want) {
		t.Fatalf("save exemptions: %d %+v", code, got)
	}

	reloaded := NewService(t.TempDir(), nil, nil, storePath)
	if p, exists := reloaded.policy.get(); !exists || !slices.Equal(p.HighRiskExemptions, want) {
		t.Fatalf("reloaded exemptions: exists=%v policy=%+v", exists, p)
	}
}

func TestHighRiskExemptionsHookGateAuditsAndReconciles(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t)
	setTestApprovalPolicy(t, f.svc, ApprovalPolicy{
		Mode:               ApprovalModeAuto,
		HighRiskExemptions: []string{shellpolicy.HighRiskExemptionEnvSecrets},
	})

	// Exempted cat .env auto-approves and audits with source="exemption", destructive=true.
	if d := f.callHook(t, f.payload("cat .env", "", "conv-1")); d.Decision != "auto_approve" {
		t.Fatalf("exempted cat .env: %q (%s)", d.Decision, d.Reason)
	}
	entries := f.svc.audit.list("ses_agy_gate", 10)
	if len(entries) != 1 || entries[0].Source != approvalSourceExemption || !entries[0].Destructive || entries[0].Category != shellpolicy.HighRiskExemptionEnvSecrets {
		t.Fatalf("exemption audit entry: %+v", entries)
	}

	// Unexempted compound command (cat .env && sudo id) must still prompt, then
	// auto-resolve when the user enables privilege_system in Settings.
	events, unsub := f.svc.Subscribe("ses_agy_gate")
	defer unsub()
	result := f.asyncHook(t, f.payload("cat .env && sudo id", "", "conv-1"))
	waitForEvent(t, events, "permission.asked")

	if _, err := f.svc.UpdateApprovalPolicy(ApprovalPolicy{
		Mode: ApprovalModeAuto,
		HighRiskExemptions: []string{
			shellpolicy.HighRiskExemptionEnvSecrets,
			shellpolicy.HighRiskExemptionPrivilegeSystem,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if d := <-result; d.Decision != "auto_approve" {
		t.Fatalf("reconciled compound command: %q (%s)", d.Decision, d.Reason)
	}

	// Non-exemptable structural floor (writing approval-policy.json) must STILL ask even with all exemptions.
	setTestApprovalPolicy(t, f.svc, ApprovalPolicy{
		Mode:               ApprovalModeTrusted,
		HighRiskExemptions: shellpolicy.AllHighRiskExemptions(),
	})
	floorResult := f.asyncHook(t, f.payload("echo '{}' > ~/.hoxi/approval-policy.json", "", "conv-1"))
	id, _ := waitForEvent(t, events, "permission.asked").Properties["id"].(string)
	f.reply(t, id, "reject", "structural floor")
	if d := <-floorResult; d.Decision != "deny" {
		t.Fatalf("structural floor should require confirmation: %q", d.Decision)
	}
}
