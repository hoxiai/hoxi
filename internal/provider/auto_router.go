package provider

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const AutoProviderID = "hoxi-auto"

type AutoPoolCandidate struct {
	ProviderID string `json:"providerID"`
	ModelID    string `json:"modelID"`
}

type AutoModelPoolConfig struct {
	ID         string              `json:"id"`
	Name       string              `json:"name,omitempty"`
	Preset     bool                `json:"preset,omitempty"`
	Strategy   string              `json:"strategy"` // "round-robin" | "priority" | "smart-health"
	Customized bool                `json:"customized"`
	Candidates []AutoPoolCandidate `json:"candidates"`
}

var (
	autoRouterMu   sync.Mutex
	autoPoolCursor = map[string]uint64{}
	apiKeyCursor   uint64
)

func userAutoPoolsPath() string {
	return hoxipaths.Join("auto-pools.json")
}

func (g *Service) workspaceAutoPoolsPath() string {
	root := strings.TrimSpace(g.rootDir)
	if root == "" {
		root, _ = os.Getwd()
	}
	return filepath.Join(root, ".hoxi", "auto-pools.json")
}

func defaultAutoPoolsMap() map[string]interface{} {
	return map[string]interface{}{
		"free": map[string]interface{}{
			"id":         "free",
			"preset":     true,
			"strategy":   "round-robin",
			"customized": false,
			"candidates": []interface{}{},
		},
		"daily": map[string]interface{}{
			"id":         "daily",
			"preset":     true,
			"strategy":   "priority",
			"customized": false,
			"candidates": []interface{}{},
		},
		"frontier": map[string]interface{}{
			"id":         "frontier",
			"preset":     true,
			"strategy":   "smart-health",
			"customized": false,
			"candidates": []interface{}{},
		},
	}
}

func (g *Service) loadAutoPoolsDoc() map[string]interface{} {
	doc := map[string]interface{}{
		"autoPools": defaultAutoPoolsMap(),
		"keyPools":  map[string]interface{}{},
	}
	for _, p := range []string{userAutoPoolsPath(), g.workspaceAutoPoolsPath()} {
		if parsed := readJSONMapFile(p); parsed != nil {
			deepMergeMap(doc, parsed)
		}
	}
	if _, ok := doc["autoPools"].(map[string]interface{}); !ok {
		doc["autoPools"] = defaultAutoPoolsMap()
	}
	if _, ok := doc["keyPools"].(map[string]interface{}); !ok {
		doc["keyPools"] = map[string]interface{}{}
	}
	return doc
}

func (g *Service) persistAutoPoolsDoc(doc map[string]interface{}) error {
	uPath := userAutoPoolsPath()
	wPath := g.workspaceAutoPoolsPath()
	if uPath != "" {
		if err := writeJSONMapFile(uPath, doc); err != nil {
			return err
		}
		if filepath.Clean(uPath) == filepath.Clean(wPath) {
			return nil
		}
	}
	// Omit secret keyPools from the workspace mirror
	mirrorDoc := map[string]interface{}{
		"autoPools": doc["autoPools"],
	}
	return writeJSONMapFile(wPath, mirrorDoc)
}

func (g *Service) loadAutoPoolsMap() map[string]interface{} {
	doc := g.loadAutoPoolsDoc()
	defaults := defaultAutoPoolsMap()
	raw, ok := doc["autoPools"].(map[string]interface{})
	if !ok || raw == nil {
		return defaults
	}
	out := make(map[string]interface{}, len(defaults)+len(raw))
	for k, v := range defaults {
		out[k] = v
	}
	for k, v := range raw {
		if vm, ok := v.(map[string]interface{}); ok {
			out[k] = vm
		}
	}
	return out
}

// splitMultiAPIKeys splits a comma- or newline-delimited key string into clean individual keys.
func splitMultiAPIKeys(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ',' || r == ';'
	})
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		k := strings.TrimSpace(p)
		if k == "" || k == "********" {
			continue
		}
		if _, exists := seen[k]; exists {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	return out
}

// normalizeAndStoreMultiKeys keeps options.apiKey as a single key for OpenCode schema
// compatibility while storing any multi-key rotation list in ~/.hoxi/auto-pools.json.
func (g *Service) normalizeAndStoreMultiKeys(providerID string, cleaned map[string]interface{}) {
	if cleaned == nil || strings.TrimSpace(providerID) == "" {
		return
	}
	opts, _ := cleaned["options"].(map[string]interface{})
	if opts == nil {
		return
	}
	rawKey, _ := opts["apiKey"].(string)
	keys := splitMultiAPIKeys(rawKey)
	if len(keys) == 0 {
		return
	}
	opts["apiKey"] = keys[0]
	cleaned["options"] = opts

	doc := g.loadAutoPoolsDoc()
	keyPools, _ := doc["keyPools"].(map[string]interface{})
	if keyPools == nil {
		keyPools = map[string]interface{}{}
	}
	if len(keys) > 1 {
		keyPools[providerID] = keys
	} else {
		delete(keyPools, providerID)
	}
	doc["keyPools"] = keyPools
	_ = g.persistAutoPoolsDoc(doc)
}

func (g *Service) selectRotatedProviderKey(providerID, primaryKey string) string {
	doc := g.loadAutoPoolsDoc()
	if keyPools, ok := doc["keyPools"].(map[string]interface{}); ok {
		if rawList, ok := keyPools[providerID].([]interface{}); ok && len(rawList) > 0 {
			keys := make([]string, 0, len(rawList))
			for _, item := range rawList {
				if s, ok := item.(string); ok {
					trimmed := strings.TrimSpace(s)
					if trimmed != "" && trimmed != "********" && !agentcli.IsBlockedConsumerOAuthToken(trimmed) {
						keys = append(keys, trimmed)
					}
				}
			}
			if len(keys) > 0 {
				idx := atomic.AddUint64(&apiKeyCursor, 1) - 1
				return keys[idx%uint64(len(keys))]
			}
		}
		if strList, ok := keyPools[providerID].([]string); ok && len(strList) > 0 {
			keys := make([]string, 0, len(strList))
			for _, s := range strList {
				trimmed := strings.TrimSpace(s)
				if trimmed != "" && trimmed != "********" && !agentcli.IsBlockedConsumerOAuthToken(trimmed) {
					keys = append(keys, trimmed)
				}
			}
			if len(keys) > 0 {
				idx := atomic.AddUint64(&apiKeyCursor, 1) - 1
				return keys[idx%uint64(len(keys))]
			}
		}
	}
	rawKeys := splitMultiAPIKeys(primaryKey)
	if len(rawKeys) > 0 {
		keys := make([]string, 0, len(rawKeys))
		for _, k := range rawKeys {
			if !agentcli.IsBlockedConsumerOAuthToken(k) {
				keys = append(keys, k)
			}
		}
		if len(keys) == 0 {
			return ""
		}
		if len(keys) == 1 {
			return keys[0]
		}
		idx := atomic.AddUint64(&apiKeyCursor, 1) - 1
		return keys[idx%uint64(len(keys))]
	}
	if agentcli.IsBlockedConsumerOAuthToken(primaryKey) {
		return ""
	}
	return primaryKey
}

// resolveBackendAutoCandidate resolves "hoxi-auto/<poolID>" into a concrete (providerID, modelID)
// when internal gateway tasks (title summary, commit message, code audit) use an Auto Model.
func (g *Service) resolveBackendAutoCandidate(providerID, modelID string) (string, string) {
	if strings.TrimSpace(providerID) != AutoProviderID {
		return providerID, modelID
	}
	poolID := strings.TrimSpace(modelID)
	if poolID == "" {
		poolID = "free"
	}
	if poolID == "fast" {
		return g.selectFastReviewCandidate()
	}
	return g.selectAutoCandidate(poolID, nil)
}

var (
	fastReviewModelKeywords = []string{"flash", "mini", "luna", "air", "haiku", "lite", "nano", "small", "fast"}
	reasoningModelIDRe      = regexp.MustCompile(`(?i)(?:^|[-_/.])(?:r1|qwq|reasoner|thinking|o(?:[13-9]|[1-9]\d+))(?:$|[-_/.])`)
)

func isLikelyReasoningCandidate(modelID string, mObj map[string]interface{}) bool {
	if reasoningModelIDRe.MatchString(modelID) {
		return true
	}
	if mObj == nil {
		return false
	}
	if r, ok := mObj["reasoning"].(bool); ok && r {
		return true
	}
	if caps, ok := mObj["capabilities"].(map[string]interface{}); ok {
		if r, ok := caps["reasoning"].(bool); ok && r {
			return true
		}
	}
	return false
}

func isFastKeywordModel(modelID string) bool {
	lower := strings.ToLower(modelID)
	for _, kw := range fastReviewModelKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// selectFastReviewCandidate picks a connected, healthy HTTP model for
// latency-sensitive approval review, preferring non-reasoning fast models.
func (g *Service) selectFastReviewCandidate() (string, string) {
	disabledSet := g.disabledProvidersSet()
	merged := g.loadEffectiveConfiguredProvidersMap()
	var fastNonReasoning, nonReasoning, anyHealthy []AutoPoolCandidate
	for _, pid := range sortedKeys(merged) {
		if pid == AutoProviderID || disabledSet[pid] || disabledSet[strings.ToLower(pid)] {
			continue
		}
		baseURL, apiKey, _, _ := g.resolveEffectiveProviderConnection(pid, "", "")
		if !isHTTPEndpoint(baseURL) || (apiKey == "" && !isLoopbackURL(baseURL)) {
			continue
		}
		pObj, ok := merged[pid].(map[string]interface{})
		if !ok {
			continue
		}
		mMap, ok := pObj["models"].(map[string]interface{})
		if !ok {
			continue
		}
		for _, mid := range sortedKeys(mMap) {
			mObj, _ := mMap[mid].(map[string]interface{})
			if isNonChatUtilityCandidate(mid, mObj) {
				continue
			}
			if g.breaker != nil {
				if ok, _ := g.breaker.Evaluate(pid, mid); !ok {
					continue
				}
			}
			cand := AutoPoolCandidate{ProviderID: pid, ModelID: mid}
			if !isLikelyReasoningCandidate(mid, mObj) {
				if isFastKeywordModel(mid) {
					fastNonReasoning = append(fastNonReasoning, cand)
				} else {
					nonReasoning = append(nonReasoning, cand)
				}
			} else {
				anyHealthy = append(anyHealthy, cand)
			}
		}
	}
	for _, list := range [][]AutoPoolCandidate{fastNonReasoning, nonReasoning, anyHealthy} {
		if len(list) > 0 {
			return list[0].ProviderID, list[0].ModelID
		}
	}
	return g.selectAutoCandidate("frontier", nil)
}

func (g *Service) disabledProvidersSet() map[string]bool {
	out := map[string]bool{}
	doc := g.loadHoxiConfigDoc()
	if g.officialBlocked.Load() {
		out[officialProviderID] = true
		providers, _ := doc["provider"].(map[string]any)
		if legacyOfficialProvider(providers) {
			out["ainode"] = true
		}
	}
	switch raw := doc["disabled_providers"].(type) {
	case []interface{}:
		for _, item := range raw {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out[strings.TrimSpace(s)] = true
				out[strings.ToLower(strings.TrimSpace(s))] = true
			}
		}
	case []string:
		for _, s := range raw {
			if strings.TrimSpace(s) != "" {
				out[strings.TrimSpace(s)] = true
				out[strings.ToLower(strings.TrimSpace(s))] = true
			}
		}
	}
	return out
}

func isNonChatUtilityCandidate(modelID string, mObj map[string]interface{}) bool {
	if isNonChatUtilityModel(modelID) {
		return true
	}
	if mObj == nil {
		return false
	}
	if name, _ := mObj["name"].(string); strings.TrimSpace(name) != "" && isNonChatUtilityModel(name) {
		return true
	}
	if tc, ok := mObj["tool_call"].(bool); ok && !tc {
		return true
	}
	if caps, ok := mObj["capabilities"].(map[string]interface{}); ok {
		if tc, ok := caps["toolcall"].(bool); ok && !tc {
			return true
		}
	}
	return false
}

func isFreeCandidateModel(providerID, modelID string, mObj map[string]interface{}) bool {
	if free, ok := mObj["free"].(bool); ok && !free {
		return false
	}
	lowerID := strings.ToLower(strings.TrimSpace(modelID))
	if strings.HasSuffix(lowerID, ":free") || strings.HasSuffix(lowerID, "-free") {
		return true
	}
	if mObj != nil {
		if free, ok := mObj["free"].(bool); ok && free {
			return true
		}
		if mult, ok := mObj["multiplier"].(string); ok && strings.TrimSpace(mult) == "0x" {
			return true
		}
		// Imported CLI/subscription prices may be zero placeholders. Only the
		// built-in OpenCode catalogs can imply free usage from costs alone.
		if providerID != "opencode" && providerID != "opencode-go" {
			return false
		}
		if cost, ok := mObj["cost"].(map[string]interface{}); ok {
			inVal, hasIn := cost["input"]
			outVal, hasOut := cost["output"]
			if hasIn && positiveNumber(inVal) == 0 && (!hasOut || positiveNumber(outVal) == 0) {
				return true
			}
		} else if providerID == "opencode" || providerID == "opencode-go" {
			return true
		}
	}
	return false
}

// autoPoolCandidateList resolves a pool id into concrete candidates. A
// customized pool is authoritative: when the user removes every candidate we
// must not silently pick a deleted model again.
func (g *Service) autoPoolCandidateList(poolID string) []AutoPoolCandidate {
	poolID = strings.TrimSpace(poolID)
	if poolID == "" {
		poolID = "free"
	}
	pools := g.loadAutoPoolsMap()
	var candidates []AutoPoolCandidate
	customized := false
	if poolObj, ok := pools[poolID].(map[string]interface{}); ok {
		customized, _ = poolObj["customized"].(bool)
		if rawList, ok := poolObj["candidates"].([]interface{}); ok {
			for _, item := range rawList {
				if cm, ok := item.(map[string]interface{}); ok {
					pid, _ := cm["providerID"].(string)
					mid, _ := cm["modelID"].(string)
					if strings.TrimSpace(pid) != "" && strings.TrimSpace(mid) != "" && pid != AutoProviderID {
						candidates = append(candidates, AutoPoolCandidate{
							ProviderID: strings.TrimSpace(pid),
							ModelID:    strings.TrimSpace(mid),
						})
					}
				}
			}
		}
	}

	// Preset pools that were never customized keep their candidates empty in the
	// store (the UI derives smart defaults), so the catalog fallback is required.
	if len(candidates) == 0 && !customized {
		disabledSet := g.disabledProvidersSet()
		merged := g.loadEffectiveConfiguredProvidersMap()
		var allChat, freeOnly []AutoPoolCandidate
		for _, pid := range sortedKeys(merged) {
			if pid == AutoProviderID || disabledSet[pid] || disabledSet[strings.ToLower(pid)] {
				continue
			}
			pObj, ok := merged[pid].(map[string]interface{})
			if !ok {
				continue
			}
			mMap, ok := pObj["models"].(map[string]interface{})
			if !ok {
				continue
			}
			for _, mid := range sortedKeys(mMap) {
				mObj, _ := mMap[mid].(map[string]interface{})
				if isNonChatUtilityCandidate(mid, mObj) {
					continue
				}
				cand := AutoPoolCandidate{ProviderID: pid, ModelID: mid}
				allChat = append(allChat, cand)
				if isFreeCandidateModel(pid, mid, mObj) {
					freeOnly = append(freeOnly, cand)
				}
			}
		}
		if poolID == "free" {
			candidates = freeOnly
		} else {
			candidates = allChat
		}
	}
	return candidates
}

func (g *Service) autoPoolStrategy(poolID string) string {
	poolID = strings.TrimSpace(poolID)
	if poolID == "" {
		poolID = "free"
	}
	if pools, ok := g.loadAutoPoolsMap()[poolID].(map[string]interface{}); ok {
		if s, ok := pools["strategy"].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	switch poolID {
	case "daily":
		return "priority"
	case "frontier":
		return "smart-health"
	default:
		return "round-robin"
	}
}

// selectAutoCandidate picks one candidate from a pool, honoring the pool
// strategy and skipping candidates whose circuit breaker is open. Unhealthy
// models never shadow a healthy one; when every candidate is cooling down the
// least-bad one is returned so the caller degrades instead of hard-failing.
func (g *Service) selectAutoCandidate(poolID string, exclude map[string]bool) (string, string) {
	poolID = strings.TrimSpace(poolID)
	if poolID == "" {
		poolID = "free"
	}
	candidates := g.autoPoolCandidateList(poolID)
	if len(candidates) == 0 {
		return AutoProviderID, poolID
	}

	filtered := candidates[:0:0]
	for _, c := range candidates {
		if exclude != nil && exclude[breakerKey(c.ProviderID, c.ModelID)] {
			continue
		}
		filtered = append(filtered, c)
	}
	if len(filtered) == 0 {
		return AutoProviderID, poolID
	}

	allowed := make([]AutoPoolCandidate, 0, len(filtered))
	scores := make([]float64, 0, len(filtered))
	blocked := make([]AutoPoolCandidate, 0, len(filtered))
	if g.breaker == nil {
		allowed = append(allowed, filtered...)
		scores = make([]float64, len(filtered))
	} else {
		for _, c := range filtered {
			ok, score := g.breaker.Evaluate(c.ProviderID, c.ModelID)
			if ok {
				allowed = append(allowed, c)
				scores = append(scores, score)
			} else {
				blocked = append(blocked, c)
			}
		}
	}

	if len(allowed) == 0 {
		return g.leastBadCandidate(poolID, blocked)
	}

	// Skip a candidate that is drastically slower than a healthy peer, in every
	// strategy, so a slow-but-working model stops absorbing the rotation while a
	// faster one is available. The fastest candidate is always kept.
	allowed, scores = g.filterSlowCandidates(allowed, scores)

	strategy := g.autoPoolStrategy(poolID)

	autoRouterMu.Lock()
	cursor := autoPoolCursor[poolID]
	autoPoolCursor[poolID] = cursor + 1
	autoRouterMu.Unlock()

	switch strategy {
	case "priority":
		chosen := allowed[0]
		return chosen.ProviderID, chosen.ModelID
	case "smart-health":
		best := 0.0
		for _, s := range scores {
			if s > best {
				best = s
			}
		}
		top := make([]AutoPoolCandidate, 0, len(allowed))
		for i, c := range allowed {
			if scores[i] >= best-0.001 {
				top = append(top, c)
			}
		}
		chosen := top[cursor%uint64(len(top))]
		return chosen.ProviderID, chosen.ModelID
	default: // round-robin
		chosen := allowed[cursor%uint64(len(allowed))]
		return chosen.ProviderID, chosen.ModelID
	}
}

// filterSlowCandidates drops any candidate whose observed latency is far worse
// than the fastest healthy peer, keeping scores aligned. Candidates with no
// latency sample are always kept so an untested model still gets a chance.
func (g *Service) filterSlowCandidates(allowed []AutoPoolCandidate, scores []float64) ([]AutoPoolCandidate, []float64) {
	if g.breaker == nil || len(allowed) <= 1 {
		return allowed, scores
	}
	lat := make([]float64, len(allowed))
	fastest := math.MaxFloat64
	for i, c := range allowed {
		lat[i] = g.breaker.LatencyMs(c.ProviderID, c.ModelID)
		if lat[i] > 0 && lat[i] < fastest {
			fastest = lat[i]
		}
	}
	if fastest == math.MaxFloat64 {
		return allowed, scores
	}
	threshold := fastest * 3
	if threshold < 3000 {
		threshold = 3000
	}
	nextAllowed := make([]AutoPoolCandidate, 0, len(allowed))
	nextScores := make([]float64, 0, len(allowed))
	for i, c := range allowed {
		if lat[i] <= 0 || lat[i] <= threshold {
			nextAllowed = append(nextAllowed, c)
			nextScores = append(nextScores, scores[i])
		}
	}
	if len(nextAllowed) == 0 {
		return allowed, scores
	}
	return nextAllowed, nextScores
}

// leastBadCandidate is the all-cooling-down fallback: prefer the candidate whose
// cooldown ends soonest so the pool recovers fastest.
func (g *Service) leastBadCandidate(poolID string, blocked []AutoPoolCandidate) (string, string) {
	if len(blocked) == 0 {
		return AutoProviderID, poolID
	}
	best := blocked[0]
	bestRemaining := int64(-1)
	for _, c := range blocked {
		remaining := int64(0)
		if g.breaker != nil {
			remaining = g.breaker.cooldownRemainingMs(c.ProviderID, c.ModelID)
		}
		if bestRemaining < 0 || remaining < bestRemaining {
			best, bestRemaining = c, remaining
		}
	}
	return best.ProviderID, best.ModelID
}

type saveAutoPoolRequest struct {
	PoolID    string                 `json:"poolID,omitempty"`
	Pool      map[string]interface{} `json:"pool,omitempty"`
	AutoPools map[string]interface{} `json:"autoPools,omitempty"`
}

func (g *Service) handleAutoPoolsConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		doc := g.loadAutoPoolsDoc()
		keyCounts := map[string]int{}
		if kp, ok := doc["keyPools"].(map[string]interface{}); ok {
			for pid, list := range kp {
				if arr, ok := list.([]interface{}); ok && len(arr) > 1 {
					keyCounts[pid] = len(arr)
				} else if arrStr, ok := list.([]string); ok && len(arrStr) > 1 {
					keyCounts[pid] = len(arrStr)
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"ok":        true,
			"autoPools": g.loadAutoPoolsMap(),
			"keyCounts": keyCounts,
		})

	case http.MethodPost, http.MethodPut:
		var req saveAutoPoolRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid JSON payload")
			return
		}
		if req.AutoPools == nil && (strings.TrimSpace(req.PoolID) == "" || req.Pool == nil) {
			writeJSONError(w, http.StatusBadRequest, "poolID/pool or autoPools is required")
			return
		}
		g.configPersistMu.Lock()
		doc := g.loadAutoPoolsDoc()
		existing, _ := doc["autoPools"].(map[string]interface{})
		if existing == nil {
			existing = defaultAutoPoolsMap()
		}
		if req.AutoPools != nil {
			for k, v := range req.AutoPools {
				if vm, ok := v.(map[string]interface{}); ok {
					existing[strings.TrimSpace(k)] = stripNullsMap(vm)
				}
			}
		} else if pid := strings.TrimSpace(req.PoolID); pid != "" && req.Pool != nil {
			cleaned := stripNullsMap(req.Pool)
			cleaned["id"] = pid
			existing[pid] = cleaned
		}
		doc["autoPools"] = existing
		err := g.persistAutoPoolsDoc(doc)
		poolsSnapshot := g.loadAutoPoolsMap()
		g.configPersistMu.Unlock()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"ok":        true,
			"autoPools": poolsSnapshot,
		})

	case http.MethodDelete:
		poolID := strings.TrimSpace(r.URL.Query().Get("poolID"))
		if poolID == "" {
			writeJSONError(w, http.StatusBadRequest, "poolID is required")
			return
		}
		g.configPersistMu.Lock()
		doc := g.loadAutoPoolsDoc()
		existing, _ := doc["autoPools"].(map[string]interface{})
		var err error
		if existing != nil {
			defaults := defaultAutoPoolsMap()
			if defPool, isPreset := defaults[poolID]; isPreset {
				existing[poolID] = defPool
			} else {
				delete(existing, poolID)
			}
			doc["autoPools"] = existing
			err = g.persistAutoPoolsDoc(doc)
		}
		poolsSnapshot := g.loadAutoPoolsMap()
		g.configPersistMu.Unlock()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"ok":        true,
			"autoPools": poolsSnapshot,
		})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed")
	}
}
