package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

type testProviderModelRequest struct {
	ProviderID string            `json:"providerID,omitempty"`
	BaseURL    string            `json:"baseURL,omitempty"`
	APIKey     string            `json:"apiKey,omitempty"`
	NPM        string            `json:"npm,omitempty"`
	ModelID    string            `json:"modelID"`
	Headers    map[string]string `json:"headers,omitempty"`
}

type testProviderModelResponse struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latencyMs,omitempty"`
	Error     string `json:"error,omitempty"`
}

var defaultProviderBaseURLs = map[string]string{
	"opencode":    "https://opencode.ai/inference/openai/v1",
	"opencode-go": "https://opencode.ai/inference/go/openai/v1",
	"deepseek":    "https://api.deepseek.com/v1",
	"openai":      "https://api.openai.com/v1",
	"anthropic":   "https://api.anthropic.com/v1",
	"google":      "https://generativelanguage.googleapis.com/v1beta",
	"gemini":      "https://generativelanguage.googleapis.com/v1beta",
	"openrouter":  "https://openrouter.ai/api/v1",
	"siliconflow": "https://api.siliconflow.cn/v1",
	"xai":         "https://api.x.ai/v1",
	"groq":        "https://api.groq.com/openai/v1",
	"mistral":     "https://api.mistral.ai/v1",
	"moonshotai":  "https://api.moonshot.cn/v1",
	"zai":         "https://open.bigmodel.cn/api/paas/v4",
	"alibaba":     "https://dashscope.aliyuncs.com/compatible-mode/v1",
	"ollama":      "http://127.0.0.1:11434/v1",
}

// DefaultBaseURL returns the canonical base URL for a known provider, honoring
// OLLAMA_HOST when resolving local Ollama endpoints.
func DefaultBaseURL(providerID string) string {
	pid := strings.ToLower(strings.TrimSpace(providerID))
	if pid == "ollama" {
		if host := strings.TrimSpace(os.Getenv("OLLAMA_HOST")); host != "" {
			if !strings.HasPrefix(host, "http://") && !strings.HasPrefix(host, "https://") {
				host = "http://" + host
			}
			host = strings.TrimRight(host, "/")
			if !strings.HasSuffix(host, "/v1") {
				host += "/v1"
			}
			return host
		}
	}
	return defaultProviderBaseURLs[pid]
}

func (g *Service) handleTestProviderModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}

	var req testProviderModelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusOK, testProviderModelResponse{OK: false, Error: "Invalid request payload"})
		return
	}

	modelID := strings.TrimSpace(req.ModelID)
	if modelID == "" {
		writeJSON(w, http.StatusOK, testProviderModelResponse{OK: false, Error: "Model ID is required"})
		return
	}

	pid := strings.TrimSpace(req.ProviderID)
	baseURL := strings.TrimSpace(g.localizeBridgeURL(req.BaseURL))
	npm := strings.TrimSpace(req.NPM)
	headers := map[string]string{}
	for k, v := range req.Headers {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			headers[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	if pid != "" {
		liveURL, _, liveNPM, liveHeaders := g.resolveOpenCodeLiveModelConfig(pid, modelID)
		if baseURL == "" && liveURL != "" {
			baseURL = liveURL
		}
		if npm == "" && liveNPM != "" {
			npm = liveNPM
		}
		if g.isAuthorizedProviderBaseURL(pid, baseURL, liveURL) {
			for hk, hv := range liveHeaders {
				if _, exists := headers[hk]; !exists {
					headers[hk] = hv
				}
			}
		}
		cfgURL, cfgKey, cfgNPM, cfgHeaders := g.resolveEffectiveProviderConnection(pid, baseURL, npm)
		hasExplicitKey := strings.TrimSpace(req.APIKey) != "" && strings.TrimSpace(req.APIKey) != "********"
		if (baseURL == "" || (!hasExplicitKey && isDefaultOpenAIBaseURL(baseURL) && isCodexChatGPTBackendURL(cfgURL))) && cfgURL != "" {
			baseURL = cfgURL
		}
		if npm == "" && cfgNPM != "" {
			npm = cfgNPM
		}
		for hk, hv := range cfgHeaders {
			if _, exists := headers[hk]; !exists {
				headers[hk] = hv
			}
		}
		if !hasExplicitKey && isCodexChatGPTBackendURL(baseURL) && cfgKey != "" {
			req.APIKey = cfgKey
		}
	}
	if baseURL == "" && pid != "" {
		baseURL = DefaultBaseURL(pid)
	}
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		writeJSON(w, http.StatusOK, testProviderModelResponse{OK: false, Error: "Base URL must start with http:// or https://"})
		return
	}

	apiKey := strings.TrimSpace(req.APIKey)
	if apiKey == "********" {
		apiKey = ""
	}
	if strings.HasPrefix(apiKey, "{env:") && strings.HasSuffix(apiKey, "}") {
		envName := strings.TrimSpace(apiKey[5 : len(apiKey)-1])
		apiKey = os.Getenv(envName)
	}
	if apiKey == "" && pid != "" {
		apiKey = g.resolveStoredProviderKey(pid, baseURL)
	}
	apiKey, headers = sanitizeOutboundProviderAuth(apiKey, headers)

	var explicitCat, explicitMod string
	if mObj := g.lookupConfiguredModelObject(pid, modelID); mObj != nil {
		explicitCat, _ = mObj["category"].(string)
		explicitMod, _ = mObj["modality"].(string)
	}
	inferredCat := inferModelCategory(modelID, explicitCat, explicitMod)

	start := time.Now()
	var err error
	if inferredCat == "video" && unavailableVideoEndpoint(baseURL) {
		err = errors.New("video generation is unavailable on this endpoint; OpenAI retired its Videos API")
	} else if g.IsImageModel(pid, modelID) || inferredCat == "image" {
		err = g.probeImageModel(r.Context(), imageGenConn{
			ProviderID: pid,
			ModelID:    modelID,
			BaseURL:    baseURL,
			APIKey:     apiKey,
			NPM:        npm,
			Headers:    headers,
		})
	} else if g.IsVideoModel(pid, modelID) || g.IsSpeechModel(pid, modelID) ||
		inferredCat == "video" || inferredCat == "tts" || inferredCat == "asr" ||
		inferredCat == "music" || inferredCat == "sound" ||
		inferredCat == "image_translate" || inferredCat == "embedding" ||
		inferredCat == "rerank" || inferredCat == "moderation" {
		err = g.probeVideoModel(r.Context(), imageGenConn{
			ProviderID: pid,
			ModelID:    modelID,
			BaseURL:    baseURL,
			APIKey:     apiKey,
			NPM:        npm,
			Headers:    headers,
		})
	} else {
		_, err = g.completeWithReasoningFallback(r.Context(), llmCompletionRequest{
			ProviderID: pid,
			ModelID:    modelID,
			BaseURL:    baseURL,
			APIKey:     apiKey,
			NPM:        npm,
			Headers:    headers,
			Prompt:     "hi",
			MaxTokens:  1,
			Timeout:    15 * time.Second,
			Transport:  providerTransport,
			Stats:      g.stats,
			Breaker:    g.breaker,
		}, "none")
	}
	latency := time.Since(start).Milliseconds()
	if err != nil {
		errMsg := err.Error()
		if g.stats != nil && pid != "" {
			g.stats.recordProbeResult(pid, false, latency, errMsg, modelID)
		}
		writeJSON(w, http.StatusOK, testProviderModelResponse{
			OK:        false,
			LatencyMs: latency,
			Error:     errMsg,
		})
		return
	}

	if g.stats != nil && pid != "" {
		g.stats.recordProbeResult(pid, true, latency, "", modelID)
	}
	writeJSON(w, http.StatusOK, testProviderModelResponse{
		OK:        true,
		LatencyMs: latency,
	})
}

func isPolicyErrorCode(code string) bool {
	code = strings.TrimSpace(code)
	return code != "" && llm.ClassifyFault("", code, 0, time.Time{}).Kind == llm.FaultKindPolicy
}

func extractAPIErrorMessage(statusCode int, raw []byte) string {
	prefix := "HTTP " + strconv.Itoa(statusCode)
	var parsed struct {
		Code   any    `json:"code"`
		Type   string `json:"type"`
		Error  any    `json:"error"`
		Msg    string `json:"message"`
		Detail any    `json:"detail"`
	}
	policyCode := ""
	capturePolicyCode := func(rawCode any) {
		if policyCode != "" {
			return
		}
		if code, ok := rawCode.(string); ok && isPolicyErrorCode(code) {
			policyCode = strings.TrimSpace(code)
		}
	}
	// A gateway may put the rejection code outside an otherwise opaque message.
	format := func(message string) string {
		msg := strings.TrimSpace(message)
		if policyCode != "" && !strings.Contains(strings.ToLower(msg), strings.ToLower(policyCode)) {
			msg = policyCode + ": " + msg
		}
		return prefix + ": " + llm.NormalizePolicyMessage(msg)
	}
	if json.Unmarshal(raw, &parsed) == nil {
		capturePolicyCode(parsed.Code)
		capturePolicyCode(parsed.Type)
		switch v := parsed.Error.(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				return format(v)
			}
		case map[string]any:
			capturePolicyCode(v["code"])
			capturePolicyCode(v["type"])
			if m, ok := v["message"].(string); ok && strings.TrimSpace(m) != "" {
				return format(m)
			}
		}
		if strings.TrimSpace(parsed.Msg) != "" {
			return format(parsed.Msg)
		}
		if d, ok := parsed.Detail.(string); ok && strings.TrimSpace(d) != "" {
			return format(d)
		}
	}
	snippet := strings.TrimSpace(string(raw))
	if len(snippet) > 180 {
		snippet = snippet[:180]
	}
	if snippet != "" {
		return format(snippet)
	}
	return prefix
}

func buildMediaAPIError(statusCode int, raw []byte, apiKey string) error {
	baseMsg := redactSecretInText(extractAPIErrorMessage(statusCode, raw), apiKey)
	lower := strings.ToLower(baseMsg)
	isQuota := statusCode == http.StatusPaymentRequired ||
		strings.Contains(lower, "insufficient balance") ||
		strings.Contains(lower, "insufficient_balance") ||
		strings.Contains(lower, "insufficient credit") ||
		strings.Contains(lower, "payment required")
	if !isQuota {
		return errors.New(baseMsg)
	}
	code, balance, cost, currency, tier := parseUpstreamBillingDetails(raw)
	if code == "" {
		code = "insufficient_balance"
	}
	fullMsg := baseMsg
	var details []string
	if balance != nil {
		details = append(details, formatBillingAmount("balance", *balance, currency))
	}
	if cost != nil {
		details = append(details, formatBillingAmount("estimated cost", *cost, currency))
	}
	if tier != "" {
		details = append(details, "tier: "+tier)
	}
	if len(details) > 0 {
		fullMsg = fmt.Sprintf("%s (%s)", baseMsg, strings.Join(details, ", "))
	}
	return &llm.MediaQuotaError{
		StatusCode:    statusCode,
		Code:          code,
		Message:       fullMsg,
		Currency:      currency,
		Tier:          tier,
		Balance:       balance,
		EstimatedCost: cost,
	}
}

func formatBillingAmount(label string, val float64, currency string) string {
	num := strconv.FormatFloat(val, 'f', -1, 64)
	if currency != "" {
		return fmt.Sprintf("%s: %s %s", label, num, currency)
	}
	return fmt.Sprintf("%s: %s", label, num)
}

func parseUpstreamBillingDetails(raw []byte) (code string, balance, cost *float64, currency, tier string) {
	if len(raw) == 0 {
		return "", nil, nil, "", ""
	}
	var root map[string]any
	if json.Unmarshal(raw, &root) != nil || root == nil {
		return "", nil, nil, "", ""
	}
	scopes := []map[string]any{root}
	for _, k := range []string{"error", "data", "details", "billing", "quota"} {
		if m, ok := root[k].(map[string]any); ok && m != nil {
			scopes = append(scopes, m)
		}
	}
	findStr := func(keys ...string) string {
		for _, m := range scopes {
			for _, k := range keys {
				if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
		return ""
	}
	findFloat := func(keys ...string) *float64 {
		for _, m := range scopes {
			for _, k := range keys {
				if v, ok := m[k]; ok && v != nil {
					if f, ok := parseLooseFloat(v); ok {
						cp := f
						return &cp
					}
				}
			}
		}
		return nil
	}
	code = findStr("code", "error_code", "errorCode", "type")
	balance = findFloat("balance", "remaining_balance", "remainingBalance", "available_balance", "availableBalance", "remaining_credits", "remainingCredits", "credits", "remaining")
	cost = findFloat("required", "required_balance", "requiredBalance", "estimated_cost", "estimatedCost", "cost", "price", "needed", "minimum_balance", "minimumBalance")
	currency = findStr("currency", "unit")
	tier = findStr("tier", "required_tier", "requiredTier", "plan", "required_plan")
	return code, balance, cost, currency, tier
}

func parseLooseFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	default:
		return 0, false
	}
}
