package runner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/worktree"
)

// RelinkProject moves every conversation rooted at oldRoot to newRoot after a
// workspace folder is renamed or moved on disk. Project identity is unchanged;
// only execution paths and engine resume handles are rewritten.
func (s *Service) RelinkProject(projectID, oldRoot, newRoot string) error {
	oldRoot = filepath.Clean(strings.TrimSpace(oldRoot))
	newRoot = filepath.Clean(strings.TrimSpace(newRoot))
	if oldRoot == "" || newRoot == "" || normalizeComparePath(oldRoot) == normalizeComparePath(newRoot) {
		return nil
	}
	info, err := os.Stat(newRoot)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("relink target does not exist: %s", newRoot)
	}

	var errs []error
	for _, info := range s.store.ListProject(projectID, oldRoot) {
		if err := s.relinkSession(info.ID, oldRoot, newRoot); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", info.ID, err))
		}
	}
	return errors.Join(errs...)
}

// relinkSession moves one conversation under its turn lock. A running session
// is skipped with an error rather than having its directory pulled out from
// under the process. The previous worktree binding is restored if anything
// after ForgetSession fails, so the session never ends up unbound.
func (s *Service) relinkSession(sessionID, oldRoot, newRoot string) error {
	unlock := s.turnMu.lock(sessionID)
	defer unlock()
	s.mu.Lock()
	busy := s.procs[sessionID] != nil
	s.mu.Unlock()
	if busy {
		return errors.New("session is running; it was not relinked")
	}
	rec, ok := s.store.Meta(sessionID)
	if !ok || normalizeComparePath(rec.ProjectDir) != normalizeComparePath(oldRoot) {
		return nil
	}
	if rec.WorktreeWritesOnly && !worktree.HasCommittedHead(newRoot) {
		return errors.New("cannot relink an isolated task to a non-Git project")
	}

	manager := s.worktrees.ForDirectory(newRoot)
	mode := rec.SandboxModeValue()
	newWorktree := newRoot
	branch, baseCommit := "", ""
	if mode == "worktree" {
		newWorktree = relocatedWorktreePath(rec, newRoot)
		if _, err := os.Stat(newWorktree); err == nil {
			branch, baseCommit = rec.Branch, rec.BaseCommit
		} else {
			meta, createErr := manager.CreateOnBranch(rec.ID, rec.RetainedBranch)
			if createErr != nil {
				return fmt.Errorf("relocated worktree missing and could not be recreated: %w", createErr)
			}
			if meta.Isolated {
				newWorktree, branch, baseCommit = meta.Directory, meta.Branch, meta.BaseCommit
			} else {
				if rec.WorktreeWritesOnly {
					return errors.New("cannot relink an isolated task to a non-Git project")
				}
				// The new root is not a Git repository: an isolated
				// worktree is impossible, so the session runs locally
				// instead of pretending apply/discard are isolated.
				mode, newWorktree = "local", newRoot
			}
		}
	}

	oldBinding, oldKnown, _ := s.worktrees.BindingForSession(rec.ID)
	restoreOld := func() {
		s.worktrees.ForgetSession(rec.ID)
		if !oldKnown {
			return
		}
		if info, err := os.Stat(rec.ProjectDir); err != nil || !info.IsDir() {
			return
		}
		oldManager := s.worktrees.ForDirectory(rec.ProjectDir)
		if oldBinding.Isolated {
			_ = oldManager.RestoreSession(rec.ID, oldBinding.Directory, rec.Branch, rec.BaseCommit)
		} else {
			_ = oldManager.UseLocalDirectory(rec.ID)
		}
	}

	s.worktrees.ForgetSession(rec.ID)
	var bindErr error
	if mode == "worktree" {
		bindErr = manager.RestoreSession(rec.ID, newWorktree, branch, baseCommit)
	} else {
		bindErr = manager.UseLocalDirectory(rec.ID)
	}
	if bindErr != nil {
		restoreOld()
		return bindErr
	}
	if mode == "worktree" {
		manager.RepairWorktrees(newRoot, []string{newWorktree})
	}

	sandboxMode := ""
	if mode != rec.SandboxModeValue() {
		sandboxMode = mode
	}
	updated, updatedOK, err := s.store.RelinkSession(rec.ID, newRoot, newWorktree, branch, baseCommit, sandboxMode)
	if err != nil {
		restoreOld()
		return err
	}
	if updatedOK {
		s.broadcast(rec.ID, SSEEvent{
			Type:       "session.updated",
			Properties: map[string]interface{}{"info": s.sessionInfo(updated)},
		})
	}
	return nil
}

// HealSessionDirectory relinks sessionID to its project's primary root when
// the session belongs to a live project whose folder list no longer contains
// the session's ProjectDir (and the old ProjectDir is not owned by another
// project), and reconciles idle worktree sessions whose worktree directory has
// already been removed on disk so their transcripts remain accessible.
func (s *Service) HealSessionDirectory(sessionID string) bool {
	if s == nil || s.store == nil {
		return false
	}
	rec, ok := s.store.Meta(strings.TrimSpace(sessionID))
	if !ok {
		return false
	}
	if s.projectResolver != nil {
		if targetRoot, shouldHeal := s.staleSessionTargetRoot(rec); shouldHeal {
			return s.relinkSession(rec.ID, rec.ProjectDir, targetRoot) == nil
		}
	}
	if !rec.Subagent && rec.SandboxModeValue() == "worktree" && strings.TrimSpace(rec.WorktreePath) != "" {
		if _, statErr := os.Stat(rec.WorktreePath); errors.Is(statErr, os.ErrNotExist) {
			return s.reconcileRemovedWorktree(rec.ID)
		}
	}
	return false
}

// HealProjectSessions relinks any stale sessions of projectID whose ProjectDir
// is no longer part of the project's folders.
func (s *Service) HealProjectSessions(projectID, directory string) {
	_ = s.healAndListProjectRecords(projectID, directory)
}

func (s *Service) healAndListProjectRecords(projectID, directory string) []SessionRecord {
	if s == nil || s.store == nil {
		return nil
	}
	scopeDir := s.projectScopeDirectory(projectID, directory)
	records := s.store.ListProjectRecords(projectID, scopeDir)
	if len(records) == 0 {
		return records
	}
	healed := false
	var rootSet map[string]bool
	if s.projectResolver != nil {
		resolvedID := strings.TrimSpace(projectID)
		if resolvedID == "" && strings.TrimSpace(directory) != "" {
			resolvedID, _ = s.projectIDForDirectory(directory)
		}
		if resolvedID != "" {
			if canonicalID, live := s.canonicalProjectID(resolvedID); live && canonicalID != "" {
				if roots := s.projectResolver.ProjectRoots(canonicalID); len(roots) > 0 {
					rootSet = make(map[string]bool, len(roots))
					for _, root := range roots {
						rootSet[normalizeComparePath(root)] = true
					}
				}
			}
		}
	}
	for _, rec := range records {
		if rec.Subagent {
			continue
		}
		if len(rootSet) > 0 && strings.TrimSpace(rec.ProjectID) != "" && strings.TrimSpace(rec.ProjectDir) != "" &&
			!rootSet[normalizeComparePath(rec.ProjectDir)] {
			if s.HealSessionDirectory(rec.ID) {
				healed = true
				continue
			}
		}
		if rec.SandboxModeValue() == "worktree" && strings.TrimSpace(rec.WorktreePath) != "" {
			if _, statErr := os.Stat(rec.WorktreePath); errors.Is(statErr, os.ErrNotExist) {
				if s.reconcileRemovedWorktree(rec.ID) {
					healed = true
				}
			}
		}
	}
	if healed {
		return s.store.ListProjectRecords(projectID, scopeDir)
	}
	return records
}

func (s *Service) staleSessionTargetRoot(rec SessionRecord) (string, bool) {
	if rec.ID == "" || rec.Subagent || rec.WorktreeWritesOnly || strings.TrimSpace(rec.ProjectID) == "" || strings.TrimSpace(rec.ProjectDir) == "" {
		return "", false
	}
	canonicalID, live := s.canonicalProjectID(rec.ProjectID)
	if !live || canonicalID == "" {
		return "", false
	}
	roots := s.projectResolver.ProjectRoots(canonicalID)
	if len(roots) == 0 {
		return "", false
	}
	normProj := normalizeComparePath(rec.ProjectDir)
	for _, root := range roots {
		if normalizeComparePath(root) == normProj {
			return "", false
		}
	}
	if otherID, ok := s.projectResolver.ProjectIDForDirectory(rec.ProjectDir); ok && otherID != "" && otherID != canonicalID {
		return "", false
	}
	primaryRoot := filepath.Clean(strings.TrimSpace(roots[0]))
	if info, err := os.Stat(primaryRoot); err != nil || !info.IsDir() {
		return "", false
	}
	if len(roots) == 1 {
		return primaryRoot, true
	}
	if _, err := os.Stat(rec.ProjectDir); errors.Is(err, os.ErrNotExist) {
		return primaryRoot, true
	}
	return "", false
}

// IsSessionInLiveProjectOutsideRoot reports whether sessionID belongs to a
// live workspace whose current folder roots do not include candidateDir.
func (s *Service) IsSessionInLiveProjectOutsideRoot(sessionID, candidateDir string) bool {
	if s == nil || s.store == nil || s.projectResolver == nil {
		return false
	}
	rec, ok := s.store.Meta(strings.TrimSpace(sessionID))
	if !ok || strings.TrimSpace(rec.ProjectID) == "" {
		return false
	}
	canonicalID, live := s.canonicalProjectID(rec.ProjectID)
	if !live || canonicalID == "" {
		return false
	}
	roots := s.projectResolver.ProjectRoots(canonicalID)
	if len(roots) == 0 {
		return false
	}
	normCandidate := normalizeComparePath(candidateDir)
	for _, root := range roots {
		if normalizeComparePath(root) == normCandidate {
			return false
		}
	}
	return true
}

func relocatedWorktreePath(rec SessionRecord, newRoot string) string {
	prefix := normalizeComparePath(rec.ProjectDir) + "/.hoxi/worktrees/"
	old := normalizeComparePath(rec.WorktreePath)
	if name := strings.TrimPrefix(old, prefix); name != old {
		if name != "" && !strings.Contains(name, "/") {
			return filepath.Join(newRoot, ".hoxi", "worktrees", filepath.FromSlash(name))
		}
	}
	return filepath.Join(newRoot, ".hoxi", "worktrees", rec.ID)
}
