package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/llm"
	"github.com/hoxiai/hoxi/internal/opencode/ocapi"
)

type Service struct {
	geminiCache          geminiContextCache
	openCode             *ocapi.Client
	rootDir              string
	proxy                http.Handler
	stats                *modelStatsStore
	breaker              *breakerStore
	assistMu             sync.RWMutex
	assist               map[string]http.HandlerFunc
	isBusyFn             func() bool
	reloadMu             sync.Mutex
	reloadPending        bool
	reloadLoopRunning    bool
	configPersistMu      sync.Mutex
	mediaRolesMu         sync.Mutex
	orchestratorMu       sync.Mutex
	relayMu              sync.Mutex
	relayPersistMu       sync.Mutex
	relayBaseURL         string
	relayKeysPath        string
	relayKeysLoaded      bool
	relayKeysModTime     time.Time
	relayKeysSize        int64
	relayKeys            []relayKeyRecord
	mcpOAuthMu           sync.Mutex
	mcpOAuthSessions     map[string]*mcpOAuthSession
	mcpOAuthPollInterval time.Duration
	openBrowserFunc      func(string)
	authMu               sync.RWMutex
	authSource           AuthSource
	officialMu           sync.Mutex
	officialBlocked      atomic.Bool
	streamStallTimeout   time.Duration
	// reasoningEffortCache remembers the downgraded reasoning attempt for
	// provider/model pairs whose endpoint rejected a stricter disable/effort mode.
	reasoningEffortCache sync.Map
	// noAnthropicMessages remembers custom OpenAI-compatible gateways that returned
	// 404/405/501 on /v1/messages so subsequent Claude calls go straight to /v1/chat/completions.
	noAnthropicMessages sync.Map
	// noOpenAIResponses remembers custom OpenAI-compatible gateways that rejected
	// /v1/responses so subsequent OpenAI/Codex calls go straight to /v1/chat/completions.
	noOpenAIResponses      sync.Map
	onProviderDisconnected func(string)
}

func NewService(openCodePort int, password, rootDir string, proxy http.Handler) *Service {
	s := &Service{
		openCode: ocapi.NewForPort(openCodePort, password),
		rootDir:  rootDir,
		proxy:    proxy,
		stats:    newModelStatsStore(rootDir),
		breaker:  newBreakerStore(rootDir),
	}
	s.officialBlocked.Store(true)
	return s
}

// SetOnProviderDegraded wires persistent internal LLM failure notifications
// (e.g. to the macOS status bar Attention badge).
func (s *Service) SetOnProviderDegraded(fn func(providerID string, degraded bool)) {
	if s.stats != nil {
		s.stats.setOnDegradedChange(fn)
	}
}

// SetBusyCheck wires a predicate that reports whether any session or runtime
// process is actively executing, so global OpenCode config reloads (`POST /global/dispose`)
// are deferred until active turns complete instead of killing in-flight tasks.
func (s *Service) SetBusyCheck(fn func() bool) {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	s.isBusyFn = fn
}

func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/hoxi/provider/fetch-models", s.handleFetchProviderModels)
	mux.HandleFunc("/api/hoxi/provider/test-model", s.handleTestProviderModel)
	mux.HandleFunc("/api/hoxi/provider/mcp-oauth/start", s.handleProviderMCPOAuthStart)
	mux.HandleFunc("/api/hoxi/provider/mcp-oauth/poll", s.handleProviderMCPOAuthPoll)
	mux.HandleFunc("/api/hoxi/provider/official/models", s.handleOfficialModels)
	mux.HandleFunc("/api/hoxi/provider/official/connect", s.handleOfficialConnect)
	for _, action := range assistActions {
		mux.HandleFunc("/api/hoxi/provider/"+action, s.serveAssist(action))
	}
	mux.HandleFunc("/api/hoxi/provider/auto-pools", s.handleAutoPoolsConfig)
	mux.HandleFunc("/api/hoxi/provider/orchestrator", s.handleOrchestratorConfig)
	mux.HandleFunc("/api/hoxi/provider/relay/keys", s.handleRelayAdmin)
	mux.HandleFunc("/api/hoxi/provider/models", s.handleModelCatalog)
	mux.HandleFunc("/api/hoxi/provider/catalog", s.handleProviderProxy)
	mux.HandleFunc("/api/hoxi/provider/auth-methods", s.handleProviderSubroutes)
	mux.HandleFunc("/api/hoxi/provider/oauth/", s.handleProviderSubroutes)
	mux.HandleFunc("/api/hoxi/provider/credentials", s.handleProviderAuth)
	mux.HandleFunc("/api/hoxi/provider/credentials/", s.handleProviderAuth)
	mux.HandleFunc("/api/hoxi/provider/disconnect", s.handleDisconnectProvider)
	mux.HandleFunc("/api/hoxi/provider/config", s.handleGlobalConfigProxy)
	mux.HandleFunc("/api/hoxi/provider/dispose", s.handleGlobalDispose)
	mux.HandleFunc("/api/hoxi/models-config", s.handleModelsConfig)
	mux.HandleFunc("/global/config", s.handleGlobalConfigProxy)
	mux.HandleFunc("/global/dispose", s.handleGlobalDispose)
	mux.HandleFunc("/provider", s.handleProviderProxy)
	mux.HandleFunc("/provider/", s.handleProviderSubroutes)
	mux.HandleFunc("/api/provider/", s.handleProviderSubroutes)
	mux.HandleFunc("/config/providers", s.handleConfigProvidersProxy)
	mux.HandleFunc("/api/config/providers", s.handleConfigProvidersProxy)
	mux.HandleFunc("/auth", s.handleProviderAuth)
	mux.HandleFunc("/auth/", s.handleProviderAuth)
	mux.HandleFunc("/api/auth/", s.handleProviderAuth)
	if s.stats != nil {
		s.stats.registerRoutes(mux)
	}
	if s.breaker != nil {
		s.breaker.registerRoutes(mux)
	}
}

func EnsureHoxiModelsConfig(rootDir string) string {
	return ensureHoxiModelsConfig(rootDir)
}

func UserHoxiModelsPath() string {
	return userHoxiModelsPath()
}

func (s *Service) WorkspaceHoxiModelsPath() string {
	return s.workspaceHoxiModelsPath()
}

func (s *Service) ResolveStoredProviderKey(providerID, requestedBaseURL string) string {
	return s.resolveStoredProviderKey(providerID, requestedBaseURL)
}

func (s *Service) LoadHoxiConfigDoc() map[string]interface{} {
	return s.loadHoxiConfigDoc()
}

func (s *Service) LoadHoxiProvidersMap() map[string]interface{} {
	return s.loadHoxiProvidersMap()
}

func (s *Service) PersistHoxiConfigDoc(doc map[string]interface{}) error {
	return s.persistMergedConfigDoc(doc)
}

func (s *Service) ReloadOpenCodeGlobalConfig() {
	s.reloadOpenCodeGlobalConfig()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

type fetchProviderModelsRequest struct {
	BaseURL    string            `json:"baseURL"`
	APIKey     string            `json:"apiKey,omitempty"`
	ProviderID string            `json:"providerID,omitempty"`
	NPM        string            `json:"npm,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
}

type fetchedModelItem struct {
	ID             string                        `json:"id"`
	Name           string                        `json:"name"`
	Modality       string                        `json:"modality,omitempty"`
	Category       string                        `json:"category,omitempty"`
	ContextLimit   int                           `json:"contextLimit,omitempty"`
	OutputLimit    int                           `json:"outputLimit,omitempty"`
	Efforts        []string                      `json:"efforts,omitempty"`
	DefaultEffort  string                        `json:"defaultEffort,omitempty"`
	Capabilities   []llm.ModelCapability         `json:"capabilities,omitempty"`
	ImageTranslate *llm.ImageTranslateCapability `json:"image_translate,omitempty"`
	Slots          []llm.ModelSlot               `json:"slots,omitempty"`
}

type fetchProviderModelsResponse struct {
	Models []fetchedModelItem `json:"models,omitempty"`
	Error  string             `json:"error,omitempty"`
	Auth   bool               `json:"auth,omitempty"`
}

func (g *Service) handleFetchProviderModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}

	var req fetchProviderModelsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusOK, fetchProviderModelsResponse{Error: "Invalid request payload"})
		return
	}

	baseURL := strings.TrimSpace(g.localizeBridgeURL(req.BaseURL))
	pid := strings.TrimSpace(req.ProviderID)
	npm := strings.TrimSpace(req.NPM)
	headers := map[string]string{}
	for k, v := range req.Headers {
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k != "" && v != "" {
			headers[k] = v
		}
	}
	rawKey := strings.TrimSpace(req.APIKey)
	hasExplicitKey := rawKey != "" && rawKey != "********"
	if pid != "" {
		cfgURL, cfgKey, cfgNPM, cfgHeaders := g.resolveEffectiveProviderConnection(pid, baseURL, npm)
		if (baseURL == "" || (!hasExplicitKey && isDefaultOpenAIBaseURL(baseURL) && isCodexChatGPTBackendURL(cfgURL))) && cfgURL != "" {
			baseURL = cfgURL
		}
		if npm == "" && cfgNPM != "" {
			npm = cfgNPM
		}
		codexBackendMatch := isCodexChatGPTBackendURL(baseURL) && isCodexChatGPTBackendURL(cfgURL)
		allowCfgHeaders := (!hasExplicitKey && codexBackendMatch) ||
			(!isCodexChatGPTBackendURL(cfgURL) && g.isAuthorizedProviderBaseURL(pid, baseURL, cfgURL))
		if allowCfgHeaders {
			for hk, hv := range cfgHeaders {
				exists := false
				for existing := range headers {
					if strings.EqualFold(existing, hk) {
						exists = true
						break
					}
				}
				if !exists {
					headers[hk] = hv
				}
			}
		}
		if !hasExplicitKey && codexBackendMatch && cfgKey != "" {
			req.APIKey = cfgKey
		}
	}
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		writeJSON(w, http.StatusOK, fetchProviderModelsResponse{Error: "Base URL must start with http:// or https://"})
		return
	}

	proto := effectiveProviderProtocol(pid, npm, baseURL)
	isAnthropic := proto == "anthropic"
	isGoogle := proto == "google"

	apiKey := strings.TrimSpace(req.APIKey)
	if apiKey == "********" {
		apiKey = ""
	}
	// Resolve {env:VAR_NAME} syntax if used
	if strings.HasPrefix(apiKey, "{env:") && strings.HasSuffix(apiKey, "}") {
		envName := strings.TrimSpace(apiKey[5 : len(apiKey)-1])
		apiKey = os.Getenv(envName)
	}
	// If editing an existing provider with untouched key, look up stored key
	if apiKey == "" && pid != "" {
		apiKey = g.resolveStoredProviderKey(pid, baseURL)
	}
	apiKey, headers = sanitizeOutboundProviderAuth(apiKey, headers)

	trimmedBase := strings.TrimRight(baseURL, "/")
	isCodexBackend := isCodexChatGPTBackendURL(trimmedBase)
	var modelsURL string
	if isCodexBackend {
		modelsURL = buildCodexModelsEndpointURL(trimmedBase, headers["version"])
	} else if isGoogle {
		modelsURL = googleModelsBaseURL(trimmedBase)
	} else if isAnthropic && !strings.HasSuffix(trimmedBase, "/v1") && !strings.HasSuffix(trimmedBase, "/models") {
		modelsURL = trimmedBase + "/v1/models"
	} else if strings.HasSuffix(trimmedBase, "/models") {
		modelsURL = trimmedBase
	} else {
		modelsURL = trimmedBase + "/models"
	}

	doFetch := func(reqURL string, includeBearerWithQueryKey bool) (*http.Response, []byte, error) {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()

		outReq, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
		if err != nil {
			return nil, nil, err
		}
		outReq.Header.Set("Accept", "application/json")
		outReq.Header.Set("Content-Type", "application/json")
		hasCustomAuth := false
		for k, v := range headers {
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			if k != "" && v != "" {
				if strings.EqualFold(k, "Authorization") || strings.EqualFold(k, "x-goog-api-key") || strings.EqualFold(k, "x-api-key") {
					hasCustomAuth = true
				}
				outReq.Header.Set(k, v)
			}
		}
		if apiKey != "" && !hasCustomAuth {
			if isAnthropic {
				outReq.Header.Set("x-api-key", apiKey)
				outReq.Header.Set("anthropic-version", "2023-06-01")
			} else if isGoogle {
				outReq.Header.Set("x-goog-api-key", apiKey)
				if includeBearerWithQueryKey {
					outReq.Header.Set("Authorization", "Bearer "+apiKey)
				}
			} else {
				outReq.Header.Set("Authorization", "Bearer "+apiKey)
			}
		}
		client := &http.Client{
			Timeout:   15 * time.Second,
			Transport: providerTransport,
		}
		if isLoopbackURL(reqURL) {
			client.Transport = localTransport
		}
		resp, err := client.Do(outReq)
		if err != nil {
			return nil, nil, err
		}
		defer resp.Body.Close()
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		return resp, bodyBytes, nil
	}

	resp, bodyBytes, err := doFetch(modelsURL, false)
	if err != nil {
		writeJSON(w, http.StatusOK, fetchProviderModelsResponse{Error: redactSecretInText(err.Error(), apiKey)})
		return
	}
	if !isGoogle && !isAnthropic && !isCodexBackend && resp.StatusCode == http.StatusNotFound &&
		!strings.HasSuffix(strings.ToLower(trimmedBase), "/v1") &&
		!strings.HasSuffix(strings.ToLower(trimmedBase), "/models") {
		if retryResp, retryBytes, retryErr := doFetch(trimmedBase+"/v1/models", false); retryErr == nil && retryResp != nil && retryResp.StatusCode >= 200 && retryResp.StatusCode < 300 {
			resp, bodyBytes = retryResp, retryBytes
		}
	}
	if isGoogle && apiKey != "" && !isOfficialGoogleHost(modelsURL) &&
		(resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
		if retryResp, retryBytes, retryErr := doFetch(appendGoogleQueryKey(modelsURL, apiKey), shouldSendBearerOnGoogleRetry(apiKey)); retryErr == nil && retryResp != nil {
			resp, bodyBytes = retryResp, retryBytes
		}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := redactSecretInText(extractAPIErrorMessage(resp.StatusCode, bodyBytes), apiKey)
		isAuth := resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden
		writeJSON(w, http.StatusOK, fetchProviderModelsResponse{
			Error: msg,
			Auth:  isAuth,
		})
		return
	}

	var models []fetchedModelItem
	if isCodexBackend {
		models = parseCodexFetchedModels(bodyBytes)
	}
	if len(models) == 0 {
		models = parseOpenAIModelsPayload(bodyBytes)
	}
	writeJSON(w, http.StatusOK, fetchProviderModelsResponse{Models: models})
}

func extractStringSliceFromRaw(raw json.RawMessage) ([]string, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed[0] != '[' {
		return nil, false
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, false
	}
	return out, true
}

func extractImageTranslateOutputModesFromRaw(rawItem map[string]json.RawMessage) []string {
	tryObj := func(raw json.RawMessage) []string {
		if len(raw) == 0 {
			return nil
		}
		var obj struct {
			OutputModes      []string `json:"output_modes"`
			CamelOutputModes []string `json:"outputModes"`
		}
		if json.Unmarshal(raw, &obj) == nil {
			if len(obj.OutputModes) > 0 {
				return obj.OutputModes
			}
			if len(obj.CamelOutputModes) > 0 {
				return obj.CamelOutputModes
			}
		}
		return nil
	}
	for _, key := range []string{"image_translate", "imageTranslate"} {
		if modes := tryObj(rawItem[key]); len(modes) > 0 {
			return modes
		}
	}
	for _, key := range []string{"image_translate_output_modes", "imageTranslateOutputModes", "output_modes", "outputModes"} {
		if modes, ok := extractStringSliceFromRaw(rawItem[key]); ok && len(modes) > 0 {
			return modes
		}
	}
	for _, containerKey := range []string{"capability_details", "capabilityDetails", "metadata"} {
		if rawCont, ok := rawItem[containerKey]; ok && len(rawCont) > 0 {
			var nested map[string]json.RawMessage
			if json.Unmarshal(rawCont, &nested) == nil {
				if modes := tryObj(nested["image_translate"]); len(modes) > 0 {
					return modes
				}
				if modes := tryObj(nested["imageTranslate"]); len(modes) > 0 {
					return modes
				}
			}
		}
	}
	return nil
}

func parseOpenAIModelsPayload(raw []byte) []fetchedModelItem {
	var wrapper struct {
		Data   []json.RawMessage `json:"data"`
		Models []json.RawMessage `json:"models"`
	}

	var list []json.RawMessage
	if err := json.Unmarshal(raw, &wrapper); err == nil {
		if len(wrapper.Data) > 0 {
			list = wrapper.Data
		} else if len(wrapper.Models) > 0 {
			list = wrapper.Models
		}
	}
	if len(list) == 0 {
		_ = json.Unmarshal(raw, &list)
	}

	seen := make(map[string]struct{}, len(list))
	result := make([]fetchedModelItem, 0, len(list))
	for _, rawElem := range list {
		var item struct {
			ID           string          `json:"id"`
			Name         string          `json:"name"`
			DisplayName  string          `json:"displayName"`
			Modality     string          `json:"modality"`
			Category     string          `json:"category"`
			Capabilities json.RawMessage `json:"capabilities"`
		}
		if err := json.Unmarshal(rawElem, &item); err != nil {
			continue
		}
		id := strings.TrimSpace(item.ID)
		name := strings.TrimSpace(item.Name)
		if id == "" && name != "" {
			// Google Gemini /v1beta/models uses "name": "models/gemini-..." and "displayName": "Gemini ...".
			id = strings.TrimPrefix(name, "models/")
			name = strings.TrimSpace(item.DisplayName)
		} else {
			id = strings.TrimPrefix(id, "models/")
			if name == "" || name == "models/"+id {
				name = strings.TrimSpace(item.DisplayName)
			}
		}
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		if name == "" {
			name = id
		}

		var rawMap map[string]json.RawMessage
		_ = json.Unmarshal(rawElem, &rawMap)
		explicitCaps, hasExplicitCaps := extractStringSliceFromRaw(item.Capabilities)
		explicitModes := extractImageTranslateOutputModesFromRaw(rawMap)
		normalized := llm.NormalizeModelCapabilities(llm.ModelCapabilityInput{
			ModelID:                           id,
			Modality:                          item.Modality,
			Category:                          item.Category,
			HasExplicitCapabilities:           hasExplicitCaps,
			ExplicitCapabilities:              explicitCaps,
			ExplicitImageTranslateOutputModes: explicitModes,
		})
		cat := inferModelCategory(id, item.Category, item.Modality)
		result = append(result, fetchedModelItem{
			ID:             id,
			Name:           name,
			Modality:       strings.TrimSpace(item.Modality),
			Category:       cat,
			Capabilities:   normalized.Capabilities,
			ImageTranslate: normalized.ImageTranslate,
			Slots:          llm.SlotsForCapabilities(normalized),
		})
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].ID < result[j].ID
	})
	return result
}

func sameProviderBaseURL(a, b string) bool {
	na := strings.TrimRight(strings.TrimSpace(a), "/")
	nb := strings.TrimRight(strings.TrimSpace(b), "/")
	return na != "" && nb != "" && strings.EqualFold(na, nb)
}

func (g *Service) isAuthorizedProviderBaseURL(providerID, requestedBaseURL string, extraAllowed ...string) bool {
	reqURL := strings.TrimSpace(g.localizeBridgeURL(requestedBaseURL))
	if reqURL == "" {
		return true
	}
	hasConfiguredURL := false
	if defURL := strings.TrimSpace(defaultProviderBaseURLs[providerID]); defURL != "" {
		hasConfiguredURL = true
		if sameProviderBaseURL(reqURL, defURL) {
			return true
		}
	}
	for _, extra := range extraAllowed {
		if strings.TrimSpace(extra) != "" {
			hasConfiguredURL = true
			if sameProviderBaseURL(reqURL, g.localizeBridgeURL(extra)) {
				return true
			}
		}
	}
	for _, src := range []map[string]any{g.loadHoxiProvidersMap(), g.loadOpenCodeImportedProviderMap()} {
		if rawCfg, ok := src[providerID].(map[string]any); ok {
			if opts, ok := rawCfg["options"].(map[string]any); ok {
				if u, ok := opts["baseURL"].(string); ok && strings.TrimSpace(u) != "" {
					hasConfiguredURL = true
					if sameProviderBaseURL(reqURL, g.localizeBridgeURL(u)) {
						return true
					}
				}
			}
		}
	}
	return !hasConfiguredURL && isLoopbackURL(reqURL)
}

func (g *Service) resolveProviderConnection(providerID, hintBaseURL, hintNPM string) (baseURL, apiKey, npm string, headers map[string]string) {
	if providerID == officialProviderID && g.officialBlocked.Load() {
		return "", "", "", nil
	}
	baseURL = strings.TrimSpace(g.localizeBridgeURL(hintBaseURL))
	npm = strings.TrimSpace(hintNPM)
	headers = map[string]string{}

	merged := g.loadOpenCodeImportedProviderMap()
	for k, v := range g.loadHoxiProvidersMap() {
		merged[k] = v
	}
	var configuredBaseURL string
	if rawCfg, ok := merged[providerID].(map[string]any); ok {
		if npm == "" {
			if s, ok := rawCfg["npm"].(string); ok {
				npm = strings.TrimSpace(s)
			}
		}
		if opts, ok := rawCfg["options"].(map[string]any); ok {
			if u, ok := opts["baseURL"].(string); ok {
				configuredBaseURL = strings.TrimSpace(g.localizeBridgeURL(u))
			}
			if baseURL == "" {
				baseURL = configuredBaseURL
			}
			if k, ok := opts["apiKey"].(string); ok && k != "" && k != "********" && !agentcli.IsBlockedConsumerOAuthToken(k) {
				if g.isAuthorizedProviderBaseURL(providerID, baseURL, configuredBaseURL) {
					apiKey = strings.TrimSpace(k)
				}
			}
			if hMap, ok := opts["headers"].(map[string]any); ok {
				for hk, hv := range hMap {
					if vs, ok := hv.(string); ok && !isBlockedConsumerOAuthHeaderValue(hk, vs) {
						headers[hk] = vs
					}
				}
			}
		}
	}

	liveURL, liveKey, liveNPM, liveHeaders := g.resolveOpenCodeLiveModelConfig(providerID, "")
	if baseURL == "" && liveURL != "" {
		baseURL = liveURL
	}
	if baseURL == "" {
		baseURL = defaultProviderBaseURLs[providerID]
	}
	if npm == "" && liveNPM != "" {
		npm = liveNPM
	}
	if npm == "" {
		switch effectiveProviderProtocol(providerID, "", baseURL) {
		case "google":
			npm = "@ai-sdk/google"
		case "anthropic":
			npm = "@ai-sdk/anthropic"
		}
	}
	if g.isAuthorizedProviderBaseURL(providerID, baseURL, configuredBaseURL, liveURL) {
		for hk, hv := range liveHeaders {
			if isBlockedConsumerOAuthHeaderValue(hk, hv) {
				continue
			}
			if _, exists := headers[hk]; !exists {
				headers[hk] = hv
			}
		}
		if apiKey == "" && liveKey != "" && !agentcli.IsBlockedConsumerOAuthToken(liveKey) {
			apiKey = liveKey
		}
	}
	if apiKey == "" {
		apiKey = g.resolveStoredProviderKey(providerID, baseURL)
	}
	if apiKey != "" {
		apiKey = g.selectRotatedProviderKey(providerID, apiKey)
	}
	apiKey, headers = sanitizeOutboundProviderAuth(apiKey, headers)
	return baseURL, apiKey, npm, headers
}

func (g *Service) resolveOpenCodeLiveModelConfig(providerID, modelID string) (baseURL, apiKey, npm string, headers map[string]string) {
	if !g.openCode.Available() || strings.TrimSpace(providerID) == "" {
		return "", "", "", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var payload struct {
		All []struct {
			ID      string         `json:"id"`
			Key     string         `json:"key"`
			Options map[string]any `json:"options"`
			Models  map[string]struct {
				API struct {
					URL string `json:"url"`
					NPM string `json:"npm"`
				} `json:"api"`
				Headers map[string]any `json:"headers"`
			} `json:"models"`
		} `json:"all"`
	}
	if g.openCode.JSON(ctx, http.MethodGet, "/provider", nil, nil, &payload) != nil {
		return "", "", "", nil
	}
	headers = map[string]string{}
	for _, p := range payload.All {
		if p.ID != providerID {
			continue
		}
		if optURL, ok := p.Options["baseURL"].(string); ok {
			baseURL = strings.TrimSpace(optURL)
		}
		if p.Key != "" {
			apiKey = strings.TrimSpace(p.Key)
		} else if optKey, ok := p.Options["apiKey"].(string); ok && optKey != "" {
			apiKey = strings.TrimSpace(optKey)
		}
		if hMap, ok := p.Options["headers"].(map[string]any); ok {
			for hk, hv := range hMap {
				if vs, ok := hv.(string); ok && strings.TrimSpace(hk) != "" && strings.TrimSpace(vs) != "" {
					headers[strings.TrimSpace(hk)] = strings.TrimSpace(vs)
				}
			}
		}
		if modelID != "" {
			if m, ok := p.Models[modelID]; ok {
				if strings.TrimSpace(m.API.URL) != "" {
					baseURL = strings.TrimSpace(m.API.URL)
				}
				if strings.TrimSpace(m.API.NPM) != "" {
					npm = strings.TrimSpace(m.API.NPM)
				}
				for hk, hv := range m.Headers {
					if vs, ok := hv.(string); ok && strings.TrimSpace(hk) != "" && strings.TrimSpace(vs) != "" {
						headers[strings.TrimSpace(hk)] = strings.TrimSpace(vs)
					}
				}
			}
		}
		break
	}
	return baseURL, apiKey, npm, headers
}

func (g *Service) resolveStoredProviderKey(providerID, requestedBaseURL string) string {
	if providerID == officialProviderID && g.officialBlocked.Load() {
		return ""
	}
	openCodeBaseURL, openCodeKey, _, _ := g.resolveOpenCodeLiveModelConfig(providerID, "")

	if !g.isAuthorizedProviderBaseURL(providerID, requestedBaseURL, openCodeBaseURL) {
		return ""
	}
	if openCodeKey != "" && !agentcli.IsBlockedConsumerOAuthToken(openCodeKey) {
		return openCodeKey
	}

	// 2. Check .hoxi/models.json configured options
	if hProv, ok := g.loadHoxiProvidersMap()[providerID].(map[string]interface{}); ok {
		if opts, ok := hProv["options"].(map[string]interface{}); ok {
			if optKey, ok := opts["apiKey"].(string); ok && strings.TrimSpace(optKey) != "" && !agentcli.IsBlockedConsumerOAuthToken(optKey) {
				return strings.TrimSpace(optKey)
			}
		}
	}

	// 3. Fallback to Hoxi engine auth.json or legacy OpenCode auth.json with automatic OAuth refresh & revocation checks.
	if key, _, err := g.resolveAuthFileCredential(context.Background(), providerID); err == nil && strings.TrimSpace(key) != "" && !agentcli.IsBlockedConsumerOAuthToken(key) {
		return strings.TrimSpace(key)
	}
	return ""
}
