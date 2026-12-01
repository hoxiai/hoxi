package shellpolicy

import (
	"testing"

	"github.com/hoxiai/hoxi/internal/sandbox"
)

const multiRepoStatusCommand = `echo "=== SAAS WORKSPACE REPOS ==="
for d in . site/themes/shopark site/build site/open-build plugins/app/Saas plugins/app/Open open-site; do
  if [ -d "$d/.git" ]; then
    echo "--- $d ---"
    git -C "$d" status -sb
    git -C "$d" log -n 5 --format="%h %ci %s"
    echo "remote HEAD:"
    git -C "$d" log --oneline origin/main..HEAD 2>/dev/null | sed 's/^/  ahead: /'
    git -C "$d" log --oneline HEAD..origin/main 2>/dev/null | sed 's/^/  behind: /'
  else
    echo "--- $d (not a git repo or missing) ---"
  fi
done

echo "=== APAY CORE ==="
if [ -d "../apay/.git" ]; then
  git -C ../apay status -sb
  git -C ../apay log -n 5 --format="%h %ci %s"
  git -C ../apay log --oneline origin/main..HEAD 2>/dev/null | sed 's/^/  ahead: /'
fi`

func TestConstResultAllowsSafeGitMarkerExistenceTests(t *testing.T) {
	worktree := t.TempDir()
	reqItem := map[string]interface{}{
		"permission": "bash",
		"patterns":   []string{multiRepoStatusCommand},
		"metadata":   map[string]interface{}{"command": multiRepoStatusCommand},
	}

	if _, status := concretizeLiterals(multiRepoStatusCommand); status != constApplied {
		t.Fatalf("expected constApplied for multiRepoStatusCommand, got %d", status)
	}

	autoPol := (ApprovalPolicy{Mode: ApprovalModeAuto}).Normalized()
	trustedPol := (ApprovalPolicy{Mode: ApprovalModeTrusted}).Normalized()
	trustedAll9 := (ApprovalPolicy{
		Mode:               ApprovalModeTrusted,
		HighRiskExemptions: AllHighRiskExemptions(),
	}).Normalized()
	smartPol := (ApprovalPolicy{Mode: ApprovalModeSmart}).Normalized()

	for name, pol := range map[string]ApprovalPolicy{
		"auto":         autoPol,
		"trusted":      trustedPol,
		"trusted+all9": trustedAll9,
	} {
		approved, _, _ := approvalDecisionIsolatedWithScope(reqItem, pol, nil, worktree, false, sandbox.PathScope{})
		if !approved {
			t.Errorf("%s mode should approve read-only multi-repo git status loop without prompting", name)
		}
	}

	// Smart mode still prompts because loops / sibling `../apay` are outside its read-only command allowlist.
	if approved, _, _ := approvalDecisionIsolatedWithScope(reqItem, smartPol, nil, worktree, false, sandbox.PathScope{}); approved {
		t.Errorf("smart mode must still prompt for multi-repo loop with sibling ../apay")
	}

	allowCases := []string{
		`for d in . sub; do if [ -d "$d/.git" ]; then git -C "$d" status -sb; fi; done`,
		`for d in . sub; do if [ -e "$d/.git" ]; then git -C "$d" status -sb; fi; done`,
		`for d in . sub; do if [ -f "$d/.git" ]; then git -C "$d" status -sb; fi; done`,
		`for d in . sub; do if [ ! -d "$d/.git" ]; then echo missing; fi; done`,
		`for d in . sub; do if ! [ -d "$d/.git" ]; then echo missing; fi; done`,
		`for d in . sub; do if [ -d "$d/.git" -o -f "$d/.git" ]; then git -C "$d" status -sb; fi; done`,
		`for d in . sub; do if test -d "$d/.git"; then git -C "$d" status -sb; fi; done`,
		`for d in . sub; do if [[ -d "$d/.git" ]]; then git -C "$d" status -sb; fi; done`,
		`for d in . sub; do if [[ -d "$d/.git" || -f "$d/.git" ]]; then git -C "$d" status -sb; fi; done`,
		`for d in . sub; do [ -d "$d/.git" ] 2>/dev/null && git -C "$d" status -sb; done`,
		`BRANCH=main; if [ -d "../apay/.git" ]; then git -C ../apay log --oneline origin/$BRANCH..HEAD; fi`,
		`for d in /repo/.hoxi/worktrees/ses/a /repo/.hoxi/worktrees/ses/b; do [ -d "$d/.git" ] && git -C "$d" status -sb; done`,
	}
	for _, cmd := range allowCases {
		if _, status := concretizeLiterals(cmd); status != constApplied {
			t.Errorf("expected constApplied for %q, got %d", cmd, status)
		}
		item := map[string]interface{}{
			"permission": "bash",
			"patterns":   []string{cmd},
			"metadata":   map[string]interface{}{"command": cmd},
		}
		if approved, _, _ := approvalDecisionIsolatedWithScope(item, trustedPol, nil, worktree, false, sandbox.PathScope{}); !approved {
			t.Errorf("trusted mode should approve %q", cmd)
		}
	}
}

func TestConstResultRejectsGitMarkerTestBypasses(t *testing.T) {
	worktree := t.TempDir()
	trustedAll9 := (ApprovalPolicy{
		Mode:               ApprovalModeTrusted,
		HighRiskExemptions: AllHighRiskExemptions(),
	}).Normalized()

	secretCases := []string{
		`for d in . sub; do [ -d "$d/.git" ] > .git/config; done`,
		`for d in . sub; do [ -d "$d/.git" ]>/tmp/out; done`,
		`for d in . sub; do [ -d "$d/.git" ] < .env; done`,
		`for d in . sub; do [ -d "$d/.git" -a -f "$d/.env" ]; done`,
		`for d in . sub; do [ -d "$d/.git/hooks" ]; done`,
		`for d in . sub; do [ -f "$d/.git/config" ]; done`,
		`for d in . sub; do [ -d "/etc/.git" ]; done`,
		`for d in . sub; do [ -d "/tmp/../etc/.git" ]; done`,
		`for d in . sub; do [ -d "/etc/../tmp/.git" ]; done`,
		`for d in . sub; do [ -d "~/.ssh/.git" ]; done`,
		`for d in . sub; do [ -d ".hoxi/.git" ]; done`,
		`for d in . sub; do [ -d ".hoxi/../.git" ]; done`,
		`for d in . sub; do [ -d ".git/.git" ]; done`,
		`for d in . sub; do [ -d "/.git" ]; done`,
		`for d in . sub; do [ -d "~/.git" ]; done`,
		`for d in . sub; do [ -d "C:\\Windows\\System32\\.git" ]; done`,
		`for d in . sub; do [ -d 'C:\Windows\System32\.git' ]; done`,
		`for d in . sub; do [ -d "C:/Windows/System32/.git" ]; done`,
		`for d in . sub; do [ -d "C:\\Users\\u\\.ssh\\.git" ]; done`,
		`for d in . sub; do [ -d "C:/.git" ]; done`,
		`for d in . sub; do [ foo = -d "$d/.git" ]; done`,
		`for d in . sub; do [[ -d "$d/.git" && $(cat .env) ]]; done`,
		`for d in . sub; do [[ -d "$d/.git" || -f "$d/.env" ]]; done`,
		`for d in . sub; do [[ -d "$d/.git" ]] > .git/config; done`,
		`for d in . sub; do [[ -d "$d/.git" || -f "$d/.git" ]] > /tmp/out; done`,
		`for d in . sub; do [[ -d "$d/.git" || -f "$d/.git" ]] > .git/config; done`,
		`for d in . sub; do [ -d "$d/.git" ] && rm -rf "$d/.git"; done`,
		`for d in . sub; do [ -d "$d/.git" ] && echo hi > "$d/.git/hooks/pre-commit"; done`,
		`for d in . sub; do [ -d "$d/.git" ] && bash "$d/.git/hooks/pre-commit.sh"; done`,
		`for d in . sub; do [ -d "$d/.git" ] && (cd "$d/.git" && ls); done`,
		`for d in . sub; do [ -d "$d/.git" ] && cat "$d/.git/config"; done`,
		`D=.git; if [ -d "$D" ]; then echo ok; fi`,
		`for d in . sub; do [ -d "/repo/.hoxi/worktrees/ses/../../.hoxi/.git" ]; done`,
	}
	for _, cmd := range secretCases {
		if _, status := concretizeLiterals(cmd); status != constSecret {
			t.Errorf("expected constSecret for bypass %q, got %d", cmd, status)
		}
	}

	if isSafeGitMarkerPath(`./\.git`) {
		t.Errorf("isSafeGitMarkerPath must reject POSIX backslash-obfuscated .git")
	}

	nonExemptableBypasses := []string{
		`for d in . sub; do [ -d "$d/.git" ] > .git/config; done`,
		`for d in . sub; do [ -d "$d/.git" ] && echo hi > "$d/.git/hooks/pre-commit"; done`,
		`for d in . sub; do [ -d "$d/.git" ] && rm -rf "$d/.git"; done`,
		`for d in . sub; do [ -d "$d/.git" ] && bash "$d/.git/hooks/pre-commit.sh"; done`,
		`for d in . sub; do [ -d "$d/.git" ] && (cd "$d/.git" && ls); done`,
	}
	for _, cmd := range nonExemptableBypasses {
		item := map[string]interface{}{
			"permission": "bash",
			"patterns":   []string{cmd},
			"metadata":   map[string]interface{}{"command": cmd},
		}
		if approved, _, _ := approvalDecisionIsolatedWithScope(item, trustedAll9, nil, worktree, false, sandbox.PathScope{}); approved {
			t.Errorf("trusted+all9 must reject protected bypass %q", cmd)
		}
	}
}
