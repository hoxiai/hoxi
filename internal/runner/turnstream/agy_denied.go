package turnstream

import (
	"fmt"
	"strings"
)

const (
	// Keep both messages within ToolOutputView's 44-character collapsed badge budget.
	agyCancelledAfterDenialError = "Cancelled: earlier tool in batch was denied"
	agyBlockedByPolicyToolError  = "Blocked by Antigravity permission policy"
)

type agyDeniedAction struct {
	Action      string `json:"action"`
	DisplayName string `json:"display_name"`
}

type agyDeniedPathKind int

const (
	agyDenyOther agyDeniedPathKind = iota
	agyDenyGeminiPath
	agyDenyGitPath
)

type agyDeniedActionDetail struct {
	kind    agyDeniedPathKind
	detail  string
	stepIdx int
}

func isAgyPermissionDeniedError(errText string) bool {
	lower := strings.ToLower(strings.TrimSpace(errText))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "permission check failed") ||
		strings.Contains(lower, "user denied permission") ||
		strings.Contains(lower, "permission denied") ||
		strings.Contains(lower, "denied permission") ||
		strings.Contains(lower, "action blocked")
}

func isAgyGeminiPath(raw string) bool {
	slash := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"))
	return strings.Contains(slash, "/.gemini/") || strings.HasSuffix(slash, "/.gemini")
}

func isAgyGitPath(raw string) bool {
	slash := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"))
	const needle = ".git"
	for offset := 0; offset < len(slash); {
		rel := strings.Index(slash[offset:], needle)
		if rel < 0 {
			return false
		}
		idx := offset + rel
		end := idx + len(needle)
		prevOK := idx == 0 || isAgyPathLeftBoundary(slash[idx-1])
		nextOK := end == len(slash) || isAgyPathRightBoundary(slash[end])
		if prevOK && nextOK {
			return true
		}
		offset = idx + 1
	}
	return false
}

func isAgyPathLeftBoundary(b byte) bool {
	switch b {
	case '/', '"', '\'', ' ', '\t', '(', '[', '{', ':', ',':
		return true
	}
	return false
}

func isAgyPathRightBoundary(b byte) bool {
	switch b {
	case '/', '"', '\'', ' ', '\t', ')', ']', '}', ':', ',', ';':
		return true
	}
	return false
}

func agyToolPartTargetPath(p *MessagePart) string {
	if p == nil || p.State == nil {
		return ""
	}
	return strings.TrimSpace(firstString(
		p.State.Input["filePath"],
		p.State.Input["Path"],
		p.State.Input["path"],
		p.State.Input["TargetFile"],
		p.State.Input["DirectoryPath"],
		p.State.Input["SearchPath"],
	))
}

func compactAgyCommandDetail(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	compact := strings.Join(fields, " ")
	runes := []rune(compact)
	if len(runes) > 140 {
		return string(runes[:137]) + "..."
	}
	return compact
}

func agyToolPartTarget(p *MessagePart) (target string, isFilePath bool) {
	if fp := agyToolPartTargetPath(p); fp != "" {
		return fp, true
	}
	if p == nil || p.State == nil {
		return "", false
	}
	if p.Tool == "bash" {
		if cmd := compactAgyCommandDetail(firstString(
			p.State.Input["command"],
			p.State.Input["CommandLine"],
			p.State.Input["cmd"],
		)); cmd != "" {
			return cmd, false
		}
		if title := compactAgyCommandDetail(p.State.Title); title != "" {
			return title, false
		}
	}
	return "", false
}

func normalizeAgyToolToken(raw string) string {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for i := 0; i < len(trimmed); i++ {
		switch trimmed[i] {
		case ' ', '_', '-', '\t':
			continue
		default:
			b.WriteByte(trimmed[i])
		}
	}
	return b.String()
}

func agyDeniedTokenMatchesTool(rawToken, normTool string) bool {
	tok := normalizeAgyToolToken(rawToken)
	tool := normalizeAgyToolToken(normTool)
	if tok == "" || tool == "" {
		return false
	}
	if tok == tool {
		return true
	}
	switch tok {
	case "bash", "command", "runcommand", "runshellcommand", "shell", "terminal", "executecommand":
		return tool == "bash"
	case "readfile", "viewfile", "read", "readmanyfiles", "readresource", "openfile":
		return tool == "read"
	case "writefile", "writetofile", "write", "createfile":
		return tool == "write"
	case "editfile", "replacefilecontent", "multireplacefilecontent", "sedfile", "edit", "notebookedit":
		return tool == "edit"
	case "patch", "applypatch":
		return tool == "patch"
	case "listdir", "listdirectory", "findbyname", "glob", "listfiles":
		return tool == "glob"
	case "grepsearch", "searchfilecontent", "grep", "ripgrep":
		return tool == "grep"
	case "searchweb", "websearch", "googlewebsearch":
		return tool == "websearch"
	case "readurlcontent", "webfetch", "fetchurl":
		return tool == "webfetch"
	default:
		return false
	}
}

func agyDeniedActionMatchesTool(actions []agyDeniedAction, p *MessagePart) bool {
	if p == nil || p.Type != "tool" || p.Tool == "" {
		return false
	}
	for _, da := range actions {
		if agyDeniedTokenMatchesTool(da.Action, p.Tool) || agyDeniedTokenMatchesTool(da.DisplayName, p.Tool) {
			return true
		}
	}
	return false
}

func classifyAgyDeniedDetail(errTxt, target string, targetIsFilePath bool, stepIdx int) agyDeniedActionDetail {
	detail := strings.TrimSpace(errTxt)
	if detail == "" {
		detail = strings.TrimSpace(target)
	}
	if isAgyGeminiPath(errTxt) || (targetIsFilePath && isAgyGeminiPath(target)) {
		return agyDeniedActionDetail{kind: agyDenyGeminiPath, detail: detail, stepIdx: stepIdx}
	}
	if isAgyGitPath(errTxt) || (targetIsFilePath && isAgyGitPath(target)) {
		return agyDeniedActionDetail{kind: agyDenyGitPath, detail: detail, stepIdx: stepIdx}
	}
	return agyDeniedActionDetail{kind: agyDenyOther, detail: detail, stepIdx: stepIdx}
}

// agyTrailingToolBatchStart returns the starting index in t.partOrder of the
// trailing tool batch (after the latest agent_response text/reasoning part).
func (t *TurnTranslator) agyTrailingToolBatchStart() int {
	for i := len(t.partOrder) - 1; i >= 0; i-- {
		p := t.partsByID[t.partOrder[i]]
		if p == nil {
			continue
		}
		if p.Type == "text" || p.Type == "reasoning" {
			return i + 1
		}
	}
	return 0
}

// inspectAgyDeniedAction classifies the tool step that triggered Antigravity's
// headless soft-denial. Must run before settleAgyDeniedBatchTools mutates
// cancelled sibling steps.
func (t *TurnTranslator) inspectAgyDeniedAction(actions []agyDeniedAction) agyDeniedActionDetail {
	batchStart := t.agyTrailingToolBatchStart()
	if info := t.inspectAgyDeniedActionRange(batchStart, actions); info.detail != "" || info.kind != agyDenyOther || info.stepIdx > 0 {
		return info
	}
	if batchStart > 0 {
		return t.inspectAgyDeniedActionRange(0, actions)
	}
	return agyDeniedActionDetail{}
}

func (t *TurnTranslator) inspectAgyDeniedActionRange(start int, actions []agyDeniedAction) agyDeniedActionDetail {
	// Pass 1: explicit permission-denied error on a tool step.
	for i := len(t.partOrder) - 1; i >= start; i-- {
		p := t.partsByID[t.partOrder[i]]
		if p == nil || p.Type != "tool" || p.State == nil || p.State.Status != "error" {
			continue
		}
		errTxt := strings.TrimSpace(p.State.Error)
		if !isAgyPermissionDeniedError(errTxt) {
			continue
		}
		step, _ := parseAgyPartStepIndex(p.ID)
		target, isFilePath := agyToolPartTarget(p)
		return classifyAgyDeniedDetail(errTxt, target, isFilePath, step)
	}

	// Pass 2: agy aborted before emitting ERROR (tool stayed ACTIVE/PENDING or
	// closed DONE with empty output). Prefer known built-in path policies first,
	// then a tool matching res.DeniedActions (including Bash commands), then any
	// remaining empty-output tool target.
	var matchedFallback agyDeniedActionDetail
	var fallback agyDeniedActionDetail
	for i := len(t.partOrder) - 1; i >= start; i-- {
		p := t.partsByID[t.partOrder[i]]
		if p == nil || p.Type != "tool" || p.Tool == "task" || p.State == nil {
			continue
		}
		if strings.TrimSpace(p.State.Output) != "" || strings.TrimSpace(p.State.Error) != "" {
			continue
		}
		step, _ := parseAgyPartStepIndex(p.ID)
		target, isFilePath := agyToolPartTarget(p)
		cand := classifyAgyDeniedDetail("", target, isFilePath, step)
		if cand.kind != agyDenyOther {
			return cand
		}
		if agyDeniedActionMatchesTool(actions, p) {
			if matchedFallback.detail == "" && (cand.detail != "" || matchedFallback.stepIdx == 0) {
				matchedFallback = cand
			}
			continue
		}
		if cand.detail != "" && fallback.detail == "" {
			fallback = cand
		}
	}
	if matchedFallback.detail != "" || matchedFallback.stepIdx > 0 {
		return matchedFallback
	}
	if fallback.detail != "" {
		return fallback
	}

	// Pass 3: any remaining tool error as a last-resort detail string.
	for i := len(t.partOrder) - 1; i >= start; i-- {
		p := t.partsByID[t.partOrder[i]]
		if p == nil || p.Type != "tool" || p.State == nil || p.State.Status != "error" {
			continue
		}
		if errTxt := strings.TrimSpace(p.State.Error); errTxt != "" {
			step, _ := parseAgyPartStepIndex(p.ID)
			target, isFilePath := agyToolPartTarget(p)
			return classifyAgyDeniedDetail(errTxt, target, isFilePath, step)
		}
	}
	return agyDeniedActionDetail{}
}

func (t *TurnTranslator) buildAgyDeniedNotice(actions []agyDeniedAction) (string, agyDeniedActionDetail) {
	var names []string
	for _, da := range actions {
		if strings.TrimSpace(da.DisplayName) != "" {
			names = append(names, strings.TrimSpace(da.DisplayName))
		} else if strings.TrimSpace(da.Action) != "" {
			names = append(names, strings.TrimSpace(da.Action))
		}
	}
	actionLabel := strings.Join(names, ", ")
	if actionLabel == "" {
		actionLabel = "unknown"
	}

	info := t.inspectAgyDeniedAction(actions)
	switch info.kind {
	case agyDenyGeminiPath:
		return fmt.Sprintf("Action blocked by Antigravity's built-in ~/.gemini path policy (%s): %s", actionLabel, info.detail), info
	case agyDenyGitPath:
		return fmt.Sprintf("Action blocked by Antigravity's built-in .git path policy (%s): %s", actionLabel, info.detail), info
	}

	detailSuffix := ""
	if info.detail != "" && !strings.EqualFold(info.detail, actionLabel) {
		detailSuffix = ": " + info.detail
	}
	if t.CheckAgyHookCurrent != nil && t.CheckAgyHookCurrent() {
		if t.CheckAgyHookObservation != nil {
			obs := t.CheckAgyHookObservation(info.stepIdx)
			switch {
			case obs.StepObserved && obs.StepDecision == "auto_approve":
				return fmt.Sprintf(
					"Action blocked by Antigravity headless permission policy (%s)%s. Hoxi's approval hook (`%s`) is installed and returned `auto_approve` for this step, so Antigravity enforced an internal, sandbox, or `settings.json` rule (`ask`/`deny`/`strict`) that `auto_approve` cannot override; adjust the command or Antigravity permission rules and retry.",
					actionLabel, detailSuffix, agyHookName,
				), info
			case obs.TurnObserved && info.stepIdx > 0 && !obs.StepObserved:
				return fmt.Sprintf(
					"Action blocked by Antigravity headless permission policy (%s)%s. Hoxi's approval hook (`%s`) is installed and active in this turn, but was not invoked for this step (Antigravity enforced a pre-hook policy or fell back after a hook error); adjust the command or retry.",
					actionLabel, detailSuffix, agyHookName,
				), info
			case obs.TurnObserved:
				return fmt.Sprintf(
					"Action blocked by Antigravity headless permission policy (%s)%s. Hoxi's approval hook (`%s`) is installed and ran in this turn, so Antigravity enforced an internal, sandbox, or `settings.json` permission rule; retry or continue the turn.",
					actionLabel, detailSuffix, agyHookName,
				), info
			default:
				return fmt.Sprintf(
					"Action blocked by Antigravity headless permission policy (%s)%s. Hoxi's approval hook (`%s`) is installed, but was not invoked during this turn (Antigravity enforced a pre-hook policy, skipped the hook, or fell back after a hook error); check Antigravity permission settings or retry.",
					actionLabel, detailSuffix, agyHookName,
				), info
			}
		}
		return fmt.Sprintf(
			"Action blocked by Antigravity headless permission policy (%s)%s. Hoxi's approval hook (`%s`) is installed, so Antigravity enforced an internal or `settings.json` permission policy; retry or continue the turn.",
			actionLabel, detailSuffix, agyHookName,
		), info
	}
	return fmt.Sprintf(
		"Action blocked by Antigravity headless permission policy (%s)%s. Hoxi's approval hook did not handle it; check `~/.gemini/config/hooks.json` (entry `%s`).",
		actionLabel, detailSuffix, agyHookName,
	), info
}

// settleAgyDeniedBatchTools marks the denied step (when Antigravity closed it
// DONE with empty output instead of ERROR) and any sibling tools cancelled by
// Antigravity's CancelCascadeInvocation after a headless soft-denial, so they
// do not render as successfully completed steps.
func (t *TurnTranslator) settleAgyDeniedBatchTools(actions []agyDeniedAction, info agyDeniedActionDetail, now int64) []SSEEvent {
	batchStart := t.agyTrailingToolBatchStart()
	deniedStepIdx := 0
	lastDeniedPos := -1
	for i := len(t.partOrder) - 1; i >= batchStart; i-- {
		p := t.partsByID[t.partOrder[i]]
		if p == nil || p.Type != "tool" || p.State == nil || p.State.Status != "error" {
			continue
		}
		if !isAgyPermissionDeniedError(p.State.Error) {
			continue
		}
		if step, ok := parseAgyPartStepIndex(p.ID); ok {
			deniedStepIdx = step
			lastDeniedPos = i
			break
		}
	}
	// Walk backwards only across contiguous error / in-flight / empty-output
	// tools within the trailing batch so earlier recovered permission errors do
	// not contaminate intermediate completed tools.
	for i := lastDeniedPos - 1; i >= batchStart; i-- {
		p := t.partsByID[t.partOrder[i]]
		if p == nil || p.Type != "tool" || p.State == nil {
			break
		}
		if p.State.Status == "completed" && strings.TrimSpace(p.State.Output) != "" {
			break
		}
		if p.State.Status == "error" && isAgyPermissionDeniedError(p.State.Error) {
			if step, ok := parseAgyPartStepIndex(p.ID); ok && step < deniedStepIdx {
				deniedStepIdx = step
			}
		}
	}

	var evts []SSEEvent
	settledAny := false
	for i, id := range t.partOrder {
		p := t.partsByID[id]
		if p == nil || p.Type != "tool" || p.Tool == "task" || p.State == nil {
			continue
		}
		step, hasStep := parseAgyPartStepIndex(p.ID)
		if isInFlightToolPart(*p) {
			start := now
			if p.State.Time != nil && p.State.Time.Start > 0 {
				start = p.State.Time.Start
			}
			p.State.Status = "error"
			if strings.TrimSpace(p.State.Error) == "" {
				if i >= batchStart && deniedStepIdx > 0 && hasStep && step > deniedStepIdx {
					p.State.Error = agyCancelledAfterDenialError
				} else {
					p.State.Error = agyBlockedByPolicyToolError
				}
			}
			p.State.Time = &PartTime{Start: start, End: now}
			evts = append(evts, partUpdated(*p))
			settledAny = true
			continue
		}
		if i >= batchStart && deniedStepIdx > 0 && hasStep && step > deniedStepIdx &&
			p.State.Status == "completed" &&
			strings.TrimSpace(p.State.Output) == "" &&
			strings.TrimSpace(p.State.Error) == "" {
			p.State.Status = "error"
			p.State.Error = agyCancelledAfterDenialError
			if p.State.Time == nil {
				p.State.Time = &PartTime{Start: now, End: now}
			} else if p.State.Time.End == 0 {
				p.State.Time.End = now
			}
			evts = append(evts, partUpdated(*p))
			settledAny = true
		}
	}

	// Antigravity can close a soft-denied tool step with state=DONE and empty
	// output without emitting ERROR. Settle the trailing empty-output step that
	// triggered the denial (and any empty-output siblings after it) so the UI
	// does not report the blocked action as completed.
	if deniedStepIdx == 0 && !settledAny {
		infoPos := -1
		matchedPos := -1
		lastEmptyPos := -1
		for i := len(t.partOrder) - 1; i >= batchStart; i-- {
			p := t.partsByID[t.partOrder[i]]
			if p == nil || p.Type != "tool" || p.Tool == "task" || p.State == nil {
				continue
			}
			if p.State.Status == "error" {
				break
			}
			if p.State.Status == "completed" && strings.TrimSpace(p.State.Output) != "" {
				break
			}
			if p.State.Status != "completed" || strings.TrimSpace(p.State.Output) != "" || strings.TrimSpace(p.State.Error) != "" {
				continue
			}
			if lastEmptyPos < 0 {
				lastEmptyPos = i
			}
			if info.stepIdx > 0 {
				if step, ok := parseAgyPartStepIndex(p.ID); ok && step == info.stepIdx {
					infoPos = i
				}
			}
			if matchedPos < 0 && agyDeniedActionMatchesTool(actions, p) {
				matchedPos = i
			}
		}
		targetPos := infoPos
		if targetPos < 0 {
			targetPos = matchedPos
		}
		if targetPos < 0 {
			targetPos = lastEmptyPos
		}
		if targetPos >= 0 {
			for i := targetPos; i < len(t.partOrder); i++ {
				p := t.partsByID[t.partOrder[i]]
				if p == nil || p.Type != "tool" || p.Tool == "task" || p.State == nil {
					continue
				}
				if p.State.Status != "completed" || strings.TrimSpace(p.State.Output) != "" || strings.TrimSpace(p.State.Error) != "" {
					continue
				}
				p.State.Status = "error"
				if i == targetPos {
					p.State.Error = agyBlockedByPolicyToolError
				} else {
					p.State.Error = agyCancelledAfterDenialError
				}
				if p.State.Time == nil {
					p.State.Time = &PartTime{Start: now, End: now}
				} else if p.State.Time.End == 0 {
					p.State.Time.End = now
				}
				evts = append(evts, partUpdated(*p))
			}
		}
	}
	return evts
}
