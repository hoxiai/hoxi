package shellpolicy

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const backgroundControlPattern = `(?:\.hoxi/(?:browser-profile-background|computer-background-only|approval-project-grants\.json)|/api/hoxi/(?:computer/background-only|permission/project-grants))(?:$|[/\s;&|)'"*?.])`

var (
	// hoxiReservedSubdirs are subdirectories under .hoxi/ that either control
	// agent execution/behavior (skills, commands, agents, hooks, memory), hold
	// isolated worktrees, or belong to global ~/.hoxi runtime/credential stores.
	hoxiReservedSubdirs = map[string]bool{
		"skills":                     true,
		"commands":                   true,
		"agents":                     true,
		"hooks":                      true,
		"memory":                     true,
		"worktrees":                  true,
		"sessions":                   true,
		"apple-signing":              true,
		"browser-profile":            true,
		"browser-profile-sessions":   true,
		"browser-profile-stores":     true,
		"browser-profile-background": true,
		"engine-data":                true,
		"engine-state":               true,
		"sandbox":                    true,
		"bin":                        true,
		"orchestration":              true,
		"workspaces":                 true,
		"work":                       true,
		"code-index":                 true,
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
		"credentials.json",
		"credentials.key",
	}

	hoxiExtraKeyExts = []string{".p8", ".jks", ".keystore", ".kdbx", ".ppk", ".asc", ".gpg"}

	// projectClaudeSafeDocSubdirs lists non-credential documentation/config
	// subdirectories under a project's own .claude/ folder that may be read
	// (never written) without triggering secret-read prompts.
	projectClaudeSafeDocSubdirs = map[string]bool{
		"commands": true,
		"agents":   true,
		"rules":    true,
	}

	// projectClaudeSafeReadFiles lists non-credential IDE/doc files directly
	// under a project's own .claude/ folder (never global ~/.claude/).
	projectClaudeSafeReadFiles = map[string]bool{
		"launch.json": true,
		"claude.md":   true,
	}

	projectClaudeBlockedNames = map[string]bool{
		"settings.json":       true,
		"settings.local.json": true,
		"hooks.json":          true,
		"credentials.json":    true,
		".credentials.json":   true,
		"oauth_creds.json":    true,
	}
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
	if isVerifiedWorkAppWorkspacePath(trimmed) {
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

func isLexicalUserHomeDotDir(slash, dotDir string) bool {
	for _, rootPrefix := range []string{"/private/var/root/" + dotDir, "/var/root/" + dotDir, "/root/" + dotDir} {
		if pathMatchesRootSlash(slash, rootPrefix) {
			return true
		}
	}
	parts := strings.Split(strings.TrimLeft(slash, "/"), "/")
	if strings.HasPrefix(slash, "/") {
		if len(parts) >= 3 && (parts[0] == "users" || parts[0] == "home") && parts[1] != "" && parts[1] != ".." && parts[2] == dotDir {
			return true
		}
		if len(parts) >= 4 && parts[0] == "private" && (parts[1] == "users" || parts[1] == "home") && parts[2] != "" && parts[2] != ".." && parts[3] == dotDir {
			return true
		}
	} else if len(parts) >= 4 && len(parts[0]) == 2 && parts[0][1] == ':' && parts[1] == "users" && parts[2] != "" && parts[2] != ".." && parts[3] == dotDir {
		return true
	}
	return false
}

func isLexicalUserHomeHoxi(slash string) bool {
	return isLexicalUserHomeDotDir(slash, ".hoxi")
}

func claudeHomeSlashCandidates() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	home = strings.TrimSpace(home)
	if home == "" || !isAbsOrRootedPath(home) {
		return nil
	}
	claudeDir := filepath.Join(home, ".claude")
	out := []string{strings.TrimRight(strings.ToLower(filepath.ToSlash(filepath.Clean(claudeDir))), "/")}
	if real, ok := resolvePathWithSymlinks(claudeDir, 0); ok && real != "" {
		rs := strings.TrimRight(strings.ToLower(filepath.ToSlash(filepath.Clean(real))), "/")
		if rs != "" && rs != out[0] {
			out = append(out, rs)
		}
	}
	return out
}

func isGlobalClaudeHomePath(rawPath string) bool {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return false
	}
	slash := strings.TrimRight(strings.ToLower(filepath.ToSlash(trimmed)), "/")
	if slash == "" {
		return false
	}
	for _, prefix := range []string{"~/.claude", "$home/.claude", "${home}/.claude", "/.claude"} {
		if pathMatchesRootSlash(slash, prefix) {
			return true
		}
	}
	cleanedSlash := strings.TrimRight(strings.ToLower(filepath.ToSlash(filepath.Clean(trimmed))), "/")
	if roots := claudeHomeSlashCandidates(); len(roots) > 0 {
		for _, root := range roots {
			if pathMatchesRootSlash(slash, root) || pathMatchesRootSlash(cleanedSlash, root) {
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
	return isLexicalUserHomeDotDir(slash, ".claude") || isLexicalUserHomeDotDir(cleanedSlash, ".claude")
}

func splitProjectDotDirPath(rawPath, dotDir string, skipGlobal bool) (prefix, suffix []string, ok bool) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n") {
		return nil, nil, false
	}
	if skipGlobal {
		if dotDir == ".hoxi" && isGlobalHoxiHomePath(trimmed) {
			return nil, nil, false
		}
		if dotDir == ".claude" && isGlobalClaudeHomePath(trimmed) {
			return nil, nil, false
		}
	}
	rawSlash := strings.ToLower(filepath.ToSlash(trimmed))
	if wsRel, stripped := stripWorkAppWorkspacePrefix(rawSlash); stripped {
		rawSlash = wsRel
	}
	slash := stripWorktreePrefix(rawSlash)
	if slash != rawSlash {
		if slash == ".." || strings.HasPrefix(slash, "../") {
			return nil, nil, false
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
					return nil, nil, false
				}
			}
			for _, frag := range sensitiveExternalFragments {
				if strings.Contains(wtParentSlash, frag) {
					return nil, nil, false
				}
			}
			for _, seg := range strings.Split(strings.Trim(wtParent, "/"), "/") {
				if protectedWorktreeDirs[seg] {
					return nil, nil, false
				}
			}
		}
	}
	slash = strings.TrimRight(slash, "/")
	if slash == "" {
		return nil, nil, false
	}
	isAbs := strings.HasPrefix(slash, "/")
	parts := strings.Split(strings.TrimLeft(slash, "/"), "/")
	dotIdx := -1
	for i, p := range parts {
		if p == dotDir {
			if dotIdx >= 0 {
				return nil, nil, false
			}
			dotIdx = i
		}
	}
	if dotIdx < 0 {
		return nil, nil, false
	}
	prefix = parts[:dotIdx]
	suffix = parts[dotIdx+1:]
	if isAbs && len(prefix) == 0 {
		return nil, nil, false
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
			return nil, nil, false
		}
		if protectedWorktreeDirs[seg] {
			return nil, nil, false
		}
	}
	if hasParentTraversal {
		if len(prefix) == 0 {
			return nil, nil, false
		}
		last := prefix[len(prefix)-1]
		if last == "" || last == "." || last == ".." || strings.Contains(last, "$") {
			return nil, nil, false
		}
		if homeBase := hoxiHomeParentBase(); homeBase != "" && last == homeBase {
			return nil, nil, false
		}
	}
	prefixSlash := "/" + strings.Join(prefix, "/") + "/"
	if isAbs {
		for _, sp := range sensitiveExternalPrefixes {
			if strings.HasPrefix(prefixSlash, sp) {
				return nil, nil, false
			}
		}
	}
	if sensitiveWindowsSystemPathRe.MatchString(strings.Join(prefix, "/")+"/") ||
		strings.Contains(prefixSlash, sensitiveWindowsStartupFragment) {
		return nil, nil, false
	}
	excludedFrag := "/" + dotDir + "/"
	for _, frag := range sensitiveExternalFragments {
		if frag != excludedFrag && strings.Contains(prefixSlash, frag) {
			return nil, nil, false
		}
	}
	return prefix, suffix, true
}

// isSafeDynamicRouteBracketSeg reports whether seg is an ordinary framework
// dynamic-route filename/directory segment (e.g. `[id].patch.ts`, `[...slug].vue`,
// `[[...id]].ts`) rather than a shell glob character class or disguised secret.
func isSafeDynamicRouteBracketSeg(seg string) bool {
	if seg == "" || strings.HasPrefix(seg, ".") || strings.ContainsAny(seg, "*?{}$`\\!^") {
		return false
	}
	depth := 0
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		switch c {
		case '[':
			depth++
			if depth > 2 {
				return false
			}
			// Reject empty `[]` or leading single `.` inside `[` (like `[.e]nv`),
			// while allowing Next/Nuxt catch-all `[...slug]` and `[[...slug]]`.
			if i+1 >= len(seg) || seg[i+1] == ']' {
				return false
			}
			if seg[i+1] == '.' && !strings.HasPrefix(seg[i+1:], "...") {
				return false
			}
		case ']':
			if depth == 0 {
				return false
			}
			depth--
		default:
			if depth > 0 {
				if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.') {
					return false
				}
			}
		}
	}
	if depth != 0 {
		return false
	}
	stripped := strings.NewReplacer("[", "", "]", "").Replace(seg)
	if strings.Contains(seg, "[...") {
		stripped = strings.TrimPrefix(stripped, "...")
	}
	if stripped == "" || stripped == "." || stripped == ".." || strings.HasPrefix(stripped, ".") {
		return false
	}
	return !isHoxiDisallowedScratchSeg(stripped, false) && !isHoxiProtectedStateFilename(stripped)
}

func isHoxiDisallowedScratchSeg(seg string, allowGit bool) bool {
	if seg == "hooks" || seg == "hooks.json" || seg == "hoxi.json" {
		return true
	}
	if protectedWorktreeDirs[seg] && !(allowGit && seg == ".git") {
		return true
	}
	if sensitiveExternalBasenames[seg] || sensitiveEnvBasenameRe.MatchString(seg) ||
		sensitiveKeyBasenameRe.MatchString(seg) || hasExtraKeyExt(seg) {
		return true
	}
	return false
}

func isSafeHoxiScratchGlobSeg(seg string) bool {
	if seg == "" || strings.HasPrefix(seg, ".") || strings.ContainsAny(seg, "{}$`\\") {
		return false
	}
	if strings.ContainsAny(seg, "[]") && !isSafeDynamicRouteBracketSeg(strings.NewReplacer("*", "x", "?", "x").Replace(seg)) {
		return false
	}
	stripped := strings.NewReplacer("[", "", "]", "").Replace(seg)
	for _, bad := range []string{".env", ".key", ".pem", ".p12", ".pfx", ".p8", ".jks", ".keystore", ".kdbx", "id_rsa", "id_ed25519", "id_ecdsa", "id_dsa", "authorized_keys", "credentials", "hoxi.json", "hooks.json", "settings.json"} {
		if strings.Contains(seg, bad) || strings.Contains(stripped, bad) {
			return false
		}
	}
	return true
}

func isSafeBenignDirnameArg(raw string) bool {
	arg := strings.TrimSpace(raw)
	if len(arg) >= 2 && ((arg[0] == '"' && arg[len(arg)-1] == '"') || (arg[0] == '\'' && arg[len(arg)-1] == '\'')) {
		arg = arg[1 : len(arg)-1]
	}
	if arg == "" || strings.HasPrefix(arg, "/") || strings.HasPrefix(arg, "~") || strings.HasPrefix(arg, "-") ||
		strings.ContainsAny(arg, "$`\\;|&<>()*?[]{}\"' \t\r\n") {
		return false
	}
	for _, part := range strings.Split(strings.ReplaceAll(arg, "\\", "/"), "/") {
		if part == "" || part == "." || part == ".." || strings.HasPrefix(part, ".") {
			return false
		}
		lower := strings.ToLower(part)
		if isHoxiDisallowedScratchSeg(lower, false) || isHoxiProtectedStateFilename(lower) {
			return false
		}
	}
	return true
}

func cmdSubstPlaceholder(sub string) string {
	if isSafeBenignDirnameCmd(sub) {
		return "_hoxi_dirname_"
	}
	return "$" + cmdSubstVar
}

func isSafeBenignDirnameCmd(inner string) bool {
	trimmed := strings.TrimSpace(inner)
	sp := strings.IndexAny(trimmed, " \t")
	if sp <= 0 {
		return false
	}
	fn := trimmed[:sp]
	return (fn == "dirname" || fn == "basename") && isSafeBenignDirnameArg(trimmed[sp+1:])
}

// replaceBenignScratchDirnameSub replaces verified `$(dirname <literal>)` and
// `$(basename <literal>)` substitutions (after literal variable expansion) with
// a benign placeholder segment so unresolved `$X` or arbitrary `$(...)` never
// bypass `.hoxi/` write protection.
func replaceBenignScratchDirnameSub(rawPath string) string {
	if !strings.Contains(rawPath, "$(") {
		return rawPath
	}
	var out strings.Builder
	for i := 0; i < len(rawPath); {
		if rawPath[i] == '$' && i+1 < len(rawPath) && rawPath[i+1] == '(' {
			end := strings.IndexByte(rawPath[i+2:], ')')
			if end > 0 && isSafeBenignDirnameCmd(rawPath[i+2:i+2+end]) {
				out.WriteString("_dirname_")
				i = i + 2 + end + 1
				continue
			}
		}
		out.WriteByte(rawPath[i])
		i++
	}
	return out.String()
}

func matchProjectHoxiScratch(rawPath string, allowGlob, allowGitRead, allowDollarTail bool) bool {
	if allowDollarTail {
		if referencesCredentialEnvVar(rawPath) {
			return false
		}
		rawPath = replaceBenignScratchDirnameSub(rawPath)
	}
	_, suffix, ok := splitProjectDotDirPath(rawPath, ".hoxi", true)
	if !ok || len(suffix) == 0 {
		return false
	}
	// Resolve safe internal `..` within the project .hoxi/ directory without
	// ever escaping above .hoxi/ or bouncing through reserved/protected entries.
	stack := make([]string, 0, len(suffix))
	sawDirnameSub := false
	for _, seg := range suffix {
		if seg == "" || seg == "." {
			return false
		}
		if seg == ".." {
			if len(stack) == 0 || sawDirnameSub {
				return false
			}
			prev := stack[len(stack)-1]
			if prev == "_dirname_" || prev == "_hoxi_dirname_" || strings.ContainsAny(prev, "*?[]{}$`") {
				return false
			}
			stack = stack[:len(stack)-1]
			continue
		}
		if seg == "_dirname_" || seg == "_hoxi_dirname_" {
			sawDirnameSub = true
		}
		if len(stack) == 0 {
			if strings.ContainsAny(seg, "*?[]{}$`") {
				return false
			}
			if hoxiReservedSubdirs[seg] || isHoxiProtectedStateFilename(seg) || isHoxiDisallowedScratchSeg(seg, false) {
				return false
			}
			stack = append(stack, seg)
			continue
		}
		if strings.ContainsAny(seg, "*?[]{}$`") {
			switch {
			case !strings.ContainsAny(seg, "*?{}$`") && isSafeDynamicRouteBracketSeg(seg):
			case allowGlob && isSafeHoxiScratchGlobSeg(seg):
			default:
				return false
			}
		}
		if isHoxiDisallowedScratchSeg(seg, allowGitRead) {
			return false
		}
		stack = append(stack, seg)
	}
	if len(stack) == 0 {
		return false
	}
	first := stack[0]
	if strings.ContainsAny(first, "*?[]{}$`") || hoxiReservedSubdirs[first] || isHoxiProtectedStateFilename(first) {
		return false
	}
	// If allowGitRead permitted a `.git` segment, still refuse `.git/config` and
	// `.git/hooks` so only benign repo-marker / HEAD / object reads pass.
	for i, seg := range stack {
		if seg == ".git" && i+1 < len(stack) {
			next := stack[i+1]
			if next == "config" || next == "hooks" {
				return false
			}
		}
	}
	suffixSlash := "/" + strings.Join(stack, "/") + "/"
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

// isProjectHoxiBareDir reports whether rawPath targets a project-local bare
// `.hoxi` directory (e.g. `.hoxi`, `./.hoxi`, `/repo/.hoxi`), never global
// `~/.hoxi`, `../.hoxi`, or `/.hoxi`. Used only for read-only listing/search.
func isProjectHoxiBareDir(rawPath string) bool {
	_, suffix, ok := splitProjectDotDirPath(rawPath, ".hoxi", true)
	return ok && len(suffix) == 0
}

// isProjectHoxiScratchPath reports whether rawPath points to an ordinary
// project-local runtime/scratch artifact inside <project>/.hoxi/ (for example
// .hoxi/homepage-preview.png, .hoxi/alerts-smoke/smoke.mjs,
// ../vpsqc/.hoxi/vue-tsc.log, .hoxi/release-1/api/[id].patch.ts, or
// $PWD/.hoxi/release-2/../release-1/artifact/index.mjs).
func isProjectHoxiScratchPath(rawPath string) bool {
	return matchProjectHoxiScratch(rawPath, false, false, false)
}

// isProjectHoxiScratchReadPath extends isProjectHoxiScratchPath for read-only
// inspections and search selectors: allows non-secret globs under a verified
// literal scratch subdir and read-only `.git` markers inside scratch copies.
func isProjectHoxiScratchReadPath(rawPath string) bool {
	return matchProjectHoxiScratch(rawPath, true, true, false)
}

// isProjectHoxiScratchConstPath extends isProjectHoxiScratchPath for literal
// constant propagation and non-delete copy targets: allows safe globs and
// non-credential `$`-substituted tails under a verified literal scratch subdir.
func isProjectHoxiScratchConstPath(rawPath string) bool {
	return matchProjectHoxiScratch(rawPath, true, false, true)
}

// isProjectClaudeConfigReadPath reports whether rawPath targets a non-secret,
// non-hook documentation/IDE config file under a project's own `.claude/`
// directory (such as `.claude/launch.json`, `.claude/CLAUDE.md`, or
// `.claude/commands/*.md`). Global `~/.claude/**`, settings, hooks, credentials,
// traversals, and wildcards always return false. Used only for read-only gates.
func isProjectClaudeConfigReadPath(rawPath string) bool {
	if rawPath == "" || rawPath != strings.TrimSpace(rawPath) {
		return false
	}
	_, suffix, ok := splitProjectDotDirPath(rawPath, ".claude", true)
	if !ok || len(suffix) == 0 {
		return false
	}
	for _, seg := range suffix {
		if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, "*?[]{}$`\\") {
			return false
		}
		if projectClaudeBlockedNames[seg] || seg == "hooks" || seg == "hoxi.json" || protectedWorktreeDirs[seg] {
			return false
		}
		if sensitiveExternalBasenames[seg] || sensitiveEnvBasenameRe.MatchString(seg) ||
			sensitiveKeyBasenameRe.MatchString(seg) || hasExtraKeyExt(seg) {
			return false
		}
	}
	if len(suffix) == 1 {
		return projectClaudeSafeReadFiles[suffix[0]]
	}
	return projectClaudeSafeDocSubdirs[suffix[0]]
}

// isProjectHoxiDocReadPath reports whether rawPath targets a project-local
// git-shared `.hoxi/commands` or `.hoxi/agents` directory or markdown file
// inside it (`.hoxi/commands/<name>.md`, `.hoxi/agents/<name>.md`). Global
// `~/.hoxi/`, hooks, memory/project.md, dotfiles, globs, traversals, and
// secrets always return false. Used ONLY for read-only gates; writes stay
// strictly protected and non-exemptable.
func isProjectHoxiDocReadPath(rawPath string) bool {
	if rawPath == "" || rawPath != strings.TrimSpace(rawPath) {
		return false
	}
	_, suffix, ok := splitProjectDotDirPath(rawPath, ".hoxi", true)
	if !ok || len(suffix) < 1 {
		return false
	}
	if suffix[0] != "commands" && suffix[0] != "agents" {
		return false
	}
	for _, seg := range suffix[1:] {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") ||
			strings.ContainsAny(seg, "*?[]{}$`\\") {
			return false
		}
		if isHoxiDisallowedScratchSeg(seg, false) || isHoxiProtectedStateFilename(seg) {
			return false
		}
	}
	return true
}

// isProjectHoxiMemorySessionReadPath reports whether rawPath targets the
// project-local `.hoxi/memory/sessions` directory or a single markdown session
// summary inside it (`.hoxi/memory/sessions/<name>.md`). Global `~/.hoxi/`,
// `.hoxi/memory/project.md`, traversals, globs, dotfiles, and non-markdown
// files always return false. Used ONLY for read-only gates; writes stay
// strictly protected and non-exemptable.
func isProjectHoxiMemorySessionReadPath(rawPath string) bool {
	if rawPath == "" || rawPath != strings.TrimSpace(rawPath) {
		return false
	}
	_, suffix, ok := splitProjectDotDirPath(rawPath, ".hoxi", true)
	if !ok || len(suffix) < 2 || len(suffix) > 3 {
		return false
	}
	if suffix[0] != "memory" || suffix[1] != "sessions" {
		return false
	}
	if len(suffix) == 2 {
		return true
	}
	file := suffix[2]
	if file == "" || file == "." || file == ".." || strings.HasPrefix(file, ".") ||
		strings.ContainsAny(file, "*?[]{}$`\\") || !strings.HasSuffix(file, ".md") {
		return false
	}
	if isHoxiDisallowedScratchSeg(file, false) || isHoxiProtectedStateFilename(file) {
		return false
	}
	return true
}
