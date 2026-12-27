package turnstream

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/llm"
)

const (
	AgyRegionUnavailable       = "regionUnavailable"
	AgyModelCatalogUnavailable = "modelCatalogUnavailable"
	AgyEmptyReplyRetryMessage  = "Antigravity returned an empty reply; retrying"
	agyEmptyReplyErrMessage    = "Antigravity returned no reply text or tool calls"
	agyEmptyReplyRetriedErrMsg = "Antigravity returned no reply text or tool calls after retry"
)

const agyModelNotRecognizedMarker = "is not recognized as a known model or custom model in settings"

var agyLocationCode = regexp.MustCompile(`(?:^|[^a-z0-9_])location_not_eligible(?:$|[^a-z0-9_])`)

// Match only Google eligibility errors on the actual agy transport. Generic
// FAILED_PRECONDITION, 400 and 403 include unrelated validation/auth errors.
func IsAgyRegionError(message string) bool {
	m := strings.ToLower(message)
	return strings.Contains(m, "user location is not supported for the api use") ||
		strings.Contains(m, "your location is not eligible for this service") || agyLocationCode.MatchString(m)
}

func IsAgyEffortError(message string) bool {
	return strings.Contains(strings.ToLower(message), "--effort is not supported for model")
}

// IsAgyModelNotRecognizedError matches agy's model resolution error when the
// requested slug is absent from its local/static settings—most often because
// agy timed out fetching its remote dynamic model catalog at startup.
func IsAgyModelNotRecognizedError(message string) bool {
	m := strings.ToLower(strings.TrimSpace(message))
	if m == "" || IsAgyRegionError(m) || IsAgyEffortError(m) || llm.IsPermanentTurnError(m) {
		return false
	}
	return strings.Contains(m, agyModelNotRecognizedMarker)
}

// ExtractAgyUnrecognizedModel extracts the rejected model slug from agy's
// "model <slug> is not recognized as a known model or custom model in settings"
// message, falling back to `--model "<slug>"` when present.
func ExtractAgyUnrecognizedModel(message string) string {
	lower := strings.ToLower(message)
	const suffix = " " + agyModelNotRecognizedMarker
	if idx := strings.Index(lower, suffix); idx > 0 {
		prefix := strings.TrimSpace(message[:idx])
		if sp := strings.LastIndexAny(prefix, " \t\r\n:"); sp >= 0 {
			prefix = strings.TrimSpace(prefix[sp+1:])
		}
		prefix = strings.Trim(prefix, `"'`)
		if prefix != "" && !strings.EqualFold(prefix, "model") {
			return prefix
		}
	}
	if idx := strings.Index(lower, `--model "`); idx >= 0 {
		rest := message[idx+len(`--model "`):]
		if end := strings.IndexByte(rest, '"'); end > 0 {
			return strings.TrimSpace(rest[:end])
		}
	}
	return ""
}

// IsKnownAgyModelSlug reports whether slug is currently present in the
// locally discovered `agy models` catalog cache.
func IsKnownAgyModelSlug(slug string) bool {
	target := strings.TrimSpace(slug)
	if target == "" {
		return false
	}
	for _, known := range agentcli.CachedAgyCLISlugs() {
		if strings.EqualFold(strings.TrimSpace(known), target) {
			return true
		}
	}
	return false
}

func NewAgyMessageError(name, message string) *MessageError {
	err := newClassifiedMessageError(name, message, 0)
	switch {
	case IsAgyRegionError(message):
		err.Data = &MessageErrorData{Kind: AgyRegionUnavailable, Message: message}
	case IsAgyEffortError(message):
		err.Data = &MessageErrorData{Kind: "unsupportedEffort", Message: message}
	case IsAgyModelNotRecognizedError(message):
		err.Data = &MessageErrorData{Kind: AgyModelCatalogUnavailable, IsRetryable: true, Message: message}
	case strings.Contains(strings.ToLower(message), "resource_exhausted") && !llm.IsPermanentTurnError(message):
		err.Data.Kind = string(llm.FaultKindRateLimit)
		err.Data.IsRetryable = true
	}
	return err
}

func NewAgyEmptyReplyError(retried bool) *MessageError {
	msg := agyEmptyReplyErrMessage
	if retried {
		msg = agyEmptyReplyRetriedErrMsg
	}
	return &MessageError{
		Name: "RunnerError",
		Data: &MessageErrorData{
			Kind:        "no_turn_replay",
			IsRetryable: false,
			Message:     msg,
		},
	}
}

func isAgySuccessResultStatus(status string) bool {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "", "DONE", "SUCCESS", "COMPLETED", "OK":
		return true
	default:
		return false
	}
}

func (t *TurnTranslator) hasVisibleFinalAgyTextLocked() bool {
	for _, id := range t.partOrder {
		p := t.partsByID[id]
		if p == nil || p.Type != "text" || isAgyTransitionalTextPart(*p) {
			continue
		}
		if strings.TrimSpace(p.Text) != "" {
			return true
		}
	}
	return false
}

func (t *TurnTranslator) hasAnyVisibleAgyTextLocked() bool {
	for _, id := range t.partOrder {
		p := t.partsByID[id]
		if p != nil && p.Type == "text" && strings.TrimSpace(p.Text) != "" {
			return true
		}
	}
	return false
}

func (t *TurnTranslator) hasMatchingAgyTextLocked(text string) bool {
	want := strings.TrimSpace(text)
	if want == "" {
		return false
	}
	for _, id := range t.partOrder {
		p := t.partsByID[id]
		if p != nil && p.Type == "text" && strings.TrimSpace(p.Text) == want {
			return true
		}
	}
	return false
}

func (t *TurnTranslator) clearWhitespaceTextPartsLocked() []SSEEvent {
	var evts []SSEEvent
	for _, id := range t.partOrder {
		p := t.partsByID[id]
		if p != nil && p.Type == "text" && p.Text != "" && strings.TrimSpace(p.Text) == "" {
			t.setPartText(p, "")
			evts = append(evts, partUpdated(*p))
		}
	}
	return evts
}

// IsEmptyAgyFinalResult reports whether rawLine is a normal Antigravity `result`
// event for this conversation that ended without any visible final reply text
// (e.g. only reasoning or whitespace-only text_delta and no denied actions).
func (t *TurnTranslator) IsEmptyAgyFinalResult(rawLine string) bool {
	line := strings.TrimSpace(rawLine)
	if line == "" || !strings.HasPrefix(line, "{") {
		return false
	}
	var env agyRawEvent
	if err := json.Unmarshal([]byte(line), &env); err != nil {
		return false
	}
	if env.Event != "result" || env.Result == nil {
		return false
	}
	res := env.Result
	if !isAgySuccessResultStatus(res.Status) || strings.TrimSpace(res.Error) != "" || len(res.DeniedActions) > 0 {
		return false
	}
	if strings.TrimSpace(res.Response) != "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if id := strings.TrimSpace(firstNonEmptyStr(res.ConversationID, env.ConversationID)); id != "" && t.convPinned && id != t.externalID {
		return false
	}
	if t.hasWaitingSubagents() || t.hasVisibleFinalAgyTextLocked() {
		return false
	}
	return !t.hasAnyVisibleAgyTextLocked() || t.agyTrailingEmptyResponse
}

// FinishEmptyAgyResult terminates a turn whose held Antigravity `result` event
// ended without visible reply text after recovery could not produce a reply.
func (t *TurnTranslator) FinishEmptyAgyResult(rawLine string, retried bool) []SSEEvent {
	var env agyRawEvent
	_ = json.Unmarshal([]byte(strings.TrimSpace(rawLine)), &env)

	t.mu.Lock()
	defer t.mu.Unlock()
	t.turnFinished = true
	now := time.Now().UnixMilli()
	var evts []SSEEvent

	t.MsgInfo.Time.Completed = now
	evts = append(evts, t.finishAgySubagents(true, now)...)
	evts = append(evts, t.finishAgyBackgroundTasks(true, now)...)
	evts = append(evts, t.closeAllChildren(true, now)...)
	if env.Result != nil && len(t.agyStepUsage) == 0 && env.Result.Usage != nil {
		t.noteAgyStepUsage("result", *env.Result.Usage)
	}
	evts = append(evts, t.markAllAgyTextPartsTransitional()...)
	evts = append(evts, t.clearWhitespaceTextPartsLocked()...)

	msgErr := NewAgyEmptyReplyError(retried)
	t.MsgInfo.Error = msgErr
	t.MsgInfo.Finish = "error"
	evts = append(evts,
		SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": t.MsgInfo}},
		SSEEvent{Type: "session.error", Properties: map[string]interface{}{"sessionID": t.sessionID, "error": msgErr}},
		SSEEvent{Type: "session.status", Properties: map[string]interface{}{"sessionID": t.sessionID, "status": SessionStatus{Type: "idle"}}},
	)
	return evts
}
