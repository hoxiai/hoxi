package overlay

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

type driverCallbacks struct {
	onBoundsChanged       func(key string, bounds Rect)
	onClickThroughChanged func(key string, clickThrough bool)
	onClosed              func(key string)
	onMessage             func(key string, rawJSON string)
}

type driverOpenParams struct {
	Key                string
	Title              string
	HTML               string
	Bounds             Rect
	MinWidth           int
	MinHeight          int
	MaxWidth           int
	MaxHeight          int
	AlwaysOnTop        bool
	ClickThrough       bool
	HideUnlockBadge    bool
	ExcludeFromCapture bool
	Focusable          bool
	Resizable          bool
	Opacity            float64
	Visible            bool
}

type platformDriver interface {
	Capabilities() Capabilities
	PrimaryWorkArea() Rect
	OpenOrUpdate(params driverOpenParams) error
	Update(params driverOpenParams, reloadHTML bool) error
	Close(key string) error
	StartDrag(key string) error
	DispatchJSON(key string, rawJSON string) error
	SetCallbacks(cb driverCallbacks)
}

type managedOverlay struct {
	spec  OpenSpec
	state State
}

// Manager coordinates native OS floating overlay windows, bounds persistence,
// and bidirectional event/message delivery.
type Manager struct {
	opMu                 sync.Mutex // serializes Open/Update/Close driver calls so OS windows never race or orphan
	mu                   sync.RWMutex
	driver               platformDriver
	store                *boundsStore
	overlays             map[string]*managedOverlay
	subs                 map[chan Event]struct{}
	messageHandler       MessageHandler
	keyedMessageHandlers map[string]MessageHandler
}

// NewManager creates a Manager backed by the active OS native floating overlay driver.
func NewManager(stateFilePath string) *Manager {
	return newManagerWithDriver(newPlatformDriver(), stateFilePath)
}

func newManagerWithDriver(driver platformDriver, stateFilePath string) *Manager {
	m := &Manager{
		driver:               driver,
		store:                newBoundsStore(stateFilePath),
		overlays:             make(map[string]*managedOverlay),
		subs:                 make(map[chan Event]struct{}),
		keyedMessageHandlers: make(map[string]MessageHandler),
	}
	if driver != nil {
		driver.SetCallbacks(driverCallbacks{
			onBoundsChanged:       m.handleDriverBoundsChanged,
			onClickThroughChanged: m.handleDriverClickThroughChanged,
			onClosed:              m.handleDriverClosed,
			onMessage:             m.handleDriverMessage,
		})
	}
	return m
}

// Capabilities reports the host's native floating overlay support.
func (m *Manager) Capabilities() Capabilities {
	if m == nil || m.driver == nil {
		return Capabilities{}
	}
	return m.driver.Capabilities()
}

// PrimaryWorkArea returns the primary display's usable bounds in top-left logical coordinates.
func (m *Manager) PrimaryWorkArea() Rect {
	if m == nil || m.driver == nil {
		return Rect{X: 0, Y: 0, Width: 1440, Height: 900}
	}
	return m.driver.PrimaryWorkArea()
}

// SetMessageHandler registers the fallback callback invoked when an overlay
// WebView sends a message that does not have a dedicated keyed handler.
func (m *Manager) SetMessageHandler(fn MessageHandler) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.messageHandler = fn
	m.mu.Unlock()
}

// RegisterMessageHandler attaches a dedicated message handler for a single
// overlay key without disturbing the fallback MessageHandler or other keys.
// The returned function unregisters the handler.
func (m *Manager) RegisterMessageHandler(key string, fn MessageHandler) func() {
	if m == nil || key == "" || fn == nil {
		return func() {}
	}
	m.mu.Lock()
	if m.keyedMessageHandlers == nil {
		m.keyedMessageHandlers = make(map[string]MessageHandler)
	}
	m.keyedMessageHandlers[key] = fn
	m.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			delete(m.keyedMessageHandlers, key)
			m.mu.Unlock()
		})
	}
}

// Open creates or updates a floating overlay window with the supplied specification.
func (m *Manager) Open(spec OpenSpec) (State, error) {
	if m == nil || m.driver == nil || !m.driver.Capabilities().Supported {
		return State{}, ErrUnsupportedPlatform
	}
	if err := ValidateKey(spec.Key); err != nil {
		return State{}, err
	}
	if len(spec.HTML) == 0 || len(spec.HTML) > MaxOverlayHTMLBytes {
		return State{}, fmt.Errorf("%w: html payload empty or exceeds %d bytes", ErrInvalidOverlaySpec, MaxOverlayHTMLBytes)
	}
	if !ValidPlacement(spec.Placement) {
		return State{}, fmt.Errorf("%w: unsupported placement %q", ErrInvalidOverlaySpec, spec.Placement)
	}
	normalizeConstraints(&spec)

	m.opMu.Lock()
	defer m.opMu.Unlock()

	workArea := m.driver.PrimaryWorkArea()
	var saved *Rect
	if spec.RememberBounds {
		saved = m.store.Get(spec.Key)
	}
	bounds := ResolveInitialBounds(workArea, spec, saved)

	m.mu.Lock()
	prevEntry, exists := m.overlays[spec.Key]
	if !exists && len(m.overlays) >= MaxActiveOverlays {
		m.mu.Unlock()
		return State{}, ErrOverlayLimitReached
	}
	caps := m.driver.Capabilities()
	st := State{
		Key:                spec.Key,
		Title:              spec.Title,
		Open:               true,
		Visible:            true,
		Bounds:             bounds,
		AlwaysOnTop:        spec.AlwaysOnTop,
		ClickThrough:       spec.ClickThrough,
		ExcludeFromCapture: spec.ExcludeFromCapture,
		Focusable:          spec.Focusable,
		Resizable:          spec.Resizable,
		Opacity:            spec.Opacity,
		Capabilities:       caps,
	}
	m.overlays[spec.Key] = &managedOverlay{spec: spec, state: st}
	m.mu.Unlock()

	params := toDriverOpenParams(spec, st)
	if err := m.driver.OpenOrUpdate(params); err != nil {
		m.mu.Lock()
		if exists {
			m.overlays[spec.Key] = prevEntry
		} else {
			delete(m.overlays, spec.Key)
		}
		m.mu.Unlock()
		return State{}, err
	}
	if spec.RememberBounds {
		m.store.Save(spec.Key, bounds)
	}
	m.emit(Event{
		Type:      EventOpened,
		Key:       spec.Key,
		State:     cloneState(st),
		Timestamp: time.Now().UnixMilli(),
	})
	return st, nil
}

// Update mutates live properties of an open overlay window.
func (m *Manager) Update(key string, patch UpdatePatch) (State, error) {
	if m == nil || m.driver == nil || !m.driver.Capabilities().Supported {
		return State{}, ErrUnsupportedPlatform
	}
	if err := ValidateKey(key); err != nil {
		return State{}, err
	}

	m.opMu.Lock()
	defer m.opMu.Unlock()

	var resetWorkArea Rect
	if patch.ResetBounds {
		resetWorkArea = m.driver.PrimaryWorkArea()
	}

	m.mu.Lock()
	entry, ok := m.overlays[key]
	if !ok {
		m.mu.Unlock()
		return State{}, ErrOverlayNotFound
	}
	prevSpec := entry.spec
	prevState := entry.state
	spec := entry.spec
	st := entry.state
	reloadHTML := false
	boundsChanged := false

	if patch.Title != nil {
		st.Title = SanitizeTitle(*patch.Title)
		spec.Title = st.Title
	}
	if patch.HTML != nil {
		if len(*patch.HTML) == 0 || len(*patch.HTML) > MaxOverlayHTMLBytes {
			m.mu.Unlock()
			return State{}, fmt.Errorf("%w: html payload empty or exceeds %d bytes", ErrInvalidOverlaySpec, MaxOverlayHTMLBytes)
		}
		spec.HTML = *patch.HTML
		reloadHTML = true
	}
	if patch.AlwaysOnTop != nil {
		st.AlwaysOnTop = *patch.AlwaysOnTop
		spec.AlwaysOnTop = st.AlwaysOnTop
	}
	if patch.ClickThrough != nil {
		st.ClickThrough = *patch.ClickThrough
		spec.ClickThrough = st.ClickThrough
	}
	if patch.ExcludeFromCapture != nil {
		st.ExcludeFromCapture = *patch.ExcludeFromCapture
		spec.ExcludeFromCapture = st.ExcludeFromCapture
	}
	if patch.Focusable != nil {
		st.Focusable = *patch.Focusable
		spec.Focusable = st.Focusable
	}
	if patch.Resizable != nil {
		st.Resizable = *patch.Resizable
		spec.Resizable = st.Resizable
	}
	if patch.Opacity != nil {
		st.Opacity = ClampOpacity(*patch.Opacity)
		spec.Opacity = st.Opacity
	}
	if patch.Visible != nil {
		st.Visible = *patch.Visible
	}
	if patch.ResetBounds {
		resetSpec := spec
		resetSpec.X = nil
		resetSpec.Y = nil
		resetSpec.RememberBounds = false
		st.Bounds = ResolveInitialBounds(resetWorkArea, resetSpec, nil)
		boundsChanged = true
	} else {
		if patch.Width != nil {
			st.Bounds.Width = clampInt(*patch.Width, spec.MinWidth, spec.MaxWidth)
			boundsChanged = true
		}
		if patch.Height != nil {
			st.Bounds.Height = clampInt(*patch.Height, spec.MinHeight, spec.MaxHeight)
			boundsChanged = true
		}
		if patch.X != nil {
			st.Bounds.X = *patch.X
			boundsChanged = true
		}
		if patch.Y != nil {
			st.Bounds.Y = *patch.Y
			boundsChanged = true
		}
	}

	entry.spec = spec
	entry.state = st
	m.mu.Unlock()

	if err := m.driver.Update(toDriverOpenParams(spec, st), reloadHTML); err != nil {
		m.mu.Lock()
		if cur, still := m.overlays[key]; still {
			cur.spec = prevSpec
			cur.state = prevState
		}
		m.mu.Unlock()
		return State{}, err
	}
	if patch.ResetBounds {
		m.store.Delete(key)
	}
	if boundsChanged && spec.RememberBounds {
		m.store.Save(key, st.Bounds)
	}
	m.emit(Event{
		Type:      EventUpdated,
		Key:       key,
		State:     cloneState(st),
		Timestamp: time.Now().UnixMilli(),
	})
	return st, nil
}

// Close closes and removes an open overlay by key.
func (m *Manager) Close(key string) error {
	if m == nil || m.driver == nil {
		return nil
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()

	m.mu.Lock()
	entry, ok := m.overlays[key]
	if !ok {
		m.mu.Unlock()
		return nil
	}
	delete(m.overlays, key)
	closedState := entry.state
	closedState.Open = false
	closedState.Visible = false
	m.mu.Unlock()

	err := m.driver.Close(key)
	m.emit(Event{
		Type:      EventClosed,
		Key:       key,
		State:     cloneState(closedState),
		Timestamp: time.Now().UnixMilli(),
	})
	return err
}

// CloseByPrefix closes every open overlay whose key starts with prefix.
func (m *Manager) CloseByPrefix(prefix string) {
	if m == nil || prefix == "" {
		return
	}
	m.mu.RLock()
	var keys []string
	for k := range m.overlays {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	m.mu.RUnlock()
	for _, k := range keys {
		_ = m.Close(k)
	}
}

// CloseAll tears down all active floating overlay windows (e.g. on app shutdown).
func (m *Manager) CloseAll() {
	if m == nil {
		return
	}
	m.mu.RLock()
	keys := make([]string, 0, len(m.overlays))
	for k := range m.overlays {
		keys = append(keys, k)
	}
	m.mu.RUnlock()
	for _, k := range keys {
		_ = m.Close(k)
	}
}

// Get returns the current state snapshot of overlay key.
func (m *Manager) Get(key string) (State, bool) {
	if m == nil {
		return State{}, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	entry, ok := m.overlays[key]
	if !ok {
		return State{}, false
	}
	return entry.state, true
}

// List returns active overlay states matching prefix (or all when prefix is empty).
func (m *Manager) List(prefix string) []State {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	out := make([]State, 0, len(m.overlays))
	for k, entry := range m.overlays {
		if prefix == "" || strings.HasPrefix(k, prefix) {
			out = append(out, entry.state)
		}
	}
	m.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// StartDrag begins an interactive native OS window drag on an open overlay.
func (m *Manager) StartDrag(key string) error {
	if m == nil || m.driver == nil || !m.driver.Capabilities().Supported {
		return ErrUnsupportedPlatform
	}
	m.mu.RLock()
	entry, ok := m.overlays[key]
	locked := ok && entry.state.ClickThrough
	m.mu.RUnlock()
	if !ok {
		return ErrOverlayNotFound
	}
	if locked {
		return nil
	}
	return m.driver.StartDrag(key)
}

// Dispatch delivers a JSON-encoded payload to the overlay WebView's host receive callback.
func (m *Manager) Dispatch(key string, payload any) error {
	if m == nil || m.driver == nil || !m.driver.Capabilities().Supported {
		return ErrUnsupportedPlatform
	}
	m.mu.RLock()
	_, ok := m.overlays[key]
	m.mu.RUnlock()
	if !ok {
		return ErrOverlayNotFound
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if len(raw) > MaxOverlayMessageBytes {
		return fmt.Errorf("%w: dispatch payload exceeds %d bytes", ErrInvalidOverlaySpec, MaxOverlayMessageBytes)
	}
	return m.driver.DispatchJSON(key, string(raw))
}

// EmitMessage broadcasts an overlay-to-host structured JSON message event to subscribers.
func (m *Manager) EmitMessage(key string, payload json.RawMessage) {
	if m == nil || len(payload) == 0 || len(payload) > MaxOverlayMessageBytes {
		return
	}
	st, ok := m.Get(key)
	var statePtr *State
	if ok {
		statePtr = cloneState(st)
	}
	m.emit(Event{
		Type:      EventMessage,
		Key:       key,
		State:     statePtr,
		Payload:   append(json.RawMessage(nil), payload...),
		Timestamp: time.Now().UnixMilli(),
	})
}

// Subscribe returns a buffered channel receiving overlay lifecycle and message events.
func (m *Manager) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 32)
	m.mu.Lock()
	m.subs[ch] = struct{}{}
	m.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			m.mu.Lock()
			if _, ok := m.subs[ch]; ok {
				delete(m.subs, ch)
				close(ch)
			}
			m.mu.Unlock()
		})
	}
}

func (m *Manager) emit(ev Event) {
	m.mu.RLock()
	subs := make([]chan Event, 0, len(m.subs))
	for ch := range m.subs {
		subs = append(subs, ch)
	}
	m.mu.RUnlock()
	for _, ch := range subs {
		m.trySend(ch, ev)
	}
}

func (m *Manager) trySend(ch chan Event, ev Event) {
	m.mu.RLock()
	_, active := m.subs[ch]
	if !active {
		m.mu.RUnlock()
		return
	}
	select {
	case ch <- ev:
	default:
		select {
		case <-ch:
		default:
		}
		select {
		case ch <- ev:
		default:
		}
	}
	m.mu.RUnlock()
}

func (m *Manager) handleDriverBoundsChanged(key string, bounds Rect) {
	if bounds.Width <= 0 || bounds.Height <= 0 {
		return
	}
	m.mu.Lock()
	entry, ok := m.overlays[key]
	if !ok {
		m.mu.Unlock()
		return
	}
	if entry.state.Bounds == bounds {
		m.mu.Unlock()
		return
	}
	entry.state.Bounds = bounds
	remember := entry.spec.RememberBounds
	st := entry.state
	m.mu.Unlock()

	if remember {
		m.store.Save(key, bounds)
	}
	m.emit(Event{
		Type:      EventBounds,
		Key:       key,
		State:     cloneState(st),
		Timestamp: time.Now().UnixMilli(),
	})
}

func (m *Manager) handleDriverClickThroughChanged(key string, clickThrough bool) {
	m.mu.Lock()
	entry, ok := m.overlays[key]
	if !ok {
		m.mu.Unlock()
		return
	}
	if entry.state.ClickThrough == clickThrough {
		m.mu.Unlock()
		return
	}
	entry.state.ClickThrough = clickThrough
	entry.spec.ClickThrough = clickThrough
	st := entry.state
	m.mu.Unlock()

	m.emit(Event{
		Type:      EventUpdated,
		Key:       key,
		State:     cloneState(st),
		Timestamp: time.Now().UnixMilli(),
	})
}

func (m *Manager) handleDriverClosed(key string) {
	m.mu.Lock()
	entry, ok := m.overlays[key]
	if !ok {
		m.mu.Unlock()
		return
	}
	delete(m.overlays, key)
	st := entry.state
	st.Open = false
	st.Visible = false
	m.mu.Unlock()

	m.emit(Event{
		Type:      EventClosed,
		Key:       key,
		State:     cloneState(st),
		Timestamp: time.Now().UnixMilli(),
	})
}

func (m *Manager) handleDriverMessage(key string, rawJSON string) {
	if len(rawJSON) == 0 || len(rawJSON) > MaxOverlayMessageBytes {
		return
	}
	m.mu.RLock()
	keyed := m.keyedMessageHandlers[key]
	fallback := m.messageHandler
	m.mu.RUnlock()
	if keyed != nil {
		keyed(key, rawJSON)
		return
	}
	if fallback != nil {
		fallback(key, rawJSON)
	}
}

func toDriverOpenParams(spec OpenSpec, st State) driverOpenParams {
	return driverOpenParams{
		Key:                st.Key,
		Title:              st.Title,
		HTML:               spec.HTML,
		Bounds:             st.Bounds,
		MinWidth:           spec.MinWidth,
		MinHeight:          spec.MinHeight,
		MaxWidth:           spec.MaxWidth,
		MaxHeight:          spec.MaxHeight,
		AlwaysOnTop:        st.AlwaysOnTop,
		ClickThrough:       st.ClickThrough,
		HideUnlockBadge:    spec.HideUnlockBadge,
		ExcludeFromCapture: st.ExcludeFromCapture,
		Focusable:          st.Focusable,
		Resizable:          st.Resizable,
		Opacity:            st.Opacity,
		Visible:            st.Visible,
	}
}

func cloneState(s State) *State {
	cp := s
	return &cp
}
