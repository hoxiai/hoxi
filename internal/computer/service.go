// Package computer provides explicitly granted, session-scoped desktop control.
package computer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

const (
	DefaultWaitDuration = 5 * time.Second
	MaxWaitDuration     = 60 * time.Second
)

var errNoVisibleTargetWindow = errors.New("no_visible_target_window")

type Scope struct {
	SessionID string `json:"sessionID"`
	Directory string `json:"directory"`
}
type Permissions struct {
	Supported           bool   `json:"supported"`
	Platform            string `json:"platform"`
	Accessibility       bool   `json:"accessibility"`
	ScreenRecording     bool   `json:"screenRecording"`
	ForegroundOnly      bool   `json:"foregroundOnly"`
	SemanticSupported   bool   `json:"semanticSupported,omitempty"`
	BackgroundInput     bool   `json:"backgroundInput,omitempty"`
	BackgroundOnly      bool   `json:"backgroundOnly"`
	KillSwitchArmed     bool   `json:"killSwitchArmed,omitempty"`
	GroundingEnabled    bool   `json:"groundingEnabled,omitempty"`
	GroundingProviderID string `json:"groundingProviderID,omitempty"`
	GroundingModelID    string `json:"groundingModelID,omitempty"`
	AppName             string `json:"appName,omitempty"`
	BundleID            string `json:"bundleID,omitempty"`
	AppPath             string `json:"appPath,omitempty"`
}
type App struct {
	ID       string `json:"id"`
	PID      int    `json:"pid"`
	Name     string `json:"name"`
	BundleID string `json:"bundleID"`
	Path     string `json:"path"`
	Started  string `json:"started"`
	Blocked  bool   `json:"blocked"`
	Badge    string `json:"badge,omitempty"`
}

// BadgeBackend optionally returns a live read-only OS unread badge label (such
// as macOS Dock AXStatusLabel) for an allowed running application.
type BadgeBackend interface {
	AppBadge(ctx context.Context, app App) string
}
type Rect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}
type Window struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Bounds Rect   `json:"bounds"`
}
type Element struct {
	ID           int    `json:"id"`
	WindowID     string `json:"windowID"`
	NativeID     string `json:"nativeID,omitempty"`
	Role         string `json:"role"`
	Name         string `json:"name"`
	Value        string `json:"value,omitempty"`
	Bounds       Rect   `json:"bounds"`
	WindowBounds *Rect  `json:"windowBounds,omitempty"`
	Depth        int    `json:"depth,omitempty"`
	Secure       bool   `json:"secure,omitempty"`
	Focused      bool   `json:"focused,omitempty"`
	Disabled     bool   `json:"disabled,omitempty"`
	Checked      *bool  `json:"checked,omitempty"`
	Selected     *bool  `json:"selected,omitempty"`
	Expanded     *bool  `json:"expanded,omitempty"`
	Source       string `json:"source,omitempty"`
}
type Snapshot struct {
	App              App       `json:"app"`
	Windows          []Window  `json:"windows"`
	Elements         []Element `json:"elements"`
	ElementsComplete bool      `json:"elementsComplete"`
	WindowID         string    `json:"windowID"`
	ObservationID    string    `json:"observationID"`
	Image            string    `json:"image,omitempty"`
	Width            int       `json:"width"`
	Height           int       `json:"height"`
	Region           *Rect     `json:"region,omitempty"`
	Annotated        bool      `json:"annotated,omitempty"`
	OCRApplied       bool      `json:"ocrApplied,omitempty"`
	rawImageDigest   string
}
type Action struct {
	Action          string   `json:"action"`
	ObservationID   string   `json:"observationID"`
	WindowID        string   `json:"windowID"`
	ElementID       int      `json:"elementID,omitempty"`
	X               float64  `json:"x,omitempty"`
	Y               float64  `json:"y,omitempty"`
	PointProvided   bool     `json:"pointProvided,omitempty"`
	EndX            float64  `json:"endX,omitempty"`
	EndY            float64  `json:"endY,omitempty"`
	CoordinateSpace string   `json:"coordinateSpace,omitempty"`
	DeltaX          int      `json:"deltaX,omitempty"`
	DeltaY          int      `json:"deltaY,omitempty"`
	Button          string   `json:"button,omitempty"`
	ClickCount      int      `json:"clickCount,omitempty"`
	Modifiers       []string `json:"modifiers,omitempty"`
	Target          string   `json:"target,omitempty"`
	Refine          *bool    `json:"refine,omitempty"`
	Text            string   `json:"text,omitempty"`
	Key             string   `json:"key,omitempty"`
	Clear           bool     `json:"clear,omitempty"`
}
type Grant struct {
	// ControlID changes on both reauthorization and pause/resume. Only the
	// desktop DTO exposes it; it is not an agent capability.
	ControlID        string        `json:"-"`
	App              App           `json:"app"`
	Scope            Scope         `json:"scope"`
	Paused           bool          `json:"paused"`
	Active           bool          `json:"active"`
	VirtualDesktop   bool          `json:"virtualDesktop,omitempty"`
	AutoApprove      bool          `json:"autoApprove,omitempty"`
	ExecutionMode    ExecutionMode `json:"executionMode,omitempty"`
	YieldToUser      bool          `json:"yieldToUser"`
	LastAction       string        `json:"lastAction,omitempty"`
	LastActionAt     int64         `json:"lastActionAt,omitempty"`
	LastDispatchTier string        `json:"lastDispatchTier,omitempty"`
	BlockedAction    string        `json:"blockedAction,omitempty"`
	InFlight         bool          `json:"inFlight,omitempty"`
	InFlightAction   string        `json:"inFlightAction,omitempty"`
	YieldingToUser   bool          `json:"yieldingToUser,omitempty"`
	KillSwitchArmed  bool          `json:"killSwitchArmed,omitempty"`
}
type Backend interface {
	Permissions(context.Context, string) (Permissions, error)
	Apps(context.Context) ([]App, error)
	Inspect(context.Context, App, string, bool) (Snapshot, error)
	Input(context.Context, App, Window, Action) error
}
type observation struct {
	at          time.Time
	window      Window
	elements    []Element
	imageDigest string
	imageWidth  int
	imageHeight int
	cropRegion  *Rect
}
type grantEpoch struct {
	grant      *sessionGrant
	generation uint64
}

func (e grantEpoch) matches(grant *sessionGrant) bool {
	return grant == e.grant && grant != nil && !grant.Paused && grant.generation == e.generation
}

type sessionGrant struct {
	Grant
	generation   uint64
	observations map[string]observation
	cancel       context.CancelFunc
	autoInput    bool
	stateCh      chan struct{}
	backend      Backend
	cleanup      func()
}

func (s *Service) backendForGrant(grant *sessionGrant) Backend {
	if grant != nil && grant.backend != nil {
		return grant.backend
	}
	return s.backend
}

type Service struct {
	mu                        sync.Mutex
	settingsMu                sync.Mutex
	foregroundMu              sync.Mutex // native foreground call barrier, never acquired under mu
	observerMu                sync.Mutex // serializes state observer callbacks, never acquired under mu
	killSwitchMu              sync.Mutex // serializes OS kill-switch arm/disarm, never acquired under mu
	backgroundOnly            bool
	operation                 chan struct{}
	backend                   Backend
	grants                    map[Scope]*sessionGrant
	generation                uint64
	now                       func() time.Time
	postInputDelay            time.Duration
	stepDelay                 time.Duration
	lastSyntheticForegroundAt time.Time
	hasSyntheticCursor        bool
	lastSyntheticCursorX      float64
	lastSyntheticCursorY      float64
	userIdleThreshold         time.Duration
	userYieldTimeout          time.Duration
	userIdlePollInterval      time.Duration
	killSwitchDisarm          func()
	killSwitchArmed           bool
	stateObserver             func([]Grant)
	actionFeedbackObserver    func(ActionFeedback)
	emergencyStopObserver     func()
	llmClient                 llm.Client
	grounding                 GroundingConfig
}

func New() *Service {
	s := newService(nativeBackend{})
	s.backgroundOnly = loadBackgroundOnly()
	s.grounding = loadGroundingConfig()
	s.postInputDelay = 120 * time.Millisecond
	s.stepDelay = 60 * time.Millisecond
	return s
}

func signalGrantStateLocked(grant *sessionGrant, reset bool) {
	if grant == nil {
		return
	}
	if grant.stateCh != nil {
		close(grant.stateCh)
		grant.stateCh = nil
	}
	if reset {
		grant.stateCh = make(chan struct{})
	}
}

// NewWithBackend builds a Service over another desktop backend, for tests in
// packages that drive the computer routes.
func NewWithBackend(backend Backend) *Service { return newService(backend) }
func newService(backend Backend) *Service {
	return &Service{backend: backend, grants: make(map[Scope]*sessionGrant), operation: make(chan struct{}, 1), now: time.Now}
}
func opaqueID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(raw[:])
}
func (s *Service) Permissions(ctx context.Context, prompt string) (Permissions, error) {
	permissions, err := s.backend.Permissions(ctx, prompt)
	s.mu.Lock()
	permissions.BackgroundOnly = s.backgroundOnly
	permissions.KillSwitchArmed = s.killSwitchArmed
	if s.grounding.Enabled && s.grounding.ProviderID != "" && s.grounding.ModelID != "" {
		permissions.GroundingEnabled = true
		permissions.GroundingProviderID = s.grounding.ProviderID
		permissions.GroundingModelID = s.grounding.ModelID
	}
	s.mu.Unlock()
	return permissions, err
}
func sanitizeAppBadge(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	if len(runes) > 32 {
		return string(runes[:32])
	}
	return trimmed
}

func (s *Service) Apps(ctx context.Context) ([]App, error) {
	apps, err := s.backend.Apps(ctx)
	if len(apps) > 256 {
		apps = apps[:256]
	}
	for i := range apps {
		apps[i].Blocked = BlockedApp(apps[i])
		if apps[i].Blocked {
			apps[i].Badge = ""
		} else {
			apps[i].Badge = sanitizeAppBadge(apps[i].Badge)
		}
	}
	return apps, err
}
func (s *Service) Current(scope Scope) *Grant {
	s.mu.Lock()
	defer s.mu.Unlock()
	if grant := s.grants[scope]; grant != nil {
		copy := grant.Grant
		copy.KillSwitchArmed = s.killSwitchArmed
		return &copy
	}
	return nil
}

// CurrentWithBadge returns Current(scope) enriched with the live OS unread
// badge (e.g. macOS Dock AXStatusLabel) when supported, without taking a
// screenshot or leaking metadata for blocked/virtual apps.
func (s *Service) CurrentWithBadge(ctx context.Context, scope Scope) *Grant {
	cur := s.Current(scope)
	if cur == nil || cur.VirtualDesktop || BlockedApp(cur.App) {
		return cur
	}
	bb, ok := s.backend.(BadgeBackend)
	if !ok {
		cur.App.Badge = sanitizeAppBadge(cur.App.Badge)
		return cur
	}
	badgeCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	cur.App.Badge = sanitizeAppBadge(bb.AppBadge(badgeCtx, cur.App))
	return cur
}

func (s *Service) AuthorizationVersion() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.generation
}
func (s *Service) Authorize(ctx context.Context, scope Scope, appID string) (*Grant, error) {
	return s.authorize(ctx, scope, appID, nil, GrantOptions{})
}

// AuthorizeConfirmed atomically rejects confirmations superseded by a stop,
// revoke, pause or another grant, including while native permission checks ran.
func (s *Service) AuthorizeConfirmed(ctx context.Context, scope Scope, appID string, version uint64) (*Grant, error) {
	return s.authorize(ctx, scope, appID, &version, GrantOptions{})
}
func (s *Service) AuthorizeConfirmedWithAutoApprove(ctx context.Context, scope Scope, appID string, version uint64, autoApprove bool) (*Grant, error) {
	return s.authorize(ctx, scope, appID, &version, GrantOptions{AutoApprove: autoApprove})
}

type GrantOptions struct {
	AutoApprove bool
	Mode        ExecutionMode
	YieldToUser *bool
}

func (s *Service) AuthorizeWithOptions(ctx context.Context, scope Scope, appID string, version uint64, opts GrantOptions) (*Grant, error) {
	return s.authorize(ctx, scope, appID, &version, opts)
}
func (s *Service) ResolveApp(ctx context.Context, query string) (*App, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, errors.New("app_id_required")
	}
	apps, err := s.Apps(ctx)
	if err != nil {
		return nil, err
	}
	for i := range apps {
		if apps[i].ID == q {
			if apps[i].Blocked {
				return nil, errors.New("target_app_not_allowed")
			}
			return &apps[i], nil
		}
	}
	for i := range apps {
		if strings.EqualFold(apps[i].Name, q) || (apps[i].BundleID != "" && strings.EqualFold(apps[i].BundleID, q)) {
			if apps[i].Blocked {
				return nil, errors.New("target_app_not_allowed")
			}
			return &apps[i], nil
		}
	}
	lower := strings.ToLower(q)
	for i := range apps {
		if apps[i].Blocked {
			continue
		}
		if strings.Contains(strings.ToLower(apps[i].Name), lower) ||
			strings.Contains(strings.ToLower(apps[i].BundleID), lower) ||
			strings.Contains(strings.ToLower(filepath.Base(apps[i].Path)), lower) {
			return &apps[i], nil
		}
	}
	return nil, errors.New("target_app_not_allowed")
}
func (s *Service) authorize(ctx context.Context, scope Scope, appID string, version *uint64, opts GrantOptions) (*Grant, error) {
	target, err := s.ResolveApp(ctx, appID)
	if err != nil {
		return nil, err
	}
	permission, err := s.Permissions(ctx, "")
	if err != nil {
		return nil, err
	}
	if !permission.Supported {
		return nil, errors.New("system_permissions_required")
	}
	if !permission.Accessibility {
		_, _ = s.Permissions(ctx, "accessibility")
	} else if !permission.ScreenRecording {
		_, _ = s.Permissions(ctx, "screen")
	}
	s.mu.Lock()
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if version != nil && s.generation != *version {
		s.mu.Unlock()
		return nil, errors.New("app_permission_not_granted")
	}
	if s.grants[scope] == nil && len(s.grants) >= 32 {
		s.mu.Unlock()
		return nil, errors.New("computer_grant_limit_reached")
	}
	for owner, existing := range s.grants {
		if owner != scope && existing.App.ID == target.ID {
			s.mu.Unlock()
			return nil, errors.New("app_owned_by_another_session")
		}
	}
	mode, err := s.initialModeLocked(scope, opts.Mode)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	replaced := false
	var prevCleanup func()
	if previous := s.grants[scope]; previous != nil {
		replaced = previous.App.ID != target.ID
		prevCleanup = previous.cleanup
		previous.cleanup = nil
		signalGrantStateLocked(previous, false)
		if previous.cancel != nil {
			previous.cancel()
		}
	}
	s.generation++
	grant := &sessionGrant{
		Grant: Grant{
			ControlID:     opaqueID(),
			App:           *target,
			Scope:         scope,
			Active:        true,
			AutoApprove:   opts.AutoApprove,
			ExecutionMode: mode,
			YieldToUser:   opts.YieldToUser == nil || *opts.YieldToUser,
		},
		generation:   s.generation,
		observations: make(map[string]observation),
		stateCh:      make(chan struct{}),
	}
	s.grants[scope] = grant
	copy := grant.Grant
	s.mu.Unlock()

	if prevCleanup != nil {
		prevCleanup()
	}
	if replaced {
		s.releaseCaptureCache("")
	}
	s.syncKillSwitch()
	copy.KillSwitchArmed = s.KillSwitchArmed()
	s.notifyStateChanged()
	return &copy, nil
}
func (s *Service) Pause(scope Scope, paused bool) {
	s.PauseForGrant(scope, GrantTarget{}, paused)
}

// GrantTarget narrows a scope to the app and revision shown by the desktop.
// Legacy scope-only callers omit both fields.
type GrantTarget struct {
	AppID     string `json:"appID,omitempty"`
	ControlID string `json:"controlID,omitempty"`
}

func (t GrantTarget) matches(grant *sessionGrant) bool {
	return grant != nil && (t.AppID == "" || grant.App.ID == t.AppID) &&
		(t.ControlID == "" || grant.ControlID == t.ControlID)
}

func (s *Service) PauseForGrant(scope Scope, target GrantTarget, paused bool) bool {
	s.mu.Lock()
	if target != (GrantTarget{}) && !target.matches(s.grants[scope]) {
		s.mu.Unlock()
		return false
	}
	s.generation++
	if grant := s.grants[scope]; grant != nil {
		grant.generation = s.generation
		grant.ControlID = opaqueID()
		grant.Paused = paused
		if paused {
			grant.AutoApprove = false
		}
		clear(grant.observations)
		signalGrantStateLocked(grant, true)
		if grant.cancel != nil {
			grant.cancel()
		}
	}
	s.mu.Unlock()
	if paused {
		s.releaseCaptureCache("")
	}
	s.syncKillSwitch()
	s.notifyStateChanged()
	return true
}
func (s *Service) SetAutoApprove(scope Scope, enabled bool) {
	s.SetAutoApproveForApp(scope, "", enabled)
}
func (s *Service) SetAutoApproveForApp(scope Scope, appID string, enabled bool) bool {
	return s.SetAutoApproveForGrant(scope, GrantTarget{AppID: appID}, enabled)
}

func (s *Service) SetAutoApproveForGrant(scope Scope, target GrantTarget, enabled bool) bool {
	s.mu.Lock()
	grant := s.grants[scope]
	if !target.matches(grant) || grant.Paused {
		s.mu.Unlock()
		return false
	}
	grant.AutoApprove = enabled
	if !enabled && grant.autoInput && grant.cancel != nil {
		grant.cancel()
	}
	s.mu.Unlock()
	s.notifyStateChanged()
	return true
}
func (s *Service) Revoke(scope Scope) {
	s.RevokeGrant(scope, GrantTarget{})
}

func (s *Service) RevokeGrant(scope Scope, target GrantTarget) bool {
	s.mu.Lock()
	if target != (GrantTarget{}) && !target.matches(s.grants[scope]) {
		s.mu.Unlock()
		return false
	}
	s.generation++
	var cleanup func()
	if grant := s.grants[scope]; grant != nil {
		cleanup = grant.cleanup
		grant.cleanup = nil
		signalGrantStateLocked(grant, false)
		if grant.cancel != nil {
			grant.cancel()
		}
	}
	delete(s.grants, scope)
	s.mu.Unlock()
	if cleanup != nil {
		cleanup()
	}
	s.releaseCaptureCache("")
	s.syncKillSwitch()
	s.notifyStateChanged()
	return true
}
func (s *Service) ForgetSession(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if s == nil || sessionID == "" {
		return
	}
	s.mu.Lock()
	s.generation++
	removed := false
	var cleanups []func()
	for scope, grant := range s.grants {
		if scope.SessionID != sessionID {
			continue
		}
		removed = true
		if grant != nil {
			if grant.cleanup != nil {
				cleanups = append(cleanups, grant.cleanup)
				grant.cleanup = nil
			}
			signalGrantStateLocked(grant, false)
			if grant.cancel != nil {
				grant.cancel()
			}
		}
		delete(s.grants, scope)
	}
	s.mu.Unlock()
	for _, fn := range cleanups {
		fn()
	}
	if removed {
		s.releaseCaptureCache("")
		s.syncKillSwitch()
		s.notifyStateChanged()
	}
}
func (s *Service) Stop() {
	s.mu.Lock()
	s.generation++
	var cleanups []func()
	for scope, grant := range s.grants {
		if grant != nil && grant.cleanup != nil {
			cleanups = append(cleanups, grant.cleanup)
			grant.cleanup = nil
		}
		signalGrantStateLocked(grant, false)
		if grant.cancel != nil {
			grant.cancel()
		}
		delete(s.grants, scope)
	}
	s.mu.Unlock()
	for _, fn := range cleanups {
		fn()
	}
	s.releaseCaptureCache("")
	s.syncKillSwitch()
	s.notifyStateChanged()
}
func (s *Service) alive(ctx context.Context, app App) error {
	return s.aliveWithBackend(ctx, s.backend, app)
}

func (s *Service) aliveWithBackend(ctx context.Context, be Backend, app App) error {
	if be == nil {
		be = s.backend
	}
	if checker, ok := be.(interface {
		Alive(context.Context, App) error
	}); ok {
		return checker.Alive(ctx, app)
	}
	// The Windows app picker lists visible windows only. Check the process
	// directly so a gap between windows does not look like a process restart.
	if backend, ok := be.(interface {
		appForPID(context.Context, int) (App, error)
	}); ok {
		current, err := backend.appForPID(ctx, app.PID)
		if err == nil && sameApplication(current, app) {
			return nil
		}
		return errors.New("target_app_changed")
	}
	apps, err := be.Apps(ctx)
	if err != nil {
		return err
	}
	for _, current := range apps {
		if sameApplication(current, app) {
			return nil
		}
	}
	return errors.New("target_app_changed")
}

func sameApplication(current, granted App) bool {
	return current.ID == granted.ID && current.PID == granted.PID && current.Started == granted.Started && current.Path == granted.Path && !BlockedApp(current)
}
func (s *Service) Observe(ctx context.Context, scope Scope, window string, image bool) (Snapshot, error) {
	return s.observeWithOptions(ctx, scope, window, ObserveOptions{Image: image}, nil, nil)
}

func (s *Service) observe(ctx context.Context, scope Scope, window string, image bool, expected *grantEpoch, record func(Snapshot) bool) (Snapshot, error) {
	return s.observeWithOptions(ctx, scope, window, ObserveOptions{Image: image}, expected, record)
}

// observeLocked holds the desktop operation slot, not the grant mutex.
func (s *Service) observeLocked(ctx context.Context, scope Scope, window string, image bool, expected *grantEpoch, record func(Snapshot) bool, freshAfter time.Time) (Snapshot, error) {
	return s.observeLockedWithOptions(ctx, scope, window, ObserveOptions{Image: image}, expected, record, freshAfter)
}

func snapshotWindow(snapshot Snapshot, wanted string) (Window, bool) {
	if snapshot.WindowID != "" && (wanted == "" || snapshot.WindowID == wanted) {
		for _, window := range snapshot.Windows {
			if window.ID == snapshot.WindowID {
				return window, true
			}
		}
	}
	return Window{}, false
}

func relativeBounds(bounds, window Rect) Rect {
	bounds.X -= window.X
	bounds.Y -= window.Y
	return bounds
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func selectAllChord() string {
	if runtime.GOOS == "darwin" {
		return "Meta+a"
	}
	return "Control+a"
}

func ValidateAction(a Action) error {
	if len(a.ObservationID) != 32 || a.WindowID == "" || len(a.WindowID) > 64 {
		return errors.New("fresh_observation_and_window_required")
	}
	for _, n := range []float64{a.X, a.Y, a.EndX, a.EndY} {
		if math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 16384 {
			return errors.New("invalid_coordinates")
		}
	}
	if len(a.Text) > 8192 || len(a.Key) > 128 || len(a.Target) > 256 || a.ClickCount < 0 || a.ClickCount > 3 || a.ElementID < 0 || a.ElementID > 300 {
		return errors.New("input_exceeds_budget")
	}
	if a.Clear && a.Action != "type" {
		return errors.New("clear_only_supported_on_type")
	}
	if a.ElementID > 0 && a.Action != "move" && a.Action != "click" && a.Action != "scroll" && a.Action != "type" {
		return errors.New("element_target_not_supported_for_action")
	}
	if strings.TrimSpace(a.Target) != "" {
		if a.Action != "move" && a.Action != "click" && a.Action != "scroll" && a.Action != "type" {
			return errors.New("target_not_supported_for_action")
		}
		if a.ElementID > 0 {
			return errors.New("target_cannot_combine_with_element_id")
		}
		if a.PointProvided {
			return errors.New("target_cannot_combine_with_coordinates")
		}
	}
	if _, err := NormalizeCoordinateSpace(a.CoordinateSpace); err != nil {
		return err
	}
	if len(a.Modifiers) > 0 {
		if a.Action != "click" {
			return errors.New("modifiers_only_supported_on_click")
		}
		if _, err := ParseModifiers(a.Modifiers); err != nil {
			return err
		}
	}
	switch a.Action {
	case "click":
		if a.Button != "" && a.Button != "left" && a.Button != "right" && a.Button != "middle" {
			return errors.New("invalid_button")
		}
	case "drag":
		if a.Button != "" && a.Button != "left" {
			return errors.New("invalid_drag_button")
		}
	case "scroll":
		if a.DeltaX < -2000 || a.DeltaX > 2000 || a.DeltaY < -2000 || a.DeltaY > 2000 {
			return errors.New("invalid_scroll")
		}
	case "type":
		if a.Text == "" {
			return errors.New("text_required")
		}
		if a.Key != "" {
			if _, err := ParseKey(a.Key); err != nil {
				return err
			}
		}
	case "key":
		if _, err := ParseKey(a.Key); err != nil {
			return err
		}
	case "focus", "move":
	default:
		return errors.New("unsupported_computer_action")
	}
	return nil
}
