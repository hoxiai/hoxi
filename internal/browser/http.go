package browser

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Action struct {
	RequestID         string            `json:"requestID,omitempty"`
	Accept            *bool             `json:"accept,omitempty"`
	Action            string            `json:"action"`
	Async             bool              `json:"async,omitempty"`
	URL               string            `json:"url,omitempty"`
	Selector          string            `json:"selector,omitempty"`
	TargetSelector    string            `json:"targetSelector,omitempty"`
	Files             []string          `json:"files,omitempty"`
	Steps             []BatchStep       `json:"steps,omitempty"`
	Target            string            `json:"target,omitempty"`
	Refine            *bool             `json:"refine,omitempty"`
	Region            *ScreenshotRegion `json:"region,omitempty"`
	IncludeSnapshot   bool              `json:"includeSnapshot,omitempty"`
	IncludeBody       bool              `json:"includeBody,omitempty"`
	Text              string            `json:"text,omitempty"`
	Frame             string            `json:"frame,omitempty"`
	SaveTo            string            `json:"saveTo,omitempty"`
	MaxTextChars      int               `json:"maxTextChars,omitempty"`
	Scope             string            `json:"scope,omitempty"`
	MaxControls       int               `json:"maxControls,omitempty"`
	ResourceTypes     []string          `json:"resourceTypes,omitempty"`
	ExcludeURL        string            `json:"excludeUrl,omitempty"`
	MinBodyBytes      int               `json:"minBodyBytes,omitempty"`
	WaitForHiddenText string            `json:"waitForHiddenText,omitempty"`
	WaitForSelector   string            `json:"waitForSelector,omitempty"`
	Key               string            `json:"key,omitempty"`
	Clear             bool              `json:"clear,omitempty"`
	TimeoutMs         int               `json:"timeoutMs,omitempty"`
	State             string            `json:"state,omitempty"`
	WaitUntil         string            `json:"waitUntil,omitempty"`
	Annotate          bool              `json:"annotate,omitempty"`
	ViewportOnly      bool              `json:"viewportOnly,omitempty"`
	X                 float64           `json:"x,omitempty"`
	Y                 float64           `json:"y,omitempty"`
	EndX              float64           `json:"endX,omitempty"`
	EndY              float64           `json:"endY,omitempty"`
	DeltaX            float64           `json:"deltaX,omitempty"`
	DeltaY            float64           `json:"deltaY,omitempty"`
	TabID             string            `json:"tabID,omitempty"`
	Manual            *bool             `json:"manual,omitempty"`
	Window            *bool             `json:"window,omitempty"`
	Background        *bool             `json:"background,omitempty"`
	Width             *int              `json:"width,omitempty"`
	Height            *int              `json:"height,omitempty"`
	DeviceScaleFactor *float64          `json:"deviceScaleFactor,omitempty"`
	// FullPage makes resize capture the whole document: the emulated viewport
	// height follows the page content instead of the panel height.
	FullPage    *bool    `json:"fullPage,omitempty"`
	ScaleFactor *float64 `json:"scaleFactor,omitempty"`
	// UI-only pointer input: phase down/move/up/cancel, button
	// left/middle/right, clickCount 1..3, CDP modifier bits Alt=1 Ctrl=2 Meta=4 Shift=8.
	Phase      string `json:"phase,omitempty"`
	Button     string `json:"button,omitempty"`
	ClickCount int    `json:"clickCount,omitempty"`
	Modifiers  int    `json:"modifiers,omitempty"`
}

type Tab struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	URL   string `json:"url"`
}

type State struct {
	Navigation   *Navigation `json:"navigation,omitempty"`
	Mode         string      `json:"mode,omitempty"`
	URL          string      `json:"url"`
	Title        string      `json:"title"`
	Tabs         []Tab       `json:"tabs"`
	TabID        string      `json:"tabID"`
	Manual       bool        `json:"manual"`
	ManualReason string      `json:"manualReason,omitempty"`
	Pairing      bool        `json:"pairing,omitempty"`
	// Set on a scope that no longer exists because its Chrome went unused
	// for IdleMinutes, until a new scope is created for the same key.
	IdleClosed    bool   `json:"idleClosed,omitempty"`
	IdleMinutes   int    `json:"idleMinutes,omitempty"`
	StoreID       string `json:"storeId,omitempty"`
	StoreProxy    string `json:"storeProxy,omitempty"`
	StoreTimezone string `json:"storeTimezone,omitempty"`
	StoreLocale   string `json:"storeLocale,omitempty"`
}

func emptyState() State { return State{Tabs: []Tab{}} }

func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/hoxi/browser/workflows", s.serveWorkflows)
	mux.HandleFunc("/api/hoxi/browser/diagnostics", s.serveDiagnostics)
	mux.HandleFunc("/api/hoxi/browser/metrics", s.serveMetrics)
	for _, path := range []string{"upload", "download-save", "download-open", "download-reveal", "download-cancel"} {
		mux.HandleFunc("/api/hoxi/browser/"+path, s.serveTransfer)
	}
	mux.HandleFunc("/api/hoxi/browser/extension", s.ServeExtension)
	mux.HandleFunc("/api/hoxi/browser/stream", s.serveStream)
	for _, path := range []string{"state", "frame", "action"} {
		mux.HandleFunc("/api/hoxi/browser/"+path, s.serveHTTP)
	}
}

func localHost(host string) bool {
	return host == "localhost" || wailsHost(host) || host == "127.0.0.1" || host == "::1"
}

func wailsHost(host string) bool {
	return host == "wails" || host == "wails.localhost" || host == "app.wails.localhost"
}

func trustedAuthority(authority string) bool {
	u, err := url.Parse("http://" + authority)
	if err != nil || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || !localHost(u.Hostname()) {
		return false
	}
	if strings.Contains(authority, ":") && !strings.HasPrefix(authority, "[") {
		if _, _, err := net.SplitHostPort(authority); err != nil {
			return false
		}
	}
	return true
}

func validOrigin(u *url.URL) bool {
	return u.User == nil && u.Host != "" && u.Path == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.Opaque == ""
}

func (s *Service) trustedUI(origin, authority string) (bool, bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	configuredHost := false
	for allowed := range s.uiOrigins {
		u, _ := url.Parse(allowed)
		if u.Host == authority {
			configuredHost = true
		}
	}
	u, err := url.Parse(origin)
	nativeOrigin := err == nil && validOrigin(u) && u.Scheme == "wails" && wailsHost(u.Host)
	nativeHost := wailsHost(authority) || s.uiOrigins["wails://"+authority]
	return nativeOrigin || s.uiOrigins[origin], configuredHost, nativeHost
}

func (s *Service) authenticate(r *http.Request) (bool, error) {
	if !trustedAuthority(r.Host) {
		return false, errors.New("untrusted Host")
	}
	origin := r.Header.Get("Origin")
	allowedOrigin, configuredHost, native := s.trustedUI(origin, r.Host)
	if origin != "" && !allowedOrigin {
		return false, errors.New("untrusted Origin")
	}
	agentHeader, auth := r.Header.Get("X-Hoxi-Agent"), r.Header.Get("Authorization")
	if agentHeader != "" || auth != "" {
		// Browser-originated requests can never acquire agent privileges.
		if origin != "" || r.Header.Get("Sec-Fetch-Site") != "" || r.Header.Get("X-Hoxi-Browser") != "" {
			return false, errors.New("agent requests must not originate in a browser")
		}
		s.mu.Lock()
		token := s.token
		s.mu.Unlock()
		if agentHeader != "true" || token == "" || subtle.ConstantTimeCompare([]byte(auth), []byte("Bearer "+token)) != 1 {
			return false, errors.New("invalid agent credentials")
		}
		return true, nil
	}
	if origin == "" {
		site := r.Header.Get("Sec-Fetch-Site")
		if !native && site == "" {
			if ref, err := url.Parse(r.Header.Get("Referer")); err == nil && ref.Scheme == "wails" {
				allowedRef, _, refNative := s.trustedUI(ref.Scheme+"://"+ref.Host, ref.Host)
				native = allowedRef && refNative
			}
		}
		if r.Header.Get("X-Hoxi-Browser") != "true" || (!native && !configuredHost) || (site != "same-origin" && !(site == "" && native)) {
			return false, errors.New("UI Origin or trusted browser request required")
		}
	}
	return false, nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func fail(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func (s *Service) serveHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	agent, err := s.authenticate(r)
	if err != nil {
		fail(w, 403, err)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/hoxi/browser/")
	method := http.MethodGet
	if path == "action" {
		method = http.MethodPost
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		fail(w, 405, errors.New("method not allowed"))
		return
	}
	callerDir := ""
	if rawKey, rawErr := requestScope(r); rawErr == nil {
		callerDir = rawKey.directory
	}
	key, callerSession, err := s.requestScopeWithCaller(r)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if callerDir == "" {
		callerDir = key.directory
	}
	var action Action
	reqStart := time.Now()
	metricAction := ""
	metricMode := ""
	var rw *metricResponseWriter
	if agent && path == "action" && s.metrics != nil {
		rw = &metricResponseWriter{ResponseWriter: w, status: 200}
		w = rw
		defer func() {
			s.metrics.record(metricAction, metricMode, time.Since(reqStart), rw.status, rw.errMsg)
		}()
	}
	if path == "action" {
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" {
			fail(w, 415, errors.New("application/json required"))
			return
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		decoder.DisallowUnknownFields()
		if err = decoder.Decode(&action); err != nil {
			fail(w, 400, err)
			return
		}
		metricAction = action.Action
		if err = decoder.Decode(new(any)); err != io.EOF {
			fail(w, 400, errors.New("one JSON object required"))
			return
		}
		if err = validateAction(action, agent); err != nil {
			fail(w, 400, err)
			return
		}
		if action.Action == "pair" || (action.Window != nil && !*action.Window) {
			// A user's daily Chrome tab must never become the shared store browser.
			key = scopeKey{directory: callerDir, session: callerSession}
		}
	}
	liveInput := isLiveInputAction(action.Action)
	readOnlyProbe := action.Action == "snapshot" || action.Action == "screenshot" || action.Action == "diagnostics" || action.Action == "network" || action.Action == "downloads"
	// A newly started browser cannot contain the requested tab. This also
	// disables the windowless-Chrome restart/replay path for pinned requests.
	canColdStart := action.TabID == "" && (action.Action == "navigate" || action.Action == "tab_new")
	autoBackground := false
	if path == "action" && agent && canColdStart &&
		strings.HasPrefix(key.session, "workstore_") && callerSession != "" && key.session != callerSession &&
		s.DefaultMode() == DefaultModeWindow && !s.hasActiveScope(key) &&
		!s.hasSavedWindowPreference(scopeKey{directory: callerDir, session: callerSession}, key) {
		// No desktop browser or attached tab is open for this store/session,
		// and this session has no persisted Desktop Window preference:
		// lazy-launch a session-level background headless Chrome inheriting the
		// Work App isolated profile instead of popping up an unwanted window.
		key = scopeKey{directory: callerDir, session: callerSession}
		autoBackground = true
	}
	reqTimeout := 30 * time.Second
	if action.Action == "batch" {
		reqTimeout = batchRequestTimeout(action.Steps)
	} else if (action.Action == "wait" || action.Action == "downloads" || navigationAction(action.Action) || action.Action == "tab_new" ||
		(action.Action == "click" && (strings.TrimSpace(action.WaitForHiddenText) != "" || strings.TrimSpace(action.WaitForSelector) != ""))) && action.TimeoutMs > 25000 {
		reqTimeout = time.Duration(action.TimeoutMs)*time.Millisecond + 5*time.Second
	} else if (navigationAction(action.Action) || action.Action == "tab_new") && (strings.TrimSpace(action.WaitForHiddenText) != "" || strings.TrimSpace(action.WaitForSelector) != "") {
		reqTimeout = 40 * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), reqTimeout)
	stopSvc := context.AfterFunc(s.ctx, cancel)
	defer stopSvc()
	defer cancel()
	if agent {
		// A shared store scope may outlive the conversation which queued this
		// action. Track the original caller before waiting on the scope gate.
		release, ok := s.trackCaller(callerSession, cancel)
		if !ok {
			fail(w, 409, errSessionDeleting)
			return
		}
		defer release()
	}
	// Pointer input only reaches a page the inspector already shows; read-only
	// probes (snapshot/screenshot) only inspect an already-open browser. Neither
	// reserves a scope nor cold-starts Chrome at about:blank.
	reserveScope := path == "action" && (canColdStart || action.Action == "control" || action.Action == "mode" || action.Action == "resize" || action.Action == "pair")
	sc, err := s.acquire(ctx, key, reserveScope)
	if err != nil {
		fail(w, 503, err)
		return
	}
	if sc == nil {
		if action.TabID != "" {
			fail(w, http.StatusConflict, errors.New("requested tab is unavailable; refresh browser state"))
			return
		}
		if path == "frame" {
			fail(w, 404, errors.New("browser not started"))
			return
		}
		if path == "action" && action.Action != "close" && !liveInput && !readOnlyProbe {
			fail(w, 409, errors.New("browser not started; navigate to a URL first"))
			return
		}
		writeJSON(w, 200, s.idleState(key))
		return
	}
	// Every request counts as use, including the inspector's state poll: it
	// runs only while the panel shows this session in a visible window.
	defer func() {
		sc.lastUsed = s.now()
		<-sc.gate
	}()
	updateMetricMode := func() {
		if sc.extension != nil {
			metricMode = "chrome"
		} else if m := sc.mode(); m != "" {
			metricMode = m
		} else {
			metricMode = DefaultModeHeadless
		}
	}
	updateMetricMode()
	if ctx.Err() != nil {
		fail(w, 409, ctx.Err())
		return
	}
	if agent {
		if status := sc.baseState(); status.Manual {
			// Report ownership without touching Chrome, reading logs, or exposing
			// any page content (including other callers' tabs in a shared store).
			if action.Action == "diagnostics" {
				if sc.extension != nil {
					status.Mode = "chrome"
				}
				s.applyStoreMetadata(sc.sessionID, sc.directory, &status)
				writeJSON(w, 200, status)
			} else {
				writeJSON(w, 403, map[string]any{"manual": true, "manualReason": status.ManualReason,
					"error": "manual control is active (" + status.ManualReason + "); stop browser actions and ask the user to hand control back before retrying"})
			}
			return
		}
	}
	if action.Action == "control" && !sc.handOff(callerSession, callerDir, *action.Manual) {
		fail(w, 409, errors.New("another conversation controls this browser"))
		return
	}
	if path == "action" && action.Action == "close" {
		if agent && !sc.canCloseForAgent(callerSession) {
			fail(w, 409, errors.New("cannot close a browser with other conversations' tabs"))
			return
		}
		s.remove(key, sc)
		writeJSON(w, 200, s.idleState(key))
		return
	}
	if path == "action" && action.Action == "pair" {
		s.servePair(w, sc)
		return
	}
	if sc.pairToken != "" && path == "action" && action.Action != "resize" && action.Action != "viewport_reset" && action.Action != "control" && action.Action != "mode" {
		fail(w, 409, errors.New("Chrome pairing pending; connect the extension or cancel pairing first"))
		return
	}
	if sc.extension != nil && !(path == "action" && action.Action == "mode") {
		metricMode = "chrome"
		if agent && path == "action" {
			defer sc.beginActivity(callerSession, callerDir, action, cancel)()
			if ctx.Err() != nil {
				fail(w, 409, ctx.Err())
				return
			}
		}
		s.serveExtensionAction(w, ctx, sc, callerDir, path, action, agent)
		return
	}
	if sc.browser != nil && sc.browser.Err() != nil {
		sc.resetBrowser()
	}
	if action.TabID != "" && sc.browser == nil {
		fail(w, http.StatusConflict, errors.New("requested tab is unavailable; refresh browser state"))
		return
	}
	var coldStarted bool
	if path == "action" && action.Action == "mode" {
		background := action.Background != nil && *action.Background
		if background != sc.background {
			if err := s.saveBackground(key, background); err != nil {
				fail(w, 409, err)
				return
			}
		}
		if sc.extension != nil {
			sc.clearActivity("")
			sc.clearLastSnapshots()
			sc.extension.close()
			sc.extension = nil
		}
		if *action.Window && (!sc.window || sc.linkOnly) && callerSession != "" && key.session == callerSession && s.hasUnifiedWindowScope(callerSession, key.directory) {
			s.persistExplicitModeChange(callerSession, callerDir, key, true, false)
			s.remove(key, sc)
			state := emptyState()
			state.Mode = "window"
			writeJSON(w, 200, state)
			return
		}
		if sc.window != *action.Window || sc.background != background {
			if sc.browser != nil {
				sc.resetBrowser()
			}
			sc.setMode(*action.Window, background)
		}
		s.persistExplicitModeChange(callerSession, callerDir, key, *action.Window, background)
		sc.pairToken = ""
		s.mu.Lock()
		sc.linkOnly = false
		s.mu.Unlock()
	} else if path == "action" && action.Action == "resize" {
		scale := 1.0
		if action.DeviceScaleFactor != nil {
			scale = *action.DeviceScaleFactor
		}
		fullPage := action.FullPage != nil && *action.FullPage
		// Full page replaces the requested height with the measured content
		// height, so only width/scale changes can invalidate the stream here.
		if sc.width != *action.Width || sc.scale != scale || (!fullPage && sc.height != *action.Height) {
			sc.stopStream()
		}
		sc.fullPage = fullPage
		sc.width, sc.height = *action.Width, *action.Height
		sc.scale = scale
	} else if path == "action" && action.Action != "control" && !liveInput && !readOnlyProbe {
		if sc.browser == nil && !canColdStart {
			fail(w, 409, errors.New("browser not started; navigate to a URL first"))
			return
		}
		if action.Window != nil && sc.browser == nil && !sc.background {
			sc.setMode(*action.Window, false)
		} else if autoBackground && sc.browser == nil && !sc.background {
			sc.setMode(false, sc.canAutoBackground())
		}
		wasStopped := sc.browser == nil
		if err = sc.start(ctx); err != nil {
			if autoBackground && sc.background && (errors.Is(err, errKeychainLocked) || errors.Is(err, errKeychainUnavailable) || errors.Is(err, errBackgroundBusy)) {
				// Fallback to temporary headless Chrome if persistent background
				// profile cannot acquire keychain/lock during agent cold start.
				sc.setMode(false, false)
				err = sc.start(ctx)
			}
		}
		if err != nil {
			updateMetricMode()
			if errors.Is(err, errKeychainLocked) || errors.Is(err, errKeychainUnavailable) {
				// No browser was launched. Preserve the selected mode and any
				// manual lock so an explicit retry cannot change ownership.
				fail(w, http.StatusConflict, err)
				return
			}
			s.remove(key, sc)
			fail(w, 502, err)
			return
		}
		updateMetricMode()
		coldStarted = wasStopped
		if wasStopped && sc.window {
			s.persistWindowModeOnStart(callerSession, callerDir, key, sc)
			if !agent {
				_ = sc.focusWindow(ctx)
			}
		}
	}
	if sc.browser == nil {
		if path == "frame" {
			fail(w, 404, errors.New("browser not started"))
			return
		}
		state := sc.baseState()
		state.Pairing = sc.pairToken != ""
		s.applyStoreMetadata(sc.sessionID, sc.directory, &state)
		writeJSON(w, 200, state)
		return
	}
	opctx, opcancel := context.WithCancel(sc.browser)
	stop := context.AfterFunc(ctx, opcancel)
	defer func() {
		stop()
		opcancel()
	}()
	if path != "action" && agent {
		if _, ok := sc.resolveCallerAction(opctx, callerSession, Action{Action: "snapshot"}, true); !ok {
			if path == "frame" {
				fail(w, 404, errors.New("browser not started"))
			} else {
				idle := sc.baseState()
				writeJSON(w, 200, idle)
			}
			return
		}
	} else if path != "action" && callerSession != "" {
		sc.prepareCallerTab(opctx, callerSession, Action{})
	}
	if path == "frame" {
		if sc.tabID == "" {
			if _, err := sc.state(opctx); err != nil {
				fail(w, 502, err)
				return
			}
		}
		image, err := sc.capture(opctx)
		if err != nil && !agent {
			if _, stateErr := sc.state(opctx); stateErr == nil && sc.tabID != "" {
				image, err = sc.capture(opctx)
			}
		}
		if err != nil {
			var frameErr frameNotFoundError
			if errors.As(err, &frameErr) {
				writeJSON(w, 409, map[string]any{"error": frameErr.Error(), "frames": frameErr.Frames})
				return
			}
			var conflictErr actionConflictError
			if errors.As(err, &conflictErr) {
				fail(w, 409, err)
				return
			}
			fail(w, 502, err)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(image)
		return
	}
	var extra map[string]any
	replyTabID := action.TabID
	if path == "action" && action.Action != "control" && action.Action != "mode" {
		// Recover from a windowless Chrome instance (e.g., macOS Chrome left
		// running with 0 open tabs after its window closed) so navigate/tab_new
		// never fails with "no browser tab open" or CDP -32000 "no browser is open".
		if canColdStart && !coldStarted && sc.browser != nil {
			if preState, preErr := sc.state(opctx); preErr != nil || len(preState.Tabs) == 0 {
				sc.resetBrowser()
				if startErr := sc.start(ctx); startErr != nil {
					if agent && sc.background && (errors.Is(startErr, errKeychainLocked) || errors.Is(startErr, errKeychainUnavailable) || errors.Is(startErr, errBackgroundBusy)) {
						sc.setMode(false, false)
						startErr = sc.start(ctx)
					}
					if startErr != nil {
						updateMetricMode()
						fail(w, 502, startErr)
						return
					}
				}
				updateMetricMode()
				stop()
				opcancel()
				opctx, opcancel = context.WithCancel(sc.browser)
				stop = context.AfterFunc(ctx, opcancel)
				coldStarted = true
			}
		}
		if coldStarted && action.Action == "tab_new" {
			action.Action = "navigate"
			if strings.TrimSpace(action.URL) == "" {
				action.URL = "about:blank"
			}
		}
		if sc.tabID == "" && action.Action != "tab_new" && action.Action != "tab_select" && action.Action != "tab_close" && action.Action != "focus" {
			if _, err = sc.state(opctx); err != nil {
				fail(w, 502, err)
				return
			}
		}
		var hasTab bool
		action, hasTab = sc.resolveCallerAction(opctx, callerSession, action, agent)
		if !hasTab {
			if agent && action.Action == "tab_select" {
				sc.rejectActivitySelection(callerSession, callerDir)
			}
			if action.TabID != "" {
				fail(w, http.StatusConflict, errors.New("requested tab is unavailable; refresh browser state"))
				return
			}
			if readOnlyProbe {
				idle := sc.baseState()
				s.applyStoreMetadata(sc.sessionID, sc.directory, &idle)
				writeJSON(w, 200, idle)
				return
			}
			fail(w, 409, errors.New("no browser tab open for this session; navigate to a URL first"))
			return
		}
		prevTab := sc.tabID
		if agent && sc.window {
			defer sc.beginActivity(callerSession, callerDir, action, opcancel)()
			if opctx.Err() != nil {
				fail(w, 409, opctx.Err())
				return
			}
		}
		updateMetricMode()
		extra, err = runWithTransientNavRetry(
			opctx,
			action.Action,
			func() bool { return sc.manualReason() == "" },
			sc.waitBriefNavigationSettle,
			func() (map[string]any, error) {
				return sc.performInDir(opctx, callerDir, action)
			},
		)
		if err != nil && canColdStart && isNoBrowserOpenCDPError(err) {
			sc.resetBrowser()
			if startErr := sc.start(ctx); startErr == nil {
				stop()
				opcancel()
				opctx, opcancel = context.WithCancel(sc.browser)
				stop = context.AfterFunc(ctx, opcancel)
				retryAct := action
				retryAct.Action = "navigate"
				if strings.TrimSpace(retryAct.URL) == "" {
					retryAct.URL = "about:blank"
				}
				extra, err = sc.performInDir(opctx, callerDir, retryAct)
				if err == nil {
					action = retryAct
				}
			}
		}
		// Never replay an action on state()'s fallback tab. It may belong to
		// another conversation, and the first action may already have executed.
		if err != nil {
			if agent && action.Action == "tab_new" && sc.tabID != prevTab && sc.controlPending() {
				// Desktop takeover keeps the new tab, including its caller binding.
				sc.bindCallerTab(callerSession, sc.tabID)
			}
			var frameErr frameNotFoundError
			if errors.As(err, &frameErr) {
				writeJSON(w, 409, map[string]any{"error": frameErr.Error(), "frames": frameErr.Frames})
				return
			}
			var conflictErr actionConflictError
			if errors.As(err, &conflictErr) {
				fail(w, 409, err)
				return
			}
			fail(w, 502, err)
			return
		}
		openedTabID, _ := extra["openedTabID"].(string)
		switch {
		case action.Action == "tab_close":
			replyTabID = ""
		case action.Action == "tab_new":
			replyTabID = sc.tabID
		case openedTabID != "":
			replyTabID = openedTabID
		case action.Action == "batch":
			replyTabID = prevTab
		}
		if callerSession != "" && sc.tabID != "" && (action.Action == "navigate" || action.Action == "tab_new" || action.Action == "tab_select" || openedTabID == sc.tabID) {
			sc.bindCallerTab(callerSession, sc.tabID)
		}
	}
	state, err := sc.state(opctx)
	if err != nil {
		if path == "state" && sc.browser != nil && sc.browser.Err() != nil {
			sc.resetBrowser()
			fallback := sc.baseState()
			s.applyStoreMetadata(sc.sessionID, sc.directory, &fallback)
			writeJSON(w, 200, fallback)
			return
		}
		fail(w, 502, err)
		return
	}
	if agent {
		sc.filterAgentTabs(&state, callerSession)
	}
	// A self-closing page can leave state() on an unrelated tab. Keep the
	// action receipt, but never attribute it or a new snapshot to that tab.
	if replyTabID != "" && state.TabID != replyTabID {
		state.TabID, state.Title, state.URL, state.Navigation = "", "", "", nil
	}
	if agent && sc.window && action.Action != "tab_close" {
		sc.updateActivityTarget(state.TabID, state.URL)
	}
	result := map[string]any{"url": state.URL, "title": state.Title, "tabs": state.Tabs, "tabID": state.TabID}
	if sc.workflows != nil && state.TabID != "" {
		wf := sc.workflows.snapshot(state.TabID)
		if wf.Dialog != nil {
			result["activeDialog"] = map[string]any{
				"type":    wf.Dialog.Type,
				"message": wf.Dialog.Message,
				"default": wf.Dialog.Default,
			}
		}
		if wf.Upload != nil {
			result["fileChooser"] = map[string]any{
				"multiple": wf.Upload.Multiple,
			}
		}
	}
	if !agent && sc.window {
		result["canFitPanel"] = sc.canFitPanel(state.TabID, callerSession)
	}
	if state.Mode != "" {
		result["mode"] = state.Mode
		metricMode = state.Mode
	} else {
		metricMode = DefaultModeHeadless
	}
	if state.Navigation != nil {
		result["navigation"] = state.Navigation
	}
	if state.StoreID != "" {
		result["storeId"] = state.StoreID
	}
	if state.StoreProxy != "" {
		result["storeProxy"] = state.StoreProxy
	}
	if state.StoreTimezone != "" {
		result["storeTimezone"] = state.StoreTimezone
	}
	if state.StoreLocale != "" {
		result["storeLocale"] = state.StoreLocale
	}
	for k, v := range extra {
		if b, ok := v.([]byte); ok {
			result[k] = base64.StdEncoding.EncodeToString(b)
		} else {
			result[k] = v
		}
	}
	if agent && path == "action" && action.Action != "close" && action.Action != "control" && action.Action != "mode" {
		applyHandoff := func(sig HandoffSignal) {
			sc.activity.mu.Lock()
			if !sc.activity.view.Pending {
				sc.activity.owner = scopeKey{callerDir, callerSession}
				sc.activity.view.Waiting = true
				sc.commitManualLocked(sig.Reason)
			}
			sc.activity.mu.Unlock()
			result["handoffRequired"] = sig
		}
		if sig, needed := DetectHandoffSignal(state.URL, state.Title, extractSnapshotTextForHandoff(extra)); needed {
			applyHandoff(sig)
		}
		sc.attachPostActionSnapshot(opctx, state, action, result)
		if result["handoffRequired"] == nil {
			if sig, needed := DetectHandoffSignal(state.URL, state.Title, extractSnapshotTextForHandoff(result)); needed {
				applyHandoff(sig)
			}
		}
	}
	sc.applyControl(result)
	writeJSON(w, 200, result)
}
