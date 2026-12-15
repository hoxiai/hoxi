package gateway

import (
	"strings"
	"sync"
	"unicode"

	"github.com/hoxiai/hoxi/internal/appbridge"
)

// LaunchProfile carries generic first-frame desktop startup hints supplied by
// an optional host extension (such as a channel installer profile) or an
// explicit --app launch argument. It is only returned to local desktop
// /api/hoxi/bootstrap requests and never exposed to remote controllers.
type LaunchProfile struct {
	ChannelID      string `json:"channelId,omitempty"`
	DefaultSurface string `json:"defaultSurface,omitempty"`
	DefaultAppID   string `json:"defaultAppId,omitempty"`
	DefaultTab     string `json:"defaultTab,omitempty"`
	SkipOnboarding bool   `json:"skipOnboarding,omitempty"`
	ShellMode      string `json:"shellMode,omitempty"`
	AppName        string `json:"appName,omitempty"`
	Source         string `json:"source,omitempty"`
}

// LaunchProfileExtension may be implemented by an Extension to supply local
// desktop startup hints for /api/hoxi/bootstrap.
type LaunchProfileExtension interface {
	DesktopLaunchProfile() *LaunchProfile
}

type launchProfileState struct {
	mu     sync.RWMutex
	appID  string
	appTab string
}

// SetLaunchApp records a validated --app / --app-tab desktop launch target so
// cold boot lands directly on that app without flashing unrelated onboarding.
func (g *Gateway) SetLaunchApp(appID, tab string) {
	if g == nil {
		return
	}
	cleanApp := strings.TrimSpace(appID)
	if cleanApp != "" && !appbridge.ValidAppID(cleanApp) {
		return
	}
	cleanTab := strings.TrimSpace(tab)
	if cleanTab != "" && !appbridge.ValidAppID(cleanTab) {
		cleanTab = ""
	}
	g.launchState.mu.Lock()
	g.launchState.appID = cleanApp
	g.launchState.appTab = cleanTab
	g.launchState.mu.Unlock()
}

// LaunchAppTarget returns any validated --app / --app-tab target recorded at boot.
func (g *Gateway) LaunchAppTarget() (string, string) {
	if g == nil {
		return "", ""
	}
	g.launchState.mu.RLock()
	defer g.launchState.mu.RUnlock()
	return g.launchState.appID, g.launchState.appTab
}

func (g *Gateway) resolveDesktopLaunchProfile() *LaunchProfile {
	if g == nil {
		return nil
	}
	var base *LaunchProfile
	for _, ext := range g.extensions {
		provider, ok := ext.(LaunchProfileExtension)
		if !ok {
			continue
		}
		if lp := provider.DesktopLaunchProfile(); lp != nil {
			cp := *lp
			base = &cp
			break
		}
	}
	appID, appTab := g.LaunchAppTarget()
	if appID != "" {
		if base == nil {
			base = &LaunchProfile{}
		}
		prevAppID := strings.TrimSpace(base.DefaultAppID)
		base.DefaultSurface = "work"
		base.DefaultAppID = appID
		if appTab != "" {
			base.DefaultTab = appTab
		} else if prevAppID != appID {
			base.DefaultTab = ""
		}
		if prevAppID != appID {
			base.AppName = ""
			base.ChannelID = ""
		}
		base.SkipOnboarding = true
		if base.ShellMode == "" {
			base.ShellMode = "app-focused"
		}
		base.Source = "launch-arg"
	}
	return sanitizeLaunchProfile(base)
}

func sanitizeLaunchProfile(in *LaunchProfile) *LaunchProfile {
	if in == nil {
		return nil
	}
	out := LaunchProfile{
		SkipOnboarding: in.SkipOnboarding,
		Source:         strings.TrimSpace(in.Source),
	}
	switch strings.ToLower(strings.TrimSpace(in.DefaultSurface)) {
	case "work", "code":
		out.DefaultSurface = strings.ToLower(strings.TrimSpace(in.DefaultSurface))
	}
	switch strings.ToLower(strings.TrimSpace(in.ShellMode)) {
	case "full", "app-focused":
		out.ShellMode = strings.ToLower(strings.TrimSpace(in.ShellMode))
	}
	if id := strings.TrimSpace(in.ChannelID); id != "" && appbridge.ValidAppID(id) {
		out.ChannelID = id
	}
	if id := strings.TrimSpace(in.DefaultAppID); id != "" && appbridge.ValidAppID(id) {
		out.DefaultAppID = id
	}
	if tab := strings.TrimSpace(in.DefaultTab); tab != "" && appbridge.ValidAppID(tab) {
		out.DefaultTab = tab
	}
	if name := sanitizeLaunchDisplayName(in.AppName); name != "" {
		out.AppName = name
	}
	if out.DefaultSurface == "" && out.DefaultAppID == "" && !out.SkipOnboarding && out.ShellMode == "" {
		return nil
	}
	return &out
}

func sanitizeLaunchDisplayName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	count := 0
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return ""
		}
		if count >= 64 {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}
