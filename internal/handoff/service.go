package handoff

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hoxiai/hoxi/internal/opencode/ocapi"
)

const handoffPreviewCacheTTL = 10 * time.Second

type cachedHandoffPreview struct {
	detail    *ExternalSessionDetail
	expiresAt time.Time
}

type handoffScanResult struct {
	sessions map[ExternalToolID][]ExternalSessionSummary
	stats    map[ExternalToolID]ExternalSourceStats
}

type handoffScanCall struct {
	wg  sync.WaitGroup
	res handoffScanResult
}

type cliStatusCall struct {
	done  chan struct{}
	tools []LocalCLIStatusItem
}

type Service struct {
	openCode          *ocapi.Client
	rootDir           string
	providers         ProviderConfig
	cacheMu           sync.RWMutex
	inFlightScan      map[string]*handoffScanCall
	inFlightCLIStatus *cliStatusCall
	inFlightQuota     map[ExternalToolID]*cliQuotaCall
	previewCache      map[string]cachedHandoffPreview

	credSyncMu           sync.Mutex
	credSyncStarted      bool
	credSyncCancel       context.CancelFunc
	credSyncStop         chan struct{}
	credSyncDone         chan struct{}
	codexAuthFileApplied string
	codexAuthApplied     string

	nativeMatMu        sync.RWMutex
	nativeMaterializer NativeSessionMaterializer
}

// SetNativeMaterializer injects Hoxi's native session store writer so external
// CLI handoffs import directly into Hoxi without requiring `opencode serve` or opencode.db.
func (g *Service) SetNativeMaterializer(fn NativeSessionMaterializer) {
	if g == nil {
		return
	}
	g.nativeMatMu.Lock()
	g.nativeMaterializer = fn
	g.nativeMatMu.Unlock()
}

func (g *Service) getNativeMaterializer() NativeSessionMaterializer {
	if g == nil {
		return nil
	}
	g.nativeMatMu.RLock()
	fn := g.nativeMaterializer
	g.nativeMatMu.RUnlock()
	return fn
}

func (g *Service) effectiveTargetRuntime() string {
	if g == nil || g.getNativeMaterializer() != nil || g.openCode == nil || !g.openCode.Available() {
		return "native"
	}
	return "opencode"
}

// ProviderConfig is the slice of Hoxi's provider configuration that handoff
// imports read and write. provider.Service implements it; the gateway injects
// it so handoff does not depend on the provider package.
type ProviderConfig interface {
	ResolveStoredProviderKey(providerID, requestedBaseURL string) string
	LoadHoxiConfigDoc() map[string]interface{}
	LoadHoxiProvidersMap() map[string]interface{}
	PersistHoxiConfigDoc(doc map[string]interface{}) error
	UpdateHoxiConfigDoc(mutate func(doc map[string]interface{}) error) error
	ReloadOpenCodeGlobalConfig()
	DisconnectProvider(providerID string) error
	ClearDismissedExternalProviders(providerIDs ...string) error
	IsExternalProviderDismissed(providerID string) bool
}

func NewService(openCodePort int, password, rootDir string, providers ProviderConfig) *Service {
	return &Service{
		openCode:      ocapi.NewForPort(openCodePort, password),
		rootDir:       rootDir,
		providers:     providers,
		inFlightScan:  make(map[string]*handoffScanCall),
		inFlightQuota: make(map[ExternalToolID]*cliQuotaCall),
		previewCache:  make(map[string]cachedHandoffPreview),
	}
}

// SetWSBaseURL runs once the gateway has its loopback address. The address is
// deliberately not persisted: see grokCLIStoredBridgeURL.
func (g *Service) SetWSBaseURL(string) {
	g.syncLocalCLIBridgeURLs()
	g.startCredentialSync()
}

const credentialSyncInterval = 60 * time.Second

// startCredentialSync keeps imported CLI credentials current. It runs once,
// from the moment the gateway has its loopback address.
func (g *Service) startCredentialSync() {
	g.credSyncMu.Lock()
	defer g.credSyncMu.Unlock()
	if g.credSyncStarted {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	stop := make(chan struct{})
	done := make(chan struct{})
	g.credSyncStarted = true
	g.credSyncCancel = cancel
	g.credSyncStop = stop
	g.credSyncDone = done
	go g.credentialSyncLoop(ctx, stop, done)
}

// StopCredentialSync ends the background sync. Tests that start it must call
// this so the goroutine is gone before the test mutates the environment.
func (g *Service) StopCredentialSync() {
	g.credSyncMu.Lock()
	cancel := g.credSyncCancel
	stop := g.credSyncStop
	done := g.credSyncDone
	g.credSyncCancel = nil
	g.credSyncStop = nil
	g.credSyncDone = nil
	g.credSyncStarted = false
	g.credSyncMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if stop != nil {
		close(stop)
	}
	if done != nil {
		<-done
	}
}

func (g *Service) credentialSyncLoop(ctx context.Context, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	g.syncCodexCredential()
	g.syncGrokCredential(ctx)
	ticker := time.NewTicker(credentialSyncInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			g.syncCodexCredential()
			g.syncGrokCredential(ctx)
		}
	}
}

func isImportedCodexProvider(raw interface{}) bool {
	prov, ok := raw.(map[string]interface{})
	if !ok || prov == nil {
		return false
	}
	if opts, ok := prov["options"].(map[string]interface{}); ok {
		if direct, _ := opts["codexDirect"].(bool); direct {
			return true
		}
	}
	return strings.TrimSpace(asString(prov["name"])) == "OpenAI Codex (Local)"
}

func (g *Service) pushCodexEngineAuth(body map[string]interface{}, timeout time.Duration) bool {
	if g == nil || g.openCode == nil || !g.openCode.Available() || body == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return g.openCode.JSON(ctx, http.MethodPut, "/auth/openai", nil, body, nil) == nil
}

// syncCodexCredential re-reads the Codex CLI credential and forwards it to the
// engine only when the access token changed. It never refreshes the token and
// never writes ~/.codex: the CLI rotates the file, Hoxi follows it. Nothing is
// pushed until the user has actually imported Codex, so an unrelated openai
// provider is left untouched.
func (g *Service) syncCodexCredential() {
	if !isImportedCodexProvider(g.loadHoxiProvidersMap()["openai"]) {
		return
	}
	cDir := codexHomeDir()
	if cDir == "" {
		return
	}
	body := readCodexAuthBody(filepath.Join(cDir, "auth.json"))
	fingerprint := codexAuthFingerprint(body)
	if fingerprint == "" {
		return
	}
	g.credSyncMu.Lock()
	engineApplied := fingerprint == g.codexAuthApplied
	fileApplied := fingerprint == g.codexAuthFileApplied
	g.credSyncMu.Unlock()
	if engineApplied {
		return
	}
	if isEngineOAuthNewer(readEngineOpenCodeAuthEntry("openai"), body) {
		g.credSyncMu.Lock()
		g.codexAuthFileApplied = fingerprint
		g.codexAuthApplied = fingerprint
		g.credSyncMu.Unlock()
		return
	}
	if !fileApplied {
		g.mergeOpenCodeEngineAuthFile(map[string]interface{}{"openai": body})
		g.credSyncMu.Lock()
		g.codexAuthFileApplied = fingerprint
		g.credSyncMu.Unlock()
	}
	if g.pushCodexEngineAuth(body, 5*time.Second) {
		g.credSyncMu.Lock()
		g.codexAuthApplied = fingerprint
		g.credSyncMu.Unlock()
	}
}

// NotifyProviderDisconnected clears cached sync fingerprints when a provider
// imported from a local CLI is disconnected, allowing clean re-import/re-sync.
func (g *Service) NotifyProviderDisconnected(providerID string) {
	if g == nil {
		return
	}
	if strings.TrimSpace(providerID) == "openai" {
		g.credSyncMu.Lock()
		g.codexAuthFileApplied = ""
		g.codexAuthApplied = ""
		g.credSyncMu.Unlock()
	}
}

func (g *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/hoxi/handoff/sessions", g.handleHandoffSessions)
	mux.HandleFunc("/api/hoxi/handoff/preview", g.handleHandoffPreview)
	mux.HandleFunc("/api/hoxi/handoff/import", g.handleHandoffImport)
	mux.HandleFunc("/api/hoxi/local-cli/status", g.handleLocalCLIStatus)
	mux.HandleFunc("/api/hoxi/local-cli/quota", g.handleLocalCLIQuota)
	mux.HandleFunc("/api/hoxi/local-cli/import", g.handleLocalCLIImport)
	mux.HandleFunc("/api/hoxi/local-cli/disconnect", g.handleLocalCLIDisconnect)
	mux.HandleFunc("/api/hoxi/bridge/grok-cli/", g.handleGrokCLIBridge)
	mux.HandleFunc("/api/hoxi/bridge/gemini-antigravity/", g.handleAntigravityCLIBridge)
	mux.HandleFunc("/api/hoxi/bridge/claude-code/", g.handleClaudeCLIBridge)
}

var allExternalSources = []ExternalToolID{
	ExternalToolGrok,
	ExternalToolClaude,
	ExternalToolCodex,
	ExternalToolGemini,
	ExternalToolCodeBuddy,
	ExternalToolTrae,
	ExternalToolQoder,
	ExternalToolOpenCode,
}

// NormalizeExternalSource maps short CLI source aliases (e.g. "claude", "codex",
// "gemini", "agy", "opencode", "oc", "grok") to canonical ExternalToolID values.
// Empty input and "all" normalize to "".
func NormalizeExternalSource(raw string) ExternalToolID {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all":
		return ""
	case "claude", "claude-code", "claudecode", "cc":
		return ExternalToolClaude
	case "codex", "codex-cli", "codexcli", "openai-codex":
		return ExternalToolCodex
	case "gemini", "gemini-cli", "geminicli", "agy", "antigravity", "gemini-antigravity":
		return ExternalToolGemini
	case "opencode", "opencode-cli", "opencodecli", "oc":
		return ExternalToolOpenCode
	case "grok", "grok-cli", "grokcli":
		return ExternalToolGrok
	case "codebuddy", "codebuddy-cli", "cb":
		return ExternalToolCodeBuddy
	case "qoder", "qoder-cli", "qodercli":
		return ExternalToolQoder
	case "trae", "trae-cli":
		return ExternalToolTrae
	default:
		return ExternalToolID(strings.ToLower(strings.TrimSpace(raw)))
	}
}

// IsValidExternalSource reports whether src is one of the canonical external CLI sources.
func IsValidExternalSource(src ExternalToolID) bool {
	for _, candidate := range allExternalSources {
		if candidate == src {
			return true
		}
	}
	return false
}

func runSourceScanner(source ExternalToolID, targetDir, query string) ([]ExternalSessionSummary, ExternalSourceStats) {
	switch source {
	case ExternalToolGrok:
		return scanGrokSessions(targetDir, query)
	case ExternalToolClaude:
		return scanClaudeSessions(targetDir, query)
	case ExternalToolCodex:
		return scanCodexSessions(targetDir, query)
	case ExternalToolGemini:
		return scanGeminiAntigravitySessions(targetDir, query)
	case ExternalToolCodeBuddy:
		return scanCodeBuddySessions(targetDir, query)
	case ExternalToolTrae:
		return scanTraeSessions(targetDir, query)
	case ExternalToolQoder:
		return scanQoderSessions(targetDir, query)
	case ExternalToolOpenCode:
		return scanOpenCodeSessions(targetDir, query)
	default:
		return nil, ExternalSourceStats{}
	}
}

func (g *Service) scanAllSourcesCoalesced(targetDir, query string) handoffScanResult {
	flightKey := comparableFolderPath(targetDir) + "\x00" + strings.ToLower(strings.TrimSpace(query))
	g.cacheMu.Lock()
	if call, ok := g.inFlightScan[flightKey]; ok {
		g.cacheMu.Unlock()
		call.wg.Wait()
		return call.res
	}
	call := &handoffScanCall{}
	call.wg.Add(1)
	g.inFlightScan[flightKey] = call
	g.cacheMu.Unlock()

	sessionsBySource := make(map[ExternalToolID][]ExternalSessionSummary, len(allExternalSources))
	statsBySource := make(map[ExternalToolID]ExternalSourceStats, len(allExternalSources))
	var resMu sync.Mutex
	var scans sync.WaitGroup
	for _, src := range allExternalSources {
		scans.Add(1)
		go func(source ExternalToolID) {
			defer scans.Done()
			list, st := runSourceScanner(source, targetDir, query)
			resMu.Lock()
			sessionsBySource[source] = list
			statsBySource[source] = st
			resMu.Unlock()
		}(src)
	}
	scans.Wait()

	call.res = handoffScanResult{
		sessions: sessionsBySource,
		stats:    statsBySource,
	}
	call.wg.Done()

	g.cacheMu.Lock()
	delete(g.inFlightScan, flightKey)
	g.cacheMu.Unlock()
	return call.res
}

func (g *Service) handleHandoffSessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	targetDir := strings.TrimSpace(r.URL.Query().Get("directory"))
	if targetDir == "" {
		targetDir = g.rootDir
	}
	query := strings.TrimSpace(r.URL.Query().Get("query"))
	sourceFilter := NormalizeExternalSource(r.URL.Query().Get("source"))
	onlyCurrent := r.URL.Query().Get("onlyCurrent") == "1" || r.URL.Query().Get("onlyCurrent") == "true"
	limit := 80
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 && l <= 300 {
		limit = l
	}

	scanRes := g.scanAllSourcesCoalesced(targetDir, query)
	specificSource := sourceFilter != ""

	var combined []ExternalSessionSummary
	for _, src := range allExternalSources {
		if !specificSource || src == sourceFilter {
			combined = append(combined, scanRes.sessions[src]...)
		}
	}

	if onlyCurrent && targetDir != "" {
		filtered := make([]ExternalSessionSummary, 0, len(combined))
		for _, item := range combined {
			if item.MatchesCWD {
				filtered = append(filtered, item)
			}
		}
		combined = filtered
	}

	sort.Slice(combined, func(i, j int) bool {
		if combined[i].MatchesCWD != combined[j].MatchesCWD {
			return combined[i].MatchesCWD
		}
		return combined[i].UpdatedAt > combined[j].UpdatedAt
	})

	if len(combined) > limit {
		combined = combined[:limit]
	}

	writeJSON(w, http.StatusOK, HandoffSessionsResponse{
		Sessions: combined,
		Sources:  scanRes.stats,
	})
}

func (g *Service) handleHandoffPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	source := NormalizeExternalSource(r.URL.Query().Get("source"))
	sessionID := strings.TrimSpace(r.URL.Query().Get("id"))
	hintCWD := strings.TrimSpace(r.URL.Query().Get("cwd"))
	if sessionID == "" {
		writeJSONError(w, http.StatusBadRequest, "id is required")
		return
	}

	cacheKey := string(source) + "\x00" + sessionID + "\x00" + comparableFolderPath(hintCWD) + "\x00" + comparableFolderPath(g.rootDir)
	now := time.Now()
	g.cacheMu.RLock()
	cached, ok := g.previewCache[cacheKey]
	g.cacheMu.RUnlock()
	if ok && cached.detail != nil && now.Before(cached.expiresAt) {
		writeJSON(w, http.StatusOK, cached.detail)
		return
	}

	detail, err := loadExternalSessionDetail(source, sessionID, hintCWD, g.rootDir)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	if detail != nil && detail.Fidelity != nil {
		detail.Fidelity.TargetRuntime = g.effectiveTargetRuntime()
	}

	g.cacheMu.Lock()
	if len(g.previewCache) >= 32 {
		for k, v := range g.previewCache {
			if now.After(v.expiresAt) {
				delete(g.previewCache, k)
			}
		}
	}
	g.previewCache[cacheKey] = cachedHandoffPreview{
		detail:    detail,
		expiresAt: now.Add(handoffPreviewCacheTTL),
	}
	g.cacheMu.Unlock()

	writeJSON(w, http.StatusOK, detail)
}

func (g *Service) handleHandoffImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req HandoffImportRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, HandoffImportResponse{Error: "Invalid JSON payload"})
		return
	}
	if norm := NormalizeExternalSource(string(req.Source)); norm != "" {
		req.Source = norm
	}
	resp, err := g.materializeExternalSession(r.Context(), req)
	if err != nil {
		writeJSON(w, http.StatusOK, HandoffImportResponse{
			OK:    false,
			Error: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func enrichDetailFidelity(detail *ExternalSessionDetail, source ExternalToolID, activeRoot string) {
	if detail == nil {
		return
	}
	toolCallsCount := 0
	for _, t := range detail.Turns {
		toolCallsCount += len(t.Tools)
	}
	targetDir := cleanDirPath(detail.Summary.CWD)
	if targetDir == "" || !dirExists(targetDir) {
		targetDir = cleanDirPath(activeRoot)
	}

	var unsupported []string
	switch source {
	case ExternalToolClaude:
		unsupported = append(unsupported,
			"Subagent forks flattened into primary conversation stream",
			"Interactive steering unavailable mid-turn in single-turn subprocess",
			"Hoxi PreToolUse gate will govern destructive bash commands",
		)
	case ExternalToolGemini:
		unsupported = append(unsupported,
			"Subagent tasks merged into main turn history",
			"PreToolUse hook linked to Hoxi native runner gate",
		)
	case ExternalToolOpenCode:
		unsupported = append(unsupported,
			"Preserves full OpenCode tool schema and revert capabilities",
		)
	default:
		unsupported = append(unsupported,
			"Proprietary session memory summarized into Hoxi 8-dim project memory",
			"Git worktree isolation enabled for safe multi-session execution",
		)
	}

	detail.Fidelity = &HandoffPreviewFidelity{
		RetainedTurns:       len(detail.Turns),
		RetainedToolCalls:   toolCallsCount,
		RetainedFiles:       detail.ChangedFiles,
		UnsupportedFeatures: unsupported,
		TargetDirectory:     targetDir,
		TargetRuntime:       "opencode",
	}
}

func loadExternalSessionDetail(source ExternalToolID, sessionID, hintCWD, activeRoot string) (*ExternalSessionDetail, error) {
	source = NormalizeExternalSource(string(source))
	if source != "" && !IsValidExternalSource(source) {
		return nil, fmt.Errorf("unsupported external source: %s", source)
	}
	var detail *ExternalSessionDetail
	var err error
	switch source {
	case ExternalToolGrok:
		detail, err = loadGrokSessionDetail(sessionID, hintCWD, activeRoot)
	case ExternalToolClaude:
		detail, err = loadClaudeSessionDetail(sessionID, hintCWD, activeRoot)
	case ExternalToolCodex:
		detail, err = loadCodexSessionDetail(sessionID, hintCWD, activeRoot)
	case ExternalToolGemini:
		detail, err = loadGeminiAntigravitySessionDetail(sessionID, hintCWD, activeRoot)
	case ExternalToolCodeBuddy:
		detail, err = loadCodeBuddySessionDetail(sessionID, hintCWD, activeRoot)
	case ExternalToolTrae:
		detail, err = loadTraeSessionDetail(sessionID, hintCWD, activeRoot)
	case ExternalToolQoder:
		detail, err = loadQoderSessionDetail(sessionID, hintCWD, activeRoot)
	case ExternalToolOpenCode:
		detail, err = loadOpenCodeSessionDetail(sessionID, hintCWD, activeRoot)
	default:
		detail, err = loadGrokSessionDetail(sessionID, hintCWD, activeRoot)
	}
	if err == nil && detail != nil {
		enrichDetailFidelity(detail, source, activeRoot)
	}
	return detail, err
}

func (g *Service) resolveStoredProviderKey(providerID, requestedBaseURL string) string {
	if g.providers == nil {
		return ""
	}
	return g.providers.ResolveStoredProviderKey(providerID, requestedBaseURL)
}

func (g *Service) loadHoxiConfigDoc() map[string]interface{} {
	if g.providers == nil {
		return map[string]interface{}{}
	}
	return g.providers.LoadHoxiConfigDoc()
}

func (g *Service) loadHoxiProvidersMap() map[string]interface{} {
	if g.providers == nil {
		return map[string]interface{}{}
	}
	return g.providers.LoadHoxiProvidersMap()
}

func (g *Service) persistHoxiConfigDoc(doc map[string]interface{}) error {
	if g.providers == nil {
		return nil
	}
	return g.providers.PersistHoxiConfigDoc(doc)
}

// updateHoxiConfigDoc performs an atomic read-modify-write of the provider
// config so a stale snapshot can never overwrite a concurrent save.
func (g *Service) updateHoxiConfigDoc(mutate func(doc map[string]interface{}) error) error {
	if g.providers == nil {
		return nil
	}
	return g.providers.UpdateHoxiConfigDoc(mutate)
}

func (g *Service) reloadOpenCodeGlobalConfig() {
	if g.providers != nil {
		g.providers.ReloadOpenCodeGlobalConfig()
	}
}

func (g *Service) disconnectProvider(providerID string) error {
	g.NotifyProviderDisconnected(providerID)
	if g.providers == nil {
		return nil
	}
	return g.providers.DisconnectProvider(providerID)
}

func (g *Service) clearDismissedExternalProviders(providerIDs ...string) {
	if g.providers != nil && len(providerIDs) > 0 {
		_ = g.providers.ClearDismissedExternalProviders(providerIDs...)
	}
}

func (g *Service) isExternalProviderDismissed(providerID string) bool {
	if g.providers == nil {
		return false
	}
	return g.providers.IsExternalProviderDismissed(providerID)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

func comparableFolderPath(p string) string {
	cleaned := filepath.Clean(strings.TrimSpace(p))
	if runtime.GOOS == "windows" {
		return strings.ToLower(cleaned)
	}
	return cleaned
}
