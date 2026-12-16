package turnstream

import (
	"regexp"
	"strings"

	"github.com/hoxiai/hoxi/internal/llm"
)

const AgyRegionUnavailable = "regionUnavailable"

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

func NewAgyMessageError(name, message string) *MessageError {
	err := newClassifiedMessageError(name, message, 0)
	switch {
	case IsAgyRegionError(message):
		err.Data = &MessageErrorData{Kind: AgyRegionUnavailable, Message: message}
	case IsAgyEffortError(message):
		err.Data = &MessageErrorData{Kind: "unsupportedEffort", Message: message}
	case strings.Contains(strings.ToLower(message), "resource_exhausted") && !llm.IsPermanentTurnError(message):
		err.Data.Kind = string(llm.FaultKindRateLimit)
		err.Data.IsRetryable = true
	}
	return err
}
