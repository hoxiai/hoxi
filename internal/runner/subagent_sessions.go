package runner

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// Subagent child sessions share their parent's worktree and are written only
// by the parent's turn; they never own a worktree, a sandbox or a CLI process.

var errSubagentSessionReadOnly = errors.New("subagent sessions are read-only; continue in the parent conversation")

// childSessionFactory returns the translator hook that persists a subagent's
// child session record next to its parent.
func (s *Service) childSessionFactory(parent SessionRecord, modelID, mode string) func(ChildSessionSpec) (SessionInfo, bool) {
	return func(spec ChildSessionSpec) (SessionInfo, bool) {
		now := time.Now().UnixMilli()
		child := SessionRecord{
			ID:                 GenerateRunnerSessionID(parent.Runtime),
			ProjectID:          parent.ProjectID,
			ParentID:           parent.ID,
			Subagent:           true,
			Runtime:            parent.Runtime,
			ExternalID:         spec.ExternalID,
			ProjectDir:         parent.ProjectDir,
			WorktreePath:       parent.WorktreePath,
			Branch:             parent.Branch,
			SandboxMode:        parent.SandboxMode,
			CommandSandbox:     parent.CommandSandbox,
			WorktreeWritesOnly: parent.WorktreeWritesOnly,
			ReadOnlyPaths:      append([]string(nil), parent.ReadOnlyPaths...),
			WritablePaths:      append([]string(nil), parent.WritablePaths...),
			DeniedTools:        append([]string(nil), parent.DeniedTools...),
			ModelID:            firstNonEmptyStr(spec.ModelID, modelID),
			ProviderID:         firstNonEmptyStr(spec.ProviderID, parent.ProviderID),
			Mode:               firstNonEmptyStr(spec.Mode, mode),
			Agent:              strings.TrimSpace(spec.Agent),
			Title:              firstNonEmptyStr(spec.Title, "Subagent"),
			CreatedAt:          now,
			UpdatedAt:          now,
		}
		if err := s.store.Put(child); err != nil {
			return SessionInfo{}, false
		}
		return s.sessionInfo(child), true
	}
}

// broadcastRouted delivers a turn's events to the session each belongs to and
// keeps child busy state in step with their session.status events.
func (s *Service) broadcastRouted(defaultID string, evts []SSEEvent) {
	for _, evt := range evts {
		sid := eventSessionID(evt)
		if sid == "" {
			sid = defaultID
		}
		if sid != defaultID && evt.Type == "session.status" {
			if st, ok := evt.Properties["status"].(SessionStatus); ok {
				s.setChildBusy(sid, st.Type == "busy")
			}
		}
		s.broadcast(sid, evt)
	}
}

func (s *Service) setChildBusy(id string, busy bool) {
	s.mu.Lock()
	if busy {
		s.childBusy[id] = true
	} else {
		delete(s.childBusy, id)
	}
	s.mu.Unlock()
	if busy {
		if s.subFileCoord != nil {
			s.subFileCoord.BeginTurn(id)
			if rec, ok := s.store.Meta(id); ok && rec.Subagent && strings.TrimSpace(rec.ExternalID) != "" {
				s.transferSyntheticSubagentLease(s.rootLeaseOwner(id), id, rec.ExternalID)
			}
		}
	} else {
		s.releaseSubagentLease(id)
		s.store.FlushSession(id)
	}
	s.store.SetActive(id, busy)
}

// busySessionIDs lists sessions with a CLI process, queued boot resumes, plus running subagents.
func (s *Service) busySessionIDs() []string {
	pending := s.pendingResumeSessionIDs()
	seen := make(map[string]bool, len(pending))
	s.mu.Lock()
	ids := make([]string, 0, len(s.procs)+len(s.childBusy)+len(pending))
	for id, ap := range s.procs {
		if ap == nil || (ap.wasAborted() && !ap.wasSteered()) {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	for id := range s.childBusy {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	for _, id := range pending {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

// deleteChildSessions removes the subagent sessions of a deleted parent so
// they cannot linger as orphans.
func (s *Service) deleteChildSessions(parentID string) {
	for _, info := range s.store.List("") {
		if info.ParentID != parentID {
			continue
		}
		if rec, ok := s.store.Meta(info.ID); ok && rec.Subagent {
			fullRec, _ := s.store.Get(info.ID)
			s.setChildBusy(info.ID, false)
			s.doomLoop.forget(doomLoopScopedKey(parentID, info.ID))
			s.doomLoop.forget(info.ID)
			finishDelete := s.gate.beginSessionDeletion(info.ID)
			s.forgetOpenCodeMappings(info.ID, fullRec, nil)
			if s.attachments != nil {
				s.attachments.DeleteBySession(info.ID)
			}
			if s.store.Delete(info.ID) == nil {
				s.notifySessionDeleted(info.ID)
			}
			finishDelete()
			s.broadcast(info.ID, SSEEvent{Type: "session.deleted", Properties: map[string]interface{}{"sessionID": info.ID}})
		}
	}
}

// maxPersistedAgyChildStep returns the highest Antigravity transcript step
// index already stored on rec (-1 when none), so cross-turn reattachment skips
// earlier-turn rows without missing new ones written around wake-up.
func maxPersistedAgyChildStep(rec SessionRecord) int {
	maxStep := -1
	for _, turn := range rec.Turns {
		for _, p := range turn.Parts {
			for _, marker := range []string{"_reason_", "_text_", "_tool_"} {
				idx := strings.LastIndex(p.ID, marker)
				if idx < 0 {
					continue
				}
				tail := p.ID[idx+len(marker):]
				if cut, _, ok := strings.Cut(tail, "_"); ok {
					tail = cut
				}
				if step, err := strconv.Atoi(tail); err == nil && step > maxStep {
					maxStep = step
				}
			}
		}
	}
	return maxStep
}
