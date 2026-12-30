package browser

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBrowserModeAndProfileBindingPersistsAcrossRestart(t *testing.T) {
	t.Setenv("HOXI_BROWSER_HEADLESS", "")

	profileRoot := filepath.Join(t.TempDir(), "browser-profile")
	dir := t.TempDir()
	sessionID := "ses_1688_window_persist"

	// 1. First service instance: user binds session to store-1688-alpha in Desktop Window mode.
	s1 := New()
	s1.SetAgentToken("secret")
	s1.SetProfileRoot(profileRoot)
	s1.SetDefaultWindowMode(true)
	s1.SetProfileResolver(func(sid, _ string) string {
		if sid == sessionID || sid == "workstore_store-1688-alpha" {
			return "store-1688-alpha"
		}
		return "default"
	})

	// User switches explicitly to Desktop Window mode (and even if manual takeover
	// happened transiently before restart, manual=true must NOT survive restart).
	wMode := request(t, s1, dir, sessionID, "action", `{"action":"mode","window":true}`, false)
	if wMode.Code != 200 {
		t.Fatalf("mode=window failed: %d %s", wMode.Code, wMode.Body.String())
	}
	wCtrl := request(t, s1, dir, sessionID, "action", `{"action":"control","manual":true}`, false)
	if wCtrl.Code != 200 {
		t.Fatalf("control manual failed: %d %s", wCtrl.Code, wCtrl.Body.String())
	}
	s1.Close()

	// 2. Simulated daemon restart with same profileRoot: verify mode="window",
	// profile binding, no silent downgrade to background, and manual=false!
	s2 := New()
	defer s2.Close()
	s2.SetAgentToken("secret")
	s2.SetProfileRoot(profileRoot)
	s2.SetDefaultWindowMode(true)
	s2.SetProfileResolver(func(sid, _ string) string {
		if sid == sessionID || sid == "workstore_store-1688-alpha" {
			return "store-1688-alpha"
		}
		return "default"
	})

	// Idle state before any Chrome launches must report mode="window" and manual=false.
	stIdle := decodeState(t, request(t, s2, dir, sessionID, "state", "", false))
	if stIdle["mode"] != DefaultModeWindow {
		t.Fatalf("expected persisted mode=window after restart, got %+v", stIdle)
	}
	if manual, _ := stIdle["manual"].(bool); manual {
		t.Fatalf("expected manual=false after restart (no false takeover), got %+v", stIdle)
	}

	callerKey := canonicalKey(t, dir, sessionID)
	unifiedKey := canonicalKey(t, dir, "workstore_store-1688-alpha")
	if !s2.hasSavedWindowPreference(callerKey, unifiedKey) {
		t.Fatal("expected hasSavedWindowPreference=true after restart so agent cold-start never downgrades to background")
	}

	// Acquiring scope after restart restores window=true, background=false, manual=false
	// and preserves the store-1688-alpha persistent profile root.
	req := httptest.NewRequest(http.MethodGet, "/state?sessionID="+sessionID+"&directory="+dir, nil)
	resolvedKey, resolvedCaller, err := s2.requestScopeWithCaller(req)
	if err != nil {
		t.Fatalf("requestScopeWithCaller after restart: %v", err)
	}
	if resolvedCaller != sessionID || resolvedKey.session != "workstore_store-1688-alpha" {
		t.Fatalf("expected unified store scope workstore_store-1688-alpha, got key=%+v caller=%q", resolvedKey, resolvedCaller)
	}
	sc, err := s2.acquire(context.Background(), resolvedKey, true)
	if err != nil {
		t.Fatalf("acquire after restart: %v", err)
	}
	windowMode, bgMode, manualMode := sc.window, sc.background, sc.manual
	desiredRoot := s2.desiredProfileRoot(sc)
	<-sc.gate

	if !windowMode || bgMode {
		t.Fatalf("expected restored window=true background=false, got window=%v background=%v", windowMode, bgMode)
	}
	if manualMode {
		t.Fatal("expected manual=false on newly restored scope after restart")
	}
	wantProfile := filepath.Join(filepath.Clean(profileRoot)+"-stores", "store-1688-alpha")
	if desiredRoot != wantProfile {
		t.Fatalf("expected profile binding %q after restart, got %q", wantProfile, desiredRoot)
	}

	// 3. Simulated restart where global defaultMode changed to "background" AND
	// resolveProfile is temporarily nil: persisted window preference + profileKey still win!
	s3 := New()
	defer s3.Close()
	s3.SetProfileRoot(profileRoot)
	if err := s3.SetDefaultMode(DefaultModeBackground); err != nil {
		t.Fatal(err)
	}
	req3 := httptest.NewRequest(http.MethodGet, "/state?sessionID="+sessionID+"&directory="+dir, nil)
	key3, _, err := s3.requestScopeWithCaller(req3)
	if err != nil {
		t.Fatalf("requestScopeWithCaller without live resolver: %v", err)
	}
	if key3.session != "workstore_store-1688-alpha" {
		t.Fatalf("expected persisted profileKey fallback to keep workstore_store-1688-alpha, got %+v", key3)
	}
	sc3, err := s3.acquire(context.Background(), key3, true)
	if err != nil {
		t.Fatalf("acquire under defaultMode=background: %v", err)
	}
	w3, b3, m3 := sc3.window, sc3.background, sc3.manual
	root3 := s3.desiredProfileRoot(sc3)
	<-sc3.gate
	if !w3 || b3 || m3 {
		t.Fatalf("persisted window mode must not silently downgrade under defaultMode=background: window=%v bg=%v manual=%v", w3, b3, m3)
	}
	if root3 != wantProfile {
		t.Fatalf("expected persisted profileKey fallback %q, got %q", wantProfile, root3)
	}
}

func TestBrowserModePersistBackgroundCorruptAndForgetCleanup(t *testing.T) {
	t.Setenv("HOXI_BROWSER_HEADLESS", "")

	profileRoot := filepath.Join(t.TempDir(), "browser-profile")
	dir := t.TempDir()
	sessionID := "ses_bg_persist"

	// 1. Explicit background mode persists across restart with profile binding.
	s1 := New()
	s1.SetProfileRoot(profileRoot)
	s1.SetDefaultWindowMode(true)
	s1.SetProfileResolver(func(sid, _ string) string {
		if sid == sessionID {
			return "store-bg-7"
		}
		return "default"
	})
	if w := request(t, s1, dir, sessionID, "action", `{"action":"mode","window":false,"background":true}`, false); w.Code != 200 {
		t.Fatalf("mode=background failed: %d %s", w.Code, w.Body.String())
	}
	s1.Close()

	s2 := New()
	defer s2.Close()
	s2.SetProfileRoot(profileRoot)
	s2.SetDefaultWindowMode(true)
	key := canonicalKey(t, dir, sessionID)
	pref, ok, err := s2.savedModePreference(key)
	if err != nil || !ok || pref.Mode != backgroundMode || pref.ProfileKey != "store-bg-7" {
		t.Fatalf("expected persisted background preference with store-bg-7, got pref=%+v ok=%v err=%v", pref, ok, err)
	}
	if s2.hasSavedWindowPreference(key, canonicalKey(t, dir, "workstore_store-bg-7")) {
		t.Fatal("explicit background preference on callerKey must not be treated as window preference")
	}

	// 2. Corrupt JSON preference is safely backed up instead of failing open into manual=true.
	modePath, err := modePreferencePath(profileRoot, key)
	if err != nil || modePath == "" {
		t.Fatalf("modePreferencePath: %q %v", modePath, err)
	}
	if err := os.WriteFile(modePath, []byte("{corrupt json"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Legacy .enabled still exists so fallback cleanly reports background.
	prefCorrupt, okCorrupt, errCorrupt := s2.savedModePreference(key)
	if errCorrupt != nil || !okCorrupt || prefCorrupt.Mode != backgroundMode {
		t.Fatalf("expected corrupt JSON to backup and fall back cleanly to background marker, got pref=%+v ok=%v err=%v", prefCorrupt, okCorrupt, errCorrupt)
	}
	entries, _ := os.ReadDir(filepath.Dir(modePath))
	foundBackup := false
	for _, e := range entries {
		if strings.Contains(e.Name(), ".corrupt-") {
			foundBackup = true
			break
		}
	}
	if !foundBackup {
		t.Fatalf("expected corrupt mode preference backup file in %s", filepath.Dir(modePath))
	}

	// 3. ForgetSession removes the mode preference directory cleanly.
	if err := s2.saveModePreference(key, DefaultModeWindow, "store-bg-7"); err != nil {
		t.Fatal(err)
	}
	s2.ForgetSession(sessionID)
	if _, err := os.Stat(modePath); !os.IsNotExist(err) {
		t.Fatalf("expected ForgetSession to remove mode preference file %s, stat err=%v", modePath, err)
	}
}
