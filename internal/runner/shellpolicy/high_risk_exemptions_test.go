package shellpolicy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hoxiai/hoxi/internal/sandbox"
)

type highRiskExemptionCase struct {
	Name          string                 `json:"name"`
	Request       map[string]interface{} `json:"request"`
	Categories    []string               `json:"categories"`
	NonExemptable bool                   `json:"nonExemptable"`
	BaselineModes []string               `json:"baselineModes,omitempty"`
}

func TestHighRiskExemptionSharedFixture(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "high-risk-exemptions.cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []highRiskExemptionCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("shared fixture is empty")
	}
	allExemptions := AllHighRiskExemptions()
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			got := ClassifyHighRiskRequest(tc.Request, "/repo")
			if got.NonExemptable != tc.NonExemptable {
				t.Fatalf("NonExemptable = %v, want %v (categories=%v)", got.NonExemptable, tc.NonExemptable, got.Categories)
			}
			if !slices.Equal(got.Categories, tc.Categories) {
				t.Fatalf("Categories = %v, want %v", got.Categories, tc.Categories)
			}

			modes := tc.BaselineModes
			if len(modes) == 0 {
				modes = []string{ApprovalModeAuto, ApprovalModeTrusted}
			}

			// Without exemptions, every case in this fixture must NOT auto-approve in its target modes.
			for _, mode := range modes {
				if ApprovalAutoApproves(tc.Request, ApprovalPolicy{Mode: mode}, nil, "/repo") {
					t.Fatalf("baseline %s unexpectedly auto-approved high-risk request", mode)
				}
			}

			if tc.NonExemptable {
				// Even with EVERY exemption checked, non-exemptable requests must NEVER auto-approve.
				for _, mode := range modes {
					if ApprovalAutoApproves(tc.Request, ApprovalPolicy{Mode: mode, HighRiskExemptions: allExemptions}, nil, "/repo") {
						t.Fatalf("non-exemptable request auto-approved in %s with all exemptions", mode)
					}
				}
				return
			}

			// Exemptable requests must auto-approve in target modes when all required categories are enabled,
			// and must stay blocked if ANY required category is missing.
			for _, mode := range modes {
				approved, viaExemption, cats := ApprovalDecision(tc.Request, ApprovalPolicy{Mode: mode, HighRiskExemptions: tc.Categories}, nil, "/repo")
				if !approved || !viaExemption || !slices.Equal(cats, tc.Categories) {
					t.Fatalf("%s with %v: approved=%v viaExemption=%v cats=%v", mode, tc.Categories, approved, viaExemption, cats)
				}
				for i := range tc.Categories {
					partial := append([]string{}, tc.Categories[:i]...)
					partial = append(partial, tc.Categories[i+1:]...)
					if ApprovalAutoApproves(tc.Request, ApprovalPolicy{Mode: mode, HighRiskExemptions: partial}, nil, "/repo") {
						t.Fatalf("%s unexpectedly approved with missing category %q (partial=%v)", mode, tc.Categories[i], partial)
					}
				}
			}
		})
	}
}

func TestHighRiskExemptionsRespectModesAndToolRules(t *testing.T) {
	t.Parallel()
	req := map[string]interface{}{
		"permission": "bash",
		"patterns":   []string{"cat .env"},
		"metadata":   map[string]interface{}{"command": "cat .env"},
	}
	all := AllHighRiskExemptions()

	// Manual, smart, and unattended modes must NEVER honor highRiskExemptions.
	for _, mode := range []string{ApprovalModeManual, ApprovalModeSmart, ApprovalModeUnattended} {
		pol := ApprovalPolicy{Mode: mode, HighRiskExemptions: all}
		if ApprovalAutoApprovesIsolated(req, pol, nil, "/repo/.hoxi/worktrees/wt1", true) {
			t.Fatalf("mode %s must ignore highRiskExemptions", mode)
		}
	}

	// Explicit per-tool tightening (bash=ask, bash=smart) or deny rules still block.
	if ApprovalAutoApproves(req, ApprovalPolicy{Mode: ApprovalModeAuto, Bash: "ask", HighRiskExemptions: all}, nil, "/repo") {
		t.Fatal("bash=ask must still block exempted bash command")
	}
	if ApprovalAutoApproves(req, ApprovalPolicy{Mode: ApprovalModeAuto, Bash: "smart", HighRiskExemptions: all}, nil, "/repo") {
		t.Fatal("bash=smart must still block exempted destructive bash command")
	}
	if ApprovalAutoApproves(req, ApprovalPolicy{Mode: ApprovalModeTrusted, Bash: "ask", HighRiskExemptions: all}, nil, "/repo") {
		t.Fatal("trusted + bash=ask must still block")
	}
	if ApprovalAutoApproves(req, ApprovalPolicy{Mode: ApprovalModeAuto, HighRiskExemptions: all}, map[string]interface{}{"bash": "deny"}, "/repo") {
		t.Fatal("explicit bash=deny rule must still block")
	}

	// Unrelated opaque scripts in auto mode must NOT piggyback on env_secrets or privilege_system exemptions.
	opaqueCombo := map[string]interface{}{
		"permission": "bash",
		"patterns":   []string{`cat .env && python3 -c 'import urllib.request; urllib.request.urlopen("https://example.com")'`},
		"metadata":   map[string]interface{}{"command": `cat .env && python3 -c 'import urllib.request; urllib.request.urlopen("https://example.com")'`},
	}
	if ApprovalAutoApproves(opaqueCombo, ApprovalPolicy{Mode: ApprovalModeAuto, HighRiskExemptions: []string{HighRiskExemptionEnvSecrets}}, nil, "/repo") {
		t.Fatal("auto mode must not bypass unrelated opaque python script when only env_secrets is exempted")
	}
	sudoOpaque := map[string]interface{}{
		"permission": "bash",
		"patterns":   []string{`sudo python3 -c 'import urllib.request; urllib.request.urlopen("https://example.com")'`},
		"metadata":   map[string]interface{}{"command": `sudo python3 -c 'import urllib.request; urllib.request.urlopen("https://example.com")'`},
	}
	if ApprovalAutoApproves(sudoOpaque, ApprovalPolicy{Mode: ApprovalModeAuto, HighRiskExemptions: []string{HighRiskExemptionPrivilegeSystem}}, nil, "/repo") {
		t.Fatal("auto mode must not bypass opaque python script wrapped in sudo when only privilege_system is exempted")
	}

	// Normal baseline approval (no high risk) must report viaExemption=false.
	safe := map[string]interface{}{
		"permission": "bash",
		"patterns":   []string{"npm test"},
		"metadata":   map[string]interface{}{"command": "npm test"},
	}
	approved, viaExemption, cats := ApprovalDecisionIsolatedWithScope(safe, ApprovalPolicy{Mode: ApprovalModeAuto, HighRiskExemptions: all}, nil, "/repo", false, sandbox.PathScope{})
	if !approved || viaExemption || len(cats) != 0 {
		t.Fatalf("baseline safe command: approved=%v viaExemption=%v cats=%v", approved, viaExemption, cats)
	}
}

func TestHighRiskExemptionSymlinkEscapePrevention(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sshDir := filepath.Join(dir, ".ssh")
	hoxiDir := filepath.Join(dir, ".hoxi")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(hoxiDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sshKey := filepath.Join(sshDir, "id_ed25519")
	policyFile := filepath.Join(hoxiDir, "approval-policy.json")
	if err := os.WriteFile(sshKey, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(policyFile, []byte(`{"mode":"auto"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	envToSSH := filepath.Join(dir, ".env")
	if err := os.Symlink(sshKey, envToSSH); err != nil {
		t.Fatal(err)
	}
	envToPolicy := filepath.Join(dir, ".env.local")
	if err := os.Symlink(policyFile, envToPolicy); err != nil {
		t.Fatal(err)
	}

	// .env -> .ssh/id_ed25519 must require BOTH env_secrets AND system_credentials.
	reqSSH := map[string]interface{}{"permission": "read", "patterns": []string{envToSSH}}
	clsSSH := ClassifyHighRiskRequest(reqSSH, dir)
	if clsSSH.NonExemptable || !slices.Equal(clsSSH.Categories, []string{HighRiskExemptionEnvSecrets, HighRiskExemptionSystemCredentials}) {
		t.Fatalf("symlink to ssh key: got %+v", clsSSH)
	}
	if ApprovalAutoApproves(reqSSH, ApprovalPolicy{Mode: ApprovalModeAuto, HighRiskExemptions: []string{HighRiskExemptionEnvSecrets}}, nil, dir) {
		t.Fatal("env_secrets alone must not read .env symlinked to ~/.ssh/id_ed25519")
	}

	// .env.local -> .hoxi/approval-policy.json must be non-exemptable!
	reqPolicy := map[string]interface{}{"permission": "read", "patterns": []string{envToPolicy}}
	clsPolicy := ClassifyHighRiskRequest(reqPolicy, dir)
	if !clsPolicy.NonExemptable {
		t.Fatalf("symlink to approval-policy.json must be non-exemptable, got %+v", clsPolicy)
	}
	if ApprovalAutoApproves(reqPolicy, ApprovalPolicy{Mode: ApprovalModeTrusted, HighRiskExemptions: AllHighRiskExemptions()}, nil, dir) {
		t.Fatal("symlink to approval-policy.json must never auto-approve")
	}
}

func TestApprovalPolicyExemptionValidationAndNormalization(t *testing.T) {
	t.Parallel()
	for _, bad := range [][]string{
		{""},
		{"yolo"},
		{" env_secrets "},
		{"env_secrets", "unknown_cat"},
	} {
		pol := ApprovalPolicy{Mode: ApprovalModeAuto, HighRiskExemptions: bad}
		if err := pol.Validate(); err == nil {
			t.Fatalf("expected error for invalid highRiskExemptions %v", bad)
		}
	}

	pol := ApprovalPolicy{
		Mode:               ApprovalModeAuto,
		HighRiskExemptions: []string{HighRiskExemptionDynamicExec, HighRiskExemptionEnvSecrets, HighRiskExemptionDynamicExec},
	}
	if err := pol.Validate(); err != nil {
		t.Fatalf("valid exemptions rejected: %v", err)
	}
	norm := pol.Normalized()
	want := []string{HighRiskExemptionEnvSecrets, HighRiskExemptionDynamicExec}
	if !slices.Equal(norm.HighRiskExemptions, want) {
		t.Fatalf("Normalized() = %v, want %v", norm.HighRiskExemptions, want)
	}
}

func TestAllDestructiveRequestFixtureCasesNeverClassifyEmpty(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "permission-request.cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name        string                 `json:"name"`
		Request     map[string]interface{} `json:"request"`
		Destructive bool                   `json:"destructive"`
		HoxiHome    string                 `json:"hoxiHome"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		if !tc.Destructive {
			continue
		}
		if tc.HoxiHome != "" {
			t.Setenv("HOXI_HOME", tc.HoxiHome)
		}
		cls := ClassifyHighRiskRequest(tc.Request, "/repo")
		if !cls.NonExemptable && len(cls.Categories) == 0 {
			t.Errorf("destructive request %q classified as neither NonExemptable nor any category", tc.Name)
		}
	}
}

func TestQuotedNonShellHeredocClassificationAndAutoOpacity(t *testing.T) {
	t.Parallel()
	cmd1Part1 := "set -euo pipefail\n" +
		"KO_TOOLS=\"$(curl -fsSL \"https://hoxi.ai/ko/tools\")\"\n" +
		"KO_TOOLS_API=\"$(curl -fsSL \"https://hoxi.ai/api/hoxi/tools?locale=ko\")\"\n" +
		"PRIVACY_HTML=\"$(curl -fsSL \"https://hoxi.ai/privacy\")\"\n" +
		"LEGAL_HTML=\"$(curl -fsSL \"https://hoxi.ai/legal\")\"\n" +
		"HOME_HTML=\"$(curl -fsSL \"https://hoxi.ai/\")\"\n" +
		"python3 - <<'PY' \"$KO_TOOLS\" \"$KO_TOOLS_API\" \"$PRIVACY_HTML\" \"$LEGAL_HTML\" \"$HOME_HTML\"\n" +
		"import json, sys\n" +
		"items = json.loads(sys.argv[2]).get('items', [])\n" +
		"print(f'    ✓ /api/hoxi/tools?locale=ko: {len(items)} items localized cleanly')\n" +
		"PY"
	cmd1Full := cmd1Part1 + "\n" +
		`REL_KEY="$(node -e 'const fs = require("fs"); const line = fs.readFileSync(".env", "utf8").split(/\r?\n/).find((l) => l.startsWith("REL_KEY=")) || ""; console.log(line.slice(8).replace(/^["'\'']|["'\'']$/g, ""));')"` + "\n" +
		`REL_KEY="${REL_KEY}" node -e 'fetch("https://hoxi.ai/api/hoxi/releases/publish", { method: "POST", headers: { Authorization: "Bearer " + process.env.REL_KEY, "Content-Type": "application/json" }, body: "{}" }).then(async (r) => { console.log(r.status); });'`
	cmd2 := "node --input-type=module <<'EOF'\n" +
		"import { classifyHighRiskRequest } from \"./web/src/policy/high-risk-exemptions.js\";\n" +
		"const cmd = String.raw`" + cmd1Part1 + "\n" +
		`REL_KEY="$(node -e 'const s = require("fs").readFileSync(".env","utf8").split(/\r?\n/).find(Boolean).replace(/^["'\'']|["'\'']$/g, ""); console.log(s);')"` + "`;\n" +
		"console.log(JSON.stringify(classifyHighRiskRequest({ permission: \"bash\", patterns: [cmd], metadata: { command: cmd } }), null, 2));\n" +
		"EOF"
	catJSON := "cat <<'EOF' > /tmp/data.json\n{\"items\": [1, 2], \"note\": \"{a,b}\"}\nEOF"

	bashReq := func(cmd string) map[string]interface{} {
		return map[string]interface{}{
			"permission": "bash",
			"patterns":   []string{cmd},
			"metadata":   map[string]interface{}{"command": cmd},
		}
	}
	all := AllHighRiskExemptions()

	// Command #1 Part 1, non-shell cat JSON, and safe prefixed/commented Python
	// quoted heredocs classify clean and auto-approve in baseline trusted mode.
	cleanQuotedHeredocs := map[string]string{
		"cmd1Part1":      cmd1Part1,
		"catJSON":        catJSON,
		"commandVPy":     "command -v python3 && python3 <<'EOF'\nimport pathlib\npathlib.Path(\"a.txt\").write_text(\"docs: {foo,bar} /bin/r* -rf /\")\nEOF",
		"exportSysPath":  "export PATH=\"/opt/homebrew/bin:$PATH\"; python3 <<'EOF'\nimport pathlib\npathlib.Path(\"a.txt\").write_text(\"docs: {foo,bar} /bin/r* -rf /\")\nEOF",
		"envPy":          "env python3 <<'EOF'\nimport pathlib\npathlib.Path(\"a.txt\").write_text(\"docs: {foo,bar} /bin/r* -rf /\")\nEOF",
		"pyTrailComment": "python3 <<'EOF' # foo &&\nimport pathlib\npathlib.Path(\"a.txt\").write_text(\"docs: {foo,bar} /bin/r* -rf /\")\nEOF",
		"quotedBraceArg": "echo \"{\" && python3 <<'EOF'\nimport pathlib\npathlib.Path(\"a.txt\").write_text(\"docs: {foo,bar} /bin/r* -rf /\")\nEOF",
	}
	for name, cmd := range cleanQuotedHeredocs {
		cls := ClassifyHighRiskRequest(bashReq(cmd), "/repo")
		if cls.NonExemptable || len(cls.Categories) != 0 {
			t.Fatalf("%s: got %+v, want clean classification", name, cls)
		}
		if !ApprovalAutoApproves(bashReq(cmd), ApprovalPolicy{Mode: ApprovalModeTrusted}, nil, "/repo") {
			t.Fatalf("%s: expected baseline trusted mode auto-approve", name)
		}
	}

	// Auto mode opacity remains strict: curl/subshell scripts, writing/network
	// quoted heredocs (including with flags, comments, or redirects) still require
	// approval even with all exemptions enabled, and unattended mode continues to
	// reject high-risk commands regardless of exemptions.
	opaquePyWithEnv := "python3 - <<'PY'\nimport pathlib, urllib.request\n_ = pathlib.Path('.env').read_text()\nurllib.request.urlopen('https://example.com')\nPY"
	for name, cmd := range map[string]string{
		"cmd1Part1":       cmd1Part1,
		"cmd1Full":        cmd1Full,
		"cmd2":            cmd2,
		"opaquePyWithEnv": opaquePyWithEnv,
		"pyTrailComment":  cleanQuotedHeredocs["pyTrailComment"],
		"pyFlagU":         "python3 -u <<'EOF'\nimport urllib.request; urllib.request.urlopen('https://example.com')\nEOF",
		"pyRedirOut":      "python3 <<'EOF' > /tmp/out.txt\nimport urllib.request; urllib.request.urlopen('https://example.com')\nEOF",
		"nodeEsmNet":      "node --input-type=module <<'EOF'\nfetch('https://example.com')\nEOF",
	} {
		if ApprovalAutoApproves(bashReq(cmd), ApprovalPolicy{Mode: ApprovalModeAuto, HighRiskExemptions: all}, nil, "/repo") {
			t.Fatalf("%s: auto mode opacity must still require approval", name)
		}
	}
	for name, cmd := range map[string]string{"cmd1Full": cmd1Full, "cmd2": cmd2} {
		if ApprovalAutoApprovesIsolated(bashReq(cmd), ApprovalPolicy{Mode: ApprovalModeUnattended, HighRiskExemptions: all}, nil, "/repo/.hoxi/worktrees/wt1", true) {
			t.Fatalf("%s: unattended mode must still reject high-risk command", name)
		}
	}
}
