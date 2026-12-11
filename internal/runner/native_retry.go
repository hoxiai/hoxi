package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

var missingResponsesReasoningItemRe = regexp.MustCompile(`(?:item with id 'rs_[a-z0-9_-]+' not found|item with id "rs_[a-z0-9_-]+" not found)`)

func isThinkingSignatureErrorText(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if lower == "" {
		return false
	}
	if strings.Contains(lower, "thoughtsignature") || strings.Contains(lower, "thought_signature") || strings.Contains(lower, "encrypted_content") {
		return true
	}
	if missingResponsesReasoningItemRe.MatchString(lower) {
		return true
	}
	if !strings.Contains(lower, "thinking") && !strings.Contains(lower, "redacted_thinking") {
		return false
	}
	return strings.Contains(lower, "signature") ||
		strings.Contains(lower, "must start with a thinking block") ||
		strings.Contains(lower, "expected `thinking`") ||
		strings.Contains(lower, "expected 'thinking'") ||
		strings.Contains(lower, "cannot be modified")
}

func clearTurnsThinkingSignatures(turns []MessageTurn) bool {
	changed := false
	for i := range turns {
		if turns[i].Info.Role != "assistant" {
			continue
		}
		for j := range turns[i].Parts {
			p := &turns[i].Parts[j]
			switch p.Type {
			case "reasoning":
				if p.Metadata == nil {
					p.Metadata = map[string]interface{}{}
				}
				if inv, _ := p.Metadata["signatureInvalidated"].(bool); !inv {
					p.Metadata["signatureInvalidated"] = true
					changed = true
				}
				if _, ok := p.Metadata["signature"]; ok {
					delete(p.Metadata, "signature")
					changed = true
				}
				if _, ok := p.Metadata["redactedData"]; ok {
					delete(p.Metadata, "redactedData")
					changed = true
				}
			case "tool":
				if p.State != nil && p.State.Metadata != nil {
					if _, ok := p.State.Metadata["thoughtSignature"]; ok {
						delete(p.State.Metadata, "thoughtSignature")
						changed = true
					}
				}
			}
		}
	}
	return changed
}

func (s *Service) clearSessionThinkingSignatures(sessionID string) {
	if s == nil || s.store == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	_, _, _ = s.store.UpdateWithoutActivity(sessionID, func(r *SessionRecord) {
		clearTurnsThinkingSignatures(r.Turns)
	})
}

func extractUserTurnPlainText(parts []MessagePart) string {
	var texts []string
	for _, p := range parts {
		if p.Type == "text" && strings.TrimSpace(p.Text) != "" {
			texts = append(texts, strings.TrimSpace(p.Text))
		}
	}
	return strings.TrimSpace(strings.Join(texts, "\n"))
}

func (s *Service) cycleHasMutatingEffect(turns []MessageTurn) bool {
	var childIDs []string
	for _, t := range turns {
		if t.Info.Role != "assistant" {
			continue
		}
		for _, p := range t.Parts {
			if p.Type != "tool" || p.State == nil {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(p.Tool), "task") {
				if cid := stringMetaField(p.State.Metadata, "sessionId"); cid != "" {
					childIDs = append(childIDs, cid)
				}
			}
			if !isMutatingToolPart(p) {
				continue
			}
			outcome := stringMetaField(p.State.Metadata, "outcome")
			if outcome == ToolOutcomeUnknown || p.State.Status == "running" || p.State.Status == "completed" ||
				(p.State.Status == "error" && outcome != ToolOutcomeCancelled) {
				return true
			}
		}
	}
	for _, cid := range childIDs {
		if cSide, cUnk := s.childSessionMutatingState(cid); cSide || cUnk {
			return true
		}
	}
	return false
}

func (s *Service) computeRetryCycleMutated(rec SessionRecord, continueTask, canResumePartialNative bool) bool {
	if !continueTask || !canResumePartialNative || len(rec.Turns) == 0 {
		return false
	}
	cycleStart := 0
	for i := len(rec.Turns) - 1; i >= 0; i-- {
		if rec.Turns[i].Info.Role == "user" {
			cycleStart = i
			break
		}
	}
	return s.cycleHasMutatingEffect(rec.Turns[cycleStart:])
}

func prepareFailedTurnRetryLocked(
	r *SessionRecord,
	continueTask bool,
	canResumePartialNative bool,
	cycleMutated bool,
	promptText string,
) (resumedUser *MessageInfo, clearedAsst *MessageInfo) {
	resumed, cleared, _ := prepareFailedTurnRetryWithRemovedLocked(r, continueTask, canResumePartialNative, cycleMutated, promptText)
	return resumed, cleared
}

func prepareFailedTurnRetryWithRemovedLocked(
	r *SessionRecord,
	continueTask bool,
	canResumePartialNative bool,
	cycleMutated bool,
	promptText string,
) (resumedUser *MessageInfo, clearedAsst *MessageInfo, removedIDs []string) {
	if r == nil || !continueTask || len(r.Turns) == 0 {
		return nil, nil, nil
	}
	for i := len(r.Turns) - 1; i >= 0; i-- {
		errObj := r.Turns[i].Info.Error
		if errObj != nil && errObj.Data != nil && isThinkingSignatureErrorText(errObj.Data.Message) {
			clearTurnsThinkingSignatures(r.Turns)
			break
		}
	}

	trimmedPrompt := strings.TrimSpace(promptText)
	if trimmedPrompt == "" || len(r.Turns) < 2 {
		return nil, nil, nil
	}

	lastIdx := len(r.Turns) - 1
	last := r.Turns[lastIdx]
	if last.Info.Role != "assistant" || last.Info.Error == nil {
		return nil, nil, nil
	}
	if last.Info.Error.Data != nil && last.Info.Error.Data.Kind == ToolOutcomeUnknown {
		return nil, nil, nil
	}

	// Case 1: Empty failed assistant turn immediately following the matching user turn -> replace in place.
	prev := r.Turns[lastIdx-1]
	if len(last.Parts) == 0 && prev.Info.Role == "user" && extractUserTurnPlainText(prev.Parts) == trimmedPrompt {
		removedIDs = append(removedIDs, prev.Info.ID, last.Info.ID)
		if r.Snapshots != nil {
			delete(r.Snapshots, prev.Info.ID)
			delete(r.Snapshots, last.Info.ID)
		}
		r.Turns = r.Turns[:lastIdx-1]
		return nil, nil, removedIDs
	}

	// Case 2: Partial read-only Native turn with completed tool steps -> clear error and resume from completed steps.
	if !canResumePartialNative || cycleMutated {
		return nil, nil, nil
	}
	cycleStart := -1
	for i := lastIdx; i >= 0; i-- {
		if r.Turns[i].Info.Role == "user" {
			cycleStart = i
			break
		}
	}
	if cycleStart < 0 || extractUserTurnPlainText(r.Turns[cycleStart].Parts) != trimmedPrompt {
		return nil, nil, nil
	}
	hasCompletedTool := false
	for i := cycleStart + 1; i <= lastIdx; i++ {
		if r.Turns[i].Info.Role != "assistant" {
			return nil, nil, nil
		}
		for _, p := range r.Turns[i].Parts {
			if p.Type == "tool" && p.State != nil && p.State.Status == "completed" {
				hasCompletedTool = true
			}
		}
	}
	if !hasCompletedTool {
		return nil, nil, nil
	}
	for len(r.Turns) > cycleStart+1 {
		tail := r.Turns[len(r.Turns)-1]
		if tail.Info.Role == "assistant" && tail.Info.Error != nil && len(tail.Parts) == 0 {
			removedIDs = append(removedIDs, tail.Info.ID)
			r.Turns = r.Turns[:len(r.Turns)-1]
			continue
		}
		break
	}
	if len(r.Turns) <= cycleStart+1 {
		return nil, nil, removedIDs
	}
	targetAsst := &r.Turns[len(r.Turns)-1]
	if targetAsst.Info.Error != nil {
		targetAsst.Info.Error = nil
		targetAsst.Info.Finish = "tool-calls"
		copiedAsst := cloneMessageInfo(targetAsst.Info)
		clearedAsst = &copiedAsst
	}
	copiedUser := cloneMessageInfo(r.Turns[cycleStart].Info)
	return &copiedUser, clearedAsst, removedIDs
}

func (s *Service) broadcastRemovedRetryMessages(sessionID string, removedIDs []string) {
	if s == nil || len(removedIDs) == 0 {
		return
	}
	evts := make([]SSEEvent, 0, len(removedIDs))
	for _, id := range removedIDs {
		if strings.TrimSpace(id) == "" {
			continue
		}
		evts = append(evts, SSEEvent{
			Type:       "message.removed",
			Properties: map[string]interface{}{"sessionID": sessionID, "messageID": id},
		})
	}
	if len(evts) > 0 {
		s.broadcast(sessionID, evts...)
	}
}

func (s *Service) clearNativeTurnOverrides(initialID, latestID string, extraIDs []string) {
	if s == nil {
		return
	}
	del := func(id string) {
		if id = strings.TrimSpace(id); id != "" {
			s.userSkillByMsg.Delete(id)
			s.userSubagentByMsg.Delete(id)
		}
	}
	del(initialID)
	del(latestID)
	for _, id := range extraIDs {
		del(id)
	}
}

func (s *Service) nativeQuestionAsker(rec SessionRecord, asstMsgID string, subagentLookup func(string) string) func(context.Context, string, string) (string, map[string]any, error) {
	return func(ctx context.Context, callID, rawJSON string) (string, map[string]any, error) {
		var rawArgs map[string]interface{}
		_ = json.Unmarshal([]byte(rawJSON), &rawArgs)
		if rawArgs == nil {
			rawArgs = map[string]interface{}{}
		}
		var subID string
		if subagentLookup != nil {
			subID = strings.TrimSpace(subagentLookup(callID))
		}
		fakeHTTP, _ := http.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
		cred := hookCredential{
			runtime:           string(RuntimeNative),
			sessionID:         rec.ID,
			subagentSessionID: subID,
			messageID:         asstMsgID,
		}
		_, reason := s.gateQuestion(fakeHTTP, cred, rec, "question", rawArgs, callID)
		if resolved, ok := s.lookupSessionQuestion(rec.ID, callID); ok {
			meta := map[string]any{}
			if resolved.rejected {
				meta["rejected"] = true
				return "", meta, fmt.Errorf("%s", firstNonEmptyStr(resolved.reason, questionDismissedReason))
			}
			meta["answers"] = resolved.answers
			return firstNonEmptyStr(resolved.output, reason), meta, nil
		}
		return reason, nil, nil
	}
}
