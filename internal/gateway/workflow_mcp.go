package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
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
	upstreamSID       string
	ServerName        string
	URL               string
	Headers           map[string]string
	IsLocalWorkServer bool
	fromExtension     bool // Configured MCP server names alone cannot establish provenance.
	StartupTimeoutMs  int
}

type workflowToolEntry struct {
	Meta     runner.WorkflowToolMetadata
	Endpoint workflowMCPEndpoint // empty URL when built-in (e.g. hoxi_browser)
}

type cachedWorkflowEndpoint struct {
	upstreamSID string
	signature   string
	tools       []runner.WorkflowToolMetadata
	fetchedAt   time.Time
}

type workflowActiveCall struct {
	cancel      context.CancelFunc
	toolName    string
	startedAt   time.Time
	interactive bool
}

type workflowMCPGrant struct {
	sessionID string
	directory string
	runtime   string
	mode      string
	messageID string
	calls     map[string]workflowActiveCall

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
		calls:     make(map[string]workflowActiveCall),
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
		for _, call := range grant.calls {
			if call.cancel != nil {
				cancels = append(cancels, call.cancel)
			}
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

func (s *workflowMCPState) beginCall(parent context.Context, key [sha256.Size]byte, id, toolName string, interactive bool) (context.Context, func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	grant, ok := s.tokens[key]
	if !ok || id == "" || parent.Err() != nil {
		return nil, nil, false
	}
	if _, exists := grant.calls[id]; exists {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(parent)
	grant.calls[id] = workflowActiveCall{
		cancel:      cancel,
		toolName:    toolName,
		startedAt:   time.Now(),
		interactive: interactive,
	}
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
		for _, call := range g.calls {
			if !call.interactive {
				total++
			}
		}
	}
	return total
}

func (s *workflowMCPState) activeCalls() []InflightBridgeCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []InflightBridgeCall
	for _, g := range s.tokens {
		for callID, call := range g.calls {
			if call.interactive {
				continue
			}
			tn := call.toolName
			if tn == "" {
				tn = runner.BuiltInWorkflowMCPToolName
			}
			out = append(out, InflightBridgeCall{
				Kind:      "workflow-mcp",
				ServerID:  runner.BuiltInWorkflowMCPServerName,
				SessionID: g.sessionID,
				ToolName:  tn,
				CallID:    callID,
				StartedAt: call.startedAt,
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
				call := grant.calls[id]
				g.workflowMCP.mu.Unlock()
				if call.cancel != nil {
					call.cancel()
				}
			}
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var progress *workflowProgressReporter
	if req.Method == "tools/call" {
		var toolParams struct {
			Name string `json:"name"`
			Meta struct {
				ProgressToken json.RawMessage `json:"progressToken"`
			} `json:"_meta"`
		}
		_ = json.Unmarshal(req.Params, &toolParams)
		toolName := strings.TrimSpace(toolParams.Name)
		if toolName == "" {
			toolName = runner.BuiltInWorkflowMCPToolName
		}
		interactive := toolName == runner.BuiltInQuestionMCPToolName
		ctx, done, ok := g.workflowMCP.beginCall(r.Context(), key, browserMCPCallID(req.ID), toolName, interactive)
		if !ok {
			writeJSON(w, http.StatusOK, mcpResponse(req.ID, nil, &hostMCPError{-32600, "Duplicate request ID or inactive workflow call"}))
			return
		}
		defer done()
		r = r.WithContext(ctx)
		if toolName == runner.BuiltInWorkflowMCPToolName &&
			validWorkflowProgressToken(toolParams.Meta.ProgressToken) &&
			acceptsEventStream(r.Header.Get("Accept")) {
			progress = newWorkflowProgressReporter(w, toolParams.Meta.ProgressToken)
			defer progress.Stop()
		}
	}
	result, rpcErr := g.dispatchWorkflowMCP(r, grant, key, req, progress)
	resp := mcpResponse(req.ID, result, rpcErr)
	if progress != nil && progress.WriteFinal(resp) {
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (g *Gateway) dispatchWorkflowMCP(
	r *http.Request,
	grant *workflowMCPGrant,
	key [sha256.Size]byte,
	req hostMCPRequest,
	progress *workflowProgressReporter,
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
		catalog, mountedEndpoints, unreadyEndpoints := g.discoverWorkflowCatalogDetailed(r.Context(), grant)
		metaList := make([]runner.WorkflowToolMetadata, 0, len(catalog))
		for _, entry := range catalog {
			metaList = append(metaList, entry.Meta)
		}
		scopeAppID, scopeStoreID, scopeLeaseID := g.resolveWorkflowScope(grant, workflowRunOptions{})
		scopeCtx := runner.WorkflowScopeContext{
			AppID:     scopeAppID,
			StoreID:   scopeStoreID,
			LeaseID:   scopeLeaseID,
			Directory: grant.directory,
		}
		allowed := g.runner.FilterWorkflowAllowedToolsWithScope(grant.sessionID, grant.mode, metaList, scopeCtx)
		approvalGated := g.runner.FilterWorkflowApprovalGatedTools(grant.sessionID, grant.mode, metaList)
		leasedActions := g.runner.ActiveAutonomyLeaseActions(scopeAppID, scopeStoreID, scopeLeaseID)
		localWorkAllowed := g.isWorkflowLocalWorkAllowed(grant)
		tools := []map[string]any{
			workflowMCPToolDefinitionWithMounted(allowed, approvalGated, leasedActions, mountedEndpoints, unreadyEndpoints, localWorkAllowed),
			policyStatusMCPToolDefinition(),
		}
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
			return g.executeWorkflowMCPTool(r, grant, key, params.Arguments, progress)
		case runner.BuiltInPolicyStatusMCPToolName:
			return g.executePolicyStatusMCPTool(r, grant, key, params.Arguments)
		case runner.BuiltInQuestionMCPToolName:
			return g.executeQuestionMCPTool(r, grant, key, params.Arguments)
		default:
			return nil, &hostMCPError{-32602, "Unknown tool"}
		}
	default:
		return nil, &hostMCPError{-32601, "Method not found"}
	}
}

func workflowMCPToolDefinition(allowed, approvalGated []runner.WorkflowToolMetadata, leasedActions ...[]string) map[string]any {
	var leased []string
	if len(leasedActions) > 0 {
		leased = leasedActions[0]
	}
	return workflowMCPToolDefinitionWithMounted(allowed, approvalGated, leased, nil, nil, false)
}

func workflowMCPToolDefinitionWithMounted(
	allowed, approvalGated []runner.WorkflowToolMetadata,
	leasedActions []string,
	mounted, unready []workflowMCPEndpoint,
	localWorkAllowed bool,
) map[string]any {
	allowSummary, seen := formatWorkflowAllowedSummary(allowed, leasedActions, mounted, unready, localWorkAllowed)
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
			"Enforces Hoxi's unified permission & approval policy on every call: read-only actions (including MCP tools annotated with `readOnlyHint`/`readOnlyActions`, local work preflight actions `action='health'|'status'|'verify'`, read-only `hoxi_browser` actions, and host-signed `readOnly: true` Work App collection scripts passed with `scriptToken` or manifest `(appId, scriptKind)`) run directly without approval; controlled browser writes/autofill/uploads (`browser.click`, `browser.type`, `browser.select`, `browser.upload`, `browser.navigate`, etc.) and low-risk publish actions execute automatically when covered by a valid desktop-signed Policy Lease (with domain & quota checks) or pause cleanly via `suspendOnApproval=true` (`status='suspended_approval'` + `approvalId`); hard redlines (delete/money/billing/shell/policy/arbitrary `browser.evaluate`/secret upload) never bypass approval. " +
			"For a Work App read-only browser script use action='evaluate', text=spec['expression'] with its scriptToken or exact (appId, kind, scriptSha256) from the installed app. A self-computed hash alone never authorizes JS. " +
			"For large batch jobs, keep each synchronous script under ~3 minutes (180s) and checkpoint chunked progress to disk so you can safely resume without hitting external CLI 5-minute MCP timeouts. " +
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
					"description": "Execution timeout in seconds (default 120, max 300; keep synchronous batches <= 180s with disk checkpoints)",
				},
				"durable": map[string]any{
					"type":        "boolean",
					"description": "Persist steps and checkpoints across restarts and approval or browser handoff. Near the external CLI timeout, background=true with runId means still running, not completed; check status instead of resubmitting.",
				},
				"suspendOnApproval": map[string]any{
					"type":        "boolean",
					"description": "When true, suspend and return status='suspended_approval' with approvalId instead of failing when a step needs explicit Hoxi approval",
				},
				"runId": map[string]any{
					"type":        "string",
					"description": "Resume an existing durable workflow runId from its persisted checkpoint",
				},
				"appId": map[string]any{
					"type":        "string",
					"description": "Optional Work App ID for scoped autonomy lease and store lock coordination",
				},
				"storeId": map[string]any{
					"type":        "string",
					"description": "Optional Store ID for scoped autonomy lease and (appId, storeId) mutual exclusion lock",
				},
				"leaseId": map[string]any{
					"type":        "string",
					"description": "Optional pinned desktop-signed Policy Lease ID for scoped browser/publish execution",
				},
				"resumePolicy": map[string]any{
					"type":        "string",
					"enum":        []string{"auto", "confirm"},
					"description": "Restart recovery behavior for durable workflows: 'auto' (default) or 'confirm'",
				},
			},
		},
	}
}

func validWorkflowProgressToken(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		return strings.TrimSpace(s) != ""
	}
	var n float64
	return json.Unmarshal(trimmed, &n) == nil
}

func acceptsEventStream(acceptHeader string) bool {
	return strings.Contains(strings.ToLower(acceptHeader), "text/event-stream")
}

type workflowProgressReporter struct {
	mu          sync.Mutex
	w           http.ResponseWriter
	flusher     http.Flusher
	token       json.RawMessage
	started     bool
	closed      bool
	seq         int64
	stage       string
	callCounter func() int
	stopOnce    sync.Once
	stopCh      chan struct{}
	wg          sync.WaitGroup
}

func newWorkflowProgressReporter(w http.ResponseWriter, token json.RawMessage) *workflowProgressReporter {
	flusher, _ := w.(http.Flusher)
	return &workflowProgressReporter{
		w:       w,
		flusher: flusher,
		token:   append(json.RawMessage(nil), bytes.TrimSpace(token)...),
		stage:   "running",
		stopCh:  make(chan struct{}),
	}
}

func (p *workflowProgressReporter) SetStage(stage string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.stage = stage
	p.mu.Unlock()
}

func (p *workflowProgressReporter) SetCallCounter(fn func() int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.callCounter = fn
	p.mu.Unlock()
}

func (p *workflowProgressReporter) StartHeartbeat(interval time.Duration) {
	if p == nil || interval <= 0 {
		return
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-p.stopCh:
				return
			case <-ticker.C:
				p.mu.Lock()
				stage := p.stage
				counter := p.callCounter
				p.mu.Unlock()
				calls := 0
				if counter != nil {
					calls = counter()
				}
				p.Emit(fmt.Sprintf("hoxi_run_workflow: %s (toolCalls=%d)", stage, calls))
			}
		}
	}()
}

func (p *workflowProgressReporter) Stop() {
	if p == nil {
		return
	}
	p.stopOnce.Do(func() {
		close(p.stopCh)
	})
	p.wg.Wait()
}

func (p *workflowProgressReporter) Emit(message string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.ensureHeadersLocked()
	p.seq++
	note := map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/progress",
		"params": map[string]any{
			"progressToken": p.token,
			"progress":      p.seq,
			"message":       message,
		},
	}
	data, err := json.Marshal(note)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(p.w, "event: message\ndata: %s\n\n", data)
	if p.flusher != nil {
		p.flusher.Flush()
	}
}

func (p *workflowProgressReporter) WriteFinal(resp any) bool {
	if p == nil {
		return false
	}
	p.Stop()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return true
	}
	if !p.started {
		p.closed = true
		return false
	}
	data, err := json.Marshal(resp)
	if err == nil {
		_, _ = fmt.Fprintf(p.w, "event: message\ndata: %s\n\n", data)
		if p.flusher != nil {
			p.flusher.Flush()
		}
	}
	p.closed = true
	return true
}

func (p *workflowProgressReporter) ensureHeadersLocked() {
	if p.started {
		return
	}
	p.w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	p.w.WriteHeader(http.StatusOK)
	p.started = true
}
