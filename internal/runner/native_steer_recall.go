package runner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

const errCodeSteerAlreadyConsumed = "steer_already_consumed"

const (
	steerDeliveryPending = "pending"
	steerConsumed        = "consumed"
	steerNotDelivered    = "not_delivered"
)

// The queue has already transferred ownership of these IDs to its consumer
// (drain or teardown). Recall cannot remove them now. Don't clone the transcript
// or hold the store lock while publishing updates.
func (s *Service) setNativeSteerDelivery(sessionID string, ids []string, delivery string) {
	if len(ids) == 0 {
		return
	}
	wanted := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		wanted[id] = struct{}{}
	}
	var infos []MessageInfo
	s.store.VisitTurns(sessionID, func(rec SessionRecord) {
		for i := len(rec.Turns) - 1; i >= 0 && len(wanted) > 0; i-- {
			info := rec.Turns[i].Info
			if _, ok := wanted[info.ID]; ok {
				delete(wanted, info.ID)
				if info.Role == "user" && info.SteerDelivery == steerDeliveryPending {
					info.SteerDelivery = delivery
					infos = append(infos, info)
				}
			}
		}
	})
	for _, info := range infos {
		s.broadcast(sessionID, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": info}})
	}
}

// Restart recovery explicitly consumes pending steers covered by its checkpoint.
// Ordinary history replay must not consume them on its own.
func (s *Service) recoverNativeSteerDelivery(rec *SessionRecord, checkpointIndex int, startedAt int64) {
	var consumed, undelivered []string
	for i := range rec.Turns {
		info := &rec.Turns[i].Info
		if info.SteerDelivery != steerDeliveryPending {
			continue
		}
		if i <= checkpointIndex && info.Time.Created >= startedAt {
			consumed = append(consumed, info.ID)
			info.SteerDelivery = steerConsumed
		} else {
			undelivered = append(undelivered, info.ID)
			info.SteerDelivery = steerNotDelivered
		}
	}
	s.setNativeSteerDelivery(rec.ID, consumed, steerConsumed)
	s.setNativeSteerDelivery(rec.ID, undelivered, steerNotDelivered)
}

// Called only when abandoning a stored native checkpoint with no live queue.
func (s *Service) abandonPendingNativeSteers(sessionID string) {
	var ids []string
	s.store.VisitTurns(sessionID, func(rec SessionRecord) {
		for _, turn := range rec.Turns {
			if turn.Info.SteerDelivery == steerDeliveryPending {
				ids = append(ids, turn.Info.ID)
			}
		}
	})
	if len(ids) > 0 {
		s.setNativeSteerDelivery(sessionID, ids, steerNotDelivered)
		s.store.FlushSession(sessionID)
	}
}

func (s *Service) steerNativeTurn(sessionID, promptText string) bool {
	s.mu.Lock()
	ap := s.procs[sessionID]
	s.mu.Unlock()
	if ap == nil || ap.runtime != string(RuntimeNative) || ap.wasAborted() || ap.steerQueue == nil {
		return false
	}
	return ap.steerQueue.Push(promptText)
}

// rollbackUncommittedNativeSteer undoes speculative store, snapshot, skill,
// ledger, and request-admission writes when CommitPush loses a race against a
// concurrent turn abort/error closing the steer queue, allowing the caller to
// fall through cleanly to launching a fresh turn for the prompt.
func (s *Service) rollbackUncommittedNativeSteer(
	sessionID string,
	ap *activeProcess,
	steerMsgID, clientReqID, prevMode, prevProviderID, prevModelID string,
	prevLedger *InflightTurnEntry,
) {
	s.userSkillByMsg.Delete(steerMsgID)
	s.userSubagentByMsg.Delete(steerMsgID)
	metaChanged := false
	updated, updatedOK, _ := s.store.UpdateWithoutActivity(sessionID, func(rec *SessionRecord) {
		for i := len(rec.Turns) - 1; i >= 0; i-- {
			if rec.Turns[i].Info.ID == steerMsgID && rec.Turns[i].Info.Role == "user" {
				rec.Turns = append(rec.Turns[:i], rec.Turns[i+1:]...)
				break
			}
		}
		if rec.Snapshots != nil {
			delete(rec.Snapshots, steerMsgID)
		}
		if prevMode != "" && rec.Mode != prevMode {
			rec.Mode = prevMode
			metaChanged = true
		}
		if rec.ProviderID != prevProviderID {
			rec.ProviderID = prevProviderID
			metaChanged = true
		}
		if rec.ModelID != prevModelID {
			rec.ModelID = prevModelID
			metaChanged = true
		}
	})
	if ap != nil && ap.wasRestarting() {
		if prevLedger != nil {
			s.restoreInflightSteer(sessionID, steerMsgID, prevLedger)
		}
	} else {
		s.clearInflightTurnForUserMsg(sessionID, steerMsgID)
	}
	if clientReqID != "" && s.ledger != nil {
		s.ledger.AbortUncommittedRequest(RequestKindPrompt, sessionID, clientReqID)
	}
	s.broadcast(sessionID, SSEEvent{
		Type: "message.removed",
		Properties: map[string]interface{}{
			"sessionID": sessionID,
			"messageID": steerMsgID,
		},
	})
	if updatedOK && metaChanged {
		s.broadcast(sessionID, SSEEvent{
			Type:       "session.updated",
			Properties: map[string]interface{}{"info": s.sessionInfo(updated)},
		})
	}
}

func nativeSteerBoundaryFinish(err error, finish string) string {
	if err != nil {
		return "tool-calls" // The old response ended without a final answer; the accepted steer continues it.
	}
	return firstNonEmptyStr(finish, "stop")
}

func closeOrDrainLateSteer(ctx context.Context, steerQ *nativeSteerQueue, drain func() []NativeSteerItem) []NativeSteerItem {
	for !steerQ.TryCloseForFinish(ctx) {
		if items := drain(); len(items) > 0 {
			return items
		}
	}
	return nil
}

// prepareLateSteerTurnRequest builds a continuation NativeTurnRequest for steer
// items that arrived in the narrow window after eng.RunTurn completed its final
// step check and before steerQ.TryCloseForFinish closed the queue.
func (s *Service) prepareLateSteerTurnRequest(
	rec SessionRecord,
	base NativeTurnRequest,
	steerQ *nativeSteerQueue,
	items []NativeSteerItem,
	curAsstID, curMode, curProviderID, curModelID, curEffort string,
) (NativeTurnRequest, string) {
	if m, p, mdl, eff := steerQ.TakeConfig(); m != "" || p != "" || mdl != "" || eff != "" {
		if m != "" {
			curMode = m
		}
		if p != "" {
			curProviderID = p
		}
		if mdl != "" {
			curModelID = mdl
		}
		if eff != "" {
			curEffort = eff
		}
	}
	next := base
	if curMode != "" {
		next.Mode = curMode
	}
	if curProviderID != "" {
		next.ProviderID = curProviderID
	}
	if curModelID != "" {
		next.ModelID = curModelID
	}
	next.Effort = curEffort

	excludeUserIDs := make(map[string]struct{}, len(items))
	trimmedCurAsstID := strings.TrimSpace(curAsstID)
	var prompts []string
	var blocks []NativeContentBlock
	for _, it := range items {
		if id := strings.TrimSpace(it.UserMsgID); id != "" {
			excludeUserIDs[id] = struct{}{}
		}
		if txt := strings.TrimSpace(it.Prompt); txt != "" {
			prompts = append(prompts, txt)
		}
		if len(it.Blocks) > 0 {
			blocks = append(blocks, it.Blocks...)
		} else if txt := strings.TrimSpace(it.Prompt); txt != "" {
			blocks = append(blocks, NativeContentBlock{Type: "text", Text: txt})
		}
	}
	next.UserPrompt = strings.Join(prompts, "\n\n")
	next.UserBlocks = blocks

	if latest, ok := s.store.Get(rec.ID); ok {
		prior := make([]MessageTurn, 0, len(latest.Turns))
		for _, turn := range latest.Turns {
			tid := strings.TrimSpace(turn.Info.ID)
			if _, skip := excludeUserIDs[tid]; skip {
				continue
			}
			// Only exclude the newly-allocated empty assistant shell; if a
			// synthetic steer did not advance curAsstID, keep the completed
			// prior assistant turn in history.
			if trimmedCurAsstID != "" && tid == trimmedCurAsstID && len(turn.Parts) == 0 {
				continue
			}
			prior = append(prior, turn)
		}
		next.History = s.projectCanonicalNativeHistory(rec.WorktreePath, prior, next.ProviderID, next.ModelID)
		next.History, next.UserBlocks = mergeTrailingUserHistory(next.History, next.UserBlocks)
		next.InitialTodos = extractLatestSessionTodos(latest.Turns)
	}
	return next, curEffort
}

// pendingSteerSessions maps each busy native session that currently has
// unconsumed steering messages to its ordered pending user message IDs.
func (s *Service) pendingSteerSessions() map[string][]string {
	type pair struct {
		id string
		q  *nativeSteerQueue
	}
	s.mu.Lock()
	pairs := make([]pair, 0, len(s.procs))
	for id, ap := range s.procs {
		if ap == nil || ap.runtime != string(RuntimeNative) || ap.steerQueue == nil || ap.wasAborted() {
			continue
		}
		pairs = append(pairs, pair{id: id, q: ap.steerQueue})
	}
	s.mu.Unlock()

	out := make(map[string][]string)
	for _, p := range pairs {
		if ids := p.q.PendingMessageIDs(); len(ids) > 0 {
			out[p.id] = ids
		}
	}
	return out
}

// broadcastPendingSteer emits the authoritative pending steer message IDs for a
// session and returns that exact snapshot. Acquiring q.emitMu around reading
// PendingMessageIDs + broadcasting prevents an older goroutine (e.g. push) from
// delivering a stale non-empty list after a newer goroutine (e.g. drain or
// recall) has already emitted [].
func (s *Service) broadcastPendingSteer(sessionID string, q *nativeSteerQueue) []string {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return []string{}
	}
	if q != nil {
		q.emitMu.Lock()
		defer q.emitMu.Unlock()
	}
	ids := q.snapshotPendingIDsForEmit()
	s.broadcast(sessionID, SSEEvent{
		Type: "session.steer.updated",
		Properties: map[string]interface{}{
			"sessionID":  sessionID,
			"messageIDs": ids,
		},
	})
	return ids
}

// broadcastPendingSteerIfNeeded emits an empty session.steer.updated event at
// most once after CloseAndClear dropped queued steers, coordinating under
// q.emitMu so concurrent abort and turn-teardown paths never lose or duplicate
// the clear notification.
func (s *Service) broadcastPendingSteerIfNeeded(sessionID string, q *nativeSteerQueue) {
	if s == nil || q == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	q.emitMu.Lock()
	defer q.emitMu.Unlock()
	if !q.consumeClearEmit() {
		return
	}
	s.broadcast(sessionID, SSEEvent{
		Type: "session.steer.updated",
		Properties: map[string]interface{}{
			"sessionID":  sessionID,
			"messageIDs": []string{},
		},
	})
}

func (s *Service) restoreInflightSteer(sessionID, recalledMsgID string, prev *InflightTurnEntry) {
	if s == nil || s.ledger == nil || prev == nil {
		return
	}
	s.ledger.RestoreSteer(sessionID, recalledMsgID, *prev)
}

func (s *Service) handleSessionRecallSteer(w http.ResponseWriter, r *http.Request, sessionID string) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		MessageID string `json:"messageID"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil || strings.TrimSpace(body.MessageID) == "" {
		writeJSONError(w, http.StatusBadRequest, "messageID is required")
		return
	}
	msgID := strings.TrimSpace(body.MessageID)

	unlock := s.turnMu.lock(sessionID)
	defer unlock()

	meta, ok := s.store.Meta(sessionID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "session not found")
		return
	}
	if reqDir := strings.TrimSpace(r.URL.Query().Get("directory")); reqDir != "" &&
		normalizeComparePath(reqDir) != normalizeComparePath(meta.WorktreePath) &&
		normalizeComparePath(reqDir) != normalizeComparePath(meta.ProjectDir) {
		writeJSONError(w, http.StatusForbidden, "session directory does not match its sandbox")
		return
	}
	if meta.Subagent {
		writeJSONError(w, http.StatusConflict, errSubagentSessionReadOnly.Error())
		return
	}

	s.mu.Lock()
	ap := s.procs[sessionID]
	var q *nativeSteerQueue
	if ap != nil && ap.runtime == string(RuntimeNative) && !ap.wasAborted() {
		q = ap.steerQueue
	}
	s.mu.Unlock()

	if q == nil {
		s.broadcastPendingSteer(sessionID, nil)
		writeJSON(w, http.StatusConflict, map[string]interface{}{
			"error":             "steer message has already been consumed or is no longer pending",
			"code":              errCodeSteerAlreadyConsumed,
			"messageID":         msgID,
			"pendingMessageIDs": []string{},
		})
		return
	}

	res := q.RemoveByMsgIDDetailed(msgID)
	if !res.Found {
		remaining := s.broadcastPendingSteer(sessionID, q)
		writeJSON(w, http.StatusConflict, map[string]interface{}{
			"error":             "steer message has already been consumed or is no longer pending",
			"code":              errCodeSteerAlreadyConsumed,
			"messageID":         msgID,
			"pendingMessageIDs": remaining,
		})
		return
	}
	removed := res.Removed

	s.userSkillByMsg.Delete(msgID)
	s.userSubagentByMsg.Delete(msgID)

	metaChanged := false
	updated, updatedOK, updateErr := s.store.UpdateWithoutActivity(sessionID, func(rec *SessionRecord) {
		for i := len(rec.Turns) - 1; i >= 0; i-- {
			if rec.Turns[i].Info.ID == msgID && rec.Turns[i].Info.Role == "user" {
				rec.Turns = append(rec.Turns[:i], rec.Turns[i+1:]...)
				break
			}
		}
		if rec.Snapshots != nil {
			delete(rec.Snapshots, msgID)
		}
		if res.WasTail || res.RollbackMode {
			if removed.PrevMode != "" && rec.Mode != removed.PrevMode {
				rec.Mode = removed.PrevMode
				metaChanged = true
			}
		}
		if res.WasTail || res.RollbackModel {
			if rec.ProviderID != removed.PrevProviderID {
				rec.ProviderID = removed.PrevProviderID
				metaChanged = true
			}
			if rec.ModelID != removed.PrevModelID {
				rec.ModelID = removed.PrevModelID
				metaChanged = true
			}
		}
	})
	if updateErr != nil {
		s.broadcastPendingSteer(sessionID, q)
		writeJSONError(w, http.StatusInternalServerError, updateErr.Error())
		return
	}
	if res.WasTail && removed.PrevLedger != nil {
		s.restoreInflightSteer(sessionID, msgID, removed.PrevLedger)
	} else if !res.WasTail && (res.RollbackMode || res.RollbackModel) && s.ledger != nil {
		if curEntry, ok := s.ledger.GetEntry(sessionID); ok {
			nextEntry := curEntry
			ledgerChanged := false
			if res.RollbackMode && removed.PrevMode != "" && nextEntry.Mode != removed.PrevMode {
				nextEntry.Mode = removed.PrevMode
				ledgerChanged = true
			}
			if res.RollbackModel && (nextEntry.ProviderID != removed.PrevProviderID || nextEntry.ModelID != removed.PrevModelID) {
				nextEntry.ProviderID = removed.PrevProviderID
				nextEntry.ModelID = removed.PrevModelID
				ledgerChanged = true
			}
			if ledgerChanged {
				s.ledger.RestoreSteer(sessionID, curEntry.UserMsgID, nextEntry)
			}
		}
	}

	s.broadcast(sessionID, SSEEvent{
		Type: "message.removed",
		Properties: map[string]interface{}{
			"sessionID": sessionID,
			"messageID": msgID,
		},
	})
	remaining := s.broadcastPendingSteer(sessionID, q)
	if updatedOK && metaChanged {
		s.broadcast(sessionID, SSEEvent{
			Type:       "session.updated",
			Properties: map[string]interface{}{"info": s.sessionInfo(updated)},
		})
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":                true,
		"recalled":          true,
		"messageID":         msgID,
		"pendingMessageIDs": remaining,
	})
}
