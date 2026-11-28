package tunnel

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const testClientID = "550e8400-e29b-41d4-a716-446655440000"
const testToken = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// oneClickCode is the one-time code GoPanel issues when it approves a request
// opened by /api/tunnel/pair/request.
const oneClickCode = "efefefefefefefefefefefefefefefef"

// fakeController plays GoPanel: it issues a credential on pair/exchange, opens
// and polls one-click pairing requests, and hands the tunnel WebSocket to the
// test.
type fakeController struct {
	server *httptest.Server
	conns  chan *websocket.Conn

	mu          sync.Mutex
	state       string // waiting|approved|denied|expired
	pollCount   int
	requestHits int
	rejectReq   bool
	unpairHits  int
	unpairID    string
	unpairToken string
}

func newFakeController(t *testing.T) *fakeController {
	t.Helper()
	fc := &fakeController{conns: make(chan *websocket.Conn, 8), state: PendingWaiting}
	upgrader := websocket.Upgrader{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/tunnel/pair/exchange", func(w http.ResponseWriter, r *http.Request) {
		var req map[string]string
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["code"] != strings.Repeat("ab", 16) && req["code"] != oneClickCode {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 500, "msg": "pairing code is invalid"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "Success", "data": map[string]any{
			"nodeId": 7, "clientId": testClientID, "token": testToken,
		}})
	})
	mux.HandleFunc("/api/tunnel/pair/auto", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "Success", "data": map[string]any{
			"nodeId": 9, "clientId": testClientID, "token": testToken,
		}})
	})
	mux.HandleFunc("/api/tunnel/pair/request", func(w http.ResponseWriter, r *http.Request) {
		fc.mu.Lock()
		fc.requestHits++
		reject := fc.rejectReq
		fc.mu.Unlock()
		if reject {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 500, "msg": "pairing is disabled"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "Success", "data": map[string]any{
			"requestId": "req_1", "userCode": "ABCD-EFGH",
			"expiresAt": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
			"pollToken": "poll-secret",
		}})
	})
	mux.HandleFunc("/api/tunnel/pair/request/", func(w http.ResponseWriter, r *http.Request) {
		fc.mu.Lock()
		fc.pollCount++
		state := fc.state
		fc.mu.Unlock()
		code := ""
		if state == PendingApproved {
			code = oneClickCode
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "Success", "data": map[string]any{
			"state": state, "code": code,
		}})
	})
	mux.HandleFunc("/api/tunnel/connect", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-GoPanel-Tunnel-Client") != testClientID || r.Header.Get("X-GoPanel-Tunnel-Token") != testToken {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		fc.conns <- conn
	})
	mux.HandleFunc("/api/tunnel/unpair", func(w http.ResponseWriter, r *http.Request) {
		fc.mu.Lock()
		fc.unpairHits++
		fc.unpairID = r.Header.Get("X-GoPanel-Tunnel-Client")
		fc.unpairToken = r.Header.Get("X-GoPanel-Tunnel-Token")
		fc.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "Success"})
	})
	fc.server = httptest.NewServer(mux)
	t.Cleanup(fc.server.Close)
	return fc
}

func (fc *fakeController) setPairState(state string) {
	fc.mu.Lock()
	fc.state = state
	fc.mu.Unlock()
}

func (fc *fakeController) rejectRequests() {
	fc.mu.Lock()
	fc.rejectReq = true
	fc.mu.Unlock()
}

func (fc *fakeController) polls() int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.pollCount
}

func (fc *fakeController) requests() int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.requestHits
}

func (fc *fakeController) unpairs() (int, string, string) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.unpairHits, fc.unpairID, fc.unpairToken
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return cond()
}

// oneClickManager wires a manager with a fast poll loop and a real credential
// path so the one-click flow can be exercised.
func oneClickManager(t *testing.T, handler http.Handler) (*Manager, string) {
	t.Helper()
	configPath := filepath.Join(t.TempDir(), "tunnel.json")
	m := NewManager(Options{
		Handler:      handler,
		Version:      "test",
		Hostname:     func() string { return "mac.local" },
		PollInterval: 10 * time.Millisecond,
		PollTimeout:  5 * time.Second,
	})
	m.Configure(NewStore(configPath), 5410)
	t.Cleanup(m.Stop)
	return m, configPath
}

func readFrame(t *testing.T, conn *websocket.Conn) frame {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		f, err := decodeFrame(data)
		if err != nil {
			t.Fatalf("decode frame: %v", err)
		}
		if f.Type == framePing {
			continue
		}
		return f
	}
}

func sendFrame(t *testing.T, conn *websocket.Conn, f frame) {
	t.Helper()
	if err := conn.WriteMessage(websocket.BinaryMessage, encodeFrame(f)); err != nil {
		t.Fatalf("write frame: %v", err)
	}
}

func pairedManager(t *testing.T, handler http.Handler) (*Manager, *websocket.Conn, string) {
	t.Helper()
	fc := newFakeController(t)
	configPath := filepath.Join(t.TempDir(), "tunnel.json")
	m := NewManager(Options{Handler: handler, Version: "test", Hostname: func() string { return "mac.local" }})
	m.Configure(NewStore(configPath), 5410)
	t.Cleanup(m.Stop)
	if err := m.Pair(t.Context(), fc.server.URL, strings.Repeat("ab", 16), "Studio"); err != nil {
		t.Fatalf("pair: %v", err)
	}
	var conn *websocket.Conn
	select {
	case conn = <-fc.conns:
	case <-time.After(5 * time.Second):
		t.Fatal("tunnel did not connect")
	}
	t.Cleanup(func() { _ = conn.Close() })
	return m, conn, configPath
}

func TestPairConnectsAndRegistersGatewayService(t *testing.T) {
	m, conn, configPath := pairedManager(t, http.NotFoundHandler())
	sync := readFrame(t, conn)
	if sync.Type != frameServiceSync {
		t.Fatalf("first frame type = %d, want service sync", sync.Type)
	}
	var payload serviceSync
	if err := json.Unmarshal(sync.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Hostname != "mac.local" || len(payload.Services) != 1 || payload.Services[0].PublicID != ServicePublicID || payload.Services[0].TargetPort != 5410 {
		t.Fatalf("unexpected service sync: %+v", payload)
	}
	info, err := os.Stat(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("credential mode = %v, want 0600", info.Mode().Perm())
	}
	deadline := time.Now().Add(5 * time.Second)
	for m.Status().State != StateOnline && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	status := m.Status()
	if status.State != StateOnline || status.NodeID != 7 || status.Name != "Studio" {
		t.Fatalf("status = %+v", status)
	}
	raw, _ := json.Marshal(status)
	if strings.Contains(string(raw), testToken) {
		t.Fatal("status must not expose the tunnel token")
	}
}

func TestPairRejectsInvalidCode(t *testing.T) {
	fc := newFakeController(t)
	m := NewManager(Options{Handler: http.NotFoundHandler()})
	m.Configure(NewStore(filepath.Join(t.TempDir(), "tunnel.json")), 5410)
	err := m.Pair(t.Context(), fc.server.URL, strings.Repeat("cd", 16), "")
	if err == nil || !strings.Contains(err.Error(), "pairing code is invalid") {
		t.Fatalf("err = %v", err)
	}
	if err := m.Pair(t.Context(), "http://gopanel.example.com", strings.Repeat("ab", 16), ""); err == nil {
		t.Fatal("public plain-HTTP controller must be rejected")
	}
}

func TestStreamForwardsRequestAndStripsCredentials(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Host != "127.0.0.1" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Origin") != "" {
			http.Error(w, "credentials leaked", http.StatusTeapot)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: " + r.URL.RequestURI() + "\n\n"))
		w.(http.Flusher).Flush()
		_, _ = w.Write(append([]byte("data: "), body...))
	})
	_, conn, _ := pairedManager(t, handler)
	readFrame(t, conn) // service sync

	open, _ := jsonFrame(frameOpen, 42, openFrame{
		ServiceID: ServicePublicID, Method: http.MethodPost, RequestURI: "/api/hoxi/sessions?directory=%2Ftmp%2Fwt", HasBody: true,
		Headers: map[string][]string{"Host": {"gopanel.example.com"}, "Authorization": {"Bearer gp"}, "Cookie": {"a=b"}, "Origin": {"https://evil"}},
	})
	sendFrame(t, conn, open)
	sendFrame(t, conn, frame{Type: frameData, StreamID: 42, Payload: encodeData(dataHTTP, []byte("hello"))})
	sendFrame(t, conn, frame{Type: frameEnd, StreamID: 42})

	response := readFrame(t, conn)
	var meta responseFrame
	if response.Type != frameResponse || json.Unmarshal(response.Payload, &meta) != nil || meta.Status != http.StatusOK {
		t.Fatalf("response frame = %d %s", response.Type, response.Payload)
	}
	var body strings.Builder
	for {
		f := readFrame(t, conn)
		if f.Type == frameEnd {
			break
		}
		if f.Type != frameData {
			t.Fatalf("unexpected frame %d: %s", f.Type, f.Payload)
		}
		_, payload, _ := decodeData(f.Payload)
		body.Write(payload)
	}
	if got := body.String(); got != "data: /api/hoxi/sessions?directory=%2Ftmp%2Fwt\n\ndata: hello" {
		t.Fatalf("body = %q", got)
	}
}

func TestStreamRejectsUnknownServiceAndWebSocket(t *testing.T) {
	_, conn, _ := pairedManager(t, http.NotFoundHandler())
	readFrame(t, conn)
	for id, open := range map[uint64]openFrame{
		1: {ServiceID: "other", Method: http.MethodGet, RequestURI: "/healthz"},
		2: {ServiceID: ServicePublicID, Method: http.MethodGet, RequestURI: "/pty/1/connect", Upgrade: true},
		3: {ServiceID: ServicePublicID, Method: http.MethodGet, RequestURI: "//evil.example/x"},
	} {
		f, _ := jsonFrame(frameOpen, id, open)
		sendFrame(t, conn, f)
		got := readFrame(t, conn)
		if got.Type != frameReset || got.StreamID != id {
			t.Fatalf("stream %d: frame = %d %s, want reset", id, got.Type, got.Payload)
		}
	}
}

func TestUnpairDeletesCredential(t *testing.T) {
	m, _, configPath := pairedManager(t, http.NotFoundHandler())
	if err := m.Unpair(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("credential still present: %v", err)
	}
	if m.Status().State != StateDisabled {
		t.Fatalf("state = %s", m.Status().State)
	}
}

func TestUnpairNotifiesControllerWithTunnelCredential(t *testing.T) {
	fc := newFakeController(t)
	configPath := filepath.Join(t.TempDir(), "tunnel.json")
	m := NewManager(Options{Handler: http.NotFoundHandler(), Version: "test", Hostname: func() string { return "mac.local" }})
	m.Configure(NewStore(configPath), 5410)
	t.Cleanup(m.Stop)
	if err := m.Pair(t.Context(), fc.server.URL, strings.Repeat("ab", 16), "Studio"); err != nil {
		t.Fatalf("pair: %v", err)
	}
	conn := <-fc.conns
	t.Cleanup(func() { _ = conn.Close() })

	if err := m.Unpair(); err != nil {
		t.Fatal(err)
	}
	// The remote cleanup is best-effort and runs in the background.
	if !waitFor(t, 2*time.Second, func() bool { hits, _, _ := fc.unpairs(); return hits == 1 }) {
		t.Fatal("expected a background self-unpair call to GoPanel")
	}
	hits, clientID, token := fc.unpairs()
	if hits != 1 || clientID != testClientID || token != testToken {
		t.Fatalf("self-unpair call = (%d, %q, %q), want one call carrying the tunnel credential", hits, clientID, token)
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("credential still present: %v", err)
	}
}

func TestRelayQRInfoRequiresPairing(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "tunnel.json")
	m := NewManager(Options{Handler: http.NotFoundHandler(), Version: "test", Hostname: func() string { return "mac.local" }})
	m.Configure(NewStore(configPath), 5410)
	t.Cleanup(m.Stop)

	if qr := m.RelayQRInfo(); qr.Available {
		t.Fatalf("unpaired QR = %+v, want unavailable", qr)
	}

	fc := newFakeController(t)
	if err := m.Pair(t.Context(), fc.server.URL, strings.Repeat("ab", 16), "Studio"); err != nil {
		t.Fatalf("pair: %v", err)
	}
	conn := <-fc.conns
	t.Cleanup(func() { _ = conn.Close() })

	if !waitFor(t, 5*time.Second, func() bool { return m.RelayQRInfo().Available }) {
		t.Fatal("paired manager should expose a relay QR")
	}
	qr := m.RelayQRInfo()
	if qr.NodeID != 7 || qr.Panel != fc.server.URL || !strings.HasPrefix(qr.QRPng, "data:image/png;base64,") {
		t.Fatalf("relay QR = %+v", qr)
	}
	var payload struct {
		Type   string `json:"type"`
		Panel  string `json:"panel"`
		NodeID uint   `json:"nodeId"`
		Name   string `json:"name"`
	}
	if err := json.Unmarshal([]byte(qr.Payload), &payload); err != nil {
		t.Fatalf("payload = %q: %v", qr.Payload, err)
	}
	if payload.Type != "gopanel-relay" || payload.NodeID != 7 || payload.Panel != fc.server.URL {
		t.Fatalf("payload = %+v", payload)
	}
	if strings.Contains(qr.Payload, testToken) {
		t.Fatal("relay QR must not embed the tunnel token")
	}
}

func TestRejectedCredentialClearsLocalStoreAndStops(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)

	configPath := filepath.Join(t.TempDir(), "tunnel.json")
	m := NewManager(Options{Handler: http.NotFoundHandler(), Hostname: func() string { return "mac.local" }})
	m.Configure(NewStore(configPath), 5410)
	t.Cleanup(m.Stop)
	if err := m.store().Save(Config{ControllerURL: server.URL, NodeID: 7, ClientID: testClientID, Token: testToken, Name: "Studio"}); err != nil {
		t.Fatal(err)
	}

	m.Start()
	if !waitFor(t, 5*time.Second, func() bool { return m.Status().State == StateDisabled }) {
		t.Fatalf("state = %s, want disabled after the credential was rejected", m.Status().State)
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("credential must be removed after rejection: %v", err)
	}
}

func TestPairWithoutStorePathIsRefused(t *testing.T) {
	redeemed := false
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redeemed = true }))
	t.Cleanup(server.Close)
	m := NewManager(Options{Handler: http.NotFoundHandler()})
	if err := m.Pair(t.Context(), server.URL, strings.Repeat("ab", 16), ""); err == nil {
		t.Fatal("pairing must fail when no credential path is configured")
	}
	if redeemed {
		t.Fatal("pairing code must not be redeemed without a credential store")
	}
}

func TestNotifySendsFrameWhileOnlineOnly(t *testing.T) {
	// Wire value shared with gopanel_v2 tunnelFrameNotify.
	if frameNotify != 9 {
		t.Fatalf("frameNotify = %d, must stay 9", frameNotify)
	}
	m := NewManager(Options{Handler: http.NotFoundHandler()})
	if err := m.Notify(map[string]string{"kind": "approval"}); err != ErrOffline {
		t.Fatalf("offline notify err = %v", err)
	}
	m, conn, _ := pairedManager(t, http.NotFoundHandler())
	readFrame(t, conn) // service sync
	deadline := time.Now().Add(5 * time.Second)
	for m.Status().State != StateOnline && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if err := m.Notify(map[string]string{"kind": "approval", "requestId": "per_1"}); err != nil {
		t.Fatal(err)
	}
	f := readFrame(t, conn)
	if f.Type != frameNotify || f.StreamID != 0 || !strings.Contains(string(f.Payload), "per_1") {
		t.Fatalf("frame = %d %d %s", f.Type, f.StreamID, f.Payload)
	}
}

func TestDuplicateStreamIDClosesPreviousWithoutResetOrCrossTalk(t *testing.T) {
	firstStarted := make(chan struct{})
	firstCanceled := make(chan struct{})
	firstRelease := make(chan struct{})
	var firstOnce sync.Once

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/first" {
			firstOnce.Do(func() { close(firstStarted) })
			<-r.Context().Done()
			close(firstCanceled)
			<-firstRelease
			// A stale handler trying to write after its stream ID was reused must be dropped.
			_, _ = w.Write([]byte("stale-first-body"))
			return
		}
		_, _ = w.Write([]byte("fresh-second-body"))
	})

	_, conn, _ := pairedManager(t, handler)
	readFrame(t, conn) // service sync

	open1, _ := jsonFrame(frameOpen, 77, openFrame{
		ServiceID: ServicePublicID, Method: http.MethodGet, RequestURI: "/first",
	})
	sendFrame(t, conn, open1)

	select {
	case <-firstStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first stream did not start")
	}

	open2, _ := jsonFrame(frameOpen, 77, openFrame{
		ServiceID: ServicePublicID, Method: http.MethodGet, RequestURI: "/second",
	})
	sendFrame(t, conn, open2)

	select {
	case <-firstCanceled:
	case <-time.After(5 * time.Second):
		t.Fatal("reused stream ID did not cancel previous stream")
	}
	close(firstRelease)

	resp := readFrame(t, conn)
	var meta responseFrame
	if resp.Type != frameResponse || resp.StreamID != 77 || json.Unmarshal(resp.Payload, &meta) != nil || meta.Status != http.StatusOK {
		t.Fatalf("response frame = %+v", resp)
	}
	data := readFrame(t, conn)
	if data.Type != frameData || data.StreamID != 77 {
		t.Fatalf("data frame = %+v", data)
	}
	_, payload, err := decodeData(data.Payload)
	if err != nil || string(payload) != "fresh-second-body" {
		t.Fatalf("payload = %q, err = %v", string(payload), err)
	}
	end := readFrame(t, conn)
	if end.Type != frameEnd || end.StreamID != 77 {
		t.Fatalf("end frame = %+v", end)
	}
}

func TestStreamWithoutBodyUsesNoBodyAndIgnoresStrayData(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != http.NoBody || r.ContentLength != 0 {
			http.Error(w, "expected http.NoBody and ContentLength 0", http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) != 0 {
			http.Error(w, "unexpected body bytes", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})

	_, conn, _ := pairedManager(t, handler)
	readFrame(t, conn) // service sync

	open, _ := jsonFrame(frameOpen, 88, openFrame{
		ServiceID:  ServicePublicID,
		Method:     http.MethodPost,
		RequestURI: "/api/hoxi/sessions",
		HasBody:    false,
		Headers:    map[string][]string{"Content-Length": {"5"}},
	})
	sendFrame(t, conn, open)
	sendFrame(t, conn, frame{Type: frameData, StreamID: 88, Payload: encodeData(dataHTTP, []byte("stray"))})

	resp := readFrame(t, conn)
	var meta responseFrame
	if resp.Type != frameResponse || json.Unmarshal(resp.Payload, &meta) != nil || meta.Status != http.StatusOK {
		t.Fatalf("response = %d %s", resp.Type, resp.Payload)
	}
	data := readFrame(t, conn)
	_, payload, _ := decodeData(data.Payload)
	if string(payload) != "ok" {
		t.Fatalf("payload = %q, want ok", string(payload))
	}
	if end := readFrame(t, conn); end.Type != frameEnd {
		t.Fatalf("end = %d, want frameEnd", end.Type)
	}
}

func TestStopResetsStatusAndConcurrentRestartsSerialize(t *testing.T) {
	fc := newFakeController(t)
	configPath := filepath.Join(t.TempDir(), "tunnel.json")
	m := NewManager(Options{Handler: http.NotFoundHandler(), Version: "test", Hostname: func() string { return "mac.local" }})
	m.Configure(NewStore(configPath), 5410)
	t.Cleanup(m.Stop)

	if err := m.Pair(t.Context(), fc.server.URL, strings.Repeat("ab", 16), "Studio"); err != nil {
		t.Fatalf("pair: %v", err)
	}
	conn := <-fc.conns
	t.Cleanup(func() { _ = conn.Close() })

	deadline := time.Now().Add(5 * time.Second)
	for m.Status().State != StateOnline && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if m.Status().State != StateOnline {
		t.Fatalf("state before stop = %s, want online", m.Status().State)
	}

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.Start()
		}()
	}
	wg.Wait()

	m.Stop()
	status := m.Status()
	if status.State == StateOnline || status.State == StateConnecting || status.ConnectedAt != nil {
		t.Fatalf("status after Stop() = %+v, want offline with nil ConnectedAt", status)
	}
	if status.State != StateOffline {
		t.Fatalf("state after Stop() = %s, want %s", status.State, StateOffline)
	}
}

func TestPairDoesNotFollowRedirects(t *testing.T) {
	redirectTargetHit := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectTargetHit = true
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "Success", "data": map[string]any{
			"nodeId": 7, "clientId": testClientID, "token": testToken,
		}})
	}))
	t.Cleanup(target.Close)

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/tunnel/pair/exchange", http.StatusFound)
	}))
	t.Cleanup(redirector.Close)

	m := NewManager(Options{Handler: http.NotFoundHandler()})
	m.Configure(NewStore(filepath.Join(t.TempDir(), "tunnel.json")), 5410)
	t.Cleanup(m.Stop)

	if err := m.Pair(t.Context(), redirector.URL, strings.Repeat("ab", 16), "Studio"); err == nil {
		t.Fatal("expected Pair to reject redirect response")
	}
	if redirectTargetHit {
		t.Fatal("Pair followed HTTP redirect and leaked pairing request to redirect target")
	}
}

func TestStartSurfacesCorruptConfigError(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "tunnel.json")
	if err := os.WriteFile(configPath, []byte("{corrupt json"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := NewManager(Options{Handler: http.NotFoundHandler()})
	m.Configure(NewStore(configPath), 5410)
	m.Start()

	status := m.Status()
	if status.State != StateDisabled {
		t.Fatalf("state = %s, want %s", status.State, StateDisabled)
	}
	if !strings.Contains(status.Message, "read tunnel config") {
		t.Fatalf("expected corrupt config error in status.Message, got %q", status.Message)
	}
	matches, err := filepath.Glob(configPath + ".corrupt-*")
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected 1 corrupt backup file, got %v (err=%v)", matches, err)
	}
	raw, err := os.ReadFile(matches[0])
	if err != nil || string(raw) != "{corrupt json" {
		t.Fatalf("corrupt backup = %q (err=%v), want {corrupt json", string(raw), err)
	}
}

func TestStartAutoRegistersWithDefaultRelayController(t *testing.T) {
	fc := newFakeController(t)
	configPath := filepath.Join(t.TempDir(), "tunnel.json")
	m := NewManager(Options{
		Handler:         http.NotFoundHandler(),
		Version:         "test",
		Hostname:        func() string { return "mac.local" },
		DefaultRelayURL: fc.server.URL,
	})
	m.Configure(NewStore(configPath), 5410)
	t.Cleanup(m.Stop)

	m.Start()
	conn := <-fc.conns
	t.Cleanup(func() { _ = conn.Close() })

	if !waitFor(t, 5*time.Second, func() bool { return m.Status().State == StateOnline }) {
		t.Fatalf("state = %s, want online after auto-registration", m.Status().State)
	}
	if !m.RequiresPairingToken() {
		t.Fatal("auto-registered tunnel must require pairing token on incoming tunnel requests")
	}
	wantProxy := fc.server.URL + "/api/tunnel/hoxi-nodes/9/proxy"
	if got := m.RelayProxyURL(); got != wantProxy {
		t.Fatalf("RelayProxyURL() = %q, want %q", got, wantProxy)
	}
}

func TestTunnelHandlesLargeBurstRequestBody(t *testing.T) {
	payload := strings.Repeat("B", 2*1024*1024) // 64 chunks > old 16-chunk cap
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(30 * time.Millisecond)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if string(body) != payload {
			http.Error(w, "incomplete or corrupt request body", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	_, conn, _ := pairedManager(t, handler)
	_ = readFrame(t, conn) // service sync

	open, err := jsonFrame(frameOpen, 42, openFrame{
		ServiceID:  ServicePublicID,
		Method:     http.MethodPost,
		RequestURI: "/api/hoxi/attachments",
		Headers:    map[string][]string{"Content-Type": {"application/json"}},
		HasBody:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sendFrame(t, conn, open)
	for off := 0; off < len(payload); off += chunkSize {
		end := min(off+chunkSize, len(payload))
		sendFrame(t, conn, frame{
			Type:     frameData,
			StreamID: 42,
			Payload:  encodeData(dataHTTP, []byte(payload[off:end])),
		})
	}
	sendFrame(t, conn, frame{Type: frameEnd, StreamID: 42})

	respFrame := readFrame(t, conn)
	if respFrame.Type != frameResponse {
		t.Fatalf("expected frameResponse, got type=%d payload=%q", respFrame.Type, string(respFrame.Payload))
	}
	var resp responseFrame
	if err := json.Unmarshal(respFrame.Payload, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.Status)
	}
}

func TestAutoRelayStopsOnUnauthorizedOrForbidden(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		http.Error(w, `{"code":401,"msg":"unauthorized"}`, http.StatusUnauthorized)
	}))
	defer srv.Close()

	mgr := NewManager(Options{
		Store:           NewStore(filepath.Join(t.TempDir(), "tunnel.json")),
		DefaultRelayURL: srv.URL,
	})
	mgr.Start()
	defer mgr.Stop()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mgr.mu.Lock()
		done := mgr.done
		mgr.mu.Unlock()
		if done != nil {
			select {
			case <-done:
				goto settled
			default:
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected autoRegisterAndRun goroutine to exit promptly on HTTP 401")
settled:
	mu.Lock()
	gotHits := hits
	mu.Unlock()
	if gotHits != 1 {
		t.Fatalf("expected single /api/tunnel/pair/auto attempt on 401, got %d", gotHits)
	}
	if st := mgr.Status(); st.Enabled || st.State != StateDisabled {
		t.Fatalf("unexpected status after 401: %+v", st)
	}
}
