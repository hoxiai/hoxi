package provider

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadNativeConfigDocInheritsProjectModelsInIsolatedWorktree(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("HOXI_HOME", homeDir)

	projDir := t.TempDir()
	wtDir := filepath.Join(projDir, ".hoxi", "worktrees", "ses_wt_cfg")
	if err := os.MkdirAll(filepath.Join(projDir, ".hoxi"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	projModels := `{"mcp":{"proj-db":{"type":"remote","url":"https://mcp.internal.test"}}}`
	if err := os.WriteFile(filepath.Join(projDir, ".hoxi", "models.json"), []byte(projModels), 0o600); err != nil {
		t.Fatal(err)
	}

	svc := NewService(0, "", projDir, nil)
	doc := svc.LoadNativeConfigDoc(wtDir)
	mcpMap, _ := doc["mcp"].(map[string]any)
	if _, ok := mcpMap["proj-db"]; !ok {
		t.Fatalf("expected isolated worktree to inherit project .hoxi/models.json mcp config, got %+v", doc)
	}
}

func TestResolveEconomyModelExcludesPrefixedO1MiniAndChecksCurrentBreaker(t *testing.T) {
	homeDir := t.TempDir()
	wsDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("HOXI_HOME", homeDir)

	svc := NewService(0, "", wsDir, nil)
	if err := svc.PersistHoxiConfigDoc(map[string]any{
		"provider": map[string]any{
			"openrouter": map[string]any{
				"name": "OpenRouter",
				"options": map[string]any{
					"baseURL": "https://openrouter.ai/api/v1",
					"apiKey":  "sk-or-test",
				},
				"models": map[string]any{
					"openai/o1-mini":          map[string]any{"name": "o1-mini"},
					"anthropic/claude-opus-4": map[string]any{"name": "Opus 4"},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	if got, ok := svc.ResolveEconomyModel("openrouter", "anthropic/claude-opus-4"); ok {
		t.Fatalf("expected openai/o1-mini to be excluded as non-tool legacy reasoning model, but selected %q", got)
	}
	if got, ok := svc.ResolveEconomyModel("openrouter", "openai/o1-mini"); ok {
		t.Fatalf("expected current model openai/o1-mini to be excluded, but selected %q", got)
	}
}

func TestNativeOAuthCustomPKCEFormEncodingAndStateValidation(t *testing.T) {
	homeDir := t.TempDir()
	wsDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("HOXI_HOME", homeDir)

	var seenFormExchange, seenFormRefresh bool
	SetProviderOAuthTransportForTest(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rawBody, _ := io.ReadAll(r.Body)
		ct := r.Header.Get("Content-Type")
		if r.URL.String() == "https://idp.rfc6749.test/token" {
			if !strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
				return jsonHTTPResponse(http.StatusUnsupportedMediaType, `{"error":"invalid_request"}`), nil
			}
			vals, err := url.ParseQuery(string(rawBody))
			if err != nil {
				return jsonHTTPResponse(http.StatusBadRequest, `{"error":"invalid_request"}`), nil
			}
			switch vals.Get("grant_type") {
			case "authorization_code":
				seenFormExchange = true
				return jsonHTTPResponse(http.StatusOK, `{"access_token":"tok_form_1","refresh_token":"ref_form_1","expires_in":3600}`), nil
			case "refresh_token":
				seenFormRefresh = true
				return jsonHTTPResponse(http.StatusOK, `{"access_token":"tok_form_2","refresh_token":"ref_form_2","expires_in":3600}`), nil
			}
		}
		return jsonHTTPResponse(http.StatusNotFound, `{"error":"not_found"}`), nil
	}))
	defer SetProviderOAuthTransportForTest(nil)

	svc := NewService(0, "", wsDir, nil)
	if err := svc.PersistHoxiConfigDoc(map[string]any{
		"provider": map[string]any{
			"rfc-idp": map[string]any{
				"name":    "RFC IdP",
				"options": map[string]any{"baseURL": "https://api.rfc6749.test/v1"},
				"oauth": map[string]any{
					"authorizeURL": "https://idp.rfc6749.test/authorize",
					"tokenURL":     "https://idp.rfc6749.test/token",
					"clientID":     "hoxi-app",
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	wAuth := httptest.NewRecorder()
	mux.ServeHTTP(wAuth, httptest.NewRequest(http.MethodPost, "/provider/rfc-idp/oauth/authorize", bytes.NewReader([]byte(`{"method":0}`))))
	if wAuth.Code != http.StatusOK {
		t.Fatalf("authorize = %d %s", wAuth.Code, wAuth.Body.String())
	}
	var authResp providerOAuthAuthResponse
	if err := json.Unmarshal(wAuth.Body.Bytes(), &authResp); err != nil {
		t.Fatal(err)
	}
	parsedAuthURL, err := url.Parse(authResp.URL)
	if err != nil {
		t.Fatal(err)
	}
	expectedState := parsedAuthURL.Query().Get("state")

	// Mismatched state must be rejected.
	wBad := httptest.NewRecorder()
	mux.ServeHTTP(wBad, httptest.NewRequest(http.MethodPost, "/provider/rfc-idp/oauth/callback",
		bytes.NewReader([]byte(`{"method":0,"code":"https://cb.local/?code=abc&state=wrong_state"}`))))
	if wBad.Code != http.StatusBadRequest || !strings.Contains(wBad.Body.String(), "state mismatch") {
		t.Fatalf("expected 400 state mismatch, got %d %s", wBad.Code, wBad.Body.String())
	}

	// Matching state succeeds using RFC 6749 application/x-www-form-urlencoded.
	wOK := httptest.NewRecorder()
	mux.ServeHTTP(wOK, httptest.NewRequest(http.MethodPost, "/provider/RFC-IDP/oauth/callback",
		bytes.NewReader([]byte(`{"method":0,"code":"https://cb.local/?code=abc&state=`+expectedState+`"}`))))
	if wOK.Code != http.StatusOK {
		t.Fatalf("callback = %d %s", wOK.Code, wOK.Body.String())
	}
	if !seenFormExchange {
		t.Fatal("expected custom_pkce token exchange to use application/x-www-form-urlencoded")
	}

	// Force expiry and confirm refresh also uses recorded tokenEncoding="form".
	if err := svc.persistEngineProviderAuthMap("rfc-idp", map[string]any{
		"type":          "oauth",
		"access":        "tok_expired",
		"refresh":       "ref_form_1",
		"expires":       time.Now().Add(-5 * time.Minute).UnixMilli(),
		"tokenURL":      "https://idp.rfc6749.test/token",
		"tokenEncoding": "form",
		"clientID":      "hoxi-app",
	}); err != nil {
		t.Fatal(err)
	}
	if got := svc.ResolveStoredProviderKey("rfc-idp", "https://api.rfc6749.test/v1"); got != "tok_form_2" {
		t.Fatalf("expected form-refreshed token tok_form_2, got %q", got)
	}
	if !seenFormRefresh {
		t.Fatal("expected token refresh to honor tokenEncoding=form")
	}
}
