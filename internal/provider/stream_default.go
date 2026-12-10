package provider

import "strings"

func isDefaultStreamModelRequest(providerID, modelID string) bool {
	p := strings.ToLower(strings.TrimSpace(providerID))
	m := strings.ToLower(strings.TrimSpace(modelID))
	return (p == "" || p == "auto") && (m == "" || m == "auto")
}

func isVirtualStreamProviderID(providerID string) bool {
	switch strings.ToLower(strings.TrimSpace(providerID)) {
	case "", "auto", AutoProviderID, OrchestratorProviderID:
		return true
	default:
		return false
	}
}

func splitProviderModelSpec(raw string) (string, string) {
	trimmed := strings.TrimSpace(raw)
	slash := strings.IndexByte(trimmed, '/')
	if slash <= 0 || slash >= len(trimmed)-1 {
		return "", ""
	}
	return strings.TrimSpace(trimmed[:slash]), strings.TrimSpace(trimmed[slash+1:])
}

func hasExplicitAuthHeader(headers map[string]string) bool {
	for k, v := range headers {
		if strings.TrimSpace(v) == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "authorization", "x-api-key", "api-key", "x-goog-api-key":
			return true
		}
	}
	return false
}

func (s *Service) hasUsableNativeStreamConnection(providerID string, disabledSet map[string]bool) bool {
	pid := strings.TrimSpace(providerID)
	if isVirtualStreamProviderID(pid) || disabledSet[pid] || disabledSet[strings.ToLower(pid)] {
		return false
	}
	baseURL, apiKey, _, headers := s.resolveEffectiveProviderConnection(pid, "", "")
	if !isHTTPEndpoint(baseURL) {
		return false
	}
	return apiKey != "" || isLoopbackURL(baseURL) || hasExplicitAuthHeader(headers)
}

func (s *Service) isUsableNativeStreamCandidate(providerID, modelID string, disabledSet map[string]bool) bool {
	pid := strings.TrimSpace(providerID)
	mid := strings.TrimSpace(modelID)
	if mid == "" || strings.EqualFold(mid, "auto") || isNonChatUtilityModel(mid) {
		return false
	}
	return s.hasUsableNativeStreamConnection(pid, disabledSet)
}

func (s *Service) resolveOrchestratorStreamCandidate(disabledSet map[string]bool) (string, string) {
	cfg := s.LoadOrchestratorConfig()
	if op, om := splitProviderModelSpec(cfg.OrchestratorModel); op != "" && om != "" {
		if s.isUsableNativeStreamCandidate(op, om, disabledSet) {
			return op, om
		}
	}
	return "", ""
}

// resolveStreamTargetCandidate maps virtual interactive-stream selectors
// ("hoxi-auto/<pool>", "hoxi-orchestrator/...", or implicit default "auto"/"")
// to a concrete HTTP chat (providerID, modelID). Explicit concrete providers
// are never silently redirected across providers, and background llm.Client
// calls continue using resolveBackendAutoCandidate directly.
func (s *Service) resolveStreamTargetCandidate(providerID, modelID string) (string, string) {
	pid := strings.TrimSpace(providerID)
	mid := strings.TrimSpace(modelID)
	if pid == AutoProviderID {
		return s.resolveBackendAutoCandidate(pid, mid)
	}
	if pid == OrchestratorProviderID {
		disabledSet := s.disabledProvidersSet()
		if op, om := s.resolveOrchestratorStreamCandidate(disabledSet); op != "" && om != "" {
			return op, om
		}
		return pid, mid
	}
	if isDefaultStreamModelRequest(pid, mid) {
		if dp, dm := s.resolveDefaultNativeStreamCandidate(); dp != "" && dm != "" {
			return dp, dm
		}
	}
	return pid, mid
}

func (s *Service) resolveDefaultNativeStreamCandidate() (string, string) {
	hoxiDoc := s.loadHoxiConfigDoc()
	disabledSet := s.disabledProvidersSet()

	// Priority 1: Host global default model ("model": "<providerID>/<modelID>").
	if rawDef, _ := hoxiDoc["model"].(string); strings.TrimSpace(rawDef) != "" {
		defProv, defModel := splitProviderModelSpec(rawDef)
		switch defProv {
		case AutoProviderID:
			if p, m := s.resolveBackendAutoCandidate(defProv, defModel); s.isUsableNativeStreamCandidate(p, m, disabledSet) {
				return p, m
			}
			// Explicit auto-pool default (e.g. an emptied hoxi-auto/free pool)
			// must remain unresolved rather than falling back to out-of-pool
			// providers that may incur unexpected charges.
			return "", ""
		case OrchestratorProviderID:
			if p, m := s.resolveOrchestratorStreamCandidate(disabledSet); p != "" && m != "" {
				return p, m
			}
		default:
			if s.isUsableNativeStreamCandidate(defProv, defModel, disabledSet) {
				return defProv, defModel
			}
		}
	}

	// Priority 2: Connected HTTP chat providers, preferring explicitly configured
	// Hoxi providers, provider-level options.defaultModel, and healthy models.
	hoxiMap := s.loadHoxiProvidersMap()
	merged := s.loadEffectiveConfiguredProvidersMap()

	var (
		hoxiDefaultHealthy  []AutoPoolCandidate
		otherDefaultHealthy []AutoPoolCandidate
		hoxiHealthy         []AutoPoolCandidate
		otherHealthy        []AutoPoolCandidate
		defaultCooling      []AutoPoolCandidate
		otherCooling        []AutoPoolCandidate
	)
	isHealthy := func(pid, mid string) bool {
		if s.breaker == nil {
			return true
		}
		ok, _ := s.breaker.Evaluate(pid, mid)
		return ok
	}

	for _, pid := range sortedKeys(merged) {
		if !s.hasUsableNativeStreamConnection(pid, disabledSet) {
			continue
		}
		pObj, ok := merged[pid].(map[string]interface{})
		if !ok || pObj == nil {
			continue
		}
		_, fromHoxi := hoxiMap[pid]
		mMap, _ := pObj["models"].(map[string]interface{})

		if opts, ok := pObj["options"].(map[string]interface{}); ok && opts != nil {
			if defMid, _ := opts["defaultModel"].(string); strings.TrimSpace(defMid) != "" {
				defMid = strings.TrimSpace(defMid)
				var defObj map[string]interface{}
				allowed := len(mMap) == 0
				if !allowed {
					if rawVal, exists := mMap[defMid]; exists && rawVal != nil {
						allowed = true
						defObj, _ = rawVal.(map[string]interface{})
					}
				}
				if allowed && !isNonChatUtilityCandidate(defMid, defObj) {
					cand := AutoPoolCandidate{ProviderID: pid, ModelID: defMid}
					if isHealthy(pid, defMid) {
						if fromHoxi {
							hoxiDefaultHealthy = append(hoxiDefaultHealthy, cand)
						} else {
							otherDefaultHealthy = append(otherDefaultHealthy, cand)
						}
					} else {
						defaultCooling = append(defaultCooling, cand)
					}
				}
			}
		}

		for _, mid := range sortedKeys(mMap) {
			rawVal := mMap[mid]
			if rawVal == nil {
				continue
			}
			mObj, _ := rawVal.(map[string]interface{})
			if isNonChatUtilityCandidate(mid, mObj) {
				continue
			}
			cand := AutoPoolCandidate{ProviderID: pid, ModelID: mid}
			if isHealthy(pid, mid) {
				if fromHoxi {
					hoxiHealthy = append(hoxiHealthy, cand)
				} else {
					otherHealthy = append(otherHealthy, cand)
				}
			} else {
				otherCooling = append(otherCooling, cand)
			}
		}
	}

	for _, list := range [][]AutoPoolCandidate{hoxiDefaultHealthy, otherDefaultHealthy, hoxiHealthy, otherHealthy} {
		if len(list) > 0 {
			return list[0].ProviderID, list[0].ModelID
		}
	}
	if len(defaultCooling) > 0 {
		return s.leastBadCandidate("default", defaultCooling)
	}
	if len(otherCooling) > 0 {
		return s.leastBadCandidate("default", otherCooling)
	}
	return "", ""
}
