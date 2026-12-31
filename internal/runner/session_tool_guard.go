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

func isValidComputerBatchStepAction(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "click", "drag", "scroll", "type", "key", "focus", "move":
		return true
	default:
		return false
	}
}

func extractComputerBatchActions(args map[string]interface{}) ([]string, bool) {
	if args == nil || hasFoldedKeyCollision(args, "steps") {
		return nil, false
	}
	rawSteps, ok := foldedArg(args, "steps")
	if !ok || rawSteps == nil {
		return nil, false
	}
	var stepMaps []map[string]interface{}
	switch v := rawSteps.(type) {
	case []interface{}:
		if len(v) == 0 || len(v) > 8 {
			return nil, false
		}
		stepMaps = make([]map[string]interface{}, 0, len(v))
		for _, item := range v {
			m, ok := item.(map[string]interface{})
			if !ok || m == nil {
				return nil, false
			}
			stepMaps = append(stepMaps, m)
		}
	case []map[string]interface{}:
		if len(v) == 0 || len(v) > 8 {
			return nil, false
		}
		stepMaps = v
	default:
		return nil, false
	}
	acts := make([]string, 0, len(stepMaps))
	for _, m := range stepMaps {
		if hasFoldedKeyCollision(m, "action") {
			return nil, false
		}
		rawAct, hasAct := foldedArg(m, "action")
		if !hasAct {
			return nil, false
		}
		actStr, ok := rawAct.(string)
		if !ok {
			return nil, false
		}
		norm := strings.ToLower(strings.TrimSpace(actStr))
		if !isValidComputerBatchStepAction(norm) {
			return nil, false
		}
		acts = append(acts, norm)
	}
	return acts, true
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

var readOnlyMCPDeniedTokens = map[string]bool{
	"create": true, "new": true, "add": true, "append": true, "insert": true,
	"upsert": true, "update": true, "edit": true, "modify": true, "mutate": true,
	"patch": true, "set": true, "put": true, "post": true, "save": true,
	"write": true, "delete": true, "remove": true, "drop": true, "purge": true,
	"clear": true, "reset": true, "archive": true, "restore": true,
	"start": true, "stop": true, "restart": true, "cancel": true, "abort": true,
	"kill": true, "close": true, "run": true, "exec": true, "execute": true,
	"trigger": true, "render": true, "generate": true, "build": true,
	"compile": true, "export": true, "import": true, "upload": true,
	"download": true, "publish": true, "unpublish": true, "push": true,
	"pull": true, "sync": true, "submit": true, "send": true, "reply": true,
	"draft": true, "intake": true, "manage": true, "capture": true,
	"localize": true, "resolve": true, "bind": true, "unbind": true,
	"install": true, "uninstall": true, "approve": true, "reject": true,
	"revoke": true, "grant": true, "pay": true, "refund": true, "charge": true,
	"transfer": true, "withdraw": true, "apply": true, "commit": true,
	"deploy": true, "schedule": true, "click": true, "type": true, "open": true,
	"report": true, "track": true, "extract": true, "sample": true,
	"analyze": true, "analyse": true,
}

var readOnlyMCPAllowedTokens = map[string]bool{
	"list": true, "get": true, "read": true, "search": true, "find": true,
	"lookup": true, "query": true, "inspect": true, "describe": true,
	"status": true, "overview": true, "summary": true, "summarize": true,
	"check": true, "diagnose": true, "detect": true, "stats": true,
	"metrics": true, "count": true, "preview": true, "calc": true,
	"calculate": true, "estimate": true, "audit": true, "verify": true,
	"health": true, "ping": true, "diff": true, "show": true, "view": true,
	"info": true, "schema": true, "capabilities": true, "assets": true,
}

func isReadOnlyMCPToolCall(name string, args map[string]interface{}) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" || isHighRiskMCPToolName(lower) {
		return false
	}
	tokens := strings.FieldsFunc(lower, func(r rune) bool {
		return r == '_' || r == '.' || r == '-' || r == '/' || r == ':'
	})
	if len(tokens) == 0 {
		return false
	}
	hasReadVerb := false
	for _, tok := range tokens {
		if readOnlyMCPDeniedTokens[tok] {
			return false
		}
		if readOnlyMCPAllowedTokens[tok] {
			hasReadVerb = true
		}
	}
	if !hasReadVerb {
		return false
	}
	if args != nil {
		if hasFoldedKeyCollision(args, "action") {
			return false
		}
		if act := strings.ToLower(strings.TrimSpace(foldedStringArg(args, "action"))); act != "" {
			if !readOnlyMCPAllowedTokens[act] {
				return false
			}
		}
	}
	return true
}

func extractMCPWrapperArgs(args map[string]interface{}) (map[string]interface{}, bool) {
	if args == nil {
		return nil, true
	}
	if hasFoldedKeyCollision(args, "arguments") {
		return nil, false
	}
	raw, ok := foldedArg(args, "arguments")
	if !ok || raw == nil {
		return nil, true
	}
	m, ok := raw.(map[string]interface{})
	if !ok {
		return nil, false
	}
	return m, true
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
	invalidBuiltInArgs := false
	if browserArgs, matched, valid := unwrapHoxiBrowserMCPCall(toolName, args); matched {
		matchTool = BuiltInBrowserMCPToolName
		if valid {
			effectiveArgs = browserArgs
		} else {
			effectiveArgs = map[string]interface{}{}
			invalidBuiltInArgs = true
		}
	} else if computerArgs, matched, valid := unwrapHoxiComputerMCPCall(toolName, args); matched {
		matchTool = BuiltInComputerMCPToolName
		if valid {
			effectiveArgs = computerArgs
		} else {
			effectiveArgs = map[string]interface{}{}
			invalidBuiltInArgs = true
		}
	}
	actCollision := invalidBuiltInArgs || hasFoldedKeyCollision(effectiveArgs, "action")
	act := ""
	if !actCollision {
		act = strings.ToLower(strings.TrimSpace(foldedStringArg(effectiveArgs, "action")))
	}
	isMCPWrapper := lowerTool == "mcp_call_tool" || lowerTool == "call_mcp_tool"
	mcpTarget := ""
	if isMCPWrapper {
		mcpKeys := []string{"tool", "toolName", "tool_name", "name"}
		for _, k := range mcpKeys {
			if hasFoldedKeyCollision(args, k) {
				return fmt.Sprintf("conflicting MCP tool arguments on %q are disabled for this session", toolName), true
			}
			if val := strings.ToLower(strings.TrimSpace(foldedStringArg(args, k))); val != "" {
				if mcpTarget != "" && mcpTarget != val {
					return fmt.Sprintf("conflicting MCP tool arguments on %q are disabled for this session", toolName), true
				}
				mcpTarget = val
			}
		}
		if strings.HasPrefix(mcpTarget, "mcp__") {
			if idx := strings.LastIndex(mcpTarget, "__"); idx >= 0 && idx+2 < len(mcpTarget) {
				mcpTarget = mcpTarget[idx+2:]
			}
		}
	}

	for _, rule := range rec.DeniedTools {
		r := strings.ToLower(strings.TrimSpace(rule))
		if r == "" {
			continue
		}
		if r == lowerTool || r == matchTool || (mcpTarget != "" && r == mcpTarget) {
			deniedName := toolName
			if mcpTarget != "" && r == mcpTarget {
				deniedName = mcpTarget
			}
			return fmt.Sprintf("tool %q is disabled for this session", deniedName), true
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
			if sub != "" && actCollision {
				return fmt.Sprintf("invalid or colliding action arguments on %q are disabled for this session", toolName), true
			}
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
					return "invalid browser batch action is disabled for this session", true
				}
				for _, sa := range stepActs {
					if sa == sub {
						return fmt.Sprintf("tool action %q:%q inside batch is disabled for this session", toolName, sa), true
					}
				}
			} else if sub != "" && matchedPrefix == "hoxi_computer" && act == "batch" {
				stepActs, ok := extractComputerBatchActions(effectiveArgs)
				if !ok {
					return "invalid computer batch action is disabled for this session", true
				}
				for _, sa := range stepActs {
					if sa == sub {
						return fmt.Sprintf("tool action %q:%q inside batch is disabled for this session", toolName, sa), true
					}
				}
			}
		}
		if r == "mcp:publish" && (isMCPWrapper || strings.HasPrefix(lowerTool, "mcp__")) {
			checkName := lowerTool
			if isMCPWrapper && mcpTarget != "" {
				checkName = mcpTarget
			}
			if isHighRiskMCPToolName(checkName) {
				return fmt.Sprintf("external publication or high-risk MCP tool %q requires desktop owner execution", checkName), true
			}
		}
		if r == "mcp:write" && (isMCPWrapper || strings.HasPrefix(lowerTool, "mcp__")) {
			checkName := matchTool
			checkArgs := args
			if isMCPWrapper {
				if mcpTarget == "" {
					return "MCP tool call missing target tool name is disabled in read-only session", true
				}
				checkName = mcpTarget
				innerArgs, validArgs := extractMCPWrapperArgs(args)
				if !validArgs {
					return fmt.Sprintf("invalid or colliding MCP arguments on %q are disabled in read-only session", checkName), true
				}
				checkArgs = innerArgs
			}
			if !isReadOnlyMCPToolCall(checkName, checkArgs) {
				return fmt.Sprintf("mutating or unverified MCP tool %q is disabled in read-only session", checkName), true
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
	} else if _, hasAct := foldedArg(args, "action"); !hasAct {
		if v, ok := foldedArg(meta, "action"); ok {
			args["action"] = v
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
