package gateway

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/hoxiai/hoxi/internal/llm"
)

func buildMediaImageErrorPayload(
	err error,
	providerID, modelID, requestedSize string,
	requestedCount int,
	candidatePool []llm.ImageModelOption,
) map[string]any {
	payload := map[string]any{
		"ok":    false,
		"error": err.Error(),
	}
	if providerID != "" {
		payload["providerID"] = providerID
	}
	if modelID != "" {
		payload["modelID"] = modelID
	}
	normSize := strings.ToUpper(strings.TrimSpace(requestedSize))
	if normSize == "" {
		normSize = "1K"
	}
	payload["requestedSize"] = normSize
	if requestedCount > 0 {
		payload["requestedCount"] = requestedCount
	}

	var quotaErr *llm.MediaQuotaError
	lowerMsg := strings.ToLower(err.Error())
	isQuota := errors.As(err, &quotaErr) ||
		strings.Contains(lowerMsg, "http 402") ||
		strings.Contains(lowerMsg, "insufficient balance") ||
		strings.Contains(lowerMsg, "insufficient_balance") ||
		strings.Contains(lowerMsg, "insufficient credit")
	if !isQuota {
		return payload
	}

	httpStatus := http.StatusPaymentRequired
	errCode := "insufficient_balance"
	if quotaErr != nil {
		if quotaErr.StatusCode > 0 {
			httpStatus = quotaErr.StatusCode
		}
		if quotaErr.Code != "" {
			errCode = quotaErr.Code
		}
		if quotaErr.Balance != nil {
			payload["balance"] = *quotaErr.Balance
		}
		if quotaErr.EstimatedCost != nil {
			payload["estimatedCost"] = *quotaErr.EstimatedCost
		}
		if quotaErr.Currency != "" {
			payload["currency"] = quotaErr.Currency
		}
		if quotaErr.Tier != "" {
			payload["tier"] = quotaErr.Tier
		}
	}
	payload["httpStatus"] = httpStatus
	payload["errorCode"] = errCode

	var alts []string
	seen := map[string]bool{providerID + "/" + modelID: true}
	for _, opt := range candidatePool {
		id := strings.TrimSpace(opt.ProviderID) + "/" + strings.TrimSpace(opt.ModelID)
		if opt.ProviderID == "" || opt.ModelID == "" || seen[id] {
			continue
		}
		seen[id] = true
		alts = append(alts, id)
	}
	if len(alts) > 0 {
		payload["alternativeModels"] = alts
	}

	var hints []string
	if normSize == "2K" || normSize == "4K" {
		payload["suggestedSize"] = "1K"
		hints = append(hints, fmt.Sprintf("resolution tier %s may exceed remaining balance or require a higher plan tier even when 1K succeeds; retry with --size 1K", normSize))
	}
	if requestedCount > 1 {
		hints = append(hints, "reduce --count to 1")
	}
	if len(alts) > 0 {
		hints = append(hints, "or switch model with --model "+alts[0])
	} else {
		hints = append(hints, "or top up the provider account / configure another image model in Settings -> Providers")
	}
	payload["fallbackHint"] = strings.Join(hints, "; ")
	return payload
}
