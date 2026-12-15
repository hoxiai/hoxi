package shellpolicy

import (
	"path/filepath"
	"strings"
)

// Structural shell-syntax isolation for quoted non-shell heredocs.
// Mirrors web/src/policy/quoted-heredoc-syntax.js.
//
// Content/regex scans (secrets, protected paths, destructive keywords, BASH_ENV)
// always continue to scan full `destructiveScanForms(cmd)` with unverified
// heredoc bodies intact. Shell-syntax analyzers (brace expansion, glob command
// words, subshell/segment structural checks) scan `shellSyntaxScanForms(cmd, forms)`,
// which strips only top-level quoted heredoc bodies owned by a known non-shell
// interpreter/query tool (or a non-piped cat/tee) when the entire command
// contains no shell executor, before line-continuation joining and
// process-substitution extraction.

var (
	nonShellHeredocTools = setOf(
		"nodejs", "deno", "bun", "tsx", "ts-node", "lua", "rscript",
		"jq", "sqlite3", "psql", "mysql", "bc", "esbuild",
	)
	nonShellHeredocKeywords = setOf(
		"while", "until", "do", "done", "if", "then", "else", "elif", "fi", "!",
	)
	possibleShellExecutors = setOf(
		"sh", "bash", "zsh", "dash", "ksh", "mksh", "yash", "fish", "csh", "tcsh",
		"eval", "exec", "source", ".", "xargs", "sandbox-exec", "osascript",
		"sudo", "doas", "su", "ssh", "parallel", "pwsh", "powershell",
		"watch", "script", "env",
		"function", "coproc", "builtin", "trap", "alias", "case", "select",
		"awk", "gawk", "mawk", "nawk", "make", "gmake",
		"expect", "tclsh", "wish", "crontab", "at", "batch", "screen", "tmux",
	)
	unsafeShellExecEnvNames = setOf(
		"ENV", "BASH_ENV", "FPATH", "ZDOTDIR", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "IFS",
	)
	envDeclBuiltins = setOf(
		"export", "declare", "typeset", "local", "readonly",
	)
)

type nonShellHeredocChunk struct {
	header     string
	rawLines   []string
	ownerStart int
	strip      bool
}

type quotedHeredocLineScan struct {
	line         string
	markers      []roHeredocMarker
	lineCont     bool
	endsWithPipe bool
	hasToken     bool
}

const (
	heredocOwnerNone = iota
	heredocOwnerDirect
	heredocOwnerSSH
	heredocOwnerFile
	heredocOwnerSafeFile
)

// shellSyntaxScanForms returns command-level scan forms with quoted non-shell
// heredoc bodies removed before line-continuation joining and
// process-substitution extraction, without inline-script data literals.
func shellSyntaxScanForms(cmd string) []string {
	raw := strings.TrimSpace(unwrapSandboxCommand(cmd))
	baseForms := shellCommandScanForms(cmd)
	if !strings.Contains(raw, "<<") {
		return baseForms
	}
	if stripped, ok := stripNonShellQuotedHeredocs(raw); ok {
		return shellCommandScanForms(stripped)
	}
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	if outer, ok := stripLiteralHeredocsWith(norm, true); ok && outer != norm {
		out := make([]string, 0, len(baseForms)+2)
		out = append(out, baseForms...)
		out = append(out, shellCommandScanForms(outer)...)
		return out
	}
	return baseForms
}

// stripNonShellQuotedHeredocs strips top-level quoted heredoc bodies whose
// owning command is a known non-shell interpreter/query tool (or a non-piped
// cat/tee) when the command contains no shell executor. Unquoted heredocs,
// shell heredocs (`sh`/`bash`/...), line-continued or malformed headers,
// non-system executable paths, and commands with any shell executor are
// preserved fail-closed.
func stripNonShellQuotedHeredocs(s string) (string, bool) {
	if !strings.Contains(s, "<<") {
		return s, false
	}
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	chunks := make([]nonShellHeredocChunk, 0, len(lines))
	state := &heredocScan{}
	anyStrip, hasDirectHeredoc, hasFileHeredoc, hasUnsafeFileHeredoc, hasSSHHeredoc := false, false, false, false, false
	prevLineCont := false
	prevDanglingPipe := false
	for i := 0; i < len(lines); i++ {
		rawLine := lines[i]
		taken, ok := scanQuotedHeredocLine(rawLine, state)
		if !ok {
			return s, false
		}
		if len(taken.markers) == 0 {
			chunks = append(chunks, nonShellHeredocChunk{rawLines: []string{rawLine}})
			prevLineCont = taken.lineCont
			if taken.hasToken {
				prevDanglingPipe = taken.endsWithPipe
			}
			continue
		}
		if prevLineCont || taken.lineCont || len(taken.markers) != 1 || len(state.outer) != 0 || state.quote != 0 {
			return s, false
		}
		m := taken.markers[0]
		rawLines := []string{rawLine}
		found := false
		for i+1 < len(lines) {
			i++
			rawLines = append(rawLines, lines[i])
			cmp := lines[i]
			if m.dash {
				cmp = strings.TrimLeft(cmp, "\t")
			}
			if cmp == m.word {
				found = true
				break
			}
		}
		if !found {
			return s, false
		}
		owner, ownerStart := heredocOwnerNone, 0
		if m.quoted {
			owner, ownerStart = nonShellQuotedHeredocOwner(taken.line, m.outPos, prevDanglingPipe, norm)
		}
		prevLineCont = false
		prevDanglingPipe = taken.endsWithPipe
		if owner == heredocOwnerNone {
			chunks = append(chunks, nonShellHeredocChunk{rawLines: rawLines})
			continue
		}
		switch owner {
		case heredocOwnerDirect:
			hasDirectHeredoc = true
		case heredocOwnerFile:
			hasFileHeredoc = true
			hasUnsafeFileHeredoc = true
		case heredocOwnerSafeFile:
			hasFileHeredoc = true
		case heredocOwnerSSH:
			hasSSHHeredoc = true
		}
		chunks = append(chunks, nonShellHeredocChunk{
			header:     taken.line,
			rawLines:   rawLines,
			ownerStart: ownerStart,
			strip:      true,
		})
		anyStrip = true
	}
	if state.quote != 0 || len(state.outer) != 0 || !anyStrip {
		return s, false
	}
	cand := make([]string, 0, len(lines))
	firstStripOffset := -1
	offset := 0
	for _, ch := range chunks {
		if ch.strip {
			if firstStripOffset < 0 {
				firstStripOffset = offset + ch.ownerStart
			}
			cand = append(cand, ch.header)
			offset += len(ch.header) + 1
		} else {
			cand = append(cand, ch.rawLines...)
			for _, rl := range ch.rawLines {
				offset += len(rl) + 1
			}
		}
	}
	joined := strings.Join(cand, "\n")
	allowSafeSSH := !hasFileHeredoc && hasSSHHeredoc
	if !hasFileHeredoc && firstStripOffset > 0 && !hasShellLoopKeyword(joined) {
		if hasPossibleShellExecutorWith(joined[:firstStripOffset], 0, true, false, false, norm) ||
			hasPossibleShellExecutorWith(joined[firstStripOffset:], 0, false, allowSafeSSH, false, norm) {
			return s, false
		}
		return joined, true
	}
	allowFileScriptExec := hasFileHeredoc && !hasUnsafeFileHeredoc && !hasDirectHeredoc && !hasSSHHeredoc && !hasShellLoopKeyword(joined)
	if hasPossibleShellExecutorWith(joined, 0, false, allowSafeSSH, allowFileScriptExec, norm) {
		return s, false
	}
	return joined, true
}

func scanQuotedHeredocLine(rawLine string, st *heredocScan) (quotedHeredocLineScan, bool) {
	var out strings.Builder
	var markers []roHeredocMarker
	lineCont := false
	endsWithPipe := false
	hasToken := false
	for i := 0; i < len(rawLine); i++ {
		c := rawLine[i]
		switch {
		case st.quote == '\'':
			hasToken = true
			if c == '\'' {
				st.quote = 0
			}
		case c == '$' && i+1 < len(rawLine) && rawLine[i+1] == '(':
			hasToken = true
			if len(st.outer) == 0 {
				endsWithPipe = false
			}
			st.outer = append(st.outer, st.quote)
			st.quote = 0
			out.WriteByte(c)
			i++
			c = rawLine[i]
		case st.quote == '"':
			hasToken = true
			if c == '\\' {
				if i+1 < len(rawLine) {
					out.WriteByte(c)
					i++
					c = rawLine[i]
				} else {
					lineCont = true
				}
			} else if c == '`' {
				return quotedHeredocLineScan{}, false
			} else if c == '"' {
				st.quote = 0
			}
		case c == '`':
			return quotedHeredocLineScan{}, false
		case c == '\\':
			hasToken = true
			if len(st.outer) == 0 {
				endsWithPipe = false
			}
			if i+1 < len(rawLine) {
				out.WriteByte(c)
				i++
				c = rawLine[i]
			} else {
				lineCont = true
			}
		case c == '(' && len(st.outer) > 0:
			hasToken = true
			st.outer = append(st.outer, 0)
		case c == ')' && len(st.outer) > 0:
			hasToken = true
			st.quote = st.outer[len(st.outer)-1]
			st.outer = st.outer[:len(st.outer)-1]
		case c == '\'' || c == '"':
			hasToken = true
			if len(st.outer) == 0 {
				endsWithPipe = false
			}
			st.quote = c
		case c == '#' && len(st.outer) == 0 && (i == 0 || strings.IndexByte(" \t\r\n;&|()", rawLine[i-1]) >= 0):
			return quotedHeredocLineScan{
				line:         out.String(),
				markers:      markers,
				lineCont:     false,
				endsWithPipe: endsWithPipe,
				hasToken:     hasToken,
			}, true
		case c == '|' && len(st.outer) == 0:
			hasToken = true
			if i+1 < len(rawLine) && rawLine[i+1] == '|' {
				endsWithPipe = false
				out.WriteString("||")
				i++
				continue
			}
			if i+1 < len(rawLine) && rawLine[i+1] == '&' {
				endsWithPipe = true
				out.WriteString("|&")
				i++
				continue
			}
			endsWithPipe = true
		case c == '<' && i+1 < len(rawLine) && rawLine[i+1] == '<':
			hasToken = true
			if len(st.outer) == 0 {
				endsWithPipe = false
			}
			if i+2 < len(rawLine) && rawLine[i+2] == '<' {
				out.WriteString("<<<")
				i += 2
				continue
			}
			j := i + 2
			m := roHeredocMarker{outPos: out.Len()}
			if j < len(rawLine) && rawLine[j] == '-' {
				m.dash = true
				j++
			}
			for j < len(rawLine) && (rawLine[j] == ' ' || rawLine[j] == '\t') {
				j++
			}
			if j < len(rawLine) && (rawLine[j] == '\'' || rawLine[j] == '"') {
				q := rawLine[j]
				end := strings.IndexByte(rawLine[j+1:], q)
				if end < 0 {
					return quotedHeredocLineScan{}, false
				}
				m.word = rawLine[j+1 : j+1+end]
				m.quoted = true
				j += end + 2
				if j < len(rawLine) && !isWordBoundary(rawLine[j]) {
					return quotedHeredocLineScan{}, false
				}
			} else {
				if j < len(rawLine) && rawLine[j] == '\\' {
					m.quoted = true
					j++
				}
				start := j
				for j < len(rawLine) && !isWordBoundary(rawLine[j]) {
					j++
				}
				m.word = rawLine[start:j]
			}
			if m.word == "" || !shellVarNameRe.MatchString(strings.ReplaceAll(m.word, "-", "_")) {
				return quotedHeredocLineScan{}, false
			}
			markers = append(markers, m)
			out.WriteByte(' ')
			i = j - 1
			continue
		default:
			if c != ' ' && c != '\t' {
				hasToken = true
				if len(st.outer) == 0 {
					endsWithPipe = false
				}
			}
		}
		out.WriteByte(c)
	}
	return quotedHeredocLineScan{
		line:         out.String(),
		markers:      markers,
		lineCont:     lineCont,
		endsWithPipe: endsWithPipe,
		hasToken:     hasToken,
	}, true
}

func nonShellQuotedHeredocOwner(line string, outPos int, initialPipedIn bool, fullSrc string) (int, int) {
	var quote byte
	parenDepth := 0
	segStart := 0
	pipedIn := initialPipedIn
	lastOpBinary := false
	ownerFound := false
	ownerSeg := ""
	ownerSegStart := 0
	ownerPipedIn := false
	ownerPipedOut := false
	endIdx := len(line)
	for i := 0; i < len(line); i++ {
		c := line[i]
		next := byte(0)
		if i+1 < len(line) {
			next = line[i+1]
		}
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			}
			continue
		}
		if c == '\\' && i+1 < len(line) {
			i++
			continue
		}
		if quote == '"' {
			if c == '"' {
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			continue
		}
		if c == '(' {
			parenDepth++
			continue
		}
		if c == ')' {
			if parenDepth > 0 {
				parenDepth--
			}
			continue
		}
		if parenDepth > 0 {
			if i == outPos {
				return heredocOwnerNone, 0
			}
			continue
		}
		if c == '#' && (i == 0 || strings.IndexByte(" \t\r\n;&|()", line[i-1]) >= 0) {
			endIdx = i
			break
		}
		sepLen, nextPipe, isBinary := 0, false, false
		if (c == '&' && next == '&') || (c == '|' && next == '|') || (c == '|' && next == '&') {
			sepLen = 2
			nextPipe = c == '|' && next == '&'
			isBinary = true
		} else if c == ';' || c == '\n' {
			sepLen = 1
		} else if c == '|' {
			sepLen = 1
			nextPipe = true
			isBinary = true
		} else if c == '&' && (i == 0 || line[i-1] != '>') && next != '>' {
			sepLen = 1
		}
		if sepLen > 0 {
			if !ownerFound && outPos >= segStart && outPos <= i {
				ownerFound = true
				ownerSeg = line[segStart:i]
				ownerSegStart = segStart
				ownerPipedIn = pipedIn
				ownerPipedOut = nextPipe
			}
			pipedIn = nextPipe
			lastOpBinary = isBinary
			i += sepLen - 1
			segStart = i + 1
		}
	}
	if quote != 0 || parenDepth != 0 {
		return heredocOwnerNone, 0
	}
	if lastOpBinary && strings.TrimSpace(line[segStart:endIdx]) == "" {
		return heredocOwnerNone, 0
	}
	if !ownerFound && outPos >= segStart && outPos <= endIdx {
		ownerFound = true
		ownerSeg = line[segStart:endIdx]
		ownerSegStart = segStart
		ownerPipedIn = pipedIn
		ownerPipedOut = false
	}
	if !ownerFound {
		return heredocOwnerNone, 0
	}
	return classifyNonShellHeredocSegment(ownerSeg, ownerPipedIn, ownerPipedOut, fullSrc), ownerSegStart
}

func classifyNonShellHeredocSegment(rawSeg string, pipedIn, pipedOut bool, fullSrc string) int {
	seg := strings.TrimSpace(rawSeg)
	if seg == "" || pipedIn {
		return heredocOwnerNone
	}
	if strings.Contains(seg, "$(") {
		unpacked := extractProcessSubstitutions(seg)
		if unpacked == seg || hasUnquotedCommandOrProcSub(unpacked) {
			return heredocOwnerNone
		}
		if nl := strings.IndexByte(unpacked, '\n'); nl >= 0 {
			seg = strings.TrimSpace(unpacked[:nl])
		}
	}
	spans := scanShellWordSpans(seg)
	if len(spans) == 0 {
		return heredocOwnerNone
	}
	idx := 0
	for idx < len(spans) {
		rawTok := seg[spans[idx].start:spans[idx].end]
		if !strings.ContainsAny(rawTok, "'\"\\") && nonShellHeredocKeywords[spans[idx].word] {
			idx++
			continue
		}
		break
	}
	for idx < len(spans) && envVarAssignmentWordRe.MatchString(seg[spans[idx].start:spans[idx].end]) {
		if isUnsafeExecEnvAssignment(spans[idx].word) {
			return heredocOwnerNone
		}
		idx++
	}
	if idx >= len(spans) {
		return heredocOwnerNone
	}
	words := make([]string, len(spans)-idx)
	for k := idx; k < len(spans); k++ {
		words[k-idx] = spans[k].word
	}
	rem, consumed, lookupOnly, ok := unwrapSafeExecPrefixes(words, fullSrc)
	if !ok || lookupOnly || len(rem) == 0 {
		return heredocOwnerNone
	}
	for k := idx; k < idx+consumed; k++ {
		rt := seg[spans[k].start:spans[k].end]
		if !envVarAssignmentWordRe.MatchString(rt) && strings.ContainsAny(rt, "'\"\\<>$`*?[{()|&;") {
			return heredocOwnerNone
		}
	}
	cmdIdx := idx + consumed
	rawCmd := seg[spans[cmdIdx].start:spans[cmdIdx].end]
	if !strings.ContainsAny(rawCmd, "'\"\\<>$`*?[{()|&;") && !pipedOut &&
		(isSafeLocalEsbuildPath(spans[cmdIdx].word) || isSafeLocalVenvPythonPath(spans[cmdIdx].word, fullSrc)) {
		return heredocOwnerDirect
	}
	if strings.ContainsAny(rawCmd, "'\"\\<>$`*?[{()|&;") || isNonSystemPathExecutable(spans[cmdIdx].word) {
		return heredocOwnerNone
	}
	base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(spans[cmdIdx].word)))
	_, isInline := inlineScriptTool(base)
	if isInline || nonShellHeredocTools[base] {
		return heredocOwnerDirect
	}
	if base == "ssh" && !pipedOut && isSafeQuotedHeredocSSHWords(rem, fullSrc) {
		return heredocOwnerSSH
	}
	if (base == "cat" || base == "tee") && !pipedOut {
		if isSafeNonShellFileHeredocSegment(base, rem) {
			return heredocOwnerSafeFile
		}
		return heredocOwnerFile
	}
	return heredocOwnerNone
}

func unwrapSafeExecPrefixes(words []string, fullSrc string) (cmd []string, consumed int, lookupOnly, ok bool) {
	origLen := len(words)
	for len(words) > 0 {
		if isNonSystemPathExecutable(words[0]) {
			if isSafeLocalEsbuildPath(words[0]) || isSafeLocalVenvPythonPath(words[0], fullSrc) {
				return words, origLen - len(words), false, true
			}
			return words, origLen - len(words), false, false
		}
		base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(words[0])))
		switch base {
		case "exec":
			return words, origLen - len(words), false, false
		case "timeout", "gtimeout":
			if len(words) == 2 && (words[1] == "--help" || words[1] == "--version") {
				return words, origLen - len(words), true, true
			}
			end, tok := timeoutPrefixLength(words)
			if !tok {
				return words, origLen - len(words), false, false
			}
			words = words[end:]
		case "time":
			words = words[1:]
			for len(words) > 0 {
				if words[0] == "-p" {
					words = words[1:]
					continue
				}
				if words[0] == "--" {
					words = words[1:]
					break
				}
				if strings.HasPrefix(words[0], "-") {
					return words, origLen - len(words), false, false
				}
				break
			}
		case "nohup":
			words = words[1:]
			if len(words) > 0 && words[0] == "--" {
				words = words[1:]
			} else if len(words) > 0 && strings.HasPrefix(words[0], "-") {
				return words, origLen - len(words), false, false
			}
		case "command":
			if len(words) >= 2 && (words[1] == "-v" || words[1] == "-V") {
				return words, origLen - len(words), true, true
			}
			words = words[1:]
			for len(words) > 0 {
				if words[0] == "-p" {
					words = words[1:]
					continue
				}
				if words[0] == "--" {
					words = words[1:]
					break
				}
				if strings.HasPrefix(words[0], "-") {
					return words, origLen - len(words), false, false
				}
				break
			}
		case "env":
			k := 1
			for k < len(words) {
				w := words[k]
				switch {
				case w == "--":
					k++
					goto doneEnv
				case envVarAssignmentWordRe.MatchString(w):
					if isUnsafeExecEnvAssignment(w) {
						return words, origLen - len(words), false, false
					}
					k++
				case w == "-i", w == "-", w == "--ignore-environment", w == "-0",
					strings.HasPrefix(w, "--unset=") && shellVarNameRe.MatchString(strings.TrimPrefix(w, "--unset=")),
					strings.HasPrefix(w, "--chdir="):
					k++
				case (w == "-u" || w == "--unset") && k+1 < len(words) && shellVarNameRe.MatchString(words[k+1]):
					k += 2
				case (w == "-C" || w == "--chdir") && k+1 < len(words):
					k += 2
				case strings.HasPrefix(w, "-"):
					return words, origLen - len(words), false, false
				default:
					goto doneEnv
				}
			}
		doneEnv:
			if k >= len(words) {
				return words, origLen - len(words), false, false
			}
			words = words[k:]
		default:
			if strings.HasPrefix(words[0], "-") {
				return words, origLen - len(words), false, false
			}
			return words, origLen - len(words), false, true
		}
	}
	return words, origLen - len(words), false, true
}

func hasUnquotedChar(s string, target byte) bool {
	var quote byte
	for i := 0; i < len(s); i++ {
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
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			continue
		}
		if c == target {
			return true
		}
	}
	return false
}

func hasPossibleShellExecutor(s string, depth int) bool {
	return hasPossibleShellExecutorWith(s, depth, false, false, false, s)
}

func hasPossibleShellExecutorWith(s string, depth int, allowExternalExec, allowSafeSSH, allowFileScriptExec bool, fullSrc string) bool {
	if depth > 4 || hasUnquotedBacktick(s) {
		return true
	}
	joined := joinLineContinuations(s)
	if unpacked := extractProcessSubstitutions(joined); unpacked != joined {
		joined = unpacked
	}
	if hasUnquotedCommandOrProcSub(joined) {
		return true
	}
	spans, ok := findSubshellSpans(joined)
	if !ok {
		return true
	}
	if len(spans) > 0 {
		for _, sp := range spans {
			if (sp[0] > 0 && joined[sp[0]-1] != '=' && !isWordBoundary(joined[sp[0]-1])) ||
				(strings.TrimSpace(joined[sp[0]+1:sp[1]]) == "" && (sp[0] == 0 || joined[sp[0]-1] != '=')) {
				return true
			}
			if hasPossibleShellExecutorWith(joined[sp[0]+1:sp[1]], depth+1, allowExternalExec, allowSafeSSH, allowFileScriptExec, fullSrc) {
				return true
			}
		}
		joined = eraseSubshells(joined)
	}
	segs, pipedIn := splitCommandChainWithPipes(joined)
	for i, seg := range segs {
		wordSpans := scanShellWordSpans(seg)
		if strings.TrimSpace(seg) != "" && wordSpans == nil {
			return true
		}
		for _, sp := range wordSpans {
			if seg[sp.start:sp.end] == "{" {
				return true
			}
		}
		words := stripShellKeywords(shellWords(seg))
		for len(words) > 0 && (envVarAssignmentWordRe.MatchString(words[0]) || isUnsafeExecEnvAssignment(words[0])) {
			if isUnsafeExecEnvAssignment(words[0]) {
				return true
			}
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		unwrapped, _, lookupOnly, unwrapOK := unwrapSafeExecPrefixes(words, fullSrc)
		if !unwrapOK {
			if allowExternalExec && isNonSystemPathExecutable(words[0]) && !strings.ContainsAny(words[0], "$*?[{(`\\") {
				continue
			}
			return true
		}
		if lookupOnly || len(unwrapped) == 0 {
			continue
		}
		words = unwrapped
		if words[0] != "[" && words[0] != "[[" && strings.ContainsAny(words[0], "$*?[{(`\\") {
			return true
		}
		base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(words[0])))
		if base == "esbuild" && isSafeLocalEsbuildPath(words[0]) && !pipedIn[i] {
			continue
		}
		if isSafeLocalVenvPythonPath(words[0], fullSrc) && !pipedIn[i] && !hasUnquotedChar(seg, '<') &&
			(!isPossibleScriptFileExec(base, words[1:]) || (allowFileScriptExec && isSafeFileHeredocScriptExec(base, words[1:]))) {
			continue
		}
		if base == "find" {
			if isUnsafeFindHeredocArgs(words[1:]) {
				return true
			}
			continue
		}
		if base == "ssh" && allowSafeSSH && !pipedIn[i] && isSafeQuotedHeredocSSHWords(words, fullSrc) {
			continue
		}
		if (base == "." || base == "source") && allowExternalExec && isSafeHeredocSourceArgs(words[1:]) {
			continue
		}
		if base == "trap" && isSafeHeredocCleanupTrap(words[1:], func(body string) bool {
			return !hasPossibleShellExecutorWith(body, depth+1, false, false, false, fullSrc)
		}) {
			continue
		}
		if possibleShellExecutors[base] || (!allowExternalExec && isNonSystemPathExecutable(words[0])) {
			return true
		}
		if envDeclBuiltins[base] {
			for _, arg := range words[1:] {
				if isUnsafeExecEnvAssignment(arg) {
					return true
				}
			}
		}
		if base == "git" && hasGitConfigExecFlag(words[1:]) {
			return true
		}
		_, isInline := inlineScriptTool(base)
		if (isInline || trustedScriptRunners[base] || base == "nodejs" || base == "rscript") &&
			(pipedIn[i] || hasUnquotedChar(seg, '<') || (!allowExternalExec && isPossibleScriptFileExec(base, words[1:]) && !(allowFileScriptExec && isSafeFileHeredocScriptExec(base, words[1:])))) {
			return true
		}
	}
	return false
}
