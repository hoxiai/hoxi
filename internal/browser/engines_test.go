package browser

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEngineDiscoveryPreferenceAndMissing(t *testing.T) {
	available := map[string]string{"edge": "edge-bin", "chromium": "chromium-bin"}
	lookup := func(name string) string { return available[name] }
	for _, test := range []struct{ name, want string }{
		{"", "edge"}, {"auto", "edge"}, {"chrome", ""}, {"edge", "edge"}, {"chromium", "chromium"}, {"other", ""},
	} {
		if got := (enginePreference{name: test.name}).resolveWith(lookup); got.name != test.want {
			t.Errorf("%q selected %q, want %q", test.name, got.name, test.want)
		}
	}
	available["chrome"] = "chrome-bin"
	if got := (enginePreference{}).resolveWith(lookup); got.name != "chrome" {
		t.Fatalf("unexpected default: %q", got.name)
	}
	clear(available)
	if got := (enginePreference{}).resolveWith(lookup); got.path != "" {
		t.Fatal("missing browsers silently fell back to an unverified executable")
	}
	for _, platform := range []string{"darwin", "windows", "linux"} {
		for _, name := range engineOrder {
			paths, commands := engineLocations(platform, name)
			if len(paths)+len(commands) == 0 {
				t.Errorf("no candidates for %s on %s", name, platform)
			}
		}
	}
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	s.SetEngine(Settings{Engine: "custom", CustomExecutable: filepath.Join(t.TempDir(), "unavailable")})
	for _, mode := range []string{DefaultModeWindow, DefaultModeBackground, DefaultModeHeadless} {
		s.SetProfileRoot(filepath.Join(t.TempDir(), "profile"))
		if err := s.SetDefaultMode(mode); err != nil {
			t.Fatal(err)
		}
		w := request(t, s, t.TempDir(), "ses_missing", "action", `{"action":"navigate","url":"about:blank"}`, true)
		if w.Code != 502 || !strings.Contains(w.Body.String(), ErrEngineMissing.Error()) || len(s.scopes) != 0 {
			t.Fatalf("%s: %d %s", mode, w.Code, w.Body.String())
		}
	}
}

func pickedEngineFixture(t *testing.T, dir string) (string, string) {
	t.Helper()
	pick := filepath.Join(dir, "chrome")
	header := "\x7fELF"
	switch runtime.GOOS {
	case "darwin":
		pick, header = filepath.Join(dir, "Chromium.app", "Contents", "MacOS", "Chromium"), "\xcf\xfa\xed\xfe"
	case "windows":
		pick, header = pick+".exe", "MZ00"
	}
	if err := os.MkdirAll(filepath.Dir(pick), 0o700); err != nil {
		t.Fatal(err)
	}
	return pick, header
}

func TestPickedEnginePinningAndPersistence(t *testing.T) {
	dir := t.TempDir()
	pick, header := pickedEngineFixture(t, dir)
	if err := os.WriteFile(pick, []byte("#!/bin/sh\nexit 0"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "./chrome", pick, dir, pick + " --flag", `\\server\Chrome\chrome.exe`} {
		if _, _, err := InspectPickedBrowser(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if err := os.WriteFile(pick, []byte(header+"fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	path, digest, err := InspectPickedBrowser(pick)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Settings{Engine: "custom", CustomExecutable: path, CustomSHA256: digest}
	settingsPath := filepath.Join(dir, "browser-settings.json")
	if err := os.WriteFile(settingsPath, []byte("bad input"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveFullSettings(settingsPath, cfg); err != nil {
		t.Fatal(err)
	}
	if backups, _ := filepath.Glob(settingsPath + ".corrupt-*"); len(backups) != 1 {
		t.Fatal("corrupt settings not backed up")
	}
	if err := SaveSettings(settingsPath, 42); err != nil {
		t.Fatal(err)
	}
	s := New()
	defer s.Close()
	s.SetEngine(LoadSettings(settingsPath))
	if got := s.enginePreference().resolve(); got.path != path || got.name != "custom" {
		t.Fatalf("custom selection lost after idle update: %+v", got)
	}
	if err := os.WriteFile(pick, []byte(header+"replaced"), 0o700); err != nil {
		t.Fatal(err)
	}
	if s.EngineStatus().Effective != "" {
		t.Fatal("binary replacement inherited launch permission")
	}
}

func TestEngineChangePreservesRunningPoolAndSeparatesProfiles(t *testing.T) {
	pool := &headlessPool{browser: context.Background(), executable: "original", refs: 1}
	if err := pool.ensureHostLocked(context.Background(), nil, "changed"); !errors.Is(err, errPoolEngineChanged) || pool.refs != 1 {
		t.Fatal("engine change reused or interrupted the running pooled process")
	}
	s, _ := newProfileService(t)
	sc := &scope{sessionID: "ses_browser", directory: t.TempDir()}
	seen := map[string]bool{}
	for _, engine := range []executable{{name: "chrome"}, {name: "edge"}, {name: "chromium"}, {"custom", "first"}, {"custom", "second"}} {
		sc.engine = engine
		bg, err := s.backgroundProfile(sc, StoreEnvConfig{})
		window := s.desiredProfileRoot(sc)
		if err != nil || seen[bg] || seen[window] {
			t.Fatalf("profile collision for %+v: %v", engine, err)
		}
		seen[bg], seen[window] = true, true
		writeProfileFile(t, filepath.Join(window+"-sessions", sc.sessionID, "Default", "Cookies"), 10)
	}
	if got := s.ForgetSession(sc.sessionID); got != 50 {
		t.Fatalf("engine-specific fallback cleanup freed %d bytes, want 50", got)
	}
}
