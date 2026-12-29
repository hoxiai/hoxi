package shellpolicy

import (
	"path/filepath"
	"strings"
)

// OutsideWorkWorkspace is an extra restriction on the Work workspace
// exception. Only the host's session directory can establish ownership.
func OutsideWorkWorkspace(worktree, target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	if !strings.Contains(strings.ToLower(filepath.ToSlash(target)), "/workspaces/") {
		if !strings.Contains(target, "..") || !strings.Contains(filepath.ToSlash(worktree), "/workspaces/") || isAbsOrRootedPath(target) {
			return false
		}
		target = filepath.Join(worktree, target)
	}
	rest, matched := matchGlobalHoxiHomePrefix(strings.ToLower(filepath.ToSlash(target)))
	if !matched || !strings.HasPrefix(rest, "workspaces/") {
		return false
	}
	root, ok := expandWorkWorkspacePathForVerify(worktree)
	if !ok {
		return true
	}
	scope, ok := matchGlobalHoxiHomePrefix(strings.ToLower(filepath.ToSlash(filepath.Clean(root))))
	if !ok || !strings.HasPrefix(scope, "workspaces/") || strings.Count(scope, "/") < 2 {
		return true
	}
	expanded, ok := expandWorkWorkspacePathForVerify(target)
	if !ok || !pathWithin(root, expanded) {
		return true
	}
	// An app-only workspace can have ordinary files at its root. Its
	// subdirectories may be stores, so ownership below them needs approval.
	if strings.Count(scope, "/") == 2 {
		rel, err := filepath.Rel(root, expanded)
		return err != nil || filepath.Dir(rel) != "."
	}
	return false
}

func CrossesWorkWorkspace(item map[string]interface{}, worktree string) bool {
	outside := func(p string) bool { return OutsideWorkWorkspace(worktree, p) }
	if hasAmbiguousPermissionPathInput(item, outside) {
		return true
	}
	for _, cmd := range commandCandidates(item) {
		if !strings.Contains(strings.ToLower(cmd), "workspaces") && !strings.Contains(cmd, "..") {
			continue
		}
		for _, word := range shellWords(cmd) {
			for _, part := range strings.FieldsFunc(word, func(r rune) bool { return strings.ContainsRune("=;|&()<>", r) }) {
				if outside(part) {
					return true
				}
			}
		}
	}
	return false
}
