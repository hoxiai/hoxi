package shellpolicy

import (
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// Parsed checks for execution-controlling shell writes (`cp`/`mv`/`install`/
// `ln`/`rsync`/`tee`/`sed -i`), wrapped high-risk commands (`sh -c`/`eval`/
// `xargs`), and script-created-then-run chains. Mirrors
// web/src/policy/protected-shell-write.js.

var (
	protectedControlTargetRe = regexp.MustCompile(`(?i)(?:^|/)(?:\.(?:git/(?:hooks(?:/|$)|config$)|opencode(?:/|$)|claude(?:/|$)|agents(?:/|$)|hoxi/(?:skills|commands|agents|hooks|memory)(?:/|$)|vscode/settings\.json$|gemini/(?:settings|config/hooks)\.json$)|hoxi\.json$)`)
	wrappedPrivTokenRe       = regexp.MustCompile(`(?i)(?:^|[\s;&|('"` + "`" + `])(?:sudo|su|doas)(?:$|[\s;&|)'"` + "`" + `])`)
	wrappedPublishTokenRe    = regexp.MustCompile(`(?i)(?:^|[\s;&|('"` + "`" + `])(?:gh\s+(?:release\s+create|pr\s+merge)|(?:npm|pnpm|yarn|bun)\s+(?:-r\s+|--recursive\s+)?publish|cargo\s+publish|twine\s+upload|gem\s+push|docker\s+push|terraform\s+(?:apply|destroy)|kubectl\s+(?:apply|delete)|helm\s+(?:install|upgrade)|(?:\./)?scripts/ai-release\.sh)(?:$|[\s;&|)'"` + "`" + `])`)
	regexpGitPushInWrapped   = regexp.MustCompile(`(?i)(?:^|[\s;&|('"` + "`" + `])git(?:\s+-C\s+\S+|\s+-c\s+\S+|\s+--git-dir=\S+|\s+--work-tree=\S+)*\s+push(?:$|[\s;&|)'"` + "`" + `])`)

	cpValueFlags    = setOf("-t", "--target-directory", "-S", "--suffix", "--no-preserve", "--sparse")
	rsyncValueFlags = setOf(
		"-e", "--rsh", "--rsync-path", "--exclude", "--include", "--exclude-from", "--include-from",
		"-f", "--filter", "--chmod", "--chown", "--log-file", "--log-file-format", "--out-format",
		"--link-dest", "--compare-dest", "--copy-dest", "-T", "--temp-dir", "--bwlimit", "--max-size",
		"--min-size", "--timeout", "--contimeout", "--port", "--address", "--backup-dir", "--suffix",
		"--iconv", "--files-from", "--password-file", "--partial-dir", "--usermap", "--groupmap",
	)
	xargsSkipValueFlags = setOf(
		"-I", "-J", "-L", "-n", "-P", "-R", "-S", "-s", "-E", "-d", "-a",
		"--max-args", "--max-procs", "--delimiter", "--arg-file", "--replace",
		"--eof", "--max-lines", "--max-chars",
	)
	benignScriptMentionTools = setOf(
		"echo", "printf", "ls", "stat", "file", "test", "[", "[[",
		"head", "tail", "cat", "wc", "grep", "egrep", "fgrep", "rg", "diff", "cmp", "chmod",
	)
)

type wrappedHighRiskResult struct {
	privilege bool
	publish   bool
	gitPush   bool
}

func isProtectedControlPathTarget(raw string) bool {
	p := strings.TrimSpace(raw)
	if p == "" {
		return false
	}
	slash := strings.TrimRight(filepath.ToSlash(p), "/")
	if slash == "" {
		return false
	}
	return protectedControlTargetRe.MatchString(slash)
}

// isSafeCopySourcePath reports whether arg is a verified read-only source path
// that `cp` / `rsync` (without --remove-source-files) may read without
// triggering a protected-config write warning.
func isSafeCopySourcePath(raw string) bool {
	p := strings.TrimSpace(raw)
	if p == "" || strings.ContainsAny(p, "$`") {
		return false
	}
	if isGlobalHoxiHomePath(p) || isGlobalClaudeHomePath(p) || isSecretFilePath(p) {
		return false
	}
	for _, part := range strings.Split(filepath.ToSlash(p), "/") {
		if part == ".." {
			return false
		}
	}
	slash := strings.ToLower(strings.TrimRight(filepath.ToSlash(p), "/"))
	stripped := stripWorktreePrefix(slash)
	if isRoutineHoxiSubpath(stripped) ||
		isClaudeSkillReadPath(p, false) ||
		isProjectClaudeConfigReadPath(p) ||
		isProjectHoxiMemorySessionReadPath(p) ||
		isProjectHoxiDocReadPath(p) ||
		isProjectHoxiScratchReadPath(p) {
		return true
	}
	return false
}

// copyWriteTargets extracts the destination paths that `cp` or `rsync` writes
// to, plus any non-safe source paths. Returns (targets, ok); when ok is false
// the caller fails closed and checks every argument.
func copyWriteTargets(base string, args []string) ([]string, bool) {
	if base == "rsync" {
		for _, a := range args {
			if a == "--" {
				break
			}
			if a == "--remove-source-files" || a == "--remove-sent-files" {
				return nil, false
			}
		}
		var pos []string
		afterDD := false
		for i := 0; i < len(args); i++ {
			a := args[i]
			if !afterDD && a == "--" {
				afterDD = true
				continue
			}
			if !afterDD && strings.HasPrefix(a, "-") {
				if strings.Contains(a, "=") {
					continue
				}
				if rsyncValueFlags[a] {
					i++
				}
				continue
			}
			pos = append(pos, a)
		}
		if len(pos) < 2 {
			return nil, false
		}
		out := []string{pos[len(pos)-1]}
		for _, src := range pos[:len(pos)-1] {
			if !isSafeCopySourcePath(src) {
				out = append(out, src)
			}
		}
		return out, true
	}
	// cp
	var targetDirs []string
	var pos []string
	afterDD := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterDD && a == "--" {
			afterDD = true
			continue
		}
		if !afterDD && strings.HasPrefix(a, "-") {
			if a == "-t" || a == "--target-directory" {
				if i+1 >= len(args) {
					return nil, false
				}
				targetDirs = append(targetDirs, args[i+1])
				i++
				continue
			}
			if strings.HasPrefix(a, "--target-directory=") {
				targetDirs = append(targetDirs, strings.TrimPrefix(a, "--target-directory="))
				continue
			}
			if strings.HasPrefix(a, "-t") && len(a) > 2 && !strings.HasPrefix(a, "--") {
				targetDirs = append(targetDirs, a[2:])
				continue
			}
			if strings.Contains(a, "=") {
				continue
			}
			if cpValueFlags[a] {
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	if len(targetDirs) > 0 {
		out := append([]string{}, targetDirs...)
		for _, src := range pos {
			if !isSafeCopySourcePath(src) {
				out = append(out, src)
			}
		}
		return out, true
	}
	if len(pos) < 2 {
		return nil, false
	}
	out := []string{pos[len(pos)-1]}
	for _, src := range pos[:len(pos)-1] {
		if !isSafeCopySourcePath(src) {
			out = append(out, src)
		}
	}
	return out, true
}

func hasProtectedControlShellWrite(blob string) bool {
	lower := strings.ToLower(blob)
	if !strings.Contains(lower, ".git") && !strings.Contains(lower, ".opencode") &&
		!strings.Contains(lower, ".claude") && !strings.Contains(lower, ".agents") &&
		!strings.Contains(lower, ".hoxi") && !strings.Contains(lower, ".vscode") &&
		!strings.Contains(lower, ".gemini") && !strings.Contains(lower, "hoxi.json") {
		return false
	}
	return hasProtectedControlShellWriteDepth(blob, 0)
}

func hasProtectedControlShellWriteDepth(text string, depth int) bool {
	if depth > 4 {
		return false
	}
	for _, seg := range splitGitScanSegments(text) {
		words := stripShellKeywords(shellWords(seg))
		for len(words) > 0 && envVarAssignmentWordRe.MatchString(words[0]) {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		if unwrapped, lookup, ok := unwrapCommandPrefixes(words); ok && !lookup && len(unwrapped) > 0 {
			words = unwrapped
		}
		base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(strings.ReplaceAll(words[0], "\\", ""))))
		if base == "sudo" || base == "doas" {
			words = unwrapPrivilegePrefix(words)
			if len(words) == 0 {
				continue
			}
			if unwrapped, lookup, ok := unwrapCommandPrefixes(words); ok && !lookup && len(unwrapped) > 0 {
				words = unwrapped
			}
			base = strings.ToLower(filepath.Base(normalizeAbsoluteTool(strings.ReplaceAll(words[0], "\\", ""))))
		}
		if gitNestedShellTools[base] {
			if inner := extractShellCScriptArg(words[1:]); inner != "" && hasProtectedControlShellWriteDepth(inner, depth+1) {
				return true
			}
		} else if base == "su" {
			if inner := extractSuCScriptArg(words[1:]); inner != "" && hasProtectedControlShellWriteDepth(inner, depth+1) {
				return true
			}
		} else if base == "eval" && len(words) > 1 {
			if hasProtectedControlShellWriteDepth(strings.Join(words[1:], " "), depth+1) {
				return true
			}
		}
		if base == "xargs" {
			if target := xargsTargetWords(words[1:]); len(target) > 0 && hasProtectedControlWriteWords(target) {
				return true
			}
			continue
		}
		if hasProtectedControlWriteWords(words) {
			return true
		}
	}
	return false
}

func hasProtectedControlWriteWords(words []string) bool {
	if len(words) < 2 {
		return false
	}
	base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(strings.ReplaceAll(words[0], "\\", ""))))
	args := words[1:]
	switch base {
	case "cp", "rsync":
		targets, ok := copyWriteTargets(base, args)
		if !ok {
			targets = args
		}
		for _, a := range targets {
			if isProtectedControlPathTarget(a) {
				return true
			}
		}
	case "mv", "install", "ln", "tee":
		for _, a := range args {
			if isProtectedControlPathTarget(a) {
				return true
			}
		}
	case "sed":
		inPlace := false
		for _, a := range args {
			if a == "--" {
				break
			}
			if a == "--in-place" || strings.HasPrefix(a, "--in-place=") ||
				(strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a[1:], "i")) {
				inPlace = true
				break
			}
		}
		if inPlace {
			for _, a := range args {
				if isProtectedControlPathTarget(a) {
					return true
				}
			}
		}
	}
	return false
}

func xargsTargetWords(args []string) []string {
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if xargsSkipValueFlags[a] {
			i += 2
			continue
		}
		i++
	}
	if i >= len(args) {
		return nil
	}
	return args[i:]
}

// classifyWrappedHighRisk inspects `sh/bash/zsh/dash -c`, `eval`, and `xargs`
// segments for wrapped privilege escalation or publish/push commands without
// false-firing on script filenames like `bash scripts/test-su.sh` or benign
// `xargs grep "sudo"`.
func classifyWrappedHighRisk(text string) wrappedHighRiskResult {
	var res wrappedHighRiskResult
	classifyWrappedHighRiskDepth(text, 0, &res)
	return res
}

func classifyWrappedHighRiskDepth(text string, depth int, res *wrappedHighRiskResult) {
	if depth > 4 {
		return
	}
	for _, seg := range splitGitScanSegments(text) {
		words := stripShellKeywords(shellWords(seg))
		for len(words) > 0 && envVarAssignmentWordRe.MatchString(words[0]) {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		if unwrapped, lookup, ok := unwrapCommandPrefixes(words); ok && !lookup && len(unwrapped) > 0 {
			words = unwrapped
		}
		base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(strings.ReplaceAll(words[0], "\\", ""))))
		switch {
		case gitNestedShellTools[base]:
			if inner := extractShellCScriptArg(words[1:]); inner != "" {
				scanWrappedPayload(inner, depth+1, res)
			}
		case base == "eval":
			if idx := strings.Index(strings.ToLower(seg), "eval"); idx >= 0 {
				rest := strings.TrimSpace(seg[idx+4:])
				if wrappedPrivTokenRe.MatchString(rest) || unattendedSudoRe.MatchString(rest) {
					res.privilege = true
				}
				if wrappedPublishTokenRe.MatchString(rest) || trustedPublishRe.MatchString(rest) {
					res.publish = true
				}
				if !res.publish && regexpGitPushInWrapped.MatchString(rest) {
					res.gitPush = true
				}
			}
		case base == "xargs":
			target := xargsTargetWords(words[1:])
			if len(target) == 0 {
				continue
			}
			if unwrapped, lookup, ok := unwrapCommandPrefixes(target); ok && !lookup && len(unwrapped) > 0 {
				target = unwrapped
			}
			tBase := strings.ToLower(filepath.Base(normalizeAbsoluteTool(strings.ReplaceAll(target[0], "\\", ""))))
			switch cat := unattendedArgvCategory(target); cat {
			case unattendedCategoryPriv:
				res.privilege = true
			case unattendedCategoryPublish:
				if tBase == "git" {
					res.gitPush = true
				} else {
					res.publish = true
				}
			}
			if gitNestedShellTools[tBase] {
				if inner := extractShellCScriptArg(target[1:]); inner != "" {
					scanWrappedPayload(inner, depth+1, res)
				}
			} else if tBase == "eval" && len(target) > 1 {
				scanWrappedPayload(strings.Join(target[1:], " "), depth+1, res)
			}
		}
	}
}

func scanWrappedPayload(payload string, depth int, res *wrappedHighRiskResult) {
	if wrappedPrivTokenRe.MatchString(payload) || unattendedSudoRe.MatchString(payload) {
		res.privilege = true
	}
	if wrappedPublishTokenRe.MatchString(payload) || trustedPublishRe.MatchString(payload) {
		res.publish = true
	}
	if unattendedPublishRe.MatchString(payload) && !res.publish {
		res.gitPush = true
	}
	for _, seg := range splitGitScanSegments(payload) {
		words := stripShellKeywords(shellWords(seg))
		for len(words) > 0 && envVarAssignmentWordRe.MatchString(words[0]) {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		if unwrapped, lookup, ok := unwrapCommandPrefixes(words); ok && !lookup && len(unwrapped) > 0 {
			words = unwrapped
		}
		base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(strings.ReplaceAll(words[0], "\\", ""))))
		switch unattendedArgvCategory(words) {
		case unattendedCategoryPriv:
			res.privilege = true
		case unattendedCategoryPublish:
			if base == "git" {
				res.gitPush = true
			} else {
				res.publish = true
			}
		}
	}
	classifyWrappedHighRiskDepth(payload, depth, res)
}

func hasNonNullFileRedirect(seg string) bool {
	words := shellWords(seg)
	for i := 0; i < len(words); i++ {
		w := words[i]
		if devNullWordRe.MatchString(w) || dupStreamWordRe.MatchString(w) {
			continue
		}
		if redirectWordRe.MatchString(w) {
			if i+1 < len(words) && words[i+1] == "/dev/null" {
				i++
				continue
			}
			return true
		}
		if strings.Contains(w, ">") {
			return true
		}
	}
	return false
}

func isBenignScriptMentionSegment(seg string) bool {
	if hasNonNullFileRedirect(seg) {
		return false
	}
	words := stripShellKeywords(shellWords(seg))
	for len(words) > 0 && envVarAssignmentWordRe.MatchString(words[0]) {
		words = words[1:]
	}
	if len(words) == 0 {
		return true
	}
	if unwrapped, lookup, ok := unwrapCommandPrefixes(words); ok && !lookup && len(unwrapped) > 0 {
		words = unwrapped
	}
	base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(strings.ReplaceAll(words[0], "\\", ""))))
	if base == "printf" {
		for _, a := range words[1:] {
			if a == "-v" {
				return false
			}
		}
		return true
	}
	if benignScriptMentionTools[base] {
		return true
	}
	if gitNestedShellTools[base] {
		// Benign only when invoking an on-disk script file (not `-c` or `-s`).
		for _, a := range words[1:] {
			if a == "--" {
				return true
			}
			if a == "-o" || a == "+o" {
				continue
			}
			if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") {
				if strings.ContainsAny(a[1:], "cs") {
					return false
				}
				continue
			}
			if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
				return true
			}
		}
	}
	return false
}

// runsScriptNamedElsewhere reports a shell running a script whose file name
// is also named by a non-benign (potentially writing/downloading) segment in
// the same command: `curl -o x.sh … && bash x.sh`, `cat > x.sh <<'EOF' … bash x.sh`,
// `(cp /tmp/a x.sh) && sh x.sh`. Benign re-runs/checks like `bash -n build.sh
// && bash build.sh`, `bash web/build.sh && bash api/build.sh`, or `echo
// "running verify.sh" && bash scripts/verify.sh` do not trigger it.
func runsScriptNamedElsewhere(command string) bool {
	matches := shellScriptRunRe.FindAllStringSubmatch(command, -1)
	if len(matches) == 0 {
		return false
	}
	segs := splitGitScanSegments(command)
	for _, m := range matches {
		base := path.Base(filepath.ToSlash(m[1]))
		if strings.Count(command, base) <= 1 {
			continue
		}
		for _, seg := range segs {
			if strings.Contains(seg, base) && !isBenignScriptMentionSegment(seg) {
				return true
			}
		}
	}
	return false
}
