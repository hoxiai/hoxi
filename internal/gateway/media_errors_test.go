package gateway

import (
	"testing"

	"github.com/hoxiai/hoxi/internal/llm"
)

func TestBuildMediaImageErrorPayload402StructuredFields(t *testing.T) {
	bal := 0.08
	cost := 0.15
	err := &llm.MediaQuotaError{
		StatusCode:    402,
		Code:          "insufficient_balance",
		Message:       "HTTP 402: Insufficient balance (balance: 0.08 USD, estimated cost: 0.15 USD)",
		Currency:      "USD",
		Tier:          "2K",
		Balance:       &bal,
		EstimatedCost: &cost,
	}
	pool := []llm.ImageModelOption{
		{ProviderID: "prov-a", ModelID: "img-pro"},
		{ProviderID: "prov-b", ModelID: "img-lite"},
	}
	got := buildMediaImageErrorPayload(err, "prov-a", "img-pro", "2K", 1, pool)
	if got["ok"] != false || got["httpStatus"] != 402 || got["errorCode"] != "insufficient_balance" {
		t.Fatalf("unexpected 402 payload: %+v", got)
	}
	if got["suggestedSize"] != "1K" || got["balance"] != 0.08 || got["estimatedCost"] != 0.15 {
		t.Fatalf("missing structured balance/tier fields: %+v", got)
	}
	alts, _ := got["alternativeModels"].([]string)
	if len(alts) != 1 || alts[0] != "prov-b/img-lite" {
		t.Fatalf("expected alternativeModels=[prov-b/img-lite], got %+v", got["alternativeModels"])
	}
}
