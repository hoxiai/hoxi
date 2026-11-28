package pairing

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func newTestService(t *testing.T, host string) (*Service, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "pairing.json")
	svc := NewService(path, 5417)
	svc.hostname = func() string { return "Studio" }
	svc.lanHost = func() string { return host }
	return svc, path
}

func TestCodeBuildsScannablePayload(t *testing.T) {
	svc, _ := newTestService(t, "192.168.1.20")

	code, err := svc.Code()
	if err != nil {
		t.Fatalf("Code: %v", err)
	}
	if !code.Available {
		t.Fatal("expected available code when a LAN host exists")
	}
	if code.Type != "hoxi" {
		t.Fatalf("type = %q, want hoxi", code.Type)
	}
	if code.URL != "http://192.168.1.20:5417" {
		t.Fatalf("url = %q", code.URL)
	}
	if code.Port != 5417 || code.Host != "192.168.1.20" || code.Hostname != "Studio" {
		t.Fatalf("unexpected payload: %+v", code.Payload)
	}
	if len(code.Token) != 64 {
		t.Fatalf("token length = %d, want 64", len(code.Token))
	}
	if !strings.HasPrefix(code.QRPng, "data:image/png;base64,") {
		t.Fatalf("qrPng prefix = %q", code.QRPng)
	}
}

func TestCodePersistsTokenWith0600(t *testing.T) {
	svc, path := newTestService(t, "10.0.0.5")

	first, err := svc.Code()
	if err != nil {
		t.Fatalf("Code: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("token perms = %o, want 600", perm)
	}
	if !strings.Contains(codeTokenString(t, path), first.Token) {
		t.Fatal("token file must hold the issued token")
	}

	again := NewService(path, 5417)
	again.hostname = svc.hostname
	again.lanHost = svc.lanHost
	second, err := again.Code()
	if err != nil {
		t.Fatalf("Code (reload): %v", err)
	}
	if second.Token != first.Token {
		t.Fatalf("token changed across restarts: %q != %q", second.Token, first.Token)
	}
}

func TestCodeWithoutLANHostIsUnavailable(t *testing.T) {
	svc, _ := newTestService(t, "")

	code, err := svc.Code()
	if err != nil {
		t.Fatalf("Code: %v", err)
	}
	if code.Available || code.URL != "" || code.QRPng != "" {
		t.Fatalf("expected unavailable code, got %+v", code)
	}
}

func TestPrimaryLANIPv4IsNeverLoopbackOrPublic(t *testing.T) {
	got := primaryLANIPv4()
	if got == "" {
		t.Skip("no LAN address on this host")
	}
	ip := net.ParseIP(got)
	if ip == nil || ip.To4() == nil {
		t.Fatalf("primaryLANIPv4 = %q, not an IPv4 address", got)
	}
	v4 := ip.To4()
	if v4.IsLoopback() {
		t.Fatalf("primaryLANIPv4 = %q must not be loopback", got)
	}
	if !v4.IsPrivate() && !isCGNATIPv4(v4) && !v4.IsLinkLocalUnicast() {
		t.Fatalf("primaryLANIPv4 = %q must not be a public IPv4 address", got)
	}
}

func TestSelectLANIPv4NeverFallsBackToPublic(t *testing.T) {
	if got := selectLANIPv4([]net.IP{net.ParseIP("8.8.8.8"), net.ParseIP("203.0.113.10"), net.ParseIP("127.0.0.1")}); got != "" {
		t.Fatalf("selectLANIPv4(public + loopback) = %q, want empty", got)
	}
	if got := selectLANIPv4([]net.IP{net.ParseIP("8.8.8.8"), net.ParseIP("169.254.10.20")}); got != "169.254.10.20" {
		t.Fatalf("selectLANIPv4(public + link-local) = %q, want 169.254.10.20", got)
	}
	if got := selectLANIPv4([]net.IP{net.ParseIP("169.254.10.20"), net.ParseIP("100.100.10.5")}); got != "100.100.10.5" {
		t.Fatalf("selectLANIPv4(link-local + CGNAT) = %q, want 100.100.10.5", got)
	}
	if got := selectLANIPv4([]net.IP{net.ParseIP("100.100.10.5"), net.ParseIP("192.168.1.9")}); got != "192.168.1.9" {
		t.Fatalf("selectLANIPv4(CGNAT + RFC1918) = %q, want 192.168.1.9", got)
	}
	if got := selectLANIPv4([]net.IP{net.ParseIP("172.17.0.1"), net.ParseIP("192.168.64.1"), net.ParseIP("192.168.1.25")}); got != "192.168.1.25" {
		t.Fatalf("selectLANIPv4(docker + vm + wifi) = %q, want 192.168.1.25", got)
	}
}

func TestCodeIncludesPeerLANURLsWhenMultipleInterfacesExist(t *testing.T) {
	svc, _ := newTestService(t, "192.168.1.20")
	svc.lanPeers = func() []string {
		return []string{"192.168.1.20", "10.0.0.15", "100.90.1.2"}
	}

	code, err := svc.Code()
	if err != nil {
		t.Fatalf("Code: %v", err)
	}
	wantPeers := []string{"http://10.0.0.15:5417", "http://100.90.1.2:5417"}
	if len(code.Peers) != len(wantPeers) || code.Peers[0] != wantPeers[0] || code.Peers[1] != wantPeers[1] {
		t.Fatalf("code.Peers = %v, want %v", code.Peers, wantPeers)
	}
}

func TestCodeIncludesRelayWhenConfigured(t *testing.T) {
	svc, _ := newTestService(t, "192.168.1.20")
	svc.SetRelayURL(func() string { return "https://abc123.node.hoxi.ai" })

	code, err := svc.Code()
	if err != nil {
		t.Fatalf("Code: %v", err)
	}
	if code.Relay != "https://abc123.node.hoxi.ai" {
		t.Fatalf("relay = %q", code.Relay)
	}
	if len(code.RelayToken) != 64 || code.RelayToken == code.Token {
		t.Fatalf("relayToken = %q (len=%d), want distinct 64-hex token from LAN token %q", code.RelayToken, len(code.RelayToken), code.Token)
	}
	if code.URL != "http://192.168.1.20:5417" {
		t.Fatalf("url = %q", code.URL)
	}
}

func TestCodeOmitsRelayWhenUnset(t *testing.T) {
	svc, _ := newTestService(t, "192.168.1.20")

	code, err := svc.Code()
	if err != nil {
		t.Fatalf("Code: %v", err)
	}
	if code.Relay != "" || code.RelayToken != "" {
		t.Fatalf("relay = %q, relayToken = %q, want both empty", code.Relay, code.RelayToken)
	}
}

func TestAuthorizeIsolatesLANAndRelayTokens(t *testing.T) {
	svc, path := newTestService(t, "192.168.1.20")
	svc.SetRelayURL(func() string { return "https://abc123.node.hoxi.ai" })

	code, err := svc.Code()
	if err != nil {
		t.Fatalf("Code: %v", err)
	}
	lanReq := httptest.NewRequest(http.MethodGet, "/api/hoxi/bootstrap", nil)
	lanReq.Header.Set("X-Auth", code.Token)
	relayReq := httptest.NewRequest(http.MethodGet, "/api/hoxi/bootstrap", nil)
	relayReq.Header.Set("X-Auth", code.RelayToken)

	if !svc.Authorize(lanReq) {
		t.Fatal("LAN token must authorize LAN request")
	}
	if svc.Authorize(relayReq) {
		t.Fatal("relay token must NOT authorize LAN request")
	}
	if !svc.AuthorizeRelay(relayReq) {
		t.Fatal("relay token must authorize relay request")
	}
	if svc.AuthorizeRelay(lanReq) {
		t.Fatal("LAN token must NOT authorize relay request")
	}

	// Verify upgrading a legacy single-token file preserves the LAN token and
	// mints a distinct relay token.
	legacyToken := strings.Repeat("a", 64)
	if err := os.WriteFile(path, []byte(`{"token":"`+legacyToken+`"}`), 0o600); err != nil {
		t.Fatalf("write legacy token: %v", err)
	}
	reloaded := NewService(path, 5417)
	gotLAN, err := reloaded.Token()
	if err != nil || gotLAN != legacyToken {
		t.Fatalf("reloaded Token() = %q (err=%v), want %q", gotLAN, err, legacyToken)
	}
	gotRelay, err := reloaded.RelayToken()
	if err != nil || len(gotRelay) != 64 || gotRelay == legacyToken {
		t.Fatalf("reloaded RelayToken() = %q (err=%v), want distinct 64-hex token", gotRelay, err)
	}
}

func TestRotateChangesTokenAndInvalidatesOld(t *testing.T) {
	svc, _ := newTestService(t, "192.168.1.20")
	first, err := svc.Code()
	if err != nil {
		t.Fatalf("Code: %v", err)
	}
	authorize := func(token string) bool {
		req := httptest.NewRequest(http.MethodGet, "/api/hoxi/bootstrap", nil)
		req.Header.Set("X-Auth", token)
		return svc.Authorize(req)
	}
	if !authorize(first.Token) {
		t.Fatal("first token should authorize")
	}

	rotated, err := svc.Rotate()
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if rotated.Token == first.Token {
		t.Fatal("rotate must issue a new token")
	}
	if authorize(first.Token) {
		t.Fatal("old token must be rejected after rotation")
	}
	if !authorize(rotated.Token) {
		t.Fatal("rotated token should authorize")
	}
}

func TestAuthorizeMatchesPairingToken(t *testing.T) {
	svc, _ := newTestService(t, "192.168.1.5")
	code, err := svc.Code()
	if err != nil {
		t.Fatalf("Code: %v", err)
	}

	cases := []struct {
		name  string
		field string
		value string
		want  bool
	}{
		{"x-auth", "X-Auth", code.Token, true},
		{"bearer", "Authorization", "Bearer " + code.Token, true},
		{"wrong token", "X-Auth", strings.Repeat("f", 64), false},
		{"missing token", "X-Auth", "", false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/api/hoxi/bootstrap", nil)
		if tc.value != "" {
			req.Header.Set(tc.field, tc.value)
		}
		if got := svc.Authorize(req); got != tc.want {
			t.Errorf("%s: Authorize = %v, want %v", tc.name, got, tc.want)
		}
	}
	if svc.Authorize(nil) {
		t.Error("nil request must not authorize")
	}
}

func TestAuthorizeWithoutTokenHeaderDoesNotCreateTokenFile(t *testing.T) {
	svc, path := newTestService(t, "192.168.1.5")
	req := httptest.NewRequest(http.MethodGet, "/api/hoxi/bootstrap", nil)
	if svc.Authorize(req) {
		t.Fatal("request without token must not authorize")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unauthenticated request should not create %s: err = %v", path, err)
	}
}

func TestCorruptTokenFileIsBackedUpBeforeRegeneration(t *testing.T) {
	svc, path := newTestService(t, "192.168.1.5")
	if err := os.WriteFile(path, []byte("{not-json"), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	code, err := svc.Code()
	if err != nil {
		t.Fatalf("Code: %v", err)
	}
	if len(code.Token) != 64 {
		t.Fatalf("token = %q, want 64-hex token", code.Token)
	}
	matches, err := filepath.Glob(path + ".corrupt-*")
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected 1 corrupt backup file, got %v (err=%v)", matches, err)
	}
	raw, err := os.ReadFile(matches[0])
	if err != nil || string(raw) != "{not-json" {
		t.Fatalf("corrupt backup content = %q (err=%v), want {not-json", string(raw), err)
	}
}

func codeTokenString(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	var rec struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("unmarshal token: %v", err)
	}
	return rec.Token
}

type handlerRoundTripper struct {
	handler    http.Handler
	remoteAddr string
}

func (h handlerRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	if h.remoteAddr != "" {
		clone.RemoteAddr = h.remoteAddr
	} else {
		clone.RemoteAddr = "127.0.0.1:54321"
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, clone)
	return rec.Result(), nil
}

func TestShortCodeExchangeLifecycleAndLimits(t *testing.T) {
	now := time.Date(2026, 11, 19, 14, 0, 0, 0, time.UTC)
	ex := NewShortCodeExchange(func() time.Time { return now })

	pubID, err := NewShortCodeRequestID(now)
	if err != nil {
		t.Fatal(err)
	}
	ticketPayload := `{"type":"hoxi","host":"studio"}`
	code1, cancel1, exp1, err := ex.Publish("peer-a", pubID, ticketPayload, now.Add(5*time.Minute).UnixMilli())
	if err != nil {
		t.Fatalf("Publish failed: %v", err)
	}
	if !ValidShortCode(code1) || code1 == ReservedDemoShortCode {
		t.Fatalf("unexpected allocated code %q", code1)
	}
	if exp1 > now.Add(MaxShortCodeTTL).UnixMilli() {
		t.Fatalf("TTL exceeded 60s cap: %d", exp1)
	}
	codeRetry, cancelRetry, expRetry, err := ex.Publish("peer-a", pubID, ticketPayload, exp1)
	if err != nil || codeRetry != code1 || cancelRetry != cancel1 || expRetry != exp1 {
		t.Fatalf("idempotent retry mismatch: %s %s %d err=%v", codeRetry, cancelRetry, expRetry, err)
	}
	if _, _, _, err := ex.Publish("peer-a", pubID, `{"type":"hoxi","host":"other"}`, exp1); !errors.Is(err, ErrShortCodeConflict) {
		t.Fatalf("expected ErrShortCodeConflict, got %v", err)
	}

	winnerID, _ := NewShortCodeRequestID(now)
	gotTicket, _, err := ex.Redeem("peer-b", winnerID, code1)
	if err != nil || gotTicket != ticketPayload {
		t.Fatalf("winner redeem failed: %q err=%v", gotTicket, err)
	}
	if gotRetry, _, err := ex.Redeem("peer-b", winnerID, code1); err != nil || gotRetry != ticketPayload {
		t.Fatalf("winner retry failed: %q err=%v", gotRetry, err)
	}
	loserID, _ := NewShortCodeRequestID(now)
	if _, _, err := ex.Redeem("peer-c", loserID, code1); !errors.Is(err, ErrShortCodeUnavailable) {
		t.Fatalf("expected second claimant rejected, got %v", err)
	}
	demoID, _ := NewShortCodeRequestID(now)
	if _, _, err := ex.Redeem("peer-d", demoID, ReservedDemoShortCode); !errors.Is(err, ErrInvalidShortCode) {
		t.Fatalf("expected 888888 rejected, got %v", err)
	}
	if err := ex.Cancel("peer-a", code1, cancel1); err != nil {
		t.Fatalf("Cancel failed: %v", err)
	}
	if _, _, err := ex.Redeem("peer-b", winnerID, code1); !errors.Is(err, ErrShortCodeUnavailable) {
		t.Fatalf("expected cancelled code unavailable, got %v", err)
	}

	now = now.Add(2 * time.Minute)
	for i := 0; i < shortCodePublishPerMinLimit; i++ {
		id, _ := NewShortCodeRequestID(now)
		if _, _, _, err := ex.Publish("peer-rate", id, ticketPayload, 0); err != nil {
			t.Fatalf("publish %d failed: %v", i, err)
		}
	}
	id7, _ := NewShortCodeRequestID(now)
	if _, _, _, err := ex.Publish("peer-rate", id7, ticketPayload, 0); !errors.Is(err, ErrShortCodeRateLimited) {
		t.Fatalf("expected ErrShortCodeRateLimited, got %v", err)
	}

	// Abusive retries from a rate-limited IP must NOT consume global quota and
	// starve other legitimate peers.
	for i := 0; i < shortCodeGlobalPerMinLimit+50; i++ {
		id, _ := NewShortCodeRequestID(now)
		if _, _, _, err := ex.Publish("peer-rate", id, ticketPayload, 0); !errors.Is(err, ErrShortCodeRateLimited) {
			t.Fatalf("abusive retry %d err = %v, want ErrShortCodeRateLimited", i, err)
		}
	}
	otherID, _ := NewShortCodeRequestID(now)
	if _, _, _, err := ex.Publish("peer-innocent", otherID, ticketPayload, 0); err != nil {
		t.Fatalf("innocent peer must not be starved by rate-limited peer: %v", err)
	}
}

func TestServiceShortCodeDesktopFlowStripsE2EEKey(t *testing.T) {
	now := time.Now().UTC()
	ex := NewShortCodeExchange(func() time.Time { return now })
	svc, _ := newTestService(t, "192.168.1.42")
	svc.SetRelayURL(func() string { return "https://relay.hoxi.example" })
	svc.SetShortCodeTransportForTest(handlerRoundTripper{handler: ex.Handler()})

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	req := httptest.NewRequest(http.MethodPost, "/api/hoxi/pairing/short-code", bytes.NewReader([]byte(`{"relayUrl":"https://link.hoxi.example"}`)))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST short-code = %d %s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", cc)
	}
	var pub PublishedShortCode
	if err := json.Unmarshal(rec.Body.Bytes(), &pub); err != nil {
		t.Fatal(err)
	}

	mobile, err := NewShortCodeClient("https://link.hoxi.example", handlerRoundTripper{handler: ex.Handler(), remoteAddr: "127.0.0.1:4444"}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	claim := &ShortCodeClaim{}
	if !strings.Contains(claim.String(), "REDACTED") {
		t.Fatalf("expected redacted claim string, got %q", claim.String())
	}
	rawTicket, _, err := mobile.Redeem(context.Background(), pub.Code, claim)
	if err != nil {
		t.Fatalf("Redeem failed: %v", err)
	}
	e2eeKey, err := svc.E2EEKey()
	if err != nil || e2eeKey == "" {
		t.Fatalf("E2EEKey failed: %v", err)
	}
	if strings.Contains(rawTicket, e2eeKey) || strings.Contains(strings.ToLower(rawTicket), "e2eekey") {
		t.Fatalf("e2eeKey must never appear in short-code ticket: %s", rawTicket)
	}
	var decoded ShortCodeTicket
	if err := json.Unmarshal([]byte(rawTicket), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.KEX != KEXAlgorithm || decoded.Relay != "https://relay.hoxi.example" || decoded.RelayToken == "" {
		t.Fatalf("unexpected decoded ticket: %+v", decoded)
	}

	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, httptest.NewRequest(http.MethodDelete, "/api/hoxi/pairing/short-code", nil))
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE short-code = %d %s", delRec.Code, delRec.Body.String())
	}
}

func TestShortCodeRateLimitAggregatesIPv6Slash64(t *testing.T) {
	if got := normalizeRateLimitIP("[2001:db8:1:2::1]:44321"); got != "2001:db8:1:2::/64" {
		t.Fatalf("IPv6 with port = %q, want 2001:db8:1:2::/64", got)
	}
	if got := normalizeRateLimitIP("2001:db8:1:2::ffff"); got != "2001:db8:1:2::/64" {
		t.Fatalf("bare IPv6 = %q, want 2001:db8:1:2::/64", got)
	}
	if got := normalizeRateLimitIP("[2001:db8:1:3::1]:44321"); got != "2001:db8:1:3::/64" {
		t.Fatalf("distinct /64 = %q, want 2001:db8:1:3::/64", got)
	}
	if got := normalizeRateLimitIP("[::1]:54321"); got != "::1" {
		t.Fatalf("loopback IPv6 = %q, want ::1", got)
	}
	if got := normalizeRateLimitIP("[::ffff:198.51.100.42]:54321"); got != "198.51.100.42" {
		t.Fatalf("IPv4-mapped IPv6 = %q, want 198.51.100.42", got)
	}

	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	ex := NewShortCodeExchange(func() time.Time { return now })
	handler := ex.Handler()

	// Rotating interface IDs inside the same /64 must share one publish bucket.
	for i := 0; i < shortCodePublishPerMinLimit; i++ {
		id, _ := NewShortCodeRequestID(now)
		body, _ := json.Marshal(map[string]any{"request_id": id, "ticket": "t"})
		req := httptest.NewRequest(http.MethodPost, "/v1/codes", bytes.NewReader(body))
		req.RemoteAddr = "[2001:db8:1:2::" + string(rune('1'+i)) + "]:50000"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("ipv6 attempt %d status = %d, want 201", i+1, rec.Code)
		}
	}
	overID, _ := NewShortCodeRequestID(now)
	overBody, _ := json.Marshal(map[string]any{"request_id": overID, "ticket": "t"})
	overReq := httptest.NewRequest(http.MethodPost, "/v1/codes", bytes.NewReader(overBody))
	overReq.RemoteAddr = "[2001:db8:1:2::beef]:50000"
	overRec := httptest.NewRecorder()
	handler.ServeHTTP(overRec, overReq)
	if overRec.Code != http.StatusTooManyRequests {
		t.Fatalf("7th attempt from same IPv6 /64 status = %d, want 429", overRec.Code)
	}

	// A client in a different /64 remains unaffected.
	otherID, _ := NewShortCodeRequestID(now)
	otherBody, _ := json.Marshal(map[string]any{"request_id": otherID, "ticket": "t"})
	otherReq := httptest.NewRequest(http.MethodPost, "/v1/codes", bytes.NewReader(otherBody))
	otherReq.RemoteAddr = "[2001:db8:1:9::1]:50000"
	otherRec := httptest.NewRecorder()
	handler.ServeHTTP(otherRec, otherReq)
	if otherRec.Code != http.StatusCreated {
		t.Fatalf("different IPv6 /64 status = %d, want 201", otherRec.Code)
	}
}

func TestPairingCodeAndShortCodeIncludeRelayDeviceID(t *testing.T) {
	svc := NewService(filepath.Join(t.TempDir(), "pairing.json"), 5417)
	svc.lanHost = func() string { return "192.168.1.20" }
	svc.lanPeers = func() []string { return []string{"192.168.1.20"} }
	svc.SetRelayDeviceID(func() string { return "dev_abc123" })

	// Without an active relay URL, relayDeviceId stays omitted.
	noRelayCode, err := svc.Code()
	if err != nil {
		t.Fatal(err)
	}
	if noRelayCode.RelayDeviceID != "" {
		t.Fatalf("RelayDeviceID without relay = %q, want empty", noRelayCode.RelayDeviceID)
	}

	svc.SetRelayURL(func() string { return "https://alice.node.example.test" })
	withRelayCode, err := svc.Code()
	if err != nil {
		t.Fatal(err)
	}
	if withRelayCode.RelayDeviceID != "dev_abc123" {
		t.Fatalf("Code().RelayDeviceID = %q, want dev_abc123", withRelayCode.RelayDeviceID)
	}
	ticket, err := svc.ShortCodeTicket()
	if err != nil {
		t.Fatal(err)
	}
	if ticket.RelayDeviceID != "dev_abc123" {
		t.Fatalf("ShortCodeTicket().RelayDeviceID = %q, want dev_abc123", ticket.RelayDeviceID)
	}
}

func TestShortCodeTransportDoesNotNegotiateHTTP2OverTLS(t *testing.T) {
	// Warm up DefaultTransport so its TLSClientConfig.NextProtos includes "h2".
	_ = http.DefaultTransport.(*http.Transport).Clone()

	tr := newShortCodeTransport(true)
	if tr.TLSClientConfig != nil && len(tr.TLSClientConfig.NextProtos) > 0 {
		t.Fatalf("newShortCodeTransport must not inherit NextProtos=%v", tr.TLSClientConfig.NextProtos)
	}

	// Serve a real TLS + HTTP/2 server over an in-memory net.Pipe listener so
	// the test exercises real ALPN negotiation without binding a TCP socket.
	conns := make(chan net.Conn, 4)
	closed := make(chan struct{})
	pl := &inMemoryPipeListener{conns: conns, closed: closed}

	now := time.Now().UTC()
	ex := NewShortCodeExchange(func() time.Time { return now })
	srv := httptest.NewUnstartedServer(ex.Handler())
	_ = srv.Listener.Close()
	srv.Listener = pl
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	defer tr.CloseIdleConnections()

	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, ServerName: "example.com"}
	tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		clientConn, serverConn := net.Pipe()
		select {
		case conns <- serverConn:
			return clientConn, nil
		case <-closed:
			_ = clientConn.Close()
			_ = serverConn.Close()
			return nil, net.ErrClosed
		case <-ctx.Done():
			_ = clientConn.Close()
			_ = serverConn.Close()
			return nil, ctx.Err()
		}
	}

	client, err := NewShortCodeClient("https://example.com", tr, func() time.Time { return now })
	if err != nil {
		t.Fatalf("NewShortCodeClient: %v", err)
	}
	pub, err := client.Publish(context.Background(), `{"type":"hoxi","url":"http://192.168.1.2:5417","token":"tok","kex":"x25519"}`, MaxShortCodeTTL)
	if err != nil {
		t.Fatalf("Publish against HTTP/2 TLS server failed: %v", err)
	}
	if !ValidShortCode(pub.Code) {
		t.Fatalf("unexpected short code %q", pub.Code)
	}
}

func TestCodeOmitsLinkLocalFromPeersWhenPrimaryLANExists(t *testing.T) {
	svc := NewService(filepath.Join(t.TempDir(), "pairing.json"), 5417)
	svc.lanHost = func() string { return "192.168.1.20" }
	svc.lanPeers = func() []string {
		return []string{"192.168.1.20", "169.254.79.137", "100.64.0.12"}
	}
	code, err := svc.Code()
	if err != nil {
		t.Fatalf("Code: %v", err)
	}
	if code.URL != "http://192.168.1.20:5417" {
		t.Fatalf("URL = %q, want http://192.168.1.20:5417", code.URL)
	}
	for _, p := range code.Peers {
		if strings.Contains(p, "169.254.") {
			t.Fatalf("link-local peer leaked into QR peers: %v", code.Peers)
		}
	}
	if len(code.Peers) != 1 || code.Peers[0] != "http://100.64.0.12:5417" {
		t.Fatalf("Peers = %v, want [http://100.64.0.12:5417]", code.Peers)
	}
}

type inMemoryPipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
}

func (l *inMemoryPipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *inMemoryPipeListener) Close() error {
	select {
	case <-l.closed:
	default:
		close(l.closed)
	}
	return nil
}

func (l *inMemoryPipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 443}
}
