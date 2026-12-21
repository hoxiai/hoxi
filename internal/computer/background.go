package computer

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

var (
	errBackgroundRequiresForeground = errors.New("background_mode_requires_foreground")
	errBackgroundActionUnsupported  = errors.New("action_not_supported_in_background_mode")
	errBackgroundOnly               = errors.New("computer_background_only_enabled")
)

func settingsHomeState(home string) (exists bool, err error) {
	if home == "" {
		return false, errors.New("computer_settings_unavailable")
	}
	info, err := os.Lstat(home)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		info, err = os.Stat(home)
		if err != nil {
			return false, err
		}
	}
	if !info.IsDir() {
		return false, errors.New("computer_settings_unavailable")
	}
	return true, nil
}

// Never persist application identity, consent, or continuous input.
func loadBackgroundOnly() bool {
	home := hoxipaths.Home()
	exists, err := settingsHomeState(home)
	if err != nil {
		return true
	}
	if !exists {
		return false
	}
	_, err = os.Lstat(filepath.Join(home, "computer-background-only"))
	return !errors.Is(err, os.ErrNotExist)
}

// Tighten live grants before disk I/O; on a write failure keep the safer
// policy. Disabling the lock never promotes an existing grant to foreground.
func (s *Service) SetBackgroundOnly(enabled bool) error {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if enabled {
		s.mu.Lock()
		s.backgroundOnly = true
		for _, g := range s.grants {
			setModeLocked(g, ExecutionModeBackground)
		}
		s.mu.Unlock()
		s.drainForeground()
		s.notifyStateChanged()
	}
	home := hoxipaths.Home()
	if !enabled {
		exists, err := settingsHomeState(home)
		if err != nil {
			return err
		}
		if exists {
			if err := os.Remove(filepath.Join(home, "computer-background-only")); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		s.mu.Lock()
		s.backgroundOnly = false
		s.mu.Unlock()
		return nil
	}
	path := hoxipaths.Join("computer-background-only")
	if path == "" {
		return errors.New("computer_settings_unavailable")
	}
	return hoxipaths.WriteFileAtomic(path, nil, 0o600)
}

// Cancellation cannot interrupt a synchronous native call. Do not acknowledge
// a restriction while a previously admitted foreground dispatch is returning.
func (s *Service) drainForeground() {
	s.foregroundMu.Lock()
	s.foregroundMu.Unlock()
}

func (s *Service) initialModeLocked(scope Scope, requested ExecutionMode) (ExecutionMode, error) {
	if requested != "" {
		mode, err := ParseExecutionMode(string(requested))
		if err != nil {
			return "", err
		}
		if s.backgroundOnly && mode != ExecutionModeBackground {
			return "", errBackgroundOnly
		}
		return mode, nil
	}
	// An agent-initiated app switch must not undo an explicit restriction.
	previous := s.grants[scope]
	if s.backgroundOnly || previous != nil && previous.ExecutionMode == ExecutionModeBackground {
		return ExecutionModeBackground, nil
	}
	return ExecutionModeAuto, nil
}

func setModeLocked(g *sessionGrant, mode ExecutionMode) {
	if g.ExecutionMode == mode {
		return
	}
	g.BlockedAction = ""
	g.ExecutionMode = mode
	if mode == ExecutionModeBackground && g.cancel != nil {
		// A previous dispatch may still be waiting for an idle desktop.
		g.cancel()
	}
}
