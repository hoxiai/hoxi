package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const appendedTaskPromptPrefix = "[Additional task appended by user while you are working — do not abandon or undo your ongoing work; incorporate and complete this task cleanly as part of this session:]"

func (s *Service) nextNativeAssistantMessageID(nowMs int64) string {
	s.mu.Lock()
	s.seqSeed++
	seq := s.seqSeed
	s.mu.Unlock()
	return fmt.Sprintf("msg_a_%d_%d", nowMs+1, seq)
}

func (s *Service) pruneEmptyAssistantTurn(sessionID, asstMsgID string) {
	if s == nil || s.store == nil || sessionID == "" || asstMsgID == "" {
		return
	}
	removed := false
	_, _, _ = s.store.UpdateWithoutActivity(sessionID, func(r *SessionRecord) {
		for i := len(r.Turns) - 1; i >= 0; i-- {
			if r.Turns[i].Info.ID == asstMsgID && r.Turns[i].Info.Role == "assistant" && len(r.Turns[i].Parts) == 0 {
				r.Turns = append(r.Turns[:i], r.Turns[i+1:]...)
				removed = true
				return
			}
		}
	})
	if removed {
		s.broadcast(sessionID, SSEEvent{
			Type: "message.removed",
			Properties: map[string]interface{}{
				"sessionID": sessionID,
				"messageID": asstMsgID,
			},
		})
	}
}

// trySteerBusyNativePrompt handles a user submission arriving while a native
// in-process turn is actively running. Instead of aborting the running turn, it
// persists the user's steer message, deduplicates retries via clientRequestId,
// supersedes any unexecuted pending approval/question, and queues the steer
// item for the next safe model step boundary.
func (s *Service) trySteerBusyNativePrompt(
	ctx context.Context,
	rec SessionRecord,
	body PromptRequest,
	promptText, turnDirective, clientReqID, reqDigest string,
	fileParts []MessagePart,
	delegatedSubagent *ResolvedDelegatedSubagent,
) (handled bool, httpStatus int, receipt PromptReceipt, err error) {
	s.mu.Lock()
	ap := s.procs[rec.ID]
	busy := ap != nil && ap.runtime == string(RuntimeNative) && !ap.wasAborted() && !ap.hasPendingError() && ap.steerQueue != nil && !ap.steerQueue.IsClosed()
	s.mu.Unlock()
	if !busy {
		return false, 0, PromptReceipt{}, nil
	}

	explicitMode := strings.TrimSpace(body.Agent) != ""
	explicitModel := body.Model != nil && strings.TrimSpace(body.Model.ModelID) != ""
	mode := firstNonEmptyStr(body.Agent, rec.Mode, "build")
	modelID := rec.ModelID
	providerID := rec.ProviderID
	if explicitModel {
		modelID = strings.TrimSpace(body.Model.ModelID)
		if strings.TrimSpace(body.Model.ProviderID) != "" {
			providerID = strings.TrimSpace(body.Model.ProviderID)
		}
	}
	modeBeforeSlash := mode
	providerBeforeSlash := providerID
	modelBeforeSlash := modelID
	llmPromptText, resolvedMode, resolvedProvID, resolvedModelID, _ := resolveSlashCommandAndAgentOverrides(
		promptText,
		rec.WorktreePath,
		mode,
		providerID,
		modelID,
	)
	if resolvedMode != modeBeforeSlash {
		explicitMode = true
		if delegatedSubagent != nil {
			reResolved, statusCode, subErr := resolveDelegatedSubagent(rec.WorktreePath, resolvedMode, body.Subagent, string(RuntimeNative))
			if subErr != nil {
				return true, statusCode, PromptReceipt{}, subErr
			}
			delegatedSubagent = &reResolved
		}
	}
	if resolvedProvID != providerBeforeSlash || resolvedModelID != modelBeforeSlash {
		explicitModel = true
	}
	mode = resolvedMode
	resolvedSkill, skillErr := s.resolveTurnSkill(ctx, rec, mode, body.SkillSelection)
	if skillErr != nil {
		return true, http.StatusConflict, PromptReceipt{}, skillErr
	}
	turnProviderID, turnModelID, persistProviderID, persistModelID := s.resolveNativeTurnModel(resolvedProvID, resolvedModelID)
	providerID = turnProviderID
	modelID = turnModelID
	effort := strings.TrimSpace(body.Variant)

	s.mu.Lock()
	curAP := s.procs[rec.ID]
	if curAP == nil || curAP != ap || curAP.wasAborted() || curAP.hasPendingError() || curAP.steerQueue == nil {
		s.mu.Unlock()
		return false, 0, PromptReceipt{}, nil
	}
	if !curAP.steerQueue.BeginPush() {
		s.mu.Unlock()
		return false, 0, PromptReceipt{}, nil
	}
	s.seqSeed++
	seq := s.seqSeed
	s.mu.Unlock()

	committed := false
	defer func() {
		if !committed {
			ap.steerQueue.EndPush()
		}
	}()

	now := time.Now().UnixMilli()
	steerMsgID := fmt.Sprintf("msg_u_%d_%d", now, seq)

	if clientReqID != "" && s.ledger != nil {
		if adm := s.ledger.AdmitRequest(RequestKindPrompt, rec.ID, rec.ID, clientReqID, reqDigest, map[string]string{"userMsgID": steerMsgID}); adm.State != RequestAdmissionNew {
			if adm.State == RequestAdmissionDone {
				var cached PromptReceipt
				if uErr := json.Unmarshal(adm.ResponseBody, &cached); uErr == nil {
					cached.Deduplicated = true
					return true, adm.HTTPStatus, cached, nil
				}
			}
			return true, adm.HTTPStatus, PromptReceipt{}, &CodedRequestError{
				HTTPStatus:      adm.HTTPStatus,
				Code:            adm.ErrorCode,
				Message:         adm.ErrorMessage,
				ClientRequestID: clientReqID,
			}
		}
	}

	isAppend := strings.EqualFold(strings.TrimSpace(body.SteerMode), SteerModeAppend)
	userInfo := MessageInfo{
		ID:            steerMsgID,
		SessionID:     rec.ID,
		Role:          "user",
		Time:          MessageTime{Created: now},
		Agent:         mode,
		ModelID:       modelID,
		ProviderID:    providerID,
		ContinueTask:  body.ContinueTask,
		SteerDelivery: steerDeliveryPending,
	}
	if isAppend {
		userInfo.SteerMode = SteerModeAppend
	}
	storedParts, deliveryParts, steerPrompt := s.prepareTurnAttachmentsForModel(rec, providerID, modelID, false, now, seq, steerMsgID, llmPromptText, fileParts)
	if llmPromptText != promptText {
		for i := range storedParts {
			if storedParts[i].Type == "text" {
				storedParts[i].Text = promptText
				break
			}
		}
	}
	steerPrompt = withTurnDirective(turnDirective, steerPrompt)
	if body.SkillSelection != nil {
		s.recordUserSkillOverride(steerMsgID, promptText, body.SkillSelection)
		storedParts, deliveryParts = applySkillSelectionToTurnParts(
			rec.ID,
			steerMsgID,
			now,
			seq,
			llmPromptText,
			body.SkillSelection,
			true,
			resolvedSkill.Content,
			storedParts,
			deliveryParts,
		)
		steerPrompt = formatInlineSkillPrompt(body.SkillSelection.Name, resolvedSkill.Content, "") + "\n\n" + steerPrompt
	}
	if delegatedSubagent != nil {
		s.recordUserSubagentOverride(steerMsgID, promptText, delegatedSubagent)
		storedParts, deliveryParts = applyDelegatedSubagentToTurnParts(
			rec.ID,
			steerMsgID,
			now,
			seq,
			promptText,
			delegatedSubagent,
			false,
			storedParts,
			deliveryParts,
		)
		steerPrompt = formatDelegatedSubagentDirective(*delegatedSubagent) + "\n\n" + steerPrompt
	}
	if isAppend && strings.TrimSpace(steerPrompt) != "" {
		steerPrompt = appendedTaskPromptPrefix + "\n\n" + steerPrompt
	}
	attachNativeModelText(storedParts, steerPrompt)

	var prevMode, prevProviderID, prevModelID string
	_, _, _ = s.store.UpdateMetadata(rec.ID, func(r *SessionMetadata) {
		prevMode = r.Mode
		prevProviderID = r.ProviderID
		prevModelID = r.ModelID
		if explicitMode {
			r.Mode = mode
		}
		if persistModelID != "" {
			r.ModelID = persistModelID
		}
		if persistProviderID != "" {
			r.ProviderID = persistProviderID
		}
	})
	s.recordTurnSnapshot(rec.ID, steerMsgID)

	// Persist and broadcast the user's steer turn immediately so UI & disk stay in sync.
	evts := make([]SSEEvent, 0, 1+len(storedParts))
	evts = append(evts, SSEEvent{
		Type:       "message.updated",
		Properties: map[string]interface{}{"info": userInfo},
	})
	for _, sp := range storedParts {
		evts = append(evts, SSEEvent{
			Type:       "message.part.updated",
			Properties: map[string]interface{}{"part": sp},
		})
	}
	s.broadcast(rec.ID, evts...)

	var prevLedger *InflightTurnEntry
	if s.ledger != nil {
		if entry, ok := s.ledger.GetEntry(rec.ID); ok {
			cp := entry
			prevLedger = &cp
		}
	}
	s.updateInflightSteer(rec.ID, steerMsgID, mode, providerID, modelID, effort, steerPrompt)
	committed = true
	steerItemMode := ""
	if explicitMode {
		steerItemMode = mode
	}
	if !ap.steerQueue.CommitPush(NativeSteerItem{
		UserMsgID:       steerMsgID,
		Prompt:          steerPrompt,
		Blocks:          buildNativeUserBlocks(steerPrompt, deliveryParts),
		NonInterrupting: isAppend,
		Mode:            steerItemMode,
		ProviderID:      providerID,
		ModelID:         modelID,
		Effort:          effort,
		ExplicitMode:    explicitMode,
		ExplicitModel:   explicitModel,
		PrevMode:        prevMode,
		PrevProviderID:  prevProviderID,
		PrevModelID:     prevModelID,
		PrevLedger:      prevLedger,
	}) {
		s.rollbackUncommittedNativeSteer(rec.ID, ap, steerMsgID, clientReqID, prevMode, prevProviderID, prevModelID, prevLedger)
		return false, 0, PromptReceipt{}, nil
	}
	s.broadcastPendingSteer(rec.ID, ap.steerQueue)
	ap.stall.touch(time.Now())

	// Preemptive steering supersedes any pending approval or question so the
	// engine advances immediately. Non-interrupting append leaves in-flight
	// approvals and questions intact.
	if !isAppend {
		s.cancelPendingSessionApprovals(rec.ID, "Superseded by a new user steering message — follow the latest user instructions instead.")
	}

	_ = ctx
	receipt = PromptReceipt{
		OK:              true,
		InstructionID:   seq,
		MessageID:       steerMsgID,
		ClientRequestID: clientReqID,
	}
	if clientReqID != "" && s.ledger != nil {
		if raw, mErr := json.Marshal(receipt); mErr == nil {
			s.ledger.CompleteRequest(RequestKindPrompt, rec.ID, rec.ID, clientReqID, reqDigest, http.StatusOK, raw, map[string]string{"userMsgID": steerMsgID})
		}
	} else {
		s.storePromptReceipt(rec.ID, clientReqID, receipt)
	}
	return true, http.StatusOK, receipt, nil
}

// resumeNativeTurnFromLedger resumes an interrupted native Go Agent turn from
// its persisted SessionRecord.Turns + task-ledger.json checkpoint without
// re-executing already-completed mutating tool calls or approvals.
func (s *Service) resumeNativeTurnFromLedger(_ context.Context, rec SessionRecord, entry InflightTurnEntry) error {
	s.mu.Lock()
	eng := s.nativeEngine
	s.mu.Unlock()
	if eng == nil {
		return errors.New("native Go agent engine is not configured")
	}

	nowMs := time.Now().UnixMilli()
	s.settleSessionInFlightParts(rec.ID, nowMs, false)
	s.clearInterruptedTurnAbortError(rec.ID)

	mode := firstNonEmptyStr(entry.Mode, rec.Mode, "build")
	rawProviderID := firstNonEmptyStr(entry.ProviderID, rec.ProviderID)
	rawModelID := firstNonEmptyStr(entry.ModelID, rec.ModelID)
	providerID, modelID, persistProviderID, persistModelID := s.resolveNativeTurnModel(rawProviderID, rawModelID)
	effort := strings.TrimSpace(entry.Effort)

	updated, _, _ := s.store.Update(rec.ID, func(r *SessionRecord) {
		r.Runtime = string(RuntimeNative)
		r.ExternalID = ""
		r.Mode = mode
		if persistProviderID != "" {
			r.ProviderID = persistProviderID
		}
		if persistModelID != "" {
			r.ModelID = persistModelID
		}
	})
	if updated.ID != "" {
		rec = updated
	} else if latest, ok := s.store.Get(rec.ID); ok {
		rec = latest
	}
	if providerID != "" {
		rec.ProviderID = providerID
	}

	nativeSystem := s.restoredCallerSystem(rec, mode, entry.CallerSystem)
	nativeSystem.text = buildTurnSystemPrompt(rec, nativeSystem.text)

	s.mu.Lock()
	s.seqSeed++
	seq := s.seqSeed
	s.mu.Unlock()

	userMsgID := firstNonEmptyStr(entry.UserMsgID, fmt.Sprintf("msg_u_%d_%d", nowMs, seq))
	asstMsgID := fmt.Sprintf("msg_a_%d_%d", nowMs+1, seq)

	hasPersistedTurn, checkpointIndex := false, -1
	if strings.TrimSpace(entry.UserMsgID) != "" {
		for i, t := range rec.Turns {
			if t.Info.ID == entry.UserMsgID {
				hasPersistedTurn = true
				checkpointIndex = i
				break
			}
		}
	}
	s.recoverNativeSteerDelivery(&rec, checkpointIndex, entry.StartedAt)
	if !hasPersistedTurn && entry.StartedAt > 0 && len(rec.Turns) > 0 {
		last := rec.Turns[len(rec.Turns)-1]
		if last.Info.Time.Created >= entry.StartedAt {
			hasPersistedTurn = true
		}
	}

	entry.Runtime = string(RuntimeNative)
	entry.ExternalID = ""
	entry.UserMsgID = userMsgID
	entry.AsstMsgID = asstMsgID
	entry.GracefulRestart = false
	entry.RecoveryCount++
	entry.UpdatedAt = nowMs
	s.recordInflightTurn(entry)

	userInfo := MessageInfo{
		ID:          userMsgID,
		SessionID:   rec.ID,
		Role:        "user",
		Time:        MessageTime{Created: firstPositiveInt64(entry.StartedAt, nowMs)},
		Agent:       mode,
		GoalActive:  entry.GoalActive,
		ServiceTier: fastServiceTierValue(entry.FastMode && !rec.Subagent && s.ApprovalPolicy().Mode != ApprovalModeUnattended),
		ModelID:     modelID,
		ProviderID:  rec.ProviderID,
	}

	continuationPrompt := buildRestartContinuationPrompt(entry)
	if !hasPersistedTurn {
		promptBody := strings.TrimSpace(entry.PromptText)
		if promptBody == "" {
			promptBody = continuationPrompt
		}
		part := MessagePart{
			ID:        fmt.Sprintf("prt_%d_%d_txt", nowMs, seq),
			SessionID: rec.ID,
			MessageID: userMsgID,
			Type:      "text",
			Text:      promptBody,
		}
		return s.launchNativeTurn(rec, mode, modelID, effort, nativeSystem, promptBody, userInfo, []MessagePart{part}, asstMsgID, nativeLaunchNew, fromLedgerOrchestrator(entry.Orchestrator), part)
	}

	if checkpointIndex >= 0 && !hasAssistantTurnAfter(rec.Turns, checkpointIndex) &&
		strings.EqualFold(strings.TrimSpace(rec.Turns[checkpointIndex].Info.Role), "user") {
		return s.launchNativeTurn(rec, mode, modelID, effort, nativeSystem, strings.TrimSpace(entry.PromptText), userInfo, nil, asstMsgID, nativeLaunchReplayPendingUser, fromLedgerOrchestrator(entry.Orchestrator))
	}

	return s.launchNativeTurn(rec, mode, modelID, effort, nativeSystem, continuationPrompt, userInfo, nil, asstMsgID, nativeLaunchResumePartial, fromLedgerOrchestrator(entry.Orchestrator))
}
