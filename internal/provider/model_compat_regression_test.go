package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

func TestAnthropic1MAndVersionlessModelsCompat(t *testing.T) {
	// 1. [1m] suffix must not corrupt major.minor parsing for Claude 4.6 / 4.7.
	v46 := defaultModelVariants("anthropic", "@ai-sdk/anthropic", "claude-opus-4-6[1m]")
	if _, hasXHigh := v46["xhigh"]; hasXHigh {
		t.Fatalf("claude-opus-4-6[1m] must omit xhigh variant, got %+v", v46)
	}
	high46, _ := v46["high"].(map[string]interface{})
	thinking46, _ := high46["thinking"].(map[string]interface{})
	if thinking46["type"] != "adaptive" || high46["effort"] != "high" {
		t.Fatalf("claude-opus-4-6[1m] must use adaptive+effort instead of legacy budgetTokens, got %+v", high46)
	}

	v47 := defaultModelVariants("anthropic", "@ai-sdk/anthropic", "claude-opus-4-7[1m]")
	if xhigh47, _ := v47["xhigh"].(map[string]interface{}); xhigh47["effort"] != "xhigh" {
		t.Fatalf("claude-opus-4-7[1m] must expose xhigh adaptive effort, got %+v", v47)
	}

	vHaiku5 := defaultModelVariants("anthropic", "@ai-sdk/anthropic", "claude-haiku-5-5")
	if _, hasXHigh := vHaiku5["xhigh"]; hasXHigh {
		t.Fatalf("claude-haiku-5-5 must omit xhigh to match effort spec, got %+v", vHaiku5)
	}
	if maxH5, _ := vHaiku5["max"].(map[string]interface{}); maxH5["effort"] != "max" {
		t.Fatalf("claude-haiku-5-5 must include max adaptive effort, got %+v", vHaiku5)
	}

	// 2. Context limits preserve [1m] and versionless fable/mythos 1M/128K windows.
	for _, tc := range []struct {
		model   string
		wantCtx int
		wantOut int
	}{
		{"claude-opus-4-6[1m]", 1_000_000, 64_000},
		{"claude-sonnet-4-5[1m]", 1_000_000, 64_000},
		{"claude-fable", 1_000_000, 128_000},
		{"claude-mythos", 1_000_000, 128_000},
	} {
		lim, ok := knownModelTokenLimit(canonicalModelID(tc.model))
		if !ok || lim.Context != tc.wantCtx || lim.Output != tc.wantOut {
			t.Fatalf("%s: got (%+v, %v), want (%d, %d)", tc.model, lim, ok, tc.wantCtx, tc.wantOut)
		}
	}

	// 3. Sampling parameters forbidden on versionless Claude Fable / Mythos.
	for _, mid := range []string{"claude-fable", "claude-mythos", "claude-opus-5-5"} {
		if !isClaudeSamplingForbiddenModel(mid) {
			t.Fatalf("expected isClaudeSamplingForbiddenModel(%q) == true", mid)
		}
	}
	if isClaudeSamplingForbiddenModel("claude-sonnet-4-6") {
		t.Fatal("claude-sonnet-4-6 must allow sampling parameters")
	}
}

func TestThirdPartyMaxSuffixMediaCategoriesAndFutureOpenAIPromotion(t *testing.T) {
	// Third-party -max models must keep their effort variants.
	for _, mid := range []string{"glm-5-max", "minimax-m2-max", "step-3-max", "mistral-max", "qwen3-max", "gpt-5.1-codex-max"} {
		if hasProxyBakedEffortSuffix(mid) {
			t.Fatalf("real upstream model %q must not be treated as proxy-baked effort suffix", mid)
		}
	}
	// Proxy-baked -max / -high aliases on Claude/GPT/Gemini are still detected.
	for _, mid := range []string{"claude-opus-5-5-max", "gpt-6-max", "gemini-4-max", "glm-5-high"} {
		if !hasProxyBakedEffortSuffix(mid) {
			t.Fatalf("proxy-baked suffix model %q should be detected", mid)
		}
	}

	// Media classification and image scoring parity.
	if got := inferModelCategory("grok-imagine", "", ""); got != "image" {
		t.Fatalf("grok-imagine category = %q, want image", got)
	}
	for _, vid := range []string{"veo4-generate", "wan3-t2v", "grok-imagine-video"} {
		if got := inferModelCategory(vid, "", ""); got != "video" {
			t.Fatalf("%s category = %q, want video", vid, got)
		}
	}
	if !(scoreImageModelPreference("gemini-4-pro-image") > scoreImageModelPreference("gemini-3-pro-image") &&
		scoreImageModelPreference("gemini-3-pro-image") > scoreImageModelPreference("gemini-2.5-flash-image")) {
		t.Fatalf("expected gemini-4 > gemini-3 > gemini-2.5 image scores")
	}

	// Open-ended OpenAI Responses promotion without GPT-7/o4 ceiling.
	for _, mid := range []string{"gpt-8", "gpt-10-pro", "o5", "o5-mini"} {
		if !isOpenAIResponsesPromotableModel(mid) {
			t.Fatalf("expected %q to be promotable to OpenAI Responses API", mid)
		}
	}
	if isOpenAIResponsesPromotableModel("gpt-8-chat") {
		t.Fatal("gpt-8-chat non-reasoning chat model must not promote to Responses API")
	}
}

func TestVendorPrefixedPricingNewModelsAndEconomyTokens(t *testing.T) {
	for _, mid := range []string{
		"OfficeAce-claude-opus-5-5",
		"OfficeAce-claude-fable",
		"claude-mythos",
		"OfficeAce-gpt-7",
		"OfficeAce-o5",
		"subapi-gemini-4-argon",
		"gemini-4-carbon",
		"gemini-4-diamond",
		"kimi-k3",
		"deepseek-v4-pro",
		"minimax-m3",
		"doubao-seed-2",
	} {
		p, ok := knownModelPricing(canonicalModelID(mid))
		if !ok || p.InputPerM <= 0 || p.OutputPerM <= 0 {
			t.Fatalf("expected non-zero pricing for %q (canon=%q), got %+v ok=%v", mid, canonicalModelID(mid), p, ok)
		}
	}
	if p, ok := knownModelPricing(canonicalModelID("route-1/claude-opus-4-8")); !ok || p.InputPerM != 5.0 {
		t.Fatalf("route-1/claude-opus-4-8 pricing = %+v ok=%v, want InputPerM=5.0", p, ok)
	}
	if _, ok := knownModelPricing(canonicalModelID("upstage-solar-pro")); ok {
		t.Fatal("upstage-solar-pro must not match sol pricing")
	}

	// Economy subagent tier recognizes gpt-6-luna and glm-5-air.
	if tier := economySubagentTier("gpt-6-luna", nil); tier != 1 {
		t.Fatalf("gpt-6-luna economy tier = %d, want 1", tier)
	}
	if tier := economySubagentTier("glm-5-air", nil); tier != 1 {
		t.Fatalf("glm-5-air economy tier = %d, want 1", tier)
	}
}

func TestGemini3ASRUsesMinimalThinkingAndOmitsZeroTemperature(t *testing.T) {
	var seenGenCfg map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenGenCfg, _ = body["generationConfig"].(map[string]any)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"hello gemini 3"}]}}]}`))
	}))
	defer srv.Close()

	_, dir := setupIsolatedEnv(t)
	svc := NewService(0, "", dir, nil)
	text, err := svc.transcribeViaGoogleGemini(context.Background(), resolvedAudioTarget{
		ProviderID: "google",
		ModelID:    "gemini-3-flash",
		BaseURL:    srv.URL + "/v1beta",
		APIKey:     "test-key",
		NPM:        "@ai-sdk/google",
	}, llm.AudioTranscribeRequest{
		Filename: "clip.wav",
		Mime:     "audio/wav",
		Data:     []byte("RIFF-fake"),
	}, 10*time.Second)
	if err != nil || text != "hello gemini 3" {
		t.Fatalf("transcribeViaGoogleGemini failed: text=%q err=%v", text, err)
	}
	if _, hasTemp := seenGenCfg["temperature"]; hasTemp {
		t.Fatalf("Gemini 3+ ASR should omit temperature=0, got %+v", seenGenCfg)
	}
	if maxTok, _ := seenGenCfg["maxOutputTokens"].(float64); int(maxTok) < 4096 {
		t.Fatalf("Gemini 3+ ASR maxOutputTokens = %v, want >= 4096", seenGenCfg["maxOutputTokens"])
	}
	tc, _ := seenGenCfg["thinkingConfig"].(map[string]any)
	if tc["thinkingLevel"] != "minimal" {
		t.Fatalf("Gemini 3+ ASR thinkingConfig = %+v, want thinkingLevel=minimal", tc)
	}
}

func TestRelayCodexOAuthChatTranslatesToResponses(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"codex-relay-ok\"}\n\n" +
			"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":12,\"output_tokens\":7}}}\n\n" +
			"data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	SetCodexOAuthBaseURLForTest(upstream.URL + "/backend-api/codex")
	t.Cleanup(func() { SetCodexOAuthBaseURLForTest("") })

	svc, mux := newRelayTestService(t, upstream.URL+"/backend-api/codex")
	_, token, err := svc.CreateRelayKey("codex-chat")
	if err != nil {
		t.Fatal(err)
	}
	rec := doRelayReq(t, mux, http.MethodPost, "/v1/chat/completions", token,
		`{"model":"relay-up/gpt-test","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"ping"}],"reasoning_effort":"high"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("codex relay status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if gotPath != "/backend-api/codex/responses" {
		t.Fatalf("codex relay path = %q, want /backend-api/codex/responses", gotPath)
	}
	if gotBody["stream"] != true || gotBody["store"] != false {
		t.Fatalf("codex relay missing stream:true/store:false: %+v", gotBody)
	}
	if !strings.Contains(rec.Body.String(), "codex-relay-ok") {
		t.Fatalf("codex relay response missing reply text: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"prompt_tokens":12`) || !strings.Contains(rec.Body.String(), `"completion_tokens":7`) {
		t.Fatalf("codex relay response missing SSE usage counts: %s", rec.Body.String())
	}
}
