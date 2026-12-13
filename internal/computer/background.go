package computer

import (
	"errors"
	"os"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

var (
	errBackgroundRequiresForeground = errors.New("background_mode_requires_foreground")
	errBackgroundActionUnsupported  = errors.New("action_not_supported_in_background_mode")
	errBackgroundOnly               = errors.New("computer_background_only_enabled")
)

// Never persist application identity, consent, or continuous input.
func loadBackgroundOnly() bool {
	path := hoxipaths.Join("computer-background-only")
	_, err := os.Lstat(path)
	return path == "" || !errors.Is(err, os.ErrNotExist)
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
	}
	path := hoxipaths.Join("computer-background-only")
	if path == "" {
		return errors.New("computer_settings_unavailable")
	}
	if enabled {
		return hoxipaths.WriteFileAtomic(path, nil, 0o600)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.mu.Lock()
	s.backgroundOnly = false
	s.mu.Unlock()
	return nil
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
