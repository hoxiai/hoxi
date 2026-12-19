package provider

import (
	"strings"

	"github.com/hoxiai/hoxi/internal/llm"
)

func floatFromCostField(m map[string]any, keys ...string) (float64, bool) {
	if m == nil {
		return 0, false
	}
	for _, k := range keys {
		raw, exists := m[k]
		if !exists || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case float64:
			if v >= 0 {
				return v, true
			}
		case int:
			if v >= 0 {
				return float64(v), true
			}
		case int64:
			if v >= 0 {
				return float64(v), true
			}
		}
	}
	return 0, false
}

// resolveModelPricing resolves USD-per-1M-token rates from explicit model
// configuration first, falling back to public standard rates for known model
// families while keeping local/free endpoints at zero.
func resolveModelPricing(providerID, modelID, baseURL string, modelCfg map[string]any) llm.ModelPricing {
	pid := strings.ToLower(strings.TrimSpace(providerID))
	if modelCfg != nil {
		if costMap, ok := modelCfg["cost"].(map[string]any); ok && len(costMap) > 0 {
			inRate, hasIn := floatFromCostField(costMap, "input")
			outRate, hasOut := floatFromCostField(costMap, "output")
			reasonRate, _ := floatFromCostField(costMap, "reasoning")
			cacheRead, hasCR := floatFromCostField(costMap, "cache_read", "cacheRead")
			cacheWrite, hasCW := floatFromCostField(costMap, "cache_write", "cacheWrite")
			if (hasIn && inRate > 0) || (hasOut && outRate > 0) {
				p := llm.ModelPricing{
					InputPerM:      inRate,
					OutputPerM:     outRate,
					ReasoningPerM:  reasonRate,
					CacheReadPerM:  cacheRead,
					CacheWritePerM: cacheWrite,
				}
				if !hasCR && inRate > 0 {
					p.CacheReadPerM = defaultCacheReadMultiplier(pid, modelID) * inRate
				}
				if !hasCW && inRate > 0 {
					p.CacheWritePerM = defaultCacheWriteMultiplier(pid, modelID) * inRate
				}
				return p
			}
			if (pid == "opencode" || pid == "opencode-go" || pid == "ollama") && hasIn && inRate == 0 {
				return llm.ModelPricing{}
			}
		}
	}

	if pid == "ollama" || pid == "opencode" || pid == "opencode-go" {
		return llm.ModelPricing{}
	}
	if isLoopbackURL(baseURL) && pid != "grok-cli" {
		return llm.ModelPricing{}
	}

	canon := canonicalModelID(modelID)
	if known, ok := knownModelPricing(canon); ok {
		return known
	}
	return llm.ModelPricing{}
}

func defaultCacheReadMultiplier(providerID, modelID string) float64 {
	canon := canonicalModelID(modelID)
	switch {
	case providerID == "anthropic" || strings.HasPrefix(canon, "claude-"):
		return 0.1
	case providerID == "deepseek" || strings.HasPrefix(canon, "deepseek-"):
		return 0.1
	case providerID == "google" || providerID == "gemini" || strings.HasPrefix(canon, "gemini-"):
		return 0.25
	default:
		return 0.25
	}
}

func defaultCacheWriteMultiplier(providerID, modelID string) float64 {
	canon := canonicalModelID(modelID)
	if providerID == "anthropic" || hasToken(canon, "claude") {
		return 1.25
	}
	return 1.0
}

func knownModelPricing(canon string) (llm.ModelPricing, bool) {
	if canon == "" {
		return llm.ModelPricing{}, false
	}
	switch {
	// Anthropic Claude families (supports vendor-prefixed IDs such as OfficeAce-claude-opus-5-5)
	case hasToken(canon, "claude"):
		switch {
		case hasAnyToken(canon, "fable", "mythos"):
			return llm.ModelPricing{InputPerM: 5.0, OutputPerM: 25.0, CacheReadPerM: 0.50, CacheWritePerM: 6.25}, true
		case hasToken(canon, "opus"):
			tail := canon
			if idx := strings.Index(tail, "claude"); idx >= 0 {
				tail = tail[idx:]
			}
			maj, min, hasVer := parseModelVersion(tail)
			if hasVer && (maj < 4 || (maj == 4 && min < 5)) {
				return llm.ModelPricing{InputPerM: 15.0, OutputPerM: 75.0, CacheReadPerM: 1.50, CacheWritePerM: 18.75}, true
			}
			return llm.ModelPricing{InputPerM: 5.0, OutputPerM: 25.0, CacheReadPerM: 0.50, CacheWritePerM: 6.25}, true
		case hasToken(canon, "haiku"):
			if hasSegmentRun(canon, "3", "5") {
				return llm.ModelPricing{InputPerM: 0.80, OutputPerM: 4.0, CacheReadPerM: 0.08, CacheWritePerM: 1.0}, true
			}
			return llm.ModelPricing{InputPerM: 1.0, OutputPerM: 5.0, CacheReadPerM: 0.10, CacheWritePerM: 1.25}, true
		default:
			return llm.ModelPricing{InputPerM: 3.0, OutputPerM: 15.0, CacheReadPerM: 0.30, CacheWritePerM: 3.75}, true
		}

	// OpenAI GPT-5+ / GPT-6+ / GPT-7+ / GPT-4.1 / GPT-4o / Codex / o-series
	case hasToken(canon, "gpt") || hasToken(canon, "codex") || isOSeriesModel(canon) || hasAnyToken(canon, "astra", "sol"):
		if hasToken(canon, "oss") {
			return llm.ModelPricing{}, false
		}
		gptVer := versionAfter(canon, "gpt")
		switch {
		case hasSegmentRun(canon, "6", "3", "astra"):
			return llm.ModelPricing{InputPerM: 8, OutputPerM: 40, CacheReadPerM: 0.40, CacheWritePerM: 10}, true
		case hasToken(canon, "sol"):
			return llm.ModelPricing{InputPerM: 2.0, OutputPerM: 10.0, CacheReadPerM: 0.10, CacheWritePerM: 2.0}, true
		case gptVer >= 5 && hasToken(canon, "nano"):
			return llm.ModelPricing{InputPerM: 0.05, OutputPerM: 0.40, CacheReadPerM: 0.005, CacheWritePerM: 0.05}, true
		case gptVer >= 5 && hasAnyToken(canon, "mini", "luna"):
			return llm.ModelPricing{InputPerM: 0.25, OutputPerM: 1.0, CacheReadPerM: 0.025, CacheWritePerM: 0.25}, true
		case gptVer >= 6 || hasSegmentRun(canon, "5", "6") || hasToken(canon, "astra"):
			return llm.ModelPricing{InputPerM: 6.0, OutputPerM: 24.0, CacheReadPerM: 0.60, CacheWritePerM: 6.0}, true
		case hasSegmentRun(canon, "5", "5"):
			return llm.ModelPricing{InputPerM: 3.0, OutputPerM: 12.0, CacheReadPerM: 0.30, CacheWritePerM: 3.0}, true
		case gptVer == 5 || hasToken(canon, "codex"):
			return llm.ModelPricing{InputPerM: 1.25, OutputPerM: 10.0, CacheReadPerM: 0.125, CacheWritePerM: 1.25}, true
		case hasSegmentRun(canon, "4", "1") && hasToken(canon, "nano"):
			return llm.ModelPricing{InputPerM: 0.10, OutputPerM: 0.40, CacheReadPerM: 0.025, CacheWritePerM: 0.10}, true
		case hasSegmentRun(canon, "4", "1") && hasToken(canon, "mini"):
			return llm.ModelPricing{InputPerM: 0.40, OutputPerM: 1.60, CacheReadPerM: 0.10, CacheWritePerM: 0.40}, true
		case hasSegmentRun(canon, "4", "1"):
			return llm.ModelPricing{InputPerM: 2.0, OutputPerM: 8.0, CacheReadPerM: 0.50, CacheWritePerM: 2.0}, true
		case hasToken(canon, "4o") && hasToken(canon, "mini"):
			return llm.ModelPricing{InputPerM: 0.15, OutputPerM: 0.60, CacheReadPerM: 0.075, CacheWritePerM: 0.15}, true
		case hasToken(canon, "4o"):
			return llm.ModelPricing{InputPerM: 2.50, OutputPerM: 10.0, CacheReadPerM: 1.25, CacheWritePerM: 2.50}, true
		case isOSeriesModel(canon) && hasToken(canon, "mini"):
			return llm.ModelPricing{InputPerM: 1.10, OutputPerM: 4.40, CacheReadPerM: 0.275, CacheWritePerM: 1.10}, true
		case isOSeriesModel(canon):
			return llm.ModelPricing{InputPerM: 2.0, OutputPerM: 8.0, CacheReadPerM: 0.50, CacheWritePerM: 2.0}, true
		}

	// Google Gemini families
	case hasToken(canon, "gemini"):
		switch {
		case hasAnyToken(canon, "lite", "light") && hasToken(canon, "flash"):
			return llm.ModelPricing{InputPerM: 0.10, OutputPerM: 0.40, CacheReadPerM: 0.025, CacheWritePerM: 0.10}, true
		case hasSegmentRun(canon, "3", "8", "flash"):
			return llm.ModelPricing{InputPerM: 0.75, OutputPerM: 3.75, CacheReadPerM: 0.075, CacheWritePerM: 0.75}, true
		case hasToken(canon, "flash"):
			return llm.ModelPricing{InputPerM: 0.30, OutputPerM: 2.50, CacheReadPerM: 0.075, CacheWritePerM: 0.30}, true
		case hasToken(canon, "neon"):
			return llm.ModelPricing{InputPerM: 3.0, OutputPerM: 15.0, CacheReadPerM: 0.15, CacheWritePerM: 3.0}, true
		case hasAnyToken(canon, "pro", "argon", "carbon", "diamond", "ultra") || versionAfter(canon, "gemini") >= 4:
			return llm.ModelPricing{InputPerM: 1.25, OutputPerM: 10.0, CacheReadPerM: 0.3125, CacheWritePerM: 1.25}, true
		}

	// DeepSeek V3 / V4 / R1
	case hasToken(canon, "deepseek"):
		if hasAnyToken(canon, "reasoner", "r1") || (hasToken(canon, "pro") && !hasToken(canon, "flash")) {
			return llm.ModelPricing{InputPerM: 0.55, OutputPerM: 2.19, CacheReadPerM: 0.14, CacheWritePerM: 0.55}, true
		}
		return llm.ModelPricing{InputPerM: 0.27, OutputPerM: 1.10, CacheReadPerM: 0.07, CacheWritePerM: 0.27}, true

	// Kimi / GLM / Qwen / Grok / MiniMax / Doubao / MiMo / Step
	case hasAnyToken(canon, "kimi", "moonshot"):
		return llm.ModelPricing{InputPerM: 0.60, OutputPerM: 2.50, CacheReadPerM: 0.15, CacheWritePerM: 0.60}, true
	case hasAnyToken(canon, "glm", "codegeex"):
		if hasAnyToken(canon, "air", "flash") {
			return llm.ModelPricing{InputPerM: 0.14, OutputPerM: 0.28, CacheReadPerM: 0.035, CacheWritePerM: 0.14}, true
		}
		return llm.ModelPricing{InputPerM: 0.60, OutputPerM: 2.20, CacheReadPerM: 0.15, CacheWritePerM: 0.60}, true
	case hasToken(canon, "qwen") || hasToken(canon, "qwq") || strings.HasPrefix(canon, "qwen"):
		switch {
		case hasToken(canon, "flash") || hasToken(canon, "turbo"):
			return llm.ModelPricing{InputPerM: 0.15, OutputPerM: 0.47, CacheReadPerM: 0.016, CacheWritePerM: 0.15}, true
		case hasAnyToken(canon, "max", "coder", "qwq"):
			return llm.ModelPricing{InputPerM: 1.20, OutputPerM: 6.0, CacheReadPerM: 0.24, CacheWritePerM: 1.20}, true
		case hasToken(canon, "plus"):
			return llm.ModelPricing{InputPerM: 0.40, OutputPerM: 1.20, CacheReadPerM: 0.10, CacheWritePerM: 0.40}, true
		}
	case hasToken(canon, "grok"):
		if hasAnyToken(canon, "fast", "mini") {
			return llm.ModelPricing{InputPerM: 0.20, OutputPerM: 0.50, CacheReadPerM: 0.05, CacheWritePerM: 0.20}, true
		}
		return llm.ModelPricing{InputPerM: 3.0, OutputPerM: 15.0, CacheReadPerM: 0.75, CacheWritePerM: 3.0}, true
	case hasToken(canon, "minimax"):
		return llm.ModelPricing{InputPerM: 0.30, OutputPerM: 1.20, CacheReadPerM: 0.03, CacheWritePerM: 0.30}, true
	case hasAnyToken(canon, "doubao", "seed"):
		return llm.ModelPricing{InputPerM: 0.30, OutputPerM: 1.20, CacheReadPerM: 0.06, CacheWritePerM: 0.30}, true
	case hasAnyToken(canon, "mimo", "step"):
		return llm.ModelPricing{InputPerM: 0.50, OutputPerM: 2.00, CacheReadPerM: 0.10, CacheWritePerM: 0.50}, true
	}
	return llm.ModelPricing{}, false
}
