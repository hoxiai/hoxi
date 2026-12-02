package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/llm"
)

func TestOpenAISDKMultiModelGatewayProtocolRouting(t *testing.T) {
	_, workspace := setupIsolatedEnv(t)
	cfgPath := filepath.Join(workspace, ".hoxi", "models.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"provider":{
		"ainode-pro":{"npm":"@ai-sdk/openai","options":{"baseURL":"https://api.ainode.run/v1","apiKey":"sk-ainode"},"models":{
			"gpt-6.2-sol":{},
			"gpt-5.4-codex":{},
			"o4-mini":{},
			"gemini-4-neon-xhigh":{},
			"grok-4.7":{},
			"deepseek-flash":{},
			"qwen3-coder-plus":{},
			"glm-4.6":{},
			"kimi-k2":{},
			"minimax-m2":{},
			"llama-3.3-70b":{},
			"mistral-large":{},
			"openai/gpt-oss-120b":{},
			"claude-opus-4-6":{},
			"claude-opus-4-6-high":{}
		}},
		"official-openai":{"npm":"@ai-sdk/openai","options":{"baseURL":"https://api.openai.com/v1","apiKey":"sk-oa"},"models":{
			"gpt-5":{},
			"gemini-custom-alias":{}
		}},
		"explicit-responses":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"https://proxy.example/v1/responses","apiKey":"sk-p"},"models":{
			"gemini-4-neon-xhigh":{}
		}},
		"openrouter-oai":{"npm":"@ai-sdk/openai","options":{"baseURL":"https://openrouter.ai/api/v1","apiKey":"sk-or"},"models":{
			"anthropic/claude-opus-4-6":{},
			"google/gemini-2.5-pro":{}
		}}
	}}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	svc := NewService(0, "", workspace, nil)

	// OpenAI-family models on an @ai-sdk/openai multi-model gateway stay on /v1/responses.
	for _, mid := range []string{"gpt-6.2-sol", "gpt-5.4-codex", "o4-mini"} {
		got := svc.ResolveStreamTarget("ainode-pro", mid)
		if got.Protocol != llm.ProtocolOpenAIResponses {
			t.Fatalf("expected ainode-pro/%s -> ProtocolOpenAIResponses, got %+v", mid, got)
		}
	}

	// Non-OpenAI model families must route to /v1/chat/completions (ProtocolOpenAI).
	for _, mid := range []string{
		"gemini-4-neon-xhigh",
		"grok-4.7",
		"deepseek-flash",
		"qwen3-coder-plus",
		"glm-4.6",
		"kimi-k2",
		"minimax-m2",
		"llama-3.3-70b",
		"mistral-large",
		"openai/gpt-oss-120b",
	} {
		got := svc.ResolveStreamTarget("ainode-pro", mid)
		if got.Protocol != llm.ProtocolOpenAI || got.FallbackOpenAI {
			t.Fatalf("expected ainode-pro/%s -> ProtocolOpenAI without fallback, got %+v", mid, got)
		}
	}

	// Claude models on a promotable gateway promote to Anthropic /v1/messages with OpenAI fallback.
	claudeTarget := svc.ResolveStreamTarget("ainode-pro", "claude-opus-4-6")
	if claudeTarget.Protocol != llm.ProtocolAnthropic || !claudeTarget.FallbackOpenAI {
		t.Fatalf("expected ainode-pro/claude-opus-4-6 -> ProtocolAnthropic with FallbackOpenAI, got %+v", claudeTarget)
	}
	if len(claudeTarget.Variants) == 0 {
		t.Fatalf("expected promoted claude-opus-4-6 to receive Anthropic thinking variants")
	}
	claudeBaked := svc.ResolveStreamTarget("ainode-pro", "claude-opus-4-6-high")
	if claudeBaked.Protocol != llm.ProtocolAnthropic || !claudeBaked.FallbackOpenAI || len(claudeBaked.Variants) != 0 {
		t.Fatalf("expected baked-effort Claude on ainode-pro to promote without conflicting variants, got %+v", claudeBaked)
	}

	// Unconditional Responses cases: official OpenAI host, explicit /responses URL, Codex ChatGPT backend.
	if got := svc.ResolveStreamTarget("official-openai", "gemini-custom-alias"); got.Protocol != llm.ProtocolOpenAIResponses {
		t.Fatalf("expected official OpenAI host to stay ProtocolOpenAIResponses unconditionally, got %+v", got)
	}
	if got := svc.ResolveStreamTarget("explicit-responses", "gemini-4-neon-xhigh"); got.Protocol != llm.ProtocolOpenAIResponses {
		t.Fatalf("expected explicit /responses baseURL to stay ProtocolOpenAIResponses unconditionally, got %+v", got)
	}
	if !isOpenAIResponsesProtocol("@ai-sdk/openai-compatible", "https://chatgpt.com/backend-api/codex", "gemini-4-neon-xhigh") {
		t.Fatal("expected Codex ChatGPT backend URL to stay OpenAI Responses unconditionally")
	}

	// OpenRouter is OpenAI-only chat host: Claude & Gemini must stay ProtocolOpenAI even under @ai-sdk/openai.
	for _, mid := range []string{"anthropic/claude-opus-4-6", "google/gemini-2.5-pro"} {
		got := svc.ResolveStreamTarget("openrouter-oai", mid)
		if got.Protocol != llm.ProtocolOpenAI || got.FallbackOpenAI {
			t.Fatalf("expected openrouter-oai/%s -> ProtocolOpenAI, got %+v", mid, got)
		}
	}
}

func TestOpenAISDKMultiModelGatewaySimpleCompletionRouting(t *testing.T) {
	var seen []string
	baseOrigin := newMemPipeServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		seen = append(seen, r.URL.Path+"|"+model)
		switch r.URL.Path {
		case "/v1/responses":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": []map[string]any{
					{"type": "message", "content": []map[string]any{{"type": "output_text", "text": "responses-ok"}}},
				},
			})
		case "/v1/chat/completions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "chat-ok"}}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	_, workspace := setupIsolatedEnv(t)
	cfgPath := filepath.Join(workspace, ".hoxi", "models.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"provider":{"gw":{"npm":"@ai-sdk/openai","options":{"baseURL":"` + baseOrigin + `/v1","apiKey":"sk-gw"},"models":{"gpt-6.2-sol":{},"gemini-4-neon-xhigh":{},"deepseek-flash":{}}}}}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	svc := NewService(0, "", workspace, nil)
	outGPT, err := svc.Complete(context.Background(), svc.Resolve("gw", "gpt-6.2-sol", "", ""), llm.Request{Prompt: "hi", MaxTokens: 32})
	if err != nil || outGPT != "responses-ok" {
		t.Fatalf("gpt-6.2-sol Complete = (%q, %v), want responses-ok", outGPT, err)
	}
	outGem, err := svc.Complete(context.Background(), svc.Resolve("gw", "gemini-4-neon-xhigh", "", ""), llm.Request{Prompt: "hi", MaxTokens: 32, ReasoningEffort: "none"})
	if err != nil || outGem != "chat-ok" {
		t.Fatalf("gemini-4-neon-xhigh Complete = (%q, %v), want chat-ok", outGem, err)
	}
	outDS, err := svc.Complete(context.Background(), svc.Resolve("gw", "deepseek-flash", "", ""), llm.Request{Prompt: "hi", MaxTokens: 32, ReasoningEffort: "none"})
	if err != nil || outDS != "chat-ok" {
		t.Fatalf("deepseek-flash Complete = (%q, %v), want chat-ok", outDS, err)
	}
	want := []string{
		"/v1/responses|gpt-6.2-sol",
		"/v1/chat/completions|gemini-4-neon-xhigh",
		"/v1/chat/completions|deepseek-flash",
	}
	if strings.Join(seen, ",") != strings.Join(want, ",") {
		t.Fatalf("unexpected simple completion routes: got %v, want %v", seen, want)
	}
}

func TestOpenStreamSendsGrokConvIDHeaderOnThirdPartyGateways(t *testing.T) {
	_, workspace := setupIsolatedEnv(t)
	cfgPath := filepath.Join(workspace, ".hoxi", "models.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"provider":{
		"ainode-pro":{"npm":"@ai-sdk/openai","options":{"baseURL":"https://api.ainode.run/v1","apiKey":"sk-ainode"},"models":{
			"grok-4.7":{},
			"x-ai/grok-4":{},
			"gemini-4-neon-xhigh":{}
		}},
		"official-openai":{"npm":"@ai-sdk/openai","options":{"baseURL":"https://api.openai.com/v1","apiKey":"sk-oa"},"models":{
			"grok-4":{}
		}},
		"official-anthropic":{"npm":"@ai-sdk/anthropic","options":{"baseURL":"https://api.anthropic.com","apiKey":"sk-ant"},"models":{
			"grok-4":{}
		}},
		"official-google":{"npm":"@ai-sdk/google","options":{"baseURL":"https://generativelanguage.googleapis.com/v1beta","apiKey":"sk-goog"},"models":{
			"grok-4":{}
		}},
		"codex-direct":{"npm":"@ai-sdk/openai","options":{"baseURL":"https://chatgpt.com/backend-api/codex","apiKey":"sk-codex"},"models":{
			"grok-4":{}
		}}
	}}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	var gotHeaders http.Header
	SetStreamTransportForTest(headerCaptureTransport(func(r *http.Request) (*http.Response, error) {
		gotHeaders = r.Header.Clone()
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader("data: [DONE]\n\n")),
		}, nil
	}))
	defer SetStreamTransportForTest(nil)

	svc := NewService(0, "", workspace, nil)

	// Positive: Grok models through a third-party gateway send x-grok-conv-id.
	for _, mid := range []string{"grok-4.7", "x-ai/grok-4"} {
		target := svc.ResolveStreamTarget("ainode-pro", mid)
		resp, err := svc.OpenStream(context.Background(), llm.StreamHTTPRequest{
			Target:    target,
			SessionID: "ses_grok_gw_1",
			Body:      []byte(`{"model":"` + mid + `"}`),
		})
		if err != nil {
			t.Fatalf("OpenStream ainode-pro/%s failed: %v", mid, err)
		}
		_ = resp.Body.Close()
		if got := gotHeaders.Get("x-grok-conv-id"); got != "ses_grok_gw_1" {
			t.Fatalf("expected x-grok-conv-id=ses_grok_gw_1 for ainode-pro/%s, got %q", mid, got)
		}
	}

	// Negative 1: Empty SessionID must not emit x-grok-conv-id.
	grokTarget := svc.ResolveStreamTarget("ainode-pro", "grok-4.7")
	resp, err := svc.OpenStream(context.Background(), llm.StreamHTTPRequest{
		Target: grokTarget,
		Body:   []byte(`{"model":"grok-4.7"}`),
	})
	if err != nil {
		t.Fatalf("OpenStream empty sid failed: %v", err)
	}
	_ = resp.Body.Close()
	if got := gotHeaders.Get("x-grok-conv-id"); got != "" {
		t.Fatalf("expected no x-grok-conv-id when SessionID empty, got %q", got)
	}

	// Negative 2: Non-Grok model on third-party gateway must not emit x-grok-conv-id.
	gemTarget := svc.ResolveStreamTarget("ainode-pro", "gemini-4-neon-xhigh")
	resp, err = svc.OpenStream(context.Background(), llm.StreamHTTPRequest{
		Target:    gemTarget,
		SessionID: "ses_gem_gw_1",
		Body:      []byte(`{"model":"gemini-4-neon-xhigh"}`),
	})
	if err != nil {
		t.Fatalf("OpenStream gemini failed: %v", err)
	}
	_ = resp.Body.Close()
	if got := gotHeaders.Get("x-grok-conv-id"); got != "" {
		t.Fatalf("expected no x-grok-conv-id for non-Grok model on gateway, got %q", got)
	}

	// Negative 3: Official OpenAI/Anthropic/Google/Codex hosts must never receive x-grok-conv-id.
	for _, pid := range []string{"official-openai", "official-anthropic", "official-google", "codex-direct"} {
		target := svc.ResolveStreamTarget(pid, "grok-4")
		resp, err := svc.OpenStream(context.Background(), llm.StreamHTTPRequest{
			Target:    target,
			SessionID: "ses_official_1",
			Body:      []byte(`{"model":"grok-4"}`),
		})
		if err != nil {
			t.Fatalf("OpenStream %s failed: %v", pid, err)
		}
		_ = resp.Body.Close()
		if got := gotHeaders.Get("x-grok-conv-id"); got != "" {
			t.Fatalf("expected no x-grok-conv-id on %s, got %q", pid, got)
		}
	}
}

func TestFlatPricingAINodeNoLongContextCliffDefaultsAndOverrides(t *testing.T) {
	_, workspace := setupIsolatedEnv(t)
	cfgPath := filepath.Join(workspace, ".hoxi", "models.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"provider":{
		"ainode-default":{"npm":"@ai-sdk/openai","options":{"baseURL":"https://api.ainode.run/v1","apiKey":"sk-1"},"models":{
			"gemini-4-neon-xhigh":{},
			"claude-opus-4-6":{"options":{"noLongContextCliff":false}}
		}},
		"ainode-optout":{"npm":"@ai-sdk/openai","options":{"baseURL":"https://api.ainode.run/v1","apiKey":"sk-2","noLongContextCliff":false},"models":{
			"gemini-4-neon-xhigh":{},
			"gemini-4-flat":{"options":{"noLongContextCliff":true}}
		}},
		"spoofed-host":{"npm":"@ai-sdk/openai","options":{"baseURL":"https://api.ainode.run.evil.com/v1","apiKey":"sk-3"},"models":{
			"gemini-4-neon-xhigh":{}
		}},
		"google":{"npm":"@ai-sdk/google","options":{"baseURL":"https://generativelanguage.googleapis.com/v1beta","apiKey":"sk-g"},"models":{
			"gemini-2.5-pro":{}
		}},
		"anthropic":{"npm":"@ai-sdk/anthropic","options":{"baseURL":"https://api.anthropic.com","apiKey":"sk-a"},"models":{
			"claude-sonnet-4-6":{}
		}}
	}}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	svc := NewService(0, "", workspace, nil)

	if got := svc.ResolveStreamTarget("ainode-default", "gemini-4-neon-xhigh"); !got.NoLongContextCliff {
		t.Fatalf("expected api.ainode.run to default NoLongContextCliff=true, got %+v", got)
	}
	if got := svc.ResolveStreamTarget("ainode-default", "claude-opus-4-6"); got.NoLongContextCliff {
		t.Fatalf("expected explicit model noLongContextCliff=false override to win on api.ainode.run, got %+v", got)
	}
	if got := svc.ResolveStreamTarget("ainode-optout", "gemini-4-neon-xhigh"); got.NoLongContextCliff {
		t.Fatalf("expected explicit provider noLongContextCliff=false override to win on api.ainode.run, got %+v", got)
	}
	if got := svc.ResolveStreamTarget("ainode-optout", "gemini-4-flat"); !got.NoLongContextCliff {
		t.Fatalf("expected explicit model noLongContextCliff=true override to win over provider false, got %+v", got)
	}
	if got := svc.ResolveStreamTarget("spoofed-host", "gemini-4-neon-xhigh"); got.NoLongContextCliff {
		t.Fatalf("spoofed host must not inherit api.ainode.run NoLongContextCliff default: %+v", got)
	}
	if got := svc.ResolveStreamTarget("google", "gemini-2.5-pro"); got.NoLongContextCliff {
		t.Fatalf("official Google host must never default NoLongContextCliff=true: %+v", got)
	}
	if got := svc.ResolveStreamTarget("anthropic", "claude-sonnet-4-6"); got.NoLongContextCliff {
		t.Fatalf("official Anthropic host must never default NoLongContextCliff=true: %+v", got)
	}
}
