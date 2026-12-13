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
	Supported         bool   `json:"supported"`
	Platform          string `json:"platform"`
	Accessibility     bool   `json:"accessibility"`
	ScreenRecording   bool   `json:"screenRecording"`
	ForegroundOnly    bool   `json:"foregroundOnly"`
	SemanticSupported bool   `json:"semanticSupported,omitempty"`
	BackgroundInput   bool   `json:"backgroundInput,omitempty"`
	BackgroundOnly    bool   `json:"backgroundOnly"`
	AppName           string `json:"appName,omitempty"`
	BundleID          string `json:"bundleID,omitempty"`
	AppPath           string `json:"appPath,omitempty"`
}
type App struct {
	ID       string `json:"id"`
	PID      int    `json:"pid"`
	Name     string `json:"name"`
	BundleID string `json:"bundleID"`
	Path     string `json:"path"`
	Started  string `json:"started"`
	Blocked  bool   `json:"blocked"`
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
	Secure       bool   `json:"secure,omitempty"`
	Focused      bool   `json:"focused,omitempty"`
	Disabled     bool   `json:"disabled,omitempty"`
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
}
type Action struct {
	Action        string  `json:"action"`
	ObservationID string  `json:"observationID"`
	WindowID      string  `json:"windowID"`
	ElementID     int     `json:"elementID,omitempty"`
	X             float64 `json:"x,omitempty"`
	Y             float64 `json:"y,omitempty"`
	PointProvided bool    `json:"pointProvided,omitempty"`
	EndX          float64 `json:"endX,omitempty"`
	EndY          float64 `json:"endY,omitempty"`
	DeltaX        int     `json:"deltaX,omitempty"`
	DeltaY        int     `json:"deltaY,omitempty"`
	Button        string  `json:"button,omitempty"`
	ClickCount    int     `json:"clickCount,omitempty"`
	Text          string  `json:"text,omitempty"`
	Key           string  `json:"key,omitempty"`
	Clear         bool    `json:"clear,omitempty"`
}
type Grant struct {
	App              App           `json:"app"`
	Scope            Scope         `json:"scope"`
	Paused           bool          `json:"paused"`
	Active           bool          `json:"active"`
	AutoApprove      bool          `json:"autoApprove,omitempty"`
	ExecutionMode    ExecutionMode `json:"executionMode,omitempty"`
	YieldToUser      bool          `json:"yieldToUser,omitempty"`
	LastAction       string        `json:"lastAction,omitempty"`
	LastActionAt     int64         `json:"lastActionAt,omitempty"`
	LastDispatchTier string        `json:"lastDispatchTier,omitempty"`
	BlockedAction    string        `json:"blockedAction,omitempty"`
	InFlight         bool          `json:"inFlight,omitempty"`
	InFlightAction   string        `json:"inFlightAction,omitempty"`
	YieldingToUser   bool          `json:"yieldingToUser,omitempty"`
}
type Backend interface {
	Permissions(context.Context, string) (Permissions, error)
	Apps(context.Context) ([]App, error)
	Inspect(context.Context, App, string, bool) (Snapshot, error)
	Input(context.Context, App, Window, Action) error
}
type observation struct {
	at       time.Time
	window   Window
	elements []Element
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
}
type Service struct {
	mu                        sync.Mutex
	settingsMu                sync.Mutex
	foregroundMu              sync.Mutex // native foreground call barrier, never acquired under mu
	backgroundOnly            bool
	operation                 chan struct{}
	backend                   Backend
	grants                    map[Scope]*sessionGrant
	generation                uint64
	now                       func() time.Time
	postInputDelay            time.Duration
	stepDelay                 time.Duration
	lastSyntheticForegroundAt time.Time
	userIdleThreshold         time.Duration
	userYieldTimeout          time.Duration
	userIdlePollInterval      time.Duration
}

func New() *Service {
	s := newService(nativeBackend{})
	s.backgroundOnly = loadBackgroundOnly()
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
	s.mu.Unlock()
	return permissions, err
}
func (s *Service) Apps(ctx context.Context) ([]App, error) {
	apps, err := s.backend.Apps(ctx)
	if len(apps) > 256 {
		apps = apps[:256]
	}
	for i := range apps {
		apps[i].Blocked = BlockedApp(apps[i])
	}
	return apps, err
}
func (s *Service) Current(scope Scope) *Grant {
	s.mu.Lock()
	defer s.mu.Unlock()
	if grant := s.grants[scope]; grant != nil {
		copy := grant.Grant
		return &copy
	}
	return nil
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
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if version != nil && s.generation != *version {
		return nil, errors.New("app_permission_not_granted")
	}
	if s.grants[scope] == nil && len(s.grants) >= 32 {
		return nil, errors.New("computer_grant_limit_reached")
	}
	for owner, existing := range s.grants {
		if owner != scope && existing.App.ID == target.ID {
			return nil, errors.New("app_owned_by_another_session")
		}
	}
	mode, err := s.initialModeLocked(scope, opts.Mode)
	if err != nil {
		return nil, err
	}
	if previous := s.grants[scope]; previous != nil {
		signalGrantStateLocked(previous, false)
		if previous.cancel != nil {
			previous.cancel()
		}
	}
	s.generation++
	grant := &sessionGrant{
		Grant: Grant{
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
	return &copy, nil
}
func (s *Service) Pause(scope Scope, paused bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.generation++
	if grant := s.grants[scope]; grant != nil {
		grant.generation = s.generation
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
}
func (s *Service) SetAutoApprove(scope Scope, enabled bool) {
	s.SetAutoApproveForApp(scope, "", enabled)
}
func (s *Service) SetAutoApproveForApp(scope Scope, appID string, enabled bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	grant := s.grants[scope]
	if grant == nil || grant.Paused || (appID != "" && grant.App.ID != appID) {
		return false
	}
	grant.AutoApprove = enabled
	if !enabled && grant.autoInput && grant.cancel != nil {
		grant.cancel()
	}
	return true
}
func (s *Service) Revoke(scope Scope) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.generation++
	if grant := s.grants[scope]; grant != nil {
		signalGrantStateLocked(grant, false)
		if grant.cancel != nil {
			grant.cancel()
		}
	}
	delete(s.grants, scope)
}
func (s *Service) ForgetSession(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if s == nil || sessionID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.generation++
	for scope, grant := range s.grants {
		if scope.SessionID != sessionID {
			continue
		}
		if grant != nil {
			signalGrantStateLocked(grant, false)
			if grant.cancel != nil {
				grant.cancel()
			}
		}
		delete(s.grants, scope)
	}
}
func (s *Service) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.generation++
	for scope, grant := range s.grants {
		signalGrantStateLocked(grant, false)
		if grant.cancel != nil {
			grant.cancel()
		}
		delete(s.grants, scope)
	}
}
func (s *Service) alive(ctx context.Context, app App) error {
	// The Windows app picker lists visible windows only. Check the process
	// directly so a gap between windows does not look like a process restart.
	if backend, ok := s.backend.(interface {
		appForPID(context.Context, int) (App, error)
	}); ok {
		current, err := backend.appForPID(ctx, app.PID)
		if err == nil && sameApplication(current, app) {
			return nil
		}
		return errors.New("target_app_changed")
	}
	apps, err := s.backend.Apps(ctx)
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
	return s.observe(ctx, scope, window, image, nil, nil)
}

func (s *Service) observe(ctx context.Context, scope Scope, window string, image bool, expected *grantEpoch, record func(Snapshot) bool) (Snapshot, error) {
	select {
	case s.operation <- struct{}{}:
		defer func() { <-s.operation }()
	case <-ctx.Done():
		return Snapshot{}, ctx.Err()
	}
	return s.observeLocked(ctx, scope, window, image, expected, record)
}

// observeLocked holds the desktop operation slot, not the grant mutex.
func (s *Service) observeLocked(ctx context.Context, scope Scope, window string, image bool, expected *grantEpoch, record func(Snapshot) bool) (Snapshot, error) {
	s.mu.Lock()
	grant := s.grants[scope]
	if expected != nil && !expected.matches(grant) {
		s.mu.Unlock()
		return Snapshot{}, errors.New("app_permission_changed")
	}
	if grant == nil || grant.Paused {
		s.mu.Unlock()
		return Snapshot{}, errors.New("app_permission_required_or_paused")
	}
	target, epoch := grant.App, grantEpoch{grant, grant.generation}
	s.mu.Unlock()
	if err := s.alive(ctx, target); err != nil {
		return Snapshot{}, err
	}
	snapshot, err := s.backend.Inspect(ctx, target, window, image)
	if err != nil {
		return Snapshot{}, err
	}
	if len(snapshot.Windows) > 64 {
		snapshot.Windows = snapshot.Windows[:64]
	}
	if len(snapshot.Elements) > 300 {
		snapshot.Elements = snapshot.Elements[:300]
		snapshot.ElementsComplete = false
	}
	selectedWindow, ok := snapshotWindow(snapshot, window)
	if !ok {
		return Snapshot{}, errNoVisibleTargetWindow
	}
	for i := range snapshot.Elements {
		elem := &snapshot.Elements[i]
		elem.WindowID = selectedWindow.ID
		if elem.Secure {
			elem.Value = ""
			elem.Name = ""
		}
		if elem.Bounds.Width > 0 && elem.Bounds.Height > 0 {
			bounds := relativeBounds(elem.Bounds, selectedWindow.Bounds)
			elem.WindowBounds = &bounds
		}
	}
	if len(snapshot.Image) > 20<<20 {
		return Snapshot{}, errors.New("capture_exceeds_budget")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !epoch.matches(s.grants[scope]) {
		return Snapshot{}, errors.New("app_permission_changed")
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	snapshot.App = target
	if record != nil && !record(snapshot) {
		return snapshot, nil
	}
	token := opaqueID()
	for id, old := range grant.observations {
		if s.now().Sub(old.at) > 5*time.Minute {
			delete(grant.observations, id)
		}
	}
	if len(grant.observations) >= 32 {
		var oldest string
		var stamp time.Time
		for id, old := range grant.observations {
			if oldest == "" || old.at.Before(stamp) {
				oldest = id
				stamp = old.at
			}
		}
		delete(grant.observations, oldest)
	}
	grant.observations[token] = observation{at: s.now(), window: selectedWindow, elements: append([]Element(nil), snapshot.Elements...)}
	for i := range snapshot.Elements {
		snapshot.Elements[i].NativeID = ""
	}
	snapshot.ObservationID = token
	return snapshot, nil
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
	if len(a.Text) > 8192 || len(a.Key) > 128 || a.ClickCount < 0 || a.ClickCount > 3 || a.ElementID < 0 || a.ElementID > 300 {
		return errors.New("input_exceeds_budget")
	}
	if a.Clear && a.Action != "type" {
		return errors.New("clear_only_supported_on_type")
	}
	if a.ElementID > 0 && a.Action != "move" && a.Action != "click" && a.Action != "scroll" && a.Action != "type" {
		return errors.New("element_target_not_supported_for_action")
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
func (s *Service) Execute(ctx context.Context, scope Scope, a Action) error {
	return s.execute(ctx, scope, a, false, false, nil)
}

// InputReceipt separates OS dispatch from the next read. Neither proves that
// the application accepted the input or achieved the user's goal.
type InputReceipt struct {
	InputStatus       string    `json:"inputStatus"`
	DispatchTier      string    `json:"dispatchTier,omitempty"`
	FallbackReason    string    `json:"fallbackReason,omitempty"`
	ObservationStatus string    `json:"observationStatus"`
	ObservationError  string    `json:"observationError,omitempty"`
	Snapshot          *Snapshot `json:"-"`
}

func (s *Service) ExecuteAndObserve(ctx context.Context, scope Scope, a Action, image, requiresAutoApprove bool) (InputReceipt, error) {
	var receipt InputReceipt
	err := s.execute(ctx, scope, a, image, requiresAutoApprove, &receipt)
	return receipt, err
}

func (s *Service) execute(ctx context.Context, scope Scope, a Action, image, requiresAutoApprove bool, receipt *InputReceipt) error {
	if err := ValidateAction(a); err != nil {
		return err
	}
	select {
	case s.operation <- struct{}{}:
		defer func() { <-s.operation }()
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.Lock()
	grant := s.grants[scope]
	if grant == nil || grant.Paused {
		s.mu.Unlock()
		return errors.New("observation_expired_or_permission_changed")
	}
	if requiresAutoApprove && !grant.AutoApprove {
		s.mu.Unlock()
		return errors.New("continuous_input_disabled")
	}
	observation, ok := grant.observations[a.ObservationID]
	if !ok || s.now().Sub(observation.at) > 5*time.Minute {
		s.mu.Unlock()
		return errors.New("observation_expired_or_permission_changed")
	}
	window := observation.window
	if window.ID != a.WindowID {
		s.mu.Unlock()
		return errors.New("window_not_in_observation")
	}
	op, cancel := context.WithCancel(ctx)
	grant.cancel = cancel
	grant.autoInput = requiresAutoApprove
	grant.InFlight = true
	grant.InFlightAction = a.Action
	grant.YieldingToUser = false
	clear(grant.observations)
	target := grant.App
	mode := grant.ExecutionMode
	yieldToUser := grant.YieldToUser
	epoch := grantEpoch{grant, grant.generation}
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		grant.cancel = nil
		grant.autoInput = false
		grant.InFlight = false
		grant.InFlightAction = ""
		grant.YieldingToUser = false
		s.mu.Unlock()
	}()
	if err := s.alive(op, target); err != nil {
		return err
	}
	latest, err := s.backend.Inspect(op, target, a.WindowID, false)
	if err != nil {
		return err
	}
	actual, ok := snapshotWindow(latest, a.WindowID)
	if !ok || actual.Bounds.Width != window.Bounds.Width || actual.Bounds.Height != window.Bounds.Height {
		return errors.New("window_resized_or_closed")
	}
	var element Element
	if a.ElementID > 0 {
		element, err = revalidateElement(&a, observation, actual, latest.Elements)
		if err != nil {
			return err
		}
	}
	window = actual
	if !pointIn(a.X, a.Y, window.Bounds) || (a.Action == "drag" && !pointIn(a.EndX, a.EndY, window.Bounds)) {
		return errors.New("input_outside_window")
	}
	if err := op.Err(); err != nil {
		return err
	}
	markUncertain := func() {
		if receipt != nil {
			receipt.InputStatus = "uncertain"
			receipt.ObservationStatus = "not_attempted"
		}
	}
	tier, fallbackReason, err := s.dispatchAction(op, scope, epoch, target, window, a, element, mode, yieldToUser, markUncertain)
	if err != nil {
		if errors.Is(err, errBackgroundRequiresForeground) || errors.Is(err, errBackgroundActionUnsupported) {
			s.mu.Lock()
			if epoch.matches(s.grants[scope]) && grant.ExecutionMode == ExecutionModeBackground {
				grant.BlockedAction = a.Action
			}
			s.mu.Unlock()
		}
		return err
	}
	s.mu.Lock()
	if epoch.matches(s.grants[scope]) {
		grant.BlockedAction = ""
		grant.LastAction = a.Action
		grant.LastActionAt = s.now().UnixMilli()
		grant.LastDispatchTier = tier
	}
	s.mu.Unlock()
	if receipt != nil {
		receipt.InputStatus = "dispatched"
		receipt.DispatchTier = tier
		receipt.FallbackReason = fallbackReason
		receipt.ObservationStatus = "unavailable"
		if err := sleepContext(op, s.postInputDelay); err != nil {
			receipt.ObservationError = err.Error()
		} else if snapshot, err := s.observeLocked(op, scope, a.WindowID, image, &epoch, nil); err != nil {
			receipt.ObservationError = err.Error()
		} else {
			receipt.ObservationStatus = "observed"
			receipt.Snapshot = &snapshot
		}
	}
	return nil
}
