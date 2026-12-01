package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

// effortServer answers chat completions and records whether each request
// carried reasoning_effort. When reject is set it refuses the parameter the
// way OpenAI does for non-reasoning models.
type effortServer struct {
	mu      sync.Mutex
	reject  bool
	efforts []string
}

func (e *effortServer) handler(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	effort, _ := body["reasoning_effort"].(string)
	e.mu.Lock()
	e.efforts = append(e.efforts, effort)
	reject := e.reject
	e.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if reject && effort != "" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: 'reasoning_effort' is not supported with this model.","type":"invalid_request_error"}}`))
		return
	}
	_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"decision\":\"allow\"}"}}]}`))
}

func (e *effortServer) seen() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.efforts...)
}

func TestCompleteSendsReasoningEffortWhenAccepted(t *testing.T) {
	_, workspaceDir := setupIsolatedEnv(t)
	es := &effortServer{}
	srv := httptest.NewServer(http.HandlerFunc(es.handler))
	defer srv.Close()
	svc := NewService(0, "", workspaceDir, nil)

	target := svc.Resolve("custom-oai", "flash-thinker", srv.URL+"/v1", "")
	text, err := svc.Complete(context.Background(), target, llm.Request{Prompt: "x", Timeout: 5 * time.Second, ReasoningEffort: "low"})
	if err != nil || text == "" {
		t.Fatalf("Complete = %q, %v", text, err)
	}
	if got := es.seen(); len(got) != 1 || got[0] != "low" {
		t.Fatalf("expected one request with reasoning_effort=low, got %q", got)
	}

	// Callers that do not ask for an effort never send the parameter.
	if _, err := svc.Complete(context.Background(), target, llm.Request{Prompt: "x", Timeout: 5 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if got := es.seen(); got[1] != "" {
		t.Fatalf("expected no reasoning_effort without a request for it, got %q", got)
	}
}

func TestCompleteRetriesWithoutRejectedReasoningEffort(t *testing.T) {
	_, workspaceDir := setupIsolatedEnv(t)
	es := &effortServer{reject: true}
	srv := httptest.NewServer(http.HandlerFunc(es.handler))
	defer srv.Close()
	svc := NewService(0, "", workspaceDir, nil)

	target := svc.Resolve("custom-oai", "gpt-4o-mini", srv.URL+"/v1", "")
	req := llm.Request{Prompt: "x", Timeout: 5 * time.Second, ReasoningEffort: "low"}
	text, err := svc.Complete(context.Background(), target, req)
	if err != nil || text == "" {
		t.Fatalf("expected the plain retry to answer, got %q, %v", text, err)
	}
	if got := es.seen(); len(got) != 2 || got[0] != "low" || got[1] != "" {
		t.Fatalf("expected a rejected try then a plain one, got %q", got)
	}

	// The rejection is remembered: the next call goes out without it at once.
	if _, err := svc.Complete(context.Background(), target, req); err != nil {
		t.Fatal(err)
	}
	if got := es.seen(); len(got) != 3 || got[2] != "" {
		t.Fatalf("expected the remembered model to skip reasoning_effort, got %q", got)
	}

	// The 400 is a bad request, which never cools the model down.
	if allowed, _ := svc.breaker.Evaluate("custom-oai", "gpt-4o-mini"); !allowed {
		t.Fatalf("a reasoning_effort rejection must not put the model into cooldown")
	}
}

func TestIsReasoningEffortRejection(t *testing.T) {
	cases := map[string]bool{
		"HTTP 400: Unsupported parameter: 'reasoning_effort' is not supported with this model.": true,
		"HTTP 422: unknown field reasoningEffort":                                               true,
		"HTTP 400: Extra inputs are not permitted":                                              true,
		"HTTP 400: Unrecognized request argument supplied: reasoning_effort":                    true,
		"HTTP 400: context length exceeded":                                                     false,
		"HTTP 503: reasoning_effort backend overloaded":                                         false,
		"dial tcp: connection refused":                                                          false,
	}
	for msg, want := range cases {
		if got := isReasoningEffortRejection(errString(msg)); got != want {
			t.Errorf("isReasoningEffortRejection(%q) = %v, want %v", msg, got, want)
		}
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func TestCompleteRetriesPlainOnGenericBadRequestWithEffort(t *testing.T) {
	_, workspaceDir := setupIsolatedEnv(t)
	var mu sync.Mutex
	var efforts []string
	alwaysBad := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		effort, _ := body["reasoning_effort"].(string)
		mu.Lock()
		efforts = append(efforts, effort)
		bad := alwaysBad
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if bad || effort != "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Invalid request body"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()
	svc := NewService(0, "", workspaceDir, nil)
	target := svc.Resolve("strict-gw", "chat-model", srv.URL+"/v1", "")
	req := llm.Request{Prompt: "x", Timeout: 5 * time.Second, ReasoningEffort: "low"}
	seen := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), efforts...)
	}

	if text, err := svc.Complete(context.Background(), target, req); err != nil || text != "ok" {
		t.Fatalf("expected the plain retry to answer a generic 400, got %q, %v", text, err)
	}
	if got := seen(); len(got) != 2 || got[0] != "low" || got[1] != "" {
		t.Fatalf("expected an effort try then a plain one, got %q", got)
	}
	if _, err := svc.Complete(context.Background(), target, req); err != nil {
		t.Fatal(err)
	}
	if got := seen(); len(got) != 3 || got[2] != "" {
		t.Fatalf("a successful plain retry must be remembered, got %q", got)
	}

	// A 400 unrelated to the parameter fails both tries and is not remembered.
	mu.Lock()
	alwaysBad = true
	mu.Unlock()
	other := svc.Resolve("strict-gw", "other-model", srv.URL+"/v1", "")
	for i := 0; i < 2; i++ {
		if _, err := svc.Complete(context.Background(), other, req); err == nil {
			t.Fatal("expected the unrelated 400 to surface")
		}
	}
	got := seen()[3:]
	if len(got) != 4 || got[0] != "low" || got[1] != "" || got[2] != "low" || got[3] != "" {
		t.Fatalf("unrelated 400s must not disable reasoning_effort for the model, got %q", got)
	}
}

func TestCompleteDisableReasoningDowngradeChainOpenAI(t *testing.T) {
	_, workspaceDir := setupIsolatedEnv(t)
	var mu sync.Mutex
	var bodies []map[string]any
	mode := "reject-none-value"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		curMode := mode
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		effort, _ := body["reasoning_effort"].(string)
		switch curMode {
		case "reject-none-value":
			if effort == "none" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"Unsupported value: 'none' is not supported for reasoning_effort"}}`))
				return
			}
		case "reject-param-entirely":
			if effort != "" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: 'reasoning_effort' is not supported with this model."}}`))
				return
			}
		case "reject-vendor-thinking":
			if _, hasThinking := body["thinking"]; hasThinking {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"Unknown parameter: 'thinking'"}}`))
				return
			}
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()
	svc := NewService(0, "", workspaceDir, nil)
	req := llm.Request{Prompt: "title", Timeout: 5 * time.Second, ReasoningEffort: "none"}

	// 1. Model rejecting "none" value steps down to "low" and remembers "low".
	tO3 := svc.Resolve("custom-oai", "o3-mini", srv.URL+"/v1", "")
	if text, err := svc.Complete(context.Background(), tO3, req); err != nil || text != "ok" {
		t.Fatalf("o3-mini downgrade failed: %q, %v", text, err)
	}
	if _, err := svc.Complete(context.Background(), tO3, req); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(bodies) != 3 || bodies[0]["reasoning_effort"] != "none" || bodies[1]["reasoning_effort"] != "low" || bodies[2]["reasoning_effort"] != "low" {
		t.Fatalf("expected none -> low -> cached low, got %+v", bodies)
	}
	bodies = nil
	mode = "reject-param-entirely"
	mu.Unlock()

	// 2. Model rejecting parameter itself skips "low" directly to plain and remembers plain.
	tLegacy := svc.Resolve("custom-oai", "gpt-4o-mini", srv.URL+"/v1", "")
	if text, err := svc.Complete(context.Background(), tLegacy, req); err != nil || text != "ok" {
		t.Fatalf("gpt-4o-mini downgrade failed: %q, %v", text, err)
	}
	if _, err := svc.Complete(context.Background(), tLegacy, req); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(bodies) != 3 || bodies[0]["reasoning_effort"] != "none" || bodies[1]["reasoning_effort"] != nil || bodies[2]["reasoning_effort"] != nil {
		t.Fatalf("expected none -> plain -> cached plain (skipping low), got %+v", bodies)
	}
	bodies = nil
	mode = "reject-vendor-thinking"
	mu.Unlock()

	// 3. Hybrid model (deepseek-flash) sends ONLY thinking.disabled on attempt 0
	//    (never mixing reasoning_effort=none), then downgrades to pure reasoning_effort=none.
	tDeepSeek := svc.Resolve("custom-oai", "deepseek-flash", srv.URL+"/v1", "")
	if text, err := svc.Complete(context.Background(), tDeepSeek, req); err != nil || text != "ok" {
		t.Fatalf("deepseek-flash downgrade failed: %q, %v", text, err)
	}
	if _, err := svc.Complete(context.Background(), tDeepSeek, req); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(bodies) != 3 {
		t.Fatalf("expected 3 attempts (vendor -> standard -> cached standard), got %+v", bodies)
	}
	thinkingObj, _ := bodies[0]["thinking"].(map[string]any)
	if thinkingObj["type"] != "disabled" || bodies[0]["reasoning_effort"] != nil {
		t.Fatalf("first deepseek-flash attempt must send thinking=disabled without reasoning_effort, got %+v", bodies[0])
	}
	if bodies[1]["thinking"] != nil || bodies[1]["reasoning_effort"] != "none" || bodies[2]["thinking"] != nil || bodies[2]["reasoning_effort"] != "none" {
		t.Fatalf("expected fallback and cached pure reasoning_effort=none, got %+v", bodies[1:])
	}
	bodies = nil
	mode = "accept-all"
	mu.Unlock()

	// 4. Qwen model sends ONLY enable_thinking=false without mixing reasoning_effort=none.
	tQwen := svc.Resolve("custom-oai", "qwen3-flash", srv.URL+"/v1", "")
	if text, err := svc.Complete(context.Background(), tQwen, req); err != nil || text != "ok" {
		t.Fatalf("qwen3-flash failed: %q, %v", text, err)
	}
	mu.Lock()
	if len(bodies) != 1 || bodies[0]["enable_thinking"] != false || bodies[0]["reasoning_effort"] != nil {
		t.Fatalf("expected qwen3-flash to send enable_thinking=false without reasoning_effort, got %+v", bodies)
	}
	mu.Unlock()
}

func TestCompleteStrictVendorGatewayAndCacheSafety(t *testing.T) {
	_, workspaceDir := setupIsolatedEnv(t)
	req := llm.Request{Prompt: "title", Timeout: 5 * time.Second, ReasoningEffort: "none"}

	// 1. Strict vendor gateway accepting enable_thinking=false / thinking.disabled
	//    while rejecting reasoning_effort="none" must succeed on attempt 0.
	var strictMu sync.Mutex
	var strictBodies []map[string]any
	strictSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		strictMu.Lock()
		strictBodies = append(strictBodies, body)
		strictMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if body["reasoning_effort"] != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: 'reasoning_effort'"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer strictSrv.Close()

	svc := NewService(0, "", workspaceDir, nil)
	if text, err := svc.Complete(context.Background(), svc.Resolve("dash", "qwen3-coder", strictSrv.URL+"/v1", ""), req); err != nil || text != "ok" {
		t.Fatalf("strict vendor qwen3-coder failed: %q, %v", text, err)
	}
	if text, err := svc.Complete(context.Background(), svc.Resolve("zhipu", "glm-4.5", strictSrv.URL+"/v1", ""), req); err != nil || text != "ok" {
		t.Fatalf("strict vendor glm-4.5 failed: %q, %v", text, err)
	}
	strictMu.Lock()
	if len(strictBodies) != 2 || strictBodies[0]["enable_thinking"] != false || strictBodies[0]["reasoning_effort"] != nil {
		t.Fatalf("expected single-shot vendor disable for qwen3-coder, got %+v", strictBodies)
	}
	th, _ := strictBodies[1]["thinking"].(map[string]any)
	if th["type"] != "disabled" || strictBodies[1]["reasoning_effort"] != nil {
		t.Fatalf("expected single-shot vendor disable for glm-4.5, got %+v", strictBodies)
	}
	strictMu.Unlock()

	// 2. Transient 429 on candidate 1 after candidate 0 returned 400 MUST NOT
	//    cache unverified candidate 1 (which itself would 400 once rate limit clears).
	var flMu sync.Mutex
	var flBodies []map[string]any
	rateLimitNone := true
	flakySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		flMu.Lock()
		flBodies = append(flBodies, body)
		rl := rateLimitNone
		flMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if body["enable_thinking"] != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unknown field: enable_thinking"}}`))
			return
		}
		if body["reasoning_effort"] == "none" {
			if rl {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limit exceeded"}}`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Invalid value 'none' for reasoning_effort"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer flakySrv.Close()

	tFlaky := svc.Resolve("custom-gw", "qwen3-flaky", flakySrv.URL+"/v1", "")
	if _, err := svc.Complete(context.Background(), tFlaky, req); err == nil {
		t.Fatal("expected transient 429 error on first call")
	}
	flMu.Lock()
	rateLimitNone = false
	flMu.Unlock()
	// Clear breaker cooldown from the 429 before retrying.
	svc.breaker.clear("custom-gw", "qwen3-flaky")
	// Second call must probe through none (400) -> low (200) instead of being stuck on cached none!
	if text, err := svc.Complete(context.Background(), tFlaky, req); err != nil || text != "ok" {
		t.Fatalf("second call after transient 429 must recover to low, got %q, %v", text, err)
	}
	flMu.Lock()
	if len(flBodies) < 4 || flBodies[len(flBodies)-1]["reasoning_effort"] != "low" {
		t.Fatalf("expected recovery to reasoning_effort=low, got %+v", flBodies)
	}
	flMu.Unlock()

	// 3. Changing baseURL for the same providerID/modelID must NOT reuse the old endpoint's cache.
	tRelocated := svc.Resolve("custom-gw", "qwen3-flaky", strictSrv.URL+"/v1", "")
	if text, err := svc.Complete(context.Background(), tRelocated, req); err != nil || text != "ok" {
		t.Fatalf("relocated baseURL must not reuse stale low cache: %q, %v", text, err)
	}
	strictMu.Lock()
	lastStrict := strictBodies[len(strictBodies)-1]
	strictMu.Unlock()
	if lastStrict["enable_thinking"] != false || lastStrict["reasoning_effort"] != nil {
		t.Fatalf("expected relocated baseURL to send fresh enable_thinking=false, got %+v", lastStrict)
	}

	// 4. If a cached candidate later starts returning 400 (upstream schema change),
	//    evict the stale cache entry and fall through to a working candidate.
	var evictMu sync.Mutex
	rejectLow := false
	evictSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		evictMu.Lock()
		rl := rejectLow
		evictMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		eff, _ := body["reasoning_effort"].(string)
		if eff == "none" || (rl && eff == "low") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported value for reasoning_effort"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer evictSrv.Close()

	tEvict := svc.Resolve("custom-evict", "o3-evict", evictSrv.URL+"/v1", "")
	if text, err := svc.Complete(context.Background(), tEvict, req); err != nil || text != "ok" {
		t.Fatalf("initial downgrade to low failed: %q, %v", text, err)
	}
	evictMu.Lock()
	rejectLow = true
	evictMu.Unlock()
	if text, err := svc.Complete(context.Background(), tEvict, req); err != nil || text != "ok" {
		t.Fatalf("cached low rejection must evict and fall back to plain, got %q, %v", text, err)
	}
}

func TestCompleteDisableReasoningGoogleAndAnthropic(t *testing.T) {
	_, workspaceDir := setupIsolatedEnv(t)
	var mu sync.Mutex
	var googleBodies []map[string]any
	var anthropicBodies []map[string]any

	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		googleBodies = append(googleBodies, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		genCfg, _ := body["generationConfig"].(map[string]any)
		tc, _ := genCfg["thinkingConfig"].(map[string]any)
		// Simulate Gemini 2.5 Pro rejecting thinkingBudget=0 and Gemini 3 Pro rejecting thinkingLevel="minimal".
		if tc != nil {
			if b, ok := tc["thinkingBudget"].(float64); ok && b == 0 && r.URL.Path == "/v1beta/models/gemini-2.5-pro:generateContent" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"thinkingBudget minimum is 128 for gemini-2.5-pro"}}`))
				return
			}
			if tc["thinkingLevel"] == "minimal" && r.URL.Path == "/v1beta/models/gemini-3-pro:generateContent" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"Invalid value 'minimal' for thinkingLevel"}}`))
				return
			}
		}
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`))
	}))
	defer googleSrv.Close()

	anthropicSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		anthropicBodies = append(anthropicBodies, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if body["model"] == "claude-legacy" && body["thinking"] != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Extra inputs are not permitted: thinking"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"ok"}]}`))
	}))
	defer anthropicSrv.Close()

	svc := NewService(0, "", workspaceDir, nil)
	req := llm.Request{Prompt: "title", Timeout: 5 * time.Second, ReasoningEffort: "none"}

	// Gemini 2.5 Flash: thinkingBudget=0.
	g25Flash := svc.Resolve("google", "gemini-2.5-flash", googleSrv.URL+"/v1beta", "@ai-sdk/google")
	if text, err := svc.Complete(context.Background(), g25Flash, req); err != nil || text != "ok" {
		t.Fatalf("gemini-2.5-flash failed: %q, %v", text, err)
	}
	// Gemini 2.5 Pro: thinkingBudget=0 -> 400 -> thinkingBudget=128 -> cached 128.
	g25Pro := svc.Resolve("google", "gemini-2.5-pro", googleSrv.URL+"/v1beta", "@ai-sdk/google")
	if text, err := svc.Complete(context.Background(), g25Pro, req); err != nil || text != "ok" {
		t.Fatalf("gemini-2.5-pro failed: %q, %v", text, err)
	}
	if _, err := svc.Complete(context.Background(), g25Pro, req); err != nil {
		t.Fatal(err)
	}
	// Gemini 3 Pro: thinkingLevel=minimal -> 400 -> thinkingLevel=low.
	g3Pro := svc.Resolve("google", "gemini-3-pro", googleSrv.URL+"/v1beta", "@ai-sdk/google")
	if text, err := svc.Complete(context.Background(), g3Pro, req); err != nil || text != "ok" {
		t.Fatalf("gemini-3-pro failed: %q, %v", text, err)
	}
	// Gemini 2.0 Flash (non-thinking): omits thinkingConfig completely.
	g20Flash := svc.Resolve("google", "gemini-2.0-flash", googleSrv.URL+"/v1beta", "@ai-sdk/google")
	if text, err := svc.Complete(context.Background(), g20Flash, req); err != nil || text != "ok" {
		t.Fatalf("gemini-2.0-flash failed: %q, %v", text, err)
	}

	mu.Lock()
	if len(googleBodies) != 7 {
		t.Fatalf("expected 7 google requests, got %d: %+v", len(googleBodies), googleBodies)
	}
	getTC := func(i int) map[string]any {
		gc, _ := googleBodies[i]["generationConfig"].(map[string]any)
		tc, _ := gc["thinkingConfig"].(map[string]any)
		return tc
	}
	if got := getTC(0)["thinkingBudget"]; got != float64(0) {
		t.Fatalf("gemini-2.5-flash expected thinkingBudget=0, got %+v", getTC(0))
	}
	if getTC(1)["thinkingBudget"] != float64(0) || getTC(2)["thinkingBudget"] != float64(128) || getTC(3)["thinkingBudget"] != float64(128) {
		t.Fatalf("gemini-2.5-pro expected 0 -> 128 -> cached 128, got %+v %+v %+v", getTC(1), getTC(2), getTC(3))
	}
	if getTC(4)["thinkingLevel"] != "minimal" || getTC(5)["thinkingLevel"] != "low" {
		t.Fatalf("gemini-3-pro expected minimal -> low, got %+v %+v", getTC(4), getTC(5))
	}
	if getTC(6) != nil {
		t.Fatalf("gemini-2.0-flash must omit thinkingConfig, got %+v", getTC(6))
	}
	mu.Unlock()

	// Anthropic modern: sends thinking={type:disabled}.
	aModern := svc.Resolve("anthropic", "claude-sonnet-4-6", anthropicSrv.URL+"/v1", "@ai-sdk/anthropic")
	if text, err := svc.Complete(context.Background(), aModern, req); err != nil || text != "ok" {
		t.Fatalf("anthropic modern failed: %q, %v", text, err)
	}
	// Anthropic legacy rejecting thinking: falls back to omitted thinking and caches it.
	aLegacy := svc.Resolve("anthropic", "claude-legacy", anthropicSrv.URL+"/v1", "@ai-sdk/anthropic")
	if text, err := svc.Complete(context.Background(), aLegacy, req); err != nil || text != "ok" {
		t.Fatalf("anthropic legacy failed: %q, %v", text, err)
	}
	if _, err := svc.Complete(context.Background(), aLegacy, req); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	if len(anthropicBodies) != 4 {
		t.Fatalf("expected 4 anthropic requests, got %d: %+v", len(anthropicBodies), anthropicBodies)
	}
	t0, _ := anthropicBodies[0]["thinking"].(map[string]any)
	if t0["type"] != "disabled" {
		t.Fatalf("anthropic modern expected thinking.type=disabled, got %+v", anthropicBodies[0])
	}
	if anthropicBodies[1]["thinking"] == nil || anthropicBodies[2]["thinking"] != nil || anthropicBodies[3]["thinking"] != nil {
		t.Fatalf("anthropic legacy expected thinking -> omitted -> cached omitted, got %+v", anthropicBodies[1:])
	}
	mu.Unlock()
}
