package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

const (
	relayResponsesPath      = "/v1/responses"
	relayEmbeddingsPath     = "/v1/embeddings"
	relayImagesGenPath      = "/v1/images/generations"
	relayAudioTransPath     = "/v1/audio/transcriptions"
	maxRelayStickySessions  = 256
	relayStickySessionTTLMs = 30 * 60 * 1000
)

type relayStickyEntry struct {
	providerID string
	modelID    string
	expiresAt  int64
}

var relayStickyPool struct {
	mu      sync.Mutex
	order   []string
	entries map[string]relayStickyEntry
}

func deriveRelaySessionKey(r *http.Request, payload map[string]any) string {
	for _, hdr := range []string{"X-Session-ID", "X-Conversation-ID", "Openai-Conversation-Id"} {
		if v := strings.TrimSpace(r.Header.Get(hdr)); v != "" {
			return "h:" + v
		}
	}
	if payload != nil {
		if u, ok := payload["user"].(string); ok && strings.TrimSpace(u) != "" {
			return "u:" + strings.TrimSpace(u)
		}
		if msgs, ok := payload["messages"].([]any); ok && len(msgs) > 0 {
			var seed strings.Builder
			limit := len(msgs)
			if limit > 2 {
				limit = 2
			}
			for i := 0; i < limit; i++ {
				if m, ok := msgs[i].(map[string]any); ok {
					role, _ := m["role"].(string)
					seed.WriteString(role)
					seed.WriteByte(':')
					seed.WriteString(extractRelayMessageText(m["content"]))
					seed.WriteByte('\n')
				}
			}
			if seed.Len() > 0 {
				sum := sha256.Sum256([]byte(seed.String()))
				return "m:" + hex.EncodeToString(sum[:12])
			}
		}
	}
	return ""
}

func (s *Service) lookupRelayStickyTarget(poolID, sessionKey string) (string, string, bool) {
	if poolID == "" || sessionKey == "" {
		return "", "", false
	}
	key := poolID + "\x00" + sessionKey
	now := time.Now().UnixMilli()

	relayStickyPool.mu.Lock()
	entry, ok := relayStickyPool.entries[key]
	if ok && now > entry.expiresAt {
		delete(relayStickyPool.entries, key)
		ok = false
	}
	relayStickyPool.mu.Unlock()
	if !ok {
		return "", "", false
	}
	if !s.relayCandidateCompatible(entry.providerID) {
		return "", "", false
	}
	if s.breaker != nil {
		if allowed, _ := s.breaker.Evaluate(entry.providerID, entry.modelID); !allowed {
			return "", "", false
		}
	}
	return entry.providerID, entry.modelID, true
}

func rememberRelayStickyTarget(poolID, sessionKey, providerID, modelID string) {
	if poolID == "" || sessionKey == "" || providerID == "" || modelID == "" {
		return
	}
	key := poolID + "\x00" + sessionKey
	now := time.Now().UnixMilli()

	relayStickyPool.mu.Lock()
	defer relayStickyPool.mu.Unlock()
	if relayStickyPool.entries == nil {
		relayStickyPool.entries = make(map[string]relayStickyEntry)
	}
	if _, exists := relayStickyPool.entries[key]; !exists {
		relayStickyPool.order = append(relayStickyPool.order, key)
	}
	relayStickyPool.entries[key] = relayStickyEntry{
		providerID: providerID,
		modelID:    modelID,
		expiresAt:  now + relayStickySessionTTLMs,
	}
	for len(relayStickyPool.order) > maxRelayStickySessions {
		evict := relayStickyPool.order[0]
		relayStickyPool.order = relayStickyPool.order[1:]
		delete(relayStickyPool.entries, evict)
	}
}

func extractRelayMessageText(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				if t, _ := m["text"].(string); t != "" {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func extractRelayInputImagesAndText(content any) (string, []llm.ImageInput) {
	switch c := content.(type) {
	case string:
		return c, nil
	case []any:
		var texts []string
		var imgs []llm.ImageInput
		for _, item := range c {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := m["type"].(string)
			switch typ {
			case "text", "input_text":
				if txt, _ := m["text"].(string); txt != "" {
					texts = append(texts, txt)
				}
			case "image_url", "input_image":
				rawURL := ""
				if s, ok := m["image_url"].(string); ok {
					rawURL = s
				} else if uMap, ok := m["image_url"].(map[string]any); ok {
					rawURL, _ = uMap["url"].(string)
				}
				if strings.HasPrefix(strings.TrimSpace(rawURL), "data:") {
					if img, ok := decodeDataURIImage(rawURL); ok && len(img.Data) > 0 {
						imgs = append(imgs, llm.ImageInput{Mime: img.Mime, Data: img.Data})
					}
				}
			}
		}
		return strings.Join(texts, "\n"), imgs
	default:
		return "", nil
	}
}

func extractRelayMaxTokens(payload map[string]any) int {
	for _, k := range []string{"max_completion_tokens", "max_tokens", "max_output_tokens"} {
		if v, ok := payload[k].(float64); ok && int(v) > 0 {
			return int(v)
		}
	}
	return 0
}

func (s *Service) callRelayGoogleChat(
	ctx context.Context,
	baseURL, authSecret string,
	headers map[string]string,
	modelID string,
	payload map[string]any,
) (string, int, int, int, []byte, error) {
	cleanModel := strings.TrimPrefix(strings.TrimSpace(modelID), "models/")
	targetURL := googleModelsBaseURL(baseURL) + "/" + url.PathEscape(cleanModel) + ":generateContent"

	var sysTexts []string
	var contents []map[string]any
	if msgs, ok := payload["messages"].([]any); ok {
		for _, item := range msgs {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			role, _ := m["role"].(string)
			txt, imgs := extractRelayInputImagesAndText(m["content"])
			if role == "system" || role == "developer" {
				if strings.TrimSpace(txt) != "" {
					sysTexts = append(sysTexts, txt)
				}
				continue
			}
			gRole := "user"
			if role == "assistant" {
				gRole = "model"
			}
			var parts []map[string]any
			for _, img := range imgs {
				parts = append(parts, map[string]any{
					"inlineData": map[string]string{
						"mimeType": img.Mime,
						"data":     base64.StdEncoding.EncodeToString(img.Data),
					},
				})
			}
			if txt != "" || len(parts) == 0 {
				parts = append(parts, map[string]any{"text": txt})
			}
			contents = append(contents, map[string]any{"role": gRole, "parts": parts})
		}
	}
	if len(contents) == 0 {
		contents = []map[string]any{{"role": "user", "parts": []map[string]any{{"text": "Hello"}}}}
	}

	gBody := map[string]any{"contents": contents}
	if len(sysTexts) > 0 {
		gBody["systemInstruction"] = map[string]any{
			"parts": []map[string]string{{"text": strings.Join(sysTexts, "\n\n")}},
		}
	}
	genCfg := map[string]any{}
	if maxTok := extractRelayMaxTokens(payload); maxTok > 0 {
		genCfg["maxOutputTokens"] = maxTok
	}
	if temp, ok := payload["temperature"].(float64); ok {
		genCfg["temperature"] = temp
	}
	if len(genCfg) > 0 {
		gBody["generationConfig"] = genCfg
	}

	conn := imageGenConn{BaseURL: baseURL, APIKey: authSecret, Headers: headers}
	status, respBytes, err := s.doJSONImageRequest(ctx, conn, true, targetURL, gBody, 120*time.Second)
	if err != nil {
		return "", 0, 0, 0, nil, err
	}
	if status < 200 || status >= 300 {
		return "", 0, 0, status, respBytes, nil
	}

	var parsed struct {
		UsageMetadata *struct {
			PromptTokenCount     int `json:"promptTokenCount"`
			CandidatesTokenCount int `json:"candidatesTokenCount"`
		} `json:"usageMetadata"`
	}
	_ = json.Unmarshal(respBytes, &parsed)
	var pTok, cTok int
	if parsed.UsageMetadata != nil {
		pTok = parsed.UsageMetadata.PromptTokenCount
		cTok = parsed.UsageMetadata.CandidatesTokenCount
	}
	return extractLLMTextContent(respBytes), pTok, cTok, status, nil, nil
}

func (s *Service) callRelayAnthropicChat(
	ctx context.Context,
	baseURL, authSecret string,
	headers map[string]string,
	modelID string,
	payload map[string]any,
) (string, int, int, int, []byte, error) {
	trimmedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	targetURL := trimmedBase + "/v1/messages"
	if strings.HasSuffix(trimmedBase, "/v1") {
		targetURL = trimmedBase + "/messages"
	} else if strings.HasSuffix(trimmedBase, "/messages") {
		targetURL = trimmedBase
	}
	var sysTexts []string
	var messages []map[string]any
	if msgs, ok := payload["messages"].([]any); ok {
		for _, item := range msgs {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			role, _ := m["role"].(string)
			txt, imgs := extractRelayInputImagesAndText(m["content"])
			if role == "system" || role == "developer" {
				if strings.TrimSpace(txt) != "" {
					sysTexts = append(sysTexts, txt)
				}
				continue
			}
			aRole := "user"
			if role == "assistant" {
				aRole = "assistant"
			}
			var blocks []map[string]any
			for _, img := range imgs {
				blocks = append(blocks, map[string]any{
					"type": "image",
					"source": map[string]string{
						"type":       "base64",
						"media_type": img.Mime,
						"data":       base64.StdEncoding.EncodeToString(img.Data),
					},
				})
			}
			if txt != "" || len(blocks) == 0 {
				blocks = append(blocks, map[string]any{"type": "text", "text": txt})
			}
			messages = append(messages, map[string]any{"role": aRole, "content": blocks})
		}
	}
	if len(messages) == 0 {
		messages = []map[string]any{{"role": "user", "content": "Hello"}}
	}
	maxTok := extractRelayMaxTokens(payload)
	if maxTok <= 0 {
		maxTok = 8192
	}
	aBody := map[string]any{
		"model":      modelID,
		"max_tokens": maxTok,
		"messages":   messages,
	}
	if len(sysTexts) > 0 {
		aBody["system"] = strings.Join(sysTexts, "\n\n")
	}
	if temp, ok := payload["temperature"].(float64); ok && !isClaudeSamplingForbiddenModel(modelID) {
		aBody["temperature"] = temp
	}

	rawReq, _ := json.Marshal(aBody)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(rawReq))
	if err != nil {
		return "", 0, 0, 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	for k, v := range headers {
		if k != "" && v != "" {
			req.Header.Set(k, v)
		}
	}
	if authSecret != "" && req.Header.Get("x-api-key") == "" && req.Header.Get("Authorization") == "" {
		req.Header.Set("x-api-key", authSecret)
	}

	transport := providerTransport
	if isLoopbackURL(baseURL) {
		transport = localTransport
	}
	resp, err := (&http.Client{Timeout: 120 * time.Second, Transport: transport}).Do(req)
	if err != nil {
		return "", 0, 0, 0, nil, err
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxRelayBody))
	if err != nil {
		return "", 0, 0, resp.StatusCode, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", 0, 0, resp.StatusCode, respBytes, nil
	}
	var parsed struct {
		Usage *struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	_ = json.Unmarshal(respBytes, &parsed)
	var pTok, cTok int
	if parsed.Usage != nil {
		pTok = parsed.Usage.InputTokens
		cTok = parsed.Usage.OutputTokens
	}
	return extractLLMTextContent(respBytes), pTok, cTok, resp.StatusCode, nil, nil
}

func (s *Service) callRelayCodexChat(
	ctx context.Context,
	baseURL, authSecret string,
	headers map[string]string,
	modelID string,
	payload map[string]any,
) (string, int, int, int, []byte, error) {
	trimmedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	targetURL := trimmedBase + "/responses"
	if strings.HasSuffix(strings.ToLower(trimmedBase), "/responses") {
		targetURL = trimmedBase
	}
	var sysTexts []string
	var inputItems []map[string]any
	if msgs, ok := payload["messages"].([]any); ok {
		for _, item := range msgs {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			role, _ := m["role"].(string)
			txt := extractRelayMessageText(m["content"])
			if role == "system" || role == "developer" {
				if strings.TrimSpace(txt) != "" {
					sysTexts = append(sysTexts, txt)
				}
				continue
			}
			rRole := "user"
			cType := "input_text"
			if role == "assistant" {
				rRole = "assistant"
				cType = "output_text"
			}
			inputItems = append(inputItems, map[string]any{
				"role":    rRole,
				"content": []map[string]any{{"type": cType, "text": txt}},
			})
		}
	}
	if len(inputItems) == 0 {
		inputItems = []map[string]any{{"role": "user", "content": []map[string]any{{"type": "input_text", "text": "Hello"}}}}
	}
	cBody := map[string]any{
		"model":  modelID,
		"input":  inputItems,
		"store":  false,
		"stream": true,
	}
	if len(sysTexts) > 0 {
		cBody["instructions"] = strings.Join(sysTexts, "\n\n")
	}
	if eff, _ := payload["reasoning_effort"].(string); strings.TrimSpace(eff) != "" {
		cBody["reasoning"] = map[string]string{"effort": strings.TrimSpace(eff)}
	}
	normalizeCodexBackendResponsesMap(cBody)

	rawReq, _ := json.Marshal(cBody)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(rawReq))
	if err != nil {
		return "", 0, 0, 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Accept-Encoding", "identity")
	for k, v := range headers {
		if k != "" && v != "" {
			req.Header.Set(k, v)
		}
	}
	if authSecret != "" && req.Header.Get("Authorization") == "" {
		req.Header.Set("Authorization", "Bearer "+authSecret)
	}
	transport := providerTransport
	if isLoopbackURL(baseURL) {
		transport = localTransport
	}
	resp, err := (&http.Client{Timeout: 120 * time.Second, Transport: transport}).Do(req)
	if err != nil {
		return "", 0, 0, 0, nil, err
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxRelayBody))
	if err != nil {
		return "", 0, 0, resp.StatusCode, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", 0, 0, resp.StatusCode, respBytes, nil
	}
	reply := extractLLMTextContent(respBytes)
	pTok, cTok := extractSSEUsage(respBytes)
	return reply, pTok, cTok, resp.StatusCode, nil, nil
}

func (s *Service) serveRelayEmbeddings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var payload struct {
		Model string `json:"model"`
		Input any    `json:"input"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, maxRelayBody)).Decode(&payload) != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	var inputs []string
	switch v := payload.Input.(type) {
	case string:
		if v != "" {
			inputs = []string{v}
		}
	case []any:
		for _, item := range v {
			if str, ok := item.(string); ok {
				inputs = append(inputs, str)
			}
		}
	}
	if len(inputs) == 0 {
		writeJSONError(w, http.StatusBadRequest, "input is required")
		return
	}
	var pid, mid string
	if raw := strings.TrimSpace(payload.Model); raw != "" {
		if p, m, ok := strings.Cut(raw, "/"); ok {
			pid, mid = strings.TrimSpace(p), strings.TrimSpace(m)
		} else {
			mid = raw
		}
	}
	res, err := s.EmbedTexts(r.Context(), llm.EmbeddingRequest{
		ProviderID: pid,
		ModelID:    mid,
		Inputs:     inputs,
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": map[string]any{"message": err.Error(), "type": "invalid_request_error"},
		})
		return
	}
	data := make([]map[string]any, len(res.Vectors))
	for i, vec := range res.Vectors {
		data[i] = map[string]any{
			"object":    "embedding",
			"index":     i,
			"embedding": vec,
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"model":  res.ProviderID + "/" + res.ModelID,
		"data":   data,
	})
}

func (s *Service) serveRelayImages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var payload struct {
		Model       string `json:"model"`
		Prompt      string `json:"prompt"`
		N           int    `json:"n"`
		Size        string `json:"size"`
		AspectRatio string `json:"aspect_ratio"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, maxRelayBody)).Decode(&payload) != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	var pid, mid string
	if raw := strings.TrimSpace(payload.Model); raw != "" {
		if p, m, ok := strings.Cut(raw, "/"); ok {
			pid, mid = strings.TrimSpace(p), strings.TrimSpace(m)
		} else {
			mid = raw
		}
	}
	aspect := strings.TrimSpace(payload.AspectRatio)
	if aspect == "" {
		switch strings.TrimSpace(payload.Size) {
		case "1792x1024", "1536x1024":
			aspect = "16:9"
		case "1024x1792", "1024x1536":
			aspect = "9:16"
		}
	}
	res, err := s.GenerateImage(r.Context(), llm.ImageRequest{
		ProviderID:  pid,
		ModelID:     mid,
		Prompt:      payload.Prompt,
		Count:       payload.N,
		AspectRatio: aspect,
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": map[string]any{"message": err.Error(), "type": "invalid_request_error"},
		})
		return
	}
	data := make([]map[string]any, len(res.Images))
	for i, img := range res.Images {
		data[i] = map[string]any{
			"b64_json":       base64.StdEncoding.EncodeToString(img.Data),
			"revised_prompt": res.Text,
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"created": time.Now().Unix(),
		"data":    data,
	})
}

func (s *Service) serveRelayAudioTranscription(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	if err := r.ParseMultipartForm(maxRelayBody); err != nil {
		writeJSONError(w, http.StatusBadRequest, "multipart/form-data is required")
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "file field is required")
		return
	}
	defer file.Close()
	audioBytes, err := io.ReadAll(io.LimitReader(file, maxRelayBody))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var pid, mid string
	if raw := strings.TrimSpace(r.FormValue("model")); raw != "" {
		if p, m, ok := strings.Cut(raw, "/"); ok {
			pid, mid = strings.TrimSpace(p), strings.TrimSpace(m)
		} else if !strings.EqualFold(raw, "whisper-1") {
			mid = raw
		}
	}
	res, err := s.TranscribeAudio(r.Context(), llm.AudioTranscribeRequest{
		ProviderID: pid,
		ModelID:    mid,
		Filename:   hdr.Filename,
		Mime:       hdr.Header.Get("Content-Type"),
		Data:       audioBytes,
		Language:   r.FormValue("language"),
		Prompt:     r.FormValue("prompt"),
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": map[string]any{"message": err.Error(), "type": "invalid_request_error"},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"text": res.Text})
}

func (s *Service) serveRelayResponses(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxRelayBody+1))
	if err != nil || len(raw) > maxRelayBody {
		writeJSONError(w, http.StatusBadRequest, "invalid or oversized request body")
		return
	}
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil || payload == nil {
		writeJSONError(w, http.StatusBadRequest, "request body must be a JSON object")
		return
	}
	requested, _ := payload["model"].(string)
	sessionKey := deriveRelaySessionKey(r, payload)
	providerID, modelID, err := s.relayResolveModelWithSession(requested, sessionKey)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": map[string]any{"message": err.Error(), "type": "invalid_request_error"},
		})
		return
	}
	baseURL, authSecret, npm, headers := s.resolveEffectiveProviderConnection(providerID, "", "")
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	proto := effectiveProviderProtocol(providerID, npm, baseURL)
	if proto != "openai" {
		// Convert simple Responses input to messages and reuse translated chat
		var msgs []any
		if instr, ok := payload["instructions"].(string); ok && strings.TrimSpace(instr) != "" {
			msgs = append(msgs, map[string]any{"role": "system", "content": instr})
		}
		switch inp := payload["input"].(type) {
		case string:
			msgs = append(msgs, map[string]any{"role": "user", "content": inp})
		case []any:
			msgs = append(msgs, inp...)
		}
		chatPayload := map[string]any{
			"model":    requested,
			"messages": msgs,
		}
		var reply string
		var status int
		var rawErr []byte
		if proto == "google" {
			reply, _, _, status, rawErr, err = s.callRelayGoogleChat(r.Context(), baseURL, authSecret, headers, modelID, chatPayload)
		} else {
			reply, _, _, status, rawErr, err = s.callRelayAnthropicChat(r.Context(), baseURL, authSecret, headers, modelID, chatPayload)
		}
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": map[string]any{"message": err.Error()}})
			return
		}
		if status < 200 || status >= 300 {
			writeRelayUpstreamError(w, status, rawErr)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id":          fmt.Sprintf("resp_hoxi_%d", time.Now().UnixNano()),
			"object":      "response",
			"model":       providerID + "/" + modelID,
			"output_text": reply,
			"output": []map[string]any{{
				"type": "message",
				"role": "assistant",
				"content": []map[string]any{{
					"type": "output_text",
					"text": reply,
				}},
			}},
		})
		return
	}

	payload["model"] = modelID
	if isCodexChatGPTBackendURL(baseURL) {
		normalizeCodexBackendResponsesMap(payload)
	}
	body, _ := json.Marshal(payload)
	respURL := baseURL + "/responses"
	if strings.HasSuffix(strings.ToLower(baseURL), "/responses") {
		respURL = baseURL
	}
	outReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, respURL, bytes.NewReader(body))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	outReq.Header.Set("Content-Type", "application/json")
	outReq.Header.Set("Accept", "application/json")
	if stream, _ := payload["stream"].(bool); stream {
		outReq.Header.Set("Accept", "text/event-stream")
		outReq.Header.Set("Accept-Encoding", "identity")
	}
	for k, v := range headers {
		if k != "" && v != "" {
			outReq.Header.Set(k, v)
		}
	}
	if authSecret != "" {
		outReq.Header.Set("Authorization", "Bearer "+authSecret)
	}
	transport := providerTransport
	if isLoopbackURL(baseURL) {
		transport = localTransport
	}
	resp, err := (&http.Client{Transport: transport}).Do(outReq)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": map[string]any{"message": err.Error()}})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		writeRelayUpstreamError(w, resp.StatusCode, rawErr)
		return
	}
	copyRelayHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_ = streamRelayBody(w, resp.Body)
}
