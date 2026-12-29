package gateway

import (
	"bytes"
	"context"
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

func (g *Gateway) listToolsFromWorkflowEndpoint(ctx context.Context, ep workflowMCPEndpoint) ([]runner.WorkflowToolMetadata, error) {
	listBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/list",
		"params":  map[string]any{},
	})
	status, hdr, raw, err := g.sendWorkflowEndpointRPC(ctx, ep, listBody, "")
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound || status == http.StatusBadRequest {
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
		sid := strings.TrimSpace(initHdr.Get("Mcp-Session-Id"))
		status, hdr, raw, err = g.sendWorkflowEndpointRPC(ctx, ep, listBody, sid)
		if err != nil {
			return nil, err
		}
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("tools/list returned HTTP %d", status)
	}
	payload := extractMCPJSONBody(hdr.Get("Content-Type"), raw)
	var rpc struct {
		Result struct {
			Tools []struct {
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
	}
	if err := json.Unmarshal(payload, &rpc); err != nil {
		return nil, err
	}
	out := make([]runner.WorkflowToolMetadata, 0, len(rpc.Result.Tools))
	for _, t := range rpc.Result.Tools {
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
