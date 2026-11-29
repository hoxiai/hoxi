package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (s *Service) rootLeaseOwner(sessionID string) string {
	cur := strings.TrimSpace(sessionID)
	if s == nil || cur == "" {
		return cur
	}
	for hop := 0; hop < 8; hop++ {
		if parentID, ok := s.openCodeChildParent.Load(cur); ok && strings.TrimSpace(parentID) != "" && parentID != cur {
			cur = strings.TrimSpace(parentID)
			continue
		}
		rec, ok := s.store.Meta(cur)
		if !ok || !rec.Subagent || strings.TrimSpace(rec.ParentID) == "" || rec.ParentID == cur {
			break
		}
		cur = strings.TrimSpace(rec.ParentID)
	}
	return cur
}

func (s *Service) isLeaseOwnerActive(ownerID string) bool {
	if s == nil || strings.TrimSpace(ownerID) == "" {
		return false
	}
	s.mu.Lock()
	ap := s.procs[ownerID]
	s.mu.Unlock()
	if ap == nil {
		return false
	}
	if ap.wasAborted() && !ap.wasSteered() && !ap.wasRestarting() {
		return false
	}
	return true
}

func (s *Service) isSubagentLeaseActive(childID string) bool {
	cid := strings.TrimSpace(childID)
	if s == nil || cid == "" {
		return false
	}
	s.mu.Lock()
	busy := s.childBusy[cid]
	s.mu.Unlock()
	if !busy {
		return false
	}
	rootID := s.rootLeaseOwner(cid)
	return rootID != "" && rootID != cid && s.isLeaseOwnerActive(rootID)
}

func (s *Service) isSubagentDescendantOf(requesterID, holderID string) bool {
	cur := strings.TrimSpace(requesterID)
	target := strings.TrimSpace(holderID)
	if s == nil || cur == "" || target == "" {
		return false
	}
	for hop := 0; hop < 8; hop++ {
		if parentID, ok := s.openCodeChildParent.Load(cur); ok && strings.TrimSpace(parentID) != "" && parentID != cur {
			cur = strings.TrimSpace(parentID)
			if cur == target {
				return true
			}
			continue
		}
		rec, ok := s.store.Meta(cur)
		if !ok || !rec.Subagent || strings.TrimSpace(rec.ParentID) == "" || rec.ParentID == cur {
			return false
		}
		cur = strings.TrimSpace(rec.ParentID)
		if cur == target {
			return true
		}
	}
	return false
}

func (s *Service) releaseSubagentLeasesForRoot(rootID string) {
	if s == nil || s.subFileCoord == nil || strings.TrimSpace(rootID) == "" {
		return
	}
	s.subFileCoord.mu.Lock()
	var childIDs []string
	for cid := range s.subFileCoord.ownerTurns {
		if s.rootLeaseOwner(cid) == rootID {
			childIDs = append(childIDs, cid)
		}
	}
	s.subFileCoord.mu.Unlock()
	for _, cid := range childIDs {
		s.subFileCoord.ReleaseTurn(cid)
	}
}

func (s *Service) beginSessionFileTurn(sessionID string) {
	if s == nil || s.fileCoord == nil {
		return
	}
	s.fileCoord.BeginTurn(s.rootLeaseOwner(sessionID))
}

func (s *Service) isWaitingOnPeerFileLease(sessionID string) bool {
	if s == nil || s.fileCoord == nil {
		return false
	}
	holders := s.fileCoord.WaitingHolders(s.rootLeaseOwner(sessionID))
	if len(holders) == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, holderID := range holders {
		if holderAP := s.procs[holderID]; holderAP != nil && holderAP.stall.stalledSince.Load() == 0 {
			return true
		}
	}
	return false
}

func (s *Service) nativeCoordinateFileEdit(rec SessionRecord, ap *activeProcess) func(context.Context, []string, func(string)) (NativeFileEditCoordination, error) {
	ownerID := s.rootLeaseOwner(rec.ID)
	return func(ctx context.Context, paths []string, onWait func(string)) (NativeFileEditCoordination, error) {
		if s.fileCoord == nil {
			for _, p := range paths {
				if _, err := os.Lstat(p); os.IsNotExist(err) && s.gate != nil {
					s.gate.recordSessionCreatedFile(rec.ID, p)
				}
			}
			return NativeFileEditCoordination{Release: func() {}}, nil
		}
		release, waited, modifiedByPeer, err := s.fileCoord.AcquireAndLock(ctx, ownerID, paths, 0, func(waitedPath string) {
			if ap != nil {
				s.noteActivity(ap)
			}
			if onWait != nil {
				onWait(waitedPath)
			}
		})
		if ap != nil && waited {
			s.noteActivity(ap)
		}
		if err != nil {
			return NativeFileEditCoordination{}, err
		}
		if s.gate != nil {
			for _, p := range paths {
				if _, statErr := os.Lstat(p); os.IsNotExist(statErr) {
					s.gate.recordSessionCreatedFile(rec.ID, p)
				}
			}
		}
		return NativeFileEditCoordination{
			Release:        release,
			Waited:         waited,
			ModifiedByPeer: modifiedByPeer,
		}, nil
	}
}

func (s *Service) nativeRecordFileEdit(rec SessionRecord) func([]string) {
	ownerID := s.rootLeaseOwner(rec.ID)
	return func(paths []string) {
		if s.fileCoord != nil {
			s.fileCoord.RecordModified(ownerID, paths)
		}
	}
}

func (s *Service) acquireHookFileLease(ctx context.Context, sessionID, path string) (bool, string) {
	if s == nil || s.fileCoord == nil || strings.TrimSpace(path) == "" {
		return true, ""
	}
	subID := strings.TrimSpace(sessionID)
	ownerID := s.rootLeaseOwner(subID)
	s.fileCoord.mu.Lock()
	limit := s.fileCoord.hookMaxWait
	s.fileCoord.mu.Unlock()
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl) - 2*time.Second; rem > 0 && rem < limit {
			limit = rem
		}
	}
	var deadline time.Time
	if limit > 0 {
		deadline = time.Now().Add(limit)
	}
	touchActivity := func(string) {
		s.mu.Lock()
		ap := s.procs[ownerID]
		s.mu.Unlock()
		if ap != nil {
			s.noteActivity(ap)
		}
	}
	release, waited, _, err := s.fileCoord.AcquireAndLock(ctx, ownerID, []string{path}, limit, touchActivity)
	if release != nil {
		release()
	}
	if err == nil && s.subFileCoord != nil {
		rem := limit
		if !deadline.IsZero() {
			rem = time.Until(deadline)
			if rem <= 0 {
				err = fmt.Errorf("timed out waiting for another active subagent in this session to finish modifying %q", filepath.Base(path))
			}
		}
		if err == nil {
			if subID != "" && subID != ownerID && s.isSubagentLeaseActive(subID) {
				subRel, subWaited, _, subErr := s.subFileCoord.AcquireAndLock(ctx, subID, []string{path}, rem, touchActivity)
				if subRel != nil {
					subRel()
				}
				waited = waited || subWaited
				err = subErr
			} else if subID == ownerID {
				subWaited, subErr := s.subFileCoord.WaitUntilAvailable(ctx, []string{path}, rem, touchActivity)
				waited = waited || subWaited
				err = subErr
			}
		}
	}
	if waited {
		touchActivity("")
	}
	if err != nil {
		return false, err.Error()
	}
	return true, ""
}

func (s *Service) noteCompletedFileEdits(sessionID string, part MessagePart) {
	if s == nil || s.fileCoord == nil || part.Type != "tool" || part.State == nil || part.State.Status != "completed" {
		return
	}
	if !isRunnerEditingTool(part.Tool) {
		return
	}
	rec, ok := s.store.Meta(sessionID)
	if ok && rec.Runtime == string(RuntimeNative) {
		return
	}
	rawPaths := extractEditedPathsFromPart(part)
	if len(rawPaths) == 0 {
		return
	}
	baseDir := firstNonEmptyStr(rec.WorktreePath, rec.ProjectDir, s.rootDir)
	absPaths := make([]string, 0, len(rawPaths))
	for _, p := range rawPaths {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		if !filepath.IsAbs(trimmed) && baseDir != "" {
			trimmed = filepath.Join(baseDir, trimmed)
		}
		if _, err := os.Stat(filepath.Dir(trimmed)); err == nil {
			absPaths = append(absPaths, trimmed)
		}
	}
	if len(absPaths) > 0 {
		s.fileCoord.RecordModified(s.rootLeaseOwner(sessionID), absPaths)
	}
}
