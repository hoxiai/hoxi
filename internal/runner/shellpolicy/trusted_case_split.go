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
	caseStateNone = iota
	caseStateExpectWord
	caseStateScanWord
	caseStateExpectIn
	caseStateInPattern
	caseStateInBody
)

var caseLeadingIntroKeywords = setOf("{", "!", "if", "then", "else", "elif", "do", "while", "until", "time", "coproc", "noglob")

// arithCloseIndex returns the index of the first `)` in a balanced `$((...))`
// closing `))` starting after `$((`, or -1 if malformed or actually a subshell
// inside `$(...)` like `$((cmd); cmd2)`.
func arithCloseIndex(s string, start int) int {
	var subDQ []bool
	var quote byte
	for i := start; i < len(s); i++ {
		c := s[i]
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			}
			continue
		}
		if c == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if quote == '"' {
			if c == '"' {
				quote = 0
			} else if c == '$' && i+1 < len(s) && s[i+1] == '(' {
				subDQ = append(subDQ, true)
				quote = 0
				i++
			} else if c == '`' {
				end := strings.IndexByte(s[i+1:], '`')
				if end < 0 {
					return -1
				}
				i += end + 1
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case '`':
			end := strings.IndexByte(s[i+1:], '`')
			if end < 0 {
				return -1
			}
			i += end + 1
		case '(':
			subDQ = append(subDQ, false)
		case ')':
			if len(subDQ) > 0 {
				if subDQ[len(subDQ)-1] {
					quote = '"'
				}
				subDQ = subDQ[:len(subDQ)-1]
			} else if i+1 < len(s) && s[i+1] == ')' {
				return i
			} else {
				return -1
			}
		}
	}
	return -1
}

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
	type caseFrame struct {
		state    int
		subDepth int
	}
	type subFrame struct {
		kind       byte
		parenDepth int
		fromDQ     bool
	}
	var caseStack []caseFrame
	var subStack []subFrame

	topState := func() int {
		if len(caseStack) == 0 || caseStack[len(caseStack)-1].subDepth != len(subStack) {
			return caseStateNone
		}
		return caseStack[len(caseStack)-1].state
	}
	setTopState := func(st int) {
		if len(caseStack) > 0 && caseStack[len(caseStack)-1].subDepth == len(subStack) {
			caseStack[len(caseStack)-1].state = st
		}
	}
	popCase := func() {
		if len(caseStack) > 0 && caseStack[len(caseStack)-1].subDepth == len(subStack) {
			caseStack = caseStack[:len(caseStack)-1]
		}
	}

	flush := func() {
		seg := strings.TrimSpace(trailingParenRe.ReplaceAllString(cur.String(), ""))
		cur.Reset()
		if seg == "" {
			return
		}
		if seg == "esac" && topState() != caseStateNone {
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
		inArith := len(subStack) > 0 && subStack[len(subStack)-1].kind == 'a'
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			}
			if !inArith {
				cur.WriteByte(c)
			}
			continue
		}
		if c == '\\' && i+1 < len(s) {
			if !inArith {
				cur.WriteByte(c)
				cur.WriteByte(next)
			}
			i++
			continue
		}
		if quote == '"' {
			switch {
			case c == '"':
				quote = 0
				if !inArith {
					cur.WriteByte(c)
				}
			case c == '$' && next == '(':
				if i+2 < len(s) && s[i+2] == '(' && arithCloseIndex(s, i+3) >= 0 {
					quote = 0
					subStack = append(subStack, subFrame{kind: 'a', fromDQ: true})
					i += 2
					continue
				}
				if topState() == caseStateInPattern {
					popCase()
				}
				flush()
				quote = 0
				subStack = append(subStack, subFrame{kind: '(', parenDepth: 1, fromDQ: true})
				atSegStart = true
				i++
			case c == '`':
				if topState() == caseStateInPattern {
					popCase()
				}
				flush()
				quote = 0
				subStack = append(subStack, subFrame{kind: '`', fromDQ: true})
				atSegStart = true
			default:
				if !inArith {
					cur.WriteByte(c)
				}
			}
			continue
		}
		if inArith {
			topA := &subStack[len(subStack)-1]
			switch {
			case c == '\'' || c == '"':
				quote = c
			case c == '$' && next == '(':
				if i+2 < len(s) && s[i+2] == '(' && arithCloseIndex(s, i+3) >= 0 {
					subStack = append(subStack, subFrame{kind: 'a'})
					i += 2
				} else {
					flush()
					subStack = append(subStack, subFrame{kind: '(', parenDepth: 1})
					atSegStart = true
					i++
				}
			case c == '`':
				flush()
				subStack = append(subStack, subFrame{kind: '`'})
				atSegStart = true
			case c == '(':
				topA.parenDepth++
			case c == ')':
				if topA.parenDepth > 0 {
					topA.parenDepth--
				} else if next == ')' {
					fromDQ := topA.fromDQ
					subStack = subStack[:len(subStack)-1]
					if fromDQ {
						quote = '"'
					}
					i++
				}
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
				setTopState(caseStateScanWord)
				atSegStart = false
				i--
				continue
			}
			setTopState(caseStateExpectIn)
			i = nextIdx - 1
			continue
		}
		if st == caseStateScanWord {
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ';' {
				cur.Reset()
				setTopState(caseStateExpectIn)
				continue
			}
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
				flush()
				subStack = append(subStack, subFrame{kind: '`'})
				atSegStart = true
			case c == '$' && next == '(':
				if i+2 < len(s) && s[i+2] == '(' && arithCloseIndex(s, i+3) >= 0 {
					subStack = append(subStack, subFrame{kind: 'a'})
					i += 2
				} else {
					flush()
					subStack = append(subStack, subFrame{kind: '(', parenDepth: 1})
					atSegStart = true
					i++
				}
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

		// Normal mode, caseStateScanWord, or caseStateInBody.
		if atSegStart && (c == ' ' || c == '\t' || c == '\r') {
			cur.WriteByte(c)
			continue
		}
		if atSegStart && c == '(' && strings.TrimSpace(cur.String()) == "" && isSubshellBoundary(s, i) {
			if len(subStack) > 0 && subStack[len(subStack)-1].kind == '(' {
				subStack[len(subStack)-1].parenDepth++
			}
			continue
		}
		if atSegStart && st != caseStateScanWord {
			if w, nextIdx, ok := readBareWord(i); ok {
				if w == "case" {
					cur.Reset()
					caseStack = append(caseStack, caseFrame{state: caseStateExpectWord, subDepth: len(subStack)})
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
		case c == '$' && next == '(':
			if i+2 < len(s) && s[i+2] == '(' && arithCloseIndex(s, i+3) >= 0 {
				subStack = append(subStack, subFrame{kind: 'a'})
				i += 2
			} else {
				flush()
				subStack = append(subStack, subFrame{kind: '(', parenDepth: 1})
				atSegStart = true
				i++
			}
		case c == '(':
			if len(subStack) > 0 && subStack[len(subStack)-1].kind == '(' {
				subStack[len(subStack)-1].parenDepth++
			}
			cur.WriteByte(c)
		case c == ')':
			if len(subStack) > 0 && subStack[len(subStack)-1].kind == '(' {
				top := &subStack[len(subStack)-1]
				top.parenDepth--
				if top.parenDepth == 0 {
					fromDQ := top.fromDQ
					subStack = subStack[:len(subStack)-1]
					flush()
					if fromDQ {
						quote = '"'
					}
					atSegStart = !fromDQ
					continue
				}
			}
			cur.WriteByte(c)
		case c == '&' && next == '&', c == '|' && next == '|':
			flush()
			atSegStart = true
			i++
		case c == '|' && next == '&':
			flush()
			atSegStart = true
			i++
		case c == '`':
			if len(subStack) > 0 && subStack[len(subStack)-1].kind == '`' {
				fromDQ := subStack[len(subStack)-1].fromDQ
				subStack = subStack[:len(subStack)-1]
				flush()
				if fromDQ {
					quote = '"'
				}
				atSegStart = !fromDQ
				continue
			}
			flush()
			subStack = append(subStack, subFrame{kind: '`'})
			atSegStart = true
		case c == '|', c == ';', c == '\n':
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
