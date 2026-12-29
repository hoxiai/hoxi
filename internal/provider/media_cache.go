package provider

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/llm"
)

const (
	mediaCapabilitiesCacheTTL  = 5 * time.Minute
	openCodeLiveCatalogTimeout = 300 * time.Millisecond
)

// MediaCapabilitiesSnapshot holds a precomputed, single-pass view of all
// configured media models, slots, and user role preferences.
type MediaCapabilitiesSnapshot struct {
	ImageModels      []llm.ImageModelOption
	VideoModels      []llm.VideoModelOption
	SpeechModels     []llm.AudioModelOption
	TranscribeModels []llm.AudioModelOption
	Slots            map[llm.ModelSlot][]llm.SlotModelOption
	Roles            llm.MediaRolePrefs
	HasASR           bool
	HasEmbedding     bool
	Cached           bool
	ComputedAt       time.Time
}

type mediaCapsFlight struct {
	done     chan struct{}
	snapshot MediaCapabilitiesSnapshot
}

type mediaCapsCacheState struct {
	mu          sync.Mutex
	valid       bool
	generation  uint64
	expiresAt   time.Time
	fingerprint string
	snapshot    MediaCapabilitiesSnapshot
	inflight    *mediaCapsFlight
}

type liveOpenCodeProviderEntry struct {
	BaseURL string
	APIKey  string
	Headers map[string]string
	NPM     string
}

type fastMediaProviderInfo struct {
	BaseURL  string
	NPM      string
	Protocol string
}

// InvalidateMediaCapabilitiesCache clears the cached media capabilities
// snapshot so subsequent model listing reflects recent config/auth changes.
func (s *Service) InvalidateMediaCapabilitiesCache() {
	if s == nil {
		return
	}
	s.mediaCapsCache.mu.Lock()
	s.mediaCapsCache.generation++
	s.mediaCapsCache.valid = false
	s.mediaCapsCache.expiresAt = time.Time{}
	s.mediaCapsCache.fingerprint = ""
	s.mediaCapsCache.snapshot = MediaCapabilitiesSnapshot{}
	s.mediaCapsCache.inflight = nil
	s.mediaCapsCache.mu.Unlock()
}

func (s *Service) mediaCapsConfigFingerprint() string {
	var b strings.Builder
	if s.officialBlocked.Load() {
		b.WriteString("ob=1;")
	} else {
		b.WriteString("ob=0;")
	}
	paths := []string{
		userHoxiModelsPath(),
		s.workspaceHoxiModelsPath(),
		s.mediaRolesFilePath(),
		hoxipaths.EngineAuthPath(),
	}
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		if fi, err := os.Stat(p); err == nil {
			fmt.Fprintf(&b, "%s:%d:%d;", p, fi.ModTime().UnixNano(), fi.Size())
		} else {
			fmt.Fprintf(&b, "%s:-;", p)
		}
	}
	return b.String()
}

// GetMediaCapabilitiesSnapshot returns the local media capabilities snapshot,
// serving from an in-memory TTL + config-fingerprint cache unless forceRefresh
// is true or config/auth/roles have changed. Concurrent cold callers coalesce
// onto the in-flight computation and receive Cached=true once ready.
func (s *Service) GetMediaCapabilitiesSnapshot(forceRefresh bool) MediaCapabilitiesSnapshot {
	if s == nil {
		return MediaCapabilitiesSnapshot{Slots: map[llm.ModelSlot][]llm.SlotModelOption{}}
	}
	now := time.Now()
	fp := s.mediaCapsConfigFingerprint()
	if !forceRefresh {
		s.mediaCapsCache.mu.Lock()
		if s.mediaCapsCache.valid && s.mediaCapsCache.fingerprint == fp && now.Before(s.mediaCapsCache.expiresAt) {
			cp := cloneMediaCapabilitiesSnapshot(s.mediaCapsCache.snapshot)
			cp.Cached = true
			s.mediaCapsCache.mu.Unlock()
			return cp
		}
		if flight := s.mediaCapsCache.inflight; flight != nil {
			s.mediaCapsCache.mu.Unlock()
			<-flight.done
			cp := cloneMediaCapabilitiesSnapshot(flight.snapshot)
			cp.Cached = true
			return cp
		}
		flight := &mediaCapsFlight{done: make(chan struct{})}
		startGen := s.mediaCapsCache.generation
		s.mediaCapsCache.inflight = flight
		s.mediaCapsCache.mu.Unlock()

		snap := s.computeMediaCapabilitiesSnapshot()
		storedFP := s.mediaCapsConfigFingerprint()
		flight.snapshot = cloneMediaCapabilitiesSnapshot(snap)
		s.mediaCapsCache.mu.Lock()
		if s.mediaCapsCache.generation == startGen {
			s.mediaCapsCache.snapshot = cloneMediaCapabilitiesSnapshot(snap)
			s.mediaCapsCache.fingerprint = storedFP
			s.mediaCapsCache.valid = true
			s.mediaCapsCache.expiresAt = time.Now().Add(mediaCapabilitiesCacheTTL)
		}
		if s.mediaCapsCache.inflight == flight {
			s.mediaCapsCache.inflight = nil
		}
		s.mediaCapsCache.mu.Unlock()
		close(flight.done)
		return snap
	}

	s.mediaCapsCache.mu.Lock()
	startGen := s.mediaCapsCache.generation
	s.mediaCapsCache.mu.Unlock()
	snap := s.computeMediaCapabilitiesSnapshot()
	storedFP := s.mediaCapsConfigFingerprint()
	s.mediaCapsCache.mu.Lock()
	if s.mediaCapsCache.generation == startGen {
		s.mediaCapsCache.snapshot = cloneMediaCapabilitiesSnapshot(snap)
		s.mediaCapsCache.fingerprint = storedFP
		s.mediaCapsCache.valid = true
		s.mediaCapsCache.expiresAt = time.Now().Add(mediaCapabilitiesCacheTTL)
	}
	s.mediaCapsCache.mu.Unlock()
	return snap
}

func cloneMediaCapabilitiesSnapshot(in MediaCapabilitiesSnapshot) MediaCapabilitiesSnapshot {
	out := in
	if in.ImageModels != nil {
		out.ImageModels = append([]llm.ImageModelOption(nil), in.ImageModels...)
	}
	if in.VideoModels != nil {
		out.VideoModels = append([]llm.VideoModelOption(nil), in.VideoModels...)
	}
	if in.SpeechModels != nil {
		out.SpeechModels = append([]llm.AudioModelOption(nil), in.SpeechModels...)
	}
	if in.TranscribeModels != nil {
		out.TranscribeModels = append([]llm.AudioModelOption(nil), in.TranscribeModels...)
	}
	out.Slots = make(map[llm.ModelSlot][]llm.SlotModelOption, len(in.Slots))
	for k, list := range in.Slots {
		cp := make([]llm.SlotModelOption, len(list))
		copy(cp, list)
		out.Slots[k] = cp
	}
	return out
}

func (s *Service) fetchOpenCodeLiveProvidersFast() map[string]liveOpenCodeProviderEntry {
	if s == nil || s.openCode == nil || !s.openCode.Available() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), openCodeLiveCatalogTimeout)
	defer cancel()
	var payload struct {
		All []struct {
			ID      string         `json:"id"`
			Key     string         `json:"key"`
			Options map[string]any `json:"options"`
		} `json:"all"`
	}
	if s.openCode.JSON(ctx, http.MethodGet, "/provider", nil, nil, &payload) != nil {
		return nil
	}
	out := make(map[string]liveOpenCodeProviderEntry, len(payload.All))
	for _, p := range payload.All {
		pid := strings.TrimSpace(p.ID)
		if pid == "" {
			continue
		}
		var entry liveOpenCodeProviderEntry
		if optURL, ok := p.Options["baseURL"].(string); ok {
			entry.BaseURL = strings.TrimSpace(optURL)
		}
		if p.Key != "" {
			entry.APIKey = strings.TrimSpace(p.Key)
		} else if optKey, ok := p.Options["apiKey"].(string); ok && optKey != "" {
			entry.APIKey = strings.TrimSpace(optKey)
		}
		if hMap, ok := p.Options["headers"].(map[string]any); ok && len(hMap) > 0 {
			entry.Headers = make(map[string]string, len(hMap))
			for hk, hv := range hMap {
				if vs, ok := hv.(string); ok && strings.TrimSpace(hk) != "" && strings.TrimSpace(vs) != "" {
					entry.Headers[strings.TrimSpace(hk)] = strings.TrimSpace(vs)
				}
			}
		}
		out[pid] = entry
	}
	return out
}

func (s *Service) resolveFastLocalMediaProvider(
	pid string,
	pObj map[string]interface{},
	disabled map[string]bool,
	authIDs map[string]bool,
	liveProviders map[string]liveOpenCodeProviderEntry,
) (fastMediaProviderInfo, bool) {
	pid = strings.TrimSpace(pid)
	if pid == "" || pid == AutoProviderID || pid == "opencode" || pid == "opencode-go" {
		return fastMediaProviderInfo{}, false
	}
	if pid == officialProviderID && s.officialBlocked.Load() {
		return fastMediaProviderInfo{}, false
	}
	if disabled[pid] || s.accountProviderBlocked(pid) {
		return fastMediaProviderInfo{}, false
	}

	var configuredBaseURL, explicitAPIKey, configuredNPM string
	headers := map[string]string{}
	if pObj != nil {
		if n, ok := pObj["npm"].(string); ok {
			configuredNPM = strings.TrimSpace(n)
		}
		if opts, ok := pObj["options"].(map[string]interface{}); ok {
			if u, ok := opts["baseURL"].(string); ok {
				configuredBaseURL = strings.TrimSpace(s.localizeBridgeURL(u))
			}
			if k, ok := opts["apiKey"].(string); ok && k != "" && k != "********" && !agentcli.IsBlockedConsumerOAuthToken(k) {
				explicitAPIKey = strings.TrimSpace(k)
			}
			if hMap, ok := opts["headers"].(map[string]interface{}); ok {
				for hk, hv := range hMap {
					if vs, ok := hv.(string); ok && !isBlockedConsumerOAuthHeaderValue(hk, vs) {
						headers[hk] = vs
					}
				}
			}
		}
	}

	// OpenAI Codex ChatGPT OAuth backend is never usable for local media endpoints;
	// skip without triggering network OAuth refresh or spawning `codex --version`.
	if isOpenAICodexProviderID(pid) && explicitAPIKey == "" && s.hasActiveCodexOAuthEntry(pid) {
		if configuredBaseURL == "" || isDefaultOpenAIBaseURL(configuredBaseURL) || isCodexChatGPTBackendURL(configuredBaseURL) {
			return fastMediaProviderInfo{}, false
		}
	}

	live := liveProviders[pid]
	baseURL := configuredBaseURL
	if baseURL == "" && live.BaseURL != "" {
		baseURL = strings.TrimSpace(s.localizeBridgeURL(live.BaseURL))
	}
	if baseURL == "" {
		baseURL = defaultProviderBaseURLs[pid]
	}
	if !isHTTPEndpoint(baseURL) || isCodexChatGPTBackendURL(baseURL) {
		return fastMediaProviderInfo{}, false
	}

	npm := configuredNPM
	if npm == "" && live.NPM != "" {
		npm = live.NPM
	}
	if npm == "" {
		switch effectiveProviderProtocol(pid, "", baseURL) {
		case "google":
			npm = "@ai-sdk/google"
		case "anthropic":
			npm = "@ai-sdk/anthropic"
		}
	}

	apiKey := explicitAPIKey
	if apiKey != "" && !s.isAuthorizedProviderBaseURL(pid, baseURL, configuredBaseURL) {
		apiKey = ""
	}
	if s.isAuthorizedProviderBaseURL(pid, baseURL, configuredBaseURL, live.BaseURL) {
		for hk, hv := range live.Headers {
			if isBlockedConsumerOAuthHeaderValue(hk, hv) {
				continue
			}
			if _, exists := headers[hk]; !exists {
				headers[hk] = hv
			}
		}
		if apiKey == "" && live.APIKey != "" && !agentcli.IsBlockedConsumerOAuthToken(live.APIKey) {
			apiKey = live.APIKey
		}
	}
	if isSyntheticOAuthDummyKey(apiKey) {
		apiKey = ""
	}
	apiKey, headers = sanitizeOutboundProviderAuth(apiKey, headers)

	hasStoredAuth := authIDs[pid] && s.isAuthorizedProviderBaseURL(pid, baseURL, configuredBaseURL, live.BaseURL)
	if apiKey == "" && len(headers) == 0 && !isLoopbackURL(baseURL) && !hasStoredAuth {
		return fastMediaProviderInfo{}, false
	}
	return fastMediaProviderInfo{
		BaseURL:  baseURL,
		NPM:      npm,
		Protocol: effectiveProviderProtocol(pid, npm, baseURL),
	}, true
}

func (s *Service) computeMediaCapabilitiesSnapshot() MediaCapabilitiesSnapshot {
	merged := s.loadOpenCodeImportedProviderMap()
	for k, v := range s.loadHoxiProvidersMap() {
		merged[k] = v
	}
	disabled := s.disabledProvidersSet()
	authIDs := s.unrevokedAuthProviderIDs()
	liveProviders := s.fetchOpenCodeLiveProvidersFast()
	roles := s.LoadMediaRolePrefs()

	allSlots := llm.AllModelSlots()
	type scoredSlotOpt struct {
		opt   llm.SlotModelOption
		score int
	}
	slotBuckets := make(map[llm.ModelSlot][]scoredSlotOpt, len(allSlots))
	slotSeen := make(map[llm.ModelSlot]map[string]bool, len(allSlots))
	for _, slot := range allSlots {
		slotSeen[slot] = make(map[string]bool)
	}

	var transcribeModels []llm.AudioModelOption
	transcribeSeen := make(map[string]bool)
	videoMeta := make(map[string]map[string]interface{})

	for _, pid := range sortedKeys(merged) {
		pObj, ok := merged[pid].(map[string]interface{})
		if !ok {
			continue
		}
		provInfo, usable := s.resolveFastLocalMediaProvider(pid, pObj, disabled, authIDs, liveProviders)
		if !usable {
			continue
		}
		videoAllowed := !unavailableVideoEndpoint(provInfo.BaseURL)

		for _, mapKey := range []string{"models", "mediaModels"} {
			mMap, ok := pObj[mapKey].(map[string]interface{})
			if !ok {
				continue
			}
			for _, mid := range sortedKeys(mMap) {
				mObj, _ := mMap[mid].(map[string]interface{})
				caps := extractModelCapabilitiesFromConfig(mid, mObj)
				name := mid
				mod := ""
				if mObj != nil {
					if n, _ := mObj["name"].(string); strings.TrimSpace(n) != "" {
						name = strings.TrimSpace(n)
					}
					mod, _ = mObj["modality"].(string)
				}
				key := pid + "/" + mid

				for _, slot := range allSlots {
					if slot == llm.ModelSlotVideo {
						if !videoAllowed || strings.EqualFold(mid, "gpt-6.3-astra") {
							continue
						}
					}
					if !llm.MatchesModelSlot(caps, slot) {
						continue
					}
					if slotSeen[slot][key] {
						continue
					}
					slotSeen[slot][key] = true
					if slot == llm.ModelSlotVideo && mObj != nil {
						videoMeta[key] = mObj
					}
					slotBuckets[slot] = append(slotBuckets[slot], scoredSlotOpt{
						opt: llm.SlotModelOption{
							ProviderID:     pid,
							ModelID:        mid,
							Name:           name,
							Modality:       strings.TrimSpace(mod),
							Capabilities:   caps.Capabilities,
							ImageTranslate: caps.ImageTranslate,
							SupportsIn:     caps.Has(llm.CapabilityImageEdit) || caps.Has(llm.CapabilityVision),
						},
						score: scoreModelForSlot(slot, mid),
					})
				}

				isASR := (provInfo.Protocol == "openai" && caps.Has(llm.CapabilityASR)) ||
					(provInfo.Protocol == "google" && (caps.Has(llm.CapabilityChat) || caps.Has(llm.CapabilityASR)))
				if isASR && !transcribeSeen[key] {
					transcribeSeen[key] = true
					transcribeModels = append(transcribeModels, llm.AudioModelOption{
						ProviderID: pid,
						ModelID:    mid,
						Name:       name,
					})
				}
			}
		}

		if pid == "grok-cli" && !slotSeen[llm.ModelSlotImageGenerate]["grok-cli/grok-imagine-image"] {
			slotSeen[llm.ModelSlotImageGenerate]["grok-cli/grok-imagine-image"] = true
			slotBuckets[llm.ModelSlotImageGenerate] = append(slotBuckets[llm.ModelSlotImageGenerate], scoredSlotOpt{
				opt: llm.SlotModelOption{
					ProviderID:   "grok-cli",
					ModelID:      "grok-imagine-image",
					Name:         "Grok Imagine Image (Grok CLI)",
					Capabilities: []llm.ModelCapability{llm.CapabilityImageGenerate},
				},
				score: scoreModelForSlot(llm.ModelSlotImageGenerate, "grok-imagine-image"),
			})
		}
	}

	slotsOut := make(map[llm.ModelSlot][]llm.SlotModelOption, len(allSlots))
	for _, slot := range allSlots {
		bucket := slotBuckets[slot]
		sort.SliceStable(bucket, func(i, j int) bool {
			if bucket[i].score != bucket[j].score {
				return bucket[i].score > bucket[j].score
			}
			if bucket[i].opt.ProviderID != bucket[j].opt.ProviderID {
				return bucket[i].opt.ProviderID < bucket[j].opt.ProviderID
			}
			return bucket[i].opt.ModelID < bucket[j].opt.ModelID
		})
		list := make([]llm.SlotModelOption, len(bucket))
		for i, item := range bucket {
			list[i] = item.opt
		}
		slotsOut[slot] = list
	}

	imgSlots := slotsOut[llm.ModelSlotImageGenerate]
	var imageModels []llm.ImageModelOption
	if len(imgSlots) > 0 {
		imageModels = make([]llm.ImageModelOption, len(imgSlots))
		for i, item := range imgSlots {
			imageModels[i] = llm.ImageModelOption{
				ProviderID:   item.ProviderID,
				ModelID:      item.ModelID,
				Name:         item.Name,
				SupportsIn:   item.SupportsIn,
				Capabilities: item.Capabilities,
			}
		}
	}

	vidSlots := slotsOut[llm.ModelSlotVideo]
	var videoModels []llm.VideoModelOption
	if len(vidSlots) > 0 {
		videoModels = make([]llm.VideoModelOption, len(vidSlots))
		for i, item := range vidSlots {
			mObj := videoMeta[item.ProviderID+"/"+item.ModelID]
			supportsIn := supportsVideoImageInput(item.ModelID) || (mObj != nil && hasImageInputModality(mObj))
			videoModels[i] = llm.VideoModelOption{
				ProviderID: item.ProviderID,
				ModelID:    item.ModelID,
				Name:       item.Name,
				SupportsIn: supportsIn,
			}
		}
	}

	ttsSlots := slotsOut[llm.ModelSlotTTS]
	var speechModels []llm.AudioModelOption
	if len(ttsSlots) > 0 {
		speechModels = make([]llm.AudioModelOption, len(ttsSlots))
		for i, item := range ttsSlots {
			speechModels[i] = llm.AudioModelOption{
				ProviderID: item.ProviderID,
				ModelID:    item.ModelID,
				Name:       item.Name,
			}
		}
	}

	return MediaCapabilitiesSnapshot{
		ImageModels:      imageModels,
		VideoModels:      videoModels,
		SpeechModels:     speechModels,
		TranscribeModels: transcribeModels,
		Slots:            slotsOut,
		Roles:            roles,
		HasASR:           len(transcribeModels) > 0,
		HasEmbedding:     len(slotsOut[llm.ModelSlotEmbedding]) > 0,
		Cached:           false,
		ComputedAt:       time.Now(),
	}
}
