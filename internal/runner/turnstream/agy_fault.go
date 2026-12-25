package turnstream

import (
	"regexp"
	"strings"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/llm"
)

const (
	AgyRegionUnavailable       = "regionUnavailable"
	AgyModelCatalogUnavailable = "modelCatalogUnavailable"
)

const agyModelNotRecognizedMarker = "is not recognized as a known model or custom model in settings"

var agyLocationCode = regexp.MustCompile(`(?:^|[^a-z0-9_])location_not_eligible(?:$|[^a-z0-9_])`)

// Match only Google eligibility errors on the actual agy transport. Generic
// FAILED_PRECONDITION, 400 and 403 include unrelated validation/auth errors.
func IsAgyRegionError(message string) bool {
	m := strings.ToLower(message)
	return strings.Contains(m, "user location is not supported for the api use") ||
		strings.Contains(m, "your location is not eligible for this service") || agyLocationCode.MatchString(m)
}

func IsAgyEffortError(message string) bool {
	return strings.Contains(strings.ToLower(message), "--effort is not supported for model")
}

// IsAgyModelNotRecognizedError matches agy's model resolution error when the
// requested slug is absent from its local/static settings—most often because
// agy timed out fetching its remote dynamic model catalog at startup.
func IsAgyModelNotRecognizedError(message string) bool {
	m := strings.ToLower(strings.TrimSpace(message))
	if m == "" || IsAgyRegionError(m) || IsAgyEffortError(m) || llm.IsPermanentTurnError(m) {
		return false
	}
	return strings.Contains(m, agyModelNotRecognizedMarker)
}

// ExtractAgyUnrecognizedModel extracts the rejected model slug from agy's
// "model <slug> is not recognized as a known model or custom model in settings"
// message, falling back to `--model "<slug>"` when present.
func ExtractAgyUnrecognizedModel(message string) string {
	lower := strings.ToLower(message)
	const suffix = " " + agyModelNotRecognizedMarker
	if idx := strings.Index(lower, suffix); idx > 0 {
		prefix := strings.TrimSpace(message[:idx])
		if sp := strings.LastIndexAny(prefix, " \t\r\n:"); sp >= 0 {
			prefix = strings.TrimSpace(prefix[sp+1:])
		}
		prefix = strings.Trim(prefix, `"'`)
		if prefix != "" && !strings.EqualFold(prefix, "model") {
			return prefix
		}
	}
	if idx := strings.Index(lower, `--model "`); idx >= 0 {
		rest := message[idx+len(`--model "`):]
		if end := strings.IndexByte(rest, '"'); end > 0 {
			return strings.TrimSpace(rest[:end])
		}
	}
	return ""
}

// IsKnownAgyModelSlug reports whether slug is currently present in the
// locally discovered `agy models` catalog cache.
func IsKnownAgyModelSlug(slug string) bool {
	target := strings.TrimSpace(slug)
	if target == "" {
		return false
	}
	for _, known := range agentcli.CachedAgyCLISlugs() {
		if strings.EqualFold(strings.TrimSpace(known), target) {
			return true
		}
	}
	return false
}

func NewAgyMessageError(name, message string) *MessageError {
	err := newClassifiedMessageError(name, message, 0)
	switch {
	case IsAgyRegionError(message):
		err.Data = &MessageErrorData{Kind: AgyRegionUnavailable, Message: message}
	case IsAgyEffortError(message):
		err.Data = &MessageErrorData{Kind: "unsupportedEffort", Message: message}
	case IsAgyModelNotRecognizedError(message):
		err.Data = &MessageErrorData{Kind: AgyModelCatalogUnavailable, IsRetryable: true, Message: message}
	case strings.Contains(strings.ToLower(message), "resource_exhausted") && !llm.IsPermanentTurnError(message):
		err.Data.Kind = string(llm.FaultKindRateLimit)
		err.Data.IsRetryable = true
	}
	return err
}
