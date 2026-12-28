package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/buildinfo"
	"github.com/hoxiai/hoxi/internal/runner"
)

const (
	workflowMCPPath               = "/api/hoxi/workflow/mcp"
	workflowMCPMaxBodyBytes       = 1 << 20
	workflowMCPTimeoutMs          = 300000
	workflowCatalogTTL            = 30 * time.Second
	workflowLocalProbeMinTimeout  = 10 * time.Second
	workflowLocalProbeMaxTimeout  = 20 * time.Second
	workflowRemoteProbeDefault    = 8 * time.Second
	workflowRemoteProbeMinTimeout = 5 * time.Second
	workflowRemoteProbeMaxTimeout = 15 * time.Second
	workflowProbeRetryDelay       = 250 * time.Millisecond
)

type workflowMCPEndpoint struct {
	ServerName        string
	URL               string
	Headers           map[string]string
	IsLocalWorkServer bool
	StartupTimeoutMs  int
}

type workflowToolEntry struct {
	Meta     runner.WorkflowToolMetadata
	Endpoint workflowMCPEndpoint // empty URL when built-in (e.g. hoxi_browser)
}

type cachedWorkflowEndpoint struct {
	signature string
	tools     []runner.WorkflowToolMetadata
	fetchedAt time.Time
}

type workflowMCPGrant struct {
	sessionID string
	directory string
	runtime   string
	mode      string
	messageID string
	calls     map[string]context.CancelFunc

	catalogMu     sync.Mutex
	endpointCache map[string]cachedWorkflowEndpoint
}

type workflowMCPState struct {
	mu         sync.Mutex
	tokens     map[[sha256.Size]byte]*workflowMCPGrant
	closed     bool
	notify     chan struct{}
	httpClient *http.Client
}

func (g *Gateway) issueWorkflowMCPEntry(rec runner.SessionRecord, mode, messageID string) (map[string]any, func()) {
	noop := func() {}
	if g == nil || g.runner == nil {
		return nil, noop
	}
	baseURL := g.LoopbackBaseURL()
	if baseURL == "" {
		return nil, noop
	}
	sid := strings.TrimSpace(rec.ID)
	dir := strings.TrimSpace(rec.WorktreePath)
	if dir == "" {
		dir = strings.TrimSpace(rec.ProjectDir)
	}
	if dir == "" {
		dir = strings.TrimSpace(g.rootDir)
	}
	if sid == "" || dir == "" {
		return nil, noop
	}
	// External CLI runtimes always receive hoxi-workflow so hoxi_ask_question is
	// available for non-error user prompts; native runtime only needs it when
	// workflow endpoints or browser tools exist.
	isNative := strings.EqualFold(strings.TrimSpace(rec.Runtime), string(runner.RuntimeNative))
	if isNative && len(g.workflowSessionEndpoints(sid, dir)) == 0 && g.browser == nil {
		return nil, noop
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, noop
	}
	token := hex.EncodeToString(buf)
	key := sha256.Sum256([]byte(token))

	g.workflowMCP.mu.Lock()
	if g.workflowMCP.closed {
		g.workflowMCP.mu.Unlock()
		return nil, noop
	}
	if g.workflowMCP.tokens == nil {
		g.workflowMCP.tokens = make(map[[sha256.Size]byte]*workflowMCPGrant)
	}
	g.workflowMCP.tokens[key] = &workflowMCPGrant{
		sessionID: sid,
		directory: dir,
		runtime:   strings.TrimSpace(rec.Runtime),
		mode:      strings.TrimSpace(mode),
		messageID: strings.TrimSpace(messageID),
		calls:     make(map[string]context.CancelFunc),
	}
	g.workflowMCP.mu.Unlock()

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			g.workflowMCP.revoke(&key, "")
		})
	}
	entry := map[string]any{
		"type":             "remote",
		"url":              baseURL + workflowMCPPath,
		"headers":          map[string]string{"Authorization": "Bearer " + token},
		"startupTimeoutMs": workflowMCPTimeoutMs,
		"enabled":          true,
	}
	return entry, cleanup
}

func (g *Gateway) issueNativeWorkflowMCPEntry(sessionID, directory, mode string) (map[string]any, func()) {
	if g == nil || g.runner == nil || g.runner.IsSessionRuntimeIsolated(sessionID) {
		return nil, func() {}
	}
	rec := runner.SessionRecord{ID: sessionID, WorktreePath: directory, Runtime: string(runner.RuntimeNative), Mode: mode}
	if g.runner.Store() != nil {
		if stored, ok := g.runner.Store().Meta(sessionID); ok {
			rec = stored
		}
	}
	return g.issueWorkflowMCPEntry(rec, mode, "")
}

func (g *Gateway) closeWorkflowMCP() {
	if g != nil {
		g.workflowMCP.revoke(nil, "")
	}
}

func (s *workflowMCPState) revoke(key *[sha256.Size]byte, sessionID string) {
	var cancels []context.CancelFunc
	s.mu.Lock()
	if key == nil && sessionID == "" {
		s.closed = true
	}
	for k, grant := range s.tokens {
		if (key != nil && k != *key) || (sessionID != "" && grant.sessionID != sessionID) {
			continue
		}
		delete(s.tokens, k)
		for _, cancel := range grant.calls {
			cancels = append(cancels, cancel)
		}
	}
	if s.activeCountLocked() == 0 && s.notify != nil {
		close(s.notify)
		s.notify = nil
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (s *workflowMCPState) beginCall(parent context.Context, key [sha256.Size]byte, id string) (context.Context, func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	grant, ok := s.tokens[key]
	if !ok || id == "" || grant.calls[id] != nil || parent.Err() != nil {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(parent)
	grant.calls[id] = cancel
	return ctx, func() {
		s.mu.Lock()
		delete(grant.calls, id)
		if s.activeCountLocked() == 0 && s.notify != nil {
			close(s.notify)
			s.notify = nil
		}
		s.mu.Unlock()
		cancel()
	}, true
}

func (s *workflowMCPState) activeCountLocked() int {
	total := 0
	for _, g := range s.tokens {
		total += len(g.calls)
	}
	return total
}

func (s *workflowMCPState) activeCalls() []InflightBridgeCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []InflightBridgeCall
	for _, g := range s.tokens {
		for callID := range g.calls {
			out = append(out, InflightBridgeCall{
				Kind:      "workflow-mcp",
				ServerID:  runner.BuiltInWorkflowMCPServerName,
				SessionID: g.sessionID,
				ToolName:  runner.BuiltInWorkflowMCPToolName,
				CallID:    callID,
				StartedAt: time.Now(),
			})
		}
	}
	return out
}

func (s *workflowMCPState) waitDrained(ctx context.Context, maxWait time.Duration) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if maxWait > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, maxWait)
		defer cancel()
	}
	for {
		s.mu.Lock()
		if s.activeCountLocked() == 0 {
			s.mu.Unlock()
			return true
		}
		if s.notify == nil {
			s.notify = make(chan struct{})
		}
		ch := s.notify
		s.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			s.mu.Lock()
			empty := s.activeCountLocked() == 0
			s.mu.Unlock()
			return empty
		}
	}
}

func (g *Gateway) lookupWorkflowMCPGrant(key [sha256.Size]byte) (*workflowMCPGrant, bool) {
	g.workflowMCP.mu.Lock()
	grant, ok := g.workflowMCP.tokens[key]
	g.workflowMCP.mu.Unlock()
	return grant, ok
}

func (g *Gateway) authenticateWorkflowMCP(r *http.Request) (*workflowMCPGrant, [sha256.Size]byte, int, string) {
	var zeroKey [sha256.Size]byte
	if isRemoteRequest(r) {
		return nil, zeroKey, http.StatusForbidden, "workflow MCP is desktop-only"
	}
	if !trustedHost(r.Host) {
		return nil, zeroKey, http.StatusForbidden, "untrusted Host"
	}
	if r.URL.RawPath != "" {
		return nil, zeroKey, http.StatusBadRequest, "encoded route paths are not accepted"
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return nil, zeroKey, http.StatusForbidden, "loopback connection required"
		}
	}
	if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" || r.Header.Get("X-Hoxi-Browser") != "" {
		return nil, zeroKey, http.StatusForbidden, "workflow MCP requests must not originate in a browser"
	}
	authValues := r.Header.Values("Authorization")
	if len(authValues) != 1 {
		return nil, zeroKey, http.StatusUnauthorized, "missing workflow MCP bearer token"
	}
	kind, token, found := strings.Cut(authValues[0], " ")
	token = strings.TrimSpace(token)
	if !found || !strings.EqualFold(kind, "Bearer") || token == "" {
		return nil, zeroKey, http.StatusUnauthorized, "invalid workflow MCP bearer token"
	}
	key := sha256.Sum256([]byte(token))
	grant, ok := g.lookupWorkflowMCPGrant(key)
	if !ok {
		return nil, zeroKey, http.StatusUnauthorized, "workflow MCP token is invalid or expired"
	}
	return grant, key, http.StatusOK, ""
}

func (g *Gateway) handleWorkflowMCP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Add("Vary", "Accept")

	grant, key, status, errMsg := g.authenticateWorkflowMCP(r)
	if status != http.StatusOK {
		if status == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", "Bearer")
		}
		writeJSONError(w, status, errMsg)
		return
	}
	switch r.Method {
	case http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodPost:
	default:
		w.Header().Set("Allow", http.MethodPost)
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		writeJSONError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return
	}
	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, workflowMCPMaxBodyBytes))
	if err != nil {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "MCP request exceeds size limit")
		return
	}
	var req hostMCPRequest
	if json.Unmarshal(payload, &req) != nil || req.JSONRPC != "2.0" || req.Method == "" || !validMCPID(req.ID) {
		writeJSON(w, http.StatusOK, mcpResponse(nil, nil, &hostMCPError{-32600, "Invalid Request"}))
		return
	}
	if len(req.ID) == 0 {
		if req.Method == "notifications/cancelled" {
			var p struct {
				RequestID json.RawMessage `json:"requestId"`
			}
			if json.Unmarshal(req.Params, &p) == nil {
				id := browserMCPCallID(p.RequestID)
				g.workflowMCP.mu.Lock()
				cancel := grant.calls[id]
				g.workflowMCP.mu.Unlock()
				if cancel != nil {
					cancel()
				}
			}
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if req.Method == "tools/call" {
		ctx, done, ok := g.workflowMCP.beginCall(r.Context(), key, browserMCPCallID(req.ID))
		if !ok {
			writeJSON(w, http.StatusOK, mcpResponse(req.ID, nil, &hostMCPError{-32600, "Duplicate request ID or inactive workflow call"}))
			return
		}
		defer done()
		r = r.WithContext(ctx)
	}
	result, rpcErr := g.dispatchWorkflowMCP(r, grant, key, req)
	writeJSON(w, http.StatusOK, mcpResponse(req.ID, result, rpcErr))
}

func (g *Gateway) dispatchWorkflowMCP(
	r *http.Request,
	grant *workflowMCPGrant,
	key [sha256.Size]byte,
	req hostMCPRequest,
) (any, *hostMCPError) {
	switch req.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": hostMCPVersion,
			"serverInfo": map[string]string{
				"name":    runner.BuiltInWorkflowMCPServerName,
				"version": buildinfo.Version,
			},
			"capabilities": map[string]any{"tools": map[string]any{}},
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		catalog := g.discoverWorkflowCatalog(r.Context(), grant)
		metaList := make([]runner.WorkflowToolMetadata, 0, len(catalog))
		for _, entry := range catalog {
			metaList = append(metaList, entry.Meta)
		}
		allowed := g.runner.FilterWorkflowAllowedTools(grant.sessionID, grant.mode, metaList)
		approvalGated := g.runner.FilterWorkflowApprovalGatedTools(grant.sessionID, grant.mode, metaList)
		tools := []map[string]any{workflowMCPToolDefinition(allowed, approvalGated)}
		if !strings.EqualFold(strings.TrimSpace(grant.runtime), string(runner.RuntimeNative)) {
			tools = append(tools, questionMCPToolDefinition())
		}
		return map[string]any{"tools": tools}, nil
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &params) != nil || strings.TrimSpace(params.Name) == "" {
			return nil, &hostMCPError{-32602, "Invalid tool parameters"}
		}
		switch params.Name {
		case runner.BuiltInWorkflowMCPToolName:
			return g.executeWorkflowMCPTool(r, grant, key, params.Arguments)
		case runner.BuiltInQuestionMCPToolName:
			return g.executeQuestionMCPTool(r, grant, key, params.Arguments)
		default:
			return nil, &hostMCPError{-32602, "Unknown tool"}
		}
	default:
		return nil, &hostMCPError{-32601, "Method not found"}
	}
}

func workflowMCPToolDefinition(allowed, approvalGated []runner.WorkflowToolMetadata) map[string]any {
	names := make([]string, 0, len(allowed))
	seen := make(map[string]bool, len(allowed))
	for _, t := range allowed {
		n := strings.TrimSpace(t.Name)
		if n != "" && !seen[n] {
			seen[n] = true
			if n == runner.BuiltInBrowserMCPToolName {
				names = append(names, n+" (read-only: snapshot/screenshot/diagnostics/wait)")
			} else {
				names = append(names, n)
			}
		}
	}
	sort.Strings(names)
	allowSummary := "(no policy-allowed call_tool targets currently mounted in this session)"
	if len(names) > 0 {
		allowSummary = strings.Join(names, ", ")
	}
	gatedNames := make([]string, 0, len(approvalGated))
	for _, t := range approvalGated {
		n := strings.TrimSpace(t.Name)
		if n != "" && !seen[n] {
			seen[n] = true
			gatedNames = append(gatedNames, n)
		}
	}
	sort.Strings(gatedNames)
	gatedSummary := ""
	if len(gatedNames) > 0 {
		gatedSummary = " Approval-gated non-destructive tools (prompts once per run or via session grant): " + strings.Join(gatedNames, ", ") + "."
	}
	return map[string]any{
		"name": runner.BuiltInWorkflowMCPToolName,
		"description": "Execute a deterministic Python 3 workflow script with policy-gated `call_tool(_tool_name, /, **kwargs)` for batch loops, rate-limited uploads, and draft orchestration. " +
			"Pre-injected Python globals: `call_tool(_tool_name, /, **kwargs)` or `call_tool(_tool_name, dict_args)` (returns parsed dict/list/text; raises `ToolError` with `.tool`, `.message`, `.denied` on error/denial), `ToolError`, `log(*args)`, `args` (input dict), `WORKSPACES` (authorized workspace paths). Set global `result` to return structured output. " +
			"Enforces Hoxi's unified permission & approval policy on every call: high-risk publish/delete/billing/exec tools immediately raise `ToolError(..., denied=True)` without bypassing approval. " +
			"Currently allowed `call_tool` targets in this session: " + allowSummary + "." + gatedSummary,
		"inputSchema": map[string]any{
			"type":     "object",
			"required": []string{"script"},
			"properties": map[string]any{
				"script": map[string]any{
					"type":        "string",
					"description": "Python 3 workflow source code using `call_tool(name, **kwargs)`, `log(...)`, `args`, and optional `result = ...`",
				},
				"args": map[string]any{
					"type":        "object",
					"description": "Optional JSON object exposed as the `args` dict inside the Python script",
				},
				"timeoutSeconds": map[string]any{
					"type":        "integer",
					"minimum":     5,
					"maximum":     300,
					"description": "Execution timeout in seconds (default 120, max 300)",
				},
			},
		},
	}
}

func (g *Gateway) workflowSessionEndpoints(sessionID, directory string) []workflowMCPEndpoint {
	if g == nil {
		return nil
	}
	merged := make(map[string]any)
	for k, v := range g.ConfiguredMCPServers(directory) {
		merged[k] = v
	}
	for k, v := range g.extensionSessionMCPServers(sessionID, directory) {
		merged[k] = v
	}
	names := make([]string, 0, len(merged))
	for name := range merged {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []workflowMCPEndpoint
	for _, name := range names {
		if name == runner.BuiltInWorkflowMCPServerName || name == runner.BuiltInBrowserMCPServerName {
			continue
		}
		cfg, ok := merged[name].(map[string]any)
		if !ok || len(cfg) == 0 {
			continue
		}
		if enabled, ok := cfg["enabled"].(bool); ok && !enabled {
			continue
		}
		if disabled, ok := cfg["disabled"].(bool); ok && disabled {
			continue
		}
		rawURL, _ := cfg["url"].(string)
		rawURL = strings.TrimSpace(rawURL)
		if rawURL == "" {
			continue
		}
		hdrs := map[string]string{}
		switch h := cfg["headers"].(type) {
		case map[string]string:
			for k, v := range h {
				hdrs[k] = v
			}
		case map[string]any:
			for k, v := range h {
				if s, ok := v.(string); ok {
					hdrs[k] = s
				}
			}
		}
		out = append(out, workflowMCPEndpoint{
			ServerName:        name,
			URL:               rawURL,
			Headers:           hdrs,
			IsLocalWorkServer: strings.HasPrefix(name, "work-local-"),
			StartupTimeoutMs:  extractWorkflowTimeoutMs(cfg),
		})
	}
	return out
}

func extractWorkflowTimeoutMs(cfg map[string]any) int {
	for _, key := range []string{"startupTimeoutMs", "startupBudgetMs", "timeout"} {
		switch v := cfg[key].(type) {
		case int:
			if v > 0 {
				return v
			}
		case int64:
			if v > 0 {
				return int(v)
			}
		case float64:
			if v > 0 {
				return int(v)
			}
		}
	}
	return 0
}

func workflowEndpointSignature(ep workflowMCPEndpoint) string {
	return ep.ServerName + "\x00" + ep.URL
}

func workflowEndpointProbeTimeout(ep workflowMCPEndpoint) time.Duration {
	if ep.IsLocalWorkServer {
		d := workflowLocalProbeMinTimeout
		if ep.StartupTimeoutMs > 0 {
			budget := time.Duration(ep.StartupTimeoutMs)*time.Millisecond + 2*time.Second
			if budget > d {
				d = budget
			}
		}
		if d > workflowLocalProbeMaxTimeout {
			d = workflowLocalProbeMaxTimeout
		}
		return d
	}
	d := workflowRemoteProbeDefault
	if ep.StartupTimeoutMs > 0 {
		budget := time.Duration(ep.StartupTimeoutMs) * time.Millisecond
		if budget < workflowRemoteProbeMinTimeout {
			budget = workflowRemoteProbeMinTimeout
		}
		if budget > workflowRemoteProbeMaxTimeout {
			budget = workflowRemoteProbeMaxTimeout
		}
		d = budget
	}
	return d
}

func (g *Gateway) probeWorkflowEndpointWithRetry(ctx context.Context, ep workflowMCPEndpoint) ([]runner.WorkflowToolMetadata, error) {
	epTimeout := workflowEndpointProbeTimeout(ep)
	epCtx, cancel := context.WithTimeout(ctx, epTimeout)
	defer cancel()

	tools, err := g.listToolsFromWorkflowEndpoint(epCtx, ep)
	if err == nil {
		return tools, nil
	}
	if ctx.Err() != nil || epCtx.Err() != nil {
		return nil, err
	}
	if dl, ok := epCtx.Deadline(); ok && time.Until(dl) < workflowProbeRetryDelay+time.Second {
		return nil, err
	}
	timer := time.NewTimer(workflowProbeRetryDelay)
	select {
	case <-timer.C:
	case <-epCtx.Done():
		timer.Stop()
		return nil, err
	}
	return g.listToolsFromWorkflowEndpoint(epCtx, ep)
}

func (g *Gateway) discoverWorkflowCatalog(ctx context.Context, grant *workflowMCPGrant) []workflowToolEntry {
	if grant == nil {
		return nil
	}
	endpoints := g.workflowSessionEndpoints(grant.sessionID, grant.directory)
	now := time.Now()

	type probeTask struct {
		idx int
		ep  workflowMCPEndpoint
	}
	perEndpoint := make([][]runner.WorkflowToolMetadata, len(endpoints))
	var toProbe []probeTask

	grant.catalogMu.Lock()
	for i, ep := range endpoints {
		if c, ok := grant.endpointCache[ep.ServerName]; ok &&
			c.signature == workflowEndpointSignature(ep) &&
			now.Sub(c.fetchedAt) < workflowCatalogTTL {
			perEndpoint[i] = c.tools
			continue
		}
		toProbe = append(toProbe, probeTask{idx: i, ep: ep})
	}
	grant.catalogMu.Unlock()

	if len(toProbe) > 0 {
		type probeResult struct {
			idx   int
			ep    workflowMCPEndpoint
			tools []runner.WorkflowToolMetadata
			ok    bool
		}
		results := make([]probeResult, len(toProbe))
		var wg sync.WaitGroup
		for j, task := range toProbe {
			wg.Add(1)
			go func(pos int, t probeTask) {
				defer wg.Done()
				tools, err := g.probeWorkflowEndpointWithRetry(ctx, t.ep)
				if err == nil {
					results[pos] = probeResult{idx: t.idx, ep: t.ep, tools: tools, ok: true}
				}
			}(j, task)
		}
		wg.Wait()

		fetchedAt := time.Now()
		grant.catalogMu.Lock()
		if grant.endpointCache == nil {
			grant.endpointCache = make(map[string]cachedWorkflowEndpoint, len(endpoints))
		}
		for _, res := range results {
			if !res.ok {
				// Never negative-cache a failed endpoint; next call will re-probe it.
				continue
			}
			perEndpoint[res.idx] = res.tools
			grant.endpointCache[res.ep.ServerName] = cachedWorkflowEndpoint{
				signature: workflowEndpointSignature(res.ep),
				tools:     append([]runner.WorkflowToolMetadata(nil), res.tools...),
				fetchedAt: fetchedAt,
			}
		}
		grant.catalogMu.Unlock()
	}

	var catalog []workflowToolEntry
	seen := make(map[string]bool)
	if g.browser != nil {
		catalog = append(catalog, workflowToolEntry{
			Meta: runner.WorkflowToolMetadata{
				Server:       runner.BuiltInBrowserMCPServerName,
				Name:         runner.BuiltInBrowserMCPToolName,
				Description:  "Read-only session browser inspection (snapshot, screenshot, diagnostics, wait)",
				ReadOnlyHint: false, // action-gated in EvaluateWorkflowToolCall
			},
		})
		seen[runner.BuiltInBrowserMCPToolName] = true
	}
	for i, ep := range endpoints {
		for _, t := range perEndpoint[i] {
			if t.Name == "" || seen[t.Name] {
				continue
			}
			seen[t.Name] = true
			catalog = append(catalog, workflowToolEntry{Meta: t, Endpoint: ep})
		}
	}
	return catalog
}

func (g *Gateway) workflowHTTPClient() *http.Client {
	g.workflowMCP.mu.Lock()
	defer g.workflowMCP.mu.Unlock()
	if g.workflowMCP.httpClient == nil {
		g.workflowMCP.httpClient = &http.Client{
			Timeout: 60 * time.Second,
			Transport: &http.Transport{
				Proxy:               nil,
				MaxIdleConns:        16,
				IdleConnTimeout:     30 * time.Second,
				TLSHandshakeTimeout: 10 * time.Second,
			},
		}
	}
	return g.workflowMCP.httpClient
}

func (g *Gateway) isLocalGatewayLoopbackURL(rawURL string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme != "http" || u.Path == "" {
		return "", false
	}
	base := g.LoopbackBaseURL()
	if base != "" {
		if bu, bErr := url.Parse(base); bErr == nil && strings.EqualFold(u.Host, bu.Host) {
			return u.RequestURI(), true
		}
	}
	return "", false
}

func (g *Gateway) sendWorkflowEndpointRPC(
	ctx context.Context,
	ep workflowMCPEndpoint,
	body []byte,
	sessionIDHeader string,
) (int, http.Header, []byte, error) {
	if reqURI, local := g.isLocalGatewayLoopbackURL(ep.URL); local && g.mux != nil {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1"+reqURI, bytes.NewReader(body))
		if err != nil {
			return 0, nil, nil, err
		}
		req.Host = "127.0.0.1"
		req.RemoteAddr = "127.0.0.1:1"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		for k, v := range ep.Headers {
			req.Header.Set(k, v)
		}
		if sessionIDHeader != "" {
			req.Header.Set("Mcp-Session-Id", sessionIDHeader)
		}
		rec := httptest.NewRecorder()
		g.mux.ServeHTTP(rec, req)
		return rec.Code, rec.Header(), rec.Body.Bytes(), nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.URL, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range ep.Headers {
		req.Header.Set(k, v)
	}
	if sessionIDHeader != "" {
		req.Header.Set("Mcp-Session-Id", sessionIDHeader)
	}
	resp, err := g.workflowHTTPClient().Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, resp.Header, raw, readErr
}
