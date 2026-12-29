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
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi-agent/agent"
	"github.com/hoxiai/hoxi/internal/buildinfo"
	"github.com/hoxiai/hoxi/internal/runner"
)

const (
	mediaMCPPath         = "/api/hoxi/media/mcp"
	mediaMCPMaxBodyBytes = 1 << 20
	mediaMCPTimeoutMs    = 300000
)

type mediaActiveCall struct {
	cancel    context.CancelFunc
	toolName  string
	startedAt time.Time
}

type mediaMCPGrant struct {
	sessionID string
	directory string
	runtime   string
	mode      string
	messageID string
	calls     map[string]mediaActiveCall
}

type mediaMCPState struct {
	mu     sync.Mutex
	tokens map[[sha256.Size]byte]mediaMCPGrant
	closed bool
	notify chan struct{}
}

func (g *Gateway) issueMediaMCPEntry(rec runner.SessionRecord, mode, messageID string) (map[string]any, func()) {
	noop := func() {}
	if g == nil || g.runner == nil || g.providers == nil {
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
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, noop
	}
	token := hex.EncodeToString(buf)
	key := sha256.Sum256([]byte(token))

	g.mediaMCP.mu.Lock()
	if g.mediaMCP.closed {
		g.mediaMCP.mu.Unlock()
		return nil, noop
	}
	if g.mediaMCP.tokens == nil {
		g.mediaMCP.tokens = make(map[[sha256.Size]byte]mediaMCPGrant)
	}
	g.mediaMCP.tokens[key] = mediaMCPGrant{
		sessionID: sid,
		directory: dir,
		runtime:   strings.TrimSpace(rec.Runtime),
		mode:      strings.TrimSpace(mode),
		messageID: strings.TrimSpace(messageID),
		calls:     make(map[string]mediaActiveCall),
	}
	g.mediaMCP.mu.Unlock()

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			g.mediaMCP.revoke(&key, "")
		})
	}
	entry := map[string]any{
		"type":             "remote",
		"url":              baseURL + mediaMCPPath,
		"headers":          map[string]string{"Authorization": "Bearer " + token},
		"startupTimeoutMs": mediaMCPTimeoutMs,
		"enabled":          true,
	}
	return entry, cleanup
}

func (s *mediaMCPState) revoke(key *[sha256.Size]byte, sessionID string) {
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

func (s *mediaMCPState) beginCall(parent context.Context, key [sha256.Size]byte, id, toolName string) (context.Context, func(), bool) {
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
	grant.calls[id] = mediaActiveCall{
		cancel:    cancel,
		toolName:  strings.TrimSpace(toolName),
		startedAt: time.Now(),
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

func (s *mediaMCPState) cancelCall(key [sha256.Size]byte, id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	var cancel context.CancelFunc
	if grant, ok := s.tokens[key]; ok {
		if call, exists := grant.calls[id]; exists {
			cancel = call.cancel
		}
	}
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *mediaMCPState) activeCountLocked() int {
	total := 0
	for _, g := range s.tokens {
		total += len(g.calls)
	}
	return total
}

func (s *mediaMCPState) activeCalls() []InflightBridgeCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []InflightBridgeCall
	for _, g := range s.tokens {
		for callID, call := range g.calls {
			tn := call.toolName
			if tn == "" {
				tn = runner.BuiltInMediaMCPServerName
			}
			out = append(out, InflightBridgeCall{
				Kind:      "media-mcp",
				ServerID:  runner.BuiltInMediaMCPServerName,
				SessionID: g.sessionID,
				ToolName:  tn,
				CallID:    callID,
				StartedAt: call.startedAt,
			})
		}
	}
	return out
}

func (s *mediaMCPState) waitDrained(ctx context.Context, maxWait time.Duration) bool {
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

func (g *Gateway) lookupMediaMCPGrant(key [sha256.Size]byte) (mediaMCPGrant, bool) {
	g.mediaMCP.mu.Lock()
	grant, ok := g.mediaMCP.tokens[key]
	g.mediaMCP.mu.Unlock()
	return grant, ok
}

func (g *Gateway) authenticateMediaMCP(r *http.Request) (mediaMCPGrant, [sha256.Size]byte, int, string) {
	var zeroKey [sha256.Size]byte
	if isRemoteRequest(r) {
		return mediaMCPGrant{}, zeroKey, http.StatusForbidden, "media MCP is desktop-only"
	}
	if !trustedHost(r.Host) {
		return mediaMCPGrant{}, zeroKey, http.StatusForbidden, "untrusted Host"
	}
	if r.URL.RawPath != "" {
		return mediaMCPGrant{}, zeroKey, http.StatusBadRequest, "encoded route paths are not accepted"
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return mediaMCPGrant{}, zeroKey, http.StatusForbidden, "loopback connection required"
		}
	}
	if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" || r.Header.Get("X-Hoxi-Browser") != "" {
		return mediaMCPGrant{}, zeroKey, http.StatusForbidden, "media MCP requests must not originate in a browser"
	}
	authValues := r.Header.Values("Authorization")
	if len(authValues) != 1 {
		return mediaMCPGrant{}, zeroKey, http.StatusUnauthorized, "missing media MCP bearer token"
	}
	kind, token, found := strings.Cut(authValues[0], " ")
	token = strings.TrimSpace(token)
	if !found || !strings.EqualFold(kind, "Bearer") || token == "" {
		return mediaMCPGrant{}, zeroKey, http.StatusUnauthorized, "invalid media MCP bearer token"
	}
	key := sha256.Sum256([]byte(token))
	grant, ok := g.lookupMediaMCPGrant(key)
	if !ok {
		return mediaMCPGrant{}, zeroKey, http.StatusUnauthorized, "media MCP token is invalid or expired"
	}
	return grant, key, http.StatusOK, ""
}

func (g *Gateway) handleMediaMCP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Add("Vary", "Accept")

	grant, key, status, errMsg := g.authenticateMediaMCP(r)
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

	accept := strings.Join(r.Header.Values("Accept"), ",")
	acceptJSON := mcpAccepts(accept, "application/json")
	if !acceptJSON && !mcpAccepts(accept, "text/event-stream") {
		writeJSONError(w, http.StatusNotAcceptable, "Accept must allow JSON or SSE")
		return
	}
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		writeJSONError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return
	}
	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, mediaMCPMaxBodyBytes))
	if err != nil {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "MCP request exceeds size limit")
		return
	}
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 || !json.Valid(payload) {
		_ = writeMCPResponse(w, acceptJSON, mcpResponse(nil, nil, &hostMCPError{-32700, "Parse error"}))
		return
	}
	if payload[0] == '[' {
		var items []json.RawMessage
		if json.Unmarshal(payload, &items) != nil || len(items) == 0 || len(items) > 16 {
			writeJSONError(w, http.StatusBadRequest, "MCP batch must contain 1 to 16 messages")
			return
		}
		if !mcpAccepts(accept, "text/event-stream") {
			writeJSONError(w, http.StatusNotAcceptable, "MCP batches require Accept: text/event-stream")
			return
		}
		wrote := false
		for _, item := range items {
			if r.Context().Err() != nil {
				return
			}
			if out := g.handleMediaMCPMessage(r, grant, key, item); out != nil {
				if err := writeMCPResponse(w, false, out); err != nil {
					return
				}
				if err := http.NewResponseController(w).Flush(); err != nil {
					return
				}
				wrote = true
			}
		}
		if !wrote {
			w.WriteHeader(http.StatusAccepted)
		}
		return
	}
	out := g.handleMediaMCPMessage(r, grant, key, payload)
	if out == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	_ = writeMCPResponse(w, acceptJSON, out)
}

func (g *Gateway) handleMediaMCPMessage(
	r *http.Request,
	grant mediaMCPGrant,
	key [sha256.Size]byte,
	raw []byte,
) map[string]any {
	var req hostMCPRequest
	if json.Unmarshal(raw, &req) != nil || req.JSONRPC != "2.0" || req.Method == "" {
		return mcpResponse(nil, nil, &hostMCPError{-32600, "Invalid Request"})
	}
	if len(req.ID) == 0 {
		if req.Method == "notifications/cancelled" {
			var p struct {
				RequestID json.RawMessage `json:"requestId"`
			}
			if json.Unmarshal(req.Params, &p) == nil {
				g.mediaMCP.cancelCall(key, browserMCPCallID(p.RequestID))
			}
		}
		return nil
	}
	if !validMCPID(req.ID) {
		return mcpResponse(nil, nil, &hostMCPError{-32600, "Invalid Request"})
	}
	if req.Method == "tools/call" {
		var toolParams struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(req.Params, &toolParams)
		callID := browserMCPCallID(req.ID)
		ctx, endCall, ok := g.mediaMCP.beginCall(r.Context(), key, callID, toolParams.Name)
		if !ok {
			return mcpResponse(req.ID, nil, &hostMCPError{-32600, "Duplicate or inactive media MCP call"})
		}
		defer endCall()
		r = r.WithContext(ctx)
	}
	result, rpcErr := g.dispatchMediaMCPRequest(r, grant, key, req)
	return mcpResponse(req.ID, result, rpcErr)
}

func (g *Gateway) dispatchMediaMCPRequest(
	r *http.Request,
	grant mediaMCPGrant,
	key [sha256.Size]byte,
	req hostMCPRequest,
) (any, *hostMCPError) {
	switch req.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": hostMCPVersion,
			"serverInfo": map[string]string{
				"name":    runner.BuiltInMediaMCPServerName,
				"version": buildinfo.Version,
			},
			"capabilities": map[string]any{"tools": map[string]any{}},
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": mediaMCPToolDefinitions()}, nil
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &params) != nil || strings.TrimSpace(params.Name) == "" {
			return nil, &hostMCPError{-32602, "Invalid tool parameters"}
		}
		if !runner.IsBuiltInMediaMCPToolName(params.Name) {
			return nil, &hostMCPError{-32602, "Unknown media tool"}
		}
		return g.callMediaMCPTool(r, grant, key, strings.ToLower(strings.TrimSpace(params.Name)), params.Arguments)
	default:
		return nil, &hostMCPError{-32601, "Method not found"}
	}
}

func mediaMCPToolResult(text string, structured any, failed bool) map[string]any {
	res := map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": failed,
	}
	if structured != nil {
		res["structuredContent"] = structured
	}
	return res
}

func (g *Gateway) callMediaMCPTool(
	r *http.Request,
	grant mediaMCPGrant,
	key [sha256.Size]byte,
	toolName string,
	rawArgs json.RawMessage,
) (any, *hostMCPError) {
	if _, active := g.lookupMediaMCPGrant(key); !active {
		return mediaMCPToolResult("Hoxi media MCP session is no longer active", nil, true), nil
	}
	if len(bytes.TrimSpace(rawArgs)) == 0 {
		rawArgs = json.RawMessage(`{}`)
	}
	if g.runner == nil {
		return mediaMCPToolResult("Hoxi runner service is unavailable", nil, true), nil
	}
	if err := g.runner.GateMediaMCPAction(r.Context(), grant.sessionID, grant.runtime, grant.mode, grant.messageID, toolName, rawArgs); err != nil {
		return mediaMCPToolResult(err.Error(), map[string]any{"ok": false, "denied": true, "error": err.Error()}, true), nil
	}
	if err := r.Context().Err(); err != nil {
		return mediaMCPToolResult(err.Error(), nil, true), nil
	}
	return g.executeBuiltInMediaTool(r.Context(), grant.sessionID, grant.directory, toolName, rawArgs), nil
}

func (g *Gateway) executeBuiltInMediaTool(
	ctx context.Context,
	sessionID, directory, toolName string,
	rawArgs json.RawMessage,
) map[string]any {
	if toolName == runner.BuiltInMediaModelsToolName {
		var args struct {
			Kind    string `json:"kind"`
			Refresh bool   `json:"refresh"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		if g.providers == nil {
			out := map[string]any{"ok": false, "error": "provider service is unavailable"}
			raw, _ := json.Marshal(out)
			return mediaMCPToolResult(string(raw), out, true)
		}
		snap := g.providers.GetMediaCapabilitiesSnapshot(args.Refresh)
		kind := strings.ToLower(strings.TrimSpace(args.Kind))
		payload := map[string]any{
			"ok":             true,
			"cached":         snap.Cached,
			"hasImageModel":  len(snap.ImageModels) > 0,
			"hasVideoModel":  len(snap.VideoModels) > 0,
			"hasSpeechModel": len(snap.SpeechModels) > 0,
			"roles":          snap.Roles,
		}
		switch kind {
		case "image":
			payload["imageModels"] = snap.ImageModels
		case "video":
			payload["videoModels"] = snap.VideoModels
		case "speech", "tts":
			payload["speechModels"] = snap.SpeechModels
		default:
			payload["imageModels"] = snap.ImageModels
			payload["videoModels"] = snap.VideoModels
			payload["speechModels"] = snap.SpeechModels
		}
		raw, _ := json.Marshal(payload)
		return mediaMCPToolResult(string(raw), payload, false)
	}

	tc := agent.ToolContext{
		SessionID:   sessionID,
		WorktreeDir: directory,
	}
	var (
		res agent.HostToolResult
		err error
	)
	switch toolName {
	case runner.BuiltInMediaImageToolName:
		res, err = g.invokeNativeImageTool(ctx, tc, rawArgs)
	case runner.BuiltInMediaVideoToolName:
		res, err = g.invokeNativeVideoTool(ctx, tc, rawArgs)
	case runner.BuiltInMediaSpeechToolName:
		res, err = g.invokeNativeSpeechTool(ctx, tc, rawArgs)
	default:
		return mediaMCPToolResult("unsupported media tool: "+toolName, nil, true)
	}
	if err != nil {
		structured := map[string]any{"ok": false, "error": err.Error()}
		if res.Metadata != nil {
			structured = res.Metadata
			if mc, ok := structured["missingCapability"].(string); ok && strings.TrimSpace(mc) != "" {
				structured["configured"] = false
			}
		}
		raw, _ := json.Marshal(structured)
		return mediaMCPToolResult(string(raw), structured, true)
	}
	outText := strings.TrimSpace(res.Output)
	if res.Metadata != nil {
		if raw, mErr := json.Marshal(res.Metadata); mErr == nil {
			outText = string(raw)
		}
	}
	return mediaMCPToolResult(outText, res.Metadata, false)
}

func mediaMCPToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        runner.BuiltInMediaImageToolName,
			"description": "Generate or edit images via Hoxi's configured image models and save workspace-relative outputs (supports prompt, inputPaths, outputPath, aspectRatio, imageSize, count, modelID, providerID).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt":      map[string]any{"type": "string", "description": "Image generation or editing prompt"},
					"providerID":  map[string]any{"type": "string", "description": "Optional provider ID override"},
					"modelID":     map[string]any{"type": "string", "description": "Optional model ID override"},
					"aspectRatio": map[string]any{"type": "string", "description": "Aspect ratio (e.g. 1:1, 16:9, 9:16, 4:3, 3:4)"},
					"imageSize":   map[string]any{"type": "string", "description": "Resolution tier: 1K | 2K | 4K"},
					"count":       map[string]any{"type": "integer", "minimum": 1, "maximum": 4, "description": "Number of images to generate (1..4)"},
					"inputPaths":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Workspace-relative reference/edit input image paths"},
					"outputPath":  map[string]any{"type": "string", "description": "Workspace-relative output file path"},
				},
				"required": []string{"prompt"},
			},
		},
		{
			"name":        runner.BuiltInMediaVideoToolName,
			"description": "Generate videos via Hoxi's configured video models (Veo, Wan, Seedance, Kling, etc.). Returns structured missingCapability metadata when no video model is configured.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt":          map[string]any{"type": "string", "description": "Video generation prompt"},
					"providerID":      map[string]any{"type": "string", "description": "Optional provider ID override"},
					"modelID":         map[string]any{"type": "string", "description": "Optional model ID override"},
					"aspectRatio":     map[string]any{"type": "string", "description": "Aspect ratio: 16:9 | 9:16 | 1:1 | 4:3 | 3:4"},
					"resolution":      map[string]any{"type": "string", "description": "Resolution tier: 720p | 1080p"},
					"durationSeconds": map[string]any{"type": "integer", "minimum": 2, "maximum": 20, "description": "Target clip duration in seconds"},
					"inputPaths":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional workspace-relative first-frame image paths"},
					"outputPath":      map[string]any{"type": "string", "description": "Workspace-relative output file path"},
				},
				"required": []string{"prompt"},
			},
		},
		{
			"name":        runner.BuiltInMediaSpeechToolName,
			"description": "Synthesize spoken audio (TTS) via Hoxi's configured speech models. Returns structured missingCapability metadata when no speech model is configured.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"text":       map[string]any{"type": "string", "description": "Text to synthesize into speech"},
					"providerID": map[string]any{"type": "string", "description": "Optional provider ID override"},
					"modelID":    map[string]any{"type": "string", "description": "Optional model ID override"},
					"voice":      map[string]any{"type": "string", "description": "Voice identifier (e.g. alloy, nova, Kore)"},
					"format":     map[string]any{"type": "string", "description": "Audio format: mp3 | wav | opus | flac | aac"},
					"speed":      map[string]any{"type": "number", "description": "Playback speed (0.25-4.0)"},
					"outputPath": map[string]any{"type": "string", "description": "Workspace-relative output file path"},
				},
				"required": []string{"text"},
			},
		},
		{
			"name":        runner.BuiltInMediaModelsToolName,
			"description": "List configured local/BYOK image, video, and speech models from Hoxi's fast cached capability catalog.",
			"annotations": map[string]any{"readOnlyHint": true},
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"kind":    map[string]any{"type": "string", "enum": []string{"all", "image", "video", "speech"}, "description": "Media capability category to inspect (default: all)"},
					"refresh": map[string]any{"type": "boolean", "description": "Bypass short-TTL cache and refresh capabilities"},
				},
			},
		},
	}
}
