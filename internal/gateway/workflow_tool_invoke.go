package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/runner"
)

const (
	workflowMaxRateLimitRetries = 3
	workflowRateLimitMinWait    = 100 * time.Millisecond
	workflowRateLimitMaxWait    = 15 * time.Second
	workflowJSONRPCRateLimited  = -32005
)

var workflowRateLimitSleep = defaultWorkflowRateLimitSleep

func defaultWorkflowRateLimitSleep(ctx context.Context, wait time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (g *Gateway) invokeWorkflowToolEntry(
	ctx context.Context,
	grant *workflowMCPGrant,
	entry workflowToolEntry,
	callArgs map[string]any,
	sessionCache *sync.Map,
) (any, error) {
	if runner.IsBuiltInMediaMCPToolName(entry.Meta.Name) {
		rawArgs, _ := json.Marshal(callArgs)
		mcpRes := g.executeBuiltInMediaTool(ctx, grant.sessionID, grant.directory, strings.ToLower(strings.TrimSpace(entry.Meta.Name)), rawArgs)
		isErr, _ := mcpRes["isError"].(bool)
		if isErr {
			if sc, ok := mcpRes["structuredContent"].(map[string]any); ok {
				if msg, _ := sc["error"].(string); strings.TrimSpace(msg) != "" {
					return sc, errors.New(msg)
				}
			}
			return nil, errors.New("media tool execution failed")
		}
		if sc, ok := mcpRes["structuredContent"]; ok && sc != nil {
			return sc, nil
		}
		return mcpRes, nil
	}

	if entry.Meta.Name == runner.BuiltInBrowserMCPToolName {
		g.originMu.RLock()
		browserTok := g.browserAgentToken
		g.originMu.RUnlock()
		if browserTok == "" {
			return nil, errors.New("browser runtime unavailable")
		}
		rawArgs, _ := json.Marshal(stripBrowserPolicyOnlyArgs(callArgs))
		q := url.Values{}
		q.Set("sessionID", grant.sessionID)
		q.Set("directory", grant.directory)
		status, raw, err := g.doInternalMuxJSON(ctx, http.MethodPost, "/api/hoxi/browser/action?"+q.Encode(), rawArgs, browserTok)
		if err != nil {
			return nil, err
		}
		if status < 200 || status >= 300 {
			return nil, fmt.Errorf("hoxi_browser failed (HTTP %d): %s", status, strings.TrimSpace(string(raw)))
		}
		var parsed any
		if json.Unmarshal(raw, &parsed) == nil {
			return parsed, nil
		}
		return string(raw), nil
	}

	ep := entry.Endpoint
	callPayload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      entry.Meta.Name,
			"arguments": callArgs,
		},
	})
	if err != nil {
		return nil, err
	}

	cacheKey := workflowEndpointSignature(ep)
	for attempt := 0; ; attempt++ {
		sid := ep.upstreamSID
		if sessionCache != nil {
			if v, ok := sessionCache.Load(cacheKey); ok {
				sid, _ = v.(string)
			}
		}
		status, hdr, raw, err := g.sendWorkflowEndpointRPC(ctx, ep, callPayload, sid)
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
				return nil, fmt.Errorf("remote MCP %s initialize failed (HTTP %d)", ep.ServerName, initStatus)
			}
			sid = strings.TrimSpace(initHdr.Get("Mcp-Session-Id"))
			if sid != "" && sessionCache != nil {
				sessionCache.Store(cacheKey, sid)
			}
			return nil, fmt.Errorf("MCP tool %s failed (HTTP %d); not replayed, verify execution before retry", entry.Meta.Name, status)
		}
		if newSID := strings.TrimSpace(hdr.Get("Mcp-Session-Id")); newSID != "" && sessionCache != nil {
			sessionCache.Store(cacheKey, newSID)
		}

		if status == http.StatusTooManyRequests {
			var rpcErr *workflowRPCError
			var rpcData json.RawMessage
			if payload := extractMCPJSONBody(hdr.Get("Content-Type"), raw); len(payload) > 0 {
				var env struct {
					Error *workflowRPCError `json:"error"`
				}
				if json.Unmarshal(payload, &env) == nil && env.Error != nil {
					if env.Error.Code != 0 {
						rpcErr = env.Error
					}
					rpcData = env.Error.Data
				}
			}
			if attempt >= workflowMaxRateLimitRetries {
				return nil, formatWorkflowRateLimitError(entry.Meta.Name, status, rpcErr, raw)
			}
			wait := computeWorkflowRateLimitWait(attempt, hdr, rpcData, true, time.Now())
			if sleepErr := workflowRateLimitSleep(ctx, wait); sleepErr != nil {
				return nil, sleepErr
			}
			continue
		}

		if status < 200 || status >= 300 {
			return nil, fmt.Errorf("MCP tool %s failed (HTTP %d): %s", entry.Meta.Name, status, strings.TrimSpace(string(raw)))
		}

		payload := extractMCPJSONBody(hdr.Get("Content-Type"), raw)
		var rpc struct {
			Result struct {
				IsError           bool `json:"isError"`
				StructuredContent any  `json:"structuredContent"`
				Content           []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
			Error *workflowRPCError `json:"error"`
		}
		if err := json.Unmarshal(payload, &rpc); err != nil {
			return nil, fmt.Errorf("decode MCP response: %w", err)
		}
		if rpc.Error != nil {
			if rpc.Error.Code == -32601 || strings.HasPrefix(strings.ToLower(rpc.Error.Message), "unknown tool") {
				if grant != nil {
					grant.catalogMu.Lock()
					delete(grant.endpointCache, ep.ServerName)
					grant.catalogMu.Unlock()
				}
				tools, err := g.listToolsFromWorkflowEndpoint(ctx, ep)
				state := "absent"
				if err != nil {
					state = "unavailable"
				}
				for _, tool := range tools {
					if tool.Name == entry.Meta.Name {
						state = "present"
						break
					}
				}
				return nil, fmt.Errorf("MCP error (%d): refreshed catalog: %s; check current schema and execution before retry; not replayed", rpc.Error.Code, state)
			}
			if rpc.Error.Code == workflowJSONRPCRateLimited {
				if attempt >= workflowMaxRateLimitRetries {
					return nil, formatWorkflowRateLimitError(entry.Meta.Name, status, rpc.Error, raw)
				}
				wait := computeWorkflowRateLimitWait(attempt, hdr, rpc.Error.Data, false, time.Now())
				if sleepErr := workflowRateLimitSleep(ctx, wait); sleepErr != nil {
					return nil, sleepErr
				}
				continue
			}
			return nil, fmt.Errorf("MCP error (%d): %s", rpc.Error.Code, rpc.Error.Message)
		}

		var texts []string
		for _, c := range rpc.Result.Content {
			if strings.TrimSpace(c.Text) != "" {
				texts = append(texts, c.Text)
			}
		}
		joined := strings.Join(texts, "\n")
		if rpc.Result.IsError {
			if joined == "" {
				joined = "tool returned error"
			}
			return nil, errors.New(joined)
		}
		if rpc.Result.StructuredContent != nil {
			return g.maybeSignWorkAppReadOnlyScript(grant, entry, rpc.Result.StructuredContent), nil
		}
		if strings.TrimSpace(joined) != "" {
			var parsed any
			if json.Unmarshal([]byte(strings.TrimSpace(joined)), &parsed) == nil {
				return g.maybeSignWorkAppReadOnlyScript(grant, entry, parsed), nil
			}
		}
		return joined, nil
	}
}

type workflowRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func clampWorkflowRateLimitWait(wait time.Duration) time.Duration {
	if wait < workflowRateLimitMinWait {
		return workflowRateLimitMinWait
	}
	if wait > workflowRateLimitMaxWait {
		return workflowRateLimitMaxWait
	}
	return wait
}

func parseWorkflowRetryAfterHeader(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if secs, err := strconv.ParseInt(value, 10, 64); err == nil {
		if secs < 0 {
			return 0, false
		}
		if secs == 0 {
			return 0, true
		}
		maxSecs := int64(workflowRateLimitMaxWait / time.Second)
		if secs >= maxSecs {
			return workflowRateLimitMaxWait, true
		}
		return time.Duration(secs) * time.Second, true
	}
	if secs, err := strconv.ParseFloat(value, 64); err == nil && !math.IsNaN(secs) && !math.IsInf(secs, 0) {
		if secs < 0 {
			return 0, false
		}
		if secs == 0 {
			return 0, true
		}
		if secs >= float64(workflowRateLimitMaxWait/time.Second) {
			return workflowRateLimitMaxWait, true
		}
		return time.Duration(secs * float64(time.Second)), true
	}
	if at, err := http.ParseTime(value); err == nil {
		d := at.Sub(now)
		if d <= 0 {
			return 0, true
		}
		if d > workflowRateLimitMaxWait {
			return workflowRateLimitMaxWait, true
		}
		return d, true
	}
	return 0, false
}

func parseWorkflowRetryAfterJSONData(raw json.RawMessage, now time.Time) (time.Duration, bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return 0, false
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil || data == nil {
		return 0, false
	}
	sawZero := false
	for _, key := range []string{"retryAfterSeconds", "retryAfter"} {
		val, ok := data[key]
		if !ok || val == nil {
			continue
		}
		switch v := val.(type) {
		case float64:
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
				continue
			}
			if v == 0 {
				sawZero = true
				continue
			}
			if v >= float64(workflowRateLimitMaxWait/time.Second) {
				return workflowRateLimitMaxWait, true
			}
			return time.Duration(v * float64(time.Second)), true
		case string:
			d, parsed := parseWorkflowRetryAfterHeader(v, now)
			if !parsed {
				continue
			}
			if d > 0 {
				return d, true
			}
			sawZero = true
		}
	}
	if sawZero {
		return 0, true
	}
	return 0, false
}

func computeWorkflowRateLimitWait(
	attempt int,
	hdr http.Header,
	rpcData json.RawMessage,
	preferHeader bool,
	now time.Time,
) time.Duration {
	var hdrD time.Duration
	var hdrOK bool
	if hdr != nil {
		hdrD, hdrOK = parseWorkflowRetryAfterHeader(hdr.Get("Retry-After"), now)
	}
	dataD, dataOK := parseWorkflowRetryAfterJSONData(rpcData, now)

	var wait time.Duration
	hasExplicit := false
	consider := func(d time.Duration, ok bool) {
		if !ok {
			return
		}
		if d > 0 && (!hasExplicit || wait <= 0) {
			wait = d
			hasExplicit = true
		} else if !hasExplicit {
			wait = 0
			hasExplicit = true
		}
	}
	if preferHeader {
		consider(hdrD, hdrOK)
		consider(dataD, dataOK)
	} else {
		consider(dataD, dataOK)
		consider(hdrD, hdrOK)
	}
	if !hasExplicit {
		shift := attempt
		if shift < 0 {
			shift = 0
		}
		if shift > 4 {
			shift = 4
		}
		wait = time.Second << shift
	}
	return clampWorkflowRateLimitWait(wait)
}

func formatWorkflowRateLimitError(toolName string, status int, rpcErr *workflowRPCError, raw []byte) error {
	if rpcErr != nil {
		msg := strings.TrimSpace(rpcErr.Message)
		if msg == "" {
			msg = "RATE_LIMITED"
		}
		if status == http.StatusTooManyRequests {
			return fmt.Errorf("MCP tool %s rate limited after %d retries (HTTP %d, MCP error %d): %s",
				toolName, workflowMaxRateLimitRetries, status, rpcErr.Code, msg)
		}
		return fmt.Errorf("MCP tool %s rate limited after %d retries (MCP error %d): %s",
			toolName, workflowMaxRateLimitRetries, rpcErr.Code, msg)
	}
	body := strings.TrimSpace(string(raw))
	if body == "" {
		return fmt.Errorf("MCP tool %s rate limited after %d retries (HTTP %d)",
			toolName, workflowMaxRateLimitRetries, status)
	}
	return fmt.Errorf("MCP tool %s rate limited after %d retries (HTTP %d): %s",
		toolName, workflowMaxRateLimitRetries, status, body)
}
