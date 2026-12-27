package runner

import (
	"path/filepath"
	"strings"
)

type resolvedReadToolScope struct {
	rawTarget     string
	target        string
	matchedRoot   string
	inReadRoot    bool
	riskySelector bool
	allPathsSafe  bool
}

// SessionReadRoots returns the effective read-authorized workspace roots
// (primary worktree plus configured additional workspace folders) for sessionID.
func (s *Service) SessionReadRoots(sessionID string) []string {
	if s == nil || s.store == nil {
		return nil
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil
	}
	rec, ok := s.store.Meta(sid)
	if !ok {
		return nil
	}
	readRoots, _ := s.sessionWorkspaceRoots(rec)
	if len(readRoots) == 0 {
		return nil
	}
	out := make([]string, len(readRoots))
	copy(out, readRoots)
	return out
}

func hasSessionRoot(roots []string, target string) bool {
	_, ok := matchSessionRoot(roots, target)
	return ok
}

func allHookToolPathsInRoots(baseDir string, roots []string, tool string, args map[string]interface{}) bool {
	for _, raw := range allHookToolPathsForTool(tool, args) {
		resolved := resolveCanonicalReadPath(baseDir, raw)
		if resolved == "" || !hasSessionRoot(roots, resolved) {
			return false
		}
	}
	return true
}

// resolveCanonicalReadPath resolves a raw path argument against baseDir and
// follows symlinks even when trailing subdirectories do not yet exist (e.g.
// `link_ssh/future` -> `.../.ssh/future`).
func resolveCanonicalReadPath(baseDir, rawPath string) string {
	resolved := resolveHookToolPath(baseDir, map[string]interface{}{"path": rawPath})
	if resolved == "" {
		return ""
	}
	realPath, ok := resolvePathWithSymlinks(resolved, 0)
	if !ok || realPath == "" {
		return ""
	}
	return realPath
}

func isResolvedReadPathSafeInRoots(readRoots []string, rawPath, resolved string) (string, bool) {
	if resolved == "" {
		return "", false
	}
	if isSensitiveExternalReadPath(resolved) || isSensitiveExternalReadPath(rawPath) ||
		isSecretFilePath(resolved) || isSecretFilePath(rawPath) {
		return "", false
	}
	return matchSessionRoot(readRoots, resolved)
}

// allReadPathsSafeInRoots verifies every path key in args (matched
// case-insensitively) resolves inside readRoots and is neither sensitive nor
// secret. If requireAtLeastOne is true, at least one path must be present.
func allReadPathsSafeInRoots(baseDir string, readRoots []string, args map[string]interface{}, requireAtLeastOne bool) bool {
	rawPaths := allHookToolPaths(args)
	if len(rawPaths) == 0 {
		return !requireAtLeastOne
	}
	for _, raw := range rawPaths {
		resolved := resolveCanonicalReadPath(baseDir, raw)
		if _, ok := isResolvedReadPathSafeInRoots(readRoots, raw, resolved); !ok {
			return false
		}
	}
	return true
}

// resolveReadToolScope resolves the effective filesystem target and search
// selector risk for a read-only tool call against the session's workspace
// readRoots (primary worktree plus configured additional workspace folders).
//
// All path keys in args (matched case-insensitively) must pass validation so
// mixed-case or secondary path keys cannot shadow an out-of-workspace/secret
// target. When a `glob` call supplies no path keys and carries a leading static
// cross-root directory prefix inside `pattern` (e.g.
// `../sibling/modules/**/*_test.go` or `/abs/sibling/modules/**/*_test.go`),
// the static prefix (and literal suffix, if wildcard-free) is resolved with
// symlink evaluation against readRoots and the remaining suffix plus all other
// selector keys are re-checked with hasRiskySearchSelector.
func isRecursiveReadSearchTool(lowerTool string) bool {
	switch lowerTool {
	case "grep", "glob", "grep_search", "search_file_content", "find_by_name", "ripgrep", "rg", "find":
		return true
	default:
		return false
	}
}

func resolveReadToolScope(baseDir string, readRoots []string, lowerTool string, args map[string]interface{}) resolvedReadToolScope {
	rawPaths := allHookToolPaths(args)
	riskySelector := hasRiskySearchSelector(lowerTool, args)
	recursiveSearch := isRecursiveReadSearchTool(lowerTool)

	if len(rawPaths) > 0 {
		rawTarget := rawHookToolPath(args)
		if rawTarget == "" {
			rawTarget = rawPaths[0]
		}
		target := resolveCanonicalReadPath(baseDir, rawTarget)
		root, inReadRoot := matchSessionRoot(readRoots, target)
		allSafe := true
		for _, raw := range rawPaths {
			resolved := resolveCanonicalReadPath(baseDir, raw)
			if recursiveSearch && (isProjectHoxiBareDir(raw) || isProjectHoxiBareDir(resolved)) {
				allSafe = false
				break
			}
			if _, ok := isResolvedReadPathSafeInRoots(readRoots, raw, resolved); !ok {
				allSafe = false
				break
			}
		}
		return resolvedReadToolScope{
			rawTarget:     rawTarget,
			target:        target,
			matchedRoot:   root,
			inReadRoot:    inReadRoot && allSafe,
			riskySelector: riskySelector,
			allPathsSafe:  allSafe,
		}
	}

	if lowerTool == "glob" && riskySelector {
		if prefix, suffix, checkedArgs, ok := extractScopedGlobArgs(args); ok {
			resolvedPrefix := resolveCanonicalReadPath(baseDir, prefix)
			if !isProjectHoxiBareDir(prefix) && !isProjectHoxiBareDir(resolvedPrefix) && !hasRiskySearchSelector(lowerTool, checkedArgs) {
				if matchedRoot, okRoot := isResolvedReadPathSafeInRoots(readRoots, prefix, resolvedPrefix); okRoot {
					literalOK := true
					if !strings.ContainsAny(suffix, "*?[]{}") {
						full := resolveCanonicalReadPath(resolvedPrefix, filepath.FromSlash(suffix))
						_, literalOK = isResolvedReadPathSafeInRoots(readRoots, suffix, full)
					}
					if literalOK {
						return resolvedReadToolScope{
							rawTarget:     prefix,
							target:        resolvedPrefix,
							matchedRoot:   matchedRoot,
							inReadRoot:    true,
							riskySelector: false,
							allPathsSafe:  true,
						}
					}
				}
			}
		}
	}

	return resolvedReadToolScope{
		riskySelector: riskySelector,
		allPathsSafe:  true,
	}
}

func extractScopedGlobArgs(args map[string]interface{}) (prefix, suffix string, checkedArgs map[string]interface{}, ok bool) {
	if len(args) == 0 || len(allHookToolPaths(args)) > 0 {
		return "", "", nil, false
	}
	patKey := ""
	patVal := ""
	for k, raw := range args {
		if strings.ToLower(strings.TrimSpace(k)) != "pattern" {
			continue
		}
		if raw == nil {
			continue
		}
		if patKey != "" {
			return "", "", nil, false
		}
		s, isStr := raw.(string)
		if !isStr {
			return "", "", nil, false
		}
		patKey = k
		patVal = s
	}
	if patKey == "" {
		return "", "", nil, false
	}
	prefix, suffix, ok = splitGlobPatternPrefix(patVal)
	if !ok {
		return "", "", nil, false
	}
	checkedArgs = make(map[string]interface{}, len(args))
	for k, v := range args {
		checkedArgs[k] = v
	}
	checkedArgs[patKey] = suffix
	return prefix, suffix, checkedArgs, true
}

func isSafeReadScope(scope resolvedReadToolScope) bool {
	if scope.riskySelector || !scope.allPathsSafe {
		return false
	}
	if scope.rawTarget == "" && scope.target == "" {
		return true
	}
	return scope.target != "" &&
		scope.inReadRoot &&
		!isSensitiveExternalReadPath(scope.target) &&
		!isSensitiveExternalReadPath(scope.rawTarget) &&
		!isSecretFilePath(scope.target) &&
		!isSecretFilePath(scope.rawTarget)
}

func isSafeReadCwd(readRoots []string, cwd string) bool {
	trimmed := strings.TrimSpace(cwd)
	if trimmed == "" {
		return true
	}
	resolved := resolveCanonicalReadPath("", trimmed)
	if resolved == "" {
		return false
	}
	_, ok := isResolvedReadPathSafeInRoots(readRoots, trimmed, resolved)
	return ok
}

// hookEditAutoApproved reports whether a hook-gated structured file edit may
// auto-approve under the session's effective writable workspace roots
// (rec.WorktreePath, plus configured workspace roots in local mode or
// session-granted sibling roots in isolated mode). All path keys in args must
// stay within writeRoots and avoid protected/secret files so secondary path
// keys cannot smuggle an out-of-scope target.
func (s *Service) hookEditAutoApproved(
	cred hookCredential,
	rec SessionRecord,
	baseDir, tool string,
	args map[string]interface{},
	path, source string,
) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	_, writeRoots, grantedWriteRoots := s.sessionWorkspaceRootsWithGrants(rec)
	root, inWriteRoot := matchSessionRoot(writeRoots, path)
	if !inWriteRoot {
		return false
	}
	rawTarget := rawHookToolPath(args)
	if isProtectedWorktreePath(root, path) || isSecretFilePath(path) || isSecretFilePath(rawTarget) {
		return false
	}
	for _, raw := range allHookToolPathsForTool(tool, args) {
		resolved := resolveHookToolPath(baseDir, map[string]interface{}{"path": raw})
		if resolved == "" {
			return false
		}
		r, ok := matchSessionRoot(writeRoots, resolved)
		if !ok || isProtectedWorktreePath(r, resolved) || isSecretFilePath(resolved) || isSecretFilePath(raw) || !s.policyApprovesRootEdit(r, resolved) {
			return false
		}
	}
	if !s.policyApprovesRootEdit(root, path) {
		return false
	}
	if _, viaGrant := matchSessionRoot(grantedWriteRoots, path); viaGrant {
		s.recordRunnerApprovalAudit(cred, map[string]interface{}{
			"id":         runnerPermissionID + randomHex(12),
			"permission": "tool",
			"patterns":   []string{tool},
			"metadata": map[string]interface{}{
				"tool":     tool,
				"cwd":      root,
				"filepath": path,
				"source":   source,
			},
		}, "once", approvalReply{Reply: "once", Source: grantSourceSession})
	}
	return true
}
