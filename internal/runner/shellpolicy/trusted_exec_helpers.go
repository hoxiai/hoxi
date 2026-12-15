package shellpolicy

import (
	"path/filepath"
	"regexp"
	"strings"
)

var (
	heredocCleanupTrapSignals = setOf("EXIT", "0", "HUP", "INT", "TERM", "QUIT", "SIGHUP", "SIGINT", "SIGTERM", "SIGQUIT")
	safeNodeBarePkgRe         = regexp.MustCompile(`^[A-Za-z0-9@][A-Za-z0-9@/_.-]*$`)
	safeVarDirPrefixRe        = regexp.MustCompile(`^\$(?:([A-Za-z_][A-Za-z0-9_]*)|\{([A-Za-z_][A-Za-z0-9_]*)\})/(.+)$`)
	safeVarDirSegRe           = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

	varDirBlockedBinaryNames = setOf(
		"sh", "bash", "zsh", "dash", "ksh", "mksh", "yash", "fish", "csh", "tcsh", "pwsh", "powershell", "cmd",
		"sudo", "su", "doas", "pkexec", "busybox", "chroot", "nsenter", "unshare", "rm", "rmdir", "unlink", "shred", "truncate", "srm", "chmod", "chown", "chflags", "xattr",
		"dd", "diskutil", "hdiutil", "mount", "umount", "kill", "killall", "pkill", "reboot", "shutdown",
		"eval", "exec", "env", "command", "nohup", "timeout", "gtimeout", "time", "nice", "setsid", "stdbuf", "caffeinate", "arch", "xcrun", "flock",
		"xargs", "find", "parallel", "watch", "script", "make", "gmake", "crontab", "at", "batch", "screen", "tmux", "gdb", "lldb", "vim", "vi", "nvim", "emacs",
		"python", "node", "nodejs", "perl", "ruby", "php", "lua", "deno", "rscript", "irb", "tclsh", "wish", "expect", "go", "npx", "pnpx", "bunx", "tsx", "wrangler",
		"cp", "mv", "ln", "install", "tee", "sed", "awk", "gawk", "mawk", "nawk", "tar", "unzip", "patch",
		"curl", "wget", "http", "https", "xh", "httpie", "ssh", "scp", "sftp", "rsync", "nc", "ncat", "netcat", "socat", "telnet", "ftp", "tftp", "openssl", "dig", "nslookup", "host", "ping", "mail", "sendmail",
		"git", "gh", "npm", "pnpm", "yarn", "bun", "cargo", "docker", "podman", "kubectl", "terraform", "helm", "twine", "gem", "aws", "gcloud", "az", "security", "osascript", "sandbox-exec", "printenv", "open", "launchctl", "systemctl",
		"dscl", "dseditgroup", "tccutil", "sqlite3", "defaults", "plutil", "scutil", "networksetup", "pmset",
	)
	varDirPlantingTools        = setOf("ln", "cp", "mv", "install", "chmod")
	heredocSourceBlockedNameRe = regexp.MustCompile(`(?i)(?:secret|token|password|passwd|credential|apikey|api_key|private|auth|_key\b)`)
	pythonBinaryNameRe         = regexp.MustCompile(`^python\d*(?:\.\d+)*$`)

	safeNonShellFileExts = setOf(
		".js", ".mjs", ".cjs", ".jsx", ".ts", ".mts", ".cts", ".tsx", ".py",
		".json", ".jsonc", ".jsonl", ".html", ".htm", ".css", ".scss", ".svg",
		".xml", ".yaml", ".yml", ".toml", ".md", ".txt", ".csv", ".sql",
		".graphql", ".gql", ".prisma", ".vue", ".svelte", ".astro",
	)
	safeNodeScriptExts = setOf(".js", ".mjs", ".cjs", ".ts", ".mts", ".cts")
	safePyScriptExts   = setOf(".py")
	nonShellRedirRe    = regexp.MustCompile(`^(?:1?>>?|>\|)$`)
	attachedOutRedirRe = regexp.MustCompile(`^(?:1?>>?|>\|)(.+)$`)

	gitLocalOnlySubcommands = setOf(
		"status", "diff", "log", "show", "add", "commit", "branch", "checkout", "switch", "restore", "reset",
		"revert", "stash", "tag", "merge", "rebase", "cherry-pick", "rev-parse", "rev-list", "ls-files", "ls-tree",
		"cat-file", "hash-object", "write-tree", "merge-base", "symbolic-ref", "describe", "blame", "shortlog",
		"check-ignore", "check-attr", "clean", "rm", "mv", "grep", "worktree", "reflog", "init", "apply",
		"format-patch", "notes", "for-each-ref", "show-ref", "name-rev", "count-objects", "fsck", "gc", "prune",
		"verify-commit", "verify-tag", "version", "help", "archive",
	)
)

// isSafeLocalEsbuildPath reports whether word invokes a local node_modules
// esbuild CLI binary (never a shell), allowing its quoted heredoc body to be
// isolated from shell-syntax glob/brace checks.
func isSafeLocalEsbuildPath(word string) bool {
	if word == "" || strings.ContainsAny(word, "$`*?[]{}\\") {
		return false
	}
	slash := filepath.ToSlash(word)
	idx := strings.LastIndex(slash, "node_modules/.bin/esbuild")
	if idx < 0 || slash[idx:] != "node_modules/.bin/esbuild" {
		return false
	}
	if idx > 0 && slash[idx-1] != '/' {
		return false
	}
	return !isProtectedRelPath(word) && !isSensitiveExternalPath(word)
}

// isSafeLocalVenvPythonPath reports whether word invokes a literal project or
// virtualenv Python interpreter (e.g. `/repo/.venv/bin/python`,
// `/repo/build/tools/bin/python3`, `.venv/Scripts/python.exe`) outside temp,
// protected, secret, `.hoxi/`, and `Downloads/` directories, with no planting
// or overwrite targeting a python binary in fullSrc.
func isSafeLocalVenvPythonPath(word, fullSrc string) bool {
	if word == "" || strings.HasPrefix(word, "-") || strings.HasPrefix(word, "~") ||
		strings.ContainsAny(word, "'\"\\<>$`*?[{()|&; \t\r\n") {
		return false
	}
	slash := strings.ReplaceAll(word, "\\", "/")
	rawParts := strings.Split(slash, "/")
	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		if p == ".." {
			return false
		}
		if p == "" || p == "." {
			continue
		}
		parts = append(parts, p)
	}
	if len(parts) < 3 {
		return false
	}
	parent := strings.ToLower(parts[len(parts)-2])
	if parent != "bin" && parent != "scripts" {
		return false
	}
	base := strings.ToLower(parts[len(parts)-1])
	baseNoExt := strings.TrimSuffix(base, ".exe")
	if !pythonBinaryNameRe.MatchString(baseNoExt) {
		return false
	}
	lowerSlash := "/" + strings.ToLower(strings.TrimLeft(slash, "/")) + "/"
	if strings.Contains(lowerSlash, "/.hoxi/") || strings.Contains(lowerSlash, "/downloads/") {
		return false
	}
	if isTempPathArg(word) || isGlobalHoxiHomePath(word) || isProtectedRelPath(word) ||
		isSecretFilePath(word) || isSensitiveExternalPath(word) {
		return false
	}
	if fullSrc != "" && hasPythonBinaryPlanting(fullSrc, slash) {
		return false
	}
	return true
}

func hasPythonBinaryPlanting(fullSrc, targetSlash string) bool {
	targetLower := strings.ToLower(strings.TrimRight(targetSlash, "/"))
	parentLower := ""
	if idx := strings.LastIndex(targetLower, "/"); idx > 0 {
		parentLower = targetLower[:idx]
	}
	touchesPython := func(tok string) bool {
		t := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(tok), "\\", "/"))
		if t == "" {
			return false
		}
		if t == targetLower || (parentLower != "" && (t == parentLower || strings.HasPrefix(t, parentLower+"/"))) {
			return true
		}
		base := strings.TrimSuffix(t[strings.LastIndex(t, "/")+1:], ".exe")
		return pythonBinaryNameRe.MatchString(base)
	}
	for _, seg := range splitTrustedCommandSegments(joinLineContinuations(fullSrc)) {
		words := stripShellKeywords(shellWords(seg))
		for i := 0; i < len(words); i++ {
			w := words[i]
			if redirectWordRe.MatchString(w) && i+1 < len(words) {
				if touchesPython(words[i+1]) {
					return true
				}
				i++
				continue
			}
			if m := attachedOutRedirRe.FindStringSubmatch(w); m != nil && !strings.HasPrefix(m[1], "&") {
				if touchesPython(m[1]) {
					return true
				}
			}
		}
		for len(words) > 0 && envVarAssignmentWordRe.MatchString(words[0]) {
			words = words[1:]
		}
		unwrapped, _, ok := unwrapCommandPrefixes(words)
		if !ok || len(unwrapped) == 0 {
			continue
		}
		base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(strings.ReplaceAll(unwrapped[0], "\\", ""))))
		if varDirPlantingTools[base] {
			for _, arg := range unwrapped[1:] {
				if touchesPython(arg) {
					return true
				}
			}
		}
	}
	return false
}

func isSafeNonShellFilePath(raw string) bool {
	p := strings.TrimSpace(raw)
	if p == "" || strings.HasPrefix(p, "-") || strings.HasPrefix(p, "~") ||
		strings.ContainsAny(p, "'\"\\<>$`*?[]{()|&; \t\r\n") {
		return false
	}
	slash := strings.ReplaceAll(p, "\\", "/")
	for _, seg := range strings.Split(slash, "/") {
		if seg == ".." {
			return false
		}
	}
	base := strings.ToLower(slash[strings.LastIndex(slash, "/")+1:])
	if base == "" || strings.HasPrefix(base, ".") {
		return false
	}
	ext := strings.ToLower(filepath.Ext(base))
	if !safeNonShellFileExts[ext] {
		return false
	}
	return !isProtectedRelPath(p) && !isSecretFilePath(p) && !isSensitiveExternalPath(p)
}

// isSafeNonShellFileHeredocSegment reports whether a non-piped `cat` or `tee`
// quoted-heredoc header writes exclusively to literal non-shell, non-protected,
// non-secret source/data files (e.g. `.local/probe.mjs`, `/tmp/fixture.html`).
func isSafeNonShellFileHeredocSegment(base string, words []string) bool {
	if (base != "cat" && base != "tee") || len(words) < 2 {
		return false
	}
	targets := 0
	for i := 1; i < len(words); i++ {
		a := words[i]
		if devNullWordRe.MatchString(a) || dupStreamWordRe.MatchString(a) {
			continue
		}
		if nonShellRedirRe.MatchString(a) {
			if i+1 >= len(words) {
				return false
			}
			t := words[i+1]
			i++
			if t == "/dev/null" {
				continue
			}
			if !isSafeNonShellFilePath(t) {
				return false
			}
			targets++
			continue
		}
		if m := attachedOutRedirRe.FindStringSubmatch(a); m != nil && !strings.HasPrefix(m[1], "&") {
			if m[1] == "/dev/null" {
				continue
			}
			if !isSafeNonShellFilePath(m[1]) {
				return false
			}
			targets++
			continue
		}
		if base == "cat" {
			if a == "-" {
				continue
			}
			return false
		}
		// tee
		if a == "-a" || a == "--append" || a == "--" {
			continue
		}
		if strings.HasPrefix(a, "-") || !isSafeNonShellFilePath(a) {
			return false
		}
		targets++
	}
	return targets > 0
}

// isSafeFileHeredocScriptExec reports whether a `node` or `python` segment
// paired with a verified non-shell file heredoc executes a literal, safe script
// file without unsafe preloads or protected/secret redirects.
func isSafeFileHeredocScriptExec(base string, args []string) bool {
	family, ok := inlineScriptTool(base)
	if !ok || (family != "node" && family != "python" && family != "python3") {
		return false
	}
	scriptFound := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if devNullWordRe.MatchString(a) || dupStreamWordRe.MatchString(a) {
			continue
		}
		if redirectWordRe.MatchString(a) {
			if i+1 >= len(args) {
				return false
			}
			t := args[i+1]
			i++
			if t != "/dev/null" && !isSafeNonShellFilePath(t) {
				return false
			}
			continue
		}
		if m := attachedOutRedirRe.FindStringSubmatch(a); m != nil && !strings.HasPrefix(m[1], "&") {
			if m[1] != "/dev/null" && !isSafeNonShellFilePath(m[1]) {
				return false
			}
			continue
		}
		if scriptFound {
			if strings.Contains(a, "$(") || strings.Contains(a, "`") || strings.Contains(a, "<(") {
				return false
			}
			continue
		}
		if family == "node" {
			if inlineSafeNodeFlags[a] || a == "--preserve-symlinks" || a == "--experimental-strip-types" ||
				a == "--enable-source-maps" || a == "--experimental-vm-modules" || a == "--no-deprecation" ||
				strings.HasPrefix(a, "--disable-warning=") || strings.HasPrefix(a, "--max-old-space-size=") ||
				strings.HasPrefix(a, "--conditions=") {
				continue
			}
			if a == "--import" && i+1 < len(args) {
				mod := args[i+1]
				if !strings.HasPrefix(mod, ".") && !strings.HasPrefix(mod, "/") && !strings.Contains(mod, "..") && safeNodeBarePkgRe.MatchString(mod) {
					i++
					continue
				}
				return false
			}
		} else if inlineSafePyFlags[a] {
			continue
		}
		if strings.HasPrefix(a, "-") || !isSafeNonShellFilePath(a) {
			return false
		}
		ext := strings.ToLower(filepath.Ext(a))
		if family == "node" {
			if !safeNodeScriptExts[ext] {
				return false
			}
		} else if !safePyScriptExts[ext] {
			return false
		}
		scriptFound = true
	}
	return scriptFound
}

// isSafeHeredocSourceArgs reports whether `. <file>` / `source <file>` loads a
// single literal, non-secret, non-temp `.env` configuration file (such as
// `../.hq/topology.env` or `site/domains.env`, never `.env` or `.env.local`).
func isSafeHeredocSourceArgs(args []string) bool {
	if len(args) != 1 {
		return false
	}
	p := strings.TrimSpace(args[0])
	if p == "" || strings.HasPrefix(p, "-") || strings.HasPrefix(p, "~") || strings.ContainsAny(p, "$`*?[]{}\\<>") {
		return false
	}
	lower := strings.ToLower(filepath.ToSlash(p))
	base := lower[strings.LastIndex(lower, "/")+1:]
	if !strings.HasSuffix(base, ".env") || strings.HasPrefix(base, ".") || heredocSourceBlockedNameRe.MatchString(base) {
		return false
	}
	return !isTempPathArg(p) && !isSecretFilePath(p) && !isSensitiveExternalPath(p) && !isProtectedRelPath(p)
}

// isSafeHeredocCleanupTrap reports whether `trap '<body>' <signals...>` only
// registers termination-signal cleanup without shell executors or substitutions.
func isSafeHeredocCleanupTrap(args []string, bodyIsSafe func(string) bool) bool {
	if len(args) < 2 {
		return false
	}
	idx := 0
	if args[0] == "--" {
		idx = 1
	}
	if len(args)-idx < 2 {
		return false
	}
	body := args[idx]
	if strings.Contains(body, "$(") || strings.Contains(body, "`") {
		return false
	}
	for _, sig := range args[idx+1:] {
		if !heredocCleanupTrapSignals[strings.ToUpper(strings.TrimSpace(sig))] {
			return false
		}
	}
	if strings.TrimSpace(body) == "" || body == "-" {
		return true
	}
	return bodyIsSafe != nil && bodyIsSafe(body)
}

func hasVerifiedVarDirBuildAndNoPlanting(fullSrc string) bool {
	hasBuild := false
	for _, seg := range splitTrustedCommandSegments(joinLineContinuations(fullSrc)) {
		words := stripShellKeywords(shellWords(seg))
		for len(words) > 0 && envVarAssignmentWordRe.MatchString(words[0]) {
			words = words[1:]
		}
		words, _, ok := unwrapCommandPrefixes(words)
		if !ok || len(words) == 0 {
			continue
		}
		base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(strings.ReplaceAll(words[0], "\\", ""))))
		if varDirPlantingTools[base] {
			return false
		}
		sub := ""
		if len(words) > 1 {
			sub = strings.ToLower(strings.TrimSpace(words[1]))
		}
		switch base {
		case "go":
			if sub == "build" || sub == "test" {
				hasBuild = true
			}
		case "cargo", "swift", "zig":
			if sub == "build" {
				hasBuild = true
			}
		case "swiftc", "clang", "clang++", "gcc", "g++", "cc", "c++", "rustc":
			hasBuild = true
		case "cmake":
			for _, a := range words[1:] {
				if a == "--build" {
					hasBuild = true
					break
				}
			}
		}
	}
	return hasBuild
}

// isSafeVarDirLiteralBinaryWord reports whether a dynamic command word executes
// either a literal non-high-risk binary freshly compiled inside a directory
// variable (e.g. `go build -o "$smoke/gopanel" ... && "$smoke/gopanel" version`),
// or a single-assigned literal absolute non-high-risk binary path
// (e.g. `CHROME="/opt/playwright/chrome-headless-shell"; "$CHROME" ...`), as
// opposed to obfuscated command assembly (`$x$y`, `"$d/sudo"`, `"$d/$c"`),
// symlink/copy planting (`ln -s ... "$d/ok"`), or download-and-execute chains.
func isSafeVarDirLiteralBinaryWord(raw, fullSrc string) bool {
	if isSafeLiteralAssignedBinaryWord(raw, fullSrc) {
		return true
	}
	if fullSrc == "" || trustedDownloaderRe.MatchString(fullSrc) || !hasVerifiedVarDirBuildAndNoPlanting(fullSrc) {
		return false
	}
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	if s == "" || strings.ContainsAny(s, "'\"\\`*?[] \t\r\n") {
		return false
	}
	m := safeVarDirPrefixRe.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	varName := m[1]
	if varName == "" {
		varName = m[2]
	}
	if varName == "" || isCredentialEnvName(varName) {
		return false
	}
	tail := m[3]
	if strings.ContainsAny(tail, "${}") || strings.Contains(tail, "..") {
		return false
	}
	segs := strings.Split(tail, "/")
	for _, seg := range segs {
		if !safeVarDirSegRe.MatchString(seg) {
			return false
		}
	}
	base := strings.ToLower(segs[len(segs)-1])
	for _, ext := range []string{".exe", ".cmd", ".bat"} {
		base = strings.TrimSuffix(base, ext)
	}
	if base == "" || strings.HasPrefix(base, "mkfs") || pythonBinaryNameRe.MatchString(base) || varDirBlockedBinaryNames[base] {
		return false
	}
	return true
}

// isLocalOnlyGitWords reports whether a parsed `git` invocation runs a known
// local-only subcommand without `-c`/`--config-env`/`--exec-path` or remote
// archive options, so it is not treated as network credential egress.
func isLocalOnlyGitWords(words []uWord) bool {
	if len(words) < 2 {
		return false
	}
	args := words[1:]
	for i := 0; i < len(args); i++ {
		if args[i].dynamic || args[i].procSub {
			return false
		}
		a := args[i].text
		switch {
		case a == "--":
			return false
		case a == "-c" || strings.HasPrefix(a, "-c") ||
			a == "--config-env" || strings.HasPrefix(a, "--config-env=") ||
			a == "--exec-path" || strings.HasPrefix(a, "--exec-path="):
			return false
		case a == "-C" || a == "--git-dir" || a == "--work-tree" || a == "--namespace" || a == "--super-prefix":
			i++
		case strings.HasPrefix(a, "-"):
			continue
		default:
			if !gitLocalOnlySubcommands[a] {
				return false
			}
			if a == "archive" {
				for _, subArg := range args[i+1:] {
					if subArg.dynamic || strings.HasPrefix(subArg.text, "--remote") {
						return false
					}
				}
			}
			return true
		}
	}
	return false
}

func isPossibleScriptFileExec(base string, args []string) bool {
	family, isInline := inlineScriptTool(base)
	nodeCheckOnly := false
	nodeHasPreload := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if devNullWordRe.MatchString(a) || dupStreamWordRe.MatchString(a) {
			continue
		}
		if redirectWordRe.MatchString(a) {
			i++
			continue
		}
		if strings.HasPrefix(a, ">") || strings.HasPrefix(a, "1>") || strings.HasPrefix(a, "2>") || strings.HasPrefix(a, "&>") {
			continue
		}
		if a == "-v" || a == "-V" || a == "--version" || a == "-h" || a == "--help" {
			continue
		}
		if a == "-" {
			return false
		}
		if isInline && (family == "node" || family == "python" || family == "python3") {
			if _, _, attached := attachedInlineCode(family, a); attached || unattendedInlineFlag(family, a) {
				return false
			}
			if family == "node" {
				if a == "-c" || a == "--check" {
					nodeCheckOnly = true
					continue
				}
				if inlineSafeNodeFlags[a] || a == "--preserve-symlinks" || a == "--experimental-strip-types" ||
					a == "--enable-source-maps" || strings.HasPrefix(a, "--disable-warning=") ||
					strings.HasPrefix(a, "--max-old-space-size=") || strings.HasPrefix(a, "--conditions=") {
					continue
				}
				if (a == "--import" || a == "--loader") && i+1 < len(args) {
					mod := args[i+1]
					if !strings.HasPrefix(mod, ".") && !strings.HasPrefix(mod, "/") && !strings.Contains(mod, "..") && safeNodeBarePkgRe.MatchString(mod) {
						nodeHasPreload = true
						i++
						continue
					}
				}
				if nodeCheckOnly && !nodeHasPreload && !strings.HasPrefix(a, "-") {
					return false
				}
			} else if inlineSafePyFlags[a] {
				continue
			}
		}
		return true
	}
	return false
}

func isUnsafeExecEnvAssignment(word string) bool {
	eq := strings.IndexByte(word, '=')
	if eq <= 0 {
		return false
	}
	name := strings.TrimSuffix(word[:eq], "+")
	if !shellVarNameRe.MatchString(name) {
		return false
	}
	if unsafeShellExecEnvNames[name] {
		return true
	}
	if name != "PATH" {
		return false
	}
	val := word[eq+1:]
	if val == "" {
		return true
	}
	for _, entry := range strings.Split(val, ":") {
		if entry == "$PATH" || entry == "${PATH}" {
			continue
		}
		if entry == "" || !strings.HasPrefix(entry, "/") || isNonSystemPathExecutable(strings.TrimRight(entry, "/")+"/x") {
			return true
		}
	}
	return false
}
