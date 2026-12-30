package browser

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// A disconnected bridge remains bound until explicitly closed, so a failed
// external connection never silently falls back to an isolated browser.
type extensionBridge struct {
	conn      *websocket.Conn
	done      chan struct{}
	once      sync.Once
	mu        sync.Mutex
	responses chan extensionReply
	// The extension accepts "pointer" mouse input; older ones only click.
	pointer    bool
	zoom       bool
	navigation bool
	clipboard  bool
	developer  bool
	strictTab  bool
	// The extension can render the tab at the inspector's size.
	viewport bool
}

type extensionReply struct {
	Result      map[string]any `json:"result"`
	Error       string         `json:"error"`
	Heartbeat   bool           `json:"heartbeat"`
	ActiveTab   string         `json:"activeTab,omitempty"`
	DetachedTab string         `json:"detachedTab,omitempty"`
}

func (s *Service) SetBridgeURL(base string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	base = strings.Replace(base, "wss://", "https://", 1)
	base = strings.Replace(base, "ws://", "http://", 1)
	s.bridgeURL = strings.TrimRight(base, "/") + "/api/hoxi/browser/extension"
}

func (s *Service) servePair(w http.ResponseWriter, sc *scope) {
	if sc.browser != nil || sc.extension != nil || sc.isPreviewScope() {
		fail(w, 409, errors.New("disconnect the current browser before pairing Chrome"))
		return
	}
	s.mu.Lock()
	base := s.bridgeURL
	s.mu.Unlock()
	if base == "" {
		fail(w, 503, errors.New("Chrome extension bridge is unavailable"))
		return
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		fail(w, 500, errors.New("cannot create Chrome connection code"))
		return
	}
	sc.pairToken = hex.EncodeToString(secret)
	sc.pairExpires = time.Now().Add(2 * time.Minute)
	s.mu.Lock()
	sc.linkOnly = true
	s.mu.Unlock()
	// This one-use capability is scoped to the UI session, never the service's
	// agent credential, and never returned to an agent request.
	code := base64.RawURLEncoding.EncodeToString([]byte(base + "#" + sc.pairToken))
	writeJSON(w, 200, map[string]any{"code": code, "expiresIn": 120})
}

var extensionOrigin = regexp.MustCompile(`^chrome-extension://[a-p]{32}$`)

// ServeExtension is the sole gateway exception for extension Origins. It grants
// no access to UI APIs; the socket is authenticated by its first message.
func (s *Service) ServeExtension(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != "GET" || !trustedAuthority(r.Host) || len(r.Header.Values("Origin")) != 1 ||
		!extensionOrigin.MatchString(r.Header.Get("Origin")) || r.URL.RawQuery != "" ||
		r.Header.Get("Authorization") != "" || r.Header.Get("X-Hoxi-Agent") != "" {
		fail(w, 403, errors.New("Chrome extension handshake required"))
		return
	}
	u := websocket.Upgrader{HandshakeTimeout: 5 * time.Second, CheckOrigin: func(r *http.Request) bool {
		return extensionOrigin.MatchString(r.Header.Get("Origin"))
	}}
	conn, err := u.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(1024)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var hello struct {
		Token    string   `json:"token"`
		Features []string `json:"features"`
	}
	if conn.ReadJSON(&hello) != nil || len(hello.Token) != 64 {
		return
	}
	s.mu.Lock()
	linkToken := s.linkToken
	candidates := make([]*scope, 0, len(s.scopes))
	for _, sc := range s.scopes {
		if sc.linkOnly {
			candidates = append(candidates, sc)
		}
	}
	s.mu.Unlock()
	isLinkToken := len(linkToken) == 64 && subtle.ConstantTimeCompare([]byte(hello.Token), []byte(linkToken)) == 1
	// A saved token is not a session selector. Require one unambiguous
	// explicit pairing or disconnected link; never guess by last-used time.
	if isLinkToken && len(candidates) != 1 {
		return
	}
	var owner *scope
	for _, sc := range candidates {
		select {
		case sc.gate <- struct{}{}:
		default:
			continue
		}
		pairing := sc.extension == nil && sc.pairToken != "" && time.Now().Before(sc.pairExpires) &&
			(isLinkToken || subtle.ConstantTimeCompare([]byte(hello.Token), []byte(sc.pairToken)) == 1)
		reconnecting := isLinkToken && sc.extension != nil && sc.extension.isDisconnected()
		if sc.linkOnly && !sc.closed && sc.ctx.Err() == nil && sc.browser == nil && (pairing || reconnecting) {
			owner = sc
			break
		}
		<-sc.gate
	}
	if owner == nil {
		return
	}
	if owner.extension != nil {
		owner.clearActivity("")
		owner.extension.close()
	}
	b := &extensionBridge{conn: conn, done: make(chan struct{}), responses: make(chan extensionReply, 1),
		pointer: slices.Contains(hello.Features, "pointer"), zoom: slices.Contains(hello.Features, "zoom"), navigation: slices.Contains(hello.Features, "navigation"),
		clipboard: slices.Contains(hello.Features, "clipboard"), developer: slices.Contains(hello.Features, "developer"),
		viewport: slices.Contains(hello.Features, "viewport"), strictTab: slices.Contains(hello.Features, "strictTab")}
	owner.clearLastSnapshots()
	owner.extension, owner.pairToken = b, ""
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if conn.WriteJSON(map[string]any{"connected": true, "linkToken": linkToken}) != nil {
		<-owner.gate
		b.close()
		return
	}
	<-owner.gate
	s.persistLinkToken()
	defer func() {
		owner.clearLastSnapshots()
		b.close()
	}()
	conn.SetReadLimit(20 << 20)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(50 * time.Second))
		var reply extensionReply
		if conn.ReadJSON(&reply) != nil {
			return
		}
		if reply.Heartbeat {
			if reply.DetachedTab != "" {
				owner.deleteLastSnapshot(reply.DetachedTab)
			}
			owner.observeLinkActivity(b, reply)
			continue
		}
		select {
		case b.responses <- reply:
		case <-b.done:
			return
		}
	}
}

func (b *extensionBridge) isDisconnected() bool {
	if b == nil {
		return true
	}
	select {
	case <-b.done:
		return true
	default:
		return false
	}
}

func (b *extensionBridge) close() {
	b.once.Do(func() {
		close(b.done)
		if b.conn != nil {
			_ = b.conn.Close()
		}
	})
}

func (b *extensionBridge) call(ctx context.Context, action any) (map[string]any, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	select {
	case <-b.done:
		return nil, errors.New("Chrome disconnected; disconnect here before reconnecting")
	default:
	}
	_ = b.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := b.conn.WriteJSON(action); err != nil {
		b.close()
		return nil, err
	}
	select {
	case reply := <-b.responses:
		if reply.Error != "" {
			return nil, errors.New(reply.Error)
		}
		if reply.Result == nil {
			b.close()
			return nil, errors.New("invalid Chrome extension response")
		}
		return reply.Result, nil
	case <-b.done:
		return nil, errors.New("Chrome connection ended")
	case <-ctx.Done():
		b.close()
		return nil, ctx.Err()
	}
}

func (s *Service) serveExtensionAction(w http.ResponseWriter, ctx context.Context, sc *scope, callerDir, path string, a Action, agent bool) {
	if a.TabID != "" && a.Action != "tab_select" && a.Action != "tab_close" && !sc.extension.strictTab {
		fail(w, 409, errors.New("reload Hoxi Browser Link to use explicit tabID, or select the tab with tab_select first"))
		return
	}
	if a.Action == "upload_cancel" {
		fail(w, 409, errors.New("use the native Chrome file dialog"))
		return
	}
	var uploadedRelNames []string
	if path == "action" && a.Action == "upload" {
		if strings.TrimSpace(a.Selector) == "" {
			fail(w, 409, errors.New("Chrome Link upload requires selector targeting <input type=\"file\">"))
			return
		}
		absPaths, relNames, err := resolveSafeUploadFiles(callerDir, a.Files)
		if err != nil {
			fail(w, 409, err)
			return
		}
		a.Files = absPaths
		uploadedRelNames = relNames
	}
	if path == "action" && (a.Action == "locate" || a.Action == "network" || a.Action == "downloads" || strings.TrimSpace(a.Target) != "" || strings.TrimSpace(a.Frame) != "") {
		fail(w, 409, errors.New("action '"+a.Action+"' (or visual target / iframe evaluate) requires a Hoxi-managed browser (Desktop Window, Background, or Temporary)"))
		return
	}
	var saveToPath string
	if path == "action" && a.Action == "evaluate" && strings.TrimSpace(a.SaveTo) != "" {
		if _, _, err := resolveSafeEvaluateSavePath(callerDir, a.SaveTo); err != nil {
			fail(w, 409, err)
			return
		}
		saveToPath = strings.TrimSpace(a.SaveTo)
		a.SaveTo = ""
	}
	maxTextChars := a.MaxTextChars
	a.MaxTextChars = 0
	snapScope := normalizeSnapshotScope(a.Scope)
	a.Scope = ""
	maxControls := a.MaxControls
	a.MaxControls = 0
	waitHiddenText := strings.TrimSpace(a.WaitForHiddenText)
	waitSel := strings.TrimSpace(a.WaitForSelector)
	a.WaitForHiddenText = ""
	a.WaitForSelector = ""
	var cropRegion *ScreenshotRegion
	if path == "action" && a.Action == "screenshot" && a.Region != nil {
		cp := *a.Region
		cropRegion = &cp
		a.Region = nil
	}
	if a.Action == "zoom_reset" && !sc.extension.developer {
		fail(w, 409, errors.New("reload Hoxi Browser Link to reset page zoom"))
		return
	}
	if (a.Action == "context" || a.Action == "copy" || a.Action == "paste") && !sc.extension.clipboard {
		fail(w, 409, errors.New("reload Hoxi Browser Link in chrome://extensions to use the clipboard and context menu"))
		return
	}
	if (a.Async || a.Action == "stop_loading") && !sc.extension.navigation {
		fail(w, 409, errors.New("reload Hoxi Browser Link in chrome://extensions to use loading controls"))
		return
	}
	select {
	case <-sc.extension.done:
		if path == "state" {
			writeJSON(w, 200, map[string]any{"mode": "chrome", "connected": false, "manual": sc.manual, "tabs": []Tab{}, "tabID": "", "url": "", "title": ""})
			return
		}
	default:
	}
	var result map[string]any
	var err error
	if path == "action" && (a.Action == "wheel" || a.Action == "zoom") {
		if a.Action == "wheel" {
			result, err = sc.wheel(ctx, a)
		} else {
			result, err = sc.zoom(ctx, a)
		}
		a = Action{Action: "state"}
	} else if path == "action" && a.Action == "pointer" {
		result, err = sc.pointer(ctx, a)
		a = Action{Action: "state"}
	} else if path == "action" && releasesPointer(a.Action) {
		sc.dropPointer(ctx)
	}
	// Older extensions keep the tab's own size, so resizing only reads state.
	if path == "state" || a.Action == "control" || ((a.Action == "resize" || a.Action == "viewport_reset") && !sc.extension.viewport) {
		a = Action{Action: "state"}
	}
	if path == "frame" {
		a = Action{Action: "screenshot"}
	}
	if err == nil && result == nil {
		if path == "action" && a.Action == "batch" {
			result, err = s.executeExtensionBatch(ctx, sc, a, agent)
		} else {
			result, err = sc.extension.call(ctx, struct {
				Action
				Activity bool `json:"agentActivity,omitempty"`
			}{a, agent && path == "action"})
		}
	}
	if err != nil {
		fail(w, 502, err)
		return
	}
	// A click or tab_new may deliberately switch to a child. Keep the returned
	// tab fixed across follow-ups, even if it detaches before the next call.
	followupTab := a.TabID
	if followupTab != "" {
		if id, _ := result["tabID"].(string); id != "" {
			followupTab = id
		}
	}
	if saveToPath != "" {
		rawEval, _ := result["result"].(string)
		var unquoted string
		if strings.HasPrefix(rawEval, "\"") && json.Unmarshal([]byte(rawEval), &unquoted) == nil {
			rawEval = unquoted
		}
		urlStr, _ := result["url"].(string)
		saved, sErr := finalizeEvaluateSaveTo(callerDir, saveToPath, rawEval, urlStr, "")
		if sErr != nil {
			fail(w, 409, sErr)
			return
		}
		delete(result, "result")
		for k, v := range saved {
			result[k] = v
		}
	}
	if agent && path == "action" && (waitHiddenText != "" || waitSel != "") {
		if sc.manual || sc.controlPending() {
			result["postWait"] = map[string]any{"matched": false, "interrupted": true, "waitedMs": 0}
		} else {
			waitStart := time.Now()
			budgetMs := a.TimeoutMs
			if budgetMs <= 0 {
				budgetMs = 5000
			}
			deadline := waitStart.Add(time.Duration(budgetMs) * time.Millisecond)
			// Leave time for the reply; expiring the parent in call closes the bridge.
			if outer, ok := ctx.Deadline(); ok && outer.Add(-time.Second).Before(deadline) {
				deadline = outer.Add(-time.Second)
			}
			matched := true
			runWaitStep := func(step Action) (bool, error) {
				remMs := int(time.Until(deadline).Milliseconds())
				if remMs <= 0 {
					return false, nil
				}
				step.TimeoutMs = remMs
				step.TabID = followupTab
				res, wErr := sc.extension.call(ctx, struct {
					Action
					Activity bool `json:"agentActivity,omitempty"`
				}{step, false})
				if wErr != nil {
					return false, wErr
				}
				for _, key := range []string{"url", "title", "tabID", "tabs"} {
					if value, ok := res[key]; ok {
						result[key] = value
					}
				}
				m, _ := res["matched"].(bool)
				return m, nil
			}
			if waitHiddenText != "" {
				okStep, wErr := runWaitStep(Action{Action: "wait", Text: waitHiddenText, State: "hidden"})
				if wErr != nil {
					fail(w, 409, wErr)
					return
				}
				matched = matched && okStep
			}
			if matched && waitSel != "" {
				if sc.manual || sc.controlPending() {
					matched = false
				} else {
					okStep, wErr := runWaitStep(Action{Action: "wait", Selector: waitSel, State: "visible"})
					if wErr != nil {
						fail(w, 409, wErr)
						return
					}
					matched = matched && okStep
				}
			}
			result["postWait"] = map[string]any{
				"matched":  matched,
				"waitedMs": int(time.Since(waitStart).Milliseconds()),
			}
		}
	}
	if cropRegion != nil {
		rawB64, _ := result["image"].(string)
		if rawB64 == "" {
			fail(w, 502, errors.New("Chrome screenshot missing image data"))
			return
		}
		rawBytes, decErr := base64.StdEncoding.DecodeString(rawB64)
		if decErr != nil {
			fail(w, 502, decErr)
			return
		}
		vw, vh := float64(sc.width), float64(sc.height)
		if wVal, ok := floatFromAny(result["width"]); ok && wVal > 0 {
			vw = wVal
		}
		if hVal, ok := floatFromAny(result["height"]); ok && hVal > 0 {
			vh = hVal
		}
		cropped, clamped, cErr := cropJPEGBytes(rawBytes, vw, vh, *cropRegion)
		if cErr != nil {
			var conflictErr actionConflictError
			if errors.As(cErr, &conflictErr) {
				fail(w, 409, cErr)
				return
			}
			fail(w, 502, cErr)
			return
		}
		result["image"] = base64.StdEncoding.EncodeToString(cropped)
		result["region"] = clamped
	}
	if agent && path == "action" {
		tabID, _ := result["tabID"].(string)
		urlStr, _ := result["url"].(string)
		titleStr, _ := result["title"].(string)
		if existingSnap, ok := result["snapshot"].(map[string]any); ok {
			applySnapshotOptionsToMap(existingSnap, maxTextChars, snapScope, maxControls)
			if diff := sc.recordAndDiffSnapshot(tabID, urlStr, titleStr, existingSnap, snapScope); diff != nil {
				result["snapshotDiff"] = diff
			}
		} else if !sc.manual && !sc.controlPending() && result["activeDialog"] == nil && (a.IncludeSnapshot || (a.Action == "batch" && batchStoppedEarlyOrFailed(result))) {
			if snapRes, sErr := sc.extension.call(ctx, struct {
				Action
				Activity bool `json:"agentActivity,omitempty"`
			}{Action{Action: "snapshot", TabID: followupTab, ViewportOnly: true}, false}); sErr == nil && snapRes != nil {
				if snap, ok := snapRes["snapshot"].(map[string]any); ok {
					applySnapshotOptionsToMap(snap, maxTextChars, snapScope, maxControls)
					result["snapshot"] = snap
					if sTab, _ := snapRes["tabID"].(string); sTab != "" {
						tabID = sTab
					}
					if sURL, _ := snapRes["url"].(string); sURL != "" {
						urlStr = sURL
					}
					if sTitle, _ := snapRes["title"].(string); sTitle != "" {
						titleStr = sTitle
					}
					if diff := sc.recordAndDiffSnapshot(tabID, urlStr, titleStr, snap, snapScope); diff != nil {
						result["snapshotDiff"] = diff
					}
				}
			}
		}
	}
	if len(uploadedRelNames) > 0 {
		result["uploadedFiles"] = uploadedRelNames
	}
	if a.Action == "tab_close" {
		sc.forgetActivityTab(a.TabID)
		sc.deleteLastSnapshot(a.TabID)
	} else if agent {
		tabID, _ := result["tabID"].(string)
		url, _ := result["url"].(string)
		sc.updateActivityTarget(tabID, url)
	}
	result["manual"], result["mode"], result["connected"] = sc.manual, "chrome", true
	result["navigationControls"] = sc.extension.navigation
	if path == "frame" {
		image, _ := result["image"].(string)
		data, err := base64.StdEncoding.DecodeString(image)
		if err != nil {
			fail(w, 502, err)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(data)
		return
	}
	writeJSON(w, 200, result)
}

// Real Chrome uses periodic captures with the same bounded UI ACK protocol.
// Its viewport is never resized to fit Hoxi's inspector.
func (s *Service) serveExtensionStream(w http.ResponseWriter, r *http.Request, sc *scope) {
	ctx, cancel := context.WithCancel(sc.ctx)
	defer cancel()
	st := &screencast{ctx: ctx, cancel: cancel, latest: make(chan string, 1)}
	select {
	case sc.gate <- struct{}{}:
	case <-r.Context().Done():
		return
	}
	if sc.closed || sc.extension == nil {
		<-sc.gate
		fail(w, 404, errors.New("Chrome not connected"))
		return
	}
	sc.stopStream()
	sc.stream = st
	b := sc.extension
	// Closing an inspector must not cancel an in-flight RPC and detach Chrome.
	// Only scope disposal or a genuine command timeout closes the bridge.
	capture, done := context.WithTimeout(sc.ctx, 5*time.Second)
	initial, err := b.call(capture, Action{Action: "screenshot"})
	done()
	<-sc.gate
	defer func() {
		sc.gate <- struct{}{}
		if sc.stream == st {
			sc.stream = nil
		}
		<-sc.gate
	}()
	if err != nil {
		fail(w, 502, err)
		return
	}
	first, err := extensionFrame(initial)
	if err != nil {
		fail(w, 502, err)
		return
	}
	firstImage := first.Image
	st.frame = first
	st.frame.Image = ""
	st.latest <- firstImage
	u := websocket.Upgrader{HandshakeTimeout: 5 * time.Second, CheckOrigin: func(r *http.Request) bool {
		agent, err := s.authenticate(r)
		return err == nil && !agent && r.Header.Get("Origin") != ""
	}}
	conn, err := u.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	go func() {
		ticker := time.NewTicker(750 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-b.done:
				cancel()
				return
			case <-ticker.C:
			}
			select {
			case sc.gate <- struct{}{}:
			case <-ctx.Done():
				return
			}
			capture, done := context.WithTimeout(sc.ctx, 5*time.Second)
			result, err := b.call(capture, Action{Action: "screenshot"})
			done()
			<-sc.gate
			if err != nil {
				cancel()
				return
			}
			frame, err := extensionFrame(result)
			if err != nil || st.frame.Width != frame.Width || st.frame.Height != frame.Height || st.frame.TabID != frame.TabID {
				cancel()
				return
			}
			select {
			case <-st.latest:
			default:
			}
			select {
			case st.latest <- frame.Image:
			case <-ctx.Done():
				return
			}
		}
	}()
	st.serve(conn)
}

func extensionFrame(result map[string]any) (streamFrame, error) {
	data, err := json.Marshal(result)
	var frame streamFrame
	if err != nil {
		return frame, err
	}
	if json.Unmarshal(data, &frame) != nil || frame.Width < 1 || frame.Height < 1 || frame.Width > 16384 || frame.Height > 16384 ||
		frame.Width*frame.Height > 8388608 || frame.Image == "" || frame.TabID == "" || len(frame.Image) > maxStreamImage {
		return frame, errors.New("invalid Chrome screenshot")
	}
	return frame, nil
}

func applyMaxTextCharsToSnapshotMap(snap map[string]any, maxTextChars int) {
	if snap == nil || maxTextChars <= 0 {
		return
	}
	limit := resolveSnapshotMaxTextChars(maxTextChars)
	if txt, ok := snap["text"].(string); ok && len([]rune(txt)) > limit {
		snap["text"] = truncateRunes(txt, limit)
		snap["textTruncated"] = true
	}
}

func isNoiseExtensionControl(ctrl map[string]any) bool {
	sel, _ := ctrl["selector"].(string)
	lowerSel := strings.ToLower(sel)
	for _, marker := range []string{"footer", "nav", "aside"} {
		if strings.HasPrefix(lowerSel, marker+" ") || strings.HasPrefix(lowerSel, marker+">") ||
			strings.Contains(lowerSel, " > "+marker+" ") || strings.Contains(lowerSel, " > "+marker+">") ||
			strings.Contains(lowerSel, " > "+marker+":") {
			return true
		}
	}
	return false
}

func applySnapshotOptionsToMap(snap map[string]any, maxTextChars int, scopeMode string, maxControls int) {
	if snap == nil {
		return
	}
	applyMaxTextCharsToSnapshotMap(snap, maxTextChars)
	scopeMode = normalizeSnapshotScope(scopeMode)
	limit := resolveSnapshotMaxControls(maxControls)
	if scopeMode == snapshotScopeMain {
		snap["scope"] = snapshotScopeMain
	}
	ctrls, ok := snap["controls"].([]any)
	if !ok {
		return
	}
	filtered := 0
	if scopeMode == snapshotScopeMain {
		kept := make([]any, 0, len(ctrls))
		for _, item := range ctrls {
			if cm, ok := item.(map[string]any); ok && isNoiseExtensionControl(cm) {
				filtered++
				continue
			}
			kept = append(kept, item)
		}
		ctrls = kept
		if filtered > 0 {
			snap["filteredControls"] = filtered
		}
	}
	total := len(ctrls)
	if maxControls > 0 && len(ctrls) > limit {
		inVP := make([]any, 0, limit)
		outVP := make([]any, 0, len(ctrls))
		for _, item := range ctrls {
			if cm, ok := item.(map[string]any); ok {
				if iv, _ := cm["inViewport"].(bool); iv {
					inVP = append(inVP, item)
					continue
				}
			}
			outVP = append(outVP, item)
		}
		if len(inVP) >= limit {
			ctrls = inVP[:limit]
		} else {
			ctrls = append(inVP, outVP[:limit-len(inVP)]...)
		}
		snap["controlsTruncated"] = true
	}
	snap["controls"] = ctrls
	if _, hasTotal := snap["totalControls"]; !hasTotal || filtered > 0 {
		snap["totalControls"] = total
	}
}

func floatFromAny(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}
