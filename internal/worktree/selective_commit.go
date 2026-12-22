package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	if repoRoot, err := resolveCanonicalGitRoot(workDir); err == nil {
		return repoRoot, files, nil
	}
	repos := discoverGitRepos(workDir)
	for _, repo := range repos {
		prefix := strings.Trim(filepath.ToSlash(strings.TrimSpace(repo.RelPrefix)), "/")
		if prefix == "" {
			continue
		}
		wantPrefix := prefix + "/"
		stripped := make([]string, 0, len(files))
		allMatch := true
		for _, raw := range files {
			norm := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"), "./")
			if !strings.HasPrefix(norm, wantPrefix) || len(norm) == len(wantPrefix) {
				allMatch = false
				break
			}
			stripped = append(stripped, strings.TrimPrefix(norm, wantPrefix))
		}
		if allMatch && len(stripped) > 0 {
			repoRoot, err := resolveCanonicalGitRoot(repo.Dir)
			if err != nil {
				return "", nil, err
			}
			return repoRoot, stripped, nil
		}
	}
	return "", nil, fmt.Errorf("not a git repository: %s", workDir)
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
	baseEnv := nonInteractiveGitEnv("GIT_LITERAL_PATHSPECS=1")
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
	return strings.TrimSpace(stdout.String()), nil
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

	for _, state := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "sequencer"} {
		if _, err := os.Lstat(filepath.Join(gitDir, state)); !os.IsNotExist(err) {
			return "", "", errors.New("selective commit refused during an in-progress git operation")
		}
	}
	if unmerged, err := runGit(repoRoot, "ls-files", "--unmerged"); err != nil || strings.TrimSpace(unmerged) != "" {
		return "", "", errors.New("selective commit requires a resolved index")
	}

	tmpFile, err := os.CreateTemp(gitDir, "hoxi-selective-index-*")
	if err != nil {
		return "", "", fmt.Errorf("create scratch index: %w", err)
	}
	scratchIndex := tmpFile.Name()
	_ = tmpFile.Close()
	// Remove the empty placeholder file so git creates a valid v2 index header.
	_ = os.Remove(scratchIndex)
	defer func() {
		_ = os.Remove(scratchIndex)
		_ = os.Remove(scratchIndex + ".lock")
	}()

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

	commitMsg := appendHoxiCoAuthorFor(repoRoot, message)
	if _, err := runGitWithScratchIndex(repoRoot, scratchIndex, "commit", "-m", commitMsg); err != nil {
		return "", "", err
	}

	hash, _ := runGit(repoRoot, "rev-parse", "--short", "HEAD")
	branch, _ := runGit(repoRoot, "rev-parse", "--abbrev-ref", "HEAD")

	// Sync only the committed paths in the real index to the new HEAD so
	// unrelated pre-staged changes on other files stay intact.
	syncArgs := append([]string{"reset", "-q", "HEAD", "--"}, relPaths...)
	if _, syncErr := runGitWithScratchIndex(repoRoot, "", syncArgs...); syncErr != nil {
		return hash, branch, fmt.Errorf("committed %s, but failed to sync real git index: %w", hash, syncErr)
	}

	return hash, branch, nil
}
