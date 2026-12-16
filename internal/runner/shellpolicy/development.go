package shellpolicy

import (
	"path"
	"regexp"
	"strings"
)

// DevelopmentCommand is a candidate for a separately confirmed desktop grant,
// NOT a policy allow. No command strings are reconstructed or executed here.
type DevelopmentCommand struct {
	Kind, Executable, Action string
	Targets                  []string
}

// Match the entire original input, including quotes and separators. Only one
// assignment, then one invocation. Never accept arbitrary environment names,
// substitutions, shell wrappers, options with values, redirects or extra steps.
// Keep the lexical part aligned with web/src/policy/development-command.js.
var (
	devCall   = regexp.MustCompile(`^[ \t]*(?:set[ \t]+-(?:e|eu|ue)[ \t]*[;\n][ \t]*)?(sdk|SDK|flutter|FLUTTER|dart|DART|GOROOT|bin|BIN|tool|stage|script|dir)=("(?:\$PWD/)?[A-Za-z0-9_./+-]+"|[A-Za-z0-9_./+-]+)[ \t]*[;\n][ \t]*"\$([A-Za-z]+)(/[A-Za-z0-9_./+-]+)?"((?:[ \t]+[A-Za-z0-9_./+-]+)*)[ \t\n]*$`)
	devRel    = regexp.MustCompile(`^(?:\./)?[A-Za-z0-9_][A-Za-z0-9_.+-]*(?:/[A-Za-z0-9_][A-Za-z0-9_.+-]*)*$`)
	devScript = regexp.MustCompile(`^(?:scripts|tool)/(?:build|check|verify|lint|test)(?:[-_][A-Za-z0-9_-]+)?\.sh$`)
)

func ParseDevelopmentCommand(command string) (DevelopmentCommand, bool) {
	var none DevelopmentCommand
	if len(command) > 4096 {
		return none, false
	}
	m := devCall.FindStringSubmatch(command)
	if m == nil || m[1] != m[3] {
		return none, false
	}
	value := strings.TrimPrefix(strings.Trim(m[2], `"`), "$PWD/")
	if !devRel.MatchString(value) {
		return none, false
	}
	exe := strings.TrimPrefix(value, "./") + m[4]
	if !devRel.MatchString(exe) || !strings.Contains(exe, "/") || strings.Contains(exe, "..") {
		return none, false
	}
	args := strings.Fields(m[5])
	c := DevelopmentCommand{Executable: exe, Kind: "project_sdk"}
	if len(args) == 0 {
		if !devScript.MatchString(exe) {
			return none, false
		}
		c.Kind, c.Action = "project_script", "run"
		return c, true
	}
	if len(args) > 65 {
		return none, false
	}
	base := path.Base(exe)
	c.Action = args[0]
	if c.Action == "--version" || c.Action == "--help" || c.Action == "version" {
		if len(args) != 1 {
			return none, false
		}
		if base != "flutter" && base != "dart" && base != "go" {
			if !strings.HasPrefix(exe, "build/") || strings.Contains(base, ".") || strings.ToLower(base) != base ||
				varDirBlockedBinaryNames[base] || pythonBinaryNameRe.MatchString(base) || strings.HasPrefix(base, "mkfs") {
				return none, false
			}
			c.Kind = "build_probe"
		}
		return c, true
	}
	switch base + ":" + c.Action {
	case "flutter:test", "flutter:analyze", "dart:analyze", "dart:test", "dart:format", "go:test", "go:vet", "go:build":
	default:
		return none, false
	}
	for _, arg := range args[1:] {
		if base == "go" {
			if arg == "-v" || arg == "-race" || arg == "./..." || arg == "." {
				continue
			}
			if !strings.HasPrefix(arg, "./") {
				return none, false
			}
		} else if base == "flutter" && arg == "--no-pub" {
			continue
		}
		if !devRel.MatchString(arg) || strings.Contains(arg, "..") ||
			(base != "go" && !strings.HasSuffix(arg, ".dart")) {
			return none, false
		}
		c.Targets = append(c.Targets, strings.TrimPrefix(arg, "./"))
	}
	if c.Action == "format" && len(c.Targets) == 0 {
		return none, false
	}
	return c, true
}

func DevelopmentRulesAllow(cmd string, rules map[string]any) bool {
	decision, matched := ruleDecision(rules["bash"], []string{strings.TrimSpace(cmd)}, "bash")
	return !matched || decision == "allow"
}

// CommandPromptReason explains a command already routed to manual review. A
// category is not an authorization; only a completely matched devCall may be
// offered, and only if the assigned executable was the sole risk.
func CommandPromptReason(cmd, dir string, pol ApprovalPolicy, rules map[string]any) (string, DevelopmentCommand) {
	var none DevelopmentCommand
	blocked := !DevelopmentRulesAllow(cmd, rules)
	var acc highRiskAccumulator
	classifyBashHighRiskCommand(&acc, cmd, dir)
	otherFloor := acc.nonExemptable
	classifyTrustedDynamicRisk(&acc, cmd, 0)
	if !blocked && acc.floorReason == "dynamic_executable_path" && !otherFloor && len(acc.cats) == 0 &&
		(pol.Mode == ApprovalModeTrusted || pol.Mode == ApprovalModeAuto) && pol.effectiveRule("bash") == "allow" &&
		!isDestructiveCommandStrict(cmd) && !isTrustedHighRiskCommand(cmd, dir) {
		if parsed, ok := ParseDevelopmentCommand(cmd); ok {
			return parsed.Kind, parsed
		}
	}
	var reasons []string
	for _, cat := range acc.finish().Categories {
		if blocked || acc.nonExemptable || !pol.ExemptsHighRisk(cat) {
			reasons = append(reasons, cat)
		}
	}
	if blocked {
		reasons = append(reasons, "command_rule")
	} else if acc.floorReason != "" {
		reasons = append(reasons, acc.floorReason)
	} else if acc.nonExemptable {
		reasons = append(reasons, "structural_floor")
	}
	if len(reasons) > 0 {
		return strings.Join(reasons, ","), none
	}
	if pol.effectiveRule("bash") != "allow" {
		return "mode_policy", none
	}
	if isDestructiveCommandStrict(cmd) || isTrustedHighRiskCommand(cmd, dir) {
		return "structural_floor", none
	}
	if pol.Mode != ApprovalModeTrusted && isOpaqueShellCommandWith(cmd, dir, scriptTrustFor(pol.Mode)) {
		return "opaque_shell", none
	}
	return "mode_policy", none
}
