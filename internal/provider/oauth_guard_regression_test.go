package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/opencode/ocstate"
)

func TestPatchGlobalConfigRejectsBlockedConsumerOAuthCredentialsAndHeaders(t *testing.T) {
	homeDir := t.TempDir()
	wsDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("HOXI_HOME", filepath.Join(homeDir, ".hoxi"))

	svc := NewService(0, "", wsDir, nil)

	for _, tc := range []struct {
		name string
		body string
	}{
		{
			name: "blocked google access token in apiKey",
			body: `{"provider":{"google":{"options":{"apiKey":"ya29.fake-consumer-oauth"}}}}`,
		},
		{
			name: "blocked anthropic oauth token in custom header",
			body: `{"provider":{"custom-oai":{"options":{"headers":{"Authorization":"Bearer sk-ant-oat01-secret"}}}}}`,
		},
		{
			name: "blocked refresh token prefix in apiKey",
			body: `{"provider":{"custom-oai":{"options":{"apiKey":"1//google-refresh-token"}}}}`,
		},
		{
			name: "blocked oauth block on restricted google provider",
			body: `{"provider":{"google":{"oauth":{"tokenURL":"https://oauth2.googleapis.com/token"}}}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPatch, "/api/hoxi/global/config", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			svc.handleGlobalConfigProxy(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("expected 403 Forbidden for %s, got %d (%s)", tc.name, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestOAuthRefreshGenericHTTP403DoesNotPermanentlyRevokeCredentials(t *testing.T) {
	homeDir := t.TempDir()
	wsDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("HOXI_HOME", filepath.Join(homeDir, ".hoxi"))

	SetProviderOAuthTransportForTest(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		// Simulate Cloudflare/WAF transient 403 HTML block (no OAuth invalid_grant error).
		return jsonHTTPResponse(http.StatusForbidden, `<html>Access Denied by WAF</html>`), nil
	}))
	defer SetProviderOAuthTransportForTest(nil)

	svc := NewService(0, "", wsDir, nil)
	if err := svc.persistEngineProviderAuthMap("acme-waf", map[string]any{
		"type":     "oauth",
		"access":   "tok_expired_v1",
		"refresh":  "ref_keep_me_v1",
		"expires":  time.Now().Add(-1 * time.Minute).UnixMilli(),
		"tokenURL": "https://oauth.acme.test/token",
		"clientID": "acme-cli",
	}); err != nil {
		t.Fatal(err)
	}

	_, revoked, err := svc.resolveAuthFileCredential(context.Background(), "acme-waf")
	if err == nil {
		t.Fatal("expected error from 403 WAF response")
	}
	if revoked {
		t.Fatal("generic HTTP 403 without OAuth revocation code must NOT mark credentials permanently revoked")
	}
	saved, ok := readProviderAuthEntry(hoxipaths.EngineAuthPath(), "acme-waf")
	if !ok || saved.Revoked || saved.Refresh != "ref_keep_me_v1" {
		t.Fatalf("expected refresh token preserved and unrevoked after transient 403, got %+v", saved)
	}
}

func TestAgentCLIOAuthGuardBlocksRefreshTokenPrefixesAndConcurrentAuthUpdates(t *testing.T) {
	if !agentcli.IsBlockedConsumerOAuthEntry("custom", "oauth", "", "", "1//google-refresh-xyz") {
		t.Fatal("expected Google refresh token prefix 1// to be blocked")
	}
	if !agentcli.IsBlockedConsumerOAuthEntry("custom", "oauth", "", "", "sk-ant-ort01-xyz") {
		t.Fatal("expected Anthropic refresh token prefix sk-ant-ort to be blocked")
	}

	// Verify shared ocstate.UpdateEngineAuthMap serializes concurrent writers without losing keys.
	authPath := filepath.Join(t.TempDir(), "auth.json")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		key := "prov_" + string(rune('a'+i))
		go func(k string) {
			defer wg.Done()
			if err := ocstate.UpdateEngineAuthMap(authPath, true, func(m map[string]any) (bool, error) {
				m[k] = map[string]any{"type": "api", "key": "sk-" + k}
				return true, nil
			}); err != nil {
				t.Errorf("UpdateEngineAuthMap(%s): %v", k, err)
			}
		}(key)
	}
	wg.Wait()

	finalMap, err := ocstate.ReadEngineAuthMap(authPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(finalMap) != 8 {
		t.Fatalf("expected all 8 concurrent provider writes preserved, got %d: %+v", len(finalMap), finalMap)
	}
}
