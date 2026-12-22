package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

func TestMultimodalLLMMessageBuilders(t *testing.T) {
	img := []llm.PromptImage{{MimeType: "image/jpeg", Base64: "AAAA"}}

	// OpenAI Chat Completions
	chatBody := buildOpenAIChatCompletionBody(llmCompletionRequest{
		ModelID: "qwen2.5-vl-72b",
		Prompt:  "find gear icon",
		Images:  img,
	}, 256)
	rawChat, err := json.Marshal(chatBody)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawChat), `"image_url":{"detail":"high","url":"data:image/jpeg;base64,AAAA"}`) {
		t.Fatalf("unexpected OpenAI chat multimodal payload: %s", rawChat)
	}

	// OpenAI Responses
	respBody := buildOpenAIResponsesBody(llmCompletionRequest{
		ModelID: "gpt-5",
		Prompt:  "find gear icon",
		Images:  img,
	}, 256)
	rawResp, err := json.Marshal(respBody)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawResp), `"type":"input_image"`) || !strings.Contains(string(rawResp), `data:image/jpeg;base64,AAAA`) {
		t.Fatalf("unexpected OpenAI responses multimodal payload: %s", rawResp)
	}

	// Anthropic Messages
	anthMsgs := buildAnthropicMessages("find gear icon", img)
	rawAnth, err := json.Marshal(anthMsgs)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawAnth), `"media_type":"image/jpeg"`) || !strings.Contains(string(rawAnth), `"data":"AAAA"`) {
		t.Fatalf("unexpected Anthropic multimodal payload: %s", rawAnth)
	}

	// Google Gemini
	googleParts := buildGoogleParts("find gear icon", img)
	rawGoogle, err := json.Marshal(googleParts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawGoogle), `"inlineData":{"data":"AAAA","mimeType":"image/jpeg"}`) {
		t.Fatalf("unexpected Google multimodal payload: %s", rawGoogle)
	}

	// Empty images preserve legacy string-only shapes.
	plainResp := buildOpenAIResponsesBody(llmCompletionRequest{ModelID: "gpt-5", Prompt: "hello"}, 128)
	if s, ok := plainResp["input"].(string); !ok || s != "hello" {
		t.Fatalf("expected plain string input without images, got %#v", plainResp["input"])
	}
}

func TestMultimodalOpenAI400RetryPreservesImages(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		if len(bodies) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"unsupported parameter: temperature"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"found\":true,\"x\":500,\"y\":400}"}}]}`))
	}))
	defer srv.Close()

	res := attemptSimpleLLM(context.Background(), llmCompletionRequest{
		ProviderID:  "custom-vlm",
		BaseURL:     srv.URL + "/v1",
		APIKey:      "test-key",
		ModelID:     "qwen2.5-vl-72b",
		Prompt:      "locate save icon",
		Images:      []llm.PromptImage{{MimeType: "image/jpeg", Base64: "BBBB"}},
		Temperature: 0.2,
		MaxTokens:   128,
	}, 5*time.Second)
	if res.err != nil {
		t.Fatalf("expected retry to succeed, got %v", res.err)
	}
	if len(bodies) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(bodies))
	}
	if !strings.Contains(bodies[1], `"data:image/jpeg;base64,BBBB"`) {
		t.Fatalf("HTTP 400 retry stripped image attachment: %s", bodies[1])
	}
	if !strings.Contains(res.text, `"x":500`) {
		t.Fatalf("unexpected response text: %q", res.text)
	}
}
