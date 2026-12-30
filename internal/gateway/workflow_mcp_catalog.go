package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/runner"
)

func (g *Gateway) workflowSessionEndpoints(sessionID, directory string) []workflowMCPEndpoint {
	if g == nil {
		return nil
	}
	merged := make(map[string]any)
	for k, v := range g.ConfiguredMCPServers(directory) {
		merged[k] = v
	}
	extensions := g.extensionSessionMCPServers(sessionID, directory)
	for k, v := range extensions {
		merged[k] = v
	}
	names := make([]string, 0, len(merged))
	for name := range merged {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []workflowMCPEndpoint
	for _, name := range names {
		if name == runner.BuiltInWorkflowMCPServerName || name == runner.BuiltInBrowserMCPServerName || name == runner.BuiltInComputerMCPServerName || name == runner.BuiltInMediaMCPServerName {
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
			fromExtension:     extensions[name] != nil,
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
	headers, _ := json.Marshal(ep.Headers)
	return fmt.Sprintf("%s\x00%s\x00%x", ep.ServerName, ep.URL, sha256.Sum256(headers))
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

func (g *Gateway) probeWorkflowEndpointWithRetry(ctx context.Context, ep *workflowMCPEndpoint) ([]runner.WorkflowToolMetadata, error) {
	epTimeout := workflowEndpointProbeTimeout(*ep)
	epCtx, cancel := context.WithTimeout(ctx, epTimeout)
	defer cancel()

	tools, err := g.listWorkflowPages(epCtx, ep)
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
	return g.listWorkflowPages(epCtx, ep)
}

func (g *Gateway) discoverWorkflowCatalog(ctx context.Context, grant *workflowMCPGrant) []workflowToolEntry {
	catalog, _, _ := g.discoverWorkflowCatalogDetailed(ctx, grant)
	return catalog
}

func (g *Gateway) discoverWorkflowCatalogDetailed(ctx context.Context, grant *workflowMCPGrant) ([]workflowToolEntry, []workflowMCPEndpoint, []workflowMCPEndpoint) {
	if grant == nil {
		return nil, nil, nil
	}
	endpoints := g.workflowSessionEndpoints(grant.sessionID, grant.directory)
	now := time.Now()

	type probeTask struct {
		idx int
		ep  workflowMCPEndpoint
	}
	perEndpoint := make([][]runner.WorkflowToolMetadata, len(endpoints))
	endpointReady := make([]bool, len(endpoints))
	var toProbe []probeTask

	grant.catalogMu.Lock()
	for i, ep := range endpoints {
		if c, ok := grant.endpointCache[ep.ServerName]; ok && !ep.fromExtension &&
			c.signature == workflowEndpointSignature(ep) &&
			now.Sub(c.fetchedAt) < workflowCatalogTTL {
			perEndpoint[i] = c.tools
			endpoints[i].upstreamSID = c.upstreamSID
			endpointReady[i] = true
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
				tools, err := g.probeWorkflowEndpointWithRetry(ctx, &t.ep)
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
			endpoints[res.idx] = res.ep
			endpointReady[res.idx] = true
			if res.ep.fromExtension {
				continue
			}
			grant.endpointCache[res.ep.ServerName] = cachedWorkflowEndpoint{
				upstreamSID: res.ep.upstreamSID,
				signature:   workflowEndpointSignature(res.ep),
				tools:       append([]runner.WorkflowToolMetadata(nil), res.tools...),
				fetchedAt:   fetchedAt,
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
				Description:  "Session browser automation (read-only always allowed; mutations via policy lease or durable approval)",
				ReadOnlyHint: false, // action-gated in EvaluateWorkflowToolCall
			},
		})
		seen[runner.BuiltInBrowserMCPToolName] = true
	}
	if g.providers != nil {
		for _, meta := range []runner.WorkflowToolMetadata{
			{Server: runner.BuiltInMediaMCPServerName, Name: runner.BuiltInMediaImageToolName, Description: "Generate or edit images via Hoxi configured image models"},
			{Server: runner.BuiltInMediaMCPServerName, Name: runner.BuiltInMediaVideoToolName, Description: "Generate videos via Hoxi configured video models"},
			{Server: runner.BuiltInMediaMCPServerName, Name: runner.BuiltInMediaSpeechToolName, Description: "Synthesize speech via Hoxi configured TTS models"},
			{Server: runner.BuiltInMediaMCPServerName, Name: runner.BuiltInMediaModelsToolName, Description: "List configured Hoxi media models", ReadOnlyHint: true},
		} {
			catalog = append(catalog, workflowToolEntry{Meta: meta})
			seen[meta.Name] = true
		}
	}
	var unready []workflowMCPEndpoint
	for i, ep := range endpoints {
		if !endpointReady[i] {
			unready = append(unready, ep)
			continue
		}
		for _, t := range perEndpoint[i] {
			if t.Name == "" || seen[t.Name] {
				continue
			}
			seen[t.Name] = true
			catalog = append(catalog, workflowToolEntry{Meta: t, Endpoint: ep})
		}
	}
	return catalog, endpoints, unready
}

func (g *Gateway) isWorkflowLocalWorkAllowed(grant *workflowMCPGrant) bool {
	if g == nil || g.runner == nil || grant == nil {
		return false
	}
	effMode := strings.TrimSpace(grant.mode)
	if effMode == "" && g.runner.Store() != nil {
		if rec, ok := g.runner.Store().Meta(grant.sessionID); ok {
			effMode = strings.TrimSpace(rec.Mode)
		}
	}
	lowerMode := strings.ToLower(effMode)
	if lowerMode == "plan" || lowerMode == "ask" {
		return false
	}
	return g.runner.ApprovalPolicy().Mode != runner.ApprovalModeUnattended
}

func isBuiltInWorkflowCatalogServer(server string) bool {
	switch strings.TrimSpace(server) {
	case "", runner.BuiltInBrowserMCPServerName, runner.BuiltInMediaMCPServerName,
		runner.BuiltInComputerMCPServerName, runner.BuiltInWorkflowMCPServerName:
		return true
	default:
		return false
	}
}

func inferWorkflowToolPrefix(server string, tools []string) string {
	if len(tools) == 0 {
		return ""
	}
	if appID, ok := strings.CutPrefix(strings.TrimSpace(server), "work-local-"); ok && appID != "" {
		cand := strings.ToLower(strings.TrimSpace(appID)) + "_"
		allMatch := true
		for _, t := range tools {
			if !strings.HasPrefix(strings.ToLower(t), cand) {
				allMatch = false
				break
			}
		}
		if allMatch {
			return cand + "*"
		}
	}
	if len(tools) < 2 {
		return ""
	}
	firstIdx := strings.IndexByte(tools[0], '_')
	if firstIdx <= 0 {
		return ""
	}
	prefix := tools[0][:firstIdx+1]
	for _, t := range tools[1:] {
		if !strings.HasPrefix(t, prefix) {
			return ""
		}
	}
	return prefix + "*"
}

func formatWorkflowAllowedSummary(
	allowed []runner.WorkflowToolMetadata,
	leasedActions []string,
	mounted, unready []workflowMCPEndpoint,
	localWorkAllowed bool,
) (string, map[string]bool) {
	var leasedBrowser []string
	for _, act := range leasedActions {
		if strings.HasPrefix(act, "browser.") {
			leasedBrowser = append(leasedBrowser, act)
		}
	}
	seen := make(map[string]bool, len(allowed))
	var builtinEntries []string
	byServer := make(map[string][]string)

	for _, t := range allowed {
		n := strings.TrimSpace(t.Name)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		if isBuiltInWorkflowCatalogServer(t.Server) {
			if n == runner.BuiltInBrowserMCPToolName {
				if len(leasedBrowser) > 0 {
					builtinEntries = append(builtinEntries, n+" (read-only: snapshot/screenshot/diagnostics/wait/network/downloads/locate; leased: "+strings.Join(leasedBrowser, ", ")+")")
				} else {
					builtinEntries = append(builtinEntries, n+" (read-only: snapshot/screenshot/diagnostics/wait/network/downloads/locate; controlled writes via signed browser.* Policy Lease or suspendOnApproval=true)")
				}
			} else {
				builtinEntries = append(builtinEntries, n)
			}
			continue
		}
		srv := strings.TrimSpace(t.Server)
		byServer[srv] = append(byServer[srv], n)
	}

	sort.Strings(builtinEntries)
	entries := append([]string(nil), builtinEntries...)

	serverNames := make([]string, 0, len(byServer))
	for srv := range byServer {
		serverNames = append(serverNames, srv)
	}
	sort.Strings(serverNames)
	for _, srv := range serverNames {
		tools := byServer[srv]
		sort.Strings(tools)
		if prefix := inferWorkflowToolPrefix(srv, tools); prefix != "" {
			entries = append(entries, fmt.Sprintf("%s [%s]: %s", srv, prefix, strings.Join(tools, ", ")))
		} else {
			entries = append(entries, fmt.Sprintf("%s: %s", srv, strings.Join(tools, ", ")))
		}
	}

	if localWorkAllowed && len(unready) > 0 {
		for _, ep := range unready {
			if !ep.IsLocalWorkServer {
				continue
			}
			if _, alreadyListed := byServer[ep.ServerName]; alreadyListed {
				continue
			}
			appID := strings.TrimSpace(strings.TrimPrefix(ep.ServerName, "work-local-"))
			if appID != "" {
				entries = append(entries, fmt.Sprintf("%s [%s_* non-destructive local tools; discovered on first call_tool]", ep.ServerName, appID))
			} else {
				entries = append(entries, fmt.Sprintf("%s [non-destructive local tools; discovered on first call_tool]", ep.ServerName))
			}
		}
	}
	_ = mounted

	if len(entries) == 0 {
		return "(no policy-allowed call_tool targets currently mounted in this session)", seen
	}
	return strings.Join(entries, "; "), seen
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

func (g *Gateway) listToolsFromWorkflowEndpoint(ctx context.Context, ep workflowMCPEndpoint) ([]runner.WorkflowToolMetadata, error) {
	return g.listWorkflowPages(ctx, &ep)
}

func (g *Gateway) listWorkflowPages(ctx context.Context, target *workflowMCPEndpoint) ([]runner.WorkflowToolMetadata, error) {
	ep := *target
	listBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/list",
		"params":  map[string]any{},
	})
	type toolsListRPC struct {
		Result struct {
			NextCursor string `json:"nextCursor"`
			Tools      []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Annotations struct {
					ReadOnlyHint    bool     `json:"readOnlyHint"`
					ReadOnlyActions []string `json:"readOnlyActions"`
					DestructiveHint *bool    `json:"destructiveHint"`
					OpenWorldHint   bool     `json:"openWorldHint"`
				} `json:"annotations"`
			} `json:"tools"`
		} `json:"result"`
		Error *workflowRPCError `json:"error"`
	}
	decodeRPC := func(hdr http.Header, raw []byte) (toolsListRPC, error) {
		var rpc toolsListRPC
		payload := extractMCPJSONBody(hdr.Get("Content-Type"), raw)
		if err := json.Unmarshal(payload, &rpc); err != nil {
			return rpc, err
		}
		return rpc, nil
	}

	status, hdr, raw, err := g.sendWorkflowEndpointRPC(ctx, ep, listBody, ep.upstreamSID)
	if err != nil {
		return nil, err
	}
	needInit := status == http.StatusNotFound || status == http.StatusBadRequest || status == http.StatusMethodNotAllowed
	sid := hdr.Get("Mcp-Session-Id")
	if sid == "" {
		sid = ep.upstreamSID
	}
	var rpc toolsListRPC
	if !needInit && status >= 200 && status < 300 {
		if parsed, dErr := decodeRPC(hdr, raw); dErr == nil {
			rpc = parsed
			if rpc.Error != nil && (rpc.Error.Code == -32000 || rpc.Error.Code == -32002) && strings.Contains(strings.ToLower(rpc.Error.Message), "initializ") {
				needInit = true
			}
		} else {
			return nil, dErr
		}
	}
	if needInit {
		initBody, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "initialize",
			"params": map[string]any{
				"protocolVersion": hostMCPVersion,
				"capabilities":    map[string]any{},
				"clientInfo":      map[string]any{"name": "hoxi-workflow", "version": "1.0.0"},
			},
		})
		initStatus, initHdr, _, initErr := g.sendWorkflowEndpointRPC(ctx, ep, initBody, "")
		if initErr != nil || initStatus < 200 || initStatus >= 300 {
			return nil, fmt.Errorf("initialize failed (%d)", initStatus)
		}
		sid = strings.TrimSpace(initHdr.Get("Mcp-Session-Id"))
		if code, _, _, err := g.sendWorkflowEndpointRPC(ctx, ep, []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`), sid); err != nil || code == 401 || code == 403 {
			return nil, fmt.Errorf("notifications/initialized failed (%d)", code)
		}
		status, hdr, raw, err = g.sendWorkflowEndpointRPC(ctx, ep, listBody, sid)
		if err != nil {
			return nil, err
		}
		if status < 200 || status >= 300 {
			return nil, fmt.Errorf("tools/list returned HTTP %d", status)
		}
		rpc, err = decodeRPC(hdr, raw)
		if err != nil {
			return nil, err
		}
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("tools/list returned HTTP %d", status)
	}
	if rpc.Error != nil {
		return nil, fmt.Errorf("tools/list JSON-RPC error (%d): %s", rpc.Error.Code, rpc.Error.Message)
	}
	if rpc.Result.Tools == nil {
		return nil, fmt.Errorf("invalid tools/list response")
	}
	all := rpc.Result.Tools
	seen := map[string]bool{}
	total := len(raw)
	for cursor := rpc.Result.NextCursor; cursor != ""; cursor = rpc.Result.NextCursor {
		if seen[cursor] || len(seen) >= 511 {
			return nil, fmt.Errorf("incomplete tools/list: cursor cycle or page limit")
		}
		seen[cursor] = true
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "tools/list", "id": len(seen) + 2, "params": map[string]string{"cursor": cursor}})
		status, hdr, raw, err = g.sendWorkflowEndpointRPC(ctx, ep, body, sid)
		total += len(raw)
		if err != nil || status != http.StatusOK || total > 16<<20 {
			return nil, fmt.Errorf("incomplete tools/list (HTTP %d)", status)
		}
		rpc, err = decodeRPC(hdr, raw)
		if err != nil || rpc.Error != nil || rpc.Result.Tools == nil {
			return nil, fmt.Errorf("invalid tools/list continuation")
		}
		all = append(all, rpc.Result.Tools...)
	}
	target.upstreamSID = sid
	out := make([]runner.WorkflowToolMetadata, 0, len(all))
	for _, t := range all {
		name := strings.TrimSpace(t.Name)
		if name == "" {
			continue
		}
		out = append(out, runner.WorkflowToolMetadata{
			Server:             ep.ServerName,
			Name:               name,
			Description:        strings.TrimSpace(t.Description),
			ReadOnlyHint:       t.Annotations.ReadOnlyHint,
			ReadOnlyActions:    append([]string(nil), t.Annotations.ReadOnlyActions...),
			DestructiveHint:    t.Annotations.DestructiveHint != nil && *t.Annotations.DestructiveHint,
			DestructiveHintSet: t.Annotations.DestructiveHint != nil,
			OpenWorldHint:      t.Annotations.OpenWorldHint,
			IsLocalWorkServer:  ep.IsLocalWorkServer,
		})
	}
	return out, nil
}

func extractMCPJSONBody(contentType string, raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if !strings.Contains(strings.ToLower(contentType), "text/event-stream") &&
		!bytes.HasPrefix(trimmed, []byte("event:")) &&
		!bytes.HasPrefix(trimmed, []byte("data:")) {
		return trimmed
	}
	lines := bytes.Split(trimmed, []byte("\n"))
	var cur [][]byte
	var last []byte
	flush := func() {
		if len(cur) == 0 {
			return
		}
		joined := bytes.TrimSpace(bytes.Join(cur, []byte("\n")))
		if len(joined) > 0 && json.Valid(joined) {
			last = joined
		}
		cur = nil
	}
	for _, line := range lines {
		t := bytes.TrimRight(line, "\r")
		if len(t) == 0 {
			flush()
			continue
		}
		if bytes.HasPrefix(t, []byte("data:")) {
			cur = append(cur, bytes.TrimSpace(t[len("data:"):]))
		}
	}
	flush()
	if len(last) > 0 {
		return last
	}
	return trimmed
}
