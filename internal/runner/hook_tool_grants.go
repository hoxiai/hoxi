package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// Session grant key and display summary helpers for hook / MCP / browser tools.

func mcpServerGrantName(tool string, args map[string]interface{}) string {
	lower := strings.ToLower(strings.TrimSpace(tool))
	validServer := func(srv string) string {
		srv = strings.ToLower(strings.TrimSpace(srv))
		if srv == "" || len(srv) > 128 || strings.ContainsAny(srv, " \t\r\n/\\") {
			return ""
		}
		return srv
	}
	isReservedHostMCP := func(srv string) bool {
		return srv == "" || srv == "hoxi-browser" || srv == "hoxi_browser" ||
			srv == "hoxi-computer" || srv == "hoxi_computer" ||
			srv == "hoxi-workflow" || srv == "hoxi_workflow" ||
			srv == "hoxi-media" || srv == "hoxi_media" ||
			srv == "hoxi-app-mesh" || srv == "hoxi_app_mesh" || srv == "hoxi"
	}
	switch lower {
	case "mcp_call_tool", "mcp_list_tools":
		srv := validServer(firstString(args["server"]))
		if isReservedHostMCP(srv) {
			return ""
		}
		return srv
	case "call_mcp_tool", "list_mcp_resources", "read_mcp_resource":
		if hasFoldedKeyCollision(args, "servername") || hasFoldedKeyCollision(args, "server") || hasFoldedKeyCollision(args, "server_name") {
			return ""
		}
		srv := validServer(firstString(foldedStringArg(args, "ServerName"), foldedStringArg(args, "server"), foldedStringArg(args, "server_name")))
		if isReservedHostMCP(srv) {
			return ""
		}
		return srv
	}
	if strings.HasPrefix(lower, "mcp__") {
		rest := strings.TrimPrefix(lower, "mcp__")
		if idx := strings.Index(rest, "__"); idx > 0 && idx+2 < len(rest) {
			srv := validServer(rest[:idx])
			if !isReservedHostMCP(srv) {
				return srv
			}
		}
	}
	return ""
}

func hasFoldedKeyCollision(args map[string]interface{}, target string) bool {
	matches := 0
	for k := range args {
		if strings.EqualFold(strings.TrimSpace(k), target) {
			matches++
			if matches > 1 {
				return true
			}
		}
	}
	return false
}

func isSafeBrowserBatchStepAction(act string) bool {
	switch strings.ToLower(strings.TrimSpace(act)) {
	case "click", "type", "select", "key", "hover", "scroll", "wait":
		return true
	default:
		return false
	}
}

// extractSafeBrowserBatchActions validates a hoxi_browser action="batch" payload
// and returns each step's normalized action name. Fails closed (ok=false) on
// colliding keys, missing/empty/>8 steps, non-object steps, any files field, or
// any step action outside {click, type, select, key, hover, scroll, wait}.
func extractSafeBrowserBatchActions(args map[string]interface{}) ([]string, bool) {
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
		if hasFoldedKeyCollision(m, "action") || hasFoldedKeyCollision(m, "files") {
			return nil, false
		}
		if rawFiles, hasFiles := foldedArg(m, "files"); hasFiles && rawFiles != nil {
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
		if !isSafeBrowserBatchStepAction(norm) {
			return nil, false
		}
		acts = append(acts, norm)
	}
	return acts, true
}

func isHoxiBrowserUploadCall(tool string, args map[string]interface{}) bool {
	if !strings.EqualFold(strings.TrimSpace(tool), "hoxi_browser") {
		return false
	}
	// Fail closed on case-colliding action keys (e.g. {"action":"click","Action":"upload"}).
	if hasFoldedKeyCollision(args, "action") {
		return true
	}
	for k, v := range args {
		if !strings.EqualFold(strings.TrimSpace(k), "action") {
			continue
		}
		act, ok := v.(string)
		if !ok {
			return true
		}
		norm := strings.ToLower(strings.TrimSpace(act))
		if norm == "upload" {
			return true
		}
		if norm == "batch" {
			if _, valid := extractSafeBrowserBatchActions(args); !valid {
				return true
			}
		}
	}
	return false
}

func hoxiBrowserUploadPaths(args map[string]interface{}) []string {
	var paths []string
	for k, v := range args {
		if !strings.EqualFold(strings.TrimSpace(k), "files") || v == nil {
			continue
		}
		paths = append(paths, stringList(v)...)
	}
	return paths
}

func hoxiBrowserGrantGroup(tool string, args map[string]interface{}) string {
	if !strings.EqualFold(strings.TrimSpace(tool), "hoxi_browser") {
		return ""
	}
	if hasFoldedKeyCollision(args, "action") {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(foldedStringArg(args, "action"))) {
	case "navigate", "back", "forward", "reload", "click", "hover", "drag", "type", "select", "key",
		"scroll", "dialog", "tab_new", "tab_select", "tab_close", "close":
		return "interact"
	case "batch":
		if _, ok := extractSafeBrowserBatchActions(args); ok {
			return "interact"
		}
		return ""
	case "evaluate":
		return "evaluate"
	default:
		return ""
	}
}

func hookToolGrantKey(tool string, args map[string]interface{}) string {
	if srv := mcpServerGrantName(tool, args); srv != "" {
		lower := strings.ToLower(strings.TrimSpace(tool))
		if strings.HasPrefix(lower, "mcp__") {
			return "tool:mcp:server:" + srv
		}
		return "tool:" + lower + ":server:" + srv
	}
	if grp := hoxiBrowserGrantGroup(tool, args); grp != "" {
		return "tool:hoxi_browser:" + grp
	}
	raw, _ := json.Marshal(args)
	sum := sha256.Sum256(raw)
	return "tool:" + tool + ":" + hex.EncodeToString(sum[:8])
}

func summarizeToolGrantPattern(tool string, args map[string]interface{}) string {
	if srv := mcpServerGrantName(tool, args); srv != "" {
		lower := strings.ToLower(strings.TrimSpace(tool))
		if strings.HasPrefix(lower, "mcp__") {
			return redactApprovalText("mcp ("+srv+")", 200)
		}
		return redactApprovalText(lower+" ("+srv+")", 200)
	}
	switch hoxiBrowserGrantGroup(tool, args) {
	case "interact":
		return "hoxi_browser (page interaction)"
	case "evaluate":
		return "hoxi_browser (evaluate JS)"
	}
	if len(args) == 0 {
		return tool
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return tool
	}
	return redactApprovalText(tool+" "+string(raw), 200)
}

func summarizeHookToolAction(tool string, args map[string]interface{}) string {
	switch strings.ToLower(strings.TrimSpace(tool)) {
	case "hoxi_browser":
		act := strings.TrimSpace(foldedStringArg(args, "action"))
		lowerAct := strings.ToLower(act)
		switch lowerAct {
		case "upload":
			if files := hoxiBrowserUploadPaths(args); len(files) > 0 {
				return redactApprovalText("upload "+strings.Join(files, ", "), 120)
			}
			return act
		case "drag":
			src := strings.TrimSpace(foldedStringArg(args, "selector"))
			dst := strings.TrimSpace(foldedStringArg(args, "targetSelector"))
			if src != "" && dst != "" {
				return redactApprovalText("drag "+src+" -> "+dst, 120)
			}
		case "dialog":
			if v, ok := foldedArg(args, "accept"); ok {
				if b, ok := v.(bool); ok && b {
					return "dialog accept"
				}
				return "dialog dismiss"
			}
		case "batch":
			if acts, ok := extractSafeBrowserBatchActions(args); ok && len(acts) > 0 {
				return redactApprovalText(fmt.Sprintf("batch (%d steps: %s)", len(acts), strings.Join(acts, ", ")), 120)
			}
			return act
		}
		target := firstNonEmptyStr(firstString(args["url"], args["selector"], args["target"], args["key"], args["tabID"]))
		if act != "" && target != "" {
			return redactApprovalText(act+" "+target, 120)
		}
		return act
	case "hoxi_tools":
		act := strings.TrimSpace(firstString(args["action"]))
		prov := strings.TrimSpace(firstString(args["provider"]))
		ep := strings.TrimSpace(firstString(args["endpoint"], args["query"]))
		return redactApprovalText(strings.TrimSpace(strings.Join([]string{act, prov, ep}, " ")), 120)
	case "hoxi_data":
		act := strings.ToLower(strings.TrimSpace(firstString(args["action"])))
		if act == "http_request" {
			method := firstNonEmptyStr(strings.ToUpper(strings.TrimSpace(firstString(args["method"]))), "GET")
			prof := strings.TrimSpace(firstString(args["profile"]))
			ep := strings.TrimSpace(firstString(args["endpoint"]))
			return redactApprovalText(strings.TrimSpace(strings.Join([]string{method, prof, ep}, " ")), 120)
		}
		return act
	case "hoxi_image", "hoxi_video", "hoxi_speech":
		if out := strings.TrimSpace(firstString(args["outputPath"])); out != "" {
			return redactApprovalText(out, 120)
		}
		return redactApprovalText(strings.TrimSpace(firstNonEmptyStr(firstString(args["prompt"]), firstString(args["text"]))), 80)
	default:
		return ""
	}
}
