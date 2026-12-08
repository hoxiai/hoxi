package shellpolicy

import (
	"path/filepath"
	"regexp"
	"strings"
)

// isSubshellBoundary reports whether `(` at openIdx begins a POSIX shell
// subshell (start of command, after a shell operator, or after a whitespace-
// separated compound-command introducer keyword), rather than non-shell call
// or expression syntax like `count(*)`, `fetch(...)`, `arr=(a b)`, or `foo()`.
func isSubshellBoundary(s string, openIdx int) bool {
	j := openIdx - 1
	hadSpace := false
	for j >= 0 && (s[j] == ' ' || s[j] == '\t') {
		hadSpace = true
		j--
	}
	if j < 0 {
		return true
	}
	switch s[j] {
	case ';', '&', '|', '(', '\n', '\r', '{', '!':
		return true
	}
	if !hadSpace {
		return false
	}
	end := j + 1
	for j >= 0 && !isWordBoundary(s[j]) {
		j--
	}
	switch s[j+1 : end] {
	case "if", "then", "elif", "else", "do", "while", "until", "!", "{", "time", "coproc", "noglob":
		return true
	}
	return false
}

const (
	caseStateExpectWord = iota + 1
	caseStateExpectIn
	caseStateInPattern
	caseStateInBody
)

var caseLeadingIntroKeywords = setOf("{", "!", "if", "then", "else", "elif", "do", "while", "until", "time", "coproc", "noglob")

// splitTrustedCommandSegments performs a single-pass split of a shell command
// into executable segments for trusted-mode structural checks (glob command
// words, cd tracking, destructive targets, shell/ssh inspection), tracking
// POSIX `case <word> in <pattern>[|<pattern>]) <body...>;; esac` so case
// glob patterns (`*)`, `*foo*)`) are not misclassified as glob-obfuscated
// command names while every command inside case branch bodies is still
// inspected in full.
func splitTrustedCommandSegments(command string) []string {
	s := stripOpenCodeStopMarkerText(command)
	var segments []string
	var cur strings.Builder
	var quote byte
	var caseStack []int

	topState := func() int {
		if len(caseStack) == 0 {
			return 0
		}
		return caseStack[len(caseStack)-1]
	}
	setTopState := func(st int) {
		if len(caseStack) > 0 {
			caseStack[len(caseStack)-1] = st
		}
	}
	popCase := func() {
		if len(caseStack) > 0 {
			caseStack = caseStack[:len(caseStack)-1]
		}
	}

	flush := func() {
		seg := strings.TrimSpace(trailingParenRe.ReplaceAllString(cur.String(), ""))
		cur.Reset()
		if seg == "" {
			return
		}
		if seg == "esac" && len(caseStack) > 0 {
			popCase()
			return
		}
		segments = append(segments, seg)
	}

	// readUnquotedWord reads a bare unquoted word starting at i if there is no
	// quoting/escaping inside it, returning the word and next index.
	readBareWord := func(start int) (string, int, bool) {
		j := start
		for j < len(s) {
			c := s[j]
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ';' || c == '&' || c == '|' || c == '(' || c == ')' {
				break
			}
			if c == '\'' || c == '"' || c == '\\' || c == '$' || c == '`' {
				return "", start, false
			}
			j++
		}
		if j == start {
			return "", start, false
		}
		return s[start:j], j, true
	}

	// skipOneShellWord advances past a single shell word (including quotes) for
	// `case <word> in`. Returns next index and whether the word was clean.
	skipOneShellWord := func(start int) (int, bool) {
		j := start
		var q byte
		for j < len(s) {
			c := s[j]
			if q == '\'' {
				if c == '\'' {
					q = 0
				}
				j++
				continue
			}
			if c == '\\' && j+1 < len(s) {
				j += 2
				continue
			}
			if q == '"' {
				if c == '`' || (c == '$' && j+1 < len(s) && s[j+1] == '(') {
					return start, false
				}
				if c == '"' {
					q = 0
				}
				j++
				continue
			}
			if c == '\'' || c == '"' {
				q = c
				j++
				continue
			}
			if c == '`' {
				return start, false
			}
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ';' || c == '&' || c == '|' || c == '(' || c == ')' {
				break
			}
			j++
		}
		if q != 0 || j == start {
			return start, false
		}
		return j, true
	}

	atSegStart := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		next := byte(0)
		if i+1 < len(s) {
			next = s[i+1]
		}
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			}
			cur.WriteByte(c)
			continue
		}
		if c == '\\' && i+1 < len(s) {
			cur.WriteByte(c)
			cur.WriteByte(next)
			i++
			continue
		}
		if quote == '"' {
			switch {
			case c == '"':
				quote = 0
				cur.WriteByte(c)
			case c == '$' && next == '(':
				if topState() == caseStateInPattern {
					popCase()
				}
				flush()
				atSegStart = true
				i++
			case c == '`':
				if topState() == caseStateInPattern {
					popCase()
				}
				flush()
				atSegStart = true
			default:
				cur.WriteByte(c)
			}
			continue
		}

		// Outside quotes: handle whitespace/comments at segment or case-header positions.
		if c == '#' && (i == 0 || strings.IndexByte(" \t\r\n;&|()", s[i-1]) >= 0) {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			i--
			continue
		}

		st := topState()
		if st == caseStateExpectWord {
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
				continue
			}
			nextIdx, ok := skipOneShellWord(i)
			if !ok {
				popCase()
				cur.WriteByte(c)
				atSegStart = false
				continue
			}
			setTopState(caseStateExpectIn)
			i = nextIdx - 1
			continue
		}
		if st == caseStateExpectIn {
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ';' {
				continue
			}
			if w, nextIdx, ok := readBareWord(i); ok && w == "in" {
				setTopState(caseStateInPattern)
				cur.Reset()
				atSegStart = true
				i = nextIdx - 1
				continue
			}
			popCase()
			cur.WriteByte(c)
			atSegStart = false
			continue
		}
		if st == caseStateInPattern {
			if strings.TrimSpace(cur.String()) == "" {
				if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ';' {
					continue
				}
				if w, nextIdx, ok := readBareWord(i); ok && w == "esac" {
					popCase()
					atSegStart = true
					i = nextIdx - 1
					continue
				}
			}
			switch {
			case c == '\'' || c == '"':
				quote = c
				cur.WriteByte(c)
			case c == '`':
				// Fail closed on backtick inside a case pattern.
				popCase()
				flush()
				atSegStart = true
			case c == '$' && next == '(':
				popCase()
				flush()
				atSegStart = true
				i++
			case c == ')':
				// Pattern closed cleanly; branch body starts after `)`.
				cur.Reset()
				setTopState(caseStateInBody)
				atSegStart = true
			case c == ';' && next == ';':
				// Empty or malformed pattern before `;;`.
				cur.Reset()
				i++
			default:
				cur.WriteByte(c)
			}
			continue
		}

		// Normal mode or caseStateInBody.
		if atSegStart && (c == ' ' || c == '\t' || c == '\r') {
			cur.WriteByte(c)
			continue
		}
		if atSegStart && c == '(' && strings.TrimSpace(cur.String()) == "" && isSubshellBoundary(s, i) {
			continue
		}
		if atSegStart {
			if w, nextIdx, ok := readBareWord(i); ok {
				if w == "case" {
					cur.Reset()
					caseStack = append(caseStack, caseStateExpectWord)
					i = nextIdx - 1
					continue
				}
				if w == "esac" && st == caseStateInBody {
					cur.Reset()
					popCase()
					i = nextIdx - 1
					continue
				}
				if caseLeadingIntroKeywords[w] {
					cur.WriteString(w)
					i = nextIdx - 1
					continue
				}
			}
			if c != '\n' && c != ';' {
				atSegStart = false
			}
		}

		switch {
		case c == '\'' || c == '"':
			quote = c
			cur.WriteByte(c)
		case st == caseStateInBody && c == ';' && next == ';':
			flush()
			i++
			if i+1 < len(s) && s[i+1] == '&' {
				i++
			}
			setTopState(caseStateInPattern)
			atSegStart = true
		case st == caseStateInBody && c == ';' && next == '&':
			flush()
			i++
			setTopState(caseStateInPattern)
			atSegStart = true
		case c == '&' && next == '&', c == '|' && next == '|', c == '$' && next == '(':
			flush()
			atSegStart = true
			i++
		case c == '|' && next == '&':
			flush()
			atSegStart = true
			i++
		case c == '|', c == ';', c == '`', c == '\n':
			flush()
			atSegStart = true
		case c == '&' && (i == 0 || s[i-1] != '>') && next != '>':
			flush()
			atSegStart = true
		default:
			cur.WriteByte(c)
		}
	}
	if topState() != caseStateInPattern {
		flush()
	} else if rem := strings.TrimSpace(cur.String()); rem != "" && rem != "esac" {
		// Unterminated pattern at EOF: fail closed and emit it for scanning.
		segments = append(segments, rem)
	}
	return segments
}

// isSafeQuotedHeredocSSHWords reports whether an ssh command segment targets a
// literal non-loopback remote host (or a clean non-credential env-var host not
// assigned in the same command) without unsafe local-exec options, so its
// quoted heredoc body (sent to the remote host over stdin) does not need to be
// parsed as local POSIX shell syntax.
func isSafeQuotedHeredocSSHWords(words []string, fullSrc string) bool {
	if len(words) < 2 || isNonSystemPathExecutable(words[0]) {
		return false
	}
	if strings.ToLower(filepath.Base(normalizeAbsoluteTool(words[0]))) != "ssh" {
		return false
	}
	args := words[1:]
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.ContainsAny(a, "<>") {
			return false
		}
		switch {
		case a == "-i":
			if i+1 >= len(args) || !isSSHIdentityKeyArg(args[i+1]) {
				return false
			}
			i++
		case strings.HasPrefix(a, "-i") && len(a) > 2:
			if !isSSHIdentityKeyArg(a[2:]) {
				return false
			}
		case a == "-o":
			if i+1 >= len(args) || strings.ContainsAny(args[i+1], "<>$`") || sshUnsafeOptRe.MatchString(args[i+1]) || trustedSSHExecOptRe.MatchString(args[i+1]) {
				return false
			}
			i++
		case strings.HasPrefix(a, "-o") && len(a) > 2:
			if strings.ContainsAny(a[2:], "<>$`") || sshUnsafeOptRe.MatchString(a[2:]) || trustedSSHExecOptRe.MatchString(a[2:]) {
				return false
			}
		case a == "-p" || a == "-l" || a == "-J":
			if i+1 >= len(args) || strings.ContainsAny(args[i+1], "<>$`") {
				return false
			}
			i++
		case strings.HasPrefix(a, "-p") && len(a) > 2:
			if strings.ContainsAny(a[2:], "<>$`") {
				return false
			}
		case sshSafeShortFlagRe.MatchString(a):
		case strings.HasPrefix(a, "-"):
			return false
		default:
			if isSafeSSHVarHost(a, fullSrc) {
				return true
			}
			if strings.ContainsAny(a, "$`*?[]") {
				return false
			}
			return isNonLoopbackSSHHost(a)
		}
	}
	return false
}

var sshVarHostRe = regexp.MustCompile(`^(?:[A-Za-z0-9_.-]+@)?\$(?:([A-Za-z_][A-Za-z0-9_]*)|\{([A-Za-z_][A-Za-z0-9_]*)\})$`)

func isSafeSSHVarHost(target, fullSrc string) bool {
	m := sshVarHostRe.FindStringSubmatch(strings.TrimSpace(target))
	if m == nil {
		return false
	}
	name := m[1]
	if name == "" {
		name = m[2]
	}
	if name == "" || isCredentialEnvName(name) {
		return false
	}
	// Reject host variables assigned locally in the same command (e.g.
	// `H=localhost; ssh "$H" ...`).
	return fullSrc == "" || !hasVarAssignmentInSource(fullSrc, name)
}

// isUnsafeFindHeredocArgs reports whether a `find` segment alongside a quoted
// heredoc can execute commands (`-exec`/`-ok`), mutate files (`-delete`/
// `-fprint*`), or inject dynamic flags from non-harmless variables.
func isUnsafeFindHeredocArgs(args []string) bool {
	for _, a := range args {
		if findActionRe.MatchString(a) {
			return true
		}
		if strings.Contains(a, "`") || strings.Contains(a, "$(") {
			return true
		}
		if strings.Contains(a, "$") {
			if strings.HasPrefix(a, "-") {
				return true
			}
			names, ok := shellExpansionNames(a)
			if !ok || len(names) == 0 {
				return true
			}
			for _, name := range names {
				if !harmlessEnvVars[name] {
					return true
				}
			}
		}
	}
	return false
}

// shellCommandScanForms returns command-level scan forms without appending
// raw inline-script string literals, so shell-syntax analyzers (glob command
// words, brace obfuscation, subshell/segment structural checks) do not treat
// JS/Python data strings like "[SSR]" or "/api/plans?pageSize=6" as shell
// command names. Content/regex scans still use destructiveScanForms.
func shellCommandScanForms(cmd string) []string {
	return destructiveScanFormsOpts(cmd, true, false)
}

func hasShellLoopKeyword(s string) bool {
	for _, seg := range splitCommandChain(joinLineContinuations(s)) {
		for _, w := range shellWords(seg) {
			if w == "for" || w == "while" || w == "until" {
				return true
			}
			if !nonShellHeredocKeywords[w] {
				break
			}
		}
	}
	return false
}

func hasGitConfigExecFlag(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" || !strings.HasPrefix(a, "-") {
			return false
		}
		if a == "-c" || strings.HasPrefix(a, "-c") ||
			a == "--config-env" || strings.HasPrefix(a, "--config-env=") ||
			a == "--exec-path" || strings.HasPrefix(a, "--exec-path=") {
			return true
		}
		if a == "-C" || a == "--git-dir" || a == "--work-tree" || a == "--namespace" || a == "--super-prefix" {
			i++
		}
	}
	return false
}

var (
	heredocCleanupTrapSignals = setOf("EXIT", "0", "HUP", "INT", "TERM", "QUIT", "SIGHUP", "SIGINT", "SIGTERM", "SIGQUIT")
	safeNodeBarePkgRe         = regexp.MustCompile(`^[A-Za-z0-9@][A-Za-z0-9@/_.-]*$`)
	safeVarDirPrefixRe        = regexp.MustCompile(`^\$(?:([A-Za-z_][A-Za-z0-9_]*)|\{([A-Za-z_][A-Za-z0-9_]*)\})/(.+)$`)
	safeVarDirSegRe           = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

	varDirBlockedBinaryNames = setOf(
		"sh", "bash", "zsh", "dash", "ksh", "mksh", "yash", "fish", "csh", "tcsh", "pwsh", "powershell", "cmd",
		"sudo", "su", "doas", "rm", "rmdir", "unlink", "shred", "truncate", "srm", "chmod", "chown", "chflags", "xattr",
		"dd", "diskutil", "hdiutil", "mount", "umount", "kill", "killall", "pkill", "reboot", "shutdown",
		"eval", "exec", "env", "command", "nohup", "timeout", "gtimeout", "time", "nice", "setsid", "stdbuf", "caffeinate", "arch", "xcrun", "flock",
		"xargs", "find", "parallel", "watch", "script", "make", "gmake", "crontab", "at", "batch", "screen", "tmux",
		"python", "node", "nodejs", "perl", "ruby", "php", "lua", "deno", "rscript", "irb", "tclsh", "wish", "expect",
		"cp", "mv", "ln", "install", "tee", "sed", "awk", "gawk", "mawk", "nawk", "tar", "unzip", "patch",
		"curl", "wget", "http", "https", "xh", "httpie", "ssh", "scp", "sftp", "rsync", "nc", "ncat", "netcat", "socat",
		"telnet", "ftp", "tftp", "openssl", "dig", "nslookup", "host", "ping", "mail", "sendmail",
		"git", "gh", "npm", "pnpm", "yarn", "bun", "cargo", "docker", "podman", "kubectl", "terraform", "helm", "twine", "gem",
		"aws", "gcloud", "az", "security", "osascript", "sandbox-exec", "printenv", "open", "launchctl", "systemctl",
	)
	heredocSourceBlockedNameRe = regexp.MustCompile(`(?i)(?:secret|token|password|passwd|credential|apikey|api_key|private|auth|_key\b)`)
	pythonBinaryNameRe         = regexp.MustCompile(`^python\d*(?:\.\d+)*$`)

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

// isSafeVarDirLiteralBinaryWord reports whether a dynamic command word executes
// a literal non-high-risk binary inside a directory variable (e.g.
// `"$smoke/gopanel"` or `"${swift_stage_dir}/pcm_playback_state_test"`), as
// opposed to obfuscated command assembly (`$x$y`, `"$d/sudo"`, `"$d/$c"`).
// Download-and-execute chains are always rejected.
func isSafeVarDirLiteralBinaryWord(raw, fullSrc string) bool {
	if fullSrc != "" && trustedDownloaderRe.MatchString(fullSrc) {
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
