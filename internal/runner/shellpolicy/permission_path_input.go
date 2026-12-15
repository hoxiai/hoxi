package shellpolicy

import (
	"encoding/json"
	"path/filepath"
	"strings"
)

const (
	maxSelectorBraceDepth      = 6
	maxSelectorBraceCandidates = 64
)

// HasRiskySearchSelector checks filename selectors in structured tool calls.
// Grep's pattern matches file contents. Glob's pattern selects files.
// Selector keys are matched case-insensitively so mixed-case JSON keys
// (e.g. `PATTERN`) cannot slip past Go's case-insensitive JSON unmarshaling.
func HasRiskySearchSelector(tool string, args map[string]interface{}) bool {
	if len(args) == 0 {
		return false
	}
	tool = strings.ToLower(strings.TrimSpace(tool))
	checkPattern := tool != "grep" && tool != "search_file_content"
	for key, rawVal := range args {
		lk := strings.ToLower(strings.TrimSpace(key))
		if lk != "glob" && lk != "include" && !(checkPattern && lk == "pattern") {
			continue
		}
		for _, value := range stringList(rawVal) {
			if strings.HasPrefix(value, `"`) && strings.HasSuffix(value, `"`) {
				var decoded string
				if json.Unmarshal([]byte(value), &decoded) != nil {
					return true
				}
				value = strings.TrimSpace(decoded)
			}
			p := strings.ReplaceAll(value, `\`, "/")
			if isRiskySearchSelectorPattern(p) {
				return true
			}
		}
	}
	return false
}

func isRiskySearchSelectorAtom(p string) bool {
	return strings.HasPrefix(p, "/") ||
		strings.HasPrefix(p, "~") ||
		(len(p) >= 2 && p[1] == ':') ||
		strings.Contains("/"+p+"/", "/../") ||
		isSecretFilePathLexical(p) ||
		isSensitiveExternalReadPath(p)
}

func isRiskySearchSelectorPattern(p string) bool {
	if !strings.ContainsAny(p, "{}") {
		return isRiskySearchSelectorAtom(p)
	}
	candidates, ok := expandSelectorBraces(p, 0)
	if !ok {
		return true
	}
	for _, cand := range candidates {
		if isRiskySearchSelectorAtom(strings.TrimSpace(cand)) {
			return true
		}
	}
	return false
}

func expandSelectorBraces(p string, depth int) ([]string, bool) {
	if !strings.ContainsAny(p, "{}") {
		return []string{p}, true
	}
	if depth >= maxSelectorBraceDepth {
		return nil, false
	}
	openIdx := strings.IndexByte(p, '{')
	if openIdx == -1 {
		return nil, false
	}
	if strings.ContainsAny(p[:openIdx], "}") {
		return nil, false
	}
	closeIdx := -1
	nesting := 0
	var parts []string
	partStart := openIdx + 1
	for i := openIdx; i < len(p); i++ {
		switch p[i] {
		case '{':
			nesting++
		case '}':
			nesting--
			if nesting == 0 {
				parts = append(parts, p[partStart:i])
				closeIdx = i
			}
		case ',':
			if nesting == 1 {
				parts = append(parts, p[partStart:i])
				partStart = i + 1
			}
		}
		if closeIdx != -1 {
			break
		}
	}
	if closeIdx == -1 {
		return nil, false
	}
	// Reject brace range expressions (`{a..z}`, `{m..o}`) or parent traversal inside braces.
	if strings.Contains(p[openIdx+1:closeIdx], "..") {
		return nil, false
	}
	prefix := p[:openIdx]
	suffix := p[closeIdx+1:]
	var out []string
	for _, part := range parts {
		expandedPart, ok := expandSelectorBraces(part, depth+1)
		if !ok {
			return nil, false
		}
		for _, ep := range expandedPart {
			if isRiskySearchSelectorAtom(strings.TrimSpace(ep)) {
				return nil, false
			}
			rest, ok := expandSelectorBraces(prefix+ep+suffix, depth+1)
			if !ok {
				return nil, false
			}
			if len(out)+len(rest) > maxSelectorBraceCandidates {
				return nil, false
			}
			out = append(out, rest...)
		}
	}
	return out, true
}

// SplitGlobPatternPrefix splits a glob pattern that carries a leading static
// directory prefix crossing workspace boundaries (leading `..` segments, a
// leading `/`, or a Windows drive root) into (prefix, suffix, true).
//
// It fails closed (ok=false) on empty strings, control characters, tilde/UNC
// roots, bare filesystem or drive roots, malformed JSON quotes, and mid-path
// `..` after a named segment (e.g. `link/../other` or `/a/../b`). Callers must
// still resolve `prefix` (with symlink evaluation) against allowed workspace
// roots and verify `suffix` with HasRiskySearchSelector.
func SplitGlobPatternPrefix(raw string) (prefix, suffix string, ok bool) {
	value := strings.TrimSpace(raw)
	if strings.HasPrefix(value, `"`) && strings.HasSuffix(value, `"`) {
		var decoded string
		if json.Unmarshal([]byte(value), &decoded) != nil {
			return "", "", false
		}
		value = strings.TrimSpace(decoded)
	}
	if value == "" || strings.ContainsAny(value, "\x00\r\n") || strings.HasPrefix(value, "~") {
		return "", "", false
	}
	if strings.HasPrefix(value, "//") || strings.HasPrefix(value, `\\`) {
		return "", "", false
	}
	usesBackslashSep := filepath.Separator == '\\' || isWindowsDriveAbs(value) || strings.HasPrefix(value, `..\`)
	cut := strings.IndexAny(value, "*?[]{}")
	if cut == -1 {
		cut = len(value)
	} else if !usesBackslashSep {
		bs := 0
		for i := cut - 1; i >= 0 && value[i] == '\\'; i-- {
			bs++
		}
		if bs%2 == 1 {
			cut--
		}
	}
	head := value[:cut]
	var lastSep int
	if usesBackslashSep {
		lastSep = strings.LastIndexAny(head, `/\`)
	} else {
		lastSep = strings.LastIndexByte(head, '/')
	}
	if lastSep == -1 {
		return "", "", false
	}
	if lastSep == 0 && strings.HasPrefix(value, "/") {
		return "", "", false
	}
	rawPrefix := value[:lastSep]
	rawSuffix := value[lastSep+1:]
	if usesBackslashSep {
		rawSuffix = strings.TrimLeft(strings.ReplaceAll(rawSuffix, `\`, "/"), "/")
	} else {
		rawSuffix = strings.TrimLeft(rawSuffix, "/")
	}
	if rawSuffix == "" {
		if cut < len(value) {
			return "", "", false
		}
		rawSuffix = "**/*"
	}
	normPrefix := rawPrefix
	if usesBackslashSep {
		normPrefix = strings.ReplaceAll(normPrefix, `\`, "/")
	}
	normPrefix = strings.TrimRight(normPrefix, "/")
	if normPrefix == "" || isWindowsDriveRoot(normPrefix) {
		return "", "", false
	}
	isDrive := isWindowsDriveAbs(normPrefix)
	isCrossRoot := strings.HasPrefix(normPrefix, "/") || isDrive || strings.Contains("/"+normPrefix+"/", "/../")
	if !isCrossRoot {
		return "", "", false
	}
	seenNamed := strings.HasPrefix(normPrefix, "/") || isDrive
	for _, seg := range strings.Split(normPrefix, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			if seenNamed {
				return "", "", false
			}
			continue
		}
		seenNamed = true
	}
	return normPrefix, rawSuffix, true
}

// Check original spellings before shared permission helpers trim or resolve
// them. Each narrow read exception supplies its own invalid-path predicate.
func hasAmbiguousPermissionPathInput(item map[string]interface{}, invalid func(string) bool) bool {
	meta := itemMetadata(item)
	var check func(interface{}) bool
	check = func(value interface{}) bool {
		switch v := value.(type) {
		case string:
			return invalid(v)
		case []string:
			for _, p := range v {
				if check(p) {
					return true
				}
			}
		case []interface{}:
			for _, p := range v {
				if check(p) {
					return true
				}
			}
		case map[string]interface{}:
			for _, key := range append([]string{"movePath"}, toolArgPathKeys...) {
				if check(v[key]) {
					return true
				}
			}
		}
		return false
	}
	if perm := permissionName(item); perm == "read" || perm == "external_directory" {
		if check(item["patterns"]) || check(item["pattern"]) || check(item["always"]) {
			return true
		}
	}
	for _, key := range []string{"filepath", "filePath", "path", "target", "parentDir", "dir", "directories", "files"} {
		if check(meta[key]) {
			return true
		}
	}
	args := meta["args"]
	if raw, ok := args.(string); ok {
		var parsed map[string]interface{}
		if json.Unmarshal([]byte(raw), &parsed) == nil {
			args = parsed
		}
	}
	if m, ok := args.(map[string]interface{}); ok && isEditSnippetTargetKey(permissionToolNameForArgs(item), m) {
		for _, key := range append([]string{"movePath"}, toolArgPathKeys...) {
			if strings.EqualFold(key, "target") {
				continue
			}
			if check(m[key]) {
				return true
			}
		}
		return false
	}
	return check(args)
}
