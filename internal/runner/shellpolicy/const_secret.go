package shellpolicy

import "strings"

// Secret-path scanning over constant/loop-expanded segments. Mirrors
// constSegmentsHaveSecret in web/src/policy/shell-idioms.js.

var (
	gitMarkerTestFlags    = setOf("-d", "-e", "-f", "-L", "-h", "-s")
	gitMarkerTestBoolPrev = setOf("!", "-a", "-o", "(", `\(`, "&&", "||")
)

// isSafeGitMarkerPath reports whether raw is a bare `.git` repository-marker
// path (`.git`, `./.git`, `sub/.git`, `../sibling/.git`) whose parent does not
// target or traverse any secret, sensitive, or protected directory.
func isSafeGitMarkerPath(raw string) bool {
	p := strings.TrimSpace(raw)
	if p == "" || strings.ContainsAny(p, "\x00\r\n$`*?[") {
		return false
	}
	var slash string
	if isWindowsDriveAbs(p) {
		slash = strings.TrimRight(strings.ReplaceAll(p, `\`, "/"), "/")
	} else if strings.Contains(p, `\`) {
		return false
	} else {
		slash = strings.TrimRight(p, "/")
	}
	lower := strings.ToLower(slash)
	if (lower != ".git" && !strings.HasSuffix(lower, "/.git")) || lower == "/.git" {
		return false
	}
	if isSecretFilePath(slash) || isSensitiveExternalReadPath(slash) {
		return false
	}
	if lower == ".git" {
		return true
	}
	parent := strings.TrimRight(slash[:len(slash)-len("/.git")], "/")
	if parent == "" || parent == "/" || parent == "~" || isWindowsDriveRoot(parent) || isWindowsDriveRoot(parent+"/") {
		return false
	}
	if isSecretFilePath(parent) || isSensitiveExternalPath(parent) || isSensitiveExternalPath(parent+"/") || isProtectedRelPath(parent) {
		return false
	}
	for _, seg := range strings.Split(stripWorktreePrefix(strings.ToLower(parent)), "/") {
		if seg != "" && seg != "." && seg != ".." && (isProtectedRelPath(seg) || isSecretFilePath(seg)) {
			return false
		}
	}
	cleaned := cleanSlashPath(parent)
	if cleaned == "" || cleaned == "/" || cleaned == "~" || isWindowsDriveRoot(cleaned) {
		return false
	}
	return !isSecretFilePath(cleaned) && !isSensitiveExternalPath(cleaned) && !isSensitiveExternalPath(cleaned+"/") && !isProtectedRelPath(cleaned)
}

func constWordIsSecret(w string) bool {
	if constPathSecret(w) {
		return true
	}
	return isWindowsDriveAbs(w) && constPathSecret(strings.ReplaceAll(w, `\`, "/"))
}

func constWordsHaveSecret(words []string) bool {
	for _, w := range words {
		if constWordIsSecret(w) {
			return true
		}
	}
	return false
}

func constTestInnerHasSecret(inner []string, doubleBracket bool) bool {
	for _, w := range inner {
		if strings.ContainsAny(w, "$`<>") || w == "]]" || (!doubleBracket && w == "]") {
			return constWordsHaveSecret(inner)
		}
	}
	for k, w := range inner {
		if !constWordIsSecret(w) {
			continue
		}
		if k > 0 && gitMarkerTestFlags[inner[k-1]] && isSafeGitMarkerPath(w) &&
			(k == 1 || gitMarkerTestBoolPrev[inner[k-2]]) {
			continue
		}
		return true
	}
	return false
}

func collectDoubleBracketTest(command string, segs []constSeg, start int, firstRest []string) ([]string, int, bool) {
	inner := append([]string(nil), firstRest...)
	for j := start; j+1 < len(segs); j++ {
		sep := segs[j].next
		if sep != sepAnd && sep != sepOr {
			return nil, start, false
		}
		if sep == sepAnd {
			inner = append(inner, "&&")
		} else {
			inner = append(inner, "||")
		}
		nextRaw := shellWords(segs[j+1].text(command))
		if len(nextRaw) == 0 {
			return nil, start, false
		}
		closeIdx := -1
		for k, w := range nextRaw {
			if w == "]]" {
				closeIdx = k
				break
			}
		}
		if closeIdx >= 0 {
			tail, ok := stripNullRedirects(nextRaw[closeIdx+1:])
			if !ok || len(tail) > 0 {
				return nil, start, false
			}
			inner = append(inner, nextRaw[:closeIdx]...)
			return inner, j + 1, true
		}
		if _, ok := stripNullRedirects(nextRaw); !ok {
			return nil, start, false
		}
		inner = append(inner, nextRaw...)
	}
	return nil, start, false
}

// constSegmentsHaveSecret scans expanded command segments for secret or
// sensitive paths while allowing pure redirect-free file-existence tests on a
// bare `.git` repository marker (`[ -d "$d/.git" ]`, `test -e .../.git`,
// `[[ -d .../.git || -f .../.git ]]`).
func constSegmentsHaveSecret(command string, segs []constSeg) bool {
	for i := 0; i < len(segs); i++ {
		rawWords := shellWords(segs[i].text(command))
		words, ok := stripNullRedirects(rawWords)
		if !ok {
			if constWordsHaveSecret(rawWords) {
				return true
			}
			continue
		}
		trimmed := stripShellKeywords(words)
		if len(trimmed) == 0 {
			continue
		}
		switch trimmed[0] {
		case "[":
			if len(trimmed) >= 3 && trimmed[len(trimmed)-1] == "]" {
				if constTestInnerHasSecret(trimmed[1:len(trimmed)-1], false) {
					return true
				}
				continue
			}
		case "test":
			if len(trimmed) >= 2 {
				if constTestInnerHasSecret(trimmed[1:], false) {
					return true
				}
				continue
			}
		case "[[":
			if len(trimmed) >= 3 && trimmed[len(trimmed)-1] == "]]" {
				if constTestInnerHasSecret(trimmed[1:len(trimmed)-1], true) {
					return true
				}
				continue
			}
			if inner, endIdx, closed := collectDoubleBracketTest(command, segs, i, trimmed[1:]); closed {
				if segs[i].before != sepStart && segs[i].before != sepSeq && segs[i].before != sepAnd && segs[i].before != sepOr {
					break
				}
				i = endIdx
				if constTestInnerHasSecret(inner, true) {
					return true
				}
				continue
			}
		}
		if constWordsHaveSecret(rawWords) {
			return true
		}
	}
	return false
}
