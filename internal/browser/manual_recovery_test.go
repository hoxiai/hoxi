package browser

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIdleClosedStoreCannotMaskLocalTakeover(t *testing.T) {
	t.Setenv("HOXI_BROWSER_HEADLESS", "")
	t.Setenv("HOXI_BROWSER_IDLE_MINUTES", "30")
	clock := newFakeClock()
	s := newService(clock.Now, time.Hour)
	defer s.Close()
	s.SetAgentToken("secret")
	s.SetDefaultWindowMode(true)
	dir := t.TempDir()
	const sid, store = "ses_rebinding", "store-1688-default"
	// A local window can predate the store binding. The old navigation-only
	// auto-background fallback picked that window, while probes saw the store.
	decodeState(t, request(t, s, dir, sid, "action", `{"action":"control","manual":true}`, false))
	s.SetProfileResolver(func(string, string) string { return store })
	key := canonicalKey(t, dir, "workstore_"+store)
	fakeRunning(t, s, key)
	clock.Advance(DefaultIdleTimeout)
	if n := s.closeIdleScopes(); n != 1 {
		t.Fatal(n)
	}
	for _, state := range []map[string]any{
		decodeState(t, request(t, s, dir, sid, "action", `{"action":"diagnostics"}`, true)),
		decodeState(t, request(t, s, dir, sid, "state", "", false)),
	} {
		if state["manual"] != true || state["manualReason"] != "user_takeover" || state["idleClosed"] != nil {
			t.Fatalf("local ownership masked by idle store: %v", state)
		}
	}
	for _, action := range []string{`{"action":"navigate","url":"about:blank"}`, `{"action":"snapshot"}`, `{"action":"click","selector":"button"}`} {
		w := request(t, s, dir, sid, "action", action, true)
		var blocked map[string]any
		if w.Code != 403 || json.Unmarshal(w.Body.Bytes(), &blocked) != nil || blocked["manual"] != true || blocked["manualReason"] != "user_takeover" {
			t.Fatalf("inconsistent gate for %s: %d %s", action, w.Code, w.Body.String())
		}
	}
	decodeState(t, request(t, s, dir, sid, "action", `{"action":"control","manual":false}`, false))
	for _, action := range []string{`{"action":"diagnostics"}`, `{"action":"snapshot"}`} {
		st := decodeState(t, request(t, s, dir, sid, "action", action, true))
		if st["manual"] != false || st["manualReason"] != nil || st["idleClosed"] != true || st["mode"] != "window" {
			t.Fatalf("unexpected idle state: %v", st)
		}
	}
	sc, err := s.acquire(t.Context(), key, true)
	if err != nil {
		t.Fatal(err)
	}
	mode := sc.mode()
	<-sc.gate
	if mode != DefaultModeWindow {
		t.Fatalf("idle window without on-disk preferences would restart as %q", mode)
	}
}

func TestRecoveredHandoffCannotLockNewWindowOrReleaseUser(t *testing.T) {
	t.Setenv("HOXI_BROWSER_HEADLESS", "")
	s := New()
	defer s.Close()
	s.SetDefaultWindowMode(true)
	s.SetAgentToken("secret")
	key := canonicalKey(t, t.TempDir(), "ses_recovered")
	sc := fakeRunning(t, s, key)
	req := HandoffRequest{SessionID: key.session, Directory: key.directory, Reason: HandoffReasonNeedsLogin, RestoreOnly: true}
	rec, _ := s.TriggerHandoff(req)
	if sc.manualReason() != "" {
		t.Fatal("restoring a suspended workflow locked the new browser")
	}
	withGate(sc, func(sc *scope) { sc.handOff(key.session, key.directory, true) })
	if _, err := s.ResumeHandoff(rec.ID); err != nil || sc.manualReason() != "user_takeover" {
		t.Fatalf("old resume cleared explicit takeover: %v", err)
	}
	withGate(sc, func(sc *scope) { sc.handOff(key.session, key.directory, false) })
	req.RestoreOnly = false
	s.TriggerHandoff(req)
	st := decodeState(t, request(t, s, key.directory, key.session, "action", `{"action":"diagnostics"}`, true))
	if st["manualReason"] != HandoffReasonNeedsLogin || st["manual"] != true || st["diagnostics"] != nil {
		t.Fatalf("missing live handoff reason: %v", st)
	}
}

func TestChromeIdleClosedStoreWindowDiagnosticsNavigateAndRestart(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("set HOXI_BROWSER_TEST=1 for Desktop Window recovery")
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "")
	t.Setenv("HOXI_BROWSER_IDLE_MINUTES", "30")
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<title>Store dashboard</title><main>Ready</main>`))
	}))
	defer page.Close()
	clock := newFakeClock()
	root, dir := filepath.Join(t.TempDir(), "profile"), t.TempDir()
	const sid, store = "ses_store_rebuild", "store-1688-default"
	start := func() *Service {
		s := newService(clock.Now, time.Hour)
		t.Cleanup(s.Close)
		s.SetProfileRoot(root)
		s.SetAgentToken("secret")
		s.SetDefaultWindowMode(true)
		s.SetProfileResolver(func(string, string) string { return store })
		s.SetEnvironmentResolver(func(string, string) (StoreEnvConfig, error) { return StoreEnvConfig{StoreID: store}, nil })
		return s
	}
	s := start()
	call := func(body string, agent bool) map[string]any {
		t.Helper()
		return decodeState(t, request(t, s, dir, sid, "action", body, agent))
	}
	navigate := `{"action":"navigate","url":` + strconvQuote(page.URL) + `}`
	call(`{"action":"mode","window":true}`, false)
	call(navigate, true)
	clock.Advance(DefaultIdleTimeout)
	if s.closeIdleScopes() != 1 {
		t.Fatal("window did not close at 30 minutes")
	}
	for _, restart := range []bool{false, true} {
		if restart {
			s.Close()
			s = start()
		}
		for _, probe := range []string{`{"action":"snapshot"}`, `{"action":"diagnostics"}`} {
			st := call(probe, true)
			if st["mode"] != "window" || st["storeId"] != store || st["manual"] != false || st["manualReason"] != nil || len(st["tabs"].([]any)) != 0 ||
				(!restart && (st["idleClosed"] != true || st["idleMinutes"] != float64(30))) {
				t.Fatalf("restart=%v probe=%s: %v", restart, probe, st)
			}
		}
		if nav := call(navigate, true); nav["manual"] != false || nav["mode"] != "window" || nav["idleClosed"] != nil || nav["tabID"] == "" || nav["storeId"] != store {
			t.Fatalf("restart=%v navigation: %v", restart, nav)
		}
		ui := call(`{"action":"control","manual":true}`, false)
		diag := call(`{"action":"diagnostics"}`, true)
		if diag["manual"] != true || diag["manualReason"] != "user_takeover" || ui["manualReason"] != diag["manualReason"] || diag["url"] != "" || len(diag["tabs"].([]any)) != 0 {
			t.Fatalf("UI=%v diagnostics=%v", ui, diag)
		}
		if w := request(t, s, dir, sid, "action", navigate, true); w.Code != 403 || !strings.Contains(w.Body.String(), "user_takeover") {
			t.Fatal(w.Code, w.Body.String())
		}
		clock.Advance(DefaultIdleTimeout)
		if s.closeIdleScopes() != 0 {
			t.Fatal("manual window reaped")
		}
	}
}
