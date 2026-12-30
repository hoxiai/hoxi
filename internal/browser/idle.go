package browser

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

// Each isolated Chrome costs close to 1 GB and sessions rarely close their
// browser explicitly, so one that nobody has used for the configured idle
// timeout (30 minutes by default) is stopped automatically.
const (
	DefaultIdleMinutes     = 30
	MaxIdleMinutes         = 1440
	DefaultIdleTimeout     = DefaultIdleMinutes * time.Minute
	DefaultModeWindow      = "window"
	DefaultModeBackground  = "background"
	DefaultModeHeadless    = "headless"
	BackgroundScopeSession = "session"
	BackgroundScopeProject = "project"
	idleCheckInterval      = time.Minute
	// Only the inspector's explanation is lost when a notice is dropped.
	maxIdleNotices = 64
)

type idleNotice struct {
	at      time.Time
	minutes int
	window  bool
}

// Settings holds persisted lifecycle preferences for the built-in browser.
type Settings struct {
	IdleMinutes            int    `json:"idleMinutes"`
	DefaultMode            string `json:"defaultMode,omitempty"`
	BackgroundProfileScope string `json:"backgroundProfileScope,omitempty"`
	Engine                 string `json:"engine,omitempty"`
	CustomExecutable       string `json:"customExecutable,omitempty"`
	CustomSHA256           string `json:"customSHA256,omitempty"`
}

// ValidateDefaultMode validates the default browser launch mode.
// Empty string keeps the host default ("window" on desktop).
func ValidateDefaultMode(mode string) error {
	switch strings.TrimSpace(mode) {
	case "", DefaultModeWindow, DefaultModeBackground, DefaultModeHeadless:
		return nil
	default:
		return fmt.Errorf("defaultMode must be window, background, or headless")
	}
}

// ValidateBackgroundScope validates how persistent background profiles are scoped.
// Empty string defaults to "session" (strict per-conversation isolation).
func ValidateBackgroundScope(scope string) error {
	switch strings.TrimSpace(scope) {
	case "", BackgroundScopeSession, BackgroundScopeProject:
		return nil
	default:
		return fmt.Errorf("backgroundProfileScope must be session or project")
	}
}

// SettingsPath returns ~/.hoxi/browser-settings.json.
func SettingsPath() string {
	return hoxipaths.BrowserSettingsPath()
}

// ValidateIdleMinutes validates a user-supplied Chrome idle timeout in minutes.
// Zero disables automatic idle closing; positive values are capped at 24 hours.
func ValidateIdleMinutes(minutes int) error {
	if minutes < 0 || minutes > MaxIdleMinutes {
		return fmt.Errorf("idleMinutes must be between 0 and %d", MaxIdleMinutes)
	}
	return nil
}

func defaultIdleMinutesFromEnv() int {
	if raw := strings.TrimSpace(os.Getenv("HOXI_BROWSER_IDLE_MINUTES")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && ValidateIdleMinutes(n) == nil {
			return n
		}
	}
	return DefaultIdleMinutes
}

func defaultIdleTimeoutFromEnv() time.Duration {
	return time.Duration(defaultIdleMinutesFromEnv()) * time.Minute
}

// LoadSettings reads persisted browser settings from path, falling back to
// HOXI_BROWSER_IDLE_MINUTES or DefaultIdleMinutes (30) when absent or invalid.
func LoadSettings(path string) Settings {
	fallback := Settings{IdleMinutes: defaultIdleMinutesFromEnv()}
	if strings.TrimSpace(path) == "" {
		return fallback
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fallback
	}
	var parsed struct {
		IdleMinutes            *int   `json:"idleMinutes"`
		DefaultMode            string `json:"defaultMode"`
		BackgroundProfileScope string `json:"backgroundProfileScope"`
		Engine                 string `json:"engine"`
		CustomExecutable       string `json:"customExecutable"`
		CustomSHA256           string `json:"customSHA256"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return fallback
	}
	out := fallback
	if parsed.IdleMinutes != nil && ValidateIdleMinutes(*parsed.IdleMinutes) == nil {
		out.IdleMinutes = *parsed.IdleMinutes
	}
	mode := strings.TrimSpace(parsed.DefaultMode)
	if mode != "" && ValidateDefaultMode(mode) == nil {
		out.DefaultMode = mode
	}
	bgScope := strings.TrimSpace(parsed.BackgroundProfileScope)
	if bgScope != "" && ValidateBackgroundScope(bgScope) == nil {
		out.BackgroundProfileScope = bgScope
	}
	out.Engine, out.CustomExecutable = parsed.Engine, parsed.CustomExecutable
	out.CustomSHA256 = parsed.CustomSHA256
	return out
}

// SaveFullSettings atomically persists all browser settings to path.
func SaveFullSettings(path string, cfg Settings) error {
	if !ValidEngine(cfg.Engine) || (cfg.Engine != "custom" && (cfg.CustomExecutable != "" || cfg.CustomSHA256 != "")) ||
		(cfg.Engine == "custom" && (cfg.CustomExecutable == "" || len(cfg.CustomSHA256) != 64)) {
		return fmt.Errorf("invalid browser engine")
	}
	if err := ValidateIdleMinutes(cfg.IdleMinutes); err != nil {
		return err
	}
	cfg.DefaultMode = strings.TrimSpace(cfg.DefaultMode)
	if err := ValidateDefaultMode(cfg.DefaultMode); err != nil {
		return err
	}
	cfg.BackgroundProfileScope = strings.TrimSpace(cfg.BackgroundProfileScope)
	if err := ValidateBackgroundScope(cfg.BackgroundProfileScope); err != nil {
		return err
	}
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if raw, err := os.ReadFile(path); err == nil {
		var previous Settings
		if json.Unmarshal(raw, &previous) != nil {
			backup := path + ".corrupt-" + strconv.FormatInt(time.Now().UnixNano(), 10)
			if err := hoxipaths.WriteFileAtomic(backup, raw, 0o600); err != nil {
				return err
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return hoxipaths.WriteJSONAtomic(path, cfg, 0o600)
}

// SaveSettings atomically persists browser idle timeout to path while
// preserving any saved defaultMode.
func SaveSettings(path string, minutes int) error {
	if err := ValidateIdleMinutes(minutes); err != nil {
		return err
	}
	if strings.TrimSpace(path) == "" {
		return nil
	}
	existing := LoadSettings(path)
	existing.IdleMinutes = minutes
	return SaveFullSettings(path, existing)
}

// IdleTimeout returns the active Chrome inactivity timeout (0 when disabled).
func (s *Service) IdleTimeout() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.idleTimeout
}

// IdleMinutes returns the active Chrome inactivity timeout in whole minutes (0 when disabled).
func (s *Service) IdleMinutes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idleTimeout <= 0 {
		return 0
	}
	return int(s.idleTimeout / time.Minute)
}

// SetIdleMinutes updates the Chrome inactivity timeout at runtime.
// Passing 0 disables automatic idle shutdown.
func (s *Service) SetIdleMinutes(minutes int) error {
	if err := ValidateIdleMinutes(minutes); err != nil {
		return err
	}
	s.mu.Lock()
	s.idleTimeout = time.Duration(minutes) * time.Minute
	s.mu.Unlock()
	return nil
}

// DefaultMode returns the effective default launch mode for new sessions
// ("window", "background", or "headless").
func (s *Service) DefaultMode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.effectiveDefaultModeLocked()
}

// SetDefaultMode updates the global default browser mode ("window",
// "background", "headless", or "" to follow SetDefaultWindowMode).
func (s *Service) SetDefaultMode(mode string) error {
	mode = strings.TrimSpace(mode)
	if err := ValidateDefaultMode(mode); err != nil {
		return err
	}
	s.mu.Lock()
	s.defaultMode = mode
	s.mu.Unlock()
	return nil
}

// BackgroundProfileScope returns how persistent background profiles are scoped
// ("session" by default, or "project" to share logins across conversations in the same project).
func (s *Service) BackgroundProfileScope() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.backgroundScope == BackgroundScopeProject {
		return BackgroundScopeProject
	}
	return BackgroundScopeSession
}

// SetBackgroundProfileScope sets how persistent background profiles are scoped
// ("session", "project", or "" for default "session").
func (s *Service) SetBackgroundProfileScope(scope string) error {
	scope = strings.TrimSpace(scope)
	if err := ValidateBackgroundScope(scope); err != nil {
		return err
	}
	s.mu.Lock()
	s.backgroundScope = scope
	s.mu.Unlock()
	return nil
}

// reapIdle closes idle browsers until the service closes.
func (s *Service) reapIdle(interval time.Duration) {
	defer close(s.reaperDone)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.closeIdleScopes()
		}
	}
}

// closeIdleScopes stops every Chrome that has gone unused for s.idleTimeout and
// returns how many it stopped. Use is any UI or agent state, frame or action
// request, and a stream connection while it is open; the inspector polls state
// only while its panel shows the session in a visible window. Manual control,
// Chrome Link (pairing or connected), an open stream, or an operation holding
// the gate always keep the browser.
func (s *Service) closeIdleScopes() int {
	type victim struct {
		key scopeKey
		sc  *scope
	}
	var victims []victim
	s.mu.Lock()
	timeout := s.idleTimeout
	if s.closed || timeout <= 0 {
		s.mu.Unlock()
		return 0
	}
	now := s.now()
	isBusy := s.isSessionBusy
	minutes := int(timeout / time.Minute)
	for key, sc := range s.scopes {
		select {
		case sc.gate <- struct{}{}:
		default:
			continue
		}
		if sc.closed || sc.browser == nil || sc.manualReason() != "" || sc.extension != nil || sc.pairToken != "" ||
			sc.stream != nil || sc.hasBusySession(key.session, isBusy) || now.Sub(sc.lastUsed) < timeout {
			<-sc.gate
			continue
		}
		// Record the notice while the old scope still holds the key, so no
		// newer scope can be created (and clear it) before it is written.
		s.noteIdleClosedLocked(key, now, minutes)
		victims = append(victims, victim{key, sc})
	}
	s.mu.Unlock()
	// Chrome shutdown and profile removal never run under the service lock.
	for _, v := range victims {
		s.remove(v.key, v.sc)
		<-v.sc.gate
	}
	return len(victims)
}

func (s *Service) noteIdleClosedLocked(key scopeKey, at time.Time, minutes int) {
	sc := s.scopes[key]
	s.idleClosed[key] = idleNotice{at: at, minutes: minutes, window: sc != nil && sc.window}
	if len(s.idleClosed) <= maxIdleNotices {
		return
	}
	var oldest scopeKey
	found := false
	for k, n := range s.idleClosed {
		if k != key && (!found || n.at.Before(s.idleClosed[oldest].at)) {
			oldest, found = k, true
		}
	}
	delete(s.idleClosed, oldest)
}

// idleState is the state of a scope that does not exist. It says whether the
// browser was stopped for inactivity until the scope is created again.
func (s *Service) idleState(key scopeKey) State {
	state := emptyState()
	s.mu.Lock()
	notice, closed := s.idleClosed[key]
	effMode := s.effectiveDefaultModeLocked()
	defaultBg := s.defaultBackgroundForKeyLocked(key)
	s.mu.Unlock()
	pref, hasPref, prefErr := s.savedModePreference(key)
	switch {
	case prefErr != nil:
		state.Mode = backgroundMode
	case hasPref:
		if pref.Mode == backgroundMode {
			state.Mode = backgroundMode
		} else if pref.Mode == DefaultModeWindow && os.Getenv("HOXI_BROWSER_HEADLESS") != "1" {
			state.Mode = DefaultModeWindow
		}
	case defaultBg:
		state.Mode = backgroundMode
	case effMode == DefaultModeWindow:
		state.Mode = DefaultModeWindow
	}
	if closed {
		state.IdleClosed, state.IdleMinutes = true, notice.minutes
	}
	s.applyStoreMetadata(key.session, key.directory, &state)
	return state
}
