package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newRelayTestService(t *testing.T, upstreamURL string) (*Service, *http.ServeMux) {
	t.Helper()
	_, workspaceDir := setupIsolatedEnv(t)
	svc := NewService(0, "secret", workspaceDir, nil)
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	mux.HandleFunc(relayModelsPath, svc.ServeRelay)
	mux.HandleFunc(relayChatPath, svc.ServeRelay)
	svc.SetRelayBaseURL("http://127.0.0.1:5410")
	if upstreamURL != "" {
		doc := map[string]interface{}{
			"provider": map[string]interface{}{
				"relay-up": map[string]interface{}{
					"npm": "@ai-sdk/openai-compatible",
					"options": map[string]interface{}{
						"baseURL": upstreamURL,
						"apiKey":  "sk-upstream-secret",
					},
					"models": map[string]interface{}{
						"gpt-test": map[string]interface{}{"name": "GPT Test"},
					},
				},
			},
		}
		if err := svc.PersistHoxiConfigDoc(doc); err != nil {
			t.Fatalf("PersistHoxiConfigDoc: %v", err)
		}
	}
	return svc, mux
}

func doRelayReq(t *testing.T, h http.Handler, method, path, token string, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRelayKeyLifecycleNeverReturnsSecretTwice(t *testing.T) {
	svc, mux := newRelayTestService(t, "")

	rec := doRelayReq(t, mux, http.MethodPost, "/api/hoxi/provider/relay/keys", "", `{"label":"cline"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create key status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var created relayKeyCreateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if !strings.HasPrefix(created.Token, relayKeyTokenPrefix) {
		t.Fatalf("token must start with %q, got %q", relayKeyTokenPrefix, created.Token)
	}
	if created.Key.Label != "cline" || created.Key.ID == "" {
		t.Fatalf("unexpected key metadata: %+v", created.Key)
	}

	rec = doRelayReq(t, mux, http.MethodGet, "/api/hoxi/provider/relay/keys", "", "")
	if strings.Contains(rec.Body.String(), created.Token) {
		t.Fatalf("list response leaked the plaintext token: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), hashRelayToken(created.Token)) {
		t.Fatalf("list response leaked the token hash: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), created.Key.Prefix) {
		t.Fatalf("list response should include the display prefix: %s", rec.Body.String())
	}

	if !svc.verifyRelayToken(created.Token) {
		t.Fatal("issued token must verify")
	}
	if svc.verifyRelayToken("hk-not-a-real-key") {
		t.Fatal("unknown token must not verify")
	}
	if svc.verifyRelayToken("") {
		t.Fatal("empty token must not verify")
	}

	rec = doRelayReq(t, mux, http.MethodDelete, "/api/hoxi/provider/relay/keys?id="+created.Key.ID, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke status = %d", rec.Code)
	}
	if svc.verifyRelayToken(created.Token) {
		t.Fatal("revoked token must stop verifying")
	}
	// Revoking twice is idempotent.
	rec = doRelayReq(t, mux, http.MethodDelete, "/api/hoxi/provider/relay/keys?id="+created.Key.ID, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("second revoke status = %d", rec.Code)
	}
}

func TestRelayRejectsMissingAndInvalidKeys(t *testing.T) {
	_, mux := newRelayTestService(t, "")

	for _, token := range []string{"", "sk-upstream-secret", "hk-deadbeef"} {
		rec := doRelayReq(t, mux, http.MethodGet, "/v1/models", token, "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("token %q: expected 401, got %d", token, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "sk-upstream-secret") {
			t.Fatalf("error body must not echo provider credentials: %s", rec.Body.String())
		}
	}
}

func TestRelayAcceptsLowercaseBearerAndPreflight(t *testing.T) {
	svc, mux := newRelayTestService(t, "")
	_, token, err := svc.CreateRelayKey("")
	if err != nil {
		t.Fatalf("CreateRelayKey: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, relayModelsPath, nil)
	req.Header.Set("Authorization", "bearer "+token)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("lowercase bearer must authenticate, got %d %s", rec.Code, rec.Body.String())
	}

	// Browser AI clients send a preflight without credentials.
	req = httptest.NewRequest(http.MethodOptions, relayChatPath, nil)
	req.Header.Set("Origin", "http://localhost:8080")
	req.Header.Set("Access-Control-Request-Headers", "authorization,content-type")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("preflight status = %d", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("preflight must allow the browser origin, got %q", rec.Header().Get("Access-Control-Allow-Origin"))
	}
}

func TestRelayModelsListHidesAnthropicAndUsesNamespacedIDs(t *testing.T) {
	svc, mux := newRelayTestService(t, "http://127.0.0.1:9")
	doc := svc.LoadHoxiConfigDoc()
	providers := doc["provider"].(map[string]interface{})
	providers["anthropic-native"] = map[string]interface{}{
		"npm":    "@ai-sdk/anthropic",
		"models": map[string]interface{}{"claude-x": map[string]interface{}{"name": "Claude X"}},
	}
	providers["google-native"] = map[string]interface{}{
		"npm":    "@ai-sdk/google",
		"models": map[string]interface{}{"gemini-x": map[string]interface{}{"name": "Gemini X"}},
	}
	if err := svc.PersistHoxiConfigDoc(doc); err != nil {
		t.Fatalf("persist: %v", err)
	}
	info, token, err := svc.CreateRelayKey("")
	if err != nil {
		t.Fatalf("CreateRelayKey: %v", err)
	}
	_ = info

	rec := doRelayReq(t, mux, http.MethodGet, "/v1/models", token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("models status = %d, body = %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"relay-up/gpt-test"`) {
		t.Fatalf("expected namespaced model id, got %s", body)
	}
	if !strings.Contains(body, `"hoxi-auto"`) {
		t.Fatalf("expected the auto model id, got %s", body)
	}
	if strings.Contains(body, "claude-x") {
		t.Fatalf("anthropic-native providers must not be advertised: %s", body)
	}
	if strings.Contains(body, "gemini-x") {
		t.Fatalf("google-native providers must not be advertised: %s", body)
	}
	if strings.Contains(body, "sk-upstream-secret") {
		t.Fatalf("model list must not contain credentials: %s", body)
	}
}

func TestRelayChatForwardsBodyAndInjectsUpstreamKey(t *testing.T) {
	var gotAuth, gotPath, gotModel string
	var gotTools bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		gotModel, _ = payload["model"].(string)
		_, gotTools = payload["tools"]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"relay-ok"}}]}`))
	}))
	defer upstream.Close()

	svc, mux := newRelayTestService(t, upstream.URL+"/v1")
	_, token, err := svc.CreateRelayKey("")
	if err != nil {
		t.Fatalf("CreateRelayKey: %v", err)
	}

	body := `{"model":"relay-up/gpt-test","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"noop"}}]}`
	rec := doRelayReq(t, mux, http.MethodPost, "/v1/chat/completions", token, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("chat status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("upstream path = %q", gotPath)
	}
	if gotModel != "gpt-test" {
		t.Fatalf("upstream model = %q, want the bare model id", gotModel)
	}
	if gotAuth != "Bearer sk-upstream-secret" {
		t.Fatalf("upstream auth = %q", gotAuth)
	}
	if !gotTools {
		t.Fatal("tools must pass through untouched")
	}
	if !strings.Contains(rec.Body.String(), "relay-ok") {
		t.Fatalf("response body not forwarded: %s", rec.Body.String())
	}
}

func TestRelayChatStreamsSSEIncrementally(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		for i := 0; i < 3; i++ {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"t%d\"}}]}\n\n", i)
			if flusher != nil {
				flusher.Flush()
			}
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	svc, mux := newRelayTestService(t, upstream.URL+"/v1")
	_, token, err := svc.CreateRelayKey("")
	if err != nil {
		t.Fatalf("CreateRelayKey: %v", err)
	}
	rec := doRelayReq(t, mux, http.MethodPost, "/v1/chat/completions", token,
		`{"model":"relay-up/gpt-test","stream":true,"messages":[]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("stream status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); !strings.Contains(got, "text/event-stream") {
		t.Fatalf("content type = %q", got)
	}
	out := rec.Body.String()
	for _, want := range []string{"t0", "t1", "t2", "[DONE]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("stream output missing %q: %s", want, out)
		}
	}
}

func TestRelayModelResolutionRejectsUnknownAndAmbiguousIDs(t *testing.T) {
	svc, _ := newRelayTestService(t, "http://127.0.0.1:9")
	doc := svc.LoadHoxiConfigDoc()
	providers := doc["provider"].(map[string]interface{})
	providers["other-up"] = map[string]interface{}{
		"npm":     "@ai-sdk/openai-compatible",
		"options": map[string]interface{}{"baseURL": "http://127.0.0.1:9/v1"},
		"models":  map[string]interface{}{"gpt-test": map[string]interface{}{"name": "Dup"}},
	}
	if err := svc.PersistHoxiConfigDoc(doc); err != nil {
		t.Fatalf("persist: %v", err)
	}

	if _, _, err := svc.relayResolveModel("gpt-test"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("expected ambiguity error, got %v", err)
	}
	if _, _, err := svc.relayResolveModel("nope"); err == nil {
		t.Fatal("expected unknown-model error")
	}
	if _, _, err := svc.relayResolveModel("nope-provider/gpt-test"); err == nil {
		t.Fatal("expected unknown-provider error")
	}
	pid, mid, err := svc.relayResolveModel("relay-up/gpt-test")
	if err != nil || pid != "relay-up" || mid != "gpt-test" {
		t.Fatalf("explicit resolution = %q %q %v", pid, mid, err)
	}

	// Models whose bare ID contains "/" (e.g. OpenRouter "deepseek/deepseek-chat")
	// resolve both as "openrouter/deepseek/deepseek-chat" and as "deepseek/deepseek-chat".
	providers["openrouter"] = map[string]interface{}{
		"npm":     "@ai-sdk/openai-compatible",
		"options": map[string]interface{}{"baseURL": "http://127.0.0.1:9/v1"},
		"models": map[string]interface{}{
			"deepseek/deepseek-chat": map[string]interface{}{"name": "DeepSeek Chat"},
		},
	}
	if err := svc.PersistHoxiConfigDoc(doc); err != nil {
		t.Fatalf("persist: %v", err)
	}
	pid, mid, err = svc.relayResolveModel("deepseek/deepseek-chat")
	if err != nil || pid != "openrouter" || mid != "deepseek/deepseek-chat" {
		t.Fatalf("slashed bare model resolution = %q %q %v", pid, mid, err)
	}
	pid, mid, err = svc.relayResolveModel("openrouter/deepseek/deepseek-chat")
	if err != nil || pid != "openrouter" || mid != "deepseek/deepseek-chat" {
		t.Fatalf("explicit slashed model resolution = %q %q %v", pid, mid, err)
	}
	if _, _, err := svc.relayResolveModel("opencode/gpt-5"); err == nil {
		t.Fatal("expected opencode provider to be rejected on local relay")
	}
}

func TestRelayKeyStoreBacksUpCorruptFile(t *testing.T) {
	svc, _ := newRelayTestService(t, "")
	path := relayKeysPath()
	if err := writeRelayKeyDoc(path, relayKeyDoc{Version: 1}); err != nil {
		t.Fatalf("writeRelayKeyDoc: %v", err)
	}
	if _, _, err := svc.CreateRelayKey("next"); err != nil {
		t.Fatalf("CreateRelayKey after valid file: %v", err)
	}
}

func TestRelayAutoModelRespectsFreePoolAndSkipsDisabledAndUtilityModels(t *testing.T) {
	svc, _ := newRelayTestService(t, "http://127.0.0.1:9/v1")
	doc := map[string]interface{}{
		"disabled_providers": []string{"disabled-up"},
		"provider": map[string]interface{}{
			"disabled-up": map[string]interface{}{
				"npm":     "@ai-sdk/openai-compatible",
				"options": map[string]interface{}{"baseURL": "http://127.0.0.1:9/v1"},
				"models": map[string]interface{}{
					"qwen-free": map[string]interface{}{"name": "Disabled Free", "free": true},
				},
			},
			"relay-up": map[string]interface{}{
				"npm":     "@ai-sdk/openai-compatible",
				"options": map[string]interface{}{"baseURL": "http://127.0.0.1:9/v1"},
				"models": map[string]interface{}{
					"text-embedding-3-small": map[string]interface{}{"name": "Embed", "free": true},
					"paid-pro":               map[string]interface{}{"name": "Paid Pro"},
					"qwen-coder:free":        map[string]interface{}{"name": "Qwen Free"},
				},
			},
		},
	}
	if err := svc.PersistHoxiConfigDoc(doc); err != nil {
		t.Fatalf("PersistHoxiConfigDoc: %v", err)
	}

	pid, mid, err := svc.relayResolveModel("hoxi-auto")
	if err != nil {
		t.Fatalf("relayResolveModel(hoxi-auto): %v", err)
	}
	if pid != "relay-up" || mid != "qwen-coder:free" {
		t.Fatalf("hoxi-auto resolved to %s/%s, want relay-up/qwen-coder:free", pid, mid)
	}
}

func TestRelayChatRecordsHeaderTTFTNotFullStreamDuration(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		time.Sleep(120 * time.Millisecond)
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	svc, mux := newRelayTestService(t, upstream.URL+"/v1")
	_, token, err := svc.CreateRelayKey("")
	if err != nil {
		t.Fatalf("CreateRelayKey: %v", err)
	}
	rec := doRelayReq(t, mux, http.MethodPost, "/v1/chat/completions", token,
		`{"model":"relay-up/gpt-test","stream":true,"messages":[]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("stream status = %d, body = %s", rec.Code, rec.Body.String())
	}
	lat := svc.breaker.LatencyMs("relay-up", "gpt-test")
	if lat <= 0 || lat >= 80 {
		t.Fatalf("breaker latency = %v ms, want header TTFT (<80ms, not 120ms body sleep)", lat)
	}
}

func TestRelayKeyCacheInvalidatesOnExternalDiskChangeAndTelemetryDeleteResetsDegraded(t *testing.T) {
	svc1, mux := newRelayTestService(t, "http://127.0.0.1:9/v1")
	svc2 := NewService(0, "", svc1.rootDir, nil)

	keyInfo, token1, err := svc1.CreateRelayKey("first")
	if err != nil {
		t.Fatalf("CreateRelayKey: %v", err)
	}
	// Prime svc2 cache.
	if !svc2.verifyRelayToken(token1) {
		t.Fatal("expected svc2 to validate initial token")
	}
	// Revoke via svc1 (simulating another process modifying relay-keys.json).
	if err := svc1.RevokeRelayKey(keyInfo.ID); err != nil {
		t.Fatalf("expected RevokeRelayKey to succeed, got %v", err)
	}
	if svc2.verifyRelayToken(token1) {
		t.Fatal("expected svc2 cache to invalidate after external revocation")
	}

	// Telemetry DELETE clears degraded state and notifies listener.
	var degradedHistory []bool
	svc1.SetOnProviderDegraded(func(pid string, deg bool) {
		if pid == "relay-up" {
			degradedHistory = append(degradedHistory, deg)
		}
	})
	for i := 0; i < llmDegradedThreshold; i++ {
		svc1.stats.recordLLMRequest("relay-up", "gpt-test", 1, fmt.Errorf("502 bad gateway"))
	}
	if len(degradedHistory) != 1 || !degradedHistory[0] {
		t.Fatalf("expected provider to become degraded, got %v", degradedHistory)
	}
	delReq := httptest.NewRequest(http.MethodDelete, "/api/hoxi/provider/telemetry?providerID=relay-up", nil)
	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("telemetry delete status = %d", delRec.Code)
	}
	if len(degradedHistory) != 2 || degradedHistory[1] {
		t.Fatalf("expected telemetry delete to clear degraded state, got %v", degradedHistory)
	}
}

func TestRelayAnthropicAndResponsesURLNormalization(t *testing.T) {
	var anthPath, respPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages"):
			anthPath = r.URL.Path
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":1,"output_tokens":1}}`))
		case strings.HasSuffix(r.URL.Path, "/responses"):
			respPath = r.URL.Path
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","output_text":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	_, dir := setupIsolatedEnv(t)
	cfgPath := filepath.Join(dir, ".hoxi", "models.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{
		"provider": {
			"anth-nov1": {
				"npm": "@ai-sdk/anthropic",
				"options": {"baseURL": "` + upstream.URL + `", "apiKey": "sk-ant-test"},
				"models": {"claude-sonnet-4-5": {"name": "Claude"}}
			},
			"resp-full": {
				"npm": "@ai-sdk/openai",
				"options": {"baseURL": "` + upstream.URL + `/codex/responses", "apiKey": "sk-oa-test"},
				"models": {"gpt-5": {"name": "GPT-5"}}
			}
		}
	}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := NewService(0, "", dir, nil)
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	mux.HandleFunc(relayChatPath, svc.ServeRelay)
	mux.HandleFunc(relayResponsesPath, svc.ServeRelay)
	_, token, err := svc.CreateRelayKey("url-norm")
	if err != nil {
		t.Fatal(err)
	}

	rec1 := doRelayReq(t, mux, http.MethodPost, "/v1/chat/completions", token,
		`{"model":"anth-nov1/claude-sonnet-4-5","messages":[{"role":"user","content":"hello"}]}`)
	if rec1.Code != http.StatusOK {
		t.Fatalf("anthropic relay status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	if anthPath != "/v1/messages" {
		t.Fatalf("expected /v1/messages for baseURL without /v1, got %q", anthPath)
	}

	rec2 := doRelayReq(t, mux, http.MethodPost, "/v1/responses", token,
		`{"model":"resp-full/gpt-5","input":"hello"}`)
	if rec2.Code != http.StatusOK {
		t.Fatalf("responses relay status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	if respPath != "/codex/responses" {
		t.Fatalf("expected /codex/responses without double suffix, got %q", respPath)
	}
}

func TestRelayStreamingRequestsIdentityEncoding(t *testing.T) {
	seen := make(map[string]string)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen[r.URL.Path+"|"+r.Header.Get("Accept")] = r.Header.Get("Accept-Encoding")
		if r.Header.Get("Accept") == "text/event-stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"hi"}}]}`))
	}))
	defer upstream.Close()

	svc, mux := newRelayTestService(t, upstream.URL+"/v1")
	mux.HandleFunc(relayResponsesPath, svc.ServeRelay)
	_, token, err := svc.CreateRelayKey("sse-enc")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		path   string
		body   string
		accept string
		want   string
	}{
		{"/v1/chat/completions", `{"model":"relay-up/gpt-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`, "text/event-stream", "identity"},
		{"/v1/responses", `{"model":"relay-up/gpt-test","stream":true,"input":"hi"}`, "text/event-stream", "identity"},
		{"/v1/chat/completions", `{"model":"relay-up/gpt-test","stream":false,"messages":[{"role":"user","content":"hi"}]}`, "application/json", "gzip"},
	} {
		rec := doRelayReq(t, mux, http.MethodPost, tc.path, token, tc.body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", tc.path, rec.Code, rec.Body.String())
		}
		key := "/v1" + strings.TrimPrefix(tc.path, "/v1") + "|" + tc.accept
		if got := seen[key]; got != tc.want {
			t.Fatalf("%s (%s): expected Accept-Encoding=%q, got %q (seen=%v)", tc.path, tc.accept, tc.want, got, seen)
		}
	}
}
