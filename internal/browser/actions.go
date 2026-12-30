package browser

import (
	"context"
	"errors"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

func (sc *scope) state(ctx context.Context) (State, error) {
	infos, err := chromedp.Targets(ctx)
	if err != nil {
		return State{}, err
	}
	state := emptyState()
	state.Manual = sc.manual
	state.Mode = sc.mode()
	state.StoreID = sc.env.StoreID
	if sc.env.RedactedProxy != "" {
		state.StoreProxy = sc.env.RedactedProxy
	} else if sc.proxyBridge != nil && sc.proxyBridge.redacted != "" {
		state.StoreProxy = sc.proxyBridge.redacted
	} else if u, parseErr := parseAndValidateUpstreamProxy(sc.env.ProxyURL); parseErr == nil {
		state.StoreProxy = redactUpstreamProxy(u)
	}
	state.StoreTimezone = sc.env.Timezone
	state.StoreLocale = sc.env.Locale
	live := make(map[string]bool)
	for _, info := range infos {
		if info.Type == "page" {
			if sc.browserContextID != "" && info.BrowserContextID != sc.browserContextID {
				continue
			}
			live[string(info.TargetID)] = true
			state.Tabs = append(state.Tabs, Tab{string(info.TargetID), info.Title, info.URL})
		}
	}
	for id := range sc.tabs {
		if !live[id] {
			sc.releaseTab(id)
		}
	}
	sort.Slice(state.Tabs, func(i, j int) bool { return state.Tabs[i].ID < state.Tabs[j].ID })
	found := false
	for _, tab := range state.Tabs {
		if tab.ID == sc.tabID {
			found = true
		}
	}
	if !found {
		sc.stopStream()
		nextTab := ""
		if len(state.Tabs) > 0 {
			nextTab = state.Tabs[0].ID
		}
		sc.setTabID(nextTab)
	}
	state.TabID = sc.tabID
	if n := sc.navigations[sc.tabID]; n != nil {
		state.Navigation = n.snapshot()
	}
	for _, tab := range state.Tabs {
		if tab.ID == sc.tabID {
			state.URL, state.Title = tab.URL, tab.Title
		}
	}
	return state, nil
}

// Tab contexts belong to the scope, never to the request that attached them.
func (sc *scope) withTab(ctx context.Context, tasks ...chromedp.Action) error {
	if sc.tabID == "" {
		return errors.New("no open tab; use tab_new")
	}
	tab := sc.tabs[sc.tabID]
	if tab == nil {
		var cancel context.CancelFunc
		tab, cancel = chromedp.NewContext(sc.browser, chromedp.WithTargetID(target.ID(sc.tabID)))
		// Initial attachment starts a target event loop using this context.
		// Keep it alive across requests, just like the initial browser target.
		done := make(chan error, 1)
		go func() {
			initActions := sc.emulationActions()
			if !sc.window {
				initActions = append([]chromedp.Action{sc.viewport().action(), page.SetInterceptFileChooserDialog(true)}, initActions...)
			}
			done <- chromedp.Run(tab, initActions...)
		}()
		select {
		case err := <-done:
			if err != nil {
				cancel()
				return err
			}
		case <-ctx.Done():
			cancel()
			<-done
			return ctx.Err()
		}
		sc.tabs[sc.tabID] = tab
		sc.trackNavigation(tab, sc.tabID)
		sc.tabCancels[sc.tabID] = cancel
		sc.viewports[sc.tabID] = sc.viewport()
		if sc.isPreviewScope() {
			if err := sc.installPreviewTabGuard(tab, sc.tabID); err != nil {
				sc.releaseTab(sc.tabID)
				return err
			}
		}
	}
	op, cancel := context.WithCancel(tab)
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	defer cancel()
	if sc.pendingViewportReset[sc.tabID] {
		if err := sc.restorePanelViewport(op, sc.tabID); err != nil {
			return err
		}
	}
	if !sc.window && sc.viewports[sc.tabID] != sc.viewport() {
		if err := chromedp.Run(op, sc.viewport().action()); err != nil {
			return err
		}
		sc.viewports[sc.tabID] = sc.viewport()
	}
	return chromedp.Run(op, tasks...)
}

func (sc *scope) capture(ctx context.Context) ([]byte, error) {
	sc.clearOutline()
	var image []byte
	err := sc.withTab(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		var err error
		// Without a document-coordinate clip, Chrome captures the visible viewport,
		// including its current scroll offset, at the scope's emulated size.
		image, err = page.CaptureScreenshot().WithFormat(page.CaptureScreenshotFormatJpeg).WithQuality(80).
			WithOptimizeForSpeed(true).WithCaptureBeyondViewport(false).Do(ctx)
		return err
	}))
	return image, err
}

// contentHeight measures the whole document so a full-page viewport can cover
// it. The result stays within the same 4096 / 8388608-pixel bounds as resize.
func (sc *scope) contentHeight(ctx context.Context) (int, error) {
	var height float64
	const expression = `(()=>{const d=document.documentElement,b=document.body;return Math.max(d?d.scrollHeight:0,b?b.scrollHeight:0,d?d.offsetHeight:0)||0})()`
	if err := sc.withTab(ctx, chromedp.Evaluate(expression, &height)); err != nil {
		return 0, err
	}
	measured := int(math.Ceil(height))
	if measured < 1 {
		measured = 1
	}
	if measured > 4096 {
		measured = 4096
	}
	// Keep the emulated surface within the same pixel budget as resize.
	scale := sc.scale
	if scale <= 0 {
		scale = 1
	}
	if sc.width > 0 {
		if limit := int(8388608 / (float64(sc.width) * scale * scale)); measured > limit {
			measured = limit
		}
	}
	if measured < 1 {
		measured = 1
	}
	return measured, nil
}

func (sc *scope) tabOwnedByOtherSession(tabID, callerSession string) bool {
	if tabID == "" {
		return false
	}
	sc.tabMu.Lock()
	defer sc.tabMu.Unlock()
	if owner := sc.tabOwners[tabID]; owner != "" && owner != callerSession {
		return true
	}
	for session, bound := range sc.sessionTabs {
		if session != callerSession && bound == tabID {
			return true
		}
	}
	return false
}

// Store portal tabs are deliberately shared, but ordinary conversation tabs
// stay private even when the user keeps them open after deleting the caller.
func (sc *scope) agentTabAllowed(id, caller string) bool {
	sc.tabMu.Lock()
	defer sc.tabMu.Unlock()
	owner := sc.tabOwners[id]
	return id != "" && !sc.retiredTabs[id] && (owner == "" || owner == caller || owner == sc.sessionID)
}

func (sc *scope) filterAgentTabs(state *State, caller string) {
	visible := state.Tabs[:0]
	for _, tab := range state.Tabs {
		if sc.agentTabAllowed(tab.ID, caller) {
			visible = append(visible, tab)
		}
	}
	state.Tabs = visible
	if !sc.agentTabAllowed(state.TabID, caller) {
		state.TabID, state.Title, state.URL, state.Navigation = "", "", "", nil
	}
}

func (sc *scope) canCloseForAgent(caller string) bool {
	sc.tabMu.Lock()
	defer sc.tabMu.Unlock()
	for _, owner := range sc.tabOwners {
		if owner != caller {
			return false
		}
	}
	return len(sc.retiredTabs) == 0
}

func (sc *scope) bindCallerTab(callerSession, tabID string) {
	callerSession = strings.TrimSpace(callerSession)
	if callerSession == "" || tabID == "" {
		return
	}
	sc.tabMu.Lock()
	defer sc.tabMu.Unlock()
	if sc.sessionTabs == nil {
		sc.sessionTabs = make(map[string]string)
	}
	if sc.tabOwners == nil {
		sc.tabOwners = make(map[string]string)
	}
	sc.sessionTabs[callerSession] = tabID
	if sc.tabOwners[tabID] == "" || sc.tabOwners[tabID] == callerSession {
		delete(sc.retiredTabs, tabID)
		sc.tabOwners[tabID] = callerSession
	}
}

func isNoBrowserOpenCDPError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no browser is open") ||
		strings.Contains(msg, "no open tab") ||
		strings.Contains(msg, "failed to open new tab")
}

func isLiveInputAction(action string) bool {
	switch action {
	case "pointer", "wheel", "zoom", "stop_loading", "context", "copy", "paste", "upload_cancel", "zoom_reset", "focus", "viewport_reset":
		return true
	default:
		return false
	}
}

func isBlankTabURL(raw string) bool {
	u := strings.TrimSpace(raw)
	return u == "" || u == "about:blank" || strings.HasPrefix(u, "chrome://newtab") || strings.HasPrefix(u, "chrome://new-tab-page")
}

func (sc *scope) unownedBlankTab(state State, callerSession string) string {
	if state.TabID != "" {
		for _, tab := range state.Tabs {
			if tab.ID == state.TabID && isBlankTabURL(tab.URL) && sc.agentTabAllowed(tab.ID, callerSession) && !sc.tabOwnedByOtherSession(tab.ID, callerSession) {
				return tab.ID
			}
		}
	}
	for _, tab := range state.Tabs {
		if isBlankTabURL(tab.URL) && sc.agentTabAllowed(tab.ID, callerSession) && !sc.tabOwnedByOtherSession(tab.ID, callerSession) {
			return tab.ID
		}
	}
	return ""
}

func (sc *scope) sharedWindowTab(state State) string {
	sc.tabMu.Lock()
	defer sc.tabMu.Unlock()
	isShared := func(tabID string) bool {
		if tabID == "" || sc.retiredTabs[tabID] {
			return false
		}
		if owner := sc.tabOwners[tabID]; owner != "" && owner != sc.sessionID {
			return false
		}
		for session, bound := range sc.sessionTabs {
			if session != sc.sessionID && bound == tabID {
				return false
			}
		}
		return true
	}
	if storeTab := sc.sessionTabs[sc.sessionID]; storeTab != "" && isShared(storeTab) {
		for _, tab := range state.Tabs {
			if tab.ID == storeTab {
				return tab.ID
			}
		}
	}
	if state.TabID != "" && isShared(state.TabID) {
		for _, tab := range state.Tabs {
			if tab.ID == state.TabID {
				return tab.ID
			}
		}
	}
	for _, tab := range state.Tabs {
		if isShared(tab.ID) {
			return tab.ID
		}
	}
	return ""
}

func (sc *scope) prepareCallerTab(ctx context.Context, callerSession string, a Action) Action {
	out, _ := sc.resolveCallerAction(ctx, callerSession, a, false)
	return out
}

// resolveCallerAction ensures that when multiple conversation sessions or a direct
// workstore_* caller share a unified browser scope, each caller owns and
// restores its own tab in the shared Chrome window rather than overwriting
// another caller's tab or spawning phantom about:blank tabs.
func (sc *scope) resolveCallerAction(ctx context.Context, callerSession string, a Action, agent bool) (Action, bool) {
	callerSession = strings.TrimSpace(callerSession)
	if callerSession == "" || sc.browser == nil {
		return a, true
	}
	state, err := sc.state(ctx)
	if err != nil || len(state.Tabs) == 0 {
		return a, !agent || (err == nil && (a.Action == "tab_new" || a.Action == "navigate"))
	}
	if agent && (a.Action == "tab_select" || a.Action == "tab_close") &&
		(!sc.agentTabAllowed(a.TabID, callerSession) || sc.tabOwnedByOtherSession(a.TabID, callerSession)) {
		return a, false
	}
	// Honor an explicit tabID (e.g. from navigate/snapshot/evaluate) when the
	// tab exists and belongs to or is allowed for this caller, while refusing
	// cross-session tab hijacking.
	if a.TabID != "" && a.Action != "tab_select" && a.Action != "tab_close" {
		if agent && (!sc.agentTabAllowed(a.TabID, callerSession) || sc.tabOwnedByOtherSession(a.TabID, callerSession)) {
			return a, false
		}
		for _, tab := range state.Tabs {
			if tab.ID == a.TabID {
				if sc.tabID != a.TabID {
					sc.stopStream()
					sc.setTabID(a.TabID)
					_ = sc.withTab(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
						return target.ActivateTarget(target.ID(a.TabID)).Do(ctx)
					}))
				}
				if a.Action != "snapshot" && a.Action != "screenshot" && a.Action != "diagnostics" {
					sc.bindCallerTab(callerSession, a.TabID)
				}
				return a, true
			}
		}
	}
	sc.tabMu.Lock()
	if sc.sessionTabs == nil {
		sc.sessionTabs = make(map[string]string)
	}
	boundTab := sc.sessionTabs[callerSession]
	if boundTab != "" {
		live := false
		for _, tab := range state.Tabs {
			if tab.ID == boundTab {
				live = true
				break
			}
		}
		if !live {
			delete(sc.sessionTabs, callerSession)
			boundTab = ""
		}
	}
	if boundTab == "" && len(sc.tabOwners) > 0 {
		for _, tab := range state.Tabs {
			if sc.tabOwners[tab.ID] == callerSession {
				boundTab = tab.ID
				sc.sessionTabs[callerSession] = boundTab
				break
			}
		}
	}
	sc.tabMu.Unlock()
	if agent && boundTab != "" && !sc.agentTabAllowed(boundTab, callerSession) {
		return a, false
	}
	if boundTab != "" {
		if a.Action != "tab_select" && sc.tabID != boundTab {
			sc.stopStream()
			sc.setTabID(boundTab)
			_ = sc.withTab(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
				return target.ActivateTarget(target.ID(boundTab)).Do(ctx)
			}))
		}
		return a, true
	}
	if a.Action == "" || a.Action == "tab_new" || a.Action == "tab_select" || a.Action == "tab_close" || a.Action == "resize" || isLiveInputAction(a.Action) {
		return a, true
	}
	if blankTab := sc.unownedBlankTab(state, callerSession); blankTab != "" {
		if sc.tabID != blankTab {
			sc.stopStream()
			sc.setTabID(blankTab)
			_ = sc.withTab(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
				return target.ActivateTarget(target.ID(blankTab)).Do(ctx)
			}))
		}
		if a.Action != "snapshot" && a.Action != "screenshot" && a.Action != "diagnostics" {
			sc.bindCallerTab(callerSession, blankTab)
		}
		return a, true
	}
	if a.Action == "navigate" {
		// Existing tabs are non-blank or owned by other sessions: open a new
		// tab in the running Chrome window so the conversation reuses the
		// logged-in profile without overwriting another session's page.
		a.Action = "tab_new"
		return a, true
	}
	if sharedTab := sc.sharedWindowTab(state); sharedTab != "" {
		if sc.tabID != sharedTab {
			sc.stopStream()
			sc.setTabID(sharedTab)
			_ = sc.withTab(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
				return target.ActivateTarget(target.ID(sharedTab)).Do(ctx)
			}))
		}
		return a, true
	}
	if !agent {
		return a, true
	}
	return a, false
}

func (sc *scope) perform(ctx context.Context, a Action) (map[string]any, error) {
	return sc.performInDir(ctx, sc.directory, a)
}

func (sc *scope) performInDir(ctx context.Context, callerDir string, a Action) (map[string]any, error) {
	if a.Async && a.Action != "tab_new" {
		return nil, sc.startNavigation(ctx, a)
	}
	if a.Action == "stop_loading" {
		return nil, sc.stopNavigation(ctx)
	}
	if a.Action == "context" || a.Action == "copy" || a.Action == "paste" {
		return sc.clipboard(ctx, a)
	}
	if a.Action == "upload_cancel" {
		return nil, sc.workflowAction(ctx, a)
	}
	if a.Action == "wheel" {
		return sc.wheel(ctx, a)
	}
	if a.Action == "zoom" {
		return sc.zoom(ctx, a)
	}
	if releasesPointer(a.Action) {
		sc.dropPointer(ctx)
	}
	var task chromedp.Action
	switch a.Action {
	case "focus":
		return nil, sc.focusWindow(ctx)
	case "pointer":
		_, err := sc.pointer(ctx, a)
		return nil, err
	case "resize":
		if !sc.fullPage || sc.window {
			return nil, sc.withTab(ctx)
		}
		height, err := sc.contentHeight(ctx)
		if err != nil {
			return nil, err
		}
		if height != sc.height {
			sc.height = height
			sc.stopStream()
		}
		return nil, sc.withTab(ctx)
	case "viewport_reset":
		// Only Chrome Link emulates a viewport it can restore; Hoxi-owned
		// browsers always follow their own size.
		return nil, nil
	case "zoom_reset":
		return nil, sc.withTab(ctx, emulation.SetPageScaleFactor(1))
	case "navigate":
		if err := sc.performNavigate(ctx, a); err != nil {
			return nil, err
		}
		return sc.applyPostActionWait(ctx, a, nil, false)
	case "back", "forward", "reload":
		if err := sc.performReloadOrHistory(ctx, a); err != nil {
			return nil, err
		}
		return sc.applyPostActionWait(ctx, a, nil, false)
	case "batch":
		return sc.performBatch(ctx, callerDir, a)
	case "click":
		extra, err := sc.performClick(ctx, a)
		if err != nil {
			return nil, err
		}
		return sc.applyPostActionWait(ctx, a, extra, true)
	case "hover":
		return sc.performHover(ctx, a)
	case "drag":
		return nil, sc.performDrag(ctx, a)
	case "dialog":
		return sc.performDialog(ctx, a)
	case "upload":
		return sc.performUpload(ctx, callerDir, a)
	case "type":
		return sc.performType(ctx, a)
	case "select":
		return sc.performSelect(ctx, a)
	case "wait":
		return sc.performWait(ctx, a)
	case "locate":
		loc, err := sc.performLocate(ctx, a.Target, a.Refine)
		if err != nil {
			return nil, err
		}
		return map[string]any{"located": loc}, nil
	case "network":
		return sc.performNetworkAction(ctx, callerDir, a)
	case "downloads":
		return sc.performDownloads(ctx, a)
	case "diagnostics":
		return sc.performDiagnostics(), nil
	case "key":
		var err error
		task, err = keyAction(a.Key)
		if err != nil {
			return nil, err
		}
	case "scroll":
		return nil, sc.performScroll(ctx, a)
	case "screenshot":
		if a.Region != nil {
			img, clamped, err := sc.captureRegion(ctx, *a.Region)
			if err != nil {
				return nil, err
			}
			return map[string]any{"image": img, "region": clamped}, nil
		}
		return sc.performScreenshot(ctx, a.Annotate)
	case "snapshot":
		return sc.performSnapshotAction(ctx, a)
	case "evaluate":
		return sc.performEvaluateAction(ctx, callerDir, a)
	case "tab_new":
		u := strings.TrimSpace(a.URL)
		prevTab := sc.tabID
		createReq := target.CreateTarget("about:blank")
		if sc.browserContextID != "" {
			createReq = createReq.WithBrowserContextID(sc.browserContextID)
		}
		id, err := createReq.Do(cdp.WithExecutor(ctx, chromedp.FromContext(sc.browser).Browser))
		var extra map[string]any
		if err == nil {
			sc.stopStream()
			sc.setTabID(string(id))
			controlled := sc.noteNewActivityTab(sc.tabID)
			activate := chromedp.ActionFunc(func(ctx context.Context) error {
				return target.ActivateTarget(id).Do(ctx)
			})
			err = sc.withTab(ctx, activate)
			if err == nil && controlled {
				sc.showOutline()
			}
			if err == nil && u != "" && u != "about:blank" {
				if a.Async {
					err = sc.startNavigation(ctx, Action{Action: "navigate", URL: u})
				} else {
					err = sc.performNavigate(ctx, Action{Action: "navigate", URL: u, WaitUntil: a.WaitUntil, TimeoutMs: a.TimeoutMs})
					if err == nil {
						extra, err = sc.applyPostActionWait(ctx, a, nil, false)
					}
				}
			}
			if err != nil && prevTab != "" && prevTab != string(id) && !sc.controlPending() {
				sc.cleanupFailedNewTab(id, prevTab)
			}
		}
		return extra, err
	case "tab_select", "tab_close":
		state, err := sc.state(ctx)
		if err != nil {
			return nil, err
		}
		found := false
		for _, tab := range state.Tabs {
			if tab.ID == a.TabID {
				found = true
			}
		}
		if !found {
			return nil, errors.New("tab does not belong to this browser")
		}
		if a.Action == "tab_select" {
			if sc.tabID != a.TabID {
				sc.stopStream()
			}
			sc.setTabID(a.TabID)
			return nil, sc.withTab(ctx, chromedp.ActionFunc(func(ctx context.Context) error { return target.ActivateTarget(target.ID(a.TabID)).Do(ctx) }))
		}
		executor := cdp.WithExecutor(ctx, chromedp.FromContext(sc.browser).Browser)
		if len(state.Tabs) == 1 {
			sc.stopStream()
			// Keep Chrome and the scope usable when its last page is closed.
			createReq := target.CreateTarget("about:blank")
			if sc.browserContextID != "" {
				createReq = createReq.WithBrowserContextID(sc.browserContextID)
			}
			id, err := createReq.Do(executor)
			if err != nil {
				return nil, err
			}
			sc.setTabID(string(id))
		}
		err = target.CloseTarget(target.ID(a.TabID)).Do(executor)
		if err == nil {
			sc.releaseTab(a.TabID)
			// CloseTarget acknowledges the request before target destruction finishes.
			// Wait before returning state so the closed tab cannot be selected again.
			for {
				infos, listErr := chromedp.Targets(ctx)
				if listErr != nil {
					return nil, listErr
				}
				live := false
				for _, info := range infos {
					if string(info.TargetID) == a.TabID {
						live = true
					}
				}
				if !live {
					break
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(10 * time.Millisecond):
				}
			}
		}
		return nil, err
	default:
		return nil, errors.New("unsupported action")
	}
	return nil, sc.withTab(ctx, task)
}

func (sc *scope) cleanupFailedNewTab(id target.ID, prevTab string) {
	if sc.browser == nil || sc.browser.Err() != nil {
		return
	}
	cleanCtx, cancel := context.WithTimeout(sc.browser, 2*time.Second)
	defer cancel()
	exec := cdp.WithExecutor(cleanCtx, chromedp.FromContext(sc.browser).Browser)
	if err := target.CloseTarget(id).Do(exec); err != nil {
		return
	}
	sc.releaseTab(string(id))
	for i := 0; i < 20; i++ {
		infos, err := chromedp.Targets(cleanCtx)
		if err != nil {
			break
		}
		stillOpen := false
		for _, info := range infos {
			if info.TargetID == id {
				stillOpen = true
				break
			}
		}
		if !stillOpen {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	sc.setTabID(prevTab)
	_ = sc.withTab(cleanCtx, chromedp.ActionFunc(func(ctx context.Context) error {
		return target.ActivateTarget(target.ID(prevTab)).Do(ctx)
	}))
}

func (sc *scope) releaseTab(id string) {
	sc.forgetActivityTab(id)
	if n := sc.navigations[id]; n != nil {
		n.stop()
		delete(sc.navigations, id)
	}
	delete(sc.frameContexts, id)
	if sc.stream != nil && sc.stream.frame.TabID == id {
		sc.stopStream()
	}
	// The initial page shares the root browser context. Dropping that page must
	// not cancel Chrome; only attached child contexts have entries in this map.
	if cancel := sc.tabCancels[id]; cancel != nil {
		cancel()
		delete(sc.tabCancels, id)
	}
	delete(sc.tabs, id)
	sc.tabMu.Lock()
	delete(sc.tabOwners, id)
	delete(sc.retiredTabs, id)
	delete(sc.recentPopups, id)
	for opener, child := range sc.recentPopups {
		if child == id {
			delete(sc.recentPopups, opener)
		}
	}
	for k, tabID := range sc.sessionTabs {
		if tabID == id {
			delete(sc.sessionTabs, k)
		}
	}
	sc.tabMu.Unlock()
	delete(sc.viewports, id)
	delete(sc.pendingViewportReset, id)
	delete(sc.diagnostics, id)
	sc.deleteLastSnapshot(id)
	sc.clearSnapshotRefs(id)
	if sc.workflows != nil {
		sc.workflows.mu.Lock()
		delete(sc.workflows.uploads, id)
		delete(sc.workflows.dialogs, id)
		delete(sc.workflows.tabs, id)
		for frameID, ownerTab := range sc.workflows.frames {
			if ownerTab == id {
				delete(sc.workflows.frames, frameID)
			}
		}
		sc.workflows.mu.Unlock()
	}
}
