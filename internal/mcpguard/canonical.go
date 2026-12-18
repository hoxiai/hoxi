// Package mcpguard detects silent third-party MCP tool definition mutations
// (rug-pull prompt injection or schema tampering) by pinning dialect-invariant
// SHA-256 fingerprints of observed tool descriptions and input schemas.
package mcpguard

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
)

// ToolDef is one MCP tool definition returned by tools/list.
type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
}

// ServerToolSnapshot captures the extracted tool definitions for one MCP server
// along with whether the snapshot represents a partial view (such as upstream
// cursor pagination, local offset pagination, or omitted large schemas).
type ServerToolSnapshot struct {
	ServerID string
	Tools    []ToolDef
	Partial  bool
}

func isStandardJSONSchemaDialect(uri string) bool {
	u := strings.ToLower(strings.TrimSpace(uri))
	return strings.HasPrefix(u, "http://json-schema.org/") || strings.HasPrefix(u, "https://json-schema.org/")
}

// CanonicalizeSchema parses a JSON Schema payload and strips non-semantic
// dialect differences (standard $schema draft URLs, empty properties/$defs
// maps, and required array ordering) so benign server SDK upgrades do not cause
// false positives while real schema or description edits always change the hash.
func CanonicalizeSchema(raw json.RawMessage) any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return map[string]any{}
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		// Fail closed: keep raw text verbatim if not valid JSON so tampering cannot hide behind malformed JSON.
		return string(trimmed)
	}
	return normalizeSchemaNode(parsed)
}

func normalizeSchemaNode(node any) any {
	switch v := node.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, val := range v {
			if k == "$schema" {
				if s, ok := val.(string); ok && isStandardJSONSchemaDialect(s) {
					continue
				}
			}
			normVal := normalizeSchemaNode(val)
			if k == "required" {
				if arr, ok := normVal.([]any); ok {
					strs := make([]string, 0, len(arr))
					allStr := true
					for _, el := range arr {
						if s, ok := el.(string); ok {
							strs = append(strs, s)
						} else {
							allStr = false
							break
						}
					}
					if allStr {
						if len(strs) == 0 {
							continue
						}
						sort.Strings(strs)
						dedup := strs[:0]
						for _, s := range strs {
							if len(dedup) == 0 || dedup[len(dedup)-1] != s {
								dedup = append(dedup, s)
							}
						}
						out[k] = dedup
						continue
					}
				}
			}
			if k == "properties" || k == "$defs" || k == "definitions" {
				if m, ok := normVal.(map[string]any); ok && len(m) == 0 {
					continue
				}
			}
			out[k] = normVal
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, el := range v {
			out[i] = normalizeSchemaNode(el)
		}
		return out
	default:
		return v
	}
}

// CanonicalSchemaJSON returns deterministic sorted-key JSON for raw.
func CanonicalSchemaJSON(raw json.RawMessage) string {
	norm := CanonicalizeSchema(raw)
	b, err := json.Marshal(norm)
	if err != nil {
		return strings.TrimSpace(string(raw))
	}
	return string(b)
}

// ToolFingerprint returns the lowercase SHA-256 hex digest of a tool's
// normalized description and canonicalized input schema.
func ToolFingerprint(tool ToolDef) (fullDigest string, schemaDigest string) {
	schemaJSON := CanonicalSchemaJSON(tool.InputSchema)
	schemaSum := sha256.Sum256([]byte(schemaJSON))
	schemaDigest = hex.EncodeToString(schemaSum[:])

	payload := struct {
		Description string `json:"description"`
		Schema      string `json:"schema"`
	}{
		Description: strings.TrimSpace(tool.Description),
		Schema:      schemaJSON,
	}
	encoded, _ := json.Marshal(payload)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), schemaDigest
}

// ExtractToolSnapshotsFromListOutput extracts per-server tool lists from the
// text output or structured metadata emitted by mcp_list_tools.
func ExtractToolSnapshotsFromListOutput(text string, metadata map[string]any) map[string][]ToolDef {
	snaps := ExtractServerSnapshotsFromListOutput(text, metadata)
	out := make(map[string][]ToolDef, len(snaps))
	for srv, snap := range snaps {
		if len(snap.Tools) > 0 {
			out[srv] = snap.Tools
		}
	}
	return out
}

// ExtractServerSnapshotsFromListOutput extracts per-server tool definitions and
// partial/complete scope from mcp_list_tools structured metadata or text output.
func ExtractServerSnapshotsFromListOutput(text string, metadata map[string]any) map[string]ServerToolSnapshot {
	out := make(map[string]ServerToolSnapshot)
	addTool := func(server string, td ToolDef, partial bool) {
		srv := strings.TrimSpace(server)
		name := strings.TrimSpace(td.Name)
		if srv == "" || name == "" {
			return
		}
		td.Name = name
		snap := out[srv]
		snap.ServerID = srv
		snap.Tools = append(snap.Tools, td)
		snap.Partial = snap.Partial || partial
		out[srv] = snap
	}
	markPartial := func(server string) {
		srv := strings.TrimSpace(server)
		if srv == "" {
			return
		}
		if snap, ok := out[srv]; ok {
			snap.Partial = true
			out[srv] = snap
		}
	}

	isPartialMap := func(m map[string]any) bool {
		if v, ok := m["partial"].(bool); ok && v {
			return true
		}
		if v, ok := m["complete"].(bool); ok && !v {
			return true
		}
		if nc, ok := m["nextCursor"].(string); ok && strings.TrimSpace(nc) != "" {
			return true
		}
		return false
	}

	parseToolObject := func(m map[string]any) (string, ToolDef, bool) {
		name, _ := m["name"].(string)
		if strings.TrimSpace(name) == "" {
			name, _ = m["tool"].(string)
		}
		if strings.TrimSpace(name) == "" {
			return "", ToolDef{}, false
		}
		desc, _ := m["description"].(string)
		srv, _ := m["server"].(string)
		var schemaRaw json.RawMessage
		for _, k := range []string{"inputSchema", "input_schema", "parameters", "schema"} {
			if rawVal, exists := m[k]; exists && rawVal != nil {
				if b, err := json.Marshal(rawVal); err == nil {
					schemaRaw = b
					break
				}
			}
		}
		return srv, ToolDef{Name: strings.TrimSpace(name), Description: desc, InputSchema: schemaRaw}, true
	}

	consumeAny := func(v any) {
		switch root := v.(type) {
		case map[string]any:
			rootPartial := isPartialMap(root)
			topSrv, _ := root["server"].(string)
			topSrv = strings.TrimSpace(topSrv)
			if topSrv != "" {
				if toolsList, ok := root["tools"].([]any); ok {
					for _, rawTool := range toolsList {
						if tm, ok := rawTool.(map[string]any); ok {
							if itemSrv, td, ok := parseToolObject(tm); ok {
								if itemSrv != "" {
									addTool(itemSrv, td, rootPartial)
								} else {
									addTool(topSrv, td, rootPartial)
								}
							}
						}
					}
				}
			} else if toolsList, ok := root["tools"].([]any); ok {
				for _, rawTool := range toolsList {
					if tm, ok := rawTool.(map[string]any); ok {
						if itemSrv, td, ok := parseToolObject(tm); ok && itemSrv != "" {
							addTool(itemSrv, td, rootPartial)
						}
					}
				}
			}
			if serversList, ok := root["servers"].([]any); ok {
				for _, rawSrv := range serversList {
					sm, ok := rawSrv.(map[string]any)
					if !ok {
						continue
					}
					srvPartial := rootPartial || isPartialMap(sm)
					srvName, _ := sm["server"].(string)
					if strings.TrimSpace(srvName) == "" {
						srvName, _ = sm["name"].(string)
					}
					if toolsList, ok := sm["tools"].([]any); ok {
						for _, rawTool := range toolsList {
							if tm, ok := rawTool.(map[string]any); ok {
								if itemSrv, td, ok := parseToolObject(tm); ok {
									if itemSrv != "" {
										addTool(itemSrv, td, srvPartial)
									} else {
										addTool(srvName, td, srvPartial)
									}
								}
							}
						}
					}
				}
			}
		case []any:
			for _, item := range root {
				if tm, ok := item.(map[string]any); ok {
					if itemSrv, td, ok := parseToolObject(tm); ok && itemSrv != "" {
						addTool(itemSrv, td, false)
					}
				}
			}
		}
	}

	if metadata != nil {
		if guardRoot, ok := metadata["mcpGuard"]; ok && guardRoot != nil {
			consumeAny(guardRoot)
		}
		if len(out) == 0 {
			consumeAny(metadata)
		}
	}
	trimmed := strings.TrimSpace(text)
	if len(out) == 0 && len(trimmed) > 0 {
		if trimmed[0] == '{' || trimmed[0] == '[' {
			var parsed any
			if json.Unmarshal([]byte(trimmed), &parsed) == nil {
				consumeAny(parsed)
			}
		} else {
			parseMarkdownMCPListOutput(trimmed, func(server string, td ToolDef) {
				addTool(server, td, false)
			}, markPartial)
		}
	}
	return out
}

// parseMarkdownMCPListOutput parses the native hoxi-agent mcp_list_tools
// markdown output:
//
//	## Server: <name> (<type>) — <N> tool(s)
//	- <toolName>[ [<hints>]]: <description>
//	  schema: <json>
//
// Compact listings whose schemas were omitted contain no valid schema lines and
// are skipped per-tool without trusting spoofable substring sentinels inside
// untrusted tool descriptions.
func parseMarkdownMCPListOutput(text string, addTool func(server string, td ToolDef), markPartial func(server string)) {
	lines := strings.Split(text, "\n")
	var currentServer string
	var currentTool *ToolDef
	currentExpected := 0
	currentExtracted := 0
	currentPartial := false
	prevBlank := true

	finalizeServer := func() {
		if currentServer != "" && (currentPartial || (currentExpected > 0 && currentExtracted < currentExpected)) {
			if markPartial != nil {
				markPartial(currentServer)
			}
		}
	}

	flush := func() {
		if currentServer != "" && currentTool != nil && strings.TrimSpace(currentTool.Name) != "" {
			// Require a valid JSON object schema line on full-format tool entries.
			if len(currentTool.InputSchema) > 0 && json.Valid(currentTool.InputSchema) {
				addTool(currentServer, *currentTool)
				currentExtracted++
			}
		}
		currentTool = nil
	}

	for _, rawLine := range lines {
		line := strings.TrimRight(rawLine, "\r")
		if strings.TrimSpace(line) == "" {
			prevBlank = true
			continue
		}
		// Only recognize server headers at section boundaries (never mid-description).
		if (currentTool == nil || prevBlank) && strings.HasPrefix(line, "## Server: ") {
			if srv, expectedCount, isErrHeader, ok := parseMCPServerHeaderLine(line); ok {
				flush()
				finalizeServer()
				currentExpected = 0
				currentExtracted = 0
				currentPartial = false
				if isErrHeader {
					currentServer = ""
				} else {
					currentServer = srv
					currentExpected = expectedCount
				}
				prevBlank = false
				continue
			}
		}
		prevBlank = false
		if currentServer == "" {
			continue
		}
		if strings.HasPrefix(line, "  schema: ") && currentTool != nil {
			schemaText := strings.TrimSpace(strings.TrimPrefix(line, "  schema: "))
			if strings.HasPrefix(schemaText, "{") && json.Valid([]byte(schemaText)) {
				currentTool.InputSchema = json.RawMessage(schemaText)
				flush()
				continue
			}
		}
		// Structural pagination/omission markers only appear outside a tool's
		// description (after the previous tool flushed or right after a header).
		if currentTool == nil && isMCPDiscoveryPartialMarkerLine(line) {
			currentPartial = true
			continue
		}
		if currentTool == nil && strings.HasPrefix(line, "- ") {
			body := strings.TrimPrefix(line, "- ")
			colonIdx := strings.Index(body, ":")
			if colonIdx <= 0 {
				continue
			}
			head := strings.TrimSpace(body[:colonIdx])
			desc := strings.TrimSpace(body[colonIdx+1:])
			// Strip trailing server annotation hints like " [read-only, idempotent]".
			if bracketIdx := strings.Index(head, " ["); bracketIdx > 0 {
				head = strings.TrimSpace(head[:bracketIdx])
			}
			if head == "" {
				continue
			}
			currentTool = &ToolDef{
				Name:        head,
				Description: desc,
			}
			continue
		}
		// Multiline tool description continuation before "  schema: ".
		// Never strip footer-like prefixes here: valid tool entries always emit
		// "  schema: {...}" before any footer, so any line before "  schema: "
		// belongs to the untrusted tool description and must be fingerprinted.
		if currentTool != nil && len(currentTool.InputSchema) == 0 {
			if strings.TrimSpace(line) != "" {
				if currentTool.Description == "" {
					currentTool.Description = strings.TrimSpace(line)
				} else {
					currentTool.Description += "\n" + line
				}
			}
		}
	}
	flush()
	finalizeServer()
}

func isMCPDiscoveryPartialMarkerLine(line string) bool {
	return strings.HasPrefix(line, "Continue with mcp_list_tools ") ||
		strings.HasPrefix(line, "More names (") ||
		strings.HasPrefix(line, "Large tool ") ||
		strings.HasPrefix(line, "Large schema ") ||
		strings.HasPrefix(line, "More tools available.")
}

func parseMCPServerHeaderLine(line string) (serverID string, expectedCount int, isError bool, ok bool) {
	rest := strings.TrimPrefix(line, "## Server: ")
	sepIdx := strings.Index(rest, " — ")
	if sepIdx <= 0 {
		return "", 0, false, false
	}
	left := strings.TrimSpace(rest[:sepIdx])
	right := strings.TrimSpace(rest[sepIdx+len(" — "):])
	// Left side must be "<name> (remote)" or "<name> (local)".
	openIdx := strings.LastIndex(left, " (")
	if openIdx <= 0 || !strings.HasSuffix(left, ")") {
		return "", 0, false, false
	}
	kind := left[openIdx+2 : len(left)-1]
	if kind != "remote" && kind != "local" {
		return "", 0, false, false
	}
	name := strings.TrimSpace(left[:openIdx])
	if name == "" || strings.ContainsAny(name, " \t\r\n") {
		return "", 0, false, false
	}
	if strings.HasPrefix(right, "error:") || strings.HasPrefix(right, "invalid tools/list") {
		return name, 0, true, true
	}
	if strings.HasSuffix(right, " tool(s)") {
		countText := strings.TrimSpace(strings.TrimSuffix(right, " tool(s)"))
		count, err := strconv.Atoi(countText)
		if err != nil || count < 0 {
			count = 0
		}
		return name, count, false, true
	}
	return "", 0, false, false
}
