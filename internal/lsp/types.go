package lsp

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode/utf16"
)

// Position represents a 0-based LSP line and UTF-16 code unit offset.
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

// Range is a half-open LSP range [Start, End).
type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// Location points to a file URI and range returned by LSP navigation requests.
type Location struct {
	URI      string `json:"uri"`
	Path     string `json:"path,omitempty"`
	RelPath  string `json:"relPath,omitempty"`
	Range    Range  `json:"range"`
	Preview  string `json:"preview,omitempty"`
	ServerID string `json:"serverID,omitempty"`
}

// Diagnostic represents one compiler/typechecker finding from publishDiagnostics.
type Diagnostic struct {
	Range    Range  `json:"range"`
	Severity int    `json:"severity,omitempty"` // 1=Error, 2=Warning, 3=Info, 4=Hint
	Code     any    `json:"code,omitempty"`
	Source   string `json:"source,omitempty"`
	Message  string `json:"message"`
}

// ServerStatus reports the live state of a language server for /api/hoxi/lsp.
type ServerStatus struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Root    string `json:"root"`
	Status  string `json:"status"` // "connected" | "disconnected"
	Active  bool   `json:"active"`
	Mode    string `json:"mode,omitempty"` // "lsp" | "cli_fallback"
	Binary  string `json:"binary,omitempty"`
	OpenDoc int    `json:"openDocuments,omitempty"`
}

// PathToURI converts a clean local filesystem path into an RFC 8089 file:// URI.
func PathToURI(absPath string) string {
	clean := normalizeDriveCase(filepath.Clean(strings.TrimSpace(absPath)))
	slash := filepath.ToSlash(clean)
	if runtime.GOOS == "windows" {
		if len(slash) >= 2 && slash[1] == ':' {
			slash = "/" + slash
		}
	} else if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	u := &url.URL{Scheme: "file", Path: slash}
	return u.String()
}

// URIToPath converts a file:// URI back into a clean local filesystem path.
func URIToPath(rawURI string) string {
	u, err := url.Parse(strings.TrimSpace(rawURI))
	if err != nil || u.Scheme != "file" {
		return ""
	}
	p := u.Path
	if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	return normalizeDriveCase(filepath.Clean(filepath.FromSlash(p)))
}

func normalizeDriveCase(p string) string {
	if runtime.GOOS == "windows" && len(p) >= 2 && p[1] == ':' && p[0] >= 'a' && p[0] <= 'z' {
		return strings.ToUpper(p[:1]) + p[1:]
	}
	return p
}

// canonicalizeLSPPath normalizes symlinks (falling back to the parent directory
// when the target file was just deleted) and Windows drive letter casing so
// initialize rootUri, didOpen/didClose, and publishDiagnostics URIs always match.
func canonicalizeLSPPath(p string) string {
	clean := normalizeDriveCase(filepath.Clean(strings.TrimSpace(p)))
	if clean == "" {
		return ""
	}
	if realPath, err := filepath.EvalSymlinks(clean); err == nil && realPath != "" {
		return normalizeDriveCase(filepath.Clean(realPath))
	}
	dir := filepath.Dir(clean)
	if dir != "" && dir != clean {
		if realDir, err := filepath.EvalSymlinks(dir); err == nil && realDir != "" {
			return normalizeDriveCase(filepath.Join(filepath.Clean(realDir), filepath.Base(clean)))
		}
	}
	return clean
}

func sameDiagPath(a, b string) bool {
	ca := canonicalizeLSPPath(a)
	cb := canonicalizeLSPPath(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

// utf16Offset converts a UTF-8 byte offset within line into an LSP UTF-16 code unit offset.
func utf16Offset(line string, byteOffset int) int {
	if byteOffset <= 0 {
		return 0
	}
	if byteOffset > len(line) {
		byteOffset = len(line)
	}
	return len(utf16.Encode([]rune(line[:byteOffset])))
}

func isIdentRune(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

func findIdentifierByteOffset(line, symbol string) int {
	if symbol == "" || line == "" {
		return -1
	}
	// Strip receiver/qualifier prefixes like "(*Service).Foo" or "pkg.Foo" when searching line text.
	needle := symbol
	if dot := strings.LastIndexByte(needle, '.'); dot >= 0 && dot+1 < len(needle) {
		needle = needle[dot+1:]
	}
	start := 0
	for start < len(line) {
		idx := strings.Index(line[start:], needle)
		if idx < 0 {
			return -1
		}
		abs := start + idx
		leftOK := abs == 0 || !isIdentRune(line[abs-1])
		rightPos := abs + len(needle)
		rightOK := rightPos >= len(line) || !isIdentRune(line[rightPos])
		if leftOK && rightOK {
			return abs
		}
		start = abs + 1
	}
	return -1
}

// ResolveSymbolPosition maps a 1-based line, optional 1-based column, and/or
// symbol name inside filePath into an exact 0-based LSP (line, UTF-16 character).
// When symbol is provided, it locates the identifier on line1 (checking ±5
// neighboring lines if line1 is slightly off, or scanning the whole file when
// line1 <= 0) so LLM callers never need to manually count UTF-16 columns.
func ResolveSymbolPosition(filePath string, line1, col1 int, symbol string) (Position, bool) {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return Position{}, false
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	if len(lines) == 0 {
		return Position{}, false
	}
	sym := strings.TrimSpace(symbol)
	if sym != "" {
		if line1 > 0 && line1 <= len(lines) {
			idx0 := line1 - 1
			if bOff := findIdentifierByteOffset(lines[idx0], sym); bOff >= 0 {
				return Position{Line: idx0, Character: utf16Offset(lines[idx0], bOff)}, true
			}
			// Fuzzy ±5 line search around line1.
			for delta := 1; delta <= 5; delta++ {
				for _, cand := range []int{idx0 - delta, idx0 + delta} {
					if cand >= 0 && cand < len(lines) {
						if bOff := findIdentifierByteOffset(lines[cand], sym); bOff >= 0 {
							return Position{Line: cand, Character: utf16Offset(lines[cand], bOff)}, true
						}
					}
				}
			}
		}
		// Scan file preferring declaration lines over arbitrary references.
		firstAny := Position{Line: -1}
		for i, line := range lines {
			bOff := findIdentifierByteOffset(line, sym)
			if bOff < 0 {
				continue
			}
			pos := Position{Line: i, Character: utf16Offset(line, bOff)}
			if firstAny.Line < 0 {
				firstAny = pos
			}
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "func ") ||
				strings.HasPrefix(trimmed, "type ") ||
				strings.HasPrefix(trimmed, "class ") ||
				strings.HasPrefix(trimmed, "interface ") ||
				strings.HasPrefix(trimmed, "export ") ||
				strings.HasPrefix(trimmed, "def ") ||
				strings.HasPrefix(trimmed, "async def ") ||
				strings.HasPrefix(trimmed, "pub fn ") ||
				strings.HasPrefix(trimmed, "fn ") ||
				strings.HasPrefix(trimmed, "struct ") {
				return pos, true
			}
		}
		if firstAny.Line >= 0 {
			return firstAny, true
		}
	}

	if line1 <= 0 || line1 > len(lines) {
		return Position{}, false
	}
	idx0 := line1 - 1
	line := lines[idx0]
	if col1 > 0 {
		byteOff := 0
		runeIdx := 0
		for off := range line {
			if runeIdx >= col1-1 {
				byteOff = off
				break
			}
			runeIdx++
			byteOff = len(line)
		}
		return Position{Line: idx0, Character: utf16Offset(line, byteOff)}, true
	}
	// Default to first non-whitespace character on line1.
	firstNonWS := len(line) - len(strings.TrimLeft(line, " \t"))
	return Position{Line: idx0, Character: utf16Offset(line, firstNonWS)}, true
}

func readLinePreview(filePath string, line0 int) string {
	if filePath == "" || line0 < 0 {
		return ""
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return ""
	}
	cur := 0
	text := string(raw)
	for len(text) > 0 {
		line, rest, found := strings.Cut(text, "\n")
		if cur == line0 {
			s := truncateUTF8Ellipsis(strings.TrimSpace(strings.TrimSuffix(line, "\r")), 160)
			return s
		}
		if !found {
			break
		}
		cur++
		text = rest
	}
	return ""
}

// FormatDiagnostics formats primary-file and cross-file workspace LSP diagnostics
// cleanly for tool output consumption.
func FormatDiagnostics(serverID, worktreeRoot, primaryPath string, byPath map[string][]Diagnostic, maxLines int) string {
	if maxLines <= 0 {
		maxLines = 25
	}
	cleanPrimary := filepath.Clean(primaryPath)
	type diagEntry struct {
		rel      string
		isTarget bool
		d        Diagnostic
	}
	var entries []diagEntry
	errCount := 0
	warnCount := 0

	paths := make([]string, 0, len(byPath))
	for p := range byPath {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	for _, p := range paths {
		cleanP := filepath.Clean(p)
		isTarget := sameDiagPath(cleanP, cleanPrimary)
		rel := cleanP
		if r, ok := relWithin(worktreeRoot, cleanP); ok {
			rel = r
		}
		for _, d := range byPath[p] {
			sev := d.Severity
			if sev == 0 {
				sev = 1
			}
			// Report errors everywhere in workspace, warnings only on the edited file
			// to avoid noisy pre-existing warnings from unrelated files.
			if sev == 1 {
				errCount++
				entries = append(entries, diagEntry{rel: rel, isTarget: isTarget, d: d})
			} else if sev == 2 && isTarget {
				warnCount++
				entries = append(entries, diagEntry{rel: rel, isTarget: true, d: d})
			}
		}
	}

	if len(entries) == 0 {
		return fmt.Sprintf("Passed: %s LSP (0 errors).", serverID)
	}

	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].isTarget != entries[j].isTarget {
			return entries[i].isTarget
		}
		if entries[i].d.Severity != entries[j].d.Severity {
			return entries[i].d.Severity < entries[j].d.Severity
		}
		if entries[i].rel != entries[j].rel {
			return entries[i].rel < entries[j].rel
		}
		return entries[i].d.Range.Start.Line < entries[j].d.Range.Start.Line
	})

	var b strings.Builder
	fmt.Fprintf(&b, "[%s LSP] %d error(s), %d warning(s):\n", serverID, errCount, warnCount)
	shown := 0
	for _, e := range entries {
		if shown >= maxLines {
			fmt.Fprintf(&b, "... (+%d more diagnostics)\n", len(entries)-shown)
			break
		}
		sevLabel := "error"
		if e.d.Severity == 2 {
			sevLabel = "warning"
		}
		msg := truncateUTF8Ellipsis(strings.TrimSpace(strings.ReplaceAll(e.d.Message, "\n", " ")), 220)
		fmt.Fprintf(&b, "%s:%d:%d: %s: %s\n",
			e.rel,
			e.d.Range.Start.Line+1,
			e.d.Range.Start.Character+1,
			sevLabel,
			msg,
		)
		shown++
	}
	return strings.TrimSpace(b.String())
}

func parseLocations(raw json.RawMessage, worktreeRoot, serverID string) []Location {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	type rawLoc struct {
		URI            string `json:"uri"`
		Range          Range  `json:"range"`
		TargetURI      string `json:"targetUri"`
		TargetRange    Range  `json:"targetRange"`
		TargetSelRange Range  `json:"targetSelectionRange"`
	}
	var items []rawLoc
	if strings.HasPrefix(trimmed, "[") {
		_ = json.Unmarshal(raw, &items)
	} else {
		var single rawLoc
		if json.Unmarshal(raw, &single) == nil {
			items = []rawLoc{single}
		}
	}
	out := make([]Location, 0, len(items))
	seen := make(map[string]bool)
	for _, it := range items {
		uri := it.URI
		rng := it.Range
		if uri == "" && it.TargetURI != "" {
			uri = it.TargetURI
			rng = it.TargetSelRange
			if rng.Start.Line == 0 && rng.End.Line == 0 && it.TargetRange.End.Line > 0 {
				rng = it.TargetRange
			}
		}
		p := URIToPath(uri)
		if p == "" || isSensitivePathInRoot(worktreeRoot, p) {
			continue
		}
		key := fmt.Sprintf("%s:%d:%d", p, rng.Start.Line, rng.Start.Character)
		if seen[key] {
			continue
		}
		seen[key] = true
		rel := p
		inWorktree := worktreeRoot == ""
		if worktreeRoot != "" {
			if r, ok := relWithin(worktreeRoot, p); ok {
				inWorktree = true
				rel = r
			}
		}
		preview := ""
		if inWorktree {
			preview = readLinePreview(p, rng.Start.Line)
		}
		out = append(out, Location{
			URI:      uri,
			Path:     p,
			RelPath:  rel,
			Range:    rng,
			Preview:  preview,
			ServerID: serverID,
		})
	}
	return out
}

func truncateUTF8Ellipsis(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

func parseHoverText(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var hover struct {
		Contents json.RawMessage `json:"contents"`
	}
	if json.Unmarshal(raw, &hover) != nil || len(hover.Contents) == 0 {
		return ""
	}
	var asStr string
	if json.Unmarshal(hover.Contents, &asStr) == nil {
		return strings.TrimSpace(asStr)
	}
	var markup struct {
		Kind  string `json:"kind"`
		Value string `json:"value"`
	}
	if json.Unmarshal(hover.Contents, &markup) == nil && strings.TrimSpace(markup.Value) != "" {
		return strings.TrimSpace(markup.Value)
	}
	var arr []json.RawMessage
	if json.Unmarshal(hover.Contents, &arr) == nil {
		var parts []string
		for _, item := range arr {
			var s string
			if json.Unmarshal(item, &s) == nil && strings.TrimSpace(s) != "" {
				parts = append(parts, strings.TrimSpace(s))
				continue
			}
			var obj struct {
				Language string `json:"language"`
				Value    string `json:"value"`
			}
			if json.Unmarshal(item, &obj) == nil && strings.TrimSpace(obj.Value) != "" {
				parts = append(parts, strings.TrimSpace(obj.Value))
			}
		}
		return strings.Join(parts, "\n\n")
	}
	return ""
}
