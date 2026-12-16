package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

type stubLaunchProfileExt struct {
	profile *LaunchProfile
}

func (s *stubLaunchProfileExt) HasSessionContext(string) bool        { return false }
func (s *stubLaunchProfileExt) ForgetSession(string)                 {}
func (s *stubLaunchProfileExt) RegisterRoutes(*http.ServeMux)        {}
func (s *stubLaunchProfileExt) Close()                               {}
func (s *stubLaunchProfileExt) DesktopLaunchProfile() *LaunchProfile { return s.profile }

func TestBootstrapLaunchProfileLocalVsRemote(t *testing.T) {
	g := New(0, "pass", t.TempDir(), nil, nil)
	g.AttachExtension(&stubLaunchProfileExt{
		profile: &LaunchProfile{
			ChannelID:      "cutark",
			DefaultSurface: "work",
			DefaultAppID:   "cutark",
			DefaultTab:     "studio",
			SkipOnboarding: true,
			ShellMode:      "app-focused",
			AppName:        "CutArk",
			Source:         "channel-seed",
		},
	})

	// Local desktop bootstrap receives launchProfile.
	localRec := httptest.NewRecorder()
	g.ServeHTTP(localRec, localRequest(http.MethodGet, "/api/hoxi/bootstrap", nil))
	if localRec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", localRec.Code)
	}
	var localBody struct {
		LaunchProfile *LaunchProfile `json:"launchProfile"`
	}
	if err := json.Unmarshal(localRec.Body.Bytes(), &localBody); err != nil {
		t.Fatalf("decode local bootstrap: %v", err)
	}
	if localBody.LaunchProfile == nil || localBody.LaunchProfile.DefaultAppID != "cutark" ||
		localBody.LaunchProfile.DefaultTab != "studio" || !localBody.LaunchProfile.SkipOnboarding ||
		localBody.LaunchProfile.ShellMode != "app-focused" {
		t.Fatalf("unexpected local launchProfile: %+v", localBody.LaunchProfile)
	}

	// Remote controller bootstrap must never expose desktop launchProfile.
	remoteReq := WithRemoteSource(localRequest(http.MethodGet, "/api/hoxi/bootstrap", nil), remoteSourceTunnel)
	remoteRec := httptest.NewRecorder()
	g.ServeHTTP(remoteRec, remoteReq)
	if remoteRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for remote bootstrap, got %d", remoteRec.Code)
	}
	var remoteBody map[string]any
	if err := json.Unmarshal(remoteRec.Body.Bytes(), &remoteBody); err != nil {
		t.Fatalf("decode remote bootstrap: %v", err)
	}
	if _, exists := remoteBody["launchProfile"]; exists {
		t.Fatalf("remote bootstrap must omit launchProfile, got %v", remoteBody["launchProfile"])
	}
}

func TestLaunchAppOverridesExtensionAndSanitizes(t *testing.T) {
	g := New(0, "pass", t.TempDir(), nil, nil)
	g.AttachExtension(&stubLaunchProfileExt{
		profile: &LaunchProfile{
			ChannelID:      "cutark",
			DefaultSurface: "work",
			DefaultAppID:   "cutark",
			DefaultTab:     "studio",
			SkipOnboarding: true,
			ShellMode:      "app-focused",
			AppName:        "CutArk",
			Source:         "channel-seed",
		},
	})
	// Invalid app ID must be ignored.
	g.SetLaunchApp("../evil", "bad/tab")
	if appID, tab := g.LaunchAppTarget(); appID != "" || tab != "" {
		t.Fatalf("expected invalid launch app ignored, got %q %q", appID, tab)
	}

	// Valid --app overrides extension default app and clears stale tab/name.
	g.SetLaunchApp("demo-app", "board")
	lp := g.resolveDesktopLaunchProfile()
	if lp == nil {
		t.Fatal("expected launch profile")
	}
	if lp.DefaultAppID != "demo-app" || lp.DefaultTab != "board" || lp.DefaultSurface != "work" ||
		!lp.SkipOnboarding || lp.Source != "launch-arg" || lp.AppName != "" || lp.ChannelID != "" {
		t.Fatalf("unexpected overridden launchProfile: %+v", lp)
	}
}
