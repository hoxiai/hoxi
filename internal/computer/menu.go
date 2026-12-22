package computer

import (
	"context"
	"errors"
	"strings"
)

// MenuItem describes a top-level or nested native application menu bar item.
type MenuItem struct {
	Title    string     `json:"title"`
	Path     []string   `json:"path"`
	Enabled  bool       `json:"enabled"`
	Shortcut string     `json:"shortcut,omitempty"`
	Children []MenuItem `json:"children,omitempty"`
}

// MenuBackend optionally inspects and semantically triggers native application
// menu bar items (e.g. macOS AXMenuBar -> AXPress) without hijacking the cursor.
type MenuBackend interface {
	ListMenus(ctx context.Context, app App) ([]MenuItem, error)
	TriggerMenu(ctx context.Context, app App, path []string) error
}

// ValidateMenuPath validates a menu invocation path such as ["File", "Export..."].
func ValidateMenuPath(path []string) ([]string, error) {
	if len(path) == 0 || len(path) > 6 {
		return nil, errors.New("invalid_menu_path")
	}
	clean := make([]string, 0, len(path))
	for _, seg := range path {
		trimmed := strings.TrimSpace(seg)
		if trimmed == "" || len(trimmed) > 128 {
			return nil, errors.New("invalid_menu_path")
		}
		clean = append(clean, trimmed)
	}
	return clean, nil
}

// ListMenus returns the authorized application's menu bar structure when
// supported by the platform backend.
func (s *Service) ListMenus(ctx context.Context, scope Scope) ([]MenuItem, error) {
	select {
	case s.operation <- struct{}{}:
		defer func() { <-s.operation }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	s.mu.Lock()
	grant := s.grants[scope]
	if grant == nil || grant.Paused {
		s.mu.Unlock()
		return nil, errors.New("app_permission_required_or_paused")
	}
	target := grant.App
	be := s.backendForGrant(grant)
	epoch := grantEpoch{grant, grant.generation}
	s.mu.Unlock()

	if err := s.aliveWithBackend(ctx, be, target); err != nil {
		return nil, err
	}
	mb, ok := be.(MenuBackend)
	if !ok {
		return nil, errors.New("menu_bar_unsupported")
	}
	items, err := mb.ListMenus(ctx, target)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	stillValid := epoch.matches(s.grants[scope])
	s.mu.Unlock()
	if !stillValid {
		return nil, errors.New("app_permission_changed")
	}
	return items, nil
}

// ExecuteMenu triggers a menu bar item semantically and re-observes the app.
func (s *Service) ExecuteMenu(ctx context.Context, scope Scope, path []string, windowID string, opts ObserveOptions, requiresAutoApprove bool) (InputReceipt, error) {
	cleanPath, err := ValidateMenuPath(path)
	if err != nil {
		return InputReceipt{}, err
	}
	select {
	case s.operation <- struct{}{}:
		defer func() { <-s.operation }()
	case <-ctx.Done():
		return InputReceipt{}, ctx.Err()
	}
	s.mu.Lock()
	grant := s.grants[scope]
	if grant == nil || grant.Paused {
		s.mu.Unlock()
		return InputReceipt{}, errors.New("app_permission_required_or_paused")
	}
	if requiresAutoApprove && !grant.AutoApprove {
		s.mu.Unlock()
		return InputReceipt{}, errors.New("continuous_input_disabled")
	}
	op, cancel := context.WithCancel(ctx)
	grant.cancel = cancel
	grant.autoInput = requiresAutoApprove
	grant.InFlight = true
	grant.InFlightAction = "menu"
	grant.YieldingToUser = false
	clear(grant.observations)
	target := grant.App
	be := s.backendForGrant(grant)
	epoch := grantEpoch{grant, grant.generation}
	s.mu.Unlock()
	s.notifyStateChanged()
	defer func() {
		cancel()
		s.mu.Lock()
		grant.cancel = nil
		grant.autoInput = false
		grant.InFlight = false
		grant.InFlightAction = ""
		grant.YieldingToUser = false
		s.mu.Unlock()
		s.notifyStateChanged()
	}()

	if err := s.aliveWithBackend(op, be, target); err != nil {
		return InputReceipt{}, err
	}
	mb, ok := be.(MenuBackend)
	if !ok {
		return InputReceipt{}, errors.New("menu_bar_unsupported")
	}
	beforeSnap, _ := be.Inspect(op, target, windowID, false)
	if err := mb.TriggerMenu(op, target, cleanPath); err != nil {
		return InputReceipt{}, err
	}
	dispatchDoneAt := s.now()
	s.mu.Lock()
	if epoch.matches(s.grants[scope]) {
		grant.BlockedAction = ""
		grant.LastAction = "menu"
		grant.LastActionAt = dispatchDoneAt.UnixMilli()
		grant.LastDispatchTier = DispatchTierSemantic
	}
	s.mu.Unlock()

	receipt := InputReceipt{
		InputStatus:       "dispatched",
		DispatchTier:      DispatchTierSemantic,
		ObservationStatus: "unavailable",
	}
	if err := sleepContext(op, s.postInputDelay); err != nil {
		receipt.ObservationError = err.Error()
		return receipt, nil
	}
	// Menus can open a new window/dialog; fall back to top window if wanted closed.
	snap, obsErr := s.observeLockedWithOptions(op, scope, windowID, opts, &epoch, nil, dispatchDoneAt)
	if obsErr != nil && windowID != "" && errors.Is(obsErr, errNoVisibleTargetWindow) {
		snap, obsErr = s.observeLockedWithOptions(op, scope, "", opts, &epoch, nil, dispatchDoneAt)
	}
	if obsErr != nil {
		receipt.ObservationError = obsErr.Error()
		return receipt, nil
	}
	receipt.ObservationStatus = "observed"
	receipt.Snapshot = &snap
	receipt.Changed = computeActionChanged(beforeSnap, "", snap)
	receipt.Diff = computeObservationDiff(beforeSnap, snap)
	return receipt, nil
}
