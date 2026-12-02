package runner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

const errCodeSteerAlreadyConsumed = "steer_already_consumed"

func (q *nativeSteerQueue) pendingMessageIDsLocked() []string {
	if len(q.items) == 0 {
		return nil
	}
	out := make([]string, 0, len(q.items))
	for _, it := range q.items {
		if id := strings.TrimSpace(it.UserMsgID); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// PendingMessageIDs returns a snapshot of user message IDs still waiting in the
// steer queue (not yet consumed by the running engine).
func (q *nativeSteerQueue) PendingMessageIDs() []string {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.pendingMessageIDsLocked()
}

// RemoveByMsgID atomically removes a still-pending steer item by user message ID.
// Because DrainItems pops q.items under the same mutex, RemoveByMsgID is strictly
// serialized against engine consumption: either recall wins before drain, or
// drain wins and RemoveByMsgID returns ok=false.
//
// When a non-tail steer item is recalled, its pre-steer rollback metadata is
// spliced onto the next queued item so recalling the remaining tail still rolls
// back cleanly to the original state.
func (q *nativeSteerQueue) RemoveByMsgID(msgID string) (removed NativeSteerItem, remaining []string, wasTail bool, ok bool) {
	if q == nil {
		return NativeSteerItem{}, nil, false, false
	}
	target := strings.TrimSpace(msgID)
	if target == "" {
		return NativeSteerItem{}, q.PendingMessageIDs(), false, false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	idx := -1
	for i := range q.items {
		if strings.TrimSpace(q.items[i].UserMsgID) == target {
			idx = i
			break
		}
	}
	if idx < 0 {
		return NativeSteerItem{}, q.pendingMessageIDsLocked(), false, false
	}
	removed = q.items[idx]
	wasTail = idx == len(q.items)-1
	if !wasTail {
		q.items[idx+1].PrevMode = removed.PrevMode
		q.items[idx+1].PrevProviderID = removed.PrevProviderID
		q.items[idx+1].PrevModelID = removed.PrevModelID
		q.items[idx+1].PrevLedger = removed.PrevLedger
	}
	q.items = append(q.items[:idx], q.items[idx+1:]...)
	return removed, q.pendingMessageIDsLocked(), wasTail, true
}

// ClearPending closes the queue and drops any unconsumed steer items.
func (q *nativeSteerQueue) ClearPending() bool {
	return q.CloseAndClear()
}

func (q *nativeSteerQueue) IsClosed() bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	closed := q.closed
	q.mu.Unlock()
	return closed
}

// BeginPush reserves an in-flight steer submission slot before mutating store
// or ledger state. Returns false if the turn has already closed its steer queue
// for completion so the caller falls through to launching a fresh turn.
func (q *nativeSteerQueue) BeginPush() bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return false
	}
	q.inFlightPushes++
	q.mu.Unlock()
	return true
}

func (q *nativeSteerQueue) EndPush() {
	if q == nil {
		return
	}
	q.mu.Lock()
	if q.inFlightPushes > 0 {
		q.inFlightPushes--
		if q.inFlightPushes == 0 && q.pushDoneCh != nil {
			close(q.pushDoneCh)
			q.pushDoneCh = nil
		}
	}
	q.mu.Unlock()
}

// CommitPush enqueues item and releases the caller's BeginPush reservation.
func (q *nativeSteerQueue) CommitPush(item NativeSteerItem) bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	accepted := !q.closed
	if accepted {
		q.items = append(q.items, item)
		if q.notify != nil {
			close(q.notify)
			q.notify = nil
		}
	}
	if q.inFlightPushes > 0 {
		q.inFlightPushes--
		if q.inFlightPushes == 0 && q.pushDoneCh != nil {
			close(q.pushDoneCh)
			q.pushDoneCh = nil
		}
	}
	q.mu.Unlock()
	return accepted
}

// TryCloseForFinish waits for any in-flight steer submissions to settle, then
// atomically closes the queue if empty. Returns false when pending items exist
// so the turn continues and executes them instead of dropping them at finish.
func (q *nativeSteerQueue) TryCloseForFinish(ctx context.Context) bool {
	if q == nil {
		return true
	}
	for {
		q.mu.Lock()
		if q.closed {
			q.mu.Unlock()
			return true
		}
		if len(q.items) > 0 {
			q.mu.Unlock()
			return false
		}
		if q.inFlightPushes > 0 {
			if q.pushDoneCh == nil {
				q.pushDoneCh = make(chan struct{})
			}
			ch := q.pushDoneCh
			q.mu.Unlock()
			select {
			case <-ch:
			case <-ctx.Done():
				q.CloseAndClear()
				return true
			}
			continue
		}
		q.closed = true
		q.mu.Unlock()
		return true
	}
}

// CloseAndClear immediately closes the queue and drops any unconsumed steer
// items (used on turn abort, error, or final defer cleanup), recording dropped
// user message IDs so turn teardown can clear their task-ledger entries.
func (q *nativeSteerQueue) CloseAndClear() bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	q.closed = true
	had := len(q.items) > 0
	if had {
		q.needsClearEmit = true
	}
	for _, it := range q.items {
		if id := strings.TrimSpace(it.UserMsgID); id != "" {
			q.droppedUserIDs = append(q.droppedUserIDs, id)
		}
	}
	q.items = nil
	if q.pushDoneCh != nil {
		close(q.pushDoneCh)
		q.pushDoneCh = nil
	}
	q.mu.Unlock()
	return had
}

func (q *nativeSteerQueue) snapshotPendingIDsForEmit() []string {
	if q == nil {
		return []string{}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		q.needsClearEmit = false
		return []string{}
	}
	out := make([]string, 0, len(q.items))
	for _, it := range q.items {
		if id := strings.TrimSpace(it.UserMsgID); id != "" {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		q.needsClearEmit = false
	}
	return out
}

func (q *nativeSteerQueue) consumeClearEmit() bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.needsClearEmit || len(q.items) > 0 {
		return false
	}
	q.needsClearEmit = false
	return true
}

// DroppedUserMsgIDs returns a copy of user message IDs dropped by CloseAndClear.
func (q *nativeSteerQueue) DroppedUserMsgIDs() []string {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.droppedUserIDs) == 0 {
		return nil
	}
	out := make([]string, len(q.droppedUserIDs))
	copy(out, q.droppedUserIDs)
	return out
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

	removed, _, wasTail, found := q.RemoveByMsgID(msgID)
	if !found {
		remaining := s.broadcastPendingSteer(sessionID, q)
		writeJSON(w, http.StatusConflict, map[string]interface{}{
			"error":             "steer message has already been consumed or is no longer pending",
			"code":              errCodeSteerAlreadyConsumed,
			"messageID":         msgID,
			"pendingMessageIDs": remaining,
		})
		return
	}

	s.userSkillByMsg.Delete(msgID)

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
		if wasTail {
			if removed.PrevMode != "" && rec.Mode != removed.PrevMode {
				rec.Mode = removed.PrevMode
				metaChanged = true
			}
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
	if wasTail && removed.PrevLedger != nil {
		s.restoreInflightSteer(sessionID, msgID, removed.PrevLedger)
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
