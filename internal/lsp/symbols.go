package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// SymbolMatch describes one compiler-indexed symbol returned by workspace/symbol.
type SymbolMatch struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind,omitempty"`
	Container string   `json:"container,omitempty"`
	Location  Location `json:"location"`
}

func lspSymbolKindName(kind int) string {
	switch kind {
	case 1:
		return "file"
	case 2:
		return "module"
	case 3:
		return "namespace"
	case 4:
		return "package"
	case 5:
		return "class"
	case 6:
		return "method"
	case 7:
		return "property"
	case 8:
		return "field"
	case 9:
		return "constructor"
	case 10:
		return "enum"
	case 11:
		return "interface"
	case 12:
		return "function"
	case 13:
		return "variable"
	case 14:
		return "constant"
	case 15:
		return "string"
	case 16:
		return "number"
	case 17:
		return "boolean"
	case 18:
		return "array"
	case 19:
		return "object"
	case 20:
		return "key"
	case 21:
		return "null"
	case 22:
		return "enum_member"
	case 23:
		return "struct"
	case 24:
		return "event"
	case 25:
		return "operator"
	case 26:
		return "type_param"
	default:
		return ""
	}
}

func parseWorkspaceSymbols(raw json.RawMessage, worktreeRoot, serverID string) []SymbolMatch {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || !strings.HasPrefix(trimmed, "[") {
		return nil
	}
	var items []struct {
		Name          string `json:"name"`
		Kind          int    `json:"kind"`
		ContainerName string `json:"containerName"`
		Location      struct {
			URI   string `json:"uri"`
			Range *Range `json:"range"`
		} `json:"location"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}
	out := make([]SymbolMatch, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, it := range items {
		name := strings.TrimSpace(it.Name)
		if name == "" || it.Location.URI == "" {
			continue
		}
		p := URIToPath(it.Location.URI)
		if p == "" || isSensitivePathInRoot(worktreeRoot, p) {
			continue
		}
		rel := p
		if worktreeRoot != "" {
			r, ok := relWithin(worktreeRoot, p)
			if !ok {
				continue
			}
			rel = r
		}
		var rng Range
		hasRange := false
		if it.Location.Range != nil {
			rng = *it.Location.Range
			hasRange = true
		} else if pos, ok := ResolveSymbolPosition(p, 0, 0, name); ok {
			rng = Range{Start: pos, End: pos}
			hasRange = true
		}
		key := fmt.Sprintf("%s|%s:%d:%d", name, p, rng.Start.Line, rng.Start.Character)
		if seen[key] {
			continue
		}
		seen[key] = true
		preview := ""
		if hasRange {
			preview = readLinePreview(p, rng.Start.Line)
		}
		out = append(out, SymbolMatch{
			Name:      name,
			Kind:      lspSymbolKindName(it.Kind),
			Container: strings.TrimSpace(it.ContainerName),
			Location: Location{
				URI:      it.Location.URI,
				Path:     p,
				RelPath:  rel,
				Range:    rng,
				Preview:  preview,
				ServerID: serverID,
			},
		})
	}
	return out
}

func (c *lspClient) queryWorkspaceSymbols(ctx context.Context, worktreeRoot, query string) ([]SymbolMatch, error) {
	qCtx, cancel := context.WithTimeout(ctx, lspQueryTimeout)
	defer cancel()
	raw, err := c.call(qCtx, "workspace/symbol", map[string]any{
		"query": query,
	})
	if err != nil {
		return nil, err
	}
	return parseWorkspaceSymbols(raw, worktreeRoot, c.serverID), nil
}

// WorkspaceSymbols searches compiler-indexed symbols across active or detected
// language servers for worktreeDir without requiring a file path up front.
func (m *Manager) WorkspaceSymbols(ctx context.Context, worktreeDir, query string, limit int) ([]SymbolMatch, error) {
	return m.workspaceSymbols(ctx, worktreeDir, query, limit, true)
}

// ActiveWorkspaceSymbols is for optional search enrichment. A plain text query
// should neither launch compilers nor wait for another caller's cold start.
func (m *Manager) ActiveWorkspaceSymbols(ctx context.Context, worktreeDir, query string, limit int) ([]SymbolMatch, error) {
	return m.workspaceSymbols(ctx, worktreeDir, query, limit, false)
}

func (m *Manager) workspaceSymbols(ctx context.Context, worktreeDir, query string, limit int, allowStart bool) ([]SymbolMatch, error) {
	if m == nil {
		return nil, errors.New("lsp manager unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cleanDir := filepath.Clean(strings.TrimSpace(worktreeDir))
	trimmedQuery := strings.TrimSpace(query)
	if cleanDir == "" || cleanDir == "." {
		return nil, errors.New("workspace directory is required")
	}
	if trimmedQuery == "" {
		return nil, errors.New("symbol query is required")
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	sessionID := SessionScopeFromContext(ctx)
	if m.confiner != nil && sessionID == "" {
		return nil, errors.New("lsp session scope is required")
	}

	clients, err := m.clientsForWorkspace(ctx, cleanDir, sessionID, allowStart)
	if err != nil {
		return nil, err
	}
	if len(clients) == 0 {
		return nil, nil
	}

	type queryResult struct {
		matches []SymbolMatch
		err     error
	}
	results := make([]queryResult, len(clients))
	var wg sync.WaitGroup
	for i, cl := range clients {
		wg.Add(1)
		go func(idx int, c *lspClient) {
			defer wg.Done()
			matches, qErr := c.queryWorkspaceSymbols(ctx, cleanDir, trimmedQuery)
			results[idx] = queryResult{matches: matches, err: qErr}
		}(i, cl)
	}
	wg.Wait()

	var (
		merged   []SymbolMatch
		firstErr error
		anyOK    bool
	)
	seen := make(map[string]bool)
	for _, r := range results {
		if r.err != nil {
			if firstErr == nil {
				firstErr = r.err
			}
			continue
		}
		anyOK = true
		for _, match := range r.matches {
			key := fmt.Sprintf("%s|%s:%d", match.Name, match.Location.Path, match.Location.Range.Start.Line)
			if seen[key] {
				continue
			}
			seen[key] = true
			merged = append(merged, match)
		}
	}
	if !anyOK && firstErr != nil {
		return nil, firstErr
	}

	sortWorkspaceSymbolMatches(merged, trimmedQuery)
	if len(merged) > limit {
		merged = merged[:limit]
	}
	return merged, nil
}

func (m *Manager) clientsForWorkspace(ctx context.Context, cleanDir, sessionID string, allowStart bool) ([]*lspClient, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errors.New("lsp manager closed")
	}
	var active []*lspClient
	activeIDs := make(map[string]bool)
	for k, c := range m.clients {
		if k.sessionScope == sessionID && pathWithin(cleanDir, k.projectRoot) && !isSubWorktreeOutsideRoot(cleanDir, k.projectRoot) && c.isAlive() {
			c.touch()
			active = append(active, c)
			activeIDs[k.serverID] = true
		}
	}
	if !allowStart {
		m.mu.Unlock()
		return active, nil
	}
	specs := append([]serverSpec(nil), m.specs...)
	m.mu.Unlock()

	// Lazily warm up to 2 detected language servers for this workspace (e.g.
	// Go + TypeScript monorepo), including missing languages even if one server
	// is already active.
	const maxColdWorkspaceServers = 2
	result := active
	var firstErr error
	for _, spec := range specs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(result) >= maxColdWorkspaceServers {
			break
		}
		if activeIDs[spec.ID] {
			continue
		}
		projRoot, ok := detectProjectMarkerForWorkspace(cleanDir, spec.Markers)
		if !ok {
			continue
		}
		client, err := m.getOrStartClientForSpec(ctx, cleanDir, projRoot, sessionID, spec)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if client != nil {
			result = append(result, client)
			activeIDs[spec.ID] = true
		}
	}
	if len(result) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return result, nil
}

func symbolMatchRank(m SymbolMatch, query, lowerQuery string) int {
	name := m.Name
	lowerName := strings.ToLower(name)
	qualified := name
	if m.Container != "" {
		qualified = m.Container + "." + name
	}
	lowerQual := strings.ToLower(qualified)
	switch {
	case name == query || qualified == query:
		return 0
	case lowerName == lowerQuery || lowerQual == lowerQuery:
		return 1
	case strings.HasPrefix(lowerName, lowerQuery) || strings.HasPrefix(lowerQual, lowerQuery):
		return 2
	case strings.Contains(lowerName, lowerQuery):
		return 3
	default:
		return 4
	}
}

func sortWorkspaceSymbolMatches(matches []SymbolMatch, query string) {
	lowerQuery := strings.ToLower(strings.TrimSpace(query))
	sort.SliceStable(matches, func(i, j int) bool {
		ri := symbolMatchRank(matches[i], query, lowerQuery)
		rj := symbolMatchRank(matches[j], query, lowerQuery)
		if ri != rj {
			return ri < rj
		}
		if matches[i].Location.RelPath != matches[j].Location.RelPath {
			return matches[i].Location.RelPath < matches[j].Location.RelPath
		}
		return matches[i].Location.Range.Start.Line < matches[j].Location.Range.Start.Line
	})
}
