package runner

import (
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

// ClearPending drops any unconsumed steer items (e.g. when a turn aborts or
// errors before draining) and reports whether any items were present.
func (q *nativeSteerQueue) ClearPending() bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	had := len(q.items) > 0
	q.items = nil
	q.mu.Unlock()
	return had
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
	ids := q.PendingMessageIDs()
	if ids == nil {
		ids = []string{}
	}
	s.broadcast(sessionID, SSEEvent{
		Type: "session.steer.updated",
		Properties: map[string]interface{}{
			"sessionID":  sessionID,
			"messageIDs": ids,
		},
	})
	return ids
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
