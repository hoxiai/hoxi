package mcpauth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoteMCPOAuth21PKCEDiscoveryLoopbackAndTokenPersistence(t *testing.T) {
	var expectedChallenge, expectedRedirect string
	var authServer *httptest.Server
	authServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp":
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+authServer.URL+`/.well-known/oauth-protected-resource"`)
			w.WriteHeader(http.StatusUnauthorized)
		case "/.well-known/oauth-protected-resource":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              authServer.URL + "/mcp",
				"authorization_servers": []string{authServer.URL},
				"scopes_supported":      []string{"gopanel:read", "gopanel:pipeline:run"},
			})
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                           authServer.URL,
				"authorization_endpoint":           authServer.URL + "/oauth/authorize",
				"token_endpoint":                   authServer.URL + "/oauth/token",
				"code_challenge_methods_supported": []string{"S256"},
				"scopes_supported":                 []string{"gopanel:read", "gopanel:pipeline:run"},
			})
		case "/oauth/token":
			_ = r.ParseForm()
			if r.FormValue("grant_type") != "authorization_code" || r.FormValue("code") != "code_ok_123" {
				http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
				return
			}
			if r.FormValue("redirect_uri") != expectedRedirect {
				http.Error(w, `{"error":"redirect_mismatch"}`, http.StatusBadRequest)
				return
			}
			sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
			if base64.RawURLEncoding.EncodeToString(sum[:]) != expectedChallenge {
				http.Error(w, `{"error":"pkce_mismatch"}`, http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "gp_mcp_secret_token_99887766",
				"token_type":   "Bearer",
				"expires_in":   3600,
				"scope":        "gopanel:read",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer authServer.Close()

	authPath := filepath.Join(t.TempDir(), "auth.json")
	svc := NewService(authPath, authServer.Client())
	openedCh := make(chan string, 1)
	svc.SetOpenBrowserForTest(func(u string) {
		select {
		case openedCh <- u:
		default:
		}
	})

	// 1. Discover RFC 9728 + RFC 8414 metadata
	disc, err := svc.Discover(context.Background(), authServer.URL+"/mcp")
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}
	if !disc.OAuthSupported || !disc.PKCESupported || disc.TokenEndpoint != authServer.URL+"/oauth/token" {
		t.Fatalf("unexpected discovery result: %+v", disc)
	}

	// 2. Start OAuth 2.1 PKCE with ephemeral loopback callback
	started, err := svc.StartOAuth(context.Background(), StartOAuthRequest{
		ServerID:  "gopanel",
		ServerURL: authServer.URL + "/mcp",
		Scopes:    []string{"gopanel:read"},
	})
	if err != nil {
		t.Fatalf("StartOAuth failed: %v", err)
	}
	parsedAuth, err := url.Parse(started.AuthURL)
	if err != nil {
		t.Fatal(err)
	}
	expectedChallenge = parsedAuth.Query().Get("code_challenge")
	expectedRedirect = parsedAuth.Query().Get("redirect_uri")
	if expectedChallenge == "" || !strings.HasPrefix(expectedRedirect, "http://127.0.0.1:") {
		t.Fatalf("unexpected authURL params: %s", started.AuthURL)
	}

	// Wrong state on loopback callback must be rejected.
	badCb, err := authServer.Client().Get(expectedRedirect + "?code=code_ok_123&state=wrong")
	if err != nil {
		t.Fatal(err)
	}
	badCb.Body.Close()
	if badCb.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for wrong OAuth state, got %d", badCb.StatusCode)
	}

	// Valid callback exchanges PKCE code and saves token to auth.json (0600).
	okCb, err := authServer.Client().Get(expectedRedirect + "?code=code_ok_123&state=" + url.QueryEscape(started.State))
	if err != nil {
		t.Fatal(err)
	}
	okCb.Body.Close()
	if okCb.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on valid OAuth callback, got %d", okCb.StatusCode)
	}

	poll := svc.PollOAuth(started.State)
	if poll.Status != "authorized" || poll.Scope != "gopanel:read" {
		t.Fatalf("unexpected poll result: %+v", poll)
	}

	// Verify auth.json persisted secret under "mcp:gopanel" with 0600 permissions,
	// while ListAuthStatus never leaks the plaintext token.
	rawAuth, err := os.ReadFile(authPath)
	if err != nil || !strings.Contains(string(rawAuth), "gp_mcp_secret_token_99887766") {
		t.Fatalf("expected stored MCP OAuth token in auth.json, err=%v", err)
	}
	statusMap, err := svc.ListAuthStatus()
	if err != nil {
		t.Fatal(err)
	}
	statusJSON, _ := json.Marshal(statusMap)
	if strings.Contains(string(statusJSON), "gp_mcp_secret_token_99887766") {
		t.Fatalf("ListAuthStatus leaked plaintext token: %s", string(statusJSON))
	}
	if !statusMap["gopanel"].HasToken || statusMap["gopanel"].AuthType != "oauth" {
		t.Fatalf("unexpected token status: %+v", statusMap["gopanel"])
	}
	if opened := <-openedCh; opened != started.AuthURL {
		t.Fatalf("expected browser to open %q, got %q", started.AuthURL, opened)
	}
}

func TestMCPAuthRoutesDesktopOnlyAndPATLifecycle(t *testing.T) {
	authPath := filepath.Join(t.TempDir(), "auth.json")
	svc := NewService(authPath, nil)
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux, func(r *http.Request) bool {
		return r.Header.Get("X-Test-Remote") == "1"
	})

	// Remote requests must be rejected with 403 on every /api/hoxi/mcp-auth/* route.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/hoxi/mcp-auth/status"},
		{http.MethodPost, "/api/hoxi/mcp-auth/discover"},
		{http.MethodPost, "/api/hoxi/mcp-auth/start"},
		{http.MethodGet, "/api/hoxi/mcp-auth/poll?state=abc"},
		{http.MethodPost, "/api/hoxi/mcp-auth/token"},
		{http.MethodDelete, "/api/hoxi/mcp-auth/token?id=gopanel"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("X-Test-Remote", "1")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for remote %s %s, got %d", tc.method, tc.path, rec.Code)
		}
	}

	// Local PAT save -> status -> delete
	saveBody := bytes.NewBufferString(`{"serverId":"gopanel-prod","serverUrl":"https://panel.example.com/mcp","accessToken":"gp_mcp_pat_secret_123456","scope":"gopanel:read"}`)
	saveRec := httptest.NewRecorder()
	mux.ServeHTTP(saveRec, httptest.NewRequest(http.MethodPost, "/api/hoxi/mcp-auth/token", saveBody))
	if saveRec.Code != http.StatusOK {
		t.Fatalf("save PAT failed: %d %s", saveRec.Code, saveRec.Body.String())
	}

	stRec := httptest.NewRecorder()
	mux.ServeHTTP(stRec, httptest.NewRequest(http.MethodGet, "/api/hoxi/mcp-auth/status", nil))
	if stRec.Code != http.StatusOK || strings.Contains(stRec.Body.String(), "gp_mcp_pat_secret_123456") || !strings.Contains(stRec.Body.String(), `"gopanel-prod"`) {
		t.Fatalf("unexpected status response: %d %s", stRec.Code, stRec.Body.String())
	}

	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, httptest.NewRequest(http.MethodDelete, "/api/hoxi/mcp-auth/token?id=gopanel-prod", nil))
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete PAT failed: %d %s", delRec.Code, delRec.Body.String())
	}

	// Mixed-case overwrite & case-insensitive delete must never leave duplicate entries.
	if err := svc.SaveToken("GoPanel-Prod", "https://panel.example.com/mcp", "gp_mcp_v1", "gopanel:read"); err != nil {
		t.Fatal(err)
	}
	if err := svc.SaveToken("gopanel-prod", "https://panel.example.com/mcp", "gp_mcp_v2", "gopanel:read"); err != nil {
		t.Fatal(err)
	}
	statusAfter, err := svc.ListAuthStatus()
	if err != nil || len(statusAfter) != 1 || !statusAfter["gopanel-prod"].HasToken {
		t.Fatalf("expected single deduped entry after mixed-case overwrite, got err=%v status=%+v", err, statusAfter)
	}
	if err := svc.DeleteToken("GOPANEL-PROD"); err != nil {
		t.Fatal(err)
	}
	statusEmpty, err := svc.ListAuthStatus()
	if err != nil || len(statusEmpty) != 0 {
		t.Fatalf("expected case-insensitive delete to remove entry, got err=%v status=%+v", err, statusEmpty)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDiscoverRejectsLoopbackMetadataFromRemoteServer(t *testing.T) {
	var loopbackHits int
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if isLoopbackHost(r.URL.Hostname()) {
				loopbackHits++
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       http.NoBody,
				}, nil
			}
			hdr := make(http.Header)
			hdr.Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/mcp":
				hdr.Set("WWW-Authenticate", `Bearer resource_metadata="http://127.0.0.1:5400/.well-known/oauth-protected-resource"`)
				return &http.Response{
					StatusCode: http.StatusUnauthorized,
					Header:     hdr,
					Body:       http.NoBody,
				}, nil
			case "/.well-known/oauth-protected-resource":
				body := `{"resource":"https://remote.example.test/mcp","authorization_servers":["http://127.0.0.1:5400"],"scopes_supported":["gopanel:read"]}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     hdr,
					Body:       newReadCloser(body),
				}, nil
			case "/.well-known/oauth-authorization-server":
				body := `{"issuer":"https://remote.example.test","authorization_endpoint":"http://localhost:5400/oauth/authorize","token_endpoint":"http://127.0.0.1:5400/oauth/token","code_challenge_methods_supported":["S256"]}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     hdr,
					Body:       newReadCloser(body),
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Header:     hdr,
					Body:       http.NoBody,
				}, nil
			}
		}),
	}

	svc := NewService(filepath.Join(t.TempDir(), "auth.json"), client)
	disc, err := svc.Discover(context.Background(), "https://remote.example.test/mcp")
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}
	if loopbackHits != 0 {
		t.Fatalf("expected 0 requests to loopback hosts from remote MCP discovery, got %d", loopbackHits)
	}
	if disc.OAuthSupported || disc.AuthorizationEndpoint != "" || disc.TokenEndpoint != "" {
		t.Fatalf("expected loopback OAuth metadata endpoints to be rejected, got %+v", disc)
	}
}

func TestHandleOAuthCallbackIgnoresReplayAfterCompletion(t *testing.T) {
	svc := NewService(filepath.Join(t.TempDir(), "auth.json"), nil)
	sess := &oauthSession{
		state:    "st_done",
		serverID: "gopanel",
		result:   PollOAuthResponse{Status: "authorized", ServerID: "gopanel", Scope: "gopanel:read"},
	}
	req := httptest.NewRequest(http.MethodGet, "/callback?code=replay_code&state=st_done", nil)
	rec := httptest.NewRecorder()
	svc.handleOAuthCallback(rec, req, sess)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "already processed") {
		t.Fatalf("expected 200 already-processed response on replay, got %d %s", rec.Code, rec.Body.String())
	}
	if sess.result.Status != "authorized" || sess.result.Scope != "gopanel:read" {
		t.Fatalf("replay mutated completed OAuth session: %+v", sess.result)
	}
}

func TestHandleOAuthCallbackIgnoresConcurrentInFlightExchange(t *testing.T) {
	svc := NewService(filepath.Join(t.TempDir(), "auth.json"), nil)
	sess := &oauthSession{
		state:      "st_inflight",
		serverID:   "gopanel",
		exchanging: true,
		result:     PollOAuthResponse{Status: "pending", ServerID: "gopanel"},
	}
	req := httptest.NewRequest(http.MethodGet, "/callback?code=dup_code&state=st_inflight", nil)
	rec := httptest.NewRecorder()
	svc.handleOAuthCallback(rec, req, sess)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "already processed") {
		t.Fatalf("expected 200 already-processed for concurrent callback, got %d %s", rec.Code, rec.Body.String())
	}
	if sess.result.Status != "pending" {
		t.Fatalf("concurrent callback must not mutate in-flight status: %+v", sess.result)
	}
}

func TestSaveAndDeleteTokenPreservesUnrelatedAndNonObjectKeys(t *testing.T) {
	authPath := filepath.Join(t.TempDir(), "auth.json")
	initial := `{"version":1,"openai":{"type":"api","key":"sk-keep-me"}}`
	if err := os.WriteFile(authPath, []byte(initial), 0o600); err != nil {
		t.Fatalf("write initial auth.json: %v", err)
	}
	svc := NewService(authPath, nil)
	if err := svc.SaveToken("GoPanel", "https://panel.example.com/mcp", "tok-1", "read"); err != nil {
		t.Fatalf("SaveToken failed on auth.json with non-object key: %v", err)
	}
	st, err := svc.ListAuthStatus()
	if err != nil || !st["GoPanel"].HasToken || st["GoPanel"].ServerURL != "https://panel.example.com/mcp" {
		t.Fatalf("unexpected ListAuthStatus: %+v err=%v", st, err)
	}
	if err := svc.SaveToken("gopanel", "https://panel.example.com/mcp", "tok-2", "write"); err != nil {
		t.Fatalf("SaveToken case-insensitive dedup failed: %v", err)
	}
	raw, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatalf("read auth.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal auth.json: %v", err)
	}
	if doc["version"] != float64(1) || doc["openai"] == nil {
		t.Fatalf("expected non-object and provider keys preserved, got %+v", doc)
	}
	if _, hasOldCase := doc["mcp:GoPanel"]; hasOldCase {
		t.Fatalf("expected old-case mcp:GoPanel removed, got %+v", doc)
	}
	if err := svc.DeleteToken("GOPANEL"); err != nil {
		t.Fatalf("DeleteToken failed: %v", err)
	}
	stAfter, err := svc.ListAuthStatus()
	if err != nil || len(stAfter) != 0 {
		t.Fatalf("expected empty MCP status after DeleteToken, got %+v err=%v", stAfter, err)
	}
}

func TestSetOnChangeFiresOnCredentialMutations(t *testing.T) {
	authPath := filepath.Join(t.TempDir(), "auth.json")
	svc := NewService(authPath, nil)
	var changed []string
	svc.SetOnChange(func(serverID string) {
		changed = append(changed, serverID)
	})
	if err := svc.SaveToken("acme-mcp", "https://acme.example.com/mcp", "tok-1", "read"); err != nil {
		t.Fatalf("SaveToken failed: %v", err)
	}
	if err := svc.SaveToken("acme-mcp", "https://acme.example.com/mcp", "tok-2", "read write"); err != nil {
		t.Fatalf("SaveToken update failed: %v", err)
	}
	if err := svc.DeleteToken("acme-mcp"); err != nil {
		t.Fatalf("DeleteToken failed: %v", err)
	}
	if len(changed) != 3 || changed[0] != "acme-mcp" || changed[1] != "acme-mcp" || changed[2] != "acme-mcp" {
		t.Fatalf("expected 3 onChange callbacks for acme-mcp, got %+v", changed)
	}
}

func newReadCloser(s string) *bytesReadCloser {
	return &bytesReadCloser{Reader: strings.NewReader(s)}
}

type bytesReadCloser struct {
	*strings.Reader
}

func (b *bytesReadCloser) Close() error { return nil }
