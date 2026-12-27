package browser

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

func TestColdStartZeroTabHelpers(t *testing.T) {
	for _, msg := range []string{
		"Failed to open new tab - no browser is open (-32000)",
		"no open tab; use tab_new",
		"No Browser Is Open",
	} {
		if !isNoBrowserOpenCDPError(errors.New(msg)) {
			t.Fatalf("expected isNoBrowserOpenCDPError(%q) = true", msg)
		}
	}
	if isNoBrowserOpenCDPError(errors.New("net::ERR_CONNECTION_REFUSED")) {
		t.Fatal("unrelated error must not match isNoBrowserOpenCDPError")
	}

	s := New()
	defer s.Close()
	root := filepath.Join(t.TempDir(), "browser-profile")
	s.SetProfileRoot(root)
	dir := t.TempDir()
	key := canonicalKey(t, dir, "workstore_store-demo-10")
	if s.hasActiveScope(key) {
		t.Fatal("uncreated scope must not be reported active")
	}
	sc := &scope{service: s, sessionID: "ses_agent_cold", directory: dir}
	if !sc.canAutoBackground() {
		t.Fatal("expected normal session with profileRoot to allow auto background headless")
	}
	preview := &scope{service: s, sessionID: previewScopePrefix + "1", directory: dir}
	if preview.canAutoBackground() {
		t.Fatal("preview scope must not use persistent background profile")
	}
}

func TestColdStartAutoLaunchesBackgroundHeadlessNavigateScreenshotSnapshot(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("set HOXI_BROWSER_TEST=1 to run Chrome cold-start E2E test")
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "")

	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Storefront Preview</title></head><body><h1>Hero Packaging</h1><button id="cta">Request Quote</button></body></html>`))
	}))
	defer page.Close()

	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	profileRoot := filepath.Join(t.TempDir(), "browser-profile")
	s.SetProfileRoot(profileRoot)
	s.SetDefaultWindowMode(true)
	s.SetProfileResolver(func(sessionID, _ string) string {
		if sessionID == "ses_cold_nav" || sessionID == "ses_cold_tabnew" || sessionID == "workstore_store-demo-10" {
			return "store-demo-10"
		}
		return "default"
	})

	dir := t.TempDir()

	// 1. Cold-start navigate with NO pre-opened desktop browser panel.
	wNav := request(t, s, dir, "ses_cold_nav", "action", `{"action":"navigate","url":`+strconvQuote(page.URL)+`}`, true)
	if wNav.Code != 200 {
		t.Fatalf("cold-start navigate failed: %d %s", wNav.Code, wNav.Body.String())
	}
	var navRes map[string]any
	if err := json.Unmarshal(wNav.Body.Bytes(), &navRes); err != nil {
		t.Fatal(err)
	}
	if navRes["url"] != page.URL+"/" && navRes["url"] != page.URL {
		t.Fatalf("unexpected url after cold-start navigate: %+v", navRes)
	}
	sc := liveScope(s, canonicalKey(t, dir, "ses_cold_nav"))
	if sc == nil {
		t.Fatal("expected session-level scope to be created on cold start")
	}
	if sc.window {
		t.Fatal("expected cold-start agent browser to launch headless (window=false) when desktop browser is not open")
	}
	if sc.background && sc.backgroundAccount != "store-demo-10" {
		t.Fatalf("expected background profile to inherit store-demo-10, got %q", sc.backgroundAccount)
	}

	// 2. Follow up immediately with screenshot.
	wShot := request(t, s, dir, "ses_cold_nav", "action", `{"action":"screenshot"}`, true)
	if wShot.Code != 200 {
		t.Fatalf("screenshot failed: %d %s", wShot.Code, wShot.Body.String())
	}
	var shotRes map[string]any
	if err := json.Unmarshal(wShot.Body.Bytes(), &shotRes); err != nil {
		t.Fatal(err)
	}
	if img, _ := shotRes["image"].(string); len(img) < 100 {
		t.Fatalf("expected non-empty base64 screenshot image, got len=%d resp=%s", len(img), wShot.Body.String())
	}

	// 3. Follow up immediately with snapshot.
	wSnap := request(t, s, dir, "ses_cold_nav", "action", `{"action":"snapshot"}`, true)
	if wSnap.Code != 200 {
		t.Fatalf("snapshot failed: %d %s", wSnap.Code, wSnap.Body.String())
	}
	if !strings.Contains(wSnap.Body.String(), "Hero Packaging") || !strings.Contains(wSnap.Body.String(), "Request Quote") {
		t.Fatalf("snapshot missing expected page content: %s", wSnap.Body.String())
	}

	// 4. Cold-start tab_new with NO pre-opened browser panel must also succeed cleanly.
	wTab := request(t, s, dir, "ses_cold_tabnew", "action", `{"action":"tab_new","url":`+strconvQuote(page.URL)+`}`, true)
	if wTab.Code != 200 {
		t.Fatalf("cold-start tab_new failed: %d %s", wTab.Code, wTab.Body.String())
	}
	wSnap2 := request(t, s, dir, "ses_cold_tabnew", "action", `{"action":"snapshot"}`, true)
	if wSnap2.Code != 200 || !strings.Contains(wSnap2.Body.String(), "Hero Packaging") {
		t.Fatalf("snapshot after cold-start tab_new failed: %d %s", wSnap2.Code, wSnap2.Body.String())
	}

	// 5. Simulate windowless / zero-tab Chrome (all page targets closed while process stays alive)
	// and verify navigate recovers automatically instead of failing with 409 or -32000.
	withGate(sc, func(sc *scope) {
		st, err := sc.state(sc.browser)
		if err != nil {
			t.Fatalf("state before closing tabs: %v", err)
		}
		exec := cdp.WithExecutor(sc.browser, chromedp.FromContext(sc.browser).Browser)
		for _, tab := range st.Tabs {
			_ = target.CloseTarget(target.ID(tab.ID)).Do(exec)
		}
	})
	wRecover := request(t, s, dir, "ses_cold_nav", "action", `{"action":"navigate","url":`+strconvQuote(page.URL)+`}`, true)
	if wRecover.Code != 200 {
		t.Fatalf("zero-tab navigate recovery failed: %d %s", wRecover.Code, wRecover.Body.String())
	}
	wSnap3 := request(t, s, dir, "ses_cold_nav", "action", `{"action":"snapshot"}`, true)
	if wSnap3.Code != 200 || !strings.Contains(wSnap3.Body.String(), "Hero Packaging") {
		t.Fatalf("snapshot after zero-tab recovery failed: %d %s", wSnap3.Code, wSnap3.Body.String())
	}
}
