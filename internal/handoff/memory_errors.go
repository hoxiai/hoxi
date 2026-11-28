package handoff

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	maxHandoffErrorEntries = 8
	maxHandoffTargetRunes  = 64
	maxHandoffExcerptRunes = 160
)

type handoffErrorRecord struct {
	key        string
	tool       string
	target     string
	excerpt    string
	resolution string
}

// extractHandoffErrorFixLines scans normalized turns for tool errors and pairs
// each failure with any subsequent recovery (edits and/or successful re-runs),
// returning bounded Markdown list items for section 5 of handoff memory.
func extractHandoffErrorFixLines(turns []NormalizedTurn) []string {
	var records []handoffErrorRecord
	indexByKey := make(map[string]int)

	for ti, turn := range turns {
		for ji, tc := range turn.Tools {
			if !isHandoffToolError(tc) {
				continue
			}
			tool := firstNonEmpty(strings.TrimSpace(tc.Tool), strings.TrimSpace(tc.Title), "tool")
			target := handoffToolTarget(tc)
			excerpt := extractHandoffErrorExcerpt(tc.Output, maxHandoffExcerptRunes)
			resolution := findHandoffErrorResolution(turns, ti, ji, tool, target)

			key := strings.ToLower(tool) + "\x00" + target + "\x00" + excerpt
			rec := handoffErrorRecord{
				key:        key,
				tool:       tool,
				target:     target,
				excerpt:    excerpt,
				resolution: resolution,
			}
			if prevIdx, exists := indexByKey[key]; exists {
				records[prevIdx] = rec
				continue
			}
			indexByKey[key] = len(records)
			records = append(records, rec)
		}
	}

	if len(records) == 0 {
		return []string{"- No tool errors recorded in imported turns."}
	}

	var lines []string
	if len(records) > maxHandoffErrorEntries {
		omitted := len(records) - maxHandoffErrorEntries
		lines = append(lines, fmt.Sprintf("- (... %d earlier tool error(s) omitted)", omitted))
		records = records[len(records)-maxHandoffErrorEntries:]
	}

	for _, rec := range records {
		ref := formatHandoffToolRef(rec.tool, rec.target)
		if rec.resolution != "" {
			lines = append(lines, fmt.Sprintf("- Error: %s — %s | Fix: %s", ref, rec.excerpt, rec.resolution))
		} else {
			lines = append(lines, fmt.Sprintf("- Error: %s — %s | Status: unresolved", ref, rec.excerpt))
		}
	}
	return lines
}

func isHandoffToolError(tc NormalizedToolCall) bool {
	status := strings.ToLower(strings.TrimSpace(tc.Status))
	if status == "error" || status == "failed" {
		return true
	}
	out := strings.TrimSpace(tc.Output)
	if out == "" {
		return false
	}
	if strings.Contains(out, "<tool_use_error>") {
		return true
	}
	tool := strings.ToLower(strings.TrimSpace(tc.Tool))
	lower := strings.ToLower(out)
	if tool == "bash" || tool == "" {
		if hasNonZeroExitCodeMarker(lower) {
			return true
		}
		for _, rawLine := range strings.Split(out, "\n") {
			line := strings.TrimSpace(rawLine)
			if strings.HasPrefix(line, "FAIL\t") || strings.HasPrefix(line, "--- FAIL:") {
				return true
			}
		}
		if hasLeadingErrorPrefix(lower) {
			return true
		}
	}
	if tool == "edit" || tool == "write" {
		if hasLeadingErrorPrefix(lower) ||
			strings.HasPrefix(lower, "failed to ") ||
			strings.Contains(lower, "oldstring not found") {
			return true
		}
	}
	return false
}

func hasLeadingErrorPrefix(lower string) bool {
	return strings.HasPrefix(lower, "error:") ||
		strings.HasPrefix(lower, "fatal:") ||
		strings.HasPrefix(lower, "panic:")
}

func hasNonZeroExitCodeMarker(lower string) bool {
	markers := []string{
		"exit status ",
		"exit code: ",
		"exit code ",
		"exited with code ",
	}
	for _, marker := range markers {
		rest := lower
		for {
			idx := strings.Index(rest, marker)
			if idx < 0 {
				break
			}
			after := rest[idx+len(marker):]
			if startsWithNonZeroInt(after) {
				return true
			}
			rest = after
		}
	}
	return false
}

func startsWithNonZeroInt(s string) bool {
	s = strings.TrimLeft(s, " \t")
	if s == "" {
		return false
	}
	i := 0
	nonZero := false
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		if s[i] != '0' {
			nonZero = true
		}
		i++
	}
	return i > 0 && nonZero
}

func handoffToolTarget(tc NormalizedToolCall) string {
	if len(tc.Input) == 0 {
		return ""
	}
	keys := []string{
		"command", "cmd", "CommandLine",
		"filePath", "file_path", "Path", "AbsolutePath", "TargetFile", "path", "target_file", "file",
		"pattern", "query",
	}
	for _, k := range keys {
		if raw, ok := tc.Input[k].(string); ok {
			if clean := handoffSingleLine(raw, maxHandoffTargetRunes); clean != "" {
				return clean
			}
		}
	}
	return ""
}

func formatHandoffToolRef(tool, target string) string {
	if target != "" {
		return fmt.Sprintf("`%s` (`%s`)", tool, target)
	}
	return fmt.Sprintf("`%s`", tool)
}

func extractHandoffErrorExcerpt(output string, maxRunes int) string {
	cleaned := strings.ReplaceAll(output, "<tool_use_error>", "")
	cleaned = strings.ReplaceAll(cleaned, "</tool_use_error>", "")
	var nonEmpty []string
	for _, raw := range strings.Split(cleaned, "\n") {
		line := strings.TrimSpace(raw)
		if line != "" {
			nonEmpty = append(nonEmpty, line)
		}
	}
	if len(nonEmpty) == 0 {
		return "tool execution failed"
	}
	errorHints := []string{
		"error", "fail", "panic", "exception", "fatal",
		"denied", "not found", "undefined", "syntax", "cannot",
		"invalid", "exit status", "exit code", "exited with code",
	}
	chosen := nonEmpty[0]
	for _, line := range nonEmpty {
		lower := strings.ToLower(line)
		matched := false
		for _, hint := range errorHints {
			if strings.Contains(lower, hint) {
				matched = true
				break
			}
		}
		if matched {
			chosen = line
			break
		}
	}
	return handoffSingleLine(chosen, maxRunes)
}

func findHandoffErrorResolution(turns []NormalizedTurn, errTurnIdx, errToolIdx int, errTool, errTarget string) string {
	var editedFiles []string
	seenEdited := make(map[string]bool)
	var fallbackSameTool string

	recordEdit := func(tc NormalizedToolCall) {
		if tc.Tool != "edit" && tc.Tool != "write" {
			return
		}
		target := handoffToolTarget(tc)
		if target == "" || seenEdited[target] || len(editedFiles) >= 2 {
			return
		}
		seenEdited[target] = true
		editedFiles = append(editedFiles, "`"+target+"`")
	}

	buildFixSummary := func(succeedRef string) string {
		var parts []string
		if len(editedFiles) > 0 && !strings.HasPrefix(succeedRef, "`edit`") && !strings.HasPrefix(succeedRef, "`write`") {
			parts = append(parts, "edited "+strings.Join(editedFiles, ", "))
		}
		if succeedRef != "" {
			if len(parts) > 0 {
				parts = append(parts, "then "+succeedRef+" succeeded")
			} else {
				parts = append(parts, succeedRef+" succeeded")
			}
		}
		return handoffSingleLine(strings.Join(parts, ", "), maxHandoffExcerptRunes)
	}

	for ti := errTurnIdx; ti < len(turns); ti++ {
		turn := turns[ti]
		startTool := 0
		if ti == errTurnIdx {
			startTool = errToolIdx + 1
		}
		for ji := startTool; ji < len(turn.Tools); ji++ {
			tc := turn.Tools[ji]
			if isHandoffToolError(tc) {
				continue
			}
			recordEdit(tc)

			candTool := firstNonEmpty(strings.TrimSpace(tc.Tool), strings.TrimSpace(tc.Title), "tool")
			candTarget := handoffToolTarget(tc)
			if strings.EqualFold(candTool, errTool) {
				ref := formatHandoffToolRef(candTool, candTarget)
				if errTarget == "" || strings.EqualFold(candTarget, errTarget) {
					return buildFixSummary(ref)
				}
				fallbackSameTool = buildFixSummary(ref)
			}
		}
	}

	if fallbackSameTool != "" {
		return fallbackSameTool
	}
	if len(editedFiles) > 0 {
		return handoffSingleLine("edited "+strings.Join(editedFiles, ", "), maxHandoffExcerptRunes)
	}
	return ""
}

func handoffSingleLine(s string, maxRunes int) string {
	collapsed := strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if maxRunes <= 0 || utf8.RuneCountInString(collapsed) <= maxRunes {
		return collapsed
	}
	if maxRunes <= 3 {
		return truncateRunes(collapsed, maxRunes)
	}
	return truncateRunes(collapsed, maxRunes-3) + "..."
}
