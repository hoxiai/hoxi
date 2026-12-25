package shellpolicy

import (
	"path/filepath"
	"regexp"
	"strings"
)

// Parsed git destructive command classifier. Replaces unanchored git regexes
// so paths, branch names, and arguments containing words like `restore`,
// `checkout`, or `clean` (e.g. `git diff src/restore.go`, `git checkout -b
// feat/restore-ui`, `git add src/checkout/a.ts .`) are never mistaken for
// destructive git subcommands. Mirrors web/src/policy/git-destructive.js.

type gitDestructiveResult struct {
	discard   bool
	forcePush bool
}

var (
	gitBranchDeleteForceLongRe  = regexp.MustCompile(`^--(?:delete|force)(?:=|$)`)
	gitBranchDeleteForceShortRe = regexp.MustCompile(`^-[a-zA-Z]*[dDf][a-zA-Z]*$`)
	gitPushForceLongRe          = regexp.MustCompile(`^--(?:f(?:o(?:r\S*)?)?|d(?:e(?:l\S*)?)?|mi\S*|pru\S*)(?:=|$)`)
	gitPushForceShortRe         = regexp.MustCompile(`^-[a-zA-Z]*[fd][a-zA-Z]*$`)
	gitResetHardRe              = regexp.MustCompile(`^--h(?:a\S*)?(?:=|$)`)
	gitShortForceFlagRe         = regexp.MustCompile(`^-[a-zA-Z]*f[a-zA-Z]*$`)
	gitLongForceFlagRe          = regexp.MustCompile(`^--f(?:o(?:r\S*)?)?(?:=|$)`)
	gitSwitchDiscardFlagRe      = regexp.MustCompile(`^--di(?:s(?:c\S*)?)?(?:=|$)`)
	gitRestoreSafeShortFlagRe   = regexp.MustCompile(`^-[Sq]+$`)
	gitCleanSafeShortFlagRe     = regexp.MustCompile(`^-[fdxXnq]+$`)

	gitDestructiveGlobalValueFlags = setOf(
		"-C", "-c", "--git-dir", "--work-tree", "--namespace",
		"--exec-path", "--config-env", "--super-prefix", "--attr-source",
	)
	gitNestedShellTools = setOf("sh", "bash", "zsh", "dash", "ksh", "mksh")
)

func classifyDestructiveGitBlob(blob string) gitDestructiveResult {
	if !strings.Contains(strings.ToLower(blob), "git") {
		return gitDestructiveResult{}
	}
	var res gitDestructiveResult
	classifyDestructiveGitText(blob, 0, &res)
	return res
}

func hasDestructiveGit(blob string) bool {
	res := classifyDestructiveGitBlob(blob)
	return res.discard || res.forcePush
}

func classifyDestructiveGitText(text string, depth int, res *gitDestructiveResult) {
	if depth > 4 || (res.discard && res.forcePush) {
		return
	}
	if !strings.Contains(strings.ToLower(text), "git") {
		return
	}
	for _, seg := range splitGitScanSegments(text) {
		classifyDestructiveGitSegment(seg, depth, res)
		if res.discard && res.forcePush {
			return
		}
	}
}

// splitGitScanSegments splits text on command chain boundaries and subshell
// parentheses outside quotes so `(git reset --hard)` and `a && git push -f`
// are each judged as individual segments.
func splitGitScanSegments(s string) []string {
	var segs []string
	var quote byte
	start := 0
	flush := func(end int) {
		if seg := strings.TrimSpace(s[start:end]); seg != "" {
			segs = append(segs, seg)
		}
	}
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
		switch c {
		case '\'', '"':
			quote = c
		case ';', '\n', '(', ')':
			flush(i)
			start = i + 1
		case '|':
			flush(i)
			if i+1 < len(s) && s[i+1] == '|' {
				i++
			}
			start = i + 1
		case '&':
			if (i > 0 && s[i-1] == '>') || (i+1 < len(s) && s[i+1] == '>') {
				continue
			}
			flush(i)
			if i+1 < len(s) && s[i+1] == '&' {
				i++
			}
			start = i + 1
		}
	}
	flush(len(s))
	return segs
}

func isGitBinaryWord(word string) bool {
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(word, "\\", "")))
	return base == "git" || base == "git.exe"
}

func classifyDestructiveGitSegment(seg string, depth int, res *gitDestructiveResult) {
	rawWords := stripShellKeywords(shellWords(seg))
	for len(rawWords) > 0 && envVarAssignmentWordRe.MatchString(rawWords[0]) {
		rawWords = rawWords[1:]
	}
	if len(rawWords) == 0 {
		return
	}
	words := rawWords
	if unwrapped, lookup, ok := unwrapCommandPrefixes(words); ok && !lookup && len(unwrapped) > 0 {
		words = unwrapped
	}
	base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(strings.ReplaceAll(words[0], "\\", ""))))
	if base == "sudo" || base == "doas" {
		words = unwrapPrivilegePrefix(words)
		if len(words) == 0 {
			return
		}
		if unwrapped, lookup, ok := unwrapCommandPrefixes(words); ok && !lookup && len(unwrapped) > 0 {
			words = unwrapped
		}
		base = strings.ToLower(filepath.Base(normalizeAbsoluteTool(strings.ReplaceAll(words[0], "\\", ""))))
	}
	if isGitBinaryWord(words[0]) {
		classifyGitInvocation(seg, words[1:], depth, res)
		return
	}
	// Embedded/wrapped git commands (xargs git ..., find -exec git ..., watch git ...,
	// sh -c "git ...", eval "git ...", ssh host "git ...").
	if gitNestedShellTools[base] {
		if inner := extractShellCScriptArg(words[1:]); inner != "" {
			classifyDestructiveGitText(inner, depth+1, res)
		}
	} else if base == "su" {
		if inner := extractSuCScriptArg(words[1:]); inner != "" {
			classifyDestructiveGitText(inner, depth+1, res)
		}
	} else if base == "eval" && len(words) > 1 {
		classifyDestructiveGitText(strings.Join(words[1:], " "), depth+1, res)
	}
	for i := 1; i < len(words); i++ {
		w := words[i]
		if isGitBinaryWord(w) {
			classifyGitInvocation("", words[i+1:], depth, res)
			return
		}
		if strings.Contains(strings.ToLower(w), "git") && strings.ContainsAny(w, " \t\n;&|()") {
			classifyDestructiveGitText(w, depth+1, res)
		}
	}
}

func classifyGitInvocation(rawSeg string, args []string, depth int, res *gitDestructiveResult) {
	globalEnd := 0
	for globalEnd < len(args) {
		a := args[globalEnd]
		if !strings.HasPrefix(a, "-") {
			break
		}
		if a == "--" {
			return
		}
		if gitDestructiveGlobalValueFlags[a] {
			globalEnd += 2
			continue
		}
		globalEnd++
	}
	if globalEnd >= len(args) {
		return
	}
	globals := args[:globalEnd]
	sub := args[globalEnd]
	rest := args[globalEnd+1:]
	switch sub {
	case "branch":
		for _, a := range rest {
			if a == "--" {
				break
			}
			if gitBranchDeleteForceLongRe.MatchString(a) || gitBranchDeleteForceShortRe.MatchString(a) {
				res.forcePush = true
				return
			}
		}
	case "worktree":
		for _, a := range rest {
			if strings.HasPrefix(a, "-") {
				continue
			}
			if a == "remove" || a == "prune" {
				res.forcePush = true
			}
			return
		}
	case "push":
		afterDD := false
		for _, a := range rest {
			if !afterDD && a == "--" {
				afterDD = true
				continue
			}
			if !afterDD && (gitPushForceLongRe.MatchString(a) || gitPushForceShortRe.MatchString(a)) {
				res.forcePush = true
				return
			}
			if len(a) > 1 && (a[0] == '+' || a[0] == ':') {
				res.forcePush = true
				return
			}
		}
	case "reset":
		for _, a := range rest {
			if a == "--" {
				break
			}
			if gitResetHardRe.MatchString(a) {
				res.discard = true
				return
			}
		}
	case "checkout":
		for _, a := range rest {
			if a == "--" || a == "." || strings.HasPrefix(a, "./") {
				res.discard = true
				return
			}
			if gitShortForceFlagRe.MatchString(a) || gitLongForceFlagRe.MatchString(a) {
				res.discard = true
				return
			}
		}
	case "stash":
		for _, a := range rest {
			if strings.HasPrefix(a, "-") {
				continue
			}
			if a == "drop" || a == "clear" {
				res.discard = true
			}
			return
		}
	case "switch":
		for _, a := range rest {
			if a == "--" {
				break
			}
			if gitShortForceFlagRe.MatchString(a) || gitLongForceFlagRe.MatchString(a) || gitSwitchDiscardFlagRe.MatchString(a) {
				res.discard = true
				return
			}
		}
	case "clean":
		hasForce := false
		for _, a := range rest {
			if a == "--" {
				break
			}
			if gitShortForceFlagRe.MatchString(a) || gitLongForceFlagRe.MatchString(a) {
				hasForce = true
				break
			}
		}
		if hasForce && !isSafeGitCleanDryRunInvocation(rawSeg, globals, rest) {
			res.discard = true
		}
	case "restore":
		if !isSafeGitRestoreStagedInvocation(rawSeg, globals, rest) {
			res.discard = true
		}
	case "rebase":
		for j := 0; j < len(rest); j++ {
			a := rest[j]
			if (a == "-x" || a == "--exec") && j+1 < len(rest) {
				classifyDestructiveGitText(rest[j+1], depth+1, res)
				j++
			} else if strings.HasPrefix(a, "--exec=") {
				classifyDestructiveGitText(strings.TrimPrefix(a, "--exec="), depth+1, res)
			}
		}
	case "submodule":
		for j, a := range rest {
			if a == "foreach" && j+1 < len(rest) {
				classifyDestructiveGitText(strings.Join(rest[j+1:], " "), depth+1, res)
				break
			}
		}
	}
}

func isSafeGitRestoreStagedInvocation(rawSeg string, globals, rest []string) bool {
	if rawSeg == "" || strings.ContainsAny(rawSeg, "$`") {
		return false
	}
	for i := 0; i < len(globals); i++ {
		g := globals[i]
		switch {
		case g == "--no-pager" || g == "--bare":
		case g == "-C":
			if i+1 >= len(globals) || strings.ContainsAny(globals[i+1], "<>$`") {
				return false
			}
			i++
		case strings.HasPrefix(g, "--git-dir=") || strings.HasPrefix(g, "--work-tree="):
			if strings.ContainsAny(g, "<>$`") {
				return false
			}
		default:
			return false
		}
	}
	cleaned, ok := stripNullRedirects(rest)
	if !ok || len(cleaned) == 0 {
		return false
	}
	hasStaged := false
	hasTarget := false
	afterDD := false
	for _, a := range cleaned {
		if !afterDD && a == "--" {
			afterDD = true
			continue
		}
		if !afterDD && strings.HasPrefix(a, "-") {
			if hasTarget {
				return false
			}
			if a == "--staged" {
				hasStaged = true
				continue
			}
			if a == "--quiet" {
				continue
			}
			if gitRestoreSafeShortFlagRe.MatchString(a) {
				if strings.ContainsRune(a, 'S') {
					hasStaged = true
				}
				continue
			}
			return false
		}
		if strings.ContainsAny(a, "<>$`") {
			return false
		}
		hasTarget = true
	}
	return hasStaged && hasTarget
}

func isSafeGitCleanDryRunInvocation(rawSeg string, globals, rest []string) bool {
	if rawSeg == "" || strings.ContainsAny(rawSeg, "$`") {
		return false
	}
	for i := 0; i < len(globals); i++ {
		g := globals[i]
		switch {
		case g == "--no-pager":
		case g == "-C":
			if i+1 >= len(globals) || strings.ContainsAny(globals[i+1], "<>$`") {
				return false
			}
			i++
		default:
			return false
		}
	}
	cleaned, ok := stripNullRedirects(rest)
	if !ok || len(cleaned) == 0 {
		return false
	}
	hasDryRun := false
	hasTarget := false
	afterDD := false
	for _, a := range cleaned {
		if !afterDD && a == "--" {
			afterDD = true
			continue
		}
		if !afterDD && strings.HasPrefix(a, "-") {
			if hasTarget {
				return false
			}
			if a == "--dry-run" {
				hasDryRun = true
				continue
			}
			if a == "--force" || a == "--quiet" {
				continue
			}
			if gitCleanSafeShortFlagRe.MatchString(a) {
				if strings.ContainsRune(a, 'n') {
					hasDryRun = true
				}
				continue
			}
			return false
		}
		if strings.ContainsAny(a, "<>$`") {
			return false
		}
		hasTarget = true
	}
	return hasDryRun
}
