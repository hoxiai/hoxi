package provider

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

type reasoningAttempt struct {
	effort string
	style  reasoningDisableStyle
}

var _ llm.Client = (*Service)(nil)

// Resolve implements llm.Client: empty or "auto" IDs pick the backend auto
// candidate, and the provider connection decides whether an HTTP endpoint exists.
func (s *Service) Resolve(providerID, modelID, baseURL, npm string) llm.Target {
	pid, mid := s.resolveBackendAutoCandidate(strings.TrimSpace(providerID), strings.TrimSpace(modelID))
	target := llm.Target{ProviderID: pid, ModelID: mid, BaseURL: baseURL, NPM: npm}
	if pid != "" {
		resolvedBase, _, _, _ := s.resolveEffectiveProviderConnection(pid, baseURL, npm)
		target.HasEndpoint = isHTTPEndpoint(resolvedBase)
	}
	return target
}

// Complete implements llm.Client on top of callSimpleLLM, so retries,
// diagnostics and per-provider usage stats apply to every internal call.
func (s *Service) Complete(ctx context.Context, target llm.Target, req llm.Request) (string, error) {
	if !target.HasModel() {
		return "", llm.ErrUnavailable
	}
	baseURL, apiKey, npm, headers := s.resolveEffectiveProviderConnection(target.ProviderID, target.BaseURL, target.NPM)
	if !isHTTPEndpoint(baseURL) {
		return "", llm.ErrUnavailable
	}
	call := llmCompletionRequest{
		ProviderID:  target.ProviderID,
		ModelID:     target.ModelID,
		BaseURL:     baseURL,
		APIKey:      apiKey,
		NPM:         npm,
		Headers:     headers,
		Prompt:      req.Prompt,
		Images:      req.Images,
		MaxTokens:   req.MaxTokens,
		Temperature: req.Temperature,
		Timeout:     req.Timeout,
		Transport:   titleTransport,
		Stats:       s.stats,
		Breaker:     s.breaker,
	}
	return s.completeWithReasoningFallback(ctx, call, req.ReasoningEffort)
}

func (s *Service) completeWithReasoningFallback(ctx context.Context, call llmCompletionRequest, rawEffort string) (string, error) {
	effort := strings.ToLower(strings.TrimSpace(rawEffort))
	if effort == "" {
		return callSimpleLLM(ctx, call)
	}
	memoKey := call.ProviderID + "\x00" + call.ModelID + "\x00" + call.BaseURL + "\x00" + call.NPM + "\x00" + effort
	started := time.Now()
	var triedCached *reasoningAttempt
	if cached, ok := s.reasoningEffortCache.Load(memoKey); ok {
		if att, ok := cached.(reasoningAttempt); ok {
			attemptCall := call
			attemptCall.ReasoningEffort = att.effort
			attemptCall.ReasoningDisableStyle = att.style
			text, err := callSimpleLLM(ctx, attemptCall)
			if err == nil || att == (reasoningAttempt{}) || !isBadRequestError(err) {
				return text, err
			}
			// A previously cached non-plain attempt was rejected (e.g. upstream
			// schema change); evict it and fall through to re-probe candidates.
			s.reasoningEffortCache.Delete(memoKey)
			copied := att
			triedCached = &copied
		}
	}
	proto := effectiveProviderProtocol(call.ProviderID, call.NPM, call.BaseURL)
	isResponses := proto == "openai" && isOpenAIResponsesProtocol(call.NPM, call.BaseURL, call.ModelID)
	candidates := reasoningCandidates(proto, isResponses, call.BaseURL, call.ModelID, effort)

	// Endpoints that reject a stricter thinking-disable or reasoning_effort mode
	// answer 400/422 (bad requests are not billed and ignored by the breaker).
	// Step down through candidates (vendor -> "none" -> "low" -> plain) and
	// cache only an attempt that actually succeeded.
	attempted := 0
	for i := 0; i < len(candidates); i++ {
		cand := candidates[i]
		if triedCached != nil && cand == *triedCached {
			continue
		}
		attemptCall := call
		attemptCall.ReasoningEffort = cand.effort
		attemptCall.ReasoningDisableStyle = cand.style
		if (attempted > 0 || triedCached != nil) && attemptCall.Timeout > 0 {
			attemptCall.Timeout -= time.Since(started)
			if attemptCall.Timeout <= 0 {
				return "", context.DeadlineExceeded
			}
		}
		attempted++
		text, err := callSimpleLLM(ctx, attemptCall)
		if err == nil {
			if i > 0 {
				s.reasoningEffortCache.Store(memoKey, cand)
			}
			return text, nil
		}
		if !isBadRequestError(err) {
			return text, err
		}
		if i == len(candidates)-1 {
			return text, err
		}
		if isReasoningEffortRejection(err) {
			// When the endpoint rejects the parameter itself (not the value "none"),
			// skip directly past "low" to the plain request.
			if cand.style == reasoningDisableStandard && cand.effort == "none" &&
				isReasoningParamEntirelyUnsupported(err) &&
				i+1 < len(candidates) && candidates[i+1].effort == "low" {
				i++
			}
		}
	}
	return callSimpleLLM(ctx, call)
}

func openAICompatDisableStyle(baseURL, modelID string) reasoningDisableStyle {
	if isOfficialOpenAIHost(baseURL) {
		return reasoningDisableStandard
	}
	host := ""
	if u, err := url.Parse(strings.TrimSpace(baseURL)); err == nil {
		host = strings.ToLower(u.Hostname())
	}
	// Host-specific conventions take precedence because relays like SiliconFlow
	// serve DeepSeek/GLM models behind enable_thinking rather than thinking.type.
	switch {
	case strings.Contains(host, "dashscope.aliyuncs.com"),
		strings.Contains(host, "siliconflow.cn"),
		strings.Contains(host, "siliconflow.com"):
		return reasoningDisableEnableThinking
	case strings.Contains(host, "deepseek.com"),
		strings.Contains(host, "bigmodel.cn"),
		strings.Contains(host, "volces.com"),
		strings.Contains(host, "volcengineapi.com"):
		return reasoningDisableThinkingObj
	}
	canon := canonicalModelID(modelID)
	switch {
	case hasModelFamilyToken(canon, "qwen", "qwq"):
		return reasoningDisableEnableThinking
	case hasModelFamilyToken(canon, "deepseek", "glm", "doubao", "seed", "kimi", "minimax"):
		return reasoningDisableThinkingObj
	}
	return reasoningDisableStandard
}

// hasModelFamilyToken matches exact dash-delimited tokens ("qwen", "glm") as
// well as version-suffixed family tokens ("qwen3", "glm4").
func hasModelFamilyToken(key string, families ...string) bool {
	for _, part := range strings.Split(key, "-") {
		for _, fam := range families {
			if part == fam {
				return true
			}
			if strings.HasPrefix(part, fam) && len(part) > len(fam) {
				next := part[len(fam)]
				if next >= '0' && next <= '9' {
					return true
				}
			}
		}
	}
	return false
}

func isGrokModelID(modelID string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(modelID)), "grok")
}

// isNonOpenAIModelFamily reports whether modelID clearly belongs to a
// non-OpenAI (or open-weight OSS) model family that third-party multi-model
// gateways serve over /v1/chat/completions (or /v1/messages for Claude) rather
// than OpenAI's /v1/responses protocol.
func isNonOpenAIModelFamily(modelID string) bool {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	if lower == "" {
		return false
	}
	if slash := strings.IndexByte(lower, '/'); slash > 0 {
		switch lower[:slash] {
		case "anthropic", "google", "x-ai", "xai", "deepseek", "qwen",
			"meta-llama", "mistralai", "z-ai", "zhipu", "moonshotai",
			"minimax", "cohere", "amazon", "nvidia", "bytedance", "perplexity":
			return true
		}
	}
	for _, sub := range []string{
		"claude", "gemini", "grok", "deepseek", "minimax",
		"mistral", "mixtral", "codestral", "devstral", "pixtral", "ministral", "magistral",
		"gpt-oss", "oss-", "nano-banana", "moonshot", "doubao",
		"hunyuan", "baichuan", "internlm", "nemotron", "perplexity", "cohere",
	} {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	canon := canonicalModelID(lower)
	if hasModelFamilyToken(canon,
		"qwen", "qwq", "qvq",
		"glm", "chatglm", "codegeex",
		"kimi", "abab", "llama", "gemma",
		"phi", "ernie", "yi", "sonar", "nova", "jamba", "seed", "stepfun",
	) {
		return true
	}
	return hasSegmentRun(canon, "command", "r") || hasSegmentRun(canon, "command", "a")
}

func reasoningCandidates(proto string, isResponses bool, baseURL, modelID, effort string) []reasoningAttempt {
	switch proto {
	case "anthropic":
		if effort == "none" {
			return []reasoningAttempt{{effort: "none"}, {}}
		}
		return []reasoningAttempt{{}}
	case "google":
		if isNonThinkingGeminiChatModel(modelID) {
			return []reasoningAttempt{{}}
		}
		if effort == "none" {
			return []reasoningAttempt{{effort: "none"}, {effort: "low"}, {}}
		}
		return []reasoningAttempt{{effort: effort}, {}}
	default:
		if isResponses {
			if effort == "none" {
				return []reasoningAttempt{{effort: "none"}, {effort: "low"}, {}}
			}
			return []reasoningAttempt{{effort: effort}, {}}
		}
		if effort == "none" {
			if style := openAICompatDisableStyle(baseURL, modelID); style != reasoningDisableStandard {
				return []reasoningAttempt{
					{effort: "none", style: style},
					{effort: "none"},
					{effort: "low"},
					{},
				}
			}
			return []reasoningAttempt{{effort: "none"}, {effort: "low"}, {}}
		}
		return []reasoningAttempt{{effort: effort}, {}}
	}
}

func isBadRequestError(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.HasPrefix(msg, "http 400") || strings.HasPrefix(msg, "http 422")
}

// isReasoningEffortRejection reports whether an endpoint refused the request
// because of a reasoning/thinking control parameter. Because callSimpleLLM sends
// only standard completion fields plus the reasoning control, generic schema
// errors ("extra inputs are not permitted", "unknown field", etc.) on HTTP
// 400/422 also indicate the reasoning parameter was rejected.
func isReasoningEffortRejection(err error) bool {
	msg := strings.ToLower(err.Error())
	if !strings.HasPrefix(msg, "http 400") && !strings.HasPrefix(msg, "http 422") {
		return false
	}
	return strings.Contains(msg, "reasoning_effort") || strings.Contains(msg, "reasoning effort") ||
		strings.Contains(msg, "reasoningeffort") ||
		strings.Contains(msg, "enable_thinking") ||
		strings.Contains(msg, "thinkingconfig") || strings.Contains(msg, "thinking_config") ||
		strings.Contains(msg, "thinkingbudget") || strings.Contains(msg, "thinking_budget") ||
		strings.Contains(msg, "thinkinglevel") || strings.Contains(msg, "thinking_level") ||
		strings.Contains(msg, "extra inputs are not permitted") ||
		strings.Contains(msg, "additional properties") ||
		strings.Contains(msg, "unrecognized request argument") ||
		strings.Contains(msg, "unsupported parameter") ||
		strings.Contains(msg, "unknown field") ||
		strings.Contains(msg, "unknown parameter")
}

func isReasoningParamEntirelyUnsupported(err error) bool {
	msg := strings.ToLower(err.Error())
	// If the error mentions a rejected value/budget/level, try "low" before giving up.
	for _, valueHint := range []string{"none", "minimal", "budget", "level", "unsupported value", "invalid value", "enum", "must be", "minimum"} {
		if strings.Contains(msg, valueHint) {
			return false
		}
	}
	return strings.Contains(msg, "unsupported parameter") ||
		strings.Contains(msg, "unrecognized request argument") ||
		strings.Contains(msg, "unknown field") ||
		strings.Contains(msg, "unknown parameter") ||
		strings.Contains(msg, "extra inputs are not permitted") ||
		strings.Contains(msg, "additional properties")
}

func isHTTPEndpoint(baseURL string) bool {
	return strings.HasPrefix(baseURL, "http://") || strings.HasPrefix(baseURL, "https://")
}

// Assist actions keep their historical /api/hoxi/provider/<action> routes,
// while the handlers live in the domain packages that own each feature and are
// injected by the gateway through SetAssistHandler.
const (
	AssistSummarizeTitle        = "summarize-title"
	AssistGenerateCommitMessage = "generate-commit-message"
	AssistEnhancePrompt         = "enhance-prompt"
)

var assistActions = []string{AssistSummarizeTitle, AssistGenerateCommitMessage, AssistEnhancePrompt}

// SetAssistHandler mounts h behind /api/hoxi/provider/<action>.
func (s *Service) SetAssistHandler(action string, h http.HandlerFunc) {
	s.assistMu.Lock()
	defer s.assistMu.Unlock()
	if s.assist == nil {
		s.assist = make(map[string]http.HandlerFunc)
	}
	s.assist[action] = h
}

func (s *Service) serveAssist(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.assistMu.RLock()
		h := s.assist[action]
		s.assistMu.RUnlock()
		if h == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "assist handler is not configured")
			return
		}
		h(w, r)
	}
}
