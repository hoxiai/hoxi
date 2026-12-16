package shellpolicy

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestDevelopmentCommandFixture(t *testing.T) {
	var cases []struct{ Command, Kind, Exe, Action string }
	raw, err := os.ReadFile("testdata/development-command.cases.json")
	if err != nil || json.Unmarshal(raw, &cases) != nil || len(cases) == 0 {
		t.Fatal("missing development cases")
	}
	for _, tc := range cases {
		c, ok := ParseDevelopmentCommand(tc.Command)
		if ok != (tc.Kind != "") || c.Kind != tc.Kind || c.Executable != tc.Exe || c.Action != tc.Action {
			t.Errorf("parse %q: %+v", tc.Command, c)
		}
		for _, mode := range []string{ApprovalModeTrusted, ApprovalModeAuto, ApprovalModeManual, ApprovalModeSmart, ApprovalModeUnattended} {
			p := ApprovalPolicy{Mode: mode, HighRiskExemptions: AllHighRiskExemptions()}
			reason, candidate := CommandPromptReason(tc.Command, "/repo", p, nil)
			if (candidate.Kind != "") != (tc.Kind != "" && (mode == ApprovalModeTrusted || mode == ApprovalModeAuto)) {
				t.Errorf("%s: %q: %s %+v", mode, tc.Command, reason, candidate)
			}
			if tc.Kind != "" && mode == ApprovalModeTrusted && ApprovalAutoApproves(map[string]any{"permission": "bash", "metadata": map[string]any{"command": tc.Command}}, p, nil, "/repo") {
				t.Errorf("%q: global exemptions must not imply approval", tc.Command)
			}
		}
	}
}

func TestCommandPromptReasonKeepsSpecificRisks(t *testing.T) {
	p := ApprovalPolicy{Mode: ApprovalModeTrusted, HighRiskExemptions: AllHighRiskExemptions()}
	for _, rules := range []map[string]any{nil, {"bash": "deny"}} {
		reason, offer := CommandPromptReason(`sdk=tools/sdk; "$sdk/bin/flutter" test; cat .env`, "/repo", p, rules)
		if !strings.Contains(reason, "env_secrets") || offer.Kind != "" {
			t.Errorf("lost credential risk: %q %+v", reason, offer)
		}
	}
}
