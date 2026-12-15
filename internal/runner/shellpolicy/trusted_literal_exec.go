package shellpolicy

import (
	"path/filepath"
	"regexp"
	"strings"
)

var (
	safeWholeVarWordRe      = regexp.MustCompile(`^\$(?:([A-Za-z_][A-Za-z0-9_]*)|\{([A-Za-z_][A-Za-z0-9_]*)\})$`)
	literalBinPlantingTools = setOf("ln", "cp", "mv", "install", "chmod", "tar", "gtar", "bsdtar", "unzip", "base64", "xxd", "uudecode")
	literalBinBlockedExts   = setOf(".sh", ".bash", ".zsh", ".ksh", ".csh", ".fish", ".command", ".ps1")
	literalBinDeclKeywords  = setOf("export", "local", "readonly", "declare", "typeset")
)

func countVarAssignmentsInSource(src, name string) int {
	if name == "" {
		return 0
	}
	if strings.Contains(src, "read "+name) || strings.Contains(src, "for "+name+" ") {
		return 2
	}
	count := 0
	n := len(name)
	for i := 0; i < len(src); {
		idx := strings.Index(src[i:], name)
		if idx < 0 {
			break
		}
		pos := i + idx
		end := pos + n
		i = end
		if pos > 0 && isEnvIdentChar(src[pos-1], false) {
			continue
		}
		if end < len(src) && src[end] == '+' {
			end++
		}
		if end < len(src) && src[end] == '=' {
			if pos == 0 || isTrustedAssignBoundary(src[pos-1]) {
				count++
			}
		}
	}
	return count
}

func parsePureLiteralAssignValue(rawVal string) (string, bool) {
	if rawVal == "" || strings.ContainsAny(rawVal, "\x00\r\n\t") {
		return "", false
	}
	if len(rawVal) >= 2 && rawVal[0] == '\'' && rawVal[len(rawVal)-1] == '\'' {
		inner := rawVal[1 : len(rawVal)-1]
		if inner == "" || strings.ContainsAny(inner, "'") {
			return "", false
		}
		return inner, true
	}
	if len(rawVal) >= 2 && rawVal[0] == '"' && rawVal[len(rawVal)-1] == '"' {
		inner := rawVal[1 : len(rawVal)-1]
		if inner == "" || strings.ContainsAny(inner, "\"\\$`*?[]{}<>;|&()") {
			return "", false
		}
		return inner, true
	}
	if strings.ContainsAny(rawVal, "'\"\\$`*?[]{}<>;|&() \t") {
		return "", false
	}
	return rawVal, true
}

func extractSingleLiteralVarValue(fullSrc, varName string) (string, bool) {
	if countVarAssignmentsInSource(fullSrc, varName) != 1 {
		return "", false
	}
	joined := joinLineContinuations(fullSrc)
	found := ""
	count := 0
	prefix := varName + "="
	for _, seg := range splitTrustedCommandSegments(joined) {
		spans := scanShellWordSpans(seg)
		if len(spans) == 0 {
			continue
		}
		idx := 0
		for idx < len(spans) && nonShellHeredocKeywords[spans[idx].word] {
			idx++
		}
		if idx < len(spans) && literalBinDeclKeywords[spans[idx].word] {
			idx++
			for idx < len(spans) && strings.HasPrefix(spans[idx].word, "-") {
				return "", false
			}
		}
		for idx < len(spans) {
			rawTok := seg[spans[idx].start:spans[idx].end]
			if !envVarAssignmentWordRe.MatchString(rawTok) {
				break
			}
			if strings.HasPrefix(rawTok, prefix) {
				val, ok := parsePureLiteralAssignValue(rawTok[len(prefix):])
				if !ok {
					return "", false
				}
				found = val
				count++
			}
			idx++
		}
	}
	return found, count == 1 && found != ""
}

func hasLiteralBinaryPlantingOrOverwrite(fullSrc, resolvedSlash, resolvedBase string) bool {
	resolvedLower := strings.ToLower(strings.TrimRight(resolvedSlash, "/"))
	baseLower := strings.ToLower(resolvedBase)
	touchesTarget := func(tok string) bool {
		t := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(tok), "\\", "/"))
		if t == "" {
			return false
		}
		return t == resolvedLower || strings.HasSuffix(t, "/"+baseLower) || t == baseLower
	}
	for _, seg := range splitTrustedCommandSegments(joinLineContinuations(fullSrc)) {
		words := stripShellKeywords(shellWords(seg))
		for i := 0; i < len(words); i++ {
			w := words[i]
			if redirectWordRe.MatchString(w) && i+1 < len(words) {
				if touchesTarget(words[i+1]) {
					return true
				}
				i++
				continue
			}
			if m := attachedOutRedirRe.FindStringSubmatch(w); m != nil && !strings.HasPrefix(m[1], "&") {
				if touchesTarget(m[1]) {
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
		if literalBinPlantingTools[base] {
			return true
		}
	}
	return false
}

// isSafeLiteralAssignedBinaryWord reports whether raw invokes a single literal
// absolute non-high-risk binary bound once in fullSrc (e.g.
// `CHROME="/opt/playwright/chrome-headless-shell"; "$CHROME" --headless ...` or
// `stage=/var/folders/...; "$stage/actionlint" ...`), without downloaders,
// planting/extraction tools, output overwrites, or blocked binary basenames.
func isSafeLiteralAssignedBinaryWord(raw, fullSrc string) bool {
	if fullSrc == "" || trustedDownloaderRe.MatchString(fullSrc) {
		return false
	}
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	if s == "" || strings.ContainsAny(s, "'\"\\`*?[] \t\r\n") {
		return false
	}
	var varName, tail string
	if m := safeWholeVarWordRe.FindStringSubmatch(s); m != nil {
		varName = m[1]
		if varName == "" {
			varName = m[2]
		}
	} else if m := safeVarDirPrefixRe.FindStringSubmatch(s); m != nil {
		varName = m[1]
		if varName == "" {
			varName = m[2]
		}
		tail = m[3]
		if strings.ContainsAny(tail, "${}") || strings.Contains(tail, "..") {
			return false
		}
		for _, seg := range strings.Split(tail, "/") {
			if !safeVarDirSegRe.MatchString(seg) {
				return false
			}
		}
	} else {
		return false
	}
	if varName == "" || isCredentialEnvName(varName) {
		return false
	}
	val, ok := extractSingleLiteralVarValue(fullSrc, varName)
	if !ok {
		return false
	}
	resolved := val
	if tail != "" {
		resolved = strings.TrimRight(strings.ReplaceAll(val, "\\", "/"), "/") + "/" + tail
	}
	slash := strings.ReplaceAll(resolved, "\\", "/")
	if !strings.HasPrefix(slash, "/") && !isWindowsDriveAbs(slash) {
		return false
	}
	for _, seg := range strings.Split(slash, "/") {
		if seg == ".." {
			return false
		}
	}
	lowerSlash := "/" + strings.ToLower(strings.TrimLeft(slash, "/")) + "/"
	if strings.Contains(lowerSlash, "/.hoxi/") || isGlobalHoxiHomePath(resolved) ||
		isProtectedRelPath(resolved) || isSecretFilePath(resolved) || isSensitiveExternalPath(resolved) {
		return false
	}
	rawBase := slash[strings.LastIndex(slash, "/")+1:]
	if rawBase == "" || strings.HasPrefix(rawBase, ".") || strings.HasPrefix(rawBase, "-") {
		return false
	}
	if strings.Contains(rawBase, " ") && !strings.Contains(lowerSlash, ".app/contents/macos/") {
		return false
	}
	lowerBase := strings.ToLower(rawBase)
	if literalBinBlockedExts[strings.ToLower(filepath.Ext(lowerBase))] {
		return false
	}
	base := lowerBase
	for _, ext := range []string{".exe", ".cmd", ".bat"} {
		base = strings.TrimSuffix(base, ext)
	}
	if base == "" || strings.HasPrefix(base, "mkfs") || pythonBinaryNameRe.MatchString(base) || varDirBlockedBinaryNames[base] {
		return false
	}
	for _, part := range strings.Fields(base) {
		if varDirBlockedBinaryNames[part] || strings.HasPrefix(part, "mkfs") || pythonBinaryNameRe.MatchString(part) {
			return false
		}
	}
	return !hasLiteralBinaryPlantingOrOverwrite(fullSrc, slash, rawBase)
}
