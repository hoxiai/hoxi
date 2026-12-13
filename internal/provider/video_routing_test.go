package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/llm"
)

func TestVideoReadVersusGenerationRoutes(t *testing.T) {
	_, ws := setupIsolatedEnv(t)
	var requests atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected video request", 400)
	}))
	defer proxy.Close()
	const astra = "gpt-6.3-astra"
	config := `{"provider":{
		"openai":{"options":{"baseURL":"https://api.openai.com/v1","apiKey":"test"},
			"models":{"gpt-6.3-astra":{"category":"chat"},"sora-2":{"category":"video"}}},
		"custom":{"npm":"@ai-sdk/openai","options":{"baseURL":"` + proxy.URL + `/v1","apiKey":"test"},
			"models":{"gpt-6.3-astra":{"modalities":{"input":["video"]}},"coder":{"category":"coding"},
			"custom-renderer":{"capabilityTags":["video"]},"sora-2":{"category":"video"}}}
	}}`
	if err := os.MkdirAll(filepath.Join(ws, ".hoxi"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".hoxi", "models.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	s := NewService(0, "", ws, nil)
	readers := s.videoReadModels(s.loadHoxiProvidersMap())
	if len(readers) != 1 || readers["openai"] != astra {
		t.Fatalf("negotiated video readers: %v", readers)
	}
	target := s.ResolveStreamTarget("openai", astra)
	if target.Cost.InputPerM != 8 || target.Cost.OutputPerM != 40 || target.Cost.CacheReadPerM != 0.4 || target.Cost.CacheWritePerM != 10 {
		t.Fatal(target.Cost)
	}
	if s.IsVideoModel("openai", astra) || s.CanModelGenerateVideo("custom", astra) || s.CanModelGenerateVideo("openai", "sora-2") {
		t.Fatal("invalid video capability")
	}
	if !s.CanModelGenerateVideo("custom", "sora-2") || !s.CanModelGenerateVideo("custom", "custom-renderer") {
		t.Fatal("independent video endpoints were disabled")
	}
	slots := s.ListModelsBySlot(llm.ModelSlotVideo)
	if len(slots) != 2 || slots[0].ProviderID != "custom" || slots[1].ProviderID != "custom" {
		t.Fatalf("slots=%+v", slots)
	}
	pid, mid, how, ok := s.ResolveVideoModelForSession("", "", "openai", astra)
	if !ok || pid != "custom" || mid != "sora-2" || how != "configured_model" {
		t.Fatalf("unexpected route: %s/%s %s", pid, mid, how)
	}
	for _, pair := range [][2]string{{"custom", astra}, {"custom", "coder"}, {"custom", "veo-3.0-generate-001"}, {"openai", "sora-2"}, {"", "custom/coder"}, {"", astra}, {"openai", ""}, {"unconfigured", "sora-2"}} {
		pid, mid := pair[0], pair[1]
		if _, _, ok := s.ResolveVideoModel(pid, mid); ok {
			t.Errorf("unexpected fallback for %s/%s", pid, mid)
		}
		if _, _, _, ok := s.ResolveModelForSlot(llm.ModelSlotVideo, pid, mid); ok {
			t.Errorf("slot accepted %s/%s", pid, mid)
		}
	}
	for _, mid := range []string{astra, "coder", "unclassified", "veo-3.0-generate-001"} {
		_, err := s.GenerateVideo(context.Background(), llm.VideoRequest{ProviderID: "custom", ModelID: mid, Prompt: "test"})
		if !errors.Is(err, llm.ErrUnavailable) {
			t.Fatalf("expected rejection: %v", err)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("an invalid selection hit the network")
	}

	// The desktop transport, like the standalone SDK, must never forward
	// approved results to the Location of a 307/308 response.
	SetStreamTransportForTest(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		if r.URL.String() != "https://api.openai.com/v1/responses" {
			t.Fatal("unexpected video read destination: " + r.URL.Host)
		}
		return &http.Response{StatusCode: http.StatusTemporaryRedirect, Header: http.Header{"Location": {proxy.URL + "/v1/responses"}}, Body: http.NoBody}, nil
	}))
	t.Cleanup(func() { SetStreamTransportForTest(nil) })
	_, err := s.OpenStream(t.Context(), llm.StreamHTTPRequest{Target: target, Body: []byte(`{"stream":true}`)})
	var httpErr *llm.StreamHTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusTemporaryRedirect || requests.Load() != 1 {
		t.Fatalf("redirect should stop after one request: %v", err)
	}
}

func TestVideoReadModelsCoversImportedAndAuthProviders(t *testing.T) {
	home, ws := setupIsolatedEnv(t)
	const astra = "gpt-6.3-astra"
	// Case 1: hoxiMap has openai without gpt-6.3-astra, while importedMap defines it.
	if err := os.MkdirAll(filepath.Join(ws, ".hoxi"), 0700); err != nil {
		t.Fatal(err)
	}
	hoxiCfg := `{"provider":{"openai":{"options":{"baseURL":"https://api.openai.com/v1","apiKey":"test"},"models":{"gpt-5":{}}}}}`
	if err := os.WriteFile(filepath.Join(ws, ".hoxi", "models.json"), []byte(hoxiCfg), 0600); err != nil {
		t.Fatal(err)
	}
	s := NewService(0, "", ws, nil)
	imported := map[string]any{
		"openai": map[string]any{"models": map[string]any{astra: map[string]any{}}},
	}
	if got := s.videoReadModels(s.loadHoxiProvidersMap(), imported); got["openai"] != astra {
		t.Fatalf("hoxiMap entry without astra shadowed importedMap: %v", got)
	}

	// Case 2: openai is connected only via auth.json (not in hoxiMap/importedMap).
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	if err := os.WriteFile(filepath.Join(ws, ".hoxi", "models.json"), []byte(`{"provider":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	authPath := hoxipaths.EngineAuthPath()
	if err := os.MkdirAll(filepath.Dir(authPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(authPath, []byte(`{"openai":{"type":"api","key":"sk-test"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got := s.videoReadModels(map[string]any{}); got["openai"] != astra {
		t.Fatalf("auth.json-connected openai missing from videoReadModels: %v", got)
	}
}
