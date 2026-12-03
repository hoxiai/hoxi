package agentcli

import (
	"strconv"
	"strings"

	agentllm "github.com/hoxiai/hoxi-agent/llm"
)

// NormalizeEffortName returns raw as a canonical effort level, or "".
func NormalizeEffortName(raw string) string {
	return agentllm.NormalizeEffortName(raw)
}

// NormalizeEffortList canonicalizes, de-duplicates and orders effort levels.
func NormalizeEffortList(raw []string) []string {
	return agentllm.NormalizeEffortList(raw)
}

// ClampEffortToSupported resolves a requested effort level against a model's supported
// effort levels, choosing the closest available level (breaking ties upward toward deeper reasoning).
func ClampEffortToSupported(requested string, supported []string, defaultEffort string) string {
	return agentllm.ClampEffortToSupported(requested, supported, defaultEffort)
}

// IsOpenAIOSeriesModel reports whether a lowercased model ID belongs to the OpenAI o-series (e.g., o1, o3, o4, o5).
func IsOpenAIOSeriesModel(lowerMID string) bool {
	if len(lowerMID) < 2 || lowerMID[0] != 'o' || lowerMID[1] < '1' || lowerMID[1] > '9' {
		return false
	}
	i := 1
	for i < len(lowerMID) && lowerMID[i] >= '0' && lowerMID[i] <= '9' {
		i++
	}
	return i == len(lowerMID) || lowerMID[i] == '-' || lowerMID[i] == '.' || lowerMID[i] == '_'
}

func majorAfterFamily(slug, family string) int {
	tokens := strings.FieldsFunc(slug, func(r rune) bool {
		return r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r == ' '
	})
	for i, tok := range tokens {
		target := tok
		if strings.HasPrefix(tok, family) && len(tok) > len(family) {
			target = tok[len(family):]
			n := 0
			for j := 0; j < len(target) && target[j] >= '0' && target[j] <= '9'; j++ {
				n = n*10 + int(target[j]-'0')
			}
			if n > 0 {
				return n
			}
		}
		if tok != family {
			continue
		}
		for _, next := range tokens[i+1:] {
			n, digits := 0, 0
			for j := 0; j < len(next) && next[j] >= '0' && next[j] <= '9'; j++ {
				n = n*10 + int(next[j]-'0')
				digits++
			}
			if digits > 0 {
				return n
			}
		}
	}
	return 0
}

// InferVendorEffortSpec returns vendor-level reasoning effort tiers and default effort
// by vendor/protocol family without hardcoding specific model version numbers.
func InferVendorEffortSpec(runtimeOrVendor, modelID string, reasoning bool) (efforts []string, defaultEffort string) {
	if !reasoning {
		return nil, ""
	}
	rv := strings.ToLower(strings.TrimSpace(runtimeOrVendor))
	m := strings.ToLower(strings.TrimSpace(modelID))

	switch {
	case strings.Contains(m, "claude") || rv == RuntimeClaudeCode || strings.Contains(rv, "anthropic"):
		if strings.Contains(m, "haiku") {
			if majorAfterFamily(m, "claude") >= 5 || majorAfterFamily(m, "haiku") >= 5 {
				return []string{"low", "medium", "high", "max"}, "medium"
			}
			return nil, ""
		}
		return []string{"low", "medium", "high", "xhigh", "max"}, "high"

	case rv == RuntimeAntigravity:
		if strings.Contains(m, "oss-") {
			return []string{"medium"}, "medium"
		}
		return []string{"low", "medium", "high"}, "high"

	case strings.Contains(m, "gpt") || strings.Contains(m, "codex") ||
		IsOpenAIOSeriesModel(m) ||
		strings.Contains(rv, "openai") || strings.Contains(rv, "codex"):
		if strings.Contains(m, "oss-") {
			return []string{"medium"}, "medium"
		}
		trimmed := trimISODateSuffix(m)
		gptMajor := majorAfterFamily(trimmed, "gpt")
		supportsXHigh := !IsOpenAIOSeriesModel(trimmed) && (gptMajor >= 6 ||
			strings.Contains(trimmed, "codex-max") ||
			hasGPT5MinorAtLeast2(trimmed))
		if strings.HasSuffix(trimmed, "-pro") && gptMajor >= 5 {
			if gptMajor == 5 && supportsXHigh {
				return []string{"medium", "high", "xhigh"}, "high"
			}
			return []string{"high"}, "high"
		}
		if gptMajor >= 6 {
			return []string{"low", "medium", "high", "xhigh", "max"}, "high"
		}
		if supportsXHigh {
			return []string{"low", "medium", "high", "xhigh"}, "high"
		}
		return []string{"low", "medium", "high"}, "high"

	case rv == RuntimeGeminiCLI || strings.Contains(m, "gemini") || strings.Contains(rv, "google"):
		return []string{"low", "medium", "high", "max"}, "high"

	default:
		return []string{"low", "medium", "high"}, "medium"
	}
}

func trimISODateSuffix(s string) string {
	parts := strings.Split(s, "-")
	if len(parts) < 4 {
		return s
	}
	yStr, mStr, dStr := parts[len(parts)-3], parts[len(parts)-2], parts[len(parts)-1]
	if len(yStr) != 4 || len(mStr) != 2 || len(dStr) != 2 {
		return s
	}
	y, yErr := strconv.Atoi(yStr)
	m, mErr := strconv.Atoi(mStr)
	d, dErr := strconv.Atoi(dStr)
	if yErr != nil || mErr != nil || dErr != nil || y < 2020 || y > 2099 || m < 1 || m > 12 || d < 1 || d > 31 {
		return s
	}
	return strings.Join(parts[:len(parts)-3], "-")
}

func hasGPT5MinorAtLeast2(lowerMID string) bool {
	parts := strings.FieldsFunc(lowerMID, func(r rune) bool {
		return r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r == ' '
	})
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == "gpt" && parts[i+1] == "5" && len(parts[i+2]) == 1 && parts[i+2][0] >= '2' && parts[i+2][0] <= '9' {
			return true
		}
	}
	return false
}
