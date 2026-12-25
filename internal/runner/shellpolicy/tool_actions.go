package shellpolicy

import (
	"strings"

	datapolicy "github.com/hoxiai/hoxi/internal/dataprofiles/policy"
)

// foldedArgsString returns the single case-insensitively matched value for key
// in args, reporting conflict=true whenever multiple keys match case-insensitively
// (mirroring Go's encoding/json struct binding while failing closed on collisions).
func foldedArgsString(args map[string]interface{}, key string) (val string, conflict bool) {
	if len(args) == 0 {
		return "", false
	}
	matches := 0
	for k, raw := range args {
		if !strings.EqualFold(k, key) {
			continue
		}
		matches++
		if matches > 1 {
			return "", true
		}
		val = firstString(raw)
	}
	return val, false
}

func isMutatingHoxiSchedule(item map[string]interface{}) bool {
	perm := permissionName(item)
	meta := itemMetadata(item)
	toolObj, _ := item["tool"].(map[string]interface{})
	toolName := strings.ToLower(strings.TrimSpace(firstString(meta["tool"], toolObj["name"], firstPattern(item))))
	if perm != "hoxi_schedule" && toolName != "hoxi_schedule" {
		return false
	}
	args := parseToolArgs(meta["args"])
	argAct, actConflict := foldedArgsString(args, "action")
	if actConflict {
		return true
	}
	act := strings.ToLower(strings.TrimSpace(firstString(meta["action"], argAct)))
	return act != "list" && act != "get"
}

func isHoxiBrowserToolAlias(name string) bool {
	switch name {
	case "hoxi_browser", "mcp__hoxi-browser__hoxi_browser", "mcp_hoxi-browser_hoxi_browser", "hoxi-browser__hoxi_browser":
		return true
	default:
		return false
	}
}

func foldedRawArg(args map[string]interface{}, key string) (val interface{}, found bool, conflict bool) {
	if len(args) == 0 {
		return nil, false, false
	}
	matches := 0
	for k, raw := range args {
		if !strings.EqualFold(k, key) {
			continue
		}
		matches++
		if matches > 1 {
			return nil, true, true
		}
		val = raw
		found = true
	}
	return val, found, false
}

func isHoxiBrowserUpload(item map[string]interface{}) bool {
	perm := permissionName(item)
	meta := itemMetadata(item)
	toolObj, _ := item["tool"].(map[string]interface{})
	toolName := strings.ToLower(strings.TrimSpace(firstString(meta["tool"], toolObj["name"], firstPattern(item))))
	args := parseToolArgs(meta["args"])
	isBrowser := isHoxiBrowserToolAlias(perm) || isHoxiBrowserToolAlias(toolName)
	if !isBrowser && toolName == "call_mcp_tool" {
		srv, srvConflict := foldedArgsString(args, "ServerName")
		tn, tnConflict := foldedArgsString(args, "ToolName")
		if srvConflict || tnConflict {
			return true
		}
		if strings.EqualFold(strings.TrimSpace(srv), "hoxi-browser") && strings.EqualFold(strings.TrimSpace(tn), "hoxi_browser") {
			isBrowser = true
			rawInner, hasInner, innerConflict := foldedRawArg(args, "Arguments")
			if innerConflict || !hasInner {
				return true
			}
			inner := parseToolArgs(rawInner)
			if inner == nil {
				return true
			}
			args = inner
		}
	}
	if !isBrowser {
		return false
	}
	argAct, actConflict := foldedArgsString(args, "action")
	if actConflict {
		return true
	}
	act := strings.ToLower(strings.TrimSpace(firstString(meta["action"], argAct)))
	if act == "upload" {
		return true
	}
	for _, pat := range append(stringList(item["patterns"]), stringList(item["pattern"])...) {
		fields := strings.Fields(strings.ToLower(strings.TrimSpace(pat)))
		if len(fields) > 0 && fields[0] == "upload" {
			return true
		}
	}
	return false
}

func hoxiToolsAction(item map[string]interface{}) (bool, string) {
	perm := permissionName(item)
	meta := itemMetadata(item)
	toolObj, _ := item["tool"].(map[string]interface{})
	toolName := strings.ToLower(strings.TrimSpace(firstString(meta["tool"], toolObj["name"], firstPattern(item))))
	if perm != "hoxi_tools" && toolName != "hoxi_tools" && !strings.HasPrefix(toolName, "hoxi_tools_") {
		return false, ""
	}
	if strings.HasPrefix(toolName, "hoxi_tools_") {
		return true, strings.TrimPrefix(toolName, "hoxi_tools_")
	}
	args := parseToolArgs(meta["args"])
	argAct, actConflict := foldedArgsString(args, "action")
	if actConflict {
		return true, "run"
	}
	if act := strings.ToLower(strings.TrimSpace(firstString(meta["action"], argAct))); act != "" {
		return true, act
	}
	for _, pat := range append(stringList(item["patterns"]), stringList(item["pattern"])...) {
		fields := strings.Fields(strings.ToLower(strings.TrimSpace(pat)))
		if len(fields) > 0 && (fields[0] == "discover" || fields[0] == "inspect" || fields[0] == "run") {
			return true, fields[0]
		}
	}
	return true, "run"
}

func isMutatingHoxiData(item map[string]interface{}) bool {
	perm := permissionName(item)
	meta := itemMetadata(item)
	toolObj, _ := item["tool"].(map[string]interface{})
	toolName := strings.ToLower(strings.TrimSpace(firstString(meta["tool"], toolObj["name"], firstPattern(item))))
	if perm != "hoxi_data" && toolName != "hoxi_data" {
		return false
	}
	args := parseToolArgs(meta["args"])
	argAct, actConflict := foldedArgsString(args, "action")
	if actConflict {
		return true
	}
	act := strings.ToLower(strings.TrimSpace(firstString(meta["action"], argAct)))
	in := datapolicy.ActionInput{
		Action:       act,
		AllowOptions: true,
	}
	switch act {
	case "http_request":
		argMethod, methodConflict := foldedArgsString(args, "method")
		if methodConflict {
			return true
		}
		in.Method = firstString(meta["method"], argMethod)
	case "sql_query":
		argQuery, queryConflict := foldedArgsString(args, "query")
		if queryConflict {
			return true
		}
		in.Query = firstString(meta["query"], argQuery)
	case "ssh_exec":
		argCmd, cmdConflict := foldedArgsString(args, "command")
		if cmdConflict {
			return true
		}
		in.Command = firstString(meta["command"], argCmd)
	case "ssh_read_file":
		argPath, pathConflict := foldedArgsString(args, "path")
		if pathConflict {
			return true
		}
		in.Path = firstString(meta["path"], argPath)
	}
	return datapolicy.IsMutatingAction(in)
}
