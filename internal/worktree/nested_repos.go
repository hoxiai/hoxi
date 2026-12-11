package worktree

import (
	"bufio"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// PathBelongsToNestedGitRepo reports whether targetPath (relative to rootDir or
// absolute inside rootDir) belongs to a nested Git repository (standalone repo
// at any depth or .gitmodules submodule) beneath rootDir. Parent `git worktree
// add` does not clone or isolate nested repositories.
func PathBelongsToNestedGitRepo(rootDir, targetPath string) bool {
	cleanRoot := filepath.Clean(strings.TrimSpace(rootDir))
	rawTarget := strings.TrimSpace(targetPath)
	if cleanRoot == "" || cleanRoot == "." || rawTarget == "" {
		return false
	}
	rootInfo, err := os.Stat(cleanRoot)
	if err != nil || !rootInfo.IsDir() {
		return false
	}
	resolvedRoot := cleanRoot
	if r, evalErr := filepath.EvalSymlinks(cleanRoot); evalErr == nil {
		resolvedRoot = filepath.Clean(r)
	}
	relSlash, absTarget, ok := resolveTargetWithinRoot(cleanRoot, resolvedRoot, rootInfo, rawTarget)
	if !ok {
		return false
	}
	submodules := parseGitmodulesPaths(filepath.Join(cleanRoot, ".gitmodules"))
	if targetHitsNestedRepo(cleanRoot, resolvedRoot, rootInfo, submodules, relSlash, absTarget) {
		return true
	}
	if evalTarget, ok := resolveSymlinkedTargetPath(absTarget); ok && evalTarget != absTarget {
		if rel2, abs2, ok2 := resolveTargetWithinRoot(cleanRoot, resolvedRoot, rootInfo, evalTarget); ok2 {
			return targetHitsNestedRepo(cleanRoot, resolvedRoot, rootInfo, submodules, rel2, abs2)
		}
		// Symlink inside rootDir pointing to an external Git repository: parent
		// `git worktree add` copies the symlink, so parallel tasks would mutate
		// the same external repository without isolation.
		if pathHasAncestorGitMarker(evalTarget) {
			return true
		}
	}
	return false
}

func pathHasAncestorGitMarker(target string) bool {
	cur := filepath.Clean(target)
	for {
		if hasGitMarker(cur) {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

func resolveTargetWithinRoot(cleanRoot, resolvedRoot string, rootInfo os.FileInfo, rawTarget string) (string, string, bool) {
	if !filepath.IsAbs(rawTarget) {
		norm := path.Clean(strings.ReplaceAll(rawTarget, "\\", "/"))
		if norm == "" || norm == "." || norm == ".." || strings.HasPrefix(norm, "../") || strings.HasPrefix(norm, "/") {
			return "", "", false
		}
		return norm, filepath.Join(cleanRoot, filepath.FromSlash(norm)), true
	}
	cleanTarget := filepath.Clean(rawTarget)
	for _, base := range []string{cleanRoot, resolvedRoot} {
		rel, err := filepath.Rel(base, cleanTarget)
		if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			relSlash := filepath.ToSlash(rel)
			return relSlash, filepath.Join(cleanRoot, filepath.FromSlash(relSlash)), true
		}
	}
	// Fall back to filesystem identity walk to handle case-insensitive volumes
	// (e.g. macOS APFS) and symlinked ancestor prefixes.
	var revSegs []string
	cur := cleanTarget
	for {
		if fi, err := os.Stat(cur); err == nil && os.SameFile(rootInfo, fi) {
			if len(revSegs) == 0 {
				return "", "", false
			}
			for i, j := 0, len(revSegs)-1; i < j; i, j = i+1, j-1 {
				revSegs[i], revSegs[j] = revSegs[j], revSegs[i]
			}
			relSlash := strings.Join(revSegs, "/")
			return relSlash, filepath.Join(cleanRoot, filepath.FromSlash(relSlash)), true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", "", false
		}
		revSegs = append(revSegs, filepath.Base(cur))
		cur = parent
	}
}

func resolveSymlinkedTargetPath(absTarget string) (string, bool) {
	var revTail []string
	cur := filepath.Clean(absTarget)
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				return "", false
			}
			out := filepath.Clean(resolved)
			for i := len(revTail) - 1; i >= 0; i-- {
				out = filepath.Join(out, revTail[i])
			}
			return filepath.Clean(out), true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		revTail = append(revTail, filepath.Base(cur))
		cur = parent
	}
}

func targetHitsNestedRepo(cleanRoot, resolvedRoot string, rootInfo os.FileInfo, submodules []string, relSlash, absTarget string) bool {
	if relSlash == ".hoxi/worktrees" || strings.HasPrefix(relSlash, ".hoxi/worktrees/") {
		return false
	}
	for _, sub := range submodules {
		if relSlash == sub || strings.HasPrefix(relSlash, sub+"/") {
			return true
		}
		subAbs := filepath.Join(cleanRoot, filepath.FromSlash(sub))
		if isSameOrAncestorExistingDir(subAbs, absTarget) {
			return true
		}
	}
	cur := filepath.Clean(absTarget)
	for {
		if cur == cleanRoot || cur == resolvedRoot {
			break
		}
		if fi, err := os.Stat(cur); err == nil && os.SameFile(rootInfo, fi) {
			break
		}
		if hasGitMarker(cur) {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return false
}

func isSameOrAncestorExistingDir(ancestorDir, target string) bool {
	ancInfo, err := os.Stat(ancestorDir)
	if err != nil || !ancInfo.IsDir() {
		return false
	}
	cur := filepath.Clean(target)
	for {
		if fi, statErr := os.Stat(cur); statErr == nil && os.SameFile(ancInfo, fi) {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

// NestedGitRepoPaths returns sorted slash-separated relative paths of nested
// Git repositories (standalone nested repos and .gitmodules submodules) inside
// dir. Parent `git worktree add` does not clone or isolate nested repositories.
func NestedGitRepoPaths(dir string) []string {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || clean == "." {
		return nil
	}
	info, err := os.Stat(clean)
	if err != nil || !info.IsDir() {
		return nil
	}
	seen := make(map[string]struct{})
	var scanned []gitRepoTarget
	visited := 0
	scanNestedGitReposWithLimit(clean, clean, 1, 400, 64, &visited, &scanned)
	for _, r := range scanned {
		if p := strings.Trim(strings.TrimSpace(r.RelPrefix), "/"); p != "" {
			seen[p] = struct{}{}
		}
	}
	for _, sub := range parseGitmodulesPaths(filepath.Join(clean, ".gitmodules")) {
		seen[sub] = struct{}{}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func parseGitmodulesPaths(gitmodulesFile string) []string {
	f, err := os.Open(gitmodulesFile)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	scanner := bufio.NewScanner(io.LimitReader(f, 256<<10))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "[") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(line[:eq]), "path") {
			continue
		}
		rawVal := strings.Trim(strings.TrimSpace(line[eq+1:]), `"'`)
		if rawVal == "" {
			continue
		}
		cleanRel := filepath.ToSlash(filepath.Clean(rawVal))
		if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") || strings.HasPrefix(cleanRel, "/") {
			continue
		}
		out = append(out, cleanRel)
	}
	return out
}
