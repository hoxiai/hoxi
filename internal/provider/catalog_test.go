package provider

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var catalogSecrets = []string{"sk-engine-key", "sk-engine-opt", "sk-hoxi-key", "sk-imported-key", "secret.example", "X-Secret-Header"}

// assertCatalogSanitized fails unless the body only carries the catalog's own
// fields and none of the seeded credentials.
func assertCatalogSanitized(t *testing.T, raw []byte) modelCatalog {
	t.Helper()
	for _, secret := range catalogSecrets {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("catalog leaked %q: %s", secret, raw)
		}
	}
	allowed := map[string]bool{"source": true, "defaultModel": true, "providers": true, "id": true, "name": true, "models": true, "efforts": true}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, child := range x {
				if !allowed[k] {
					t.Fatalf("catalog exposes unexpected field %q: %s", k, raw)
				}
				walk(child)
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatalf("invalid catalog JSON: %v", err)
	}
	walk(generic)
	var out modelCatalog
	_ = json.Unmarshal(raw, &out)
	return out
}

func seedCatalogConfig(t *testing.T, homeDir, workspaceDir string) {
	t.Helper()
	_ = os.MkdirAll(filepath.Join(workspaceDir, ".hoxi"), 0o755)
	_ = os.WriteFile(filepath.Join(workspaceDir, ".hoxi", "models.json"), []byte(`{
		"provider": {
			"custom-oai": {
				"name": "Custom OAI",
				"options": {"apiKey": "sk-hoxi-key", "baseURL": "https://secret.example/v1", "headers": {"X-Secret-Header": "1"}},
			"models": {"gpt-4o": {"name": "GPT-4o", "variants": {"max": {"disabled": true}, "high": {"apiKey": "sk-hoxi-key"}}}}
			}
		}
	}`), 0o644)
	ocDir := filepath.Join(homeDir, ".config", "opencode")
	_ = os.MkdirAll(ocDir, 0o755)
	_ = os.WriteFile(filepath.Join(ocDir, "opencode.json"), []byte(`{
		"provider": {
			"imported": {"options": {"apiKey": "sk-imported-key"}, "models": {"m1": {}}},
			"no-models": {"options": {"apiKey": "sk-imported-key"}}
		}
	}`), 0o644)
}

func TestModelCatalogFromEngineIsSanitized(t *testing.T) {
	homeDir, workspaceDir := setupIsolatedEnv(t)
	seedCatalogConfig(t, homeDir, workspaceDir)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/provider" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{
			"all": [
				{"id": "custom-oai", "name": "Custom OAI", "key": "sk-engine-key",
				 "options": {"apiKey": "sk-engine-opt", "baseURL": "https://secret.example/v1"},
				 "models": {"gpt-4o": {"name": "GPT-4o", "options": {"apiKey": "sk-engine-opt"}, "variants": {"medium": {}, "max": {}, "sk-engine-key": {}}}, "gpt-3.5": {"name": "GPT-3.5"}}},
				{"id": "anthropic", "name": "Anthropic", "env": ["ANTHROPIC_API_KEY"], "key": "sk-engine-key",
				 "models": {"claude-sonnet": {"id": "claude-sonnet", "name": "Claude Sonnet", "cost": {"input": 3}}}},
				{"id": "unconnected", "name": "Unconnected", "models": {"x": {"name": "X"}}}
			],
			"default": {"anthropic": "claude-sonnet"},
			"connected": ["custom-oai", "anthropic"]
		}`))
	}))
	t.Cleanup(srv.Close)
	svc := NewService(srv.Listener.Addr().(*net.TCPAddr).Port, "secret", workspaceDir, nil)
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	rec := doMuxReq(t, mux, http.MethodGet, "/api/hoxi/provider/models", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET provider/models = %d %s", rec.Code, rec.Body.String())
	}
	got := assertCatalogSanitized(t, rec.Body.Bytes())
	if got.Source != "engine" || len(got.Providers) != 2 {
		t.Fatalf("unexpected engine catalog: %+v", got)
	}
	if p := got.Providers[0]; p.ID != "anthropic" || p.Name != "Anthropic" || len(p.Models) != 1 || p.Models[0] != (modelCatalogModel{ID: "claude-sonnet", Name: "Claude Sonnet"}) {
		t.Fatalf("unexpected anthropic entry: %+v", p)
	}
	// .hoxi/models.json narrows a managed provider to its selected models.
	if p := got.Providers[1]; p.ID != "custom-oai" || len(p.Models) != 1 || p.Models[0].ID != "gpt-4o" {
		t.Fatalf("unexpected custom-oai entry: %+v", p)
	}
	if efforts := got.Providers[1].Models[0].Efforts; efforts == nil || !reflect.DeepEqual(*efforts, []string{"medium", "high"}) {
		t.Fatalf("unexpected sanitized efforts in %s", rec.Body.String())
	}

	if rec := doMuxReq(t, mux, http.MethodPost, "/api/hoxi/provider/models", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST provider/models = %d, want 405", rec.Code)
	}
}

func TestModelCatalogFallsBackToSanitizedConfig(t *testing.T) {
	homeDir, workspaceDir := setupIsolatedEnv(t)
	seedCatalogConfig(t, homeDir, workspaceDir)
	svc := NewService(0, "", workspaceDir, nil)
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	rec := doMuxReq(t, mux, http.MethodGet, "/api/hoxi/provider/models", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET provider/models = %d %s", rec.Code, rec.Body.String())
	}
	got := assertCatalogSanitized(t, rec.Body.Bytes())
	if got.Source != "config" || len(got.Providers) != 2 {
		t.Fatalf("unexpected config catalog: %+v", got)
	}
	if p := got.Providers[0]; p.ID != "custom-oai" || p.Name != "Custom OAI" || len(p.Models) != 1 || p.Models[0].ID != "gpt-4o" || p.Models[0].Name != "GPT-4o" || p.Models[0].Efforts == nil || !reflect.DeepEqual(*p.Models[0].Efforts, []string{"high"}) {
		t.Fatalf("unexpected custom-oai entry: %+v", p)
	}
	if p := got.Providers[1]; p.ID != "imported" || p.Name != "imported" || len(p.Models) != 1 || p.Models[0].ID != "m1" || p.Models[0].Name != "m1" {
		t.Fatalf("unexpected imported entry: %+v", p)
	}
}

func TestModelCatalogDistinguishesUnsupportedAndUnknownEfforts(t *testing.T) {
	models := map[string]interface{}{
		"text-only":  map[string]interface{}{"capabilities": map[string]interface{}{"reasoning": false}},
		"configured": map[string]interface{}{"efforts": []interface{}{"MAX", "low", "max", "sk-engine-key"}},
		"unknown":    map[string]interface{}{},
	}
	prov, _ := catalogProvider("custom", map[string]interface{}{"models": models}, nil)
	body, err := json.Marshal(prov)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"efforts":["low","max"]`, `"efforts":[]`, `{"id":"unknown","name":"unknown"}`} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("missing %s in %s", want, body)
		}
	}
	if strings.Contains(string(body), "sk-engine-key") {
		t.Fatalf("raw effort leaked: %s", body)
	}
}

func TestModelCatalogEngineIncludesLocallyImportedProvidersAndModels(t *testing.T) {
	homeDir, workspaceDir := setupIsolatedEnv(t)
	_ = os.MkdirAll(filepath.Join(workspaceDir, ".hoxi"), 0o755)
	_ = os.WriteFile(filepath.Join(workspaceDir, ".hoxi", "models.json"), []byte(`{
		"provider": {
			"openai": {
				"name": "OpenAI (Codex CLI)",
				"options": {"apiKey": "sk-hoxi-key", "baseURL": "https://secret.example/v1"},
				"models": {
					"gpt-4o": {"name": "GPT-4o"},
					"gpt-5.3-codex": {"name": "GPT-5.3 Codex"}
				}
			},
			"grok-cli": {
				"name": "Grok (Local CLI)",
				"options": {"apiKey": "sk-hoxi-key"},
				"models": {
					"grok-code-fast-1": {"name": "Grok Code Fast 1"}
				}
			}
		}
	}`), 0o644)
	ocDir := filepath.Join(homeDir, ".config", "opencode")
	_ = os.MkdirAll(ocDir, 0o755)
	_ = os.WriteFile(filepath.Join(ocDir, "opencode.json"), []byte(`{
		"provider": {
			"ollama": {
				"name": "Ollama (Local)",
				"options": {"baseURL": "http://127.0.0.1:11434/v1"},
				"models": {
					"qwen2.5-coder:32b": {"name": "Qwen 2.5 Coder 32B"}
				}
			}
		}
	}`), 0o644)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/provider" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{
			"all": [
				{"id": "openai", "name": "OpenAI", "key": "sk-engine-key",
				 "models": {"gpt-4o": {"name": "GPT-4o"}, "gpt-3.5": {"name": "GPT-3.5"}}},
				{"id": "ollama", "name": "Ollama", "models": {}},
				{"id": "unconnected", "name": "Unconnected", "models": {"x": {"name": "X"}}}
			],
			"default": {},
			"connected": ["openai"]
		}`))
	}))
	t.Cleanup(srv.Close)

	svc := NewService(srv.Listener.Addr().(*net.TCPAddr).Port, "secret", workspaceDir, nil)
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	rec := doMuxReq(t, mux, http.MethodGet, "/api/hoxi/provider/models", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET provider/models = %d %s", rec.Code, rec.Body.String())
	}
	got := assertCatalogSanitized(t, rec.Body.Bytes())
	if got.Source != "engine" || len(got.Providers) != 3 {
		t.Fatalf("unexpected engine catalog: %+v", got)
	}
	if p := got.Providers[0]; p.ID != "grok-cli" || p.Name != "Grok (Local CLI)" || len(p.Models) != 1 || p.Models[0].ID != "grok-code-fast-1" {
		t.Fatalf("unexpected grok-cli entry: %+v", p)
	}
	if p := got.Providers[1]; p.ID != "ollama" || p.Name != "Ollama (Local)" || len(p.Models) != 1 || p.Models[0].ID != "qwen2.5-coder:32b" {
		t.Fatalf("unexpected ollama entry: %+v", p)
	}
	if p := got.Providers[2]; p.ID != "openai" || p.Name != "OpenAI (Codex CLI)" || len(p.Models) != 2 || p.Models[0].ID != "gpt-4o" || p.Models[1].ID != "gpt-5.3-codex" {
		t.Fatalf("unexpected openai entry: %+v", p)
	}
}

func TestModelCatalogExposesSanitizedDefaultModelOnlyWhenPresent(t *testing.T) {
	_, workspaceDir := setupIsolatedEnv(t)
	_ = os.MkdirAll(filepath.Join(workspaceDir, ".hoxi"), 0o755)
	_ = os.WriteFile(filepath.Join(workspaceDir, ".hoxi", "models.json"), []byte(`{
		"model": "custom-oai/gpt-4o",
		"provider": {
			"custom-oai": {
				"name": "Custom OAI",
				"options": {"apiKey": "sk-hoxi-key"},
				"models": {"gpt-4o": {"name": "GPT-4o"}}
			}
		}
	}`), 0o644)

	svc := NewService(0, "", workspaceDir, nil)
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	rec := doMuxReq(t, mux, http.MethodGet, "/api/hoxi/provider/models", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET provider/models = %d %s", rec.Code, rec.Body.String())
	}
	got := assertCatalogSanitized(t, rec.Body.Bytes())
	if got.DefaultModel != "custom-oai/gpt-4o" {
		t.Fatalf("DefaultModel = %q, want custom-oai/gpt-4o", got.DefaultModel)
	}

	// Unlisted or secret-bearing model strings must never leak via defaultModel.
	_ = os.WriteFile(filepath.Join(workspaceDir, ".hoxi", "models.json"), []byte(`{
		"model": "unconnected/sk-hoxi-key",
		"provider": {
			"custom-oai": {
				"name": "Custom OAI",
				"models": {"gpt-4o": {"name": "GPT-4o"}}
			}
		}
	}`), 0o644)
	rec = doMuxReq(t, mux, http.MethodGet, "/api/hoxi/provider/models", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET provider/models = %d %s", rec.Code, rec.Body.String())
	}
	got = assertCatalogSanitized(t, rec.Body.Bytes())
	if got.DefaultModel != "" {
		t.Fatalf("expected unlisted defaultModel to be omitted, got %q", got.DefaultModel)
	}
}
