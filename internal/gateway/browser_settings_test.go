package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/browser"
)

func TestBrowserSettingsRoutePersistsAndSyncsSystemInfo(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOXI_BROWSER_IDLE_MINUTES", "")

	g := New(0, "test", t.TempDir(), nil, nil)
	defer g.CloseBrowser()

	getSettings := func(gw *Gateway) browser.Settings {
		t.Helper()
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, localRequest(http.MethodGet, "/api/hoxi/browser/settings", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/hoxi/browser/settings = %d: %s", rec.Code, rec.Body.String())
		}
		var cfg browser.Settings
		if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	putSettings := func(gw *Gateway, body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, localRequest(http.MethodPut, "/api/hoxi/browser/settings", strings.NewReader(body)))
		return rec
	}

	// Default must be 30 minutes, window mode, session background scope.
	if cfg := getSettings(g); cfg.IdleMinutes != 30 || cfg.BackgroundProfileScope != browser.BackgroundScopeSession {
		t.Fatalf("default browser settings = %+v, want 30/session", cfg)
	}

	// Update to 15 minutes + background defaultMode + project scope and verify system-info reflects all.
	if rec := putSettings(g, `{"idleMinutes":15,"defaultMode":"background","backgroundProfileScope":"project"}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT 15/background/project = %d: %s", rec.Code, rec.Body.String())
	}
	if got := g.browser.IdleMinutes(); got != 15 {
		t.Fatalf("g.browser.IdleMinutes() = %d, want 15", got)
	}
	if got := g.browser.DefaultMode(); got != browser.DefaultModeBackground {
		t.Fatalf("g.browser.DefaultMode() = %q, want background", got)
	}
	if got := g.browser.BackgroundProfileScope(); got != browser.BackgroundScopeProject {
		t.Fatalf("g.browser.BackgroundProfileScope() = %q, want project", got)
	}

	sysRec := httptest.NewRecorder()
	g.ServeHTTP(sysRec, localRequest(http.MethodGet, "/api/hoxi/system-info", nil))
	if sysRec.Code != http.StatusOK {
		t.Fatalf("GET system-info = %d: %s", sysRec.Code, sysRec.Body.String())
	}
	var sysPayload map[string]any
	if err := json.Unmarshal(sysRec.Body.Bytes(), &sysPayload); err != nil {
		t.Fatal(err)
	}
	if sysPayload["browserIdleMinutes"] != float64(15) {
		t.Fatalf("system-info browserIdleMinutes = %v, want 15", sysPayload["browserIdleMinutes"])
	}
	if sysPayload["browserDefaultMode"] != browser.DefaultModeBackground {
		t.Fatalf("system-info browserDefaultMode = %v, want background", sysPayload["browserDefaultMode"])
	}
	if sysPayload["browserBackgroundScope"] != browser.BackgroundScopeProject {
		t.Fatalf("system-info browserBackgroundScope = %v, want project", sysPayload["browserBackgroundScope"])
	}

	// Restart a fresh Gateway over the same HOXI_HOME and confirm persistence.
	g2 := New(0, "test", t.TempDir(), nil, nil)
	defer g2.CloseBrowser()
	if cfg := getSettings(g2); cfg.IdleMinutes != 15 || cfg.DefaultMode != browser.DefaultModeBackground || cfg.BackgroundProfileScope != browser.BackgroundScopeProject {
		t.Fatalf("reloaded browser settings = %+v, want 15/background/project", cfg)
	}

	// Support 0 (never auto-close) without erasing defaultMode or backgroundProfileScope.
	if rec := putSettings(g2, `{"idleMinutes":0}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT 0 = %d: %s", rec.Code, rec.Body.String())
	}
	if cfg := getSettings(g2); cfg.IdleMinutes != 0 || cfg.DefaultMode != browser.DefaultModeBackground || cfg.BackgroundProfileScope != browser.BackgroundScopeProject {
		t.Fatalf("expected 0/background/project, got %+v", cfg)
	}

	// Reject malformed / out-of-range payloads.
	for _, bad := range []string{`{}`, `{"idleMinutes":-5}`, `{"idleMinutes":1441}`, `{"idleMinutes":"30"}`, `{"defaultMode":"invalid"}`, `{"backgroundProfileScope":"global"}`, `{"idleMinutes":30,"extra":1}`} {
		if rec := putSettings(g2, bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("PUT %s = %d, want 400: %s", bad, rec.Code, rec.Body.String())
		}
	}

	// Remote tunnel callers must be rejected with 403.
	remoteRec := httptest.NewRecorder()
	g2.serveTunnelRequest(remoteRec, localRequest(http.MethodPut, "/api/hoxi/browser/settings", strings.NewReader(`{"idleMinutes":30}`)))
	if remoteRec.Code != http.StatusForbidden {
		t.Fatalf("tunnel PUT /api/hoxi/browser/settings = %d, want 403", remoteRec.Code)
	}
}

func TestAutomationEnginePickerLocalOnlyAndPinned(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	g := New(0, "test", t.TempDir(), nil, nil)
	defer g.CloseBrowser()
	const endpoint = "/api/hoxi/browser/settings"
	put := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRecorder()
		g.ServeHTTP(r, localRequest(http.MethodPut, endpoint, strings.NewReader(body)))
		return r
	}
	if rec := put(`{"engine":"edge"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"engine":"edge"`) {
		t.Fatal(rec.Code, rec.Body.String())
	}
	calls := 0
	picked := ""
	g.SetOpenFileDialog(func(opts OpenFileOptions) (string, error) {
		calls++
		return picked, nil
	})
	for _, body := range []string{`{"engine":"chrome.exe"}`, `{"engine":"custom","customExecutable":"/tmp/chrome"}`, `{"engine":"custom","idleMinutes":12}`, `{"engine":"custom","customSHA256":"x"}`} {
		if rec := put(body); rec.Code != 400 {
			t.Fatalf("accepted %s", body)
		}
	}
	remote := httptest.NewRecorder()
	g.serveTunnelRequest(remote, localRequest(http.MethodPut, endpoint, strings.NewReader(`{"engine":"custom"}`)))
	if remote.Code != 403 || calls != 0 {
		t.Fatal("remote or arbitrary-path request reached native picker")
	}
	if rec := put(`{"engine":"custom"}`); rec.Code != 200 || calls != 1 || g.browser.EngineStatus().Engine != "edge" {
		t.Fatal("cancelling a native picker changed settings")
	}
	picked = filepath.Join(t.TempDir(), "shell.sh")
	if err := os.WriteFile(picked, []byte("exit 1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if rec := put(`{"engine":"custom"}`); rec.Code != 400 || strings.Contains(rec.Body.String(), picked) {
		t.Fatal("untrusted program accepted or path leaked")
	}
	if rec := put(`{"idleMinutes":17}`); rec.Code != 200 || browser.LoadSettings(browser.SettingsPath()).Engine != "edge" {
		t.Fatal("partial update lost the selected browser")
	}
	if rec := put(`{"engine":"auto"}`); rec.Code != 200 || g.browser.EngineStatus().Engine != "auto" {
		t.Fatal("failed to return to auto detection")
	}
}
