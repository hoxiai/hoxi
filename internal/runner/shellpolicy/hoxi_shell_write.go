package shellpolicy

import (
	"path/filepath"
	"strings"
)

func isProtectedHoxiWriteCandidate(target string) bool {
	if !strings.Contains(strings.ToLower(target), ".hoxi") {
		return false
	}
	return isProtectedRelPath(target) && !isProjectHoxiScratchConstPath(target)
}

func extractAttachedOutRedirectTarget(word string) (string, bool) {
	idx := strings.IndexByte(word, '>')
	if idx == -1 {
		return "", false
	}
	i := idx + 1
	if i < len(word) && word[i] == '>' {
		i++
	}
	if i >= len(word) || word[i] == '&' {
		return "", false
	}
	return word[i:], true
}

// hasProtectedHoxiShellWrite detects shell output redirections, file-write
// tools targeting protected .hoxi paths (including internal `..` traversals
// such as `.hoxi/smoke/../memory/project.md` and unresolved `$X` tails), and
// recursive traversal/search of bare `.hoxi` directories, while keeping
// verified project scratch paths and non-recursive bare `.hoxi` listings exempt.
func hasProtectedHoxiShellWrite(command string) bool {
	if !strings.Contains(strings.ToLower(command), ".hoxi") {
		return false
	}
	for _, seg := range splitCommandChain(command) {
		words := stripShellKeywords(shellWords(seg))
		for i := 0; i < len(words); i++ {
			w := words[i]
			if (redirectWordRe.MatchString(w) || strings.HasSuffix(w, ">")) && i+1 < len(words) {
				if isProtectedHoxiWriteCandidate(words[i+1]) {
					return true
				}
				i++
				continue
			}
			if target, ok := extractAttachedOutRedirectTarget(w); ok && isProtectedHoxiWriteCandidate(target) {
				return true
			}
		}
		for len(words) > 0 && envVarAssignmentWordRe.MatchString(words[0]) {
			words = words[1:]
		}
		words, lookup, ok := unwrapCommandPrefixes(words)
		if !ok || lookup || len(words) == 0 {
			continue
		}
		base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(strings.ReplaceAll(words[0], "\\", ""))))
		isWriteCmd := false
		switch base {
		case "cp", "mv", "install", "ln", "rsync", "tee":
			isWriteCmd = true
		case "sed":
			for _, a := range words[1:] {
				if a == "--" {
					break
				}
				if a == "--in-place" || strings.HasPrefix(a, "--in-place=") ||
					(strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a[1:], "i")) {
					isWriteCmd = true
					break
				}
			}
		}
		if isRecursiveBareHoxiTraversal(base, words[1:]) {
			return true
		}
		if !isWriteCmd {
			continue
		}
		targets := words[1:]
		if base == "cp" || base == "rsync" {
			if parsed, ok := copyWriteTargets(base, words[1:]); ok {
				targets = parsed
			}
		}
		for _, a := range targets {
			if isProtectedHoxiWriteCandidate(a) {
				return true
			}
		}
	}
	return false
}

func isRecursiveBareHoxiTraversal(base string, args []string) bool {
	recursive := false
	switch base {
	case "find", "fd", "rg", "ripgrep", "ag", "ack", "tree", "du", "tar", "zip":
		recursive = true
	case "grep", "egrep", "fgrep":
		for _, a := range args {
			if a == "--" {
				break
			}
			if a == "--recursive" || a == "--dereference-recursive" ||
				(strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], "rR")) {
				recursive = true
				break
			}
		}
	case "ls":
		for _, a := range args {
			if a == "--" {
				break
			}
			if a == "--recursive" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsRune(a[1:], 'R')) {
				recursive = true
				break
			}
		}
	}
	if !recursive {
		return false
	}
	for _, a := range args {
		if isProjectHoxiBareDir(a) {
			return true
		}
	}
	return false
}
