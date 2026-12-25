package gateway

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/runner"
)

const (
	maxParentBriefRunes          = 2200
	maxParentBriefUserTurns      = 3
	maxParentBriefUserTurnRunes  = 240
	maxParentBriefAssistantRunes = 320
	maxParentBriefTodos          = 8
	maxParentBriefTouchedFiles   = 16
)

// ParentContextBrief returns a compact, read-only summary of the parent
// conversation's recent goals, active checklist, and touched files so
// dynamically spawned background subtasks inherit live context without
// duplicating full transcripts or invoking an LLM.
func (c convoySessions) ParentContextBrief(parentSessionID string) string {
	sid := strings.TrimSpace(parentSessionID)
	if c.runner == nil || sid == "" {
		return ""
	}
	parent, ok := c.runner.Store().Get(sid)
	if !ok || len(parent.Turns) == 0 {
		return ""
	}
	return buildParentContextBrief(parent)
}

func buildParentContextBrief(rec runner.SessionRecord) string {
	var b strings.Builder

	if title := strings.TrimSpace(rec.Title); title != "" && !strings.EqualFold(title, "New Session") {
		fmt.Fprintf(&b, "Parent session: %s", clipBriefRunes(title, 120))
		if mode := strings.TrimSpace(rec.Mode); mode != "" {
			fmt.Fprintf(&b, " (mode: %s)", mode)
		}
		b.WriteByte('\n')
	}

	userSnippets := collectRecentParentUserSnippets(rec.Turns, maxParentBriefUserTurns)
	if len(userSnippets) > 0 {
		b.WriteString("Recent parent requests:\n")
		for _, snippet := range userSnippets {
			fmt.Fprintf(&b, "- %s\n", snippet)
		}
	}

	if progress := latestParentAssistantSnippet(rec.Turns); progress != "" {
		fmt.Fprintf(&b, "Latest parent progress: %s\n", progress)
	}

	todos := latestParentTodoLines(rec.Turns, maxParentBriefTodos)
	if len(todos) > 0 {
		b.WriteString("Parent active checklist:\n")
		for _, line := range todos {
			fmt.Fprintf(&b, "- %s\n", line)
		}
	}

	touched := collectParentTouchedFiles(rec, maxParentBriefTouchedFiles)
	if len(touched) > 0 {
		b.WriteString("Files recently modified by parent session (avoid editing these unless your task explicitly requires it): ")
		b.WriteString(strings.Join(touched, ", "))
		b.WriteByte('\n')
	}

	return clipBriefRunes(strings.TrimSpace(b.String()), maxParentBriefRunes)
}

func collectRecentParentUserSnippets(turns []runner.MessageTurn, limit int) []string {
	if limit <= 0 || len(turns) == 0 {
		return nil
	}
	rev := make([]string, 0, limit)
	for i := len(turns) - 1; i >= 0 && len(rev) < limit; i-- {
		t := turns[i]
		if !strings.EqualFold(strings.TrimSpace(t.Info.Role), "user") {
			continue
		}
		if t.Info.SteerDelivery == "not_delivered" {
			continue
		}
		text := compactBriefText(joinTurnTextParts(t.Parts))
		if text == "" {
			continue
		}
		rev = append(rev, clipBriefRunes(text, maxParentBriefUserTurnRunes))
	}
	for l, r := 0, len(rev)-1; l < r; l, r = l+1, r-1 {
		rev[l], rev[r] = rev[r], rev[l]
	}
	return rev
}

func latestParentAssistantSnippet(turns []runner.MessageTurn) string {
	for i := len(turns) - 1; i >= 0; i-- {
		t := turns[i]
		if !strings.EqualFold(strings.TrimSpace(t.Info.Role), "assistant") {
			continue
		}
		text := compactBriefText(joinTurnTextParts(t.Parts))
		if text != "" {
			return clipBriefRunes(text, maxParentBriefAssistantRunes)
		}
	}
	return ""
}

func joinTurnTextParts(parts []runner.MessagePart) string {
	var chunks []string
	for _, p := range parts {
		if p.Type == "text" && strings.TrimSpace(p.Text) != "" {
			chunks = append(chunks, strings.TrimSpace(p.Text))
		}
	}
	return strings.Join(chunks, "\n")
}

func latestParentTodoLines(turns []runner.MessageTurn, limit int) []string {
	if limit <= 0 {
		return nil
	}
	for i := len(turns) - 1; i >= 0; i-- {
		parts := turns[i].Parts
		for j := len(parts) - 1; j >= 0; j-- {
			p := parts[j]
			if p.Type != "tool" || p.State == nil || !strings.EqualFold(strings.TrimSpace(p.Tool), "todowrite") {
				continue
			}
			rawTodos, ok := p.State.Input["todos"].([]interface{})
			if !ok || len(rawTodos) == 0 {
				continue
			}
			lines := make([]string, 0, min(limit, len(rawTodos)))
			for _, item := range rawTodos {
				m, _ := item.(map[string]interface{})
				if m == nil {
					continue
				}
				content := compactBriefText(strFromAny(m["content"]))
				if content == "" {
					continue
				}
				status := strings.TrimSpace(strFromAny(m["status"]))
				if status == "" {
					status = "pending"
				}
				lines = append(lines, fmt.Sprintf("[%s] %s", status, clipBriefRunes(content, 120)))
				if len(lines) >= limit {
					break
				}
			}
			if len(lines) > 0 {
				return lines
			}
		}
	}
	return nil
}

func collectParentTouchedFiles(rec runner.SessionRecord, limit int) []string {
	if limit <= 0 {
		return nil
	}
	baseDir := strings.TrimSpace(rec.WorktreePath)
	if baseDir == "" {
		baseDir = strings.TrimSpace(rec.ProjectDir)
	}
	seen := make(map[string]bool, limit)
	out := make([]string, 0, limit)
	addPath := func(raw string) {
		p := strings.TrimSpace(raw)
		if p == "" || len(out) >= limit {
			return
		}
		if baseDir != "" && filepath.IsAbs(p) {
			if rel, err := filepath.Rel(baseDir, p); err == nil && rel != "" && !strings.HasPrefix(rel, "..") {
				p = filepath.ToSlash(rel)
			}
		}
		p = filepath.ToSlash(filepath.Clean(p))
		if p == "." || p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}

	for i := len(rec.Turns) - 1; i >= 0 && len(out) < limit; i-- {
		parts := rec.Turns[i].Parts
		for j := len(parts) - 1; j >= 0 && len(out) < limit; j-- {
			p := parts[j]
			if p.Type != "tool" || p.State == nil {
				continue
			}
			tool := strings.ToLower(strings.TrimSpace(p.Tool))
			switch tool {
			case "edit", "write", "edit_file", "write_file", "replace_file_content", "multi_replace_file_content", "delete", "apply_patch", "patch":
			default:
				continue
			}
			for _, key := range []string{"filePath", "file_path", "path", "TargetFile", "targetFile", "filename"} {
				if v := strFromAny(p.State.Input[key]); v != "" {
					addPath(v)
				}
			}
			if files, ok := p.State.Metadata["files"].([]interface{}); ok {
				for _, f := range files {
					if s := strFromAny(f); s != "" {
						addPath(s)
					}
				}
			}
		}
	}
	return out
}

func strFromAny(v interface{}) string {
	s, _ := v.(string)
	return s
}

func compactBriefText(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	return strings.Join(strings.Fields(trimmed), " ")
}

func clipBriefRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}
