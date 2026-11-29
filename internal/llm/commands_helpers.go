package llm

import (
	"encoding/json"
	"os"
	"strings"
)

func parseSimpleFrontmatter(content string) (map[string]string, string) {
	out := make(map[string]string)
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(norm, "---\n") {
		return out, content
	}
	rest := norm[4:]
	endIdx := strings.Index(rest, "\n---\n")
	sepLen := 5
	if endIdx < 0 && strings.HasSuffix(rest, "\n---") {
		endIdx = len(rest) - 4
		sepLen = 4
	}
	if endIdx < 0 {
		return out, content
	}
	header := rest[:endIdx]
	body := rest[endIdx+sepLen:]
	section := ""
	for _, rawLine := range strings.Split(header, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indented := len(rawLine) > 0 && (rawLine[0] == ' ' || rawLine[0] == '\t')
		colon := strings.IndexByte(trimmed, ':')
		if colon <= 0 {
			continue
		}
		k := strings.TrimSpace(trimmed[:colon])
		v := strings.Trim(strings.TrimSpace(trimmed[colon+1:]), `"'`)
		if !indented {
			if v == "" {
				section = strings.ToLower(k)
				continue
			}
			section = ""
			out[k] = v
		} else if section != "" {
			out[section+"."+strings.ToLower(k)] = v
		}
	}
	return out, body
}

func firstMarkdownSummaryLine(s string) string {
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#>-* "))
		if t == "" {
			continue
		}
		if len(t) > 120 {
			return t[:117] + "..."
		}
		return t
	}
	return ""
}

func readJSONMapFile(path string) map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	return doc
}

func firstNonEmptyString(vals ...any) string {
	for _, v := range vals {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func firstNonEmptyStrVal(vals ...string) string {
	for _, s := range vals {
		if strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func boolVal(v any) bool {
	b, _ := v.(bool)
	return b
}
