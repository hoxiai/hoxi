package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRunImageCommandFormats402BalanceAndTierGuidance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			w.WriteHeader(http.StatusOK)
		case "/api/hoxi/bootstrap":
			_ = json.NewEncoder(w).Encode(map[string]any{"gatewayToken": ""})
		case "/api/hoxi/media/image":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":                false,
				"error":             "HTTP 402: Insufficient balance (balance: 0.08 USD, estimated cost: 0.15 USD)",
				"errorCode":         "insufficient_balance",
				"httpStatus":        402,
				"providerID":        "demo-cloud",
				"modelID":           "gemini-image-pro",
				"requestedSize":     "2K",
				"requestedCount":    1,
				"balance":           0.08,
				"estimatedCost":     0.15,
				"currency":          "USD",
				"suggestedSize":     "1K",
				"alternativeModels": []string{"backup-prov/flux-schnell"},
				"fallbackHint":      "resolution tier 2K may exceed remaining balance or require a higher plan tier even when 1K succeeds; retry with --size 1K; or switch model with --model backup-prov/flux-schnell",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := runImageCommand(
		context.Background(),
		[]string{"generate", "minimal studio hero banner", "--size", "2K", "--address", srv.URL},
		t.TempDir(),
		srv.URL,
		nil,
		&stdout,
		&stderr,
	)
	if code != 1 {
		t.Fatalf("expected exit code 1 on HTTP 402, got %d (stderr=%s)", code, stderr.String())
	}
	out := stderr.String()
	for _, want := range []string{
		"HTTP 402",
		"demo-cloud/gemini-image-pro",
		"size=2K",
		"remaining balance=0.08 USD",
		"estimated cost=0.15 USD",
		"--size 1K",
		"backup-prov/flux-schnell",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected 402 diagnostic to contain %q, got:\n%s", want, out)
		}
	}
}

func TestRunImageCommandFormatsOpaque402TierHint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			w.WriteHeader(http.StatusOK)
		case "/api/hoxi/bootstrap":
			_ = json.NewEncoder(w).Encode(map[string]any{"gatewayToken": ""})
		case "/api/hoxi/media/image":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":            false,
				"error":         "HTTP 402: Insufficient balance",
				"errorCode":     "insufficient_balance",
				"httpStatus":    402,
				"providerID":    "demo-cloud",
				"modelID":       "gemini-image-pro",
				"requestedSize": "2K",
				"suggestedSize": "1K",
				"fallbackHint":  "resolution tier 2K may exceed remaining balance or require a higher plan tier even when 1K succeeds; retry with --size 1K",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := runImageCommand(
		context.Background(),
		[]string{"generate", "hero shot", "--size", "2K", "--address", srv.URL},
		t.TempDir(),
		srv.URL,
		nil,
		&stdout,
		&stderr,
	)
	if code != 1 {
		t.Fatalf("expected exit code 1, got %d", code)
	}
	if !strings.Contains(stderr.String(), "upstream gateway did not include numeric balance") || !strings.Contains(stderr.String(), "--size 1K") {
		t.Fatalf("expected clear opaque-402 tier explanation & --size 1K hint, got:\n%s", stderr.String())
	}
}
