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
	kind   agyDeniedPathKind
	detail string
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

func classifyAgyDeniedDetail(errTxt, target string) agyDeniedActionDetail {
	detail := strings.TrimSpace(errTxt)
	if detail == "" {
		detail = strings.TrimSpace(target)
	}
	if isAgyGeminiPath(errTxt) || isAgyGeminiPath(target) {
		return agyDeniedActionDetail{kind: agyDenyGeminiPath, detail: detail}
	}
	if isAgyGitPath(errTxt) || isAgyGitPath(target) {
		return agyDeniedActionDetail{kind: agyDenyGitPath, detail: detail}
	}
	return agyDeniedActionDetail{kind: agyDenyOther, detail: detail}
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
func (t *TurnTranslator) inspectAgyDeniedAction() agyDeniedActionDetail {
	batchStart := t.agyTrailingToolBatchStart()
	if info := t.inspectAgyDeniedActionRange(batchStart); info.detail != "" || info.kind != agyDenyOther {
		return info
	}
	if batchStart > 0 {
		return t.inspectAgyDeniedActionRange(0)
	}
	return agyDeniedActionDetail{}
}

func (t *TurnTranslator) inspectAgyDeniedActionRange(start int) agyDeniedActionDetail {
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
		return classifyAgyDeniedDetail(errTxt, agyToolPartTargetPath(p))
	}

	// Pass 2: agy aborted before emitting ERROR (tool stayed ACTIVE/PENDING or
	// closed DONE with empty output). Prefer known built-in path policies first.
	var fallback agyDeniedActionDetail
	for i := len(t.partOrder) - 1; i >= start; i-- {
		p := t.partsByID[t.partOrder[i]]
		if p == nil || p.Type != "tool" || p.State == nil {
			continue
		}
		if strings.TrimSpace(p.State.Output) != "" || strings.TrimSpace(p.State.Error) != "" {
			continue
		}
		target := agyToolPartTargetPath(p)
		if target == "" {
			continue
		}
		cand := classifyAgyDeniedDetail("", target)
		if cand.kind != agyDenyOther {
			return cand
		}
		if fallback.detail == "" {
			fallback = cand
		}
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
			return classifyAgyDeniedDetail(errTxt, agyToolPartTargetPath(p))
		}
	}
	return agyDeniedActionDetail{}
}

func (t *TurnTranslator) buildAgyDeniedNotice(actions []agyDeniedAction) string {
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

	info := t.inspectAgyDeniedAction()
	switch info.kind {
	case agyDenyGeminiPath:
		return fmt.Sprintf("Action blocked by Antigravity's built-in ~/.gemini path policy (%s): %s", actionLabel, info.detail)
	case agyDenyGitPath:
		return fmt.Sprintf("Action blocked by Antigravity's built-in .git path policy (%s): %s", actionLabel, info.detail)
	}

	detailSuffix := ""
	if info.detail != "" && !strings.EqualFold(info.detail, actionLabel) {
		detailSuffix = ": " + info.detail
	}
	if t.CheckAgyHookCurrent != nil && t.CheckAgyHookCurrent() {
		return fmt.Sprintf(
			"Action blocked by Antigravity headless permission policy (%s)%s. Hoxi's approval hook (`%s`) is installed, so Antigravity enforced an internal permission check before invoking the hook; retry or continue the turn.",
			actionLabel, detailSuffix, agyHookName,
		)
	}
	return fmt.Sprintf(
		"Action blocked by Antigravity headless permission policy (%s)%s. Hoxi's approval hook did not handle it; check `~/.gemini/config/hooks.json` (entry `%s`).",
		actionLabel, detailSuffix, agyHookName,
	)
}

// settleAgyDeniedBatchTools marks sibling tools cancelled by Antigravity's
// CancelCascadeInvocation after a headless soft-denial. Antigravity closes
// queued sibling steps with state=DONE and empty output, which would otherwise
// render as successfully completed reads/tools.
func (t *TurnTranslator) settleAgyDeniedBatchTools(now int64) []SSEEvent {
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
		}
	}
	return evts
}
