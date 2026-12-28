package shellpolicy

import (
	"regexp"
	"strings"
)

// Workflow tool policy guard for hoxi_run_workflow across all runtimes
// (direct tool name, mcp__hoxi-workflow__hoxi_run_workflow, Antigravity
// call_mcp_tool, and native mcp_call_tool). Mirrors
// web/src/policy/workflow-tool.js; testdata/permission-request.cases.json keeps
// both ports aligned.

var (
	workflowInternalTokenRe = regexp.MustCompile(`(?i)\b(?:HOXI_WF_TOKEN|HOXI_WF_URL|HOXI_HOOK_TOKEN|_WF_TOKEN|_WF_URL)\b|mcp_config\.json`)
)

func isHoxiWorkflowToolAlias(name string) bool {
	switch name {
	case "hoxi_run_workflow",
		"mcp__hoxi-workflow__hoxi_run_workflow",
		"mcp__hoxi_workflow__hoxi_run_workflow",
		"mcp_hoxi-workflow_hoxi_run_workflow",
		"hoxi-workflow__hoxi_run_workflow":
		return true
	default:
		return false
	}
}

// extractHoxiWorkflowScript identifies a permission request invoking
// hoxi_run_workflow and returns its script body. malformed=true signals a
// colliding/missing/non-string argument that must fail closed as destructive.
func extractHoxiWorkflowScript(item map[string]interface{}) (isWorkflow bool, script string, malformed bool) {
	perm := permissionName(item)
	meta := itemMetadata(item)
	toolObj, _ := item["tool"].(map[string]interface{})
	toolName := strings.ToLower(strings.TrimSpace(firstString(meta["tool"], toolObj["name"], firstPattern(item))))
	args := parseToolArgs(meta["args"])
	direct := false

	if isHoxiWorkflowToolAlias(perm) || isHoxiWorkflowToolAlias(toolName) {
		isWorkflow = true
		direct = true
	} else if toolName == "call_mcp_tool" {
		srv, srvConflict := foldedArgsString(args, "ServerName")
		tn, tnConflict := foldedArgsString(args, "ToolName")
		if srvConflict || tnConflict {
			return true, "", true
		}
		if (strings.EqualFold(strings.TrimSpace(srv), "hoxi-workflow") || strings.EqualFold(strings.TrimSpace(srv), "hoxi_workflow")) &&
			strings.EqualFold(strings.TrimSpace(tn), "hoxi_run_workflow") {
			isWorkflow = true
			rawInner, hasInner, innerConflict := foldedRawArg(args, "Arguments")
			if innerConflict || !hasInner {
				return true, "", true
			}
			inner := parseToolArgs(rawInner)
			if inner == nil {
				return true, "", true
			}
			args = inner
		}
	} else if toolName == "mcp_call_tool" {
		srv, srvConflict := foldedArgsString(args, "server")
		tn, tnConflict := foldedArgsString(args, "tool")
		if srvConflict || tnConflict {
			return true, "", true
		}
		if (strings.EqualFold(strings.TrimSpace(srv), "hoxi-workflow") || strings.EqualFold(strings.TrimSpace(srv), "hoxi_workflow")) &&
			strings.EqualFold(strings.TrimSpace(tn), "hoxi_run_workflow") {
			isWorkflow = true
			rawInner, hasInner, innerConflict := foldedRawArg(args, "arguments")
			if innerConflict || !hasInner {
				return true, "", true
			}
			inner := parseToolArgs(rawInner)
			if inner == nil {
				return true, "", true
			}
			args = inner
		}
	}
	if !isWorkflow {
		return false, "", false
	}
	rawScript, found, conflict := foldedRawArg(args, "script")
	if conflict {
		return true, "", true
	}
	if direct {
		metaScript, metaFound, metaConflict := foldedRawArg(meta, "script")
		if metaConflict {
			return true, "", true
		}
		if found && metaFound {
			s1, ok1 := rawScript.(string)
			s2, ok2 := metaScript.(string)
			if !ok1 || !ok2 || s1 != s2 {
				return true, "", true
			}
		} else if !found && metaFound {
			rawScript = metaScript
			found = true
		}
	}
	if !found {
		return true, "", true
	}
	s, ok := rawScript.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return true, "", true
	}
	return true, s, false
}

// workflowScriptRiskCategory inspects a Python workflow script using Hoxi's
// lexer-backed Python capability judges and returns a non-empty risk category
// whenever the script attempts process execution, direct networking, dynamic
// code loading/reflection, env/credential/home access, destructive filesystem
// operations, internal workflow token access, or secret/protected paths.
func workflowScriptRiskCategory(script string) string {
	if strings.TrimSpace(script) == "" {
		return unattendedCategoryDynamic
	}
	if workflowInternalTokenRe.MatchString(script) {
		return unattendedCategorySecret
	}
	if cat := unattendedInlineCodeCategory("python3", script); cat != "" {
		return cat
	}
	if cat := grantableInlineCodeCategory("python3", script); cat != "" {
		return cat
	}
	return ""
}

// isRiskyWorkflowScript reports whether script exceeds deterministic call_tool
// orchestration and must require explicit human confirmation (and be refused in
// unattended/read-only workflow execution).
func isRiskyWorkflowScript(script string) bool {
	return workflowScriptRiskCategory(script) != ""
}

// isReadOnlyWorkflowScript reports whether a Python workflow script is safe to
// run inside read-only (plan/ask) mode: it must pass workflowScriptRiskCategory
// and Hoxi's lexer-backed read-only Python capability judge (no file/db writes).
func isReadOnlyWorkflowScript(script string) bool {
	if isRiskyWorkflowScript(script) {
		return false
	}
	return readOnlyScriptCategory("python3", script) == ""
}

func isRiskyHoxiWorkflowRequest(item map[string]interface{}) bool {
	isWF, script, malformed := extractHoxiWorkflowScript(item)
	if !isWF {
		return false
	}
	if malformed {
		return true
	}
	return isRiskyWorkflowScript(script)
}
