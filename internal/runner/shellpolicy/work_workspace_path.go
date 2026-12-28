package shellpolicy

import (
	"path/filepath"
	"strings"
)

// isValidWorkWorkspaceIdent reports whether seg is a non-empty safe identifier
// segment for <scope> or <appId> under ~/.hoxi/workspaces/<scope>/<appId>/<storeId>.
func isValidWorkWorkspaceIdent(seg string) bool {
	if seg == "" || len(seg) > 64 {
		return false
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// isValidWorkWorkspaceStoreSeg reports whether seg matches a safe storeId
// directory segment created by workapps.SanitizeStoreWorkspaceSegment: either
// a lowercase safe key without ".." or a "~<even-hex>" encoded segment.
func isValidWorkWorkspaceStoreSeg(seg string) bool {
	if seg == "" || seg == "." || seg == ".." || len(seg) > 257 || strings.Contains(seg, "..") {
		return false
	}
	if strings.HasPrefix(seg, "~") {
		hexPart := seg[1:]
		if len(hexPart) < 2 || len(hexPart)%2 != 0 {
			return false
		}
		for i := 0; i < len(hexPart); i++ {
			c := hexPart[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

// matchGlobalHoxiHomePrefix returns the remainder after a recognized global
// Hoxi home prefix (configured HOXI_HOME, ~/.hoxi, $HOME/.hoxi,
// /Users/<user>/.hoxi, /home/<user>/.hoxi, <drive>:/Users/<user>/.hoxi).
// Root-owned homes (/root/.hoxi, /var/root/.hoxi) and arbitrary /.hoxi paths
// are intentionally excluded.
func matchGlobalHoxiHomePrefix(slash string) (rest string, ok bool) {
	if slash == "" {
		return "", false
	}
	for _, root := range hoxiHomeSlashCandidates() {
		rootDir := root + "/"
		blocked := false
		for _, sp := range sensitiveExternalPrefixes {
			if strings.HasPrefix(rootDir, sp) {
				blocked = true
				break
			}
		}
		if blocked {
			continue
		}
		if strings.HasPrefix(slash, root+"/") {
			return slash[len(root)+1:], true
		}
	}
	for _, prefix := range []string{"~/.hoxi/", "$home/.hoxi/", "${home}/.hoxi/"} {
		if strings.HasPrefix(slash, prefix) {
			return slash[len(prefix):], true
		}
	}
	parts := strings.Split(strings.TrimLeft(slash, "/"), "/")
	isSafeUserSeg := func(u string) bool {
		return u != "" && u != "." && u != ".." && !strings.ContainsAny(u, "*?[]{}$`\\")
	}
	if strings.HasPrefix(slash, "/") {
		if len(parts) >= 4 && (parts[0] == "users" || parts[0] == "home") && isSafeUserSeg(parts[1]) && parts[2] == ".hoxi" {
			return strings.Join(parts[3:], "/"), true
		}
		if len(parts) >= 5 && parts[0] == "private" && (parts[1] == "users" || parts[1] == "home") && isSafeUserSeg(parts[2]) && parts[3] == ".hoxi" {
			return strings.Join(parts[4:], "/"), true
		}
	} else if len(parts) >= 5 && len(parts[0]) == 2 && parts[0][1] == ':' && parts[1] == "users" && isSafeUserSeg(parts[2]) && parts[3] == ".hoxi" {
		return strings.Join(parts[4:], "/"), true
	}
	return "", false
}

// splitWorkAppWorkspacePathLexical checks whether rawPath strictly targets a
// Work App isolated store workspace `~/.hoxi/workspaces/<scope>/<appId>/<storeId>`
// (or a descendant within it) with zero upward traversal above `<storeId>`.
// Returns wsKey = "<scope>/<appId>/<storeId>" and the normalized relative path
// inside that store workspace ("" when targeting the workspace root itself).
func splitWorkAppWorkspacePathLexical(rawPath string) (wsKey, rel string, ok bool) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", "", false
	}
	slash := strings.TrimRight(strings.ToLower(filepath.ToSlash(trimmed)), "/")
	rest, matched := matchGlobalHoxiHomePrefix(slash)
	if !matched {
		return "", "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 4 || parts[0] != "workspaces" {
		return "", "", false
	}
	scopeSeg, appSeg, storeSeg := parts[1], parts[2], parts[3]
	if !isValidWorkWorkspaceIdent(scopeSeg) || !isValidWorkWorkspaceIdent(appSeg) || !isValidWorkWorkspaceStoreSeg(storeSeg) {
		return "", "", false
	}
	stack := make([]string, 0, len(parts)-4)
	for _, seg := range parts[4:] {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			if len(stack) == 0 {
				return "", "", false
			}
			prev := stack[len(stack)-1]
			if prev == "_dirname_" || prev == "_hoxi_dirname_" || strings.ContainsAny(prev, "*?[]{}$`") {
				return "", "", false
			}
			stack = stack[:len(stack)-1]
			continue
		}
		stack = append(stack, seg)
	}
	return scopeSeg + "/" + appSeg + "/" + storeSeg, strings.Join(stack, "/"), true
}

// isVerifiedWorkAppWorkspacePath reports whether rawPath targets a valid Work
// App store workspace both lexically and (for absolute paths) after symlink
// resolution, guaranteeing that symlinks cannot escape into global ~/.hoxi
// state, another store workspace, or outside the workspace.
func isVerifiedWorkAppWorkspacePath(rawPath string) bool {
	trimmed := strings.TrimSpace(rawPath)
	lexKey, _, ok := splitWorkAppWorkspacePathLexical(trimmed)
	if !ok {
		return false
	}
	if filepath.IsAbs(trimmed) {
		real, okReal := resolvePathWithSymlinks(trimmed, 0)
		if !okReal || real == "" {
			return false
		}
		realKey, _, realOK := splitWorkAppWorkspacePathLexical(real)
		if !realOK || realKey != lexKey {
			return false
		}
	}
	return true
}

func stripWorkAppWorkspacePrefix(slash string) (string, bool) {
	_, rel, ok := splitWorkAppWorkspacePathLexical(slash)
	if !ok {
		return slash, false
	}
	return rel, true
}
