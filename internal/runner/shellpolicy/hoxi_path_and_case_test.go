package shellpolicy

import (
	"path/filepath"
	"testing"
)

func TestProjectHoxiScratchVsGlobalHome(t *testing.T) {
	t.Setenv("HOXI_HOME", filepath.Join(t.TempDir(), "custom-hoxi-home"))

	allowed := []string{
		".hoxi/homepage-preview.png",
		"./.hoxi/alerts-smoke/smoke.mjs",
		"/repo/.hoxi/alerts-smoke/db/sqlite.db",
		"../vpsqc/.hoxi/alerts-smoke/vue-tsc.log",
		"$PWD/.hoxi/automation-pg.XXXXXX",
		"${PWD}/.hoxi/tmp/out.log",
		"/Users/alice/code/myproj/.hoxi/smoke/run.mjs",
		"/Users/alice/code/myproj/.hoxi/worktrees/ses_1/.hoxi/smoke/run.mjs",
	}
	for _, p := range allowed {
		if !isProjectHoxiScratchPath(p) {
			t.Errorf("expected isProjectHoxiScratchPath(%q) = true", p)
		}
		if isSecretFilePath(p) {
			t.Errorf("expected isSecretFilePath(%q) = false", p)
		}
		if isSensitiveExternalPath(p) {
			t.Errorf("expected isSensitiveExternalPath(%q) = false", p)
		}
		if isProtectedRelPath(p) {
			t.Errorf("expected isProtectedRelPath(%q) = false", p)
		}
	}

	blocked := []string{
		".hoxi",
		".hoxi/",
		"~/.hoxi/smoke.mjs",
		"$HOME/.hoxi/smoke.mjs",
		"${HOME}/.hoxi/smoke.mjs",
		"/Users/alice/.hoxi/smoke.mjs",
		"/home/alice/.hoxi/smoke.mjs",
		"/root/.hoxi/smoke.mjs",
		`C:\Users\alice\.hoxi\smoke.mjs`,
		"/etc/.hoxi/smoke.mjs",
		"../.hoxi/smoke.mjs",
		".hoxi/skills/demo/SKILL.md",
		".hoxi/commands/run.md",
		".hoxi/agents/helper.md",
		".hoxi/hooks/pre.sh",
		".hoxi/worktrees/wt1/file.txt",
		".hoxi/sessions/ses_1/turns.jsonl",
		".hoxi/approval-policy.json",
		".hoxi/approval-policy.json.tmp-123",
		".hoxi/models.json",
		".hoxi/hoxi.db-wal",
		".hoxi/config.json",
		".hoxi/smoke/.env",
		".hoxi/smoke/.env.local",
		".hoxi/smoke/server.key",
		".hoxi/smoke/cert.p8",
		".hoxi/smoke/.git/config",
		".hoxi/smoke/hoxi.json",
		".hoxi/smoke/.vscode/settings.json",
		".hoxi/smoke/../approval-policy.json",
		".hoxi/*",
		"/Users/alice/.ssh/.hoxi/worktrees/ses_1/.hoxi/smoke.mjs",
		filepath.Join(hoxiHomeSlashCandidates()[0], "smoke.mjs"),
	}
	for _, p := range blocked {
		if isProjectHoxiScratchPath(p) {
			t.Errorf("expected isProjectHoxiScratchPath(%q) = false", p)
		}
	}
}

func TestTrustedModeFalsePositiveFixesAndBypasses(t *testing.T) {
	checkout := t.TempDir()
	worktree := filepath.Join(checkout, ".hoxi", "worktrees", "ses_case_test")
	trusted := ApprovalPolicy{Mode: ApprovalModeTrusted}
	trustedAllExempt := ApprovalPolicy{Mode: ApprovalModeTrusted, HighRiskExemptions: AllHighRiskExemptions()}
	req := func(cmd string) map[string]interface{} {
		return map[string]interface{}{
			"permission": "bash",
			"patterns":   []string{cmd},
			"metadata":   map[string]interface{}{"command": cmd},
		}
	}

	allowedTrusted := []string{
		// Project .hoxi scratch artifacts in loops and variables (previously constSecret)
		`for f in .hoxi/alerts-smoke/db/sqlite.db .hoxi/alerts-smoke/vue-tsc.log; do ls -ld "$f"; done`,
		`out=../vpsqc/.hoxi/alerts-smoke/vue-tsc.log; echo ok > "$out"`,
		// Inline node/python data string literals with brackets and query strings + external script
		`curl -sS http://127.0.0.1:3000/ | node -e 'console.log("[SSR]", "/api/vpsqc/plans?pageSize=6&inStockOnly=1")' && node .hoxi/alerts-smoke/smoke.mjs`,
		// Direct interpreter quoted heredoc alongside ./verify.sh, `[ ... ]` test, or read-only find
		"./verify.sh && node --input-type=module - <<'NODE'\nconsole.log('[SSR]', '/api/plans?pageSize=1');\nNODE\nrc=$?; if [ \"$rc\" -ne 0 ]; then exit \"$rc\"; fi",
		"PW_MODULE=$(find \"$HOME/.npm/_npx\" -type d -path '*/node_modules/playwright' -prune | sed -n '1p') node <<'JS'\nconsole.log('[ok]', '/api?x=1');\nJS",
		// Remote non-loopback ssh quoted heredoc with Python indexing / SQL count(*)
		"ssh -o BatchMode=yes root@203.0.113.50 \"EXPECTED='abc' python3 -\" <<'PY'\ninfo = {'size': 1}\nprint(info['size'])\nPY",
		"ssh -o BatchMode=yes root@203.0.113.50 'bash -s' <<'REMOTE'\npsql -c 'SELECT count(*) FROM users'\nREMOTE",
		// POSIX case statement with wildcard branch patterns
		"case \"$response\" in\n  *'old'*)\n    echo old\n    ;;\n  *)\n    echo none\n    ;;\nesac",
	}
	for _, cmd := range allowedTrusted {
		if !approvalAutoApproves(req(cmd), trusted, nil, checkout) {
			t.Errorf("trusted mode should auto-approve safe command %q", cmd)
		}
		if !approvalAutoApproves(req(cmd), trustedAllExempt, nil, checkout) {
			t.Errorf("trusted+exemptions mode should auto-approve safe command %q", cmd)
		}
	}

	rejectedBypasses := []string{
		// Project .hoxi protected / state files and global ~/.hoxi
		`for x in a; do cat .hoxi/approval-policy.json; done`,
		`for x in a; do cat ~/.hoxi/foo.txt; done`,
		`for x in a; do cat ../.hoxi/foo.txt; done`,
		`echo x > .hoxi/commands/evil.md`,
		`echo x > .hoxi/agents/evil.md`,
		`echo x > .hoxi/hooks/pre.sh`,
		// Inline script with real destructive payload alongside script exec still caught
		`node -e 'require("child_process").execSync("rm -rf /")' && node .hoxi/smoke.mjs`,
		// Quoted heredoc bypasses (find -exec, cat > x.sh && ./x.sh, post-heredoc script exec, loop + heredoc, loopback ssh, ssh ProxyCommand)
		"find . -exec sh -c id {} \\; ; python3 <<'EOF'\n/bin/r* -rf /\nEOF",
		"cat <<'EOF' > /tmp/x.sh && ./x.sh\n/bin/r* -rf /\nEOF",
		"python3 - <<'EOF' > /tmp/x.sh && /tmp/x.sh\n/bin/r* -rf /\nEOF",
		"python3 - <<'EOF' && node evil.js\n/bin/r* -rf /\nEOF",
		"for i in 1 2; do ./x.sh; python3 - <<'EOF'\n/bin/r* -rf /\nEOF\ndone",
		"ssh localhost bash -s <<'EOF'\n/bin/r* -rf /\nEOF",
		"ssh -o ProxyCommand=id root@203.0.113.50 <<'EOF'\n/bin/r* -rf /\nEOF",
		// POSIX case statement bypasses
		"case \"$x\" in\n  *)\n    /bin/r* -rf /\n    ;;\nesac",
		"case \"$x\" in\n  *)\n    sudo rm -rf /\n    ;;\nesac",
		"case \"$(/bin/r* -rf /)\" in *) echo ok;; esac",
		"echo hi; *) /bin/r* -rf /",
		"case \"$x\" in a) echo ok; *) /bin/r*;; esac",
		"(rm -rf /); case \"$x\" in *) :;; esac",
	}
	for _, cmd := range rejectedBypasses {
		if approvalAutoApproves(req(cmd), trusted, nil, checkout) {
			t.Errorf("trusted mode must reject bypass %q in local checkout", cmd)
		}
		if approvalAutoApproves(req(cmd), trusted, nil, worktree) {
			t.Errorf("trusted mode must reject bypass %q in isolated worktree", cmd)
		}
		if approvalAutoApproves(req(cmd), trustedAllExempt, nil, checkout) {
			t.Errorf("trusted+all-exemptions must still reject structural bypass %q", cmd)
		}
	}
}
