package sessionstore

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// SessionMetadata exposes only fields that can change independently of history.
// Transcript, worktree, runtime and revert mutations retain the full Update path.
type SessionMetadata struct {
	Title, ProjectID, ProviderID, ModelID, Mode, Agent, ExternalID string
	TitleUpdatedAt                                                 int64
	ArchivedAt                                                     int64
	AutoArchived                                                   bool
	UnarchivedAt                                                   int64
	AwaitingReply                                                  bool
	ContextTurnCount                                               int
	ContextPending                                                 bool
	ReadOnlyPaths                                                  []string
	WritablePaths                                                  []string
	CLISystemDigests                                               map[string][]string
	AppSkillCursors                                                map[string]AppSkillCursor
}

// UpdateMetadata persists small session changes without loading or cloning turns.
// The returned record is metadata-only, like Meta; callers needing history use Get.
func (s *Store) UpdateMetadata(id string, fn func(*SessionMetadata)) (SessionRecord, bool, error) {
	return s.updateMetadata(id, true, fn)
}

func (s *Store) updateMetadata(id string, touch bool, fn func(*SessionMetadata)) (SessionRecord, bool, error) {
	ss := s.lockSession(id, false)
	if ss == nil {
		return SessionRecord{}, false, nil
	}
	defer s.finishSession(ss)
	next := ss.rec
	var roCopy, rwCopy []string
	if len(next.ReadOnlyPaths) > 0 {
		roCopy = append([]string(nil), next.ReadOnlyPaths...)
	}
	if len(next.WritablePaths) > 0 {
		rwCopy = append([]string(nil), next.WritablePaths...)
	}
	meta := SessionMetadata{Title: next.Title, ProjectID: next.ProjectID, ProviderID: next.ProviderID,
		ModelID: next.ModelID, Mode: next.Mode, Agent: next.Agent, ExternalID: next.ExternalID, TitleUpdatedAt: next.TitleUpdatedAt, ArchivedAt: next.ArchivedAt,
		AutoArchived: next.AutoArchived, UnarchivedAt: next.UnarchivedAt,
		AwaitingReply: next.AwaitingReply, ContextTurnCount: next.ContextTurnCount, ContextPending: next.ContextPending,
		ReadOnlyPaths: roCopy, WritablePaths: rwCopy, CLISystemDigests: CloneStringSliceMap(next.CLISystemDigests), AppSkillCursors: CloneAppSkillMap(next.AppSkillCursors)}
	fn(&meta)
	next.Title, next.ProjectID, next.ProviderID = meta.Title, meta.ProjectID, meta.ProviderID
	next.ModelID, next.Mode, next.Agent, next.ExternalID = meta.ModelID, meta.Mode, meta.Agent, meta.ExternalID
	next.TitleUpdatedAt = meta.TitleUpdatedAt
	next.ArchivedAt, next.AutoArchived, next.UnarchivedAt = meta.ArchivedAt, meta.AutoArchived, meta.UnarchivedAt
	next.AwaitingReply, next.ContextPending, next.ContextTurnCount = meta.AwaitingReply, meta.ContextPending, meta.ContextTurnCount
	if len(meta.ReadOnlyPaths) > 0 {
		next.ReadOnlyPaths = append([]string(nil), meta.ReadOnlyPaths...)
	} else {
		next.ReadOnlyPaths = nil
	}
	if len(meta.WritablePaths) > 0 {
		next.WritablePaths = append([]string(nil), meta.WritablePaths...)
	} else {
		next.WritablePaths = nil
	}
	next.CLISystemDigests = CloneStringSliceMap(meta.CLISystemDigests)
	next.AppSkillCursors = CloneAppSkillMap(meta.AppSkillCursors)
	if touch {
		next.UpdatedAt = time.Now().UnixMilli()
	}
	return s.commitMetadataLocked(ss, next)
}

// SetDerivedTitle updates the title only if it still matches the caller's
// snapshot. Deriving a title is not session activity and must not reorder lists.
func (s *Store) SetDerivedTitle(id, previous, title string) (SessionRecord, bool, error) {
	ss := s.lockSession(id, false)
	if ss == nil {
		return SessionRecord{}, false, nil
	}
	defer s.finishSession(ss)
	if ss.rec.Title != previous || ss.rec.ArchivedAt > 0 || ss.rec.Title == title {
		return metadataOnly(ss.rec), false, nil
	}
	next := ss.rec
	next.Title = title
	return s.commitMetadataLocked(ss, next)
}

// SetAwaitingReply updates the follow-up confirmation flag without bumping
// UpdatedAt so marking or dismissing a session does not reorder session lists.
func (s *Store) SetAwaitingReply(id string, awaiting bool) (SessionRecord, bool, bool, error) {
	ss := s.lockSession(id, false)
	if ss == nil {
		return SessionRecord{}, false, false, nil
	}
	defer s.finishSession(ss)
	if awaiting && (ss.rec.ArchivedAt > 0 || ss.rec.Subagent || ss.rec.ParentID != "") {
		awaiting = false
	}
	if ss.rec.AwaitingReply == awaiting {
		return metadataOnly(ss.rec), true, false, nil
	}
	next := ss.rec
	next.AwaitingReply = awaiting
	rec, ok, err := s.commitMetadataLocked(ss, next)
	return rec, ok, err == nil, err
}

// SetAutoArchived applies or reverses automatic idle archiving without bumping
// UpdatedAt. Passing archivedAt > 0 archives an active root session and drops
// its cold RAM body when idle; passing archivedAt == 0 restores only sessions
// previously archived automatically, never manually archived ones.
func (s *Store) SetAutoArchived(id string, archivedAt int64) (SessionRecord, bool, bool, error) {
	ss := s.lockSession(id, false)
	if ss == nil {
		return SessionRecord{}, false, false, nil
	}
	defer s.finishSession(ss)
	if archivedAt > 0 {
		if ss.active || ss.rec.ArchivedAt > 0 || ss.rec.Subagent || ss.rec.ParentID != "" {
			return metadataOnly(ss.rec), true, false, nil
		}
		next := ss.rec
		next.ArchivedAt = archivedAt
		next.AutoArchived = true
		next.AwaitingReply = false
		rec, ok, err := s.commitMetadataLocked(ss, next)
		if err == nil && !ss.active && (ss.turnsLoaded || ss.summaryTurns != nil || ss.usageCached) {
			if !ss.turnsLoaded || s.flushSessionLocked(ss) {
				s.dropSessionMemoryLocked(ss, true)
			}
		}
		return rec, ok, err == nil, err
	}
	if ss.rec.ArchivedAt <= 0 || !ss.rec.AutoArchived {
		return metadataOnly(ss.rec), true, false, nil
	}
	next := ss.rec
	next.ArchivedAt = 0
	next.AutoArchived = false
	rec, ok, err := s.commitMetadataLocked(ss, next)
	return rec, ok, err == nil, err
}

func (s *Store) commitMetadataLocked(ss *storedSession, next SessionRecord) (SessionRecord, bool, error) {
	ss.diskMu.Lock()
	defer ss.diskMu.Unlock()
	s.applyPersistResultLocked(ss)
	if err := s.writeMetadataLocked(ss, next); err != nil {
		return metadataOnly(ss.rec), true, err
	}
	ss.rec, ss.metaDirty = next, false
	ss.rev++
	s.mutations.Add(1)
	return metadataOnly(next), true, nil
}

func (s *Store) writeMetadataLocked(ss *storedSession, next SessionRecord) error {
	if ss.turnsLoaded || !ss.hasRevertedTurns {
		return s.writeMeta(next)
	}
	// Cold reverted history lives in session.json. Preserve its raw JSON instead
	// of hydrating it just to change a title, including all unknown part fields.
	path := filepath.Join(s.sessionDir(next.ID), sessionMetaFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var previous struct {
		RevertedTurns json.RawMessage `json:"revertedTurns,omitempty"`
	}
	if err := json.Unmarshal(raw, &previous); err != nil {
		if backupErr := writeFileAtomic(fmt.Sprintf("%s.corrupt-%d", path, time.Now().UnixNano()), raw); backupErr != nil {
			return fmt.Errorf("backup invalid session metadata: %w", backupErr)
		}
		return fmt.Errorf("invalid session metadata: %w", err)
	}
	next.Turns, next.RevertedTurns = nil, nil
	encoded, err := json.MarshalIndent(struct {
		SessionRecord
		RevertedTurns json.RawMessage `json:"revertedTurns,omitempty"`
	}{next, previous.RevertedTurns}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, encoded)
}
