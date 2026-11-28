package cloudflared

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeHandle struct {
	done chan struct{}
	once sync.Once
}

func (h *fakeHandle) close()      { h.once.Do(func() { close(h.done) }) }
func (h *fakeHandle) Wait() error { <-h.done; return nil }
func (h *fakeHandle) Kill() error { h.close(); return nil }

// fakeRun reports a registered connection, then blocks until the context is
// cancelled so the supervisor sees a long-lived process.
func fakeRun(ctx context.Context, _ string, _ []string, _ []string, onLine func(string)) (handle, error) {
	h := &fakeHandle{done: make(chan struct{})}
	go func() {
		onLine("INF Registered tunnel connection connIndex=0")
		<-ctx.Done()
		h.close()
	}()
	return h, nil
}

func waitFor(t *testing.T, fn func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func TestStoreWritesWith0600(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cloudflared.json")
	store := NewStore(path)
	if err := store.Save(Config{Enabled: true, Token: "secret", Hostname: "abc.node.hoxi.ai"}); err != nil {
		t.Fatalf("save: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("perms = %o, want 600", perm)
	}
	cfg, err := store.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !cfg.Enabled || cfg.Token != "secret" || cfg.Hostname != "abc.node.hoxi.ai" {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestManagerDisabledWithoutConfig(t *testing.T) {
	m := NewManager(Options{
		Store:   NewStore(filepath.Join(t.TempDir(), "cloudflared.json")),
		Resolve: func() string { return "" },
		Run:     fakeRun,
	})
	m.Start()
	if st := m.Status(); st.State != StateDisabled || st.Enabled {
		t.Fatalf("status = %+v, want disabled", st)
	}
}

func TestManagerReportsMissingBinary(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "cloudflared.json"))
	if err := store.Save(Config{Enabled: true, Token: "token"}); err != nil {
		t.Fatalf("save: %v", err)
	}
	m := NewManager(Options{Store: store, Resolve: func() string { return "" }, Run: fakeRun})
	m.Start()
	if !waitFor(t, func() bool { return m.Status().State == StateMissing }) {
		t.Fatalf("status = %+v, want missing", m.Status())
	}
}

func TestManagerEnableConnectsAndDisableStops(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "cloudflared.json"))
	m := NewManager(Options{
		Store:   store,
		Resolve: func() string { return "/usr/local/bin/cloudflared" },
		Run:     fakeRun,
	})
	if err := m.Enable("cf-connector-token", "abc.node.hoxi.ai"); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if !waitFor(t, func() bool { return m.Status().State == StateOnline }) {
		t.Fatalf("status = %+v, want online", m.Status())
	}
	st := m.Status()
	if !st.Enabled || !st.HasToken || st.Hostname != "abc.node.hoxi.ai" {
		t.Fatalf("status = %+v", st)
	}
	if m.Hostname() != "abc.node.hoxi.ai" {
		t.Fatalf("Hostname() = %q", m.Hostname())
	}
	// The connector token must never appear in the status payload.
	raw, _ := json.Marshal(st)
	if strings.Contains(string(raw), "cf-connector-token") {
		t.Fatal("status leaked the connector token")
	}

	if err := m.Disable(); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if st := m.Status(); st.State != StateDisabled || st.Enabled {
		t.Fatalf("status after disable = %+v", st)
	}
	if got := m.Hostname(); got != "" {
		t.Fatalf("Hostname() after disable = %q, want empty", got)
	}
}

func TestManagerNormalizesHostnameURL(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "cloudflared.json"))
	m := NewManager(Options{
		Store:   store,
		Resolve: func() string { return "/usr/local/bin/cloudflared" },
		Run:     fakeRun,
	})
	t.Cleanup(m.Stop)
	if err := m.Enable("cf-token", "  https://abc.node.hoxi.ai/path/  "); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if got := m.Hostname(); got != "abc.node.hoxi.ai" {
		t.Fatalf("Hostname() = %q, want abc.node.hoxi.ai", got)
	}
	if got := m.Status().Hostname; got != "abc.node.hoxi.ai" {
		t.Fatalf("Status().Hostname = %q, want abc.node.hoxi.ai", got)
	}
	cfg, err := store.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Hostname != "abc.node.hoxi.ai" {
		t.Fatalf("persisted hostname = %q, want abc.node.hoxi.ai", cfg.Hostname)
	}
}

func TestStoreBacksUpCorruptConfigFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cloudflared.json")
	if err := os.WriteFile(path, []byte("{corrupt-json"), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	store := NewStore(path)
	if _, err := store.Load(); err == nil {
		t.Fatal("expected error loading corrupt config")
	}
	matches, err := filepath.Glob(path + ".corrupt-*")
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected 1 corrupt backup file, got %v (err=%v)", matches, err)
	}
	raw, err := os.ReadFile(matches[0])
	if err != nil || string(raw) != "{corrupt-json" {
		t.Fatalf("corrupt backup = %q (err=%v), want {corrupt-json", string(raw), err)
	}
}

func TestLineWriterCapsUnboundedLines(t *testing.T) {
	var lines []string
	w := &lineWriter{onLine: func(s string) { lines = append(lines, s) }}
	chunk := strings.Repeat("x", maxLineBufferBytes+100)
	if _, err := w.Write([]byte(chunk)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(w.buf) > maxLineBufferBytes {
		t.Fatalf("len(w.buf) = %d, exceeds maxLineBufferBytes %d", len(w.buf), maxLineBufferBytes)
	}
	if len(lines) != 1 || len(lines[0]) != maxLineBufferBytes {
		t.Fatalf("flushed lines = %d (first len %d), want 1 line of %d bytes", len(lines), len(lines[0]), maxLineBufferBytes)
	}
}

func TestManagerEnableRejectsEmptyToken(t *testing.T) {
	m := NewManager(Options{
		Store:   NewStore(filepath.Join(t.TempDir(), "cloudflared.json")),
		Resolve: func() string { return "" },
		Run:     fakeRun,
	})
	if err := m.Enable("  ", "abc.node.hoxi.ai"); err == nil {
		t.Fatal("expected an error for an empty token")
	}
	if m.Status().HasSavedToken {
		t.Fatal("expected HasSavedToken=false when no token is saved")
	}
}

func TestManagerReEnableReusesSavedTokenAfterDisable(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "cloudflared.json"))
	var mu sync.Mutex
	var seenTokens []string
	captureRun := func(ctx context.Context, _ string, env []string, _ []string, onLine func(string)) (handle, error) {
		for _, kv := range env {
			if tok, ok := strings.CutPrefix(kv, "TUNNEL_TOKEN="); ok {
				mu.Lock()
				seenTokens = append(seenTokens, tok)
				mu.Unlock()
			}
		}
		return fakeRun(ctx, "", env, nil, onLine)
	}

	m := NewManager(Options{
		Store:   store,
		Resolve: func() string { return "/usr/local/bin/cloudflared" },
		Run:     captureRun,
	})
	t.Cleanup(m.Stop)

	if st := m.Status(); st.HasSavedToken {
		t.Fatalf("expected initial HasSavedToken=false, got %+v", st)
	}
	if err := m.Enable("cf-saved-token", "abc.node.hoxi.ai"); err != nil {
		t.Fatalf("initial enable: %v", err)
	}
	if !waitFor(t, func() bool { return m.Status().State == StateOnline }) {
		t.Fatalf("status = %+v, want online", m.Status())
	}
	if !m.Status().HasSavedToken {
		t.Fatalf("expected HasSavedToken=true after enable, got %+v", m.Status())
	}

	if err := m.Disable(); err != nil {
		t.Fatalf("disable: %v", err)
	}
	disabledStatus := m.Status()
	if disabledStatus.Enabled || disabledStatus.State != StateDisabled || !disabledStatus.HasSavedToken || !disabledStatus.HasToken {
		t.Fatalf("status after disable = %+v, want disabled with HasSavedToken=true", disabledStatus)
	}

	// Re-enable with empty token and updated hostname must reuse the retained token.
	if err := m.Enable("", "next.node.hoxi.ai"); err != nil {
		t.Fatalf("re-enable with empty token: %v", err)
	}
	if !waitFor(t, func() bool { return m.Status().State == StateOnline }) {
		t.Fatalf("status after re-enable = %+v, want online", m.Status())
	}
	if st := m.Status(); !st.Enabled || !st.HasSavedToken || st.Hostname != "next.node.hoxi.ai" {
		t.Fatalf("unexpected status after re-enable: %+v", st)
	}

	// Disable again and re-enable with both blank token and blank hostname (1-click re-enable).
	if err := m.Disable(); err != nil {
		t.Fatalf("second disable: %v", err)
	}
	if err := m.Enable("", ""); err != nil {
		t.Fatalf("1-click re-enable: %v", err)
	}
	if !waitFor(t, func() bool { return m.Status().State == StateOnline }) {
		t.Fatalf("status after 1-click re-enable = %+v, want online", m.Status())
	}
	if got := m.Hostname(); got != "next.node.hoxi.ai" {
		t.Fatalf("Hostname() after 1-click re-enable = %q, want next.node.hoxi.ai", got)
	}

	mu.Lock()
	tokens := append([]string(nil), seenTokens...)
	mu.Unlock()
	if len(tokens) < 3 {
		t.Fatalf("expected at least 3 runs, got %v", tokens)
	}
	for i, tok := range tokens {
		if tok != "cf-saved-token" {
			t.Fatalf("run %d used token %q, want cf-saved-token", i, tok)
		}
	}
}

func TestHTTPStatusAndReEnableWithSavedToken(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "cloudflared.json"))
	m := NewManager(Options{
		Store:   store,
		Resolve: func() string { return "/usr/local/bin/cloudflared" },
		Run:     fakeRun,
	})
	t.Cleanup(m.Stop)
	mux := http.NewServeMux()
	m.RegisterRoutes(mux)

	// Without saved token, empty enable fails with 400.
	recBad := httptest.NewRecorder()
	mux.ServeHTTP(recBad, httptest.NewRequest(http.MethodPost, "/api/hoxi/cloudflared/enable", bytes.NewReader([]byte(`{"token":"","hostname":""}`))))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without saved token, got %d (%s)", recBad.Code, recBad.Body.String())
	}

	// Enable with token, then disable.
	recEn := httptest.NewRecorder()
	mux.ServeHTTP(recEn, httptest.NewRequest(http.MethodPost, "/api/hoxi/cloudflared/enable", bytes.NewReader([]byte(`{"token":"cf-http-token","hostname":"one.node.hoxi.ai"}`))))
	if recEn.Code != http.StatusOK {
		t.Fatalf("enable HTTP failed: %d %s", recEn.Code, recEn.Body.String())
	}
	recDis := httptest.NewRecorder()
	mux.ServeHTTP(recDis, httptest.NewRequest(http.MethodPost, "/api/hoxi/cloudflared/disable", bytes.NewReader([]byte(`{}`))))
	if recDis.Code != http.StatusOK {
		t.Fatalf("disable HTTP failed: %d %s", recDis.Code, recDis.Body.String())
	}

	// GET status must expose hasSavedToken=true without leaking token.
	recStatus := httptest.NewRecorder()
	mux.ServeHTTP(recStatus, httptest.NewRequest(http.MethodGet, "/api/hoxi/cloudflared/status", nil))
	if recStatus.Code != http.StatusOK {
		t.Fatalf("status HTTP failed: %d", recStatus.Code)
	}
	if strings.Contains(recStatus.Body.String(), "cf-http-token") {
		t.Fatalf("status response leaked connector token: %s", recStatus.Body.String())
	}
	var st Status
	if err := json.Unmarshal(recStatus.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if st.Enabled || !st.HasSavedToken || st.Hostname != "one.node.hoxi.ai" {
		t.Fatalf("unexpected disabled status JSON: %+v", st)
	}

	// Re-enable via HTTP with blank token succeeds and keeps saved token + hostname.
	recReEn := httptest.NewRecorder()
	mux.ServeHTTP(recReEn, httptest.NewRequest(http.MethodPost, "/api/hoxi/cloudflared/enable", bytes.NewReader([]byte(`{"token":"","hostname":""}`))))
	if recReEn.Code != http.StatusOK {
		t.Fatalf("re-enable HTTP with blank token failed: %d %s", recReEn.Code, recReEn.Body.String())
	}
	var stAfter Status
	_ = json.Unmarshal(recReEn.Body.Bytes(), &stAfter)
	if !stAfter.Enabled || !stAfter.HasSavedToken || stAfter.Hostname != "one.node.hoxi.ai" {
		t.Fatalf("unexpected re-enabled status: %+v", stAfter)
	}
}
