package shellpolicy

import (
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

var (
	// hoxiReservedSubdirs are subdirectories under .hoxi/ that either control
	// agent execution/behavior (skills, commands, agents, hooks), hold isolated
	// worktrees, or belong to global ~/.hoxi runtime/credential stores.
	hoxiReservedSubdirs = map[string]bool{
		"skills":                   true,
		"commands":                 true,
		"agents":                   true,
		"hooks":                    true,
		"worktrees":                true,
		"sessions":                 true,
		"apple-signing":            true,
		"browser-profile":          true,
		"browser-profile-sessions": true,
		"browser-profile-stores":   true,
		"engine-data":              true,
		"engine-state":             true,
		"sandbox":                  true,
		"bin":                      true,
		"orchestration":            true,
		"workspaces":               true,
		"work":                     true,
		"code-index":               true,
	}

	// hoxiExtraStateFiles supplements hoxipaths.ProtectedStateFiles with
	// additional config, hook, database, and state filenames that must stay
	// protected/secret under any .hoxi/ directory (even relative or temp roots).
	hoxiExtraStateFiles = []string{
		"approval-deferred.json",
		"privacy.json",
		"config.json",
		"settings.json",
		"hooks.json",
		"hoxi.json",
		"opencode.json",
		"model-pricing-cache.json",
		"provider-breakers.json",
		"provider-telemetry.json",
		"hoxi.db",
		"runner.db",
		"opencode.db",
	}

	hoxiExtraKeyExts = []string{".p8", ".jks", ".keystore", ".kdbx", ".ppk", ".asc", ".gpg"}
)

func isHoxiProtectedStateFilename(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	if hoxipaths.IsProtectedStateFile(lower) {
		return true
	}
	for _, f := range hoxipaths.ProtectedStateFiles() {
		if strings.HasPrefix(lower, f+".") {
			return true
		}
	}
	for _, f := range hoxiExtraStateFiles {
		if lower == f || strings.HasPrefix(lower, f+".") || strings.HasPrefix(lower, f+"-") {
			return true
		}
	}
	return false
}

func hasExtraKeyExt(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, ext := range hoxiExtraKeyExts {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

func hoxiHomeSlashCandidates() []string {
	home := strings.TrimSpace(hoxipaths.Home())
	if home == "" || !isAbsOrRootedPath(home) {
		return nil
	}
	out := []string{strings.TrimRight(strings.ToLower(filepath.ToSlash(filepath.Clean(home))), "/")}
	if real, ok := resolvePathWithSymlinks(home, 0); ok && real != "" {
		rs := strings.TrimRight(strings.ToLower(filepath.ToSlash(filepath.Clean(real))), "/")
		if rs != "" && rs != out[0] {
			out = append(out, rs)
		}
	}
	return out
}

func hoxiHomeParentBase() string {
	home := strings.TrimSpace(hoxipaths.Home())
	if home == "" || !isAbsOrRootedPath(home) {
		return ""
	}
	parent := filepath.Dir(filepath.Clean(home))
	base := strings.ToLower(strings.TrimSpace(filepath.Base(parent)))
	if base == "" || base == "." || base == "/" || base == `\` {
		return ""
	}
	return base
}

func pathMatchesRootSlash(slash, root string) bool {
	if root == "" {
		return false
	}
	return slash == root || strings.HasPrefix(slash, root+"/")
}

// isGlobalHoxiHomePath reports whether rawPath targets the user's global
// ~/.hoxi (or $HOXI_HOME) state directory, either via the configured runtime
// Hoxi home or lexically via a home-directory prefix (~/.hoxi, $HOME/.hoxi,
// /Users/<user>/.hoxi, /home/<user>/.hoxi, /root/.hoxi, C:/Users/<user>/.hoxi).
func isGlobalHoxiHomePath(rawPath string) bool {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return false
	}
	slash := strings.TrimRight(strings.ToLower(filepath.ToSlash(trimmed)), "/")
	if slash == "" {
		return false
	}
	// Lexical home-directory checks (before Clean so ~ / $HOME stay intact).
	for _, prefix := range []string{"~/.hoxi", "$home/.hoxi", "${home}/.hoxi", "/.hoxi"} {
		if pathMatchesRootSlash(slash, prefix) {
			return true
		}
	}
	// Check against configured HOXI_HOME / ~/.hoxi (both lexical and real).
	roots := hoxiHomeSlashCandidates()
	if len(roots) > 0 {
		cleaned := strings.TrimRight(strings.ToLower(filepath.ToSlash(filepath.Clean(trimmed))), "/")
		for _, root := range roots {
			if pathMatchesRootSlash(slash, root) || pathMatchesRootSlash(cleaned, root) {
				return true
			}
		}
		if filepath.IsAbs(trimmed) {
			if real, ok := resolvePathWithSymlinks(trimmed, 0); ok && real != "" {
				rs := strings.TrimRight(strings.ToLower(filepath.ToSlash(filepath.Clean(real))), "/")
				for _, root := range roots {
					if pathMatchesRootSlash(rs, root) {
						return true
					}
				}
			}
		}
	}
	// Lexical /Users/<user>/.hoxi, /home/<user>/.hoxi, /root/.hoxi, C:/Users/<user>/.hoxi.
	cleanedSlash := strings.TrimRight(strings.ToLower(filepath.ToSlash(filepath.Clean(trimmed))), "/")
	for _, cand := range []string{slash, cleanedSlash} {
		if isLexicalUserHomeHoxi(cand) {
			return true
		}
	}
	return false
}

func isLexicalUserHomeHoxi(slash string) bool {
	if strings.HasPrefix(slash, "/private/var/root/.hoxi") && (len(slash) == len("/private/var/root/.hoxi") || slash[len("/private/var/root/.hoxi")] == '/') {
		return true
	}
	if strings.HasPrefix(slash, "/var/root/.hoxi") && (len(slash) == len("/var/root/.hoxi") || slash[len("/var/root/.hoxi")] == '/') {
		return true
	}
	if strings.HasPrefix(slash, "/root/.hoxi") && (len(slash) == len("/root/.hoxi") || slash[len("/root/.hoxi")] == '/') {
		return true
	}
	parts := strings.Split(strings.TrimLeft(slash, "/"), "/")
	if strings.HasPrefix(slash, "/") {
		// /users/<single>/.hoxi or /home/<single>/.hoxi
		if len(parts) >= 3 && (parts[0] == "users" || parts[0] == "home") && parts[1] != "" && parts[1] != ".." && parts[2] == ".hoxi" {
			return true
		}
		// /private/users/<single>/.hoxi
		if len(parts) >= 4 && parts[0] == "private" && (parts[1] == "users" || parts[1] == "home") && parts[2] != "" && parts[2] != ".." && parts[3] == ".hoxi" {
			return true
		}
	} else if len(parts) >= 3 && len(parts[0]) == 2 && parts[0][1] == ':' && parts[1] == "users" && parts[2] != "" && parts[2] != ".." {
		// c:/users/<single>/.hoxi
		if len(parts) >= 4 && parts[3] == ".hoxi" {
			return true
		}
	}
	return false
}

// isProjectHoxiScratchPath reports whether rawPath points to an ordinary
// project-local runtime/scratch artifact inside <project>/.hoxi/ (for example
// .hoxi/homepage-preview.png, .hoxi/alerts-smoke/smoke.mjs,
// ../vpsqc/.hoxi/vue-tsc.log, or $PWD/.hoxi/automation-pg.XXXXXX).
//
// Global ~/.hoxi paths, bare .hoxi directories, wildcards, traversals after
// .hoxi or immediately before .hoxi, execution-controlling/internal subdirs
// (skills, commands, agents, hooks, worktrees, sessions, ...), Hoxi state/db
// filenames, and any nested secret/protected paths always return false.
func isProjectHoxiScratchPath(rawPath string) bool {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n") {
		return false
	}
	if isGlobalHoxiHomePath(trimmed) {
		return false
	}
	rawSlash := strings.ToLower(filepath.ToSlash(trimmed))
	slash := stripWorktreePrefix(rawSlash)
	if slash != rawSlash {
		if slash == ".." || strings.HasPrefix(slash, "../") {
			return false
		}
		wtParent := rawSlash[:len(rawSlash)-len(slash)]
		if idx := strings.LastIndex(wtParent, "/.hoxi/worktrees/"); idx >= 0 {
			wtParent = wtParent[:idx]
		} else if strings.HasPrefix(wtParent, ".hoxi/worktrees/") {
			wtParent = ""
		}
		if wtParent != "" {
			wtParentSlash := "/" + strings.TrimLeft(wtParent, "/") + "/"
			for _, sp := range sensitiveExternalPrefixes {
				if strings.HasPrefix(wtParentSlash, sp) {
					return false
				}
			}
			for _, frag := range sensitiveExternalFragments {
				if strings.Contains(wtParentSlash, frag) {
					return false
				}
			}
			for _, seg := range strings.Split(strings.Trim(wtParent, "/"), "/") {
				if protectedWorktreeDirs[seg] {
					return false
				}
			}
		}
	}
	slash = strings.TrimRight(slash, "/")
	if slash == "" {
		return false
	}
	isAbs := strings.HasPrefix(slash, "/")
	parts := strings.Split(strings.TrimLeft(slash, "/"), "/")
	hoxiIdx := -1
	for i, p := range parts {
		if p == ".hoxi" {
			if hoxiIdx >= 0 {
				return false // nested .hoxi/.hoxi
			}
			hoxiIdx = i
		}
	}
	if hoxiIdx < 0 {
		return false
	}
	prefix := parts[:hoxiIdx]
	suffix := parts[hoxiIdx+1:]
	if len(suffix) == 0 {
		return false // bare .hoxi
	}
	// Validate prefix before .hoxi.
	if isAbs && len(prefix) == 0 {
		return false // /.hoxi/...
	}
	hasParentTraversal := false
	for i, seg := range prefix {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			hasParentTraversal = true
			continue
		}
		if i == 0 && (seg == "$pwd" || seg == "${pwd}") {
			continue
		}
		if seg == "~" || strings.HasPrefix(seg, "~") || strings.ContainsAny(seg, "*?[]{}`$") {
			return false
		}
		if protectedWorktreeDirs[seg] {
			return false
		}
	}
	if hasParentTraversal {
		if len(prefix) == 0 {
			return false
		}
		last := prefix[len(prefix)-1]
		if last == "" || last == "." || last == ".." || strings.Contains(last, "$") {
			return false
		}
		if homeBase := hoxiHomeParentBase(); homeBase != "" && last == homeBase {
			return false
		}
	}
	prefixSlash := "/" + strings.Join(prefix, "/") + "/"
	if isAbs {
		for _, sp := range sensitiveExternalPrefixes {
			if strings.HasPrefix(prefixSlash, sp) {
				return false
			}
		}
	}
	if sensitiveWindowsSystemPathRe.MatchString(strings.Join(prefix, "/")+"/") ||
		strings.Contains(prefixSlash, sensitiveWindowsStartupFragment) {
		return false
	}
	for _, frag := range sensitiveExternalFragments {
		if frag != "/.hoxi/" && strings.Contains(prefixSlash, frag) {
			return false
		}
	}
	// Validate suffix after .hoxi/.
	first := suffix[0]
	if hoxiReservedSubdirs[first] || isHoxiProtectedStateFilename(first) {
		return false
	}
	for _, seg := range suffix {
		if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, "*?[]{}$`") {
			return false
		}
		if protectedWorktreeDirs[seg] || seg == "hooks" || seg == "hooks.json" || seg == "hoxi.json" {
			return false
		}
		if sensitiveExternalBasenames[seg] || sensitiveEnvBasenameRe.MatchString(seg) ||
			sensitiveKeyBasenameRe.MatchString(seg) || hasExtraKeyExt(seg) {
			return false
		}
	}
	suffixSlash := "/" + strings.Join(suffix, "/") + "/"
	if strings.Contains(suffixSlash, "/.vscode/settings.json/") ||
		strings.Contains(suffixSlash, "/.gemini/settings.json/") ||
		strings.Contains(suffixSlash, "/.gemini/config/hooks.json/") {
		return false
	}
	for _, frag := range sensitiveExternalFragments {
		if strings.Contains(suffixSlash, frag) {
			return false
		}
	}
	return true
}
