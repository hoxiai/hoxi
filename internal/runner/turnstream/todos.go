package turnstream

import (
	"encoding/json"
	"strings"
)

// IsTodoWriteToolName reports whether name is a checklist/plan write tool
// emitted by Hoxi native, OpenCode, Claude Code, Gemini CLI, CodeBuddy,
// Codex, or Antigravity.
func IsTodoWriteToolName(name string) bool {
	return isTodoWriteToolName(name)
}

func isTodoWriteToolName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "todowrite", "todo_write", "write_todos", "update_steps", "update_plan":
		return true
	default:
		return false
	}
}

// NormalizeTodoStatus maps runtime-specific checklist step states (such as
// Antigravity's done/skipped/failed) to Hoxi's canonical todo statuses.
func NormalizeTodoStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "completed", "done":
		return "completed"
	case "in_progress", "in-progress", "running":
		return "in_progress"
	case "cancelled", "canceled", "skipped":
		return "cancelled"
	case "failed", "error":
		return "failed"
	default:
		return "pending"
	}
}

// NormalizeRunnerTodos extracts and normalizes checklist items from todo/step
// tool parameters (`steps`, `plan`, `items`, or `todos`) into canonical
// `{content, status, id?, priority?}` maps.
func NormalizeRunnerTodos(rawArgs map[string]interface{}) []map[string]interface{} {
	return normalizeRunnerTodos(rawArgs)
}

func normalizeRunnerTodos(rawArgs map[string]interface{}) []map[string]interface{} {
	if len(rawArgs) == 0 {
		return nil
	}
	// Prefer raw runtime keys (`steps`, `plan`, `items`) over `todos` so
	// merged ACTIVE+DONE updates always reflect the latest step list.
	var rawList interface{}
	for _, key := range []string{"steps", "plan", "items", "todos"} {
		if v, ok := rawArgs[key]; ok && v != nil {
			rawList = v
			break
		}
	}
	if s, ok := rawList.(string); ok {
		if unquoted, ok := decodeAgyStringLiteral(s); ok {
			s = unquoted
		}
		var parsed interface{}
		if json.Unmarshal([]byte(strings.TrimSpace(s)), &parsed) == nil {
			rawList = parsed
		}
	}
	var out []map[string]interface{}
	appendItem := func(m map[string]interface{}) {
		if len(m) == 0 {
			return
		}
		content := strings.TrimSpace(firstString(
			m["content"],
			m["title"],
			m["step"],
			m["description"],
			m["text"],
		))
		if content == "" {
			return
		}
		entry := map[string]interface{}{
			"content": content,
			"status":  NormalizeTodoStatus(firstString(m["status"], m["state"])),
		}
		if id := strings.TrimSpace(firstString(m["id"])); id != "" {
			entry["id"] = id
		}
		if prio := strings.TrimSpace(firstString(m["priority"])); prio != "" {
			entry["priority"] = prio
		}
		out = append(out, entry)
	}
	switch list := rawList.(type) {
	case []interface{}:
		for _, elem := range list {
			if m, ok := elem.(map[string]interface{}); ok {
				appendItem(m)
			}
		}
	case []map[string]interface{}:
		for _, m := range list {
			appendItem(m)
		}
	}
	return out
}
