package runner

import (
	"encoding/json"
	"fmt"
	"strings"
)

const maxSessionDeniedTools = 32

// applyEffectiveSessionPolicy copies inherited path scope, denied tool rules,
// and command sandbox enforcement from an effective session record onto rec.
func applyEffectiveSessionPolicy(rec *SessionRecord, eff SessionRecord) {
	if rec == nil {
		return
	}
	rec.ReadOnlyPaths = eff.ReadOnlyPaths
	rec.WritablePaths = eff.WritablePaths
	rec.WorktreeWritesOnly = eff.WorktreeWritesOnly
	rec.DeniedTools = eff.DeniedTools
	if eff.CommandSandbox {
		rec.CommandSandbox = true
	}
}

func normalizeDeniedTools(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		clean := strings.ToLower(strings.TrimSpace(raw))
		if clean == "" || len(clean) > 96 || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
		if len(out) >= maxSessionDeniedTools {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mergeUniqueToolRules(base, extra []string) []string {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	merged := make([]string, 0, len(base)+len(extra))
	merged = append(merged, base...)
	merged = append(merged, extra...)
	return normalizeDeniedTools(merged)
}

func isReadOnlyBrowserAction(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "snapshot", "screenshot", "diagnostics", "wait", "locate", "network", "downloads", "state", "status", "list":
		return true
	default:
		return false
	}
}

func isReadOnlyScheduleAction(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "list", "get":
		return true
	default:
		return false
	}
}

func isHighRiskMCPToolName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	for _, token := range []string{
		"publish", "unpublish", "delete_remote", "remove_remote",
		"price_override", "update_price", "bulk_delete", "withdraw",
		"payout", "transfer", "oauth", "authorize", "credential",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

// sessionDeniedToolReason reports whether toolName (with optional args) is
// explicitly disallowed for rec by its session-level DeniedTools policy.
func sessionDeniedToolReason(rec SessionRecord, toolName string, args map[string]interface{}) (string, bool) {
	if len(rec.DeniedTools) == 0 {
		return "", false
	}
	lowerTool := strings.ToLower(strings.TrimSpace(toolName))
	if lowerTool == "" {
		return "", false
	}
	matchTool := lowerTool
	if strings.HasPrefix(lowerTool, "mcp__") {
		if idx := strings.LastIndex(lowerTool, "__"); idx >= 0 && idx+2 < len(lowerTool) {
			matchTool = lowerTool[idx+2:]
		}
	}
	effectiveArgs := args
	if browserArgs, matched, valid := unwrapHoxiBrowserMCPCall(toolName, args); matched {
		matchTool = BuiltInBrowserMCPToolName
		if valid {
			effectiveArgs = browserArgs
		} else {
			effectiveArgs = map[string]interface{}{}
		}
	} else if computerArgs, matched, valid := unwrapHoxiComputerMCPCall(toolName, args); matched {
		matchTool = BuiltInComputerMCPToolName
		if valid {
			effectiveArgs = computerArgs
		} else {
			effectiveArgs = map[string]interface{}{}
		}
	}
	act := strings.ToLower(strings.TrimSpace(firstString(effectiveArgs["action"], effectiveArgs["Action"])))
	mcpTarget := strings.ToLower(strings.TrimSpace(firstString(args["tool"], args["toolName"], args["ToolName"], args["name"], args["Name"])))

	for _, rule := range rec.DeniedTools {
		r := strings.ToLower(strings.TrimSpace(rule))
		if r == "" {
			continue
		}
		if r == lowerTool || r == matchTool {
			return fmt.Sprintf("tool %q is disabled for this session", toolName), true
		}
		matchedPrefix := ""
		switch {
		case strings.HasPrefix(r, lowerTool+":"):
			matchedPrefix = lowerTool
		case matchTool != lowerTool && strings.HasPrefix(r, matchTool+":"):
			matchedPrefix = matchTool
		}
		if matchedPrefix != "" {
			sub := strings.TrimPrefix(r, matchedPrefix+":")
			if sub == "write" {
				switch matchedPrefix {
				case "hoxi_browser":
					if !isReadOnlyBrowserAction(act) {
						return fmt.Sprintf("interactive browser action %q is disabled for this session", act), true
					}
				case "hoxi_computer":
					if !isReadOnlyComputerAction(act, effectiveArgs) {
						return fmt.Sprintf("interactive computer action %q is disabled for this session", act), true
					}
				case "hoxi_schedule":
					if !isReadOnlyScheduleAction(act) {
						return fmt.Sprintf("schedule mutation %q is disabled for this session", act), true
					}
				default:
					return fmt.Sprintf("write action %q on %q is disabled for this session", act, toolName), true
				}
			} else if sub != "" && act == sub {
				return fmt.Sprintf("tool action %q:%q is disabled for this session", toolName, act), true
			} else if sub != "" && matchedPrefix == "hoxi_browser" && act == "batch" {
				stepActs, ok := extractSafeBrowserBatchActions(effectiveArgs)
				if !ok {
					return fmt.Sprintf("invalid browser batch action is disabled for this session"), true
				}
				for _, sa := range stepActs {
					if sa == sub {
						return fmt.Sprintf("tool action %q:%q inside batch is disabled for this session", toolName, sa), true
					}
				}
			}
		}
		if r == "mcp:publish" && (lowerTool == "mcp_call_tool" || strings.HasPrefix(lowerTool, "mcp__")) {
			checkName := lowerTool
			if lowerTool == "mcp_call_tool" && mcpTarget != "" {
				checkName = mcpTarget
			}
			if isHighRiskMCPToolName(checkName) {
				return fmt.Sprintf("external publication or high-risk MCP tool %q requires desktop owner execution", checkName), true
			}
		}
	}
	return "", false
}

func sessionOpenCodeDeniedToolReason(rec SessionRecord, item map[string]interface{}) (string, bool) {
	if len(rec.DeniedTools) == 0 || item == nil {
		return "", false
	}
	meta := itemMetadata(item)
	toolObj, _ := item["tool"].(map[string]interface{})
	var args map[string]interface{}
	switch raw := meta["args"].(type) {
	case string:
		if strings.TrimSpace(raw) != "" {
			_ = json.Unmarshal([]byte(raw), &args)
		}
	case map[string]interface{}:
		args = make(map[string]interface{}, len(raw))
		for k, v := range raw {
			args[k] = v
		}
	}
	if args == nil {
		args = make(map[string]interface{}, len(meta))
		for k, v := range meta {
			args[k] = v
		}
	} else if _, hasAct := args["action"]; !hasAct {
		if _, hasCapAct := args["Action"]; !hasCapAct {
			if v, ok := meta["action"]; ok {
				args["action"] = v
			} else if v, ok := meta["Action"]; ok {
				args["Action"] = v
			}
		}
	}
	candidates := []string{
		firstString(meta["tool"], toolObj["name"]),
		permissionName(item),
	}
	for _, pat := range stringList(item["patterns"]) {
		if trimmed := strings.TrimSpace(pat); trimmed != "" && !strings.ContainsAny(trimmed, " \t\n/") {
			candidates = append(candidates, trimmed)
		}
	}
	seen := make(map[string]bool, len(candidates))
	for _, name := range candidates {
		clean := strings.ToLower(strings.TrimSpace(name))
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		if reason, denied := sessionDeniedToolReason(rec, name, args); denied {
			return reason, true
		}
	}
	return "", false
}
