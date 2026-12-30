package browser

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

// sessionModePreference persists a session's explicit or active browser launch
// mode ("window" | "background") and bound store profile key across service
// restarts so Desktop Window sessions never silently downgrade to headless
// background mode or lose their profile binding after restart.
//
// Note: manual takeover (sc.manual) is intentionally NEVER persisted so a
// restart never traps automation in a stale manual=true state.
type sessionModePreference struct {
	Mode       string `json:"mode"`
	ProfileKey string `json:"profileKey,omitempty"`
	UpdatedAt  int64  `json:"updatedAt"`
}

func modeSessionDir(root, session string) string {
	return filepath.Join(root+"-modes", profileHash(session))
}

func modePreferencePath(root string, key scopeKey) (string, error) {
	if root == "" || key.session == "" || key.session == "default" || strings.HasPrefix(key.session, previewScopePrefix) {
		return "", nil
	}
	bgDir := backgroundSessionDir(root, key.session)
	if pendingBackgroundDeletion(bgDir) {
		return "", errSessionDeleting
	}
	dir := modeSessionDir(root, key.session)
	path := filepath.Join(dir, profileHash(key.directory)+".json")
	for _, p := range []string{filepath.Dir(dir), dir} {
		info, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			return path, nil
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", errBackgroundProfile
		}
	}
	return path, nil
}

func normalizePersistedProfileKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if trimmed == "default" {
		return "default"
	}
	return sanitizeProfileSubKey(trimmed)
}

// savedModePreference loads a persisted session mode preference. When no JSON
// preference exists yet, it falls back to the legacy background .enabled marker
// for backward compatibility.
func (s *Service) savedModePreference(key scopeKey) (sessionModePreference, bool, error) {
	if s == nil {
		return sessionModePreference{}, false, nil
	}
	root := s.currentProfileRoot()
	path, err := modePreferencePath(root, key)
	if err != nil {
		return sessionModePreference{}, false, err
	}
	if path != "" {
		info, statErr := os.Lstat(path)
		if statErr == nil {
			if !info.Mode().IsRegular() {
				return sessionModePreference{}, false, errBackgroundProfile
			}
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				return sessionModePreference{}, false, errBackgroundProfile
			}
			var pref sessionModePreference
			if unmarshalErr := json.Unmarshal(raw, &pref); unmarshalErr != nil {
				backup := path + ".corrupt-" + strconv.FormatInt(time.Now().UnixNano(), 10)
				_ = hoxipaths.WriteFileAtomic(backup, raw, 0o600)
				_ = os.Remove(path)
			} else {
				mode := strings.TrimSpace(pref.Mode)
				if mode == DefaultModeWindow || mode == backgroundMode {
					pref.Mode = mode
					pref.ProfileKey = normalizePersistedProfileKey(pref.ProfileKey)
					return pref, true, nil
				}
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return sessionModePreference{}, false, errBackgroundProfile
		}
	}
	bg, bgErr := s.savedBackground(key)
	if bgErr != nil {
		return sessionModePreference{}, false, bgErr
	}
	if bg {
		return sessionModePreference{Mode: backgroundMode}, true, nil
	}
	return sessionModePreference{}, false, nil
}

func (s *Service) saveModePreference(key scopeKey, mode, profileKey string) error {
	if s == nil {
		return nil
	}
	mode = strings.TrimSpace(mode)
	if mode != DefaultModeWindow && mode != backgroundMode {
		return errors.New("unsupported browser mode preference")
	}
	path, err := modePreferencePath(s.currentProfileRoot(), key)
	if err != nil {
		return err
	}
	if path == "" {
		return nil
	}
	pref := sessionModePreference{
		Mode:       mode,
		ProfileKey: normalizePersistedProfileKey(profileKey),
		UpdatedAt:  s.now().UnixMilli(),
	}
	if err := hoxipaths.WriteJSONAtomic(path, pref, 0o600); err != nil {
		return errBackgroundProfile
	}
	if mode == DefaultModeWindow {
		// Clear any legacy .enabled background marker so window preference wins.
		_ = s.saveBackground(key, false)
	}
	return nil
}

func (s *Service) clearModePreference(key scopeKey) error {
	if s == nil {
		return nil
	}
	path, err := modePreferencePath(s.currentProfileRoot(), key)
	if err != nil || path == "" {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errBackgroundProfile
	}
	return nil
}

// hasSavedWindowPreference reports whether callerKey or unifiedKey has a
// persisted Desktop Window mode preference (and callerKey has not explicitly
// opted into background mode).
func (s *Service) hasSavedWindowPreference(callerKey, unifiedKey scopeKey) bool {
	if s == nil || os.Getenv("HOXI_BROWSER_HEADLESS") == "1" {
		return false
	}
	if callerKey.session != "" {
		if pref, ok, err := s.savedModePreference(callerKey); err == nil && ok {
			return pref.Mode == DefaultModeWindow
		}
	}
	if unifiedKey.session != "" && unifiedKey != callerKey {
		if pref, ok, err := s.savedModePreference(unifiedKey); err == nil && ok {
			return pref.Mode == DefaultModeWindow
		}
	}
	// An idle window is a restart, not a first launch. Its profile may not
	// have had a writable preference store (or may predate persistence).
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.idleClosed[unifiedKey].window || s.idleClosed[callerKey].window
}

// effectiveProfileKey resolves the live store profile key for (sessionID, dir)
// and falls back to the unified workstore_ prefix or persisted mode preference
// after a service restart if the live resolver has not yet re-hydrated it.
func (s *Service) effectiveProfileKey(sessionID, directory string) string {
	if s == nil {
		return ""
	}
	sid := strings.TrimSpace(sessionID)
	s.mu.Lock()
	resolveProfile := s.resolveProfile
	s.mu.Unlock()
	if resolveProfile != nil && sid != "" {
		if live := strings.TrimSpace(resolveProfile(sid, directory)); live != "" {
			return live
		}
	}
	if rest, ok := strings.CutPrefix(sid, "workstore_"); ok {
		if norm := normalizePersistedProfileKey(rest); norm != "" {
			return norm
		}
	}
	if sid != "" && directory != "" {
		if pref, ok, err := s.savedModePreference(scopeKey{directory: directory, session: sid}); err == nil && ok && pref.ProfileKey != "" {
			return pref.ProfileKey
		}
	}
	return ""
}

// initialScopeMode computes the initial (window, background) launch mode for a
// newly acquired scope using persisted preferences first and falling back to
// global defaults.
func (s *Service) initialScopeMode(key scopeKey, pref sessionModePreference, hasPref bool) (window, background bool) {
	headlessForced := os.Getenv("HOXI_BROWSER_HEADLESS") == "1"
	if hasPref {
		switch pref.Mode {
		case backgroundMode:
			return false, true
		case DefaultModeWindow:
			if !headlessForced {
				return true, false
			}
			return false, false
		}
	}
	background = s.defaultBackgroundForKeyLocked(key)
	window = !background && s.effectiveDefaultModeLocked() == DefaultModeWindow
	return window, background
}

// persistExplicitModeChange records a user UI action="mode" selection (and its
// profile binding) across both the caller session and unified store scope when
// applicable.
func (s *Service) persistExplicitModeChange(callerSession, callerDir string, key scopeKey, window, background bool) {
	if s == nil {
		return
	}
	callerKey := scopeKey{directory: callerDir, session: callerSession}
	profileKey := s.effectiveProfileKey(callerSession, callerDir)
	if profileKey == "" {
		profileKey = s.effectiveProfileKey(key.session, key.directory)
	}
	switch {
	case background:
		_ = s.saveModePreference(key, backgroundMode, profileKey)
		if callerSession != "" && callerKey != key {
			_ = s.saveModePreference(callerKey, backgroundMode, profileKey)
		}
	case window:
		_ = s.saveModePreference(key, DefaultModeWindow, profileKey)
		if callerSession != "" && callerKey != key {
			_ = s.saveModePreference(callerKey, DefaultModeWindow, profileKey)
		}
		if profileKey != "" {
			unified := "workstore_" + profileKey
			if sessionPattern.MatchString(unified) {
				uKey := scopeKey{directory: callerDir, session: unified}
				if uKey != key && uKey != callerKey {
					_ = s.saveModePreference(uKey, DefaultModeWindow, profileKey)
				}
			}
		}
	default:
		_ = s.clearModePreference(key)
		if callerSession != "" && callerKey != key && !strings.HasPrefix(key.session, "workstore_") {
			_ = s.clearModePreference(callerKey)
		}
	}
}

// persistWindowModeOnStart records Desktop Window mode + profile binding when a
// Desktop Window browser actually starts, so a subsequent daemon restart
// restores window mode instead of downgrading to headless background.
func (s *Service) persistWindowModeOnStart(callerSession, callerDir string, key scopeKey, sc *scope) {
	if s == nil || sc == nil || !sc.window || sc.background {
		return
	}
	profileKey := s.effectiveProfileKey(callerSession, callerDir)
	if profileKey == "" {
		profileKey = s.effectiveProfileKey(key.session, key.directory)
	}
	_ = s.saveModePreference(key, DefaultModeWindow, profileKey)
	if callerSession != "" && callerDir != "" {
		callerKey := scopeKey{directory: callerDir, session: callerSession}
		if callerKey != key {
			// Respect an explicit background preference on callerKey.
			if pref, ok, err := s.savedModePreference(callerKey); err == nil && (!ok || pref.Mode != backgroundMode) {
				_ = s.saveModePreference(callerKey, DefaultModeWindow, profileKey)
			}
		}
	}
}

func (s *Service) defaultBackgroundForKeyLocked(key scopeKey) bool {
	return s.effectiveDefaultModeLocked() == DefaultModeBackground &&
		s.profileRoot != "" &&
		key.session != "default" &&
		!strings.HasPrefix(key.session, previewScopePrefix) &&
		!strings.HasPrefix(key.session, "workstore_")
}

func (s *Service) hasUnifiedWindowScope(sessionID, directory string) bool {
	if strings.HasPrefix(strings.TrimSpace(sessionID), "workstore_") {
		return false
	}
	s.mu.Lock()
	resolveProfile := s.resolveProfile
	effMode := s.effectiveDefaultModeLocked()
	s.mu.Unlock()
	if resolveProfile == nil || effMode != DefaultModeWindow {
		return false
	}
	storeKey := strings.TrimSpace(resolveProfile(sessionID, directory))
	if storeKey == "" {
		return false
	}
	return sessionPattern.MatchString("workstore_" + storeKey)
}

func forgetModeSession(root, session string) {
	if root == "" || session == "" || !isRealDir(root+"-modes") {
		return
	}
	dir := modeSessionDir(root, session)
	if !isRealDir(dir) {
		return
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		name := e.Name()
		if len(name) >= 32 && isHexToken(name[:32]) && strings.HasSuffix(name, ".json") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
	_ = os.Remove(dir)
}
