package hoxipaths

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

// CanonicalProjectDir resolves an existing directory path to its canonical
// project root, unwrapping symlinks and collapsing any isolated Hoxi session
// worktree (<root>/.hoxi/worktrees/<session-id>) back to <root>.
func CanonicalProjectDir(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", os.ErrInvalid
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil || !st.IsDir() {
		return "", os.ErrNotExist
	}
	if resolved, evalErr := filepath.EvalSymlinks(abs); evalErr == nil && resolved != "" {
		abs = resolved
	}
	if root := ProjectRootForWorktree(abs); root != "" {
		if rst, rErr := os.Stat(root); rErr == nil && rst.IsDir() {
			if resolved, evalErr := filepath.EvalSymlinks(root); evalErr == nil && resolved != "" {
				abs = resolved
			} else {
				abs = root
			}
		}
	}
	return filepath.Clean(abs), nil
}

// ResolveDeepestSymlink resolves symlinks starting from the deepest existing
// ancestor of absPath and reattaches any non-existent trailing path segments.
func ResolveDeepestSymlink(absPath string) (string, bool) {
	resolved, ok, _ := resolveDeepestSymlinkStrict(absPath)
	return resolved, ok
}

func resolveDeepestSymlinkStrict(absPath string) (resolved string, ok bool, brokenSymlink bool) {
	cur := filepath.Clean(strings.TrimSpace(absPath))
	if cur == "" || !filepath.IsAbs(cur) {
		return "", false, false
	}
	var revTail []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			evaled, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				// An entry exists via Lstat (e.g. dangling symlink or symlink loop)
				// but cannot be resolved safely; treat as broken symlink (fail closed).
				return "", false, true
			}
			out := filepath.Clean(evaled)
			for i := len(revTail) - 1; i >= 0; i-- {
				out = filepath.Join(out, revTail[i])
			}
			return filepath.Clean(out), true, false
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false, false
		}
		revTail = append(revTail, filepath.Base(cur))
		cur = parent
	}
}

func hasWindowsDrivePrefix(raw string) bool {
	if len(raw) < 2 {
		return false
	}
	c := raw[0]
	return ((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) && raw[1] == ':'
}

// NormalizeRelScopePath normalizes a task/link scope path relative to rootDir,
// resolving symlinks at the deepest existing ancestor so internal symlinks
// escaping rootDir are rejected while external symlinks pointing inside rootDir
// canonicalize to their relative subpath.
func NormalizeRelScopePath(rootDir, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) > 1024 || strings.ContainsRune(trimmed, 0) {
		return "", errors.New("path is too long or contains NUL")
	}
	if runtime.GOOS != "windows" && hasWindowsDrivePrefix(trimmed) {
		return "", fmt.Errorf("path %q uses an unsupported drive prefix", raw)
	}
	planDir := strings.TrimSpace(rootDir)
	if filepath.IsAbs(trimmed) {
		clean := filepath.Clean(trimmed)
		if planDir == "" || !filepath.IsAbs(planDir) {
			return "", fmt.Errorf("absolute path %q requires an absolute plan directory", raw)
		}
		rel, ok := relativizeCanonicalScopePath(planDir, clean)
		if !ok {
			return "", fmt.Errorf("path %q is outside plan directory", raw)
		}
		norm := path.Clean(filepath.ToSlash(rel))
		if norm == ".." || strings.HasPrefix(norm, "../") || strings.HasPrefix(norm, "/") {
			return "", fmt.Errorf("path %q escapes plan directory", raw)
		}
		return norm, nil
	}
	norm := path.Clean(strings.ReplaceAll(trimmed, "\\", "/"))
	if norm == ".." || strings.HasPrefix(norm, "../") || strings.HasPrefix(norm, "/") {
		return "", fmt.Errorf("path %q escapes plan directory", raw)
	}
	if planDir != "" && filepath.IsAbs(planDir) {
		joined := filepath.Join(planDir, filepath.FromSlash(norm))
		rel, ok := relativizeCanonicalScopePath(planDir, joined)
		if !ok {
			return "", fmt.Errorf("path %q escapes plan directory via symlink", raw)
		}
		canonNorm := path.Clean(filepath.ToSlash(rel))
		if canonNorm == ".." || strings.HasPrefix(canonNorm, "../") || strings.HasPrefix(canonNorm, "/") {
			return "", fmt.Errorf("path %q escapes plan directory via symlink", raw)
		}
		return canonNorm, nil
	}
	return norm, nil
}

func relativizeCanonicalScopePath(planDir, absTarget string) (string, bool) {
	cleanRoot := filepath.Clean(planDir)
	cleanTarget := filepath.Clean(absTarget)
	canonRoot := cleanRoot
	if resolved, ok, broken := resolveDeepestSymlinkStrict(cleanRoot); broken {
		return "", false
	} else if ok {
		canonRoot = resolved
	}
	canonTarget := cleanTarget
	if resolved, ok, broken := resolveDeepestSymlinkStrict(cleanTarget); broken {
		return "", false
	} else if ok {
		canonTarget = resolved
	}
	if rel, ok := lexicalRelWithin(canonRoot, canonTarget); ok {
		return rel, true
	}
	// If neither path exists on disk (e.g. synthetic unit-test paths), allow a
	// direct lexical containment match only when no symlink resolved elsewhere.
	if canonRoot == cleanRoot && canonTarget == cleanTarget {
		if rel, ok := lexicalRelWithin(cleanRoot, cleanTarget); ok {
			return rel, true
		}
	}
	rootInfo, err := os.Stat(canonRoot)
	if err != nil {
		return "", false
	}
	var revSegs []string
	cur := canonTarget
	for {
		if fi, statErr := os.Stat(cur); statErr == nil && os.SameFile(rootInfo, fi) {
			if len(revSegs) == 0 {
				return ".", true
			}
			for i, j := 0, len(revSegs)-1; i < j; i, j = i+1, j-1 {
				revSegs[i], revSegs[j] = revSegs[j], revSegs[i]
			}
			return filepath.Join(revSegs...), true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		revSegs = append(revSegs, filepath.Base(cur))
		cur = parent
	}
}

func lexicalRelWithin(base, target string) (string, bool) {
	sep := string(filepath.Separator)
	rel, err := filepath.Rel(base, target)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+sep) && !filepath.IsAbs(rel) {
		return rel, true
	}
	if runtime.GOOS == "windows" {
		if strings.EqualFold(base, target) {
			return ".", true
		}
		baseVol := filepath.VolumeName(base)
		targetVol := filepath.VolumeName(target)
		if !strings.EqualFold(baseVol, targetVol) {
			return "", false
		}
		splitTrim := func(p string) []string {
			trimmed := strings.Trim(p, `\/`)
			if trimmed == "" {
				return nil
			}
			return strings.Split(trimmed, sep)
		}
		baseSegs := splitTrim(base[len(baseVol):])
		targetSegs := splitTrim(target[len(targetVol):])
		if len(targetSegs) < len(baseSegs) {
			return "", false
		}
		for i := range baseSegs {
			if !strings.EqualFold(baseSegs[i], targetSegs[i]) {
				return "", false
			}
		}
		rest := targetSegs[len(baseSegs):]
		if len(rest) == 0 {
			return ".", true
		}
		return filepath.Join(rest...), true
	}
	return "", false
}
