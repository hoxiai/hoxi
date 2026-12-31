// Package mcpauth implements desktop-only standard OAuth 2.1 + PKCE (RFC 7636,
// RFC 8252 loopback redirect, RFC 9728 Protected Resource Metadata, RFC 8414
// Authorization Server Metadata) and Scoped Bearer token storage for Remote MCP
// servers (such as GoPanel, Linear, or Sentry). Tokens are persisted atomically
// with mode 0600 in hoxipaths.EngineAuthPath() (~/.hoxi/engine-data/opencode/auth.json)
// under "mcp:<serverId>" via ocstate's shared engine auth lock and never returned
// in plaintext to models or remote callers.
package mcpauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/opencode/ocstate"
	"github.com/hoxiai/hoxi/internal/osopen"
)

const (
	defaultClientID       = "hoxi-desktop"
	defaultClientName     = "Hoxi"
	defaultOAuthTTL       = 5 * time.Minute
	maxDiscoveryBodyBytes = 256 * 1024
)

var validServerIDRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// DiscoveryResult summarizes RFC 9728 / RFC 8414 OAuth capabilities of a Remote MCP server.
type DiscoveryResult struct {
	ServerURL             string   `json:"serverUrl"`
	Resource              string   `json:"resource,omitempty"`
	AuthorizationEndpoint string   `json:"authorizationEndpoint,omitempty"`
	TokenEndpoint         string   `json:"tokenEndpoint,omitempty"`
	ScopesSupported       []string `json:"scopesSupported,omitempty"`
	PKCESupported         bool     `json:"pkceSupported"`
	OAuthSupported        bool     `json:"oauthSupported"`
}

// StartOAuthRequest initiates an OAuth 2.1 PKCE authorization flow for a Remote MCP server.
type StartOAuthRequest struct {
	ServerID   string   `json:"serverId"`
	ServerURL  string   `json:"serverUrl"`
	Scopes     []string `json:"scopes,omitempty"`
	ClientName string   `json:"clientName,omitempty"`
}

// StartOAuthResponse returns the generated state and browser authorization URL.
type StartOAuthResponse struct {
	State      string   `json:"state"`
	AuthURL    string   `json:"authUrl"`
	ServerID   string   `json:"serverId"`
	Scopes     []string `json:"scopes,omitempty"`
	CallbackTo string   `json:"redirectUri"`
}

// PollOAuthResponse reports progress of an in-flight OAuth 2.1 PKCE grant without secrets.
type PollOAuthResponse struct {
	Status   string `json:"status"` // "pending" | "authorized" | "expired" | "error"
	ServerID string `json:"serverId,omitempty"`
	Scope    string `json:"scope,omitempty"`
	Error    string `json:"error,omitempty"`
}

// TokenStatus summarizes one stored MCP credential without exposing its secret value.
type TokenStatus struct {
	HasToken  bool   `json:"hasToken"`
	AuthType  string `json:"authType,omitempty"` // "oauth" | "bearer"
	Scope     string `json:"scope,omitempty"`
	ServerURL string `json:"serverUrl,omitempty"`
	ExpiresAt int64  `json:"expiresAt,omitempty"`
	Expired   bool   `json:"expired,omitempty"`
	Revoked   bool   `json:"revoked,omitempty"`
}

type oauthSession struct {
	mu            sync.Mutex
	state         string
	serverID      string
	serverURL     string
	codeVerifier  string
	redirectURI   string
	tokenEndpoint string
	createdAt     time.Time
	exchanging    bool
	result        PollOAuthResponse
	shutdownFn    func()
}

// Service manages desktop-only Remote MCP OAuth 2.1 PKCE flows and Scoped Bearer credentials.
type Service struct {
	authPath    string
	httpClient  *http.Client
	openBrowser func(string)
	onChange    func(serverID string)

	mu       sync.Mutex
	sessions map[string]*oauthSession
}

// NewService creates a Remote MCP authentication service backed by authPath.
func NewService(authPath string, client *http.Client) *Service {
	if client == nil {
		tr := &http.Transport{
			Proxy:           agentcli.SystemProxyURL,
			DialContext:     (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 15 * time.Second}).DialContext,
			IdleConnTimeout: 30 * time.Second,
		}
		client = &http.Client{
			Transport: tr,
			Timeout:   15 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return errors.New("stopped after 5 redirects")
				}
				if len(via) > 0 && (req.URL.Scheme != via[0].URL.Scheme || !strings.EqualFold(req.URL.Host, via[0].URL.Host)) {
					return errors.New("refusing cross-origin redirect during MCP OAuth")
				}
				return nil
			},
		}
	}
	return &Service{
		authPath:   strings.TrimSpace(authPath),
		httpClient: client,
		sessions:   make(map[string]*oauthSession),
	}
}

// SetOpenBrowserForTest overrides browser launch behavior in unit tests.
func (s *Service) SetOpenBrowserForTest(fn func(string)) {
	s.mu.Lock()
	s.openBrowser = fn
	s.mu.Unlock()
}

// SetOnChange registers a callback invoked after any stored MCP credential is
// created, updated, or deleted so the host can invalidate cached MCP sessions.
func (s *Service) SetOnChange(fn func(serverID string)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.onChange = fn
	s.mu.Unlock()
}

func (s *Service) notifyChanged(serverID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	fn := s.onChange
	s.mu.Unlock()
	if fn != nil {
		fn(strings.TrimSpace(serverID))
	}
}

// Close shuts down all active loopback OAuth callback servers owned by this Service.
func (s *Service) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	sessions := make([]*oauthSession, 0, len(s.sessions))
	for _, sess := range s.sessions {
		sessions = append(sessions, sess)
	}
	s.sessions = make(map[string]*oauthSession)
	s.mu.Unlock()
	for _, sess := range sessions {
		if sess != nil && sess.shutdownFn != nil {
			sess.shutdownFn()
		}
	}
}

func (s *Service) resolvedAuthPath() string {
	if s.authPath != "" {
		return s.authPath
	}
	return hoxipaths.EngineAuthPath()
}

func validateEndpointURL(raw string, allowLoopback bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil {
		return nil, errors.New("valid http(s) URL is required")
	}
	scheme := strings.ToLower(u.Scheme)
	loopback := isLoopbackHost(u.Hostname())
	if loopback && !allowLoopback {
		return nil, errors.New("refusing loopback OAuth metadata endpoint from a non-loopback MCP server")
	}
	if scheme == "https" {
		return u, nil
	}
	if scheme == "http" && loopback {
		return u, nil
	}
	return nil, errors.New("remote MCP URLs must use https:// (plain http:// is allowed only for loopback)")
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// Discover probes a Remote MCP URL for RFC 9728 Protected Resource Metadata and
// RFC 8414 Authorization Server Metadata.
func (s *Service) Discover(ctx context.Context, rawServerURL string) (*DiscoveryResult, error) {
	parsed, err := validateEndpointURL(rawServerURL, true)
	if err != nil {
		return nil, err
	}
	allowLoopback := isLoopbackHost(parsed.Hostname())
	origin := parsed.Scheme + "://" + parsed.Host
	out := &DiscoveryResult{ServerURL: parsed.String()}

	// 1. Try RFC 9728 Protected Resource Metadata (preferring WWW-Authenticate resource_metadata if 401).
	prURL := origin + "/.well-known/oauth-protected-resource"
	if metaFromChallenge := s.probeResourceMetadataURL(ctx, parsed.String()); metaFromChallenge != "" {
		if u, uErr := validateEndpointURL(metaFromChallenge, allowLoopback); uErr == nil {
			prURL = u.String()
		}
	}

	var authServers []string
	var prDoc struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
		ScopesSupported      []string `json:"scopes_supported"`
	}
	if s.fetchJSON(ctx, prURL, &prDoc) == nil {
		out.Resource = strings.TrimSpace(prDoc.Resource)
		out.ScopesSupported = prDoc.ScopesSupported
		authServers = prDoc.AuthorizationServers
	}

	// 2. Fetch RFC 8414 Authorization Server Metadata.
	asOrigin := origin
	if len(authServers) > 0 {
		if u, uErr := validateEndpointURL(authServers[0], allowLoopback); uErr == nil {
			asOrigin = strings.TrimRight(u.Scheme+"://"+u.Host+u.Path, "/")
		}
	}
	var asDoc struct {
		AuthorizationEndpoint         string   `json:"authorization_endpoint"`
		TokenEndpoint                 string   `json:"token_endpoint"`
		ScopesSupported               []string `json:"scopes_supported"`
		CodeChallengeMethodsSupported []string `json:"code_challenge_methods_supported"`
	}
	if s.fetchJSON(ctx, asOrigin+"/.well-known/oauth-authorization-server", &asDoc) == nil {
		if u, uErr := validateEndpointURL(asDoc.AuthorizationEndpoint, allowLoopback); uErr == nil {
			out.AuthorizationEndpoint = u.String()
		}
		if u, uErr := validateEndpointURL(asDoc.TokenEndpoint, allowLoopback); uErr == nil {
			out.TokenEndpoint = u.String()
		}
		if len(out.ScopesSupported) == 0 {
			out.ScopesSupported = asDoc.ScopesSupported
		}
		for _, m := range asDoc.CodeChallengeMethodsSupported {
			if strings.EqualFold(strings.TrimSpace(m), "S256") {
				out.PKCESupported = true
				break
			}
		}
	}
	out.OAuthSupported = out.AuthorizationEndpoint != "" && out.TokenEndpoint != ""
	return out, nil
}

func (s *Service) probeResourceMetadataURL(ctx context.Context, serverURL string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		return ""
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		return ""
	}
	return extractAuthParam(resp.Header.Get("WWW-Authenticate"), "resource_metadata")
}

func extractAuthParam(header, key string) string {
	lower := strings.ToLower(header)
	needle := strings.ToLower(key) + "="
	idx := strings.Index(lower, needle)
	if idx < 0 {
		return ""
	}
	rest := strings.TrimSpace(header[idx+len(needle):])
	if rest == "" {
		return ""
	}
	if rest[0] == '"' {
		rest = rest[1:]
		if end := strings.IndexByte(rest, '"'); end >= 0 {
			return strings.TrimSpace(rest[:end])
		}
		return strings.TrimSpace(rest)
	}
	if end := strings.IndexAny(rest, ", "); end >= 0 {
		return strings.TrimSpace(rest[:end])
	}
	return strings.TrimSpace(rest)
}

func (s *Service) fetchJSON(ctx context.Context, targetURL string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, targetURL)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDiscoveryBodyBytes))
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// StartOAuth launches an ephemeral RFC 8252 loopback callback server and prepares an OAuth 2.1 PKCE grant.
func (s *Service) StartOAuth(ctx context.Context, req StartOAuthRequest) (*StartOAuthResponse, error) {
	serverID := strings.TrimSpace(req.ServerID)
	if !validServerIDRe.MatchString(serverID) {
		return nil, fmt.Errorf("invalid MCP server id %q", req.ServerID)
	}
	disc, err := s.Discover(ctx, req.ServerURL)
	if err != nil {
		return nil, err
	}
	if !disc.OAuthSupported {
		return nil, errors.New("remote MCP server does not advertise OAuth 2.1 authorization_endpoint / token_endpoint")
	}

	verifier, challenge, state, err := generatePKCE()
	if err != nil {
		return nil, err
	}
	scopes := req.Scopes
	if len(scopes) == 0 {
		scopes = disc.ScopesSupported
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("start loopback OAuth callback listener: %w", err)
	}
	redirectURI := fmt.Sprintf("http://%s/callback", ln.Addr().String())

	clientName := strings.TrimSpace(req.ClientName)
	if clientName == "" {
		clientName = defaultClientName
	}
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", defaultClientID)
	q.Set("client_name", clientName)
	q.Set("redirect_uri", redirectURI)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	if len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	}
	sep := "?"
	if strings.Contains(disc.AuthorizationEndpoint, "?") {
		sep = "&"
	}
	authURL := disc.AuthorizationEndpoint + sep + q.Encode()

	sess := &oauthSession{
		state:         state,
		serverID:      serverID,
		serverURL:     disc.ServerURL,
		codeVerifier:  verifier,
		redirectURI:   redirectURI,
		tokenEndpoint: disc.TokenEndpoint,
		createdAt:     time.Now(),
		result:        PollOAuthResponse{Status: "pending", ServerID: serverID},
	}

	mux := http.NewServeMux()
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	var closeOnce sync.Once
	sess.shutdownFn = func() {
		closeOnce.Do(func() {
			go func() {
				shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				_ = srv.Shutdown(shutCtx)
			}()
		})
	}
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		s.handleOAuthCallback(w, r, sess)
	})

	go func() { _ = srv.Serve(ln) }()
	time.AfterFunc(defaultOAuthTTL, func() {
		sess.mu.Lock()
		if sess.result.Status == "pending" {
			sess.result = PollOAuthResponse{Status: "expired", ServerID: serverID, Error: "OAuth authorization timed out"}
		}
		sess.mu.Unlock()
		sess.shutdownFn()
	})

	s.mu.Lock()
	now := time.Now()
	for k, existing := range s.sessions {
		if now.Sub(existing.createdAt) > defaultOAuthTTL+time.Minute {
			delete(s.sessions, k)
		}
	}
	s.sessions[state] = sess
	browserFn := s.openBrowser
	s.mu.Unlock()

	if browserFn == nil && flag.Lookup("test.v") == nil {
		browserFn = func(target string) {
			if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
				return
			}
			openCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = osopen.Open(openCtx, target, false)
		}
	}
	if browserFn != nil {
		go browserFn(authURL)
	}

	return &StartOAuthResponse{
		State:      state,
		AuthURL:    authURL,
		ServerID:   serverID,
		Scopes:     scopes,
		CallbackTo: redirectURI,
	}, nil
}

func (s *Service) handleOAuthCallback(w http.ResponseWriter, r *http.Request, sess *oauthSession) {
	gotState := strings.TrimSpace(r.URL.Query().Get("state"))
	if subtle.ConstantTimeCompare([]byte(gotState), []byte(sess.state)) != 1 {
		http.Error(w, "Invalid OAuth state", http.StatusBadRequest)
		return
	}
	sess.mu.Lock()
	alreadyProcessed := sess.result.Status != "pending" || sess.exchanging
	if !alreadyProcessed {
		sess.exchanging = true
	}
	sess.mu.Unlock()
	if alreadyProcessed {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<!doctype html><html><body><h3>Authorization already processed</h3><p>You may close this tab.</p></body></html>")
		return
	}
	if errCode := strings.TrimSpace(r.URL.Query().Get("error")); errCode != "" {
		desc := strings.TrimSpace(r.URL.Query().Get("error_description"))
		msg := errCode
		if desc != "" {
			msg += ": " + desc
		}
		sess.mu.Lock()
		sess.exchanging = false
		sess.result = PollOAuthResponse{Status: "error", ServerID: sess.serverID, Error: msg}
		sess.mu.Unlock()
		sess.shutdownFn()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<!doctype html><html><body><h3>Authorization cancelled</h3><p>You may close this tab and return to Hoxi.</p></body></html>")
		return
	}

	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		sess.mu.Lock()
		sess.exchanging = false
		sess.mu.Unlock()
		http.Error(w, "Missing authorization code", http.StatusBadRequest)
		return
	}
	exCtx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	tok, scope, expiresAt, err := s.exchangeAuthCode(exCtx, sess, code)
	if err != nil {
		sess.mu.Lock()
		sess.exchanging = false
		sess.result = PollOAuthResponse{Status: "error", ServerID: sess.serverID, Error: err.Error()}
		sess.mu.Unlock()
		sess.shutdownFn()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, "<!doctype html><html><body><h3>Authorization failed</h3><p>Token exchange failed. Please return to Hoxi and try again.</p></body></html>")
		return
	}
	if err := s.persistTokenEntry(sess.serverID, "oauth", tok, scope, sess.serverURL, expiresAt); err != nil {
		sess.mu.Lock()
		sess.exchanging = false
		sess.result = PollOAuthResponse{Status: "error", ServerID: sess.serverID, Error: err.Error()}
		sess.mu.Unlock()
		sess.shutdownFn()
		http.Error(w, "Failed to persist token", http.StatusInternalServerError)
		return
	}
	sess.mu.Lock()
	sess.exchanging = false
	sess.result = PollOAuthResponse{Status: "authorized", ServerID: sess.serverID, Scope: scope}
	sess.mu.Unlock()
	sess.shutdownFn()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, "<!doctype html><html><body style=\"font-family:sans-serif;padding:40px;text-align:center\"><h2>MCP Authorization Complete</h2><p>Credentials saved securely to Hoxi. You can close this tab.</p></body></html>")
}

func (s *Service) exchangeAuthCode(ctx context.Context, sess *oauthSession, code string) (accessToken, scope string, expiresAt int64, err error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {sess.codeVerifier},
		"redirect_uri":  {sess.redirectURI},
		"client_id":     {defaultClientID},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sess.tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", "", 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDiscoveryBodyBytes))
	if err != nil {
		return "", "", 0, err
	}
	var payload struct {
		AccessToken      string `json:"access_token"`
		Scope            string `json:"scope"`
		ExpiresIn        int64  `json:"expires_in"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", "", 0, fmt.Errorf("invalid OAuth token response (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || strings.TrimSpace(payload.AccessToken) == "" {
		msg := strings.TrimSpace(payload.ErrorDescription)
		if msg == "" {
			msg = strings.TrimSpace(payload.Error)
		}
		if msg == "" {
			msg = fmt.Sprintf("OAuth token endpoint returned HTTP %d", resp.StatusCode)
		}
		return "", "", 0, errors.New(msg)
	}
	var expMs int64
	if payload.ExpiresIn > 0 {
		expMs = time.Now().UTC().Add(time.Duration(payload.ExpiresIn) * time.Second).UnixMilli()
	}
	return strings.TrimSpace(payload.AccessToken), strings.TrimSpace(payload.Scope), expMs, nil
}

// PollOAuth returns the current OAuth session status without revealing any secret.
func (s *Service) PollOAuth(state string) PollOAuthResponse {
	s.mu.Lock()
	sess := s.sessions[strings.TrimSpace(state)]
	s.mu.Unlock()
	if sess == nil {
		return PollOAuthResponse{Status: "expired", Error: "Authorization session expired or not found"}
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.result.Status == "pending" && time.Since(sess.createdAt) > defaultOAuthTTL {
		sess.result = PollOAuthResponse{Status: "expired", ServerID: sess.serverID, Error: "OAuth authorization timed out"}
	}
	return sess.result
}

// SaveToken persists a user-supplied Scoped Bearer Token (PAT) in auth.json (0600).
func (s *Service) SaveToken(serverID, serverURL, accessToken, scope string) error {
	id := strings.TrimSpace(serverID)
	if !validServerIDRe.MatchString(id) {
		return fmt.Errorf("invalid MCP server id %q", serverID)
	}
	tok := strings.TrimSpace(accessToken)
	if tok == "" {
		return errors.New("access token is required")
	}
	return s.persistTokenEntry(id, "bearer", tok, strings.TrimSpace(scope), strings.TrimSpace(serverURL), 0)
}

// DeleteToken deletes a stored MCP credential from EngineAuthPath().
func (s *Service) DeleteToken(serverID string) error {
	id := strings.TrimSpace(serverID)
	if id == "" {
		return errors.New("server id is required")
	}
	if err := ocstate.UpdateEngineAuthMap(s.resolvedAuthPath(), true, func(doc map[string]any) (bool, error) {
		changed := false
		for k := range doc {
			if strings.EqualFold(k, "mcp:"+id) {
				delete(doc, k)
				changed = true
			}
		}
		return changed, nil
	}); err != nil {
		return err
	}
	s.notifyChanged(id)
	return nil
}

// ListAuthStatus returns sanitized status entries for all stored "mcp:*" credentials.
func (s *Service) ListAuthStatus() (map[string]TokenStatus, error) {
	doc, err := ocstate.ReadEngineAuthMap(s.resolvedAuthPath())
	if err != nil {
		return nil, err
	}
	nowMs := time.Now().UTC().UnixMilli()
	out := make(map[string]TokenStatus)
	for k, rawEntry := range doc {
		if !strings.HasPrefix(k, "mcp:") {
			continue
		}
		entry, ok := rawEntry.(map[string]any)
		if !ok || entry == nil {
			continue
		}
		id := strings.TrimPrefix(k, "mcp:")
		access, _ := entry["access"].(string)
		authType, _ := entry["type"].(string)
		scope, _ := entry["scope"].(string)
		serverURL, _ := entry["serverUrl"].(string)
		revoked, _ := entry["revoked"].(bool)
		var expMs int64
		if f, ok := entry["expires"].(float64); ok && f > 0 {
			expMs = int64(f)
			if expMs < 1_000_000_000_000 {
				expMs *= 1000
			}
		}
		out[id] = TokenStatus{
			HasToken:  strings.TrimSpace(access) != "",
			AuthType:  authType,
			Scope:     scope,
			ServerURL: serverURL,
			ExpiresAt: expMs,
			Expired:   expMs > 0 && nowMs >= expMs,
			Revoked:   revoked,
		}
	}
	return out, nil
}

func (s *Service) persistTokenEntry(serverID, authType, accessToken, scope, serverURL string, expiresMs int64) error {
	entry := map[string]any{
		"type":      authType,
		"access":    accessToken,
		"updatedAt": time.Now().UTC().UnixMilli(),
	}
	if scope != "" {
		entry["scope"] = scope
	}
	if serverURL != "" {
		entry["serverUrl"] = serverURL
	}
	if expiresMs > 0 {
		entry["expires"] = expiresMs
	}
	if err := ocstate.UpdateEngineAuthMap(s.resolvedAuthPath(), true, func(doc map[string]any) (bool, error) {
		for k := range doc {
			if strings.EqualFold(k, "mcp:"+serverID) {
				delete(doc, k)
			}
		}
		doc["mcp:"+serverID] = entry
		return true, nil
	}); err != nil {
		return err
	}
	s.notifyChanged(serverID)
	return nil
}

func generatePKCE() (verifier, challenge, state string, err error) {
	vBuf := make([]byte, 48)
	if _, err = rand.Read(vBuf); err != nil {
		return "", "", "", err
	}
	verifier = base64.RawURLEncoding.EncodeToString(vBuf)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])

	sBuf := make([]byte, 24)
	if _, err = rand.Read(sBuf); err != nil {
		return "", "", "", err
	}
	state = hex.EncodeToString(sBuf)
	return verifier, challenge, state, nil
}
