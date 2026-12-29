package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/hoxiai/hoxi/internal/subproc"
)

const maxSelectiveCommitFiles = 500

// CommitAndPushWorktreeFiles stages and commits only the explicitly selected
// repository-relative paths using an isolated scratch Git index so unrelated
// staged or unstaged edits in the working tree remain untouched.
func (m *worktreeManager) CommitAndPushWorktreeFiles(
	sessionID, message string,
	push bool,
	files []string,
) (CommitAndPushResult, error) {
	if len(files) == 0 {
		return CommitAndPushResult{}, errors.New("at least one file must be selected for selective commit")
	}
	if len(files) > maxSelectiveCommitFiles {
		return CommitAndPushResult{}, fmt.Errorf("too many selected files (%d > %d)", len(files), maxSelectiveCommitFiles)
	}
	msg := strings.TrimSpace(message)
	if msg == "" {
		return CommitAndPushResult{}, errors.New("commit message is required")
	}

	m.ops.Lock()
	defer m.ops.Unlock()

	workDir := m.resolveWorkDir(sessionID)
	repoRoot, effectiveFiles, err := resolveSelectiveCommitTarget(workDir, files)
	if err != nil {
		return CommitAndPushResult{}, err
	}

	normalized, err := normalizeSelectiveCommitPaths(repoRoot, effectiveFiles)
	if err != nil {
		return CommitAndPushResult{}, err
	}

	commitHash, branch, err := commitSelectedFilesIsolatedIndex(repoRoot, msg, normalized)
	if commitHash != "" {
		globalRepoDiffCache.invalidate(repoRoot)
		if filepath.Clean(workDir) != filepath.Clean(repoRoot) {
			globalRepoDiffCache.invalidate(workDir)
		}
	}
	if err != nil {
		if commitHash != "" {
			return CommitAndPushResult{
				OK:      false,
				Commit:  commitHash,
				Branch:  branch,
				Pushed:  false,
				Message: msg,
			}, err
		}
		return CommitAndPushResult{}, err
	}

	var remote string
	if push {
		r, pushErr := runGitPush(repoRoot, branch)
		if pushErr != nil {
			return CommitAndPushResult{
				OK:      false,
				Commit:  commitHash,
				Branch:  branch,
				Pushed:  false,
				Message: msg,
			}, pushErr
		}
		remote = r
	}

	return CommitAndPushResult{
		OK:         true,
		Commit:     commitHash,
		Branch:     branch,
		Remote:     remote,
		Pushed:     push,
		Message:    msg,
		CompareURL: buildRemoteCompareURL(resolveGitRemoteURLFast(repoRoot, remote), "", branch),
	}, nil
}

func resolveSelectiveCommitTarget(workDir string, files []string) (string, []string, error) {
	return resolveSelectiveCommitTargetWithRegistration(workDir, files, true)
}

func resolveSelectiveCommitTargetReadOnly(workDir string, files []string) (string, []string, error) {
	return resolveSelectiveCommitTargetWithRegistration(workDir, files, false)
}

func resolveSelectiveCommitTargetWithRegistration(workDir string, files []string, registerActive bool) (string, []string, error) {
	baseDir := filepath.Clean(strings.TrimSpace(workDir))
	var chosenRoot string
	var chosenNestedDir string
	var chosenIsNested bool
	resolvedFiles := make([]string, 0, len(files))

	for _, raw := range files {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n") {
			return "", nil, fmt.Errorf("invalid selected file %q", raw)
		}
		if runtime.GOOS != "windows" && strings.Contains(trimmed, "\\") {
			return "", nil, fmt.Errorf("invalid selected file %q", raw)
		}
		slash := filepath.ToSlash(trimmed)
		if filepath.IsAbs(trimmed) || strings.HasPrefix(slash, "/") || strings.HasPrefix(trimmed, `\`) ||
			(len(slash) >= 2 && slash[1] == ':' && ((slash[0] >= 'a' && slash[0] <= 'z') || (slash[0] >= 'A' && slash[0] <= 'Z'))) {
			return "", nil, fmt.Errorf("invalid selected file %q", raw)
		}
		for _, part := range strings.Split(slash, "/") {
			if part == ".." || strings.EqualFold(part, ".git") {
				return "", nil, fmt.Errorf("invalid selected file %q", raw)
			}
		}
		cleaned := filepath.Clean(strings.TrimPrefix(slash, "./"))
		if cleaned == "" || cleaned == "." || strings.HasPrefix(cleaned, "..") {
			return "", nil, fmt.Errorf("invalid selected file %q", raw)
		}

		repoDir, subRel := findRepoForRelPath(baseDir, filepath.FromSlash(cleaned))
		isNested := filepath.Clean(repoDir) != baseDir
		if isNested {
			if !regularFileStaysWithinRepo(baseDir, repoDir) {
				return "", nil, fmt.Errorf("invalid selected file %q: escapes repository", raw)
			}
			repoRoot, err := resolveCanonicalGitRoot(repoDir)
			if err != nil {
				return "", nil, err
			}
			if chosenRoot == "" {
				chosenRoot = repoRoot
				chosenNestedDir = filepath.Clean(repoDir)
				chosenIsNested = true
			} else if chosenRoot != repoRoot {
				return "", nil, errors.New("selected files span multiple git repositories; commit each repository separately")
			}
			resolvedFiles = append(resolvedFiles, filepath.ToSlash(subRel))
			continue
		}

		repoRoot, err := resolveCanonicalGitRoot(baseDir)
		if err != nil {
			return "", nil, fmt.Errorf("not a git repository: %s", workDir)
		}
		if chosenRoot == "" {
			chosenRoot = repoRoot
		} else if chosenRoot != repoRoot || chosenIsNested {
			return "", nil, errors.New("selected files span multiple git repositories; commit each repository separately")
		}
		resolvedFiles = append(resolvedFiles, trimmed)
	}

	if chosenRoot == "" {
		return "", nil, errors.New("at least one file must be selected for selective commit")
	}
	if registerActive && chosenIsNested && chosenNestedDir != "" {
		registerActiveSubRepo(baseDir, chosenNestedDir)
	}
	return chosenRoot, resolvedFiles, nil
}

func resolveCanonicalGitRoot(workDir string) (string, error) {
	top, err := runGit(workDir, "rev-parse", "--show-toplevel")
	if err != nil || strings.TrimSpace(top) == "" {
		return "", fmt.Errorf("not a git repository: %w", err)
	}
	root := filepath.Clean(strings.TrimSpace(top))
	if resolved, err := filepath.EvalSymlinks(root); err == nil && resolved != "" {
		root = filepath.Clean(resolved)
	}
	return root, nil
}

func normalizeSelectiveCommitPaths(repoRoot string, files []string) ([]string, error) {
	seen := make(map[string]struct{}, len(files))
	out := make([]string, 0, len(files))
	for _, raw := range files {
		rel, err := sessionPath(repoRoot, strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("invalid selected file %q: %w", raw, err)
		}
		if _, dup := seen[rel]; dup {
			continue
		}
		seen[rel] = struct{}{}
		out = append(out, rel)
	}
	if len(out) == 0 {
		return nil, errors.New("at least one file must be selected for selective commit")
	}
	sort.Strings(out)
	return out, nil
}

func runGitWithScratchIndex(repoRoot, scratchIndex string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitCommandTimeout)
	defer cancel()
	cmd := subproc.CommandContext(ctx, "git", append([]string{"-C", repoRoot}, args...)...)
	baseEnv := nonInteractiveGitEnv("GIT_LITERAL_PATHSPECS=1", "GCM_INTERACTIVE=never")
	env := make([]string, 0, len(baseEnv)+1)
	for _, kv := range baseEnv {
		key := strings.SplitN(kv, "=", 2)[0]
		if strings.EqualFold(key, "GIT_INDEX_FILE") {
			continue
		}
		env = append(env, kv)
	}
	if scratchIndex != "" {
		env = append(env, "GIT_INDEX_FILE="+scratchIndex)
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg != "" {
			return "", fmt.Errorf("git %s: %s: %w", args[0], msg, err)
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return strings.TrimRight(stdout.String(), "\r\n"), nil
}

// Compare index entries, not file contents: a staged deletion followed by an
// untracked replacement is invisible to a plain `git diff` against the index.
func checkSelectedIndex(repoRoot, scratchIndex string, selected []string) (string, error) {
	args := append([]string{"ls-files", "--stage", "-z", "--"}, selected...)
	before, err := runGitWithScratchIndex(repoRoot, "", args...)
	if err != nil {
		return "", err
	}
	changed, err := runGitWithScratchIndex(repoRoot, "", append([]string{"diff", "--cached", "--no-renames", "--name-only", "-z", "--"}, selected...)...)
	if err != nil || changed == "" {
		return before, err
	}
	staged := strings.Split(strings.TrimSuffix(changed, "\x00"), "\x00")
	args = append([]string{"ls-files", "--stage", "-z", "--"}, staged...)
	real, err := runGitWithScratchIndex(repoRoot, "", args...)
	if err != nil {
		return "", err
	}
	next, err := runGitWithScratchIndex(repoRoot, scratchIndex, args...)
	if err != nil {
		return "", err
	}
	if real != next {
		return "", errors.New("selected files have independent staged changes; resolve them before committing")
	}
	return before, nil
}

func commitSelectedFilesIsolatedIndex(repoRoot, message string, relPaths []string) (string, string, error) {
	gitDirRaw, err := runGit(repoRoot, "rev-parse", "--git-dir")
	if err != nil || strings.TrimSpace(gitDirRaw) == "" {
		return "", "", fmt.Errorf("resolve git dir: %w", err)
	}
	gitDir := strings.TrimSpace(gitDirRaw)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(repoRoot, gitDir)
	}

	// m.ops only serializes Hoxi writers. Take Git's own lock before reading
	// HEAD or the real index and keep it through publication of both results.
	// Commit hooks still operate on the isolated candidate index.
	index := filepath.Join(gitDir, "index")
	lock, err := os.OpenFile(index+".lock", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", "", fmt.Errorf("lock real git index: %w", err)
	}
	owned, err := lock.Stat()
	ownsLock := func() bool {
		info, statErr := os.Lstat(lock.Name())
		return statErr == nil && owned != nil && os.SameFile(owned, info)
	}
	defer func() {
		remove := ownsLock()
		_ = lock.Close()
		if remove {
			_ = os.Remove(lock.Name())
		}
	}()
	if err != nil {
		return "", "", fmt.Errorf("stat real git index lock: %w", err)
	}
	indexInfo, statErr := os.Lstat(index)
	if statErr != nil && !os.IsNotExist(statErr) {
		return "", "", fmt.Errorf("stat real git index: %w", statErr)
	}
	if indexInfo != nil && !indexInfo.Mode().IsRegular() {
		return "", "", errors.New("selective commit requires a regular git index file")
	}

	for _, state := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "sequencer"} {
		if _, err := os.Lstat(filepath.Join(gitDir, state)); !os.IsNotExist(err) {
			return "", "", errors.New("selective commit refused during an in-progress git operation")
		}
	}
	if unmerged, err := runGitWithScratchIndex(repoRoot, "", "ls-files", "--unmerged"); err != nil || strings.TrimSpace(unmerged) != "" {
		return "", "", errors.New("selective commit requires a resolved index")
	}

	tmp, err := os.MkdirTemp(gitDir, "hoxi-selective-index-*")
	if err != nil {
		return "", "", fmt.Errorf("create scratch index: %w", err)
	}
	defer os.RemoveAll(tmp)
	scratchIndex := filepath.Join(tmp, "candidate")

	hasHead := false
	if _, headErr := runGit(repoRoot, "rev-parse", "--verify", "HEAD"); headErr == nil {
		hasHead = true
		if _, err := runGitWithScratchIndex(repoRoot, scratchIndex, "read-tree", "HEAD"); err != nil {
			return "", "", fmt.Errorf("seed scratch index from HEAD: %w", err)
		}
	}

	addArgs := append([]string{"add", "-A", "--"}, relPaths...)
	if _, err := runGitWithScratchIndex(repoRoot, scratchIndex, addArgs...); err != nil {
		return "", "", fmt.Errorf("stage selected files: %w", err)
	}

	if hasHead {
		if _, diffErr := runGitWithScratchIndex(repoRoot, scratchIndex, "diff", "--cached", "--quiet", "HEAD"); diffErr == nil {
			return "", "", errors.New("no changes in selected files")
		}
	} else {
		cachedList, err := runGitWithScratchIndex(repoRoot, scratchIndex, "ls-files", "--cached")
		if err != nil || strings.TrimSpace(cachedList) == "" {
			return "", "", errors.New("no changes in selected files")
		}
	}

	before, err := checkSelectedIndex(repoRoot, scratchIndex, relPaths)
	if err != nil {
		return "", "", err
	}
	if !ownsLock() {
		return "", "", errors.New("lost real git index lock before commit")
	}
	commitMsg := appendHoxiCoAuthorFor(repoRoot, message)
	if _, err := runGitWithScratchIndex(repoRoot, scratchIndex, "commit", "-m", commitMsg); err != nil {
		return "", "", err
	}

	hash, _ := runGit(repoRoot, "rev-parse", "--short", "HEAD")
	branch, _ := runGit(repoRoot, "rev-parse", "--abbrev-ref", "HEAD")

	// Reset a private copy, not the live index. A live reset would require
	// dropping index.lock between the last comparison and the write.
	current, err := runGitWithScratchIndex(repoRoot, "", append([]string{"ls-files", "--stage", "-z", "--"}, relPaths...)...)
	if err != nil || current != before || !ownsLock() {
		return hash, branch, fmt.Errorf("committed %s, but the selected index changed or became unreadable; left it untouched", hash)
	}
	updatedIndex := filepath.Join(tmp, "updated")
	mode := os.FileMode(0o600)
	if indexInfo != nil {
		mode = indexInfo.Mode().Perm()
		// copyFileExact preserves the real index's original mtime atomically before
		// rename so Git's racy-git protection still detects and smudges unrelated
		// entries modified with the same byte length in the same second as the index.
		if err := copyFileExact(index, updatedIndex, 0o600); err != nil {
			return hash, branch, fmt.Errorf("committed %s, but failed to copy real git index: %w", hash, err)
		}
	}
	syncArgs := append([]string{"reset", "-q", "HEAD", "--"}, relPaths...)
	if _, syncErr := runGitWithScratchIndex(repoRoot, updatedIndex, syncArgs...); syncErr != nil {
		return hash, branch, fmt.Errorf("committed %s, but failed to sync real git index: %w", hash, syncErr)
	}
	if !ownsLock() {
		return hash, branch, fmt.Errorf("committed %s, but lost real git index lock; left index untouched", hash)
	}
	// copyFileDurable sets updatedIndex's mtime on the temp file before os.Rename
	// so the live index atomically carries the exact timestamp Git evaluated.
	if syncErr := copyFileDurable(updatedIndex, index, mode); syncErr != nil {
		return hash, branch, fmt.Errorf("committed %s, but failed to sync real git index: %w", hash, syncErr)
	}

	return hash, branch, nil
}
