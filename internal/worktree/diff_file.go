package worktree

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// DiffFile returns the authoritative full-content diff for a single relative file
// path in the session's worktree or repository, including large or generated files
// whose patches were summarized in the bulk diff response.
func (m *worktreeManager) DiffFile(sessionID, relPath string) (worktreeFileDiff, error) {
	return m.DiffFileWithExtraDirs(sessionID, relPath, nil)
}

// DiffFileWithExtraDirs extends DiffFile to also resolve single-file diffs inside
// secondary workspace directories (extraDirs) while keeping requests bound to the
// session's primary directory.
func (m *worktreeManager) DiffFileWithExtraDirs(sessionID, relPath string, extraDirs []string) (worktreeFileDiff, error) {
	cleaned := filepath.ToSlash(filepath.Clean(strings.TrimPrefix(strings.TrimSpace(relPath), "./")))
	if cleaned == "" || cleaned == "." || strings.HasPrefix(cleaned, "..") || strings.HasPrefix(cleaned, "/") {
		return worktreeFileDiff{}, fmt.Errorf("invalid relative file path")
	}

	meta := m.resolveSessionMeta(sessionID)
	if meta.Directory == "" {
		return worktreeFileDiff{}, fmt.Errorf("session directory not found")
	}

	var externalErr error
	if !meta.Isolated && len(extraDirs) > 0 {
		if matched, ok := matchExternalRepoForFile(meta.Directory, cleaned, extraDirs); ok {
			subRel := strings.TrimPrefix(cleaned, matched.RelPrefix+"/")
			repoDir, repoRelPath := resolveRepoForRelPath(matched.Dir, filepath.FromSlash(subRel))
			if !regularFileStaysWithinRepo(matched.Dir, repoDir) {
				return worktreeFileDiff{}, fmt.Errorf("file diff not found: %s", cleaned)
			}
			effectivePrefix := matched.RelPrefix
			if filepath.Clean(repoDir) != filepath.Clean(matched.Dir) {
				if rel, err := filepath.Rel(matched.Dir, repoDir); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
					effectivePrefix = matched.RelPrefix + "/" + filepath.ToSlash(rel)
				}
			}
			diff, err := diffSingleFileInRepo(repoDir, filepath.ToSlash(repoRelPath), cleaned, "HEAD", effectivePrefix, true)
			if err == nil {
				return diff, nil
			}
			externalErr = err
		}
	}

	repoDir, repoRelPath := resolveRepoForRelPath(meta.Directory, filepath.FromSlash(cleaned))
	if !regularFileStaysWithinRepo(meta.Directory, repoDir) {
		return worktreeFileDiff{}, fmt.Errorf("file diff not found: %s", cleaned)
	}
	repoRelPath = filepath.ToSlash(repoRelPath)
	diffTarget := "HEAD"
	var relPrefix string
	includeRepoDir := false
	if filepath.Clean(repoDir) == filepath.Clean(meta.Directory) {
		if meta.Isolated && strings.TrimSpace(meta.BaseCommit) != "" {
			diffTarget = strings.TrimSpace(meta.BaseCommit)
		}
	} else if rel, err := filepath.Rel(meta.Directory, repoDir); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		relPrefix = filepath.ToSlash(rel)
		includeRepoDir = true
	}

	diff, err := diffSingleFileInRepo(repoDir, repoRelPath, cleaned, diffTarget, relPrefix, includeRepoDir)
	if err != nil && externalErr != nil {
		return worktreeFileDiff{}, externalErr
	}
	return diff, err
}

func matchExternalRepoForFile(primaryDir, cleanedRelPath string, extraDirs []string) (gitRepoTarget, bool) {
	repos := discoverWorkspaceGitRepos(primaryDir, extraDirs)
	var best gitRepoTarget
	bestLen := -1
	for _, repo := range repos {
		if !repo.External || repo.RelPrefix == "" {
			continue
		}
		if strings.HasPrefix(cleanedRelPath, repo.RelPrefix+"/") && len(repo.RelPrefix) > bestLen {
			best = repo
			bestLen = len(repo.RelPrefix)
		}
	}
	return best, bestLen >= 0
}

func diffSingleFileInRepo(
	repoDir, repoRelPath, displayFile, diffTarget, relPrefix string,
	includeRepoDir bool,
) (worktreeFileDiff, error) {
	var repoBranch, repoDirOut string
	if relPrefix != "" || includeRepoDir {
		repoBranch = resolveGitBranchFast(repoDir)
		repoDirOut = repoDir
	}

	useCached := false
	numstat, err := runGitRaw(repoDir, "--literal-pathspecs", "diff", "--no-renames", "--numstat", "-z", diffTarget, "--", repoRelPath)
	if err != nil && diffTarget != "HEAD" {
		diffTarget = "HEAD"
		numstat, err = runGitRaw(repoDir, "--literal-pathspecs", "diff", "--no-renames", "--numstat", "-z", "HEAD", "--", repoRelPath)
	}
	if err != nil {
		if cached, cachedErr := runGitRaw(repoDir, "--literal-pathspecs", "diff", "--cached", "--no-renames", "--numstat", "-z", "--", repoRelPath); cachedErr == nil {
			numstat = cached
			err = nil
			useCached = true
		}
	}

	generated := classifyGeneratedFile(displayFile)
	stamp := fileStatStamp(repoDir, repoRelPath)

	if err == nil && strings.TrimSpace(numstat) != "" {
		line := strings.Split(strings.TrimSuffix(numstat, "\x00"), "\x00")[0]
		fields := strings.SplitN(line, "\t", 3)
		add, del := 0, 0
		binary := false
		if len(fields) >= 2 {
			if fields[0] == "-" || fields[1] == "-" {
				binary = true
			} else {
				add, _ = strconv.Atoi(fields[0])
				del, _ = strconv.Atoi(fields[1])
			}
		}
		patchArgs := []string{"-c", "core.quotepath=false", "--literal-pathspecs", "diff", "--no-renames", "--no-ext-diff", "--no-textconv", "--no-color", "-U3"}
		if useCached {
			patchArgs = append(patchArgs, "--cached")
		} else {
			patchArgs = append(patchArgs, diffTarget)
		}
		patchArgs = append(patchArgs, "--", repoRelPath)
		patchRaw, _ := runGitRaw(repoDir, patchArgs...)
		if relPrefix != "" {
			patchRaw = prefixPatchFilePaths(patchRaw, repoRelPath, displayFile)
		}
		st := "modified"
		if strings.Contains(patchRaw, "\nnew file mode ") {
			st = "added"
		} else if strings.Contains(patchRaw, "\ndeleted file mode ") {
			st = "deleted"
		}
		large := len(patchRaw) > maxSingleFilePatchBytes
		if large {
			patchRaw = truncatePatchOnBoundary(patchRaw, maxSingleFilePatchBytes)
		}
		return worktreeFileDiff{
			File:          displayFile,
			Patch:         strings.TrimSpace(patchRaw),
			Additions:     add,
			Deletions:     del,
			Status:        st,
			Repo:          relPrefix,
			RepoDir:       repoDirOut,
			Branch:        repoBranch,
			GeneratedLike: generated,
			Binary:        binary,
			Large:         large,
			Stamp:         stamp,
		}, nil
	}

	// Fallback: check if it is an untracked file
	if isIgnoredUntrackedWorktreePath(repoRelPath) || isRootEnvFile(repoRelPath) {
		return worktreeFileDiff{}, fmt.Errorf("file diff not found: %s", displayFile)
	}
	untrackedOut, untrackedErr := runGitRaw(repoDir, "--literal-pathspecs", "ls-files", "--others", "--exclude-standard", "-z", "--", repoRelPath)
	if untrackedErr != nil || strings.TrimSpace(strings.TrimSuffix(untrackedOut, "\x00")) == "" {
		return worktreeFileDiff{}, fmt.Errorf("file diff not found: %s", displayFile)
	}
	full := filepath.Join(repoDir, filepath.FromSlash(repoRelPath))
	info, statErr := os.Lstat(full)
	if statErr != nil || !info.Mode().IsRegular() || !regularFileStaysWithinRepo(repoDir, full) {
		return worktreeFileDiff{}, fmt.Errorf("file diff not found: %s", displayFile)
	}

	large := info.Size() > maxSingleFilePatchBytes
	data, readErr := readBoundedFile(full, maxSingleFilePatchBytes+1)
	if readErr != nil || bytes.IndexByte(data, 0) != -1 {
		return worktreeFileDiff{
			File:          displayFile,
			Status:        "added",
			Repo:          relPrefix,
			RepoDir:       repoDirOut,
			Branch:        repoBranch,
			GeneratedLike: generated,
			Binary:        readErr == nil,
			Large:         large,
			Stamp:         stamp,
		}, nil
	}
	if len(data) > maxSingleFilePatchBytes {
		large = true
		data = []byte(truncatePatchOnBoundary(string(data), maxSingleFilePatchBytes))
	}
	text := strings.TrimSuffix(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	var lines []string
	if len(data) > 0 {
		lines = strings.Split(text, "\n")
	}
	var patchBuf strings.Builder
	patchBuf.WriteString(fmt.Sprintf("diff --git a/%s b/%s\nnew file mode 100644\n--- /dev/null\n+++ b/%s\n", displayFile, displayFile, displayFile))
	if len(lines) > 0 {
		patchBuf.WriteString(fmt.Sprintf("@@ -0,0 +1,%d @@\n", len(lines)))
		for _, l := range lines {
			patchBuf.WriteString("+" + l + "\n")
		}
	}
	patch := patchBuf.String()
	if len(patch) > maxSingleFilePatchBytes {
		large = true
		patch = truncatePatchOnBoundary(patch, maxSingleFilePatchBytes)
	}
	return worktreeFileDiff{
		File:          displayFile,
		Patch:         strings.TrimSpace(patch),
		Additions:     len(lines),
		Deletions:     0,
		Status:        "added",
		Repo:          relPrefix,
		RepoDir:       repoDirOut,
		Branch:        repoBranch,
		GeneratedLike: generated,
		Large:         large,
		Stamp:         stamp,
	}, nil
}

func readBoundedFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if limit <= 0 {
		return io.ReadAll(f)
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

// truncatePatchOnBoundary truncates patch at the last newline within limit when
// present, or backs up to the nearest valid UTF-8 rune boundary so neither multi-byte
// runes nor unified diff lines are torn in half.
func truncatePatchOnBoundary(patch string, limit int) string {
	if limit <= 0 || len(patch) <= limit {
		return patch
	}
	sub := patch[:limit]
	if nl := strings.LastIndexByte(sub, '\n'); nl > 0 {
		return sub[:nl+1]
	}
	for len(sub) > 0 && !utf8.RuneStart(sub[len(sub)-1]) {
		sub = sub[:len(sub)-1]
	}
	if len(sub) > 0 {
		if r, size := utf8.DecodeLastRuneInString(sub); r == utf8.RuneError && size == 1 {
			sub = sub[:len(sub)-1]
		}
	}
	return sub
}

func regularFileStaysWithinRepo(repoDir, fullPath string) bool {
	resolvedRepo, errRepo := filepath.EvalSymlinks(repoDir)
	if errRepo != nil {
		return false
	}
	return regularFileStaysWithinResolvedRepo(filepath.Clean(resolvedRepo), fullPath)
}

func regularFileStaysWithinResolvedRepo(resolvedRepo, fullPath string) bool {
	resolvedFile, errFile := filepath.EvalSymlinks(fullPath)
	if errFile != nil {
		return false
	}
	resolvedFile = filepath.Clean(resolvedFile)
	return resolvedFile == resolvedRepo || strings.HasPrefix(resolvedFile, resolvedRepo+string(filepath.Separator))
}

// subRepoStaysWithinRoot reports whether subRepoDir resolves strictly beneath
// baseDir, rejecting symlink escapes to external directories and self-loops.
func subRepoStaysWithinRoot(baseDir, subRepoDir string) bool {
	resolvedBase, errBase := filepath.EvalSymlinks(baseDir)
	if errBase != nil {
		return false
	}
	resolvedSub, errSub := filepath.EvalSymlinks(subRepoDir)
	if errSub != nil {
		return false
	}
	resolvedBase = filepath.Clean(resolvedBase)
	resolvedSub = filepath.Clean(resolvedSub)
	return resolvedSub != resolvedBase && strings.HasPrefix(resolvedSub, resolvedBase+string(filepath.Separator))
}
