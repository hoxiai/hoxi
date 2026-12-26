package runner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/sandbox"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func normalizeSandboxMode(mode string) (string, error) {
	mode = strings.TrimSpace(mode)
	if mode == "" {
		mode = "local"
	}
	if mode != "local" && mode != "worktree" {
		return "", errors.New("sandboxMode must be local or worktree")
	}
	return mode, nil
}

func normalizeBaseCommitRef(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) < 7 || len(trimmed) > 64 {
		return "", fmt.Errorf("invalid baseCommit %q", trimmed)
	}
	for _, r := range trimmed {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
			continue
		}
		return "", fmt.Errorf("invalid baseCommit %q", trimmed)
	}
	return trimmed, nil
}

func existingDirectory(directory string) (string, error) {
	if strings.TrimSpace(directory) == "" {
		return "", errors.New("session directory is required")
	}
	abs, err := filepath.Abs(strings.TrimSpace(directory))
	if err != nil {
		return "", err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil || !st.IsDir() {
		return "", fmt.Errorf("session directory does not exist: %s", abs)
	}
	return abs, nil
}

func validateSessionDirectory(rec SessionRecord) error {
	if rec.WorktreeWritesOnly {
		return validateTaskWorktree(rec)
	}
	if rec.SandboxModeValue() == "worktree" {
		return ValidateWorktreeDir(rec.WorktreePath, rec.ProjectDir)
	}
	if rec.SandboxModeValue() != "local" {
		return errors.New("invalid session sandbox mode")
	}
	project, err := existingDirectory(rec.ProjectDir)
	if err != nil {
		return err
	}
	directory, err := existingDirectory(rec.WorktreePath)
	if err != nil {
		return err
	}
	if directory != project {
		return errors.New("local session directory does not match its project")
	}
	return nil
}

func (s *Service) provisionSessionDirectory(rec *SessionRecord) error {
	// .hoxi/ holds Hoxi state (memory, worktrees, attachments). Excluding it here
	// keeps it out of git status for local sessions that never create a worktree.
	if strings.TrimSpace(rec.ProjectDir) != "" {
		worktree.EnsureGitExclude(rec.ProjectDir, ".hoxi/")
	}
	if rec.SandboxMode == "local" {
		rec.WorktreePath = rec.ProjectDir
		rec.Branch, rec.BaseCommit = "", ""
		if err := validateSessionDirectory(*rec); err != nil {
			return err
		}
		if err := s.worktrees.ForDirectory(rec.ProjectDir).UseLocalDirectory(rec.ID); err != nil {
			return err
		}
		s.warmDirectoryAsync(rec.WorktreePath)
		return nil
	}
	meta, err := s.worktrees.ForDirectory(rec.ProjectDir).CreateOnBranchAt(rec.ID, rec.RetainedBranch, rec.BaseCommit)
	if err != nil {
		return fmt.Errorf("failed to create isolated git worktree: %w", err)
	}
	if !meta.Isolated {
		return errors.New("cannot create an isolated Git worktree; the folder must be the root of a Git repository with at least one commit")
	}
	if err := ValidateWorktreeDir(meta.Directory, rec.ProjectDir); err != nil {
		return err
	}
	rec.WorktreePath, rec.Branch, rec.BaseCommit = meta.Directory, meta.Branch, meta.BaseCommit
	rec.RetainedBranch = ""
	s.warmDirectoryAsync(rec.WorktreePath)
	return nil
}

func (s *Service) changeSessionSandbox(sessionID, mode string) (SessionInfo, error) {
	return s.changeSessionSandboxWithOptions(sessionID, mode, false, true)
}

func (s *Service) changeSessionSandboxWithOptions(sessionID, mode string, force, keepBranch bool) (SessionInfo, error) {
	unlock := s.turnMu.lock(sessionID)
	defer unlock()
	mode, err := normalizeSandboxMode(mode)
	if err != nil {
		return SessionInfo{}, err
	}
	s.mu.Lock()
	busy := s.procs[sessionID] != nil
	s.mu.Unlock()
	if busy {
		return SessionInfo{}, errors.New("cannot change sandbox mode while the session is running")
	}
	rec, ok := s.store.Get(sessionID)
	if ok && rec.Subagent {
		return SessionInfo{}, errSubagentSessionReadOnly
	}
	if !ok {
		return SessionInfo{}, errors.New("runner session not found")
	}
	if rec.WorktreeWritesOnly && mode != "worktree" {
		return SessionInfo{}, errors.New("this task requires an isolated worktree")
	}
	if rec.SandboxModeValue() == mode {
		return s.sessionInfo(rec), nil
	}
	original, _ := s.store.Get(sessionID)
	rec.SandboxMode = mode
	if mode == "local" {
		// A normal mode switch is safe; the explicit discard action supplies force.
		if _, err := existingDirectory(rec.ProjectDir); err != nil {
			return SessionInfo{}, err
		}
		if keepBranch {
			branch, err := s.worktrees.ForDirectory(rec.ProjectDir).Status(sessionID)
			if err != nil {
				return SessionInfo{}, err
			}
			if branch.Isolated && strings.TrimSpace(branch.Branch) != "" {
				rec.RetainedBranch = branch.Branch
			} else {
				rec.RetainedBranch = rec.Branch
			}
		} else {
			rec.RetainedBranch = ""
		}
		rec.WorktreePath, rec.Branch, rec.BaseCommit = rec.ProjectDir, "", ""
	} else {
		if err := s.provisionSessionDirectory(&rec); err != nil {
			return SessionInfo{}, err
		}
		if original.SandboxModeValue() == "local" && original.RetainedBranch == "" && len(original.Turns) > 0 {
			_ = worktree.TransferWorkingState(rec.ProjectDir, rec.WorktreePath)
		}
		if s.ApprovalPolicy().Mode == ApprovalModeUnattended && runtimeSandboxConfirmed(rec.Runtime) && sandbox.Available() {
			rec.CommandSandbox = true
		}
	}
	updated, _, err := s.store.Update(sessionID, func(r *SessionRecord) {
		r.SandboxMode, r.WorktreePath = rec.SandboxMode, rec.WorktreePath
		r.Branch, r.BaseCommit = rec.Branch, rec.BaseCommit
		r.RetainedBranch = rec.RetainedBranch
		r.CommandSandbox = rec.CommandSandbox
		// Engine resume handles belong to their original working directory.
		r.ExternalID, r.ContextPending = "", len(r.Turns) > 0
		r.ContextTurnCount = len(r.Turns)
	})
	if err != nil {
		return SessionInfo{}, err
	}
	if mode == "local" {
		manager := s.worktrees.ForDirectory(rec.ProjectDir)
		if err := manager.RemoveWithOptions(sessionID, force, keepBranch); err != nil {
			// A branch deletion can fail after removal; never point back at a missing directory.
			if _, statErr := os.Stat(original.WorktreePath); statErr == nil {
				_, _, rollbackErr := s.store.Update(sessionID, func(r *SessionRecord) {
					r.SandboxMode, r.WorktreePath = original.SandboxMode, original.WorktreePath
					r.Branch, r.BaseCommit, r.RetainedBranch = original.Branch, original.BaseCommit, original.RetainedBranch
					r.CommandSandbox = original.CommandSandbox
					r.ExternalID, r.ContextPending, r.ContextTurnCount = original.ExternalID, original.ContextPending, original.ContextTurnCount
				})
				return SessionInfo{}, errors.Join(err, rollbackErr)
			}
			_ = manager.UseLocalDirectory(sessionID)
			s.notifySessionScopeChanged(sessionID)
			info := s.sessionInfo(updated)
			s.broadcast(sessionID, SSEEvent{Type: "session.updated", Properties: map[string]interface{}{"info": info}})
			return SessionInfo{}, err
		}
		if err := manager.UseLocalDirectory(sessionID); err != nil {
			return SessionInfo{}, err
		}
		if original.WorktreePath != "" && filepath.Clean(original.WorktreePath) != filepath.Clean(rec.ProjectDir) {
			s.forgetWarmedDirectory(original.WorktreePath)
		}
	}
	s.notifySessionScopeChanged(sessionID)
	if updated.Runtime == "opencode" {
		_ = syncOpenCodeCommandSandbox(updated)
	}
	info := s.sessionInfo(updated)
	s.broadcast(sessionID, SSEEvent{Type: "session.updated", Properties: map[string]interface{}{"info": info}})
	return info, nil
}

func (s *Service) SetCommandSandbox(sessionID string, enabled bool) (SessionInfo, error) {
	return s.setCommandSandbox(sessionID, enabled)
}

// setCommandSandbox toggles OS-level confinement for the runtime subprocess of
// a native session. It refuses to change while a turn is running so a live
// process is never half-confined.
func (s *Service) setCommandSandbox(sessionID string, enabled bool) (SessionInfo, error) {
	unlock := s.turnMu.lock(sessionID)
	defer unlock()
	s.mu.Lock()
	busy := s.procs[sessionID] != nil
	s.mu.Unlock()
	if busy {
		return SessionInfo{}, errors.New("cannot change command sandbox while the session is running")
	}
	rec, ok := s.store.Meta(sessionID)
	if !ok {
		return SessionInfo{}, errors.New("runner session not found")
	}
	if rec.Subagent {
		return SessionInfo{}, errSubagentSessionReadOnly
	}
	if enabled && !sandbox.Available() {
		return SessionInfo{}, errors.New(sandbox.UnavailableReason())
	}
	updated, ok, err := s.store.Update(sessionID, func(r *SessionRecord) {
		r.CommandSandbox = enabled
	})
	if err != nil {
		return SessionInfo{}, err
	}
	if !ok {
		return SessionInfo{}, errors.New("runner session not found")
	}
	if updated.Runtime == "opencode" {
		_ = syncOpenCodeCommandSandbox(updated)
	}
	s.notifySessionScopeChanged(sessionID)
	info := s.sessionInfo(updated)
	s.broadcast(sessionID, SSEEvent{Type: "session.updated", Properties: map[string]interface{}{"info": info}})
	return info, nil
}

func (s *Service) guardWorktreeApply(sessionID string, apply func() error) error {
	unlock := s.turnMu.lock(sessionID)
	defer unlock()
	if _, known := s.store.Meta(sessionID); known {
		s.mu.Lock()
		busy := s.procs[sessionID] != nil
		s.mu.Unlock()
		if busy {
			return errors.New("cannot apply worktree while the session is running")
		}
	}
	return apply()
}

// CleanupSessionWorktree exits only a clean isolated session back to local mode
// and keeps its transcript. A merge receipt does not authorize discarding source
// changes, and promoted branches or branches with their own commits are retained.
func (s *Service) CleanupSessionWorktree(sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if s == nil || s.store == nil || sessionID == "" {
		return nil
	}
	rec, ok := s.store.Meta(sessionID)
	if !ok || rec.Subagent || rec.SandboxModeValue() != "worktree" {
		return nil
	}
	branch := strings.TrimSpace(rec.Branch)
	if st, err := s.worktrees.ForDirectory(rec.ProjectDir).Status(sessionID); err == nil && st.Isolated && strings.TrimSpace(st.Branch) != "" {
		branch = strings.TrimSpace(st.Branch)
	}
	head, headErr := worktree.RunGit(rec.WorktreePath, "rev-parse", "--verify", "HEAD")
	keepBranch := headErr != nil || head != rec.BaseCommit || !strings.HasPrefix(branch, "hoxi/")
	_, err := s.changeSessionSandboxWithOptions(sessionID, "local", false, keepBranch)
	return err
}

func (s *Service) syncPrunedSandboxes(rootDir string, sessionIDs []string) {
	if s == nil || s.store == nil || len(sessionIDs) == 0 {
		return
	}
	normRoot := normalizeComparePath(rootDir)
	for _, sid := range sessionIDs {
		rec, ok := s.store.Meta(strings.TrimSpace(sid))
		if !ok || rec.Subagent || rec.SandboxModeValue() != "worktree" {
			continue
		}
		if normRoot != "" && normalizeComparePath(rec.ProjectDir) != normRoot {
			continue
		}
		s.reconcileRemovedWorktree(rec.ID)
	}
}

// reconcileRemovedWorktree transitions an idle worktree session back to local
// mode when its worktree directory has already been removed on disk, keeping
// its conversation transcript and activity timestamp intact.
func (s *Service) reconcileRemovedWorktree(sessionID string) bool {
	sessionID = strings.TrimSpace(sessionID)
	if s == nil || s.store == nil || sessionID == "" {
		return false
	}
	unlock := s.turnMu.lock(sessionID)
	defer unlock()
	s.mu.Lock()
	busy := s.procs[sessionID] != nil
	s.mu.Unlock()
	if busy {
		return false
	}
	rec, ok := s.store.Meta(sessionID)
	if !ok || rec.Subagent || rec.WorktreeWritesOnly || rec.SandboxModeValue() != "worktree" || strings.TrimSpace(rec.WorktreePath) == "" {
		return false
	}
	if _, statErr := os.Stat(rec.WorktreePath); !errors.Is(statErr, os.ErrNotExist) {
		return false
	}
	if _, err := existingDirectory(rec.ProjectDir); err != nil {
		return false
	}
	retained := ""
	if br := strings.TrimSpace(rec.Branch); br != "" && !strings.HasPrefix(br, "hoxi/") {
		if _, refErr := worktree.RunGit(rec.ProjectDir, "show-ref", "--verify", "--quiet", "refs/heads/"+br); refErr == nil {
			retained = br
		}
	}
	updated, ok, err := s.store.UpdateWithoutActivity(sessionID, func(r *SessionRecord) {
		r.SandboxMode = "local"
		r.WorktreePath = rec.ProjectDir
		r.Branch, r.BaseCommit = "", ""
		r.RetainedBranch = retained
		r.ExternalID = ""
		r.ContextPending = len(r.Turns) > 0
		r.ContextTurnCount = len(r.Turns)
	})
	if err != nil || !ok {
		return false
	}
	s.worktrees.ForgetSession(sessionID)
	_ = s.worktrees.ForDirectory(rec.ProjectDir).UseLocalDirectory(sessionID)
	if filepath.Clean(rec.WorktreePath) != filepath.Clean(rec.ProjectDir) {
		s.forgetWarmedDirectory(rec.WorktreePath)
	}
	s.notifySessionScopeChanged(sessionID)
	if updated.Runtime == "opencode" {
		_ = syncOpenCodeCommandSandbox(updated)
	}
	s.broadcast(sessionID, SSEEvent{
		Type:       "session.updated",
		Properties: map[string]interface{}{"info": s.sessionInfo(updated)},
	})
	return true
}
