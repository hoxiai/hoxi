package worktree

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

type gitBranchInfo struct {
	Name       string `json:"name"`
	Current    bool   `json:"current"`
	IsSandbox  bool   `json:"isSandbox"`
	Worktree   string `json:"worktree,omitempty"`
	SessionID  string `json:"sessionID,omitempty"`
	HeadCommit string `json:"headCommit,omitempty"`
	Subject    string `json:"subject,omitempty"`
}

type branchListResponse struct {
	CurrentBranch string          `json:"currentBranch"`
	Branches      []gitBranchInfo `json:"branches"`
	SandboxCount  int             `json:"sandboxCount"`
}

func (m *worktreeManager) primaryGitRepoDir() string {
	if repos := discoverGitRepos(m.rootDir); len(repos) > 0 {
		return repos[0].Dir
	}
	return m.rootDir
}

func (m *worktreeManager) ListBranches() (branchListResponse, error) {
	targetDir := m.primaryGitRepoDir()
	currentBranch, _ := runGit(targetDir, "rev-parse", "--abbrev-ref", "HEAD")

	// Map checked-out branches to their worktree directory
	wtByBranch := make(map[string]string)
	if wtRaw, err := runGitRaw(targetDir, "worktree", "list", "--porcelain"); err == nil {
		var curWT string
		for _, line := range strings.Split(wtRaw, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "worktree ") {
				curWT = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			} else if strings.HasPrefix(line, "branch refs/heads/") {
				br := strings.TrimSpace(strings.TrimPrefix(line, "branch refs/heads/"))
				if curWT != "" && br != "" {
					wtByBranch[br] = curWT
				}
			} else if line == "" {
				curWT = ""
			}
		}
	}

	refOut, err := runGitRaw(
		targetDir,
		"for-each-ref",
		"--sort=-committerdate",
		"--format=%(refname:short)\t%(objectname:short)\t%(contents:subject)",
		"refs/heads",
	)
	if err != nil {
		return branchListResponse{CurrentBranch: currentBranch, Branches: []gitBranchInfo{}}, nil
	}

	var branches []gitBranchInfo
	sandboxCount := 0
	for _, line := range strings.Split(strings.TrimSpace(refOut), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		name := strings.TrimSpace(parts[0])
		if name == "" {
			continue
		}
		var commit, subject string
		if len(parts) > 1 {
			commit = strings.TrimSpace(parts[1])
		}
		if len(parts) > 2 {
			subject = strings.TrimSpace(parts[2])
		}
		wtDir := wtByBranch[name]
		isSandbox := strings.HasPrefix(name, "hoxi/") || strings.Contains(wtDir, filepath.Join(".hoxi", "worktrees"))
		var sid string
		if strings.HasPrefix(name, "hoxi/") {
			sid = strings.TrimPrefix(name, "hoxi/")
		} else if idx := strings.Index(wtDir, filepath.Join(".hoxi", "worktrees")+string(filepath.Separator)); idx >= 0 {
			sid = wtDir[idx+len(filepath.Join(".hoxi", "worktrees"))+1:]
		}
		if isSandbox {
			sandboxCount++
		}
		branches = append(branches, gitBranchInfo{
			Name:       name,
			Current:    name == currentBranch,
			IsSandbox:  isSandbox,
			Worktree:   wtDir,
			SessionID:  sid,
			HeadCommit: commit,
			Subject:    subject,
		})
	}

	return branchListResponse{
		CurrentBranch: currentBranch,
		Branches:      branches,
		SandboxCount:  sandboxCount,
	}, nil
}

func sanitizeBranchName(name string) (string, error) {
	cleaned := strings.TrimSpace(name)
	if cleaned == "" {
		return "", errors.New("branch name is required")
	}
	if strings.HasPrefix(cleaned, "-") || strings.Contains(cleaned, "..") || strings.ContainsAny(cleaned, " \t\n~^:?*[\\") {
		return "", errors.New("invalid git branch name")
	}
	return cleaned, nil
}

func (m *worktreeManager) CheckoutBranch(branch string, create bool) (worktreeStatus, error) {
	m.ops.Lock()
	defer m.ops.Unlock()
	cleaned, err := sanitizeBranchName(branch)
	if err != nil {
		return worktreeStatus{}, err
	}
	targetDir := m.primaryGitRepoDir()
	if create {
		if _, err := runGit(targetDir, "checkout", "-b", cleaned); err != nil {
			return worktreeStatus{}, err
		}
	} else {
		if _, err := runGit(targetDir, "checkout", cleaned); err != nil {
			return worktreeStatus{}, err
		}
	}
	globalRepoDiffCache.invalidate(targetDir)
	return m.Status("__root__")
}

func (m *worktreeManager) RenameBranch(sessionID, newBranch string) (string, error) {
	cleaned, err := sanitizeBranchName(newBranch)
	if err != nil {
		return "", err
	}
	sessionID = sanitizeSessionID(sessionID)

	m.ops.Lock()
	defer m.ops.Unlock()

	workDir := m.rootDir
	m.mu.RLock()
	meta, ok := m.sessions[sessionID]
	m.mu.RUnlock()
	if ok && meta.Isolated && meta.Directory != "" {
		workDir = meta.Directory
	} else if sessionID != "" && sessionID != "__root__" {
		candidate := filepath.Join(m.rootDir, ".hoxi", "worktrees", sessionID)
		if info, statErr := os.Stat(candidate); statErr == nil && info.IsDir() {
			workDir = candidate
			meta = worktreeMeta{
				SessionID: sessionID,
				Isolated:  true,
				Directory: candidate,
			}
			ok = true
		}
	}

	if _, err := runGit(workDir, "branch", "-m", cleaned); err != nil {
		return "", err
	}
	if ok {
		meta.Branch = cleaned
		m.storeMeta(meta)
	}
	return cleaned, nil
}

func (m *worktreeManager) PruneSandboxes(excludeSessionID string) (int, error) {
	var skip func(string) bool
	var onPruned func(string, []string)
	if m.roots != nil {
		m.roots.Lock()
		skip = m.roots.pruneSkip
		onPruned = m.roots.onPruned
		m.roots.Unlock()
	}

	m.ops.Lock()
	excludeSessionID = sanitizeSessionID(excludeSessionID)
	removed := 0
	prunedSeen := make(map[string]bool)
	var prunedIDs []string
	recordPruned := func(sid string) {
		sid = sanitizeSessionID(sid)
		if sid == "" || prunedSeen[sid] {
			return
		}
		prunedSeen[sid] = true
		prunedIDs = append(prunedIDs, sid)
	}

	worktreesRoot := filepath.Join(m.rootDir, ".hoxi", "worktrees")
	if entries, err := os.ReadDir(worktreesRoot); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			sid := entry.Name()
			if (excludeSessionID != "" && sid == excludeSessionID) || (skip != nil && skip(sid)) {
				continue
			}
			wtDir := filepath.Join(worktreesRoot, sid)
			if m.roots != nil && m.roots.verify != nil {
				m.roots.verify.StopDirectory(wtDir)
			}
			cleanupSyncedEnvFiles(m.rootDir, wtDir)
			_ = os.Remove(filepath.Join(wtDir, ".opencode"))
			if _, err := runGit(m.rootDir, "worktree", "remove", "--force", wtDir); err != nil {
				detachAndRemoveDir(wtDir)
			}
			globalRepoDiffCache.invalidate(wtDir)
			if m.roots != nil && m.roots.quarantine != nil {
				m.roots.quarantine.Clear(wtDir)
			}
			m.mu.Lock()
			delete(m.sessions, sid)
			m.mu.Unlock()
			recordPruned(sid)
			removed++
		}
	}
	_, _ = runGit(m.rootDir, "worktree", "prune")

	if refOut, err := runGitRaw(m.rootDir, "for-each-ref", "--format=%(refname:short)", "refs/heads/hoxi"); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(refOut), "\n") {
			br := strings.TrimSpace(line)
			if br == "" {
				continue
			}
			sid := strings.TrimPrefix(br, "hoxi/")
			if (excludeSessionID != "" && br == "hoxi/"+excludeSessionID) || (skip != nil && sid != "" && skip(sid)) {
				continue
			}
			if _, err := runGit(m.rootDir, "branch", "-D", br); err == nil {
				recordPruned(sid)
				removed++
			}
		}
	}
	m.ops.Unlock()

	if onPruned != nil && len(prunedIDs) > 0 {
		onPruned(m.rootDir, prunedIDs)
	}
	return removed, nil
}

func (m *worktreeManager) cleanupMissingWorktree(sessionID, dir, branch string, keepBranch bool) {
	if dir != "" {
		if m.roots != nil && m.roots.quarantine != nil {
			m.roots.quarantine.Clear(dir)
		}
		globalRepoDiffCache.invalidate(dir)
	}
	if !keepBranch {
		_, _ = runGit(m.rootDir, "worktree", "prune")
		if branch == "" && sessionID != "" {
			branch = "hoxi/" + sessionID
		}
		m.deleteBranchIfPresent(branch)
	} else if dir != "" {
		_, _ = runGit(m.rootDir, "worktree", "prune")
	}
	if sessionID != "" {
		m.mu.Lock()
		delete(m.sessions, sessionID)
		m.mu.Unlock()
	}
}

func (m *worktreeManager) deleteBranchIfPresent(branch string) {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return
	}
	if cur, _ := runGit(m.rootDir, "rev-parse", "--abbrev-ref", "HEAD"); strings.TrimSpace(cur) == branch {
		return
	}
	if _, refErr := runGit(m.rootDir, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); refErr == nil {
		_, _ = runGit(m.rootDir, "branch", "-D", branch)
	}
}

func hasUnsafeRelPathSegment(raw string) bool {
	for _, part := range strings.Split(filepath.ToSlash(raw), "/") {
		if part == ".." || strings.EqualFold(part, ".git") {
			return true
		}
	}
	return false
}

func cleanRevertRelPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", errors.New("invalid relative file path")
	}
	if runtime.GOOS != "windows" && strings.Contains(trimmed, "\\") {
		return "", errors.New("invalid relative file path")
	}
	slash := filepath.ToSlash(trimmed)
	if filepath.IsAbs(trimmed) || strings.HasPrefix(slash, "/") || strings.HasPrefix(trimmed, `\`) ||
		(len(slash) >= 2 && slash[1] == ':' && ((slash[0] >= 'a' && slash[0] <= 'z') || (slash[0] >= 'A' && slash[0] <= 'Z'))) {
		return "", errors.New("invalid relative file path")
	}
	if hasUnsafeRelPathSegment(slash) {
		return "", errors.New("invalid relative file path")
	}
	cleaned := filepath.ToSlash(filepath.Clean(filepath.FromSlash(slash)))
	if cleaned == "" || cleaned == "." || cleaned == ".." ||
		strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") ||
		hasUnsafeRelPathSegment(cleaned) {
		return "", errors.New("invalid relative file path")
	}
	return cleaned, nil
}

// verifyRevertTargetPath verifies that every existing parent directory between
// repoDir and target is a real (non-symlink) directory staying strictly within
// repoDir, and returns the target path inside repoDir. A symlink at the final
// path component itself is allowed so users can revert/unlink a symlink file
// without ever traversing a symlinked parent directory.
func verifyRevertTargetPath(repoDir, repoRelSlash string) (string, error) {
	cleanRepo := filepath.Clean(repoDir)
	resolvedRepo, err := filepath.EvalSymlinks(cleanRepo)
	if err != nil {
		return "", errors.New("invalid repository directory")
	}
	resolvedRepo = filepath.Clean(resolvedRepo)

	parts := strings.Split(repoRelSlash, "/")
	cur := cleanRepo
	deepestExistingParent := cleanRepo
	for _, part := range parts[:len(parts)-1] {
		if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") {
			return "", errors.New("invalid relative file path")
		}
		cur = filepath.Join(cur, part)
		info, statErr := os.Lstat(cur)
		if os.IsNotExist(statErr) {
			break
		}
		if statErr != nil {
			return "", fmt.Errorf("inspect parent directory: %w", statErr)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", errors.New("invalid relative file path")
		}
		deepestExistingParent = cur
	}
	if !regularFileStaysWithinResolvedRepo(resolvedRepo, deepestExistingParent) {
		return "", errors.New("invalid relative file path")
	}

	target := filepath.Join(cleanRepo, filepath.FromSlash(repoRelSlash))
	rel, err := filepath.Rel(cleanRepo, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("invalid relative file path")
	}
	return target, nil
}

func gitRefHasPath(repoDir, ref, repoRelSlash string) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(ref, "-") {
		return false
	}
	_, err := runGit(repoDir, "cat-file", "-e", ref+":"+repoRelSlash)
	return err == nil
}

func gitIndexHasPath(repoDir, repoRelSlash string) (bool, error) {
	out, err := runGitRaw(repoDir, "--literal-pathspecs", "ls-files", "-z", "--", repoRelSlash)
	if err != nil {
		return false, err
	}
	return strings.TrimSuffix(out, "\x00") != "", nil
}

func removeRevertTarget(target string) error {
	info, err := os.Lstat(target)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		return errors.New("cannot revert directory path")
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (m *worktreeManager) RevertFile(sessionID, relPath string) error {
	m.ops.Lock()
	defer m.ops.Unlock()
	sessionID = sanitizeSessionID(sessionID)
	cleanedSlash, err := cleanRevertRelPath(relPath)
	if err != nil {
		return err
	}

	m.mu.RLock()
	meta, ok := m.sessions[sessionID]
	m.mu.RUnlock()

	workDir := m.rootDir
	base := "HEAD"
	if ok && meta.Isolated && meta.Directory != "" {
		workDir = meta.Directory
		if meta.BaseCommit != "" {
			base = meta.BaseCommit
		}
	} else if sessionID != "" && sessionID != "__root__" {
		candidate := filepath.Join(m.rootDir, ".hoxi", "worktrees", sessionID)
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			workDir = candidate
		}
	}

	if _, err := verifyRevertTargetPath(workDir, cleanedSlash); err != nil {
		return err
	}
	repoDir, repoRelPath := resolveRepoForRelPath(workDir, filepath.FromSlash(cleanedSlash))
	if !regularFileStaysWithinRepo(workDir, repoDir) {
		return errors.New("invalid relative file path")
	}
	repoRelSlash, err := cleanRevertRelPath(filepath.ToSlash(repoRelPath))
	if err != nil {
		return err
	}
	target, err := verifyRevertTargetPath(repoDir, repoRelSlash)
	if err != nil {
		return err
	}
	if filepath.Clean(repoDir) != filepath.Clean(workDir) {
		base = "HEAD"
	}
	if _, err := runGit(repoDir, "rev-parse", "--git-dir"); err != nil {
		return fmt.Errorf("not a git repository: %w", err)
	}

	switch {
	case gitRefHasPath(repoDir, base, repoRelSlash):
		if _, err := runGit(repoDir, "--literal-pathspecs", "checkout", base, "--", repoRelSlash); err != nil {
			return fmt.Errorf("revert %s from %s: %w", repoRelSlash, base, err)
		}
	case base != "HEAD" && gitRefHasPath(repoDir, "HEAD", repoRelSlash):
		if _, err := runGit(repoDir, "--literal-pathspecs", "checkout", "HEAD", "--", repoRelSlash); err != nil {
			return fmt.Errorf("revert %s from HEAD: %w", repoRelSlash, err)
		}
	default:
		inIndex, indexErr := gitIndexHasPath(repoDir, repoRelSlash)
		if indexErr != nil {
			return fmt.Errorf("inspect git index for %s: %w", repoRelSlash, indexErr)
		}
		if inIndex {
			if _, err := runGit(repoDir, "--literal-pathspecs", "rm", "-f", "--cached", "--", repoRelSlash); err != nil {
				return fmt.Errorf("unstage %s: %w", repoRelSlash, err)
			}
		}
		if err := removeRevertTarget(target); err != nil {
			return err
		}
	}

	globalRepoDiffCache.invalidate(repoDir)
	return nil
}

func (m *worktreeManager) resolveBaseBranchDrift(meta worktreeMeta) (string, int, int) {
	if !meta.Isolated || strings.TrimSpace(meta.Directory) == "" {
		return "", 0, 0
	}
	rootRepo := m.primaryGitRepoDir()
	baseBranch := strings.TrimSpace(resolveGitBranchFast(rootRepo))
	if baseBranch == "" || baseBranch == "HEAD" || baseBranch == strings.TrimSpace(meta.Branch) {
		return baseBranch, 0, 0
	}
	rootSHA := resolveGitHeadFast(rootRepo, resolveGitDirFast(rootRepo))
	wtSHA := resolveGitHeadFast(meta.Directory, resolveGitDirFast(meta.Directory))
	if rootSHA != "" && rootSHA == wtSHA {
		return baseBranch, 0, 0
	}
	out, err := runGit(meta.Directory, "rev-list", "--left-right", "--count", "refs/heads/"+baseBranch+"...HEAD")
	if err != nil {
		return baseBranch, 0, 0
	}
	fields := strings.Fields(out)
	if len(fields) != 2 {
		return baseBranch, 0, 0
	}
	behind, _ := strconv.Atoi(fields[0])
	ahead, _ := strconv.Atoi(fields[1])
	return baseBranch, behind, ahead
}

// SyncWithBase rebases an isolated session worktree onto the primary repository's
// current branch using --autostash, aborting cleanly if conflicts occur.
func (m *worktreeManager) SyncWithBase(sessionID string) (worktreeStatus, error) {
	m.ops.Lock()
	defer m.ops.Unlock()

	sessionID = sanitizeSessionID(sessionID)
	meta := m.resolveSessionMeta(sessionID)
	if !meta.Isolated || strings.TrimSpace(meta.Directory) == "" {
		return worktreeStatus{}, errors.New("session is not in an isolated git worktree")
	}

	rootRepo := m.primaryGitRepoDir()
	baseBranch, err := runGit(rootRepo, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return worktreeStatus{}, fmt.Errorf("resolve base branch: %w", err)
	}
	baseBranch = strings.TrimSpace(baseBranch)
	if baseBranch == "" || baseBranch == "HEAD" {
		return worktreeStatus{}, errors.New("cannot sync: primary workspace is on a detached HEAD")
	}

	if _, err := runGit(meta.Directory, "-c", "rebase.autoStash=true", "rebase", "refs/heads/"+baseBranch); err != nil {
		_, _ = runGit(meta.Directory, "rebase", "--abort")
		return worktreeStatus{}, fmt.Errorf("rebase onto %s had conflicts and was aborted: %w", baseBranch, err)
	}

	if newBase, baseErr := runGit(meta.Directory, "merge-base", "refs/heads/"+baseBranch, "HEAD"); baseErr == nil && strings.TrimSpace(newBase) != "" {
		meta.BaseCommit = strings.TrimSpace(newBase)
		m.storeMeta(meta)
	}
	globalRepoDiffCache.invalidate(meta.Directory)
	if m.roots != nil && m.roots.quarantine != nil {
		m.roots.quarantine.Clear(meta.Directory)
	}
	return m.Status(sessionID)
}
