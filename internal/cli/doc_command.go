package cli

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hoxiai/hoxi/internal/attachment"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

func resolveSafeDocPath(rawPath, cwd string) (string, error) {
	cleaned := strings.TrimSpace(rawPath)
	if cleaned == "" {
		return "", fmt.Errorf("file path is required")
	}
	if !filepath.IsAbs(cleaned) {
		base := strings.TrimSpace(cwd)
		if base == "" {
			base, _ = os.Getwd()
		}
		cleaned = filepath.Join(base, cleaned)
	}
	abs, err := filepath.Abs(cleaned)
	if err != nil {
		return "", err
	}
	// Writers can create multiple directories. Resolve the deepest existing
	// ancestor and reject dangling links or other lookup failures.
	ancestor := abs
	for {
		_, err := os.Lstat(ancestor)
		if err == nil {
			break
		}
		parent := filepath.Dir(ancestor)
		if !os.IsNotExist(err) || parent == ancestor {
			return "", err
		}
		ancestor = parent
	}
	resolved, err := filepath.EvalSymlinks(ancestor)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(ancestor, abs)
	if err != nil {
		return "", err
	}
	if isDeniedDocPath(abs) || isDeniedDocPath(filepath.Join(resolved, rel)) {
		return "", fmt.Errorf("access to protected or credential path %q is forbidden", rawPath)
	}
	return abs, nil
}

func isDeniedDocPath(p string) bool {
	return strings.EqualFold(filepath.Base(p), "hoxi.json") || hoxipaths.IsDeniedDocOrSpreadsheetPath(p)
}

func runDocCommand(args []string, cwd string, stdin io.Reader, stdout, stderr io.Writer) int {
	action := "inspect"
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		printDocHelp(stdout)
		return 0
	}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action = strings.ToLower(strings.TrimSpace(args[0]))
		args = args[1:]
	}
	if action == "help" {
		printDocHelp(stdout)
		return 0
	}

	fs := flag.NewFlagSet("hoxi doc", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dir, filePath, sheetName, format string
	var maxRows, maxChars int
	var run DocAction
	fs.StringVar(&dir, "dir", cwd, "workspace directory")
	fs.StringVar(&filePath, "file", "", "target document file path")
	fs.StringVar(&filePath, "f", "", "shorthand for --file")
	switch action {
	case "inspect", "read", "extract":
		fs.StringVar(&sheetName, "sheet", "", "target worksheet name")
		fs.StringVar(&format, "format", "text", "output format for read: text | md | csv | tsv | json")
		fs.IntVar(&maxRows, "max-rows", 400, "maximum rows per sheet to read")
		fs.IntVar(&maxChars, "max-chars", 64000, "maximum characters to extract")
	default:
		subcmdMu.RLock()
		entry := docActions[action]
		subcmdMu.RUnlock()
		if entry.bind != nil {
			run = entry.bind(fs)
		}
		if run == nil {
			fmt.Fprintf(stderr, "Unknown doc action %q; see 'hoxi doc help' for available actions\n", action)
			return 2
		}
	}
	posArgs, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return 2
	}

	if filePath == "" && len(posArgs) > 0 {
		filePath = posArgs[0]
		posArgs = posArgs[1:]
	}

	targetPath, err := resolveSafeDocPath(filePath, dir)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	switch action {
	case "inspect":
		return runDocInspect(targetPath, maxRows, stdout, stderr)
	case "read", "extract":
		return runDocRead(targetPath, sheetName, format, maxRows, maxChars, stdout, stderr)
	default:
		return run(targetPath, SubcommandContext{Args: posArgs, Cwd: dir, Stdin: stdin, Stdout: stdout, Stderr: stderr})
	}
}

func runDocInspect(targetPath string, maxRows int, stdout, stderr io.Writer) int {
	info, err := os.Stat(targetPath)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if info.IsDir() {
		fmt.Fprintf(stderr, "Error: %s is a directory\n", targetPath)
		return 1
	}
	ext := strings.ToLower(filepath.Ext(targetPath))
	kind, mime, _ := attachment.ClassifyFile(filepath.Base(targetPath), "")

	type sheetSummary struct {
		Name      string   `json:"name"`
		Rows      int      `json:"rows"`
		Columns   int      `json:"columns"`
		Headers   []string `json:"headers,omitempty"`
		Truncated bool     `json:"truncated,omitempty"`
	}
	resp := map[string]any{
		"path":     targetPath,
		"filename": filepath.Base(targetPath),
		"ext":      ext,
		"kind":     kind,
		"mime":     mime,
		"size":     info.Size(),
	}

	if kind == attachment.KindSpreadsheet || attachment.IsSpreadsheetExt(ext) {
		sheets, sErr := attachment.ParseSpreadsheetFile(targetPath, maxRows)
		if sErr != nil {
			fmt.Fprintf(stderr, "Error parsing spreadsheet: %v\n", sErr)
			return 1
		}
		summaries := make([]sheetSummary, 0, len(sheets))
		for _, s := range sheets {
			maxCols := 0
			for _, r := range s.Rows {
				if len(r) > maxCols {
					maxCols = len(r)
				}
			}
			var headers []string
			if len(s.Rows) > 0 {
				headers = s.Rows[0]
			}
			rowCount := s.TotalRows
			if rowCount == 0 {
				rowCount = len(s.Rows)
			}
			summaries = append(summaries, sheetSummary{
				Name:      s.Name,
				Rows:      rowCount,
				Columns:   maxCols,
				Headers:   headers,
				Truncated: s.Truncated,
			})
		}
		resp["sheets"] = summaries
	} else {
		text := attachment.ExtractFileText(targetPath, 64000)
		lines := 0
		if text != "" {
			lines = strings.Count(text, "\n") + 1
		}
		resp["chars"] = len(text)
		resp["lines"] = lines
	}

	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(resp)
	return 0
}

func runDocRead(targetPath, sheetFilter, format string, maxRows, maxChars int, stdout, stderr io.Writer) int {
	if _, err := os.Stat(targetPath); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	ext := strings.ToLower(filepath.Ext(targetPath))
	isSheet := attachment.IsSpreadsheetExt(ext)
	fmtLower := strings.ToLower(strings.TrimSpace(format))

	if isSheet {
		sheets, err := attachment.ParseSpreadsheetFile(targetPath, maxRows)
		if err != nil {
			fmt.Fprintf(stderr, "Error reading spreadsheet: %v\n", err)
			return 1
		}
		if trimmed := strings.TrimSpace(sheetFilter); trimmed != "" {
			var filtered []attachment.SpreadsheetSheet
			for _, s := range sheets {
				if strings.EqualFold(s.Name, trimmed) {
					filtered = append(filtered, s)
				}
			}
			sheets = filtered
		}
		switch fmtLower {
		case "json":
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(map[string]any{"sheets": sheets})
			return 0
		case "csv", "tsv":
			var buf bytes.Buffer
			w := csv.NewWriter(&buf)
			if fmtLower == "tsv" {
				w.Comma = '\t'
			}
			for _, s := range sheets {
				for _, r := range s.Rows {
					_ = w.Write(r)
				}
			}
			w.Flush()
			_, _ = stdout.Write(buf.Bytes())
			return 0
		case "md", "markdown":
			_, _ = io.WriteString(stdout, formatSheetsAsMarkdown(sheets)+"\n")
			return 0
		default:
			_, _ = io.WriteString(stdout, attachment.FormatSpreadsheetSheets(sheets)+"\n")
			return 0
		}
	}

	text := attachment.ExtractFileText(targetPath, maxChars)
	if fmtLower == "json" {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{
			"path":    targetPath,
			"content": text,
		})
		return 0
	}
	_, _ = io.WriteString(stdout, text+"\n")
	return 0
}

func formatSheetsAsMarkdown(sheets []attachment.SpreadsheetSheet) string {
	var out strings.Builder
	for _, s := range sheets {
		if len(s.Rows) == 0 {
			continue
		}
		if out.Len() > 0 {
			out.WriteString("\n\n")
		}
		out.WriteString("### " + s.Name + "\n\n")
		maxCols := 0
		for _, r := range s.Rows {
			if len(r) > maxCols {
				maxCols = len(r)
			}
		}
		if maxCols == 0 {
			continue
		}
		for rIdx, r := range s.Rows {
			out.WriteString("|")
			for cIdx := 0; cIdx < maxCols; cIdx++ {
				val := ""
				if cIdx < len(r) {
					val = strings.ReplaceAll(r[cIdx], "|", "\\|")
				}
				out.WriteString(" " + val + " |")
			}
			out.WriteByte('\n')
			if rIdx == 0 {
				out.WriteString("|")
				for cIdx := 0; cIdx < maxCols; cIdx++ {
					out.WriteString(" --- |")
				}
				out.WriteByte('\n')
			}
		}
	}
	return strings.TrimSpace(out.String())
}

func printDocHelp(w io.Writer) {
	fmt.Fprint(w, `Usage:
  hoxi doc inspect <file>                                     Inspect document/spreadsheet metadata & sheets
  hoxi doc read <file> [--sheet <name>] [--format text|md|csv|tsv|json]
                                                              Extract text or structured rows from PDF/Excel/Word/PPT
`)
	var lines []string
	subcmdMu.RLock()
	for _, entry := range docActions {
		if entry.usage != "" {
			lines = append(lines, entry.usage)
		}
	}
	subcmdMu.RUnlock()
	slices.Sort(lines)
	for _, line := range lines {
		fmt.Fprintln(w, line)
	}
}
