package shellpolicy

import (
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

func isNonFileURL(s string) bool {
	idx := strings.Index(s, "://")
	if idx <= 0 {
		return false
	}
	scheme := strings.ToLower(s[:idx])
	if scheme == "file" {
		return false
	}
	for i := 0; i < len(scheme); i++ {
		c := scheme[i]
		if i == 0 && !(c >= 'a' && c <= 'z') {
			return false
		}
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

func extractRelativeHoxiWorkspacesTail(slashTarget string) (string, bool) {
	lower := strings.ToLower(slashTarget)
	if lower == ".hoxi/workspaces" || strings.HasPrefix(lower, ".hoxi/workspaces/") {
		return slashTarget[len(".hoxi/"):], true
	}
	if idx := strings.Index(lower, "/.hoxi/workspaces/"); idx >= 0 {
		return slashTarget[idx+len("/.hoxi/"):], true
	}
	if strings.HasSuffix(lower, "/.hoxi/workspaces") {
		return slashTarget[len(slashTarget)-len("workspaces"):], true
	}
	return "", false
}

func workWorkspaceRootAndScope(worktree string) (root, scope string, ok bool) {
	wt := strings.TrimSpace(worktree)
	if wt == "" {
		return "", "", false
	}
	root, ok = expandWorkWorkspacePathForVerify(wt)
	if !ok {
		return "", "", false
	}
	root = filepath.Clean(root)
	lowerRoot := strings.TrimRight(strings.ToLower(filepath.ToSlash(root)), "/")
	if strings.HasSuffix(lowerRoot, "/workspaces") {
		if rest, matched := matchGlobalHoxiHomePrefix(lowerRoot + "/"); matched && strings.HasPrefix(rest, "workspaces/") {
			return root, "workspaces", true
		}
		return "", "", false
	}
	if !strings.Contains(lowerRoot, "/workspaces/") {
		return "", "", false
	}
	scope, ok = matchGlobalHoxiHomePrefix(lowerRoot)
	if !ok || !strings.HasPrefix(scope, "workspaces/") {
		return "", "", false
	}
	return root, strings.TrimRight(scope, "/"), true
}

func isAppOnlyWorkWorkspace(worktree string) bool {
	_, scope, ok := workWorkspaceRootAndScope(worktree)
	return ok && strings.Count(scope, "/") == 2
}

func outsideAppOnlyWorkWorkspace(root, expanded string, explicitSubdir bool) bool {
	if !pathWithin(root, expanded) {
		return true
	}
	cleanExp := filepath.Clean(expanded)
	rel, err := filepath.Rel(root, cleanExp)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.Dir(rel) != "." {
		return true
	}
	if explicitSubdir && rel != "." {
		return true
	}
	realRoot, okRoot := resolvePathWithSymlinks(root, 0)
	realTarget, okTarget := resolvePathWithSymlinks(expanded, 0)
	if !okRoot || !okTarget || !pathWithin(realRoot, realTarget) {
		return true
	}
	realRel, err := filepath.Rel(realRoot, realTarget)
	if err != nil || realRel == ".." || strings.HasPrefix(realRel, ".."+string(filepath.Separator)) || filepath.Dir(realRel) != "." {
		return true
	}
	return explicitSubdir && realRel != "."
}

func outsideResolvedWorkWorkspaceTarget(worktree, target string, explicitSubdir bool) bool {
	root, scope, wtOK := workWorkspaceRootAndScope(worktree)
	if !wtOK || strings.Count(scope, "/") < 2 {
		return true
	}
	if hasDotDotSegment(target) {
		return true
	}
	expanded, ok := expandWorkWorkspacePathForVerify(target)
	if !ok || !pathWithin(root, expanded) {
		return true
	}
	if strings.Count(scope, "/") == 2 {
		return outsideAppOnlyWorkWorkspace(root, expanded, explicitSubdir)
	}
	return false
}

// OutsideWorkWorkspace is an extra restriction on the Work workspace
// exception. Only the host's session directory can establish ownership.
func OutsideWorkWorkspace(worktree, target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	if strings.HasPrefix(strings.ToLower(target), "file://") {
		target = strings.TrimPrefix(target[len("file://"):], "localhost")
		if target == "" {
			return false
		}
	}
	slashTarget := filepath.ToSlash(target)
	lowerTarget := strings.ToLower(slashTarget)
	explicitSubdir := strings.HasSuffix(slashTarget, "/")
	isHomePrefixed := strings.HasPrefix(lowerTarget, "~/") || strings.HasPrefix(lowerTarget, "$home/") || strings.HasPrefix(lowerTarget, "${home}/")

	if !isAbsOrRootedPath(target) && !isHomePrefixed {
		if isNonFileURL(slashTarget) {
			return false
		}
		// Bypass 2: relative .hoxi/workspaces/... (e.g. `cd && cat .hoxi/workspaces/...`).
		if tail, ok := extractRelativeHoxiWorkspacesTail(slashTarget); ok {
			if hasDotDotSegment(slashTarget) {
				return true
			}
			checked := false
			if home := strings.TrimSpace(hoxipaths.Home()); home != "" && isAbsOrRootedPath(home) {
				checked = true
				if outsideResolvedWorkWorkspaceTarget(worktree, filepath.Join(home, filepath.FromSlash(tail)), explicitSubdir) {
					return true
				}
			}
			if outsideResolvedWorkWorkspaceTarget(worktree, "~/.hoxi/"+tail, explicitSubdir) {
				return true
			}
			return !checked
		}

		// Relative path while executing inside a Work workspace.
		root, scope, wtOK := workWorkspaceRootAndScope(worktree)
		if !wtOK {
			// If worktree mentions /workspaces/ lexically but failed verification, fail closed on traversal.
			lowerWT := strings.ToLower(filepath.ToSlash(strings.TrimSpace(worktree)))
			return (strings.Contains(lowerWT, "/workspaces/") || strings.HasSuffix(lowerWT, "/workspaces")) && hasDotDotSegment(slashTarget)
		}
		if hasDotDotSegment(slashTarget) {
			return true
		}
		if strings.Count(scope, "/") < 2 {
			return strings.Contains(slashTarget, "/") || explicitSubdir
		}
		joined := filepath.Join(root, filepath.FromSlash(slashTarget))
		if strings.Count(scope, "/") == 2 {
			return outsideAppOnlyWorkWorkspace(root, joined, explicitSubdir)
		}
		return !pathWithin(root, joined)
	}

	matchInput := strings.TrimRight(lowerTarget, "/")
	if strings.HasSuffix(matchInput, "/workspaces") {
		matchInput += "/"
	} else if !strings.Contains(matchInput, "/workspaces/") {
		return false
	}
	rest, matched := matchGlobalHoxiHomePrefix(matchInput)
	if !matched || !strings.HasPrefix(rest, "workspaces/") {
		return false
	}
	return outsideResolvedWorkWorkspaceTarget(worktree, target, explicitSubdir)
}

func unescapedShellWords(s string) []string {
	var words []string
	var cur strings.Builder
	inWord := false
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote == '\'' {
			if c == '\'' {
				if i+3 < len(s) && s[i+1:i+4] == `\''` {
					cur.WriteByte('\'')
					i += 3
					continue
				}
				quote = 0
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		if quote == '"' {
			if c == '\\' && i+1 < len(s) {
				next := s[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' || next == '\n' {
					if next != '\n' {
						cur.WriteByte(next)
					}
					i++
					continue
				}
			}
			if c == '"' {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		if c == '$' && i+1 < len(s) && s[i+1] == '\'' {
			quote = '\''
			inWord = true
			i++
			continue
		}
		if c == '\\' && i+1 < len(s) {
			next := s[i+1]
			if next != '\n' {
				cur.WriteByte(next)
				inWord = true
			}
			i++
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			inWord = true
		case ' ', '\t', '\r', '\n':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words
}

func expandSimpleWorkBraceToken(tok string) []string {
	if !strings.Contains(tok, "{") || strings.Contains(tok, "$") {
		return []string{tok}
	}
	open := strings.IndexByte(tok, '{')
	closeIdx := strings.IndexByte(tok[open+1:], '}')
	if open < 0 || closeIdx < 0 {
		return []string{tok}
	}
	closeIdx += open + 1
	inner := tok[open+1 : closeIdx]
	if strings.Contains(inner, "{") || !strings.Contains(inner, ",") {
		return []string{tok}
	}
	alts := strings.Split(inner, ",")
	if len(alts) > 16 {
		return []string{tok}
	}
	prefix, suffix := tok[:open], tok[closeIdx+1:]
	out := make([]string, 0, len(alts)+1)
	out = append(out, tok)
	for _, alt := range alts {
		out = append(out, prefix+alt+suffix)
	}
	return out
}

func checkWorkWorkspaceToken(raw string, outside func(string) bool, appOnly bool) bool {
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return strings.ContainsRune("=;|&()<>", r) }) {
		if part == "" {
			continue
		}
		deob := deobfuscator.Replace(part)
		candidates := expandSimpleWorkBraceToken(part)
		if deob != part {
			candidates = append(candidates, expandSimpleWorkBraceToken(deob)...)
		}
		for _, cand := range candidates {
			if cand == "" {
				continue
			}
			if !appOnly {
				lower := strings.ToLower(cand)
				if !strings.Contains(lower, "workspaces") && !strings.Contains(cand, "..") {
					continue
				}
			} else if strings.HasPrefix(cand, "-") && !strings.Contains(cand, "/") && !strings.Contains(cand, `\`) && !strings.Contains(cand, "..") {
				continue
			}
			if outside(cand) {
				return true
			}
		}
	}
	return false
}

func crossesWorkWorkspaceCommandDepth(cmd, worktree string, outside func(string) bool, isBash bool, depth int) bool {
	if depth > 3 || strings.TrimSpace(cmd) == "" {
		return false
	}
	appOnly := isBash && isAppOnlyWorkWorkspace(worktree)
	forms := destructiveScanForms(cmd)
	for _, form := range forms {
		for _, words := range [][]string{unescapedShellWords(form), shellWords(form)} {
			for _, word := range words {
				if checkWorkWorkspaceToken(word, outside, appOnly) {
					return true
				}
			}
		}
		if !isBash {
			continue
		}
		for _, seg := range splitCommandChain(form) {
			words := stripShellKeywords(unescapedShellWords(seg))
			for len(words) > 0 && envVarAssignmentWordRe.MatchString(words[0]) {
				words = words[1:]
			}
			if len(words) == 0 {
				continue
			}
			if unwrapped, _, ok := unwrapCommandPrefixes(words); ok && len(unwrapped) > 0 {
				words = unwrapped
			}
			base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(words[0])))
			switch base {
			case "cd", "pushd":
				if appOnly {
					for i := 1; i < len(words); i++ {
						a := words[i]
						if a == "--" {
							if i+1 < len(words) {
								t := strings.TrimRight(words[i+1], "/") + "/"
								if outside(t) {
									return true
								}
							}
							break
						}
						if strings.HasPrefix(a, "-") {
							continue
						}
						t := strings.TrimRight(a, "/") + "/"
						if outside(t) {
							return true
						}
						break
					}
				}
			case "sh", "bash", "zsh", "dash":
				if inner := extractShellCScriptArg(words[1:]); inner != "" {
					if crossesWorkWorkspaceCommandDepth(inner, worktree, outside, true, depth+1) {
						return true
					}
				}
			case "eval":
				if len(words) > 1 {
					if crossesWorkWorkspaceCommandDepth(strings.Join(words[1:], " "), worktree, outside, true, depth+1) {
						return true
					}
				}
			}
		}
	}
	return false
}

func CrossesWorkWorkspace(item map[string]interface{}, worktree string) bool {
	outside := func(p string) bool { return OutsideWorkWorkspace(worktree, p) }
	if hasAmbiguousPermissionPathInput(item, outside) {
		return true
	}
	req := parsePermissionRequest(item)
	perm := req.permission
	if editPermissions[perm] || perm == "glob" || perm == "list" {
		for _, p := range append(stringList(item["patterns"]), stringList(item["pattern"])...) {
			if outside(p) {
				return true
			}
		}
	}
	isBash := permissionCategory(item) == permissionCategoryBash || req.hasCommandField
	for _, cmd := range commandCandidates(item) {
		if crossesWorkWorkspaceCommandDepth(cmd, worktree, outside, isBash, 0) {
			return true
		}
	}
	return false
}

// crossesAnyWorkWorkspace enforces CrossesWorkWorkspace against both the
// authoritative host session worktree and (if different) the request's own
// metadata worktree/cwd. OR-ing them can never relax the authoritative check.
func crossesAnyWorkWorkspace(item map[string]interface{}, worktree string) bool {
	if CrossesWorkWorkspace(item, worktree) {
		return true
	}
	req := parsePermissionRequest(item)
	if metaRoot := firstString(req.worktree, req.meta["cwd"]); metaRoot != "" && metaRoot != worktree {
		return CrossesWorkWorkspace(item, metaRoot)
	}
	return false
}
