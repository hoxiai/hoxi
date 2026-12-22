package computer

import (
	"context"
	"math"
	"time"
)

const (
	ActionFeedbackBeforeForeground = "before_foreground"
	ActionFeedbackDispatched       = "dispatched"

	cursorTakeoverThresholdPx = 64.0
	syntheticEscapeGuardTTL   = 250 * time.Millisecond
)

// ActionFeedback describes a targeted desktop input event for optional visual
// feedback overlays (e.g. hiding a beacon before occlusion checks and pulsing
// the target point after a foreground action lands).
type ActionFeedback struct {
	Phase        string
	Action       string
	DispatchTier string
	AppName      string
	Scope        Scope
	WindowBounds Rect
	TargetRect   Rect
	HasTarget    bool
	ScreenX      float64
	ScreenY      float64
}

// KillSwitchBackend optionally installs a lightweight physical Escape double-tap
// emergency stop monitor while at least one computer grant is active.
type KillSwitchBackend interface {
	ArmKillSwitch(onTrigger func()) (disarm func(), ok bool)
}

// CaptureCacheBackend optionally maintains a bounded local single-window frame
// stream so consecutive screenshots avoid cold-starting screen capture.
type CaptureCacheBackend interface {
	InspectFresh(ctx context.Context, app App, window string, image bool, freshAfter time.Time) (Snapshot, error)
	ReleaseCaptureCache(windowID string)
}

// CursorPositionBackend optionally reports the current physical pointer
// coordinates in logical top-left screen pixels so foreground sequences can
// detect immediate human mouse takeover.
type CursorPositionBackend interface {
	CursorPosition(ctx context.Context) (x, y float64, ok bool)
}

// SetStateObserver registers a callback notified after grant or execution
// status transitions (never invoked while holding internal grant locks).
func (s *Service) SetStateObserver(fn func([]Grant)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.stateObserver = fn
	s.mu.Unlock()
}

// SetActionFeedbackObserver registers a callback notified before foreground
// dispatch and after targeted actions complete.
func (s *Service) SetActionFeedbackObserver(fn func(ActionFeedback)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.actionFeedbackObserver = fn
	s.mu.Unlock()
}

// SetEmergencyStopObserver registers a callback invoked when the global
// physical emergency kill switch (double-Esc) fires.
func (s *Service) SetEmergencyStopObserver(fn func()) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.emergencyStopObserver = fn
	s.mu.Unlock()
}

// KillSwitchArmed reports whether the OS-level physical double-Esc emergency
// stop monitor is currently armed.
func (s *Service) KillSwitchArmed() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	armed := s.killSwitchArmed
	s.mu.Unlock()
	return armed
}

// TriggerEmergencyStop immediately stops all active computer grants, cancels
// in-flight actions, releases capture caches, and notifies emergency listeners.
func (s *Service) TriggerEmergencyStop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	hadGrants := len(s.grants) > 0
	onStop := s.emergencyStopObserver
	var cleanups []func()
	if hadGrants {
		s.generation++
		for scope, grant := range s.grants {
			signalGrantStateLocked(grant, false)
			if grant.cancel != nil {
				grant.cancel()
			}
			if grant.cleanup != nil {
				cleanups = append(cleanups, grant.cleanup)
				grant.cleanup = nil
			}
			delete(s.grants, scope)
		}
	}
	s.mu.Unlock()
	if !hadGrants {
		s.syncKillSwitch()
		return
	}
	for _, fn := range cleanups {
		go fn()
	}
	s.releaseCaptureCache("")
	s.syncKillSwitch()
	if onStop != nil {
		onStop()
	}
	s.notifyStateChanged()
}

func (s *Service) hasActiveUnpausedGrantLocked() bool {
	for _, g := range s.grants {
		if g != nil && !g.Paused {
			return true
		}
	}
	return false
}

func (s *Service) syncKillSwitch() {
	if s == nil {
		return
	}
	ks, ok := s.backend.(KillSwitchBackend)
	if !ok {
		return
	}
	s.killSwitchMu.Lock()
	defer s.killSwitchMu.Unlock()

	s.mu.Lock()
	wantArmed := s.hasActiveUnpausedGrantLocked()
	s.mu.Unlock()

	if wantArmed && s.killSwitchDisarm == nil {
		disarm, armed := ks.ArmKillSwitch(func() {
			s.TriggerEmergencyStop()
		})
		if armed && disarm != nil {
			s.mu.Lock()
			stillWanted := s.hasActiveUnpausedGrantLocked()
			if stillWanted {
				s.killSwitchArmed = true
			}
			s.mu.Unlock()
			if stillWanted {
				s.killSwitchDisarm = disarm
			} else {
				disarm()
			}
		}
		return
	}
	if !wantArmed && s.killSwitchDisarm != nil {
		disarm := s.killSwitchDisarm
		s.killSwitchDisarm = nil
		s.mu.Lock()
		s.killSwitchArmed = false
		s.mu.Unlock()
		disarm()
	}
}

func (s *Service) notifyStateChanged() {
	if s == nil {
		return
	}
	s.observerMu.Lock()
	defer s.observerMu.Unlock()
	s.mu.Lock()
	fn := s.stateObserver
	s.mu.Unlock()
	if fn == nil {
		return
	}
	fn(s.ActiveGrants())
}

func (s *Service) emitActionFeedback(ev ActionFeedback) {
	if s == nil {
		return
	}
	s.mu.Lock()
	fn := s.actionFeedbackObserver
	s.mu.Unlock()
	if fn != nil {
		fn(ev)
	}
}

func (s *Service) releaseCaptureCache(windowID string) {
	if s == nil {
		return
	}
	if cache, ok := s.backend.(CaptureCacheBackend); ok {
		cache.ReleaseCaptureCache(windowID)
	}
}

func (s *Service) inspectBackend(ctx context.Context, app App, window string, image bool, freshAfter time.Time) (Snapshot, error) {
	return s.inspectWithBackend(ctx, s.backend, app, window, image, freshAfter)
}

func (s *Service) inspectWithBackend(ctx context.Context, be Backend, app App, window string, image bool, freshAfter time.Time) (Snapshot, error) {
	if be == nil {
		be = s.backend
	}
	if image && !freshAfter.IsZero() {
		if cache, ok := be.(CaptureCacheBackend); ok {
			return cache.InspectFresh(ctx, app, window, image, freshAfter)
		}
	}
	return be.Inspect(ctx, app, window, image)
}

func (s *Service) recordSyntheticCursor(x, y float64, valid bool) {
	s.mu.Lock()
	s.hasSyntheticCursor = valid
	if valid {
		s.lastSyntheticCursorX = x
		s.lastSyntheticCursorY = y
	}
	s.mu.Unlock()
}

func (s *Service) cursorMovedAwayFromSynthetic(ctx context.Context) bool {
	cp, ok := s.backend.(CursorPositionBackend)
	if !ok {
		return false
	}
	s.mu.Lock()
	hasLast := s.hasSyntheticCursor
	lastX, lastY := s.lastSyntheticCursorX, s.lastSyntheticCursorY
	s.mu.Unlock()
	if !hasLast {
		return false
	}
	curX, curY, valid := cp.CursorPosition(ctx)
	if !valid {
		return false
	}
	return math.Hypot(curX-lastX, curY-lastY) > cursorTakeoverThresholdPx
}

func buildActionFeedback(phase, tier string, scope Scope, target App, window Window, a Action, element Element) ActionFeedback {
	ev := ActionFeedback{
		Phase:        phase,
		Action:       a.Action,
		DispatchTier: tier,
		AppName:      target.Name,
		Scope:        scope,
		WindowBounds: window.Bounds,
	}
	if a.ElementID > 0 && element.Bounds.Width > 0 && element.Bounds.Height > 0 {
		ev.TargetRect = element.Bounds
		ev.ScreenX = element.Bounds.X + element.Bounds.Width/2
		ev.ScreenY = element.Bounds.Y + element.Bounds.Height/2
		ev.HasTarget = true
		return ev
	}
	if a.PointProvided || a.Action == "click" || a.Action == "move" || a.Action == "drag" || a.Action == "scroll" {
		sx := window.Bounds.X + a.X
		sy := window.Bounds.Y + a.Y
		ev.ScreenX = sx
		ev.ScreenY = sy
		ev.TargetRect = Rect{X: sx - 18, Y: sy - 18, Width: 36, Height: 36}
		ev.HasTarget = true
	}
	return ev
}
