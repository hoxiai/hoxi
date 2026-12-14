package shellpolicy

import "strings"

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
	switch act {
	case "list", "test", "ssh_list_forwards":
		return false
	case "http_request":
		argMethod, methodConflict := foldedArgsString(args, "method")
		if methodConflict {
			return true
		}
		method := strings.ToUpper(strings.TrimSpace(firstString(meta["method"], argMethod)))
		return method != "" && method != "GET" && method != "HEAD" && method != "OPTIONS"
	case "sql_query":
		argQuery, queryConflict := foldedArgsString(args, "query")
		if queryConflict {
			return true
		}
		ro, _ := isReadOnlyDataSQLQuery(firstString(meta["query"], argQuery))
		return !ro
	case "ssh_exec":
		argCmd, cmdConflict := foldedArgsString(args, "command")
		if cmdConflict {
			return true
		}
		ro, _ := isReadOnlyDataSSHCommand(firstString(meta["command"], argCmd))
		return !ro
	case "ssh_read_file":
		argPath, pathConflict := foldedArgsString(args, "path")
		if pathConflict {
			return true
		}
		ro, _ := isSafeDataSSHReadPath(firstString(meta["path"], argPath))
		return !ro
	default:
		return true
	}
}
