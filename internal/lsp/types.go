package lsp

import (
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
	clean := filepath.Clean(strings.TrimSpace(absPath))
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
	return filepath.Clean(filepath.FromSlash(p))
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
			s := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
			if len(s) > 160 {
				s = s[:160] + "…"
			}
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
		isTarget := cleanP == cleanPrimary
		rel := cleanP
		if r, err := filepath.Rel(worktreeRoot, cleanP); err == nil && !strings.HasPrefix(r, "..") {
			rel = filepath.ToSlash(r)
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
		msg := strings.TrimSpace(strings.ReplaceAll(e.d.Message, "\n", " "))
		if len(msg) > 220 {
			msg = msg[:220] + "…"
		}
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
