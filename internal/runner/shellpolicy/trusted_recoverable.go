package shellpolicy

import (
	"path/filepath"
	"regexp"
	"strings"
)

var homebrewCellarBinRe = regexp.MustCompile(`^/(?:opt/homebrew|usr/local)/Cellar/[A-Za-z0-9._@+-]+/[A-Za-z0-9._+-]+(?:/libexec)?/bin/[A-Za-z0-9._+-]+$`)

// trustedWorkspaceScope returns the directory where Full Trust may auto-approve
// workspace-scoped deletions, chmod and git discards, plus whether wiping the
// directory root (`rm -rf *`) is allowed (isolated Hoxi worktrees only).
func trustedWorkspaceScope(worktree string) (workspaceDir string, allowRootWipe bool) {
	if isIsolatedWorktree(worktree) {
		return filepath.Clean(strings.TrimSpace(worktree)), true
	}
	return safeChmodDir(worktree), false
}

// trustedControllableRequest evaluates destructive-flagged shell requests in
// ApprovalModeTrusted ("Full Trust") mode. Explicit high-risk floors have
// already been checked by isTrustedExplicitHighRisk in decision.go. Unlike auto
// mode, Full Trust:
//   - allows verified workspace-scoped deletes, chmod and git discards in both
//     local sessions and isolated worktrees (root wipe `rm -rf *` stays
//     isolated-worktree-only);
//   - does not re-apply static opacity checks to non-destructive companion
//     segments when a routine complex script also cleans up /tmp or workspace
//     files; and
//   - masks lexer-verified non-destructive Python/Node scripts and quoted
//     non-executed `cat <<'EOF' > <safe-file>` heredocs so prose or string
//     literals mentioning words like `chmod` or `shutdown` do not false-alarm.
func trustedControllableRequest(item map[string]interface{}, worktree string) bool {
	if !isControllableShellItem(item) {
		return false
	}
	workspaceDir, allowRootWipe := trustedWorkspaceScope(worktree)
	candidates, ok := controllableCandidates(item, func(piece string) bool {
		return isTrustedControllableCommand(piece, workspaceDir, allowRootWipe)
	})
	if !ok {
		return false
	}
	for _, cmd := range candidates {
		if !isTrustedControllableCommand(cmd, workspaceDir, allowRootWipe) {
			return false
		}
	}
	return true
}

func isTrustedControllableCommand(command, workspaceDir string, allowRootWipe bool) bool {
	classes := map[string]bool{}
	if !trustedControllableClassesAt(command, workspaceDir, classes, 0) {
		return false
	}
	if !allowRootWipe && classes[recoverClassDirWipe] {
		return false
	}
	return true
}

func trustedControllableClassesAt(command, workspaceDir string, classes map[string]bool, depth int) bool {
	if depth > maxSubshellDepth || (depth == 0 && containsMktempPlaceholder(command)) {
		return false
	}
	command = joinLineContinuations(normalizeWindowsDrivePaths(command))
	if runsScriptNamedElsewhere(command) {
		return false
	}
	if strings.Contains(command, "<<") {
		stripped, ok := stripTrustedControllableHeredocs(command, workspaceDir)
		if !ok {
			return false
		}
		command = stripped
	}
	if !hasShellExecutorSegment(command) {
		command = maskInlineScriptsWith(command, grantableInlineCodeCategory)
	} else {
		command = maskReadOnlyInlineScripts(command)
	}
	command = maskRemoteSSHAndSCP(command)
	if depth == 0 {
		command = unwrapTopLevelSingleQuotedShellC(command, func(inner string) bool {
			innerClasses := map[string]bool{}
			if !recoverableCommandClassesAt(inner, workspaceDir, innerClasses, scriptTrustNone, depth+1) {
				return false
			}
			for class := range innerClasses {
				if class != recoverClassTempDelete && class != recoverClassSafeChmod {
					return false
				}
				classes[class] = true
			}
			return true
		})
	}
	spans, ok := findSubshellSpans(command)
	if !ok {
		return false
	}
	for _, sp := range spans {
		if !trustedControllableClassesAt(command[sp[0]+1:sp[1]], workspaceDir, classes, depth+1) {
			return false
		}
	}
	command = eraseSubshells(command)
	if expanded, status := concretizeLiterals(command); status == constApplied {
		command = expanded
	} else if status == constSecret {
		return false
	}
	if hasProtectedGitOutput(command) || hasUnquotedBacktick(command) {
		return false
	}
	// Replace $(...) and <(...) with placeholders and append inner commands as
	// separate lines BEFORE splitting, so `rm -rf build $(echo /etc)` keeps
	// `$__hoxi_cmdsub__` attached to `rm` and fails closed.
	command = extractProcessSubstitutions(command)
	if hasUnquotedCommandOrProcSub(command) {
		return false
	}
	segments, pipedIn := splitCommandChainWithPipes(command)
	if len(segments) == 0 {
		return false
	}
	cwd := workspaceDir
	hasSegment := false
	for i, rawSeg := range segments {
		seg := strings.TrimSpace(rawSeg)
		if seg == "" || strings.HasPrefix(seg, "#") {
			continue
		}
		rawWords := shellWords(seg)
		if len(rawWords) == 0 {
			continue
		}
		hasSegment = true
		controlSeg := isControlKeywordPrefix(rawWords[0])
		innerSeg := stripLeadingControlKeywords(seg)
		words := stripShellKeywords(rawWords)
		for len(words) > 0 && envVarAssignmentWordRe.MatchString(words[0]) {
			words = words[1:]
		}
		if len(words) == 0 {
			if isDestructiveCommandStrict(seg) {
				return false
			}
			continue
		}
		// Unwrap benign execution wrappers (time, nohup, command, env K=V, timeout)
		// before judging the underlying segment.
		unwrapped, lookupOnly, ok := unwrapCommandPrefixes(words)
		if !ok {
			if isDestructiveCommandStrict(seg) {
				return false
			}
			continue
		}
		if lookupOnly || len(unwrapped) == 0 {
			if isDestructiveCommandStrict(seg) {
				return false
			}
			continue
		}
		base := filepath.Base(normalizeAbsoluteTool(unwrapped[0]))
		switch {
		case base == "cd" || base == "pushd" || base == "popd":
			if isDestructiveCommandStrict(innerSeg) {
				return false
			}
			if base == "cd" && !controlSeg && cwd != "" && workspaceDir != "" {
				if nextCWD, ok := advanceScopedCD(innerSeg, cwd, workspaceDir); ok && pathWithin(workspaceDir, nextCWD) && !isProtectedWorktreePath(workspaceDir, nextCWD) {
					cwd = nextCWD
					continue
				}
			}
			cwd = ""
			continue
		case base == "ssh":
			if isSafeRemoteSSHSegment(innerSeg) {
				continue
			}
			if !isDestructiveCommandStrict(innerSeg) && !isOpaqueShellCommandWith(innerSeg, cwd, scriptTrustFull) {
				continue
			}
			return false
		case dataArgInterpreters[base]:
			if !isDestructiveCommandStrict(innerSeg) && !isOpaqueShellCommandWith(innerSeg, cwd, scriptTrustFull) {
				continue
			}
			return false
		}
		if !isDestructiveCommandStrict(innerSeg) {
			continue
		}
		if pipedIn[i] {
			return false
		}
		if strings.ContainsAny(innerSeg, "$\\") || hasUnsafeShellSyntax(trustedGlobReplacer.Replace(innerSeg)) {
			return false
		}
		if !isRecoverableSegmentIn(unwrapped, cwd, workspaceDir, classes) {
			return false
		}
	}
	return hasSegment
}

func isControlKeywordPrefix(w string) bool {
	switch w {
	case "if", "then", "else", "elif", "fi", "for", "while", "until", "do", "done", "case", "esac", "{", "}", "!":
		return true
	}
	return false
}

func stripLeadingControlKeywords(seg string) string {
	cur := strings.TrimSpace(seg)
	for {
		word, rest, ok := cutLeadingPlainWord(cur)
		if !ok || !isControlKeywordPrefix(word) {
			return cur
		}
		cur = strings.TrimSpace(rest)
	}
}

func cutLeadingPlainWord(s string) (word, rest string, ok bool) {
	if s == "" || s[0] == '\'' || s[0] == '"' || s[0] == '\\' {
		return "", s, false
	}
	i := 0
	for i < len(s) && s[i] != ' ' && s[i] != '\t' && s[i] != '\r' && s[i] != '\n' {
		i++
	}
	return s[:i], s[i:], i > 0
}

func stripTrustedControllableHeredocs(command, workspaceDir string) (string, bool) {
	cur := command
	if stripped, ok := stripInterpreterHeredocsWith(cur, grantableInlineCodeCategory); ok && !hasPossibleShellExecutor(stripped, 0) {
		cur = stripped
	} else if stripped, ok := stripReadOnlyInterpreterHeredocs(cur); ok && !hasPossibleShellExecutor(stripped, 0) {
		cur = stripped
	}
	if !strings.Contains(cur, "<<") {
		return cur, true
	}
	if stripped, ok := stripBenignHeredocs(cur); ok {
		return stripped, true
	}
	if stripped, ok := stripTrustedCatHeredocs(cur, workspaceDir); ok {
		return stripped, true
	}
	return command, false
}

// stripTrustedCatHeredocs strips quoted `cat <<'EOF' > <safe-file>` heredocs
// targeting a non-protected, non-secret workspace or /tmp path. If any heredoc
// body contains destructive patterns, no subsequent segment may execute code
// (only standalone `cat` or harmless inspection/git/temp-cleanup segments).
func stripTrustedCatHeredocs(s, workspaceDir string) (string, bool) {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	state := &heredocScan{}
	anyDestructiveBody := false
	strippedAny := false
	cwd := workspaceDir
	for i := 0; i < len(lines); i++ {
		line, markers, ok := takeHeredocMarkers(lines[i], state)
		if !ok {
			return s, false
		}
		out = append(out, line)
		segs, pipedIn := splitCommandChainWithPipes(line)
		if len(markers) > 0 {
			if len(markers) != 1 || len(state.outer) != 0 || state.quote != 0 || len(segs) == 0 {
				return s, false
			}
			lastIdx := len(segs) - 1
			for _, prevSeg := range segs[:lastIdx] {
				cwd = advanceTrustedSegCWD(prevSeg, cwd, workspaceDir)
			}
			if pipedIn[lastIdx] || !isTrustedCatHeredocTarget(segs[lastIdx], cwd, workspaceDir) {
				return s, false
			}
		} else {
			for _, seg := range segs {
				cwd = advanceTrustedSegCWD(seg, cwd, workspaceDir)
			}
		}
		for _, m := range markers {
			var body []string
			found := false
			for i+1 < len(lines) {
				i++
				cmp := lines[i]
				if m.dash {
					cmp = strings.TrimLeft(cmp, "\t")
				}
				if cmp == m.word {
					found = true
					break
				}
				body = append(body, lines[i])
			}
			if !found {
				return s, false
			}
			bodyText := strings.Join(body, "\n")
			if !m.quoted && strings.ContainsAny(bodyText, "$`\\") {
				return s, false
			}
			if isDestructiveCommand(bodyText) {
				anyDestructiveBody = true
			}
			strippedAny = true
		}
	}
	if !strippedAny {
		return s, false
	}
	stripped := strings.Join(out, "\n")
	if anyDestructiveBody {
		for _, seg := range splitCommandChain(stripped) {
			trimmed := strings.TrimSpace(seg)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			if isTrustedCatHeredocTarget(seg, workspaceDir, workspaceDir) {
				continue
			}
			if !isBenignTempConsumerSegment(seg) {
				return s, false
			}
		}
		return stripped, true
	}
	if hasShellExecutorSegment(stripped) {
		return s, false
	}
	return stripped, true
}

func advanceTrustedSegCWD(rawSeg, cwd, workspaceDir string) string {
	seg := strings.TrimSpace(rawSeg)
	if seg == "" || strings.HasPrefix(seg, "#") {
		return cwd
	}
	rawWords := shellWords(seg)
	if len(rawWords) == 0 {
		return cwd
	}
	controlSeg := isControlKeywordPrefix(rawWords[0])
	innerSeg := stripLeadingControlKeywords(seg)
	words := stripShellKeywords(rawWords)
	for len(words) > 0 && envVarAssignmentWordRe.MatchString(words[0]) {
		words = words[1:]
	}
	if len(words) == 0 {
		return cwd
	}
	unwrapped, lookupOnly, ok := unwrapCommandPrefixes(words)
	if !ok || lookupOnly || len(unwrapped) == 0 {
		return cwd
	}
	base := filepath.Base(normalizeAbsoluteTool(unwrapped[0]))
	if base != "cd" && base != "pushd" && base != "popd" {
		return cwd
	}
	if base == "cd" && !controlSeg && cwd != "" && workspaceDir != "" {
		if nextCWD, ok := advanceScopedCD(innerSeg, cwd, workspaceDir); ok && pathWithin(workspaceDir, nextCWD) && !isProtectedWorktreePath(workspaceDir, nextCWD) {
			return nextCWD
		}
	}
	return ""
}

func isTrustedCatHeredocTarget(seg, cwd, workspaceDir string) bool {
	if hasDollarExpansion(seg) || strings.ContainsAny(seg, "`*?[]~") {
		return false
	}
	rawWords := shellWords(seg)
	var expanded []string
	for _, w := range rawWords {
		if (strings.HasPrefix(w, ">>") || strings.HasPrefix(w, ">")) && len(w) > 1 && !strings.HasPrefix(w, ">&") {
			op := ">"
			if strings.HasPrefix(w, ">>") {
				op = ">>"
			}
			expanded = append(expanded, op, w[len(op):])
		} else {
			expanded = append(expanded, w)
		}
	}
	var words []string
	for i := 0; i < len(expanded); i++ {
		w := expanded[i]
		if devNullWordRe.MatchString(w) || dupStreamWordRe.MatchString(w) {
			continue
		}
		if redirectWordRe.MatchString(w) && i+1 < len(expanded) && expanded[i+1] == "/dev/null" {
			i++
			continue
		}
		words = append(words, w)
	}
	if len(words) != 3 || filepath.Base(normalizeAbsoluteTool(words[0])) != "cat" || (words[1] != ">" && words[1] != ">>") {
		return false
	}
	target := strings.TrimSpace(words[2])
	if target == "" || target == "/dev/null" || strings.ContainsAny(target, "*?[$`~<>") {
		return false
	}
	return allWorktreePathsIn([]string{target}, cwd, workspaceDir, map[string]bool{})
}

var (
	trustedShellExecutors = setOf("sh", "bash", "zsh", "dash", "ksh", "fish", "eval", "exec", "source", ".", "xargs", "sandbox-exec", "osascript")
	trustedScriptRunners  = setOf("deno", "bun", "tsx", "ts-node", "lua")
)

func hasShellExecutorSegment(s string) bool {
	for _, seg := range splitCommandChain(s) {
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
		if isNonSystemPathExecutable(words[0]) {
			return true
		}
		unwrapped, _, ok := unwrapCommandPrefixes(words)
		if !ok {
			return true
		}
		if len(unwrapped) > 0 {
			for _, pw := range words[:len(words)-len(unwrapped)] {
				if strings.ToLower(filepath.Base(normalizeAbsoluteTool(pw))) == "exec" || isNonSystemPathExecutable(pw) || isUnsafeExecEnvAssignment(pw) {
					return true
				}
			}
			words = unwrapped
		}
		base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(words[0])))
		if trustedShellExecutors[base] || isNonSystemPathExecutable(words[0]) || isScriptFileExecutorSegment(base, words[1:]) {
			return true
		}
	}
	return false
}

func isNonSystemPathExecutable(word string) bool {
	if !strings.ContainsAny(word, `/\`) {
		return false
	}
	if strings.HasPrefix(word, "/") {
		cleaned := filepath.Clean(word)
		if trustedToolDirs()[filepath.Dir(cleaned)] {
			return false
		}
		if !strings.Contains(word, "..") && homebrewCellarBinRe.MatchString(filepath.ToSlash(cleaned)) {
			return false
		}
		return true
	}
	return true
}

func isScriptFileExecutorSegment(base string, args []string) bool {
	if len(args) == 0 {
		return false
	}
	family, isInlineFamily := inlineScriptTool(base)
	if !isInlineFamily && !trustedScriptRunners[base] {
		return false
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == ">/dev/null" || a == "2>/dev/null" || a == "&>/dev/null" || a == "2>&1" || a == "1>&2" {
			continue
		}
		if (a == ">" || a == "2>" || a == "&>") && i+1 < len(args) && args[i+1] == "/dev/null" {
			i++
			continue
		}
		if a == "-" || a == "-v" || a == "-V" || a == "--version" || a == "-h" || a == "--help" {
			continue
		}
		if isInlineFamily && (family == "node" || family == "python" || family == "python3") {
			if _, _, attached := attachedInlineCode(family, a); attached || unattendedInlineFlag(family, a) {
				return false
			}
			if (family == "node" && isInlineSafeNodeFlag(a)) || (family != "node" && inlineSafePyFlags[a]) {
				continue
			}
		}
		return true
	}
	return false
}

func hasUnquotedBacktick(s string) bool {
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
			} else if c == '`' {
				return true
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
		} else if c == '`' {
			return true
		}
	}
	return false
}

func hasUnquotedCommandOrProcSub(s string) bool {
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
			} else if c == '$' && i+1 < len(s) && s[i+1] == '(' {
				return true
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
		} else if (c == '$' || c == '<' || c == '>') && i+1 < len(s) && s[i+1] == '(' {
			return true
		}
	}
	return false
}
