package worktree

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// SessionBinding is the directory authority for a session known to Hoxi.
// Directory is canonical and only points at an existing directory.
type SessionBinding struct {
	Directory string
	Isolated  bool
}

type managerRoots struct {
	sync.Mutex
	managers     map[string]*worktreeManager
	applyGuard   func(string, func() error) error
	pruneSkip    func(string) bool
	onPruned     func(string, []string)
	commitLedger CommitLedger
	commitLocks  map[string]*commitScopeMutex
	quarantine   *quarantineTracker
	verify       *verifyTracker
}

// SetApplyGuard coordinates worktree applies with the runner's process-start lock.
func (m *worktreeManager) SetApplyGuard(guard func(string, func() error) error) {
	m.roots.Lock()
	m.roots.applyGuard = guard
	m.roots.Unlock()
}

// SetPruneHooks protects active sessions from sandbox pruning and lets the
// runner transition pruned idle sessions back to local mode while keeping
// their conversation transcripts intact.
func (m *worktreeManager) SetPruneHooks(skip func(sessionID string) bool, onPruned func(rootDir string, sessionIDs []string)) {
	m.roots.Lock()
	m.roots.pruneSkip = skip
	m.roots.onPruned = onPruned
	m.roots.Unlock()
}

// RestoreSession restores directory authority without creating or changing files.
func (m *worktreeManager) RestoreSession(sessionID, directory, branch, base string) error {
	binding, err := bindingFromDirectory(directory)
	if err != nil {
		return err
	}
	m.storeMeta(worktreeMeta{SessionID: sanitizeSessionID(sessionID), Directory: binding.Directory,
		Isolated: true, Branch: branch, BaseCommit: base})
	return nil
}

// UseLocalDirectory tracks session-only Git operations without creating a branch.
func (m *worktreeManager) UseLocalDirectory(sessionID string) error {
	sessionID = sanitizeSessionID(sessionID)
	if sessionID == "" {
		return errors.New("sessionID is required")
	}
	if info, err := os.Stat(m.rootDir); err != nil || !info.IsDir() {
		return errors.New("local session directory does not exist")
	}
	m.ops.Lock()
	defer m.ops.Unlock()
	m.storeMeta(worktreeMeta{SessionID: sessionID, Directory: m.rootDir, Isolated: false,
		CreatedAt: time.Now().UTC().Format(time.RFC3339)})
	return nil
}

// ForDirectory returns a stable manager without changing any other request's root.
func (m *worktreeManager) ForDirectory(dir string) *Manager {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return m
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return m
	}
	if info, err := os.Stat(abs); err != nil || !info.IsDir() {
		return m
	}
	m.roots.Lock()
	defer m.roots.Unlock()
	if scoped := m.roots.managers[abs]; scoped != nil {
		return scoped
	}
	scoped := &worktreeManager{rootDir: abs, sessions: make(map[string]worktreeMeta), roots: m.roots}
	m.roots.managers[abs] = scoped
	return scoped
}

// ForSession retains the owning workspace and its original sandbox baseline.
func (m *worktreeManager) ForSession(sessionID string) *Manager {
	return m.scoped("", sessionID)
}

func (m *worktreeManager) scoped(dir, sessionID string) *worktreeManager {
	sessionID = sanitizeSessionID(sessionID)
	if strings.TrimSpace(dir) != "" {
		// Callers may supply the sandbox itself rather than its parent workspace.
		abs, _ := filepath.Abs(dir)
		m.roots.Lock()
		for _, scoped := range m.roots.managers {
			scoped.mu.RLock()
			meta, ok := scoped.sessions[sessionID]
			scoped.mu.RUnlock()
			if ok && (meta.Directory == abs || sameDirectory(meta.Directory, dir)) {
				m.roots.Unlock()
				return scoped
			}
		}
		m.roots.Unlock()
		if parent := sandboxParentRoot(dir); parent != "" {
			return m.ForDirectory(parent)
		}
		return m.ForDirectory(dir)
	}
	if sessionID == "" || sessionID == "__root__" {
		return m
	}
	// Session-only endpoints must keep using the workspace that created the session.
	m.roots.Lock()
	defer m.roots.Unlock()
	for _, scoped := range m.roots.managers {
		scoped.mu.RLock()
		_, ok := scoped.sessions[sessionID]
		scoped.mu.RUnlock()
		if ok {
			return scoped
		}
	}
	for _, scoped := range m.roots.managers {
		candidate := filepath.Join(scoped.rootDir, ".hoxi", "worktrees", sessionID)
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return scoped
		}
	}
	return m
}

func sandboxParentRoot(dir string) string {
	slash := filepath.ToSlash(filepath.Clean(strings.TrimSpace(dir)))
	if idx := strings.Index(slash, "/.hoxi/worktrees/"); idx > 0 {
		return filepath.FromSlash(slash[:idx])
	}
	return ""
}

func sameDirectory(left, right string) bool {
	l, errL := bindingFromDirectory(strings.TrimSpace(left))
	r, errR := bindingFromDirectory(strings.TrimSpace(right))
	return errL == nil && errR == nil && l.Directory == r.Directory
}

func (m *worktreeManager) sessionAllowsDirectory(sessionID, dir string) bool {
	sessionID = sanitizeSessionID(sessionID)
	dir = strings.TrimSpace(dir)
	if sessionID == "" || sessionID == "__root__" {
		return true
	}
	binding, known, err := m.BindingForSession(sessionID)
	if err != nil {
		return false
	}
	if !known || dir == "" {
		return true
	}
	if sameDirectory(dir, binding.Directory) {
		return true
	}
	if parent := sandboxParentRoot(binding.Directory); parent != "" && sameDirectory(dir, parent) {
		return true
	}
	return false
}

func (m *worktreeManager) storeMeta(meta worktreeMeta) {
	m.mu.Lock()
	m.sessions[meta.SessionID] = meta
	m.mu.Unlock()
}

// BindingForSession finds a binding across this manager's workspace roots.
// It deliberately ignores OpenCode's session.directory value: Hoxi owns the
// binding after sandbox creation and can recover it from the filesystem.
func (m *worktreeManager) BindingForSession(sessionID string) (SessionBinding, bool, error) {
	sessionID = sanitizeSessionID(sessionID)
	if sessionID == "" || sessionID == "__root__" {
		return SessionBinding{}, false, nil
	}

	m.roots.Lock()
	managers := make([]*worktreeManager, 0, len(m.roots.managers))
	for _, scoped := range m.roots.managers {
		managers = append(managers, scoped)
	}
	m.roots.Unlock()

	var matches []SessionBinding
	for _, scoped := range managers {
		if meta, ok := scoped.sessionMeta(sessionID); ok {
			binding, err := bindingFromDirectory(meta.Directory)
			if err != nil {
				return SessionBinding{}, true, err
			}
			binding.Isolated = meta.Isolated
			matches = append(matches, binding)
			continue
		}
		candidate := filepath.Join(scoped.rootDir, ".hoxi", "worktrees", sessionID)
		if _, err := os.Stat(candidate); err == nil {
			binding, err := bindingFromDirectory(candidate)
			if err != nil {
				return SessionBinding{}, true, err
			}
			matches = append(matches, SessionBinding{Directory: binding.Directory, Isolated: true})
		} else if !os.IsNotExist(err) {
			return SessionBinding{}, true, err
		}
	}
	if len(matches) == 0 {
		return SessionBinding{}, false, nil
	}
	first := matches[0]
	for _, match := range matches[1:] {
		if match.Directory != first.Directory || match.Isolated != first.Isolated {
			return SessionBinding{}, true, errors.New("session has ambiguous directory bindings")
		}
	}
	return first, true, nil
}

func (m *worktreeManager) sessionMeta(sessionID string) (worktreeMeta, bool) {
	m.mu.RLock()
	meta, ok := m.sessions[sessionID]
	m.mu.RUnlock()
	return meta, ok
}

func bindingFromDirectory(directory string) (SessionBinding, error) {
	canonical, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return SessionBinding{}, fmt.Errorf("resolve session sandbox: %w", err)
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.IsDir() {
		if err == nil {
			err = errors.New("path is not a directory")
		}
		return SessionBinding{}, fmt.Errorf("invalid session sandbox: %w", err)
	}
	abs, err := filepath.Abs(canonical)
	if err != nil {
		return SessionBinding{}, fmt.Errorf("resolve session sandbox: %w", err)
	}
	return SessionBinding{Directory: filepath.Clean(abs), Isolated: true}, nil
}

// ForgetSession drops an in-memory binding before it is restored under a new
// project root, so BindingForSession cannot see two owners.
func (m *worktreeManager) ForgetSession(sessionID string) {
	sessionID = sanitizeSessionID(sessionID)
	if sessionID == "" {
		return
	}
	m.roots.Lock()
	managers := make([]*worktreeManager, 0, len(m.roots.managers))
	for _, scoped := range m.roots.managers {
		managers = append(managers, scoped)
	}
	m.roots.Unlock()
	for _, scoped := range managers {
		scoped.mu.Lock()
		delete(scoped.sessions, sessionID)
		scoped.mu.Unlock()
	}
}

// RepairWorktrees fixes the absolute gitdir pointers after a project folder was
// moved on disk. It is best-effort: a missing or non-git path is ignored.
func (m *worktreeManager) RepairWorktrees(rootDir string, directories []string) {
	for _, directory := range directories {
		directory = strings.TrimSpace(directory)
		if directory == "" {
			continue
		}
		_, _ = runGit(rootDir, "worktree", "repair", directory)
	}
}
