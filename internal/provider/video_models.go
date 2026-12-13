package provider

import (
	"net/url"
	"strings"

	"github.com/hoxiai/hoxi/internal/llm"
)

func scoreVideoModelPreference(modelID string) int {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	switch {
	case strings.Contains(lower, "veo-3") || strings.Contains(lower, "veo3"):
		return 100
	case strings.Contains(lower, "sora-2") || strings.Contains(lower, "sora2"):
		return 98
	case strings.Contains(lower, "seedance"):
		return 95
	case strings.Contains(lower, "kling"):
		return 92
	case strings.Contains(lower, "wan2.6") || strings.Contains(lower, "wan2.5") || strings.Contains(lower, "veo-2") || strings.Contains(lower, "veo2"):
		return 90
	case strings.Contains(lower, "sora") || strings.Contains(lower, "wan2") || strings.Contains(lower, "wanx") || strings.Contains(lower, "hailuo"):
		return 85
	case strings.Contains(lower, "runway") || strings.Contains(lower, "luma-") || strings.Contains(lower, "vidu") || strings.Contains(lower, "cogvideo"):
		return 80
	default:
		return 60
	}
}

// OpenAI retired the Videos API on 2026-09-24. Don't blacklist model names:
// an independent compatible provider can still implement the same wire format.
func unavailableVideoEndpoint(baseURL string) bool {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	return err != nil || strings.EqualFold(strings.TrimSuffix(u.Hostname(), "."), "api.openai.com") || isCodexChatGPTBackendURL(baseURL)
}

func (s *Service) usableVideoProvider(pid string) bool {
	baseURL := s.localMediaProviderURL(pid)
	return baseURL != "" && !unavailableVideoEndpoint(baseURL)
}

// Report negotiated native tools separately, never persist them into a model's
// input/output modalities or trust an upstream claim of generation support.
func (s *Service) videoReadModels(configs ...map[string]any) map[string]string {
	const model = "gpt-6.3-astra"
	result := make(map[string]string)
	checked := make(map[string]bool)
	check := func(pid string) {
		if checked[pid] {
			return
		}
		checked[pid] = true
		target := s.ResolveStreamTarget(pid, model)
		if target.ProviderID == pid && llm.SupportsClientVideoRead(target) {
			result[pid] = model
		}
	}
	for _, providers := range configs {
		for pid, entry := range providers {
			if checked[pid] {
				continue
			}
			cfg, _ := entry.(map[string]any)
			models, _ := cfg["models"].(map[string]any)
			if _, ok := models[model]; !ok {
				if len(models) == 0 && s.localMediaProviderURL(pid) != "" {
					check(pid)
				}
				continue
			}
			check(pid)
		}
	}
	for pid, ok := range s.unrevokedAuthProviderIDs() {
		if ok {
			check(pid)
		}
	}
	return result
}

// IsVideoModel reports whether providerID/modelID is a dedicated video generation
// model, checking explicit model metadata first and canonical ID patterns second.
func (s *Service) IsVideoModel(providerID, modelID string) bool {
	mid := strings.TrimSpace(modelID)
	if mid == "" || strings.EqualFold(mid, "gpt-6.3-astra") {
		return false
	}
	mObj := s.lookupConfiguredModelObject(providerID, mid)
	cat, _ := mObj["category"].(string)
	caps := extractModelCapabilitiesFromConfig(mid, mObj)
	if norm := normalizeModelCategory(cat); norm == "chat" || norm == "coding" || caps.Has(llm.CapabilityChat) {
		return false
	}
	return caps.Has(llm.CapabilityVideo)
}

// CanModelGenerateVideo reports whether providerID/modelID itself can natively
// generate videos (either as a dedicated video model or via explicit output.video
// modality metadata).
func (s *Service) CanModelGenerateVideo(providerID, modelID string) bool {
	mid := strings.TrimSpace(modelID)
	if mid == "" || strings.EqualFold(mid, "gpt-6.3-astra") {
		return false
	}
	mObj := s.lookupConfiguredModelObject(providerID, mid)
	// A recognizable ID alone must not authorize billing a provider for a
	// model that was never configured there (or was removed from the slot).
	if mObj == nil || (!extractModelCapabilitiesFromConfig(mid, mObj).Has(llm.CapabilityVideo) && !hasVideoOutputModality(mObj)) {
		return false
	}
	return s.usableVideoProvider(providerID)
}

// ListVideoModels returns all video generation models configured on active,
// credentialed providers in Hoxi / OpenCode config, ordered by capability rank.
// Delegates to the single-source-of-truth ModelSlotVideo index.
func (s *Service) ListVideoModels() []llm.VideoModelOption {
	slotOpts := s.ListModelsBySlot(llm.ModelSlotVideo)
	if len(slotOpts) == 0 {
		return nil
	}
	out := make([]llm.VideoModelOption, len(slotOpts))
	for i, item := range slotOpts {
		mObj := s.lookupConfiguredModelObject(item.ProviderID, item.ModelID)
		supportsIn := supportsVideoImageInput(item.ModelID) || (mObj != nil && hasImageInputModality(mObj))
		out[i] = llm.VideoModelOption{
			ProviderID: item.ProviderID,
			ModelID:    item.ModelID,
			Name:       item.Name,
			SupportsIn: supportsIn,
		}
	}
	return out
}

// ResolveVideoModel selects a concrete video generation provider/model, honoring
// explicit caller hints first and otherwise picking the top configured video model.
func (s *Service) ResolveVideoModel(preferredProviderID, preferredModelID string) (string, string, bool) {
	pid := strings.TrimSpace(preferredProviderID)
	mid := strings.TrimSpace(preferredModelID)
	if pid == "" && strings.Contains(mid, "/") {
		parts := strings.SplitN(mid, "/", 2)
		if strings.TrimSpace(parts[0]) != "" && strings.TrimSpace(parts[1]) != "" {
			if s.isProviderUsableForLocalMedia(parts[0]) {
				pid = strings.TrimSpace(parts[0])
				mid = strings.TrimSpace(parts[1])
			}
		}
	}
	if pid != "" && mid != "" {
		if s.CanModelGenerateVideo(pid, mid) {
			return pid, mid, true
		}
		return "", "", false
	}
	for _, item := range s.ListVideoModels() {
		if (pid == "" || item.ProviderID == pid) && (mid == "" || strings.EqualFold(item.ModelID, mid)) {
			return item.ProviderID, item.ModelID, true
		}
	}
	return "", "", false
}

// ResolveVideoModelForSession performs a 4-step self-check:
//  1. Explicit caller providerID/modelID override ("explicit")
//  2. Active session model's own native video output capability ("session_self")
//  3. User-selected default video model ("role_default")
//  4. Best configured local video generation model ("configured_model", breaking
//     score ties in favor of the active session's provider)
func (s *Service) ResolveVideoModelForSession(
	preferredProviderID, preferredModelID, sessionProviderID, sessionModelID string,
) (string, string, string, bool) {
	if strings.TrimSpace(preferredProviderID) != "" || strings.TrimSpace(preferredModelID) != "" {
		pid, mid, ok := s.ResolveVideoModel(preferredProviderID, preferredModelID)
		if !ok {
			return "", "", "", false
		}
		return pid, mid, "explicit", true
	}
	sessPID := strings.TrimSpace(sessionProviderID)
	sessMID := strings.TrimSpace(sessionModelID)
	if sessPID != "" && sessMID != "" && s.CanModelGenerateVideo(sessPID, sessMID) {
		return sessPID, sessMID, "session_self", true
	}
	if defPID, defMID := splitMediaRoleSpec(s.LoadMediaRolePrefs().VideoModel); defPID != "" && defMID != "" {
		if s.CanModelGenerateVideo(defPID, defMID) {
			return defPID, defMID, "role_default", true
		}
	}
	list := s.ListVideoModels()
	if len(list) == 0 {
		return "", "", "", false
	}
	best := list[0]
	if sessPID != "" && best.ProviderID != sessPID {
		bestScore := scoreVideoModelPreference(best.ModelID)
		for _, item := range list[1:] {
			if scoreVideoModelPreference(item.ModelID) < bestScore {
				break
			}
			if item.ProviderID == sessPID {
				best = item
				break
			}
		}
	}
	return best.ProviderID, best.ModelID, "configured_model", true
}
