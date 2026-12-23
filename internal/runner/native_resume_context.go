package runner

import (
	"strings"

	"github.com/hoxiai/hoxi/internal/runner/memstore"
)

const (
	nativeResumeContextPartType = "resume_context"
	nativeResumeBlocksKey       = "blocks"
)

type nativeLaunchMode uint8

const (
	nativeLaunchNew               nativeLaunchMode = iota // fresh user turn
	nativeLaunchResumePartial                             // continue interrupted/partial assistant turn with synthetic resume prompt
	nativeLaunchReplayPendingUser                         // restart-resume an unstarted persisted user turn verbatim
)

type nativeLaunchInput struct {
	history            []NativeMessage
	userBlocks         []NativeContentBlock
	systemPrompt       string
	promptText         string
	resumeContextTexts []string
}

func (s *Service) prepareNativeLaunchInput(
	rec SessionRecord,
	launchMode nativeLaunchMode,
	modelID, systemPrompt, promptText string,
	storedParts, deliveryParts []MessagePart,
) nativeLaunchInput {
	if launchMode == nativeLaunchReplayPendingUser {
		fullHistory := s.projectCanonicalNativeHistory(rec.WorktreePath, rec.Turns, rec.ProviderID, modelID)
		if len(fullHistory) > 0 && fullHistory[len(fullHistory)-1].Role == "user" && !hasNativeToolResult(fullHistory[len(fullHistory)-1].Content) {
			history := fullHistory[:len(fullHistory)-1]
			userBlocks := fullHistory[len(fullHistory)-1].Content
			userBlocks = s.applyPendingUserConcurrentNotice(rec, userBlocks)
			projectMemory, handoffMemory := memstore.NativeMemoryBlocks(rec, false)
			systemPrompt, history, userBlocks = applyNativeMemoryBlocks(rec, false, systemPrompt, projectMemory, "", handoffMemory, history, userBlocks)
			return nativeLaunchInput{
				history:      history,
				userBlocks:   userBlocks,
				systemPrompt: systemPrompt,
				promptText:   firstNonEmptyStr(promptText, joinNativeTextBlocks(userBlocks)),
			}
		}
		launchMode = nativeLaunchResumePartial
		promptText = firstNonEmptyStr(promptText, restartContinuationPrompt)
	}

	recovering := launchMode == nativeLaunchResumePartial
	history := s.projectCanonicalNativeHistory(rec.WorktreePath, rec.Turns, rec.ProviderID, modelID)
	noticeParts := storedParts
	if recovering {
		noticeParts = nil
	}
	userBlocks := s.prependConcurrentLocalSessionNotice(rec, buildNativeUserBlocks(promptText, deliveryParts), noticeParts)
	projectMemory, handoffMemory := memstore.NativeMemoryBlocks(rec, recovering)
	notesMemory := ""
	if recovering && !rec.ContextPending && len(history) > 0 {
		_, notesMemory = memstore.NativeMemoryBlocks(rec, false)
	}
	systemPrompt, history, userBlocks = applyNativeMemoryBlocks(rec, recovering, systemPrompt, projectMemory, notesMemory, handoffMemory, history, userBlocks)
	if launchMode == nativeLaunchNew {
		history, userBlocks = mergeTrailingUserHistory(history, userBlocks)
	}
	var resumeTexts []string
	if recovering {
		resumeTexts = extractNativeTextBlocks(userBlocks)
	}
	return nativeLaunchInput{
		history:            history,
		userBlocks:         userBlocks,
		systemPrompt:       systemPrompt,
		promptText:         promptText,
		resumeContextTexts: resumeTexts,
	}
}

func applyNativeMemoryBlocks(
	rec SessionRecord,
	recovering bool,
	systemPrompt, projectMemory, notesMemory, handoffMemory string,
	history []NativeMessage,
	userBlocks []NativeContentBlock,
) (string, []NativeMessage, []NativeContentBlock) {
	if projectMemory != "" && !strings.Contains(systemPrompt, "<project_memory>") {
		systemPrompt = strings.TrimSpace(systemPrompt + "\n\n" + projectMemory)
	}
	if strings.Contains(systemPrompt, "<session_handoff_memory>") {
		return systemPrompt, history, userBlocks
	}
	prependHistoryNote := func(note string) {
		block := NativeContentBlock{Type: "text", Text: strings.TrimSpace(note)}
		if history[0].Role == "user" {
			history[0].Content = append([]NativeContentBlock{block}, history[0].Content...)
		} else {
			history = append([]NativeMessage{{Role: "user", Content: []NativeContentBlock{block}}}, history...)
		}
	}
	if recovering && !rec.ContextPending && len(history) > 0 {
		// Preserve the stable authored-note prefix at history[0] so recovery
		// turns stay byte-identical to both the interrupted turn and Turn N+1.
		if notesMemory != "" {
			prependHistoryNote(notesMemory)
		}
		if handoffMemory != "" && handoffMemory != notesMemory {
			userBlocks = append([]NativeContentBlock{{Type: "text", Text: strings.TrimSpace(handoffMemory)}}, userBlocks...)
		}
		return systemPrompt, history, userBlocks
	}
	if handoffMemory != "" {
		block := NativeContentBlock{Type: "text", Text: strings.TrimSpace(handoffMemory)}
		if rec.ContextPending || recovering || len(history) == 0 {
			userBlocks = append([]NativeContentBlock{block}, userBlocks...)
		} else {
			prependHistoryNote(handoffMemory)
		}
	}
	return systemPrompt, history, userBlocks
}

func (s *Service) applyPendingUserConcurrentNotice(rec SessionRecord, userBlocks []NativeContentBlock) []NativeContentBlock {
	if len(userBlocks) == 0 {
		return userBlocks
	}
	targetTurnID := ""
	alreadyRecorded := false
	for i := len(rec.Turns) - 1; i >= 0; i-- {
		t := rec.Turns[i]
		if !strings.EqualFold(strings.TrimSpace(t.Info.Role), "user") {
			continue
		}
		if t.Info.SteerDelivery == steerDeliveryPending || t.Info.SteerDelivery == steerNotDelivered {
			continue
		}
		targetTurnID = t.Info.ID
		if len(t.Parts) > 0 && intMetaField(t.Parts[0].Metadata, nativeLocalPeersKey) > 0 {
			alreadyRecorded = true
		}
		break
	}
	if alreadyRecorded {
		return userBlocks
	}
	count := len(s.activeOverlappingLocalPeerSessions(rec))
	if count == 0 {
		return userBlocks
	}
	if targetTurnID != "" && s.store != nil {
		_, _, _ = s.store.UpdateWithoutActivity(rec.ID, func(r *SessionRecord) {
			for i := len(r.Turns) - 1; i >= 0; i-- {
				if r.Turns[i].Info.ID == targetTurnID && len(r.Turns[i].Parts) > 0 {
					if r.Turns[i].Parts[0].Metadata == nil {
						r.Turns[i].Parts[0].Metadata = make(map[string]interface{})
					}
					r.Turns[i].Parts[0].Metadata[nativeLocalPeersKey] = count
					return
				}
			}
		})
	}
	return prependLocalPeerSnapshot(userBlocks, count)
}

func hasAssistantTurnAfter(turns []MessageTurn, checkpointIndex int) bool {
	if checkpointIndex < 0 {
		return false
	}
	for i := checkpointIndex + 1; i < len(turns); i++ {
		if strings.EqualFold(strings.TrimSpace(turns[i].Info.Role), "assistant") {
			return true
		}
	}
	return false
}

func extractNativeTextBlocks(blocks []NativeContentBlock) []string {
	var out []string
	for _, b := range blocks {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			out = append(out, b.Text)
		}
	}
	return out
}

func joinNativeTextBlocks(blocks []NativeContentBlock) string {
	return strings.TrimSpace(strings.Join(extractNativeTextBlocks(blocks), "\n\n"))
}

func buildNativeResumeContextPart(sessionID, asstMsgID string, texts []string) MessagePart {
	copied := append([]string(nil), texts...)
	return MessagePart{
		ID:        "prt_resume_" + asstMsgID,
		SessionID: sessionID,
		MessageID: asstMsgID,
		Type:      nativeResumeContextPartType,
		Metadata: map[string]interface{}{
			nativeResumeBlocksKey: copied,
		},
	}
}

func extractResumeContextBlocks(parts []MessagePart) []NativeContentBlock {
	var out []NativeContentBlock
	for _, p := range parts {
		if p.Type != nativeResumeContextPartType || p.Metadata == nil {
			continue
		}
		switch raw := p.Metadata[nativeResumeBlocksKey].(type) {
		case []string:
			for _, s := range raw {
				if strings.TrimSpace(s) != "" {
					out = append(out, NativeContentBlock{Type: "text", Text: s})
				}
			}
		case []interface{}:
			for _, item := range raw {
				if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
					out = append(out, NativeContentBlock{Type: "text", Text: s})
				}
			}
		}
	}
	return out
}
