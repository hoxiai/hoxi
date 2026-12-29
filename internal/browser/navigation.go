package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

const (
	networkIdleLongPollThreshold = 3 * time.Second
	networkIdleDocThreshold      = 15 * time.Second
)

type inFlightRequest struct {
	started    time.Time
	isDocument bool
}

// Navigation is observed separately from frame delivery. A connected stream
// can display an error page, and a successfully loaded page can lose its stream.
type Navigation struct {
	Status     string `json:"status"`
	URL        string `json:"url,omitempty"`
	Error      string `json:"error,omitempty"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
	StartedAt  int64  `json:"startedAt,omitempty"`
}

type navigationTracker struct {
	mu                sync.Mutex
	state             Navigation
	frame             cdp.FrameID
	request           network.RequestID
	documentFinished  bool
	domLoaded         bool
	generation        uint64
	cancel            context.CancelFunc
	inFlight          map[network.RequestID]inFlightRequest
	lastActivity      time.Time
	longPollThreshold time.Duration
}

func navigationAction(action string) bool {
	return action == "navigate" || action == "back" || action == "forward" || action == "reload"
}

var navigationErrorCode = regexp.MustCompile(`\bnet::ERR_[A-Z0-9_]{1,80}\b`)

func (n *navigationTracker) snapshot() *Navigation {
	n.mu.Lock()
	defer n.mu.Unlock()
	copy := n.state
	return &copy
}

func (n *navigationTracker) begin(url string, cancel context.CancelFunc) uint64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.cancel != nil {
		n.cancel()
	}
	n.cancel = cancel
	n.generation++
	n.state = Navigation{Status: "loading", URL: url, StartedAt: time.Now().UnixMilli()}
	n.request, n.documentFinished = "", false
	return n.generation
}

func navigationError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "navigation_timeout"
	}
	if err == nil {
		return ""
	}
	// CDP errors can contain URLs or page-controlled text. Expose only the
	// Chromium network error code or a fixed error label.
	if code := navigationErrorCode.FindString(err.Error()); code != "" {
		return code
	}
	return "navigation_failed"
}

func (n *navigationTracker) finish(generation uint64, err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.generation != generation || n.state.Status == "stopped" {
		return
	}
	if err != nil {
		n.state.Status, n.state.Error = "failed", navigationError(err)
	} else if n.state.Status != "failed" {
		n.state.Status = "ready"
		if n.state.HTTPStatus >= 400 {
			n.state.Status = "failed"
		}
	}
}

func (n *navigationTracker) stop() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.cancel != nil {
		n.cancel()
		n.cancel = nil
	}
	n.generation++
	n.state.Status, n.state.Error = "stopped", ""
}

func (n *navigationTracker) receive(raw any) {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := time.Now()
	switch event := raw.(type) {
	case *page.EventFrameStartedNavigating:
		if event.FrameID != n.frame {
			return
		}
		if n.state.Status != "loading" {
			n.generation++
			n.state = Navigation{Status: "loading", StartedAt: now.UnixMilli()}
		}
		n.state.URL = event.URL
		n.request, n.documentFinished, n.domLoaded = "", false, false
		clear(n.inFlight)
		n.lastActivity = now
	case *page.EventFrameNavigated:
		if event.Frame.ParentID == "" {
			n.frame = event.Frame.ID
			if !strings.HasPrefix(event.Frame.URL, "chrome-error:") {
				n.state.URL = event.Frame.URL
			}
			n.lastActivity = now
		}
	case *network.EventRequestWillBeSent:
		reqURL := ""
		if event.Request != nil {
			reqURL = event.Request.URL
		}
		if !isNonBlockingNetworkIdleRequest(event.Type, reqURL) {
			if n.inFlight == nil {
				n.inFlight = make(map[network.RequestID]inFlightRequest)
			}
			if len(n.inFlight) >= 256 {
				clear(n.inFlight)
			}
			n.inFlight[event.RequestID] = inFlightRequest{
				started:    now,
				isDocument: event.Type == network.ResourceTypeDocument,
			}
			n.lastActivity = now
		}
		if event.FrameID == n.frame && event.Type == network.ResourceTypeDocument {
			n.request = event.RequestID
			if event.Request != nil {
				n.state.URL = event.Request.URL
			}
		}
	case *network.EventResponseReceived:
		if event.RequestID == n.request && event.Type == network.ResourceTypeDocument && event.Response != nil {
			n.state.HTTPStatus = int(event.Response.Status)
		}
		if _, tracked := n.inFlight[event.RequestID]; tracked {
			if event.Response != nil && isStreamingNetworkResponse(event.Response) {
				delete(n.inFlight, event.RequestID)
			} else {
				n.lastActivity = now
			}
		}
	case *network.EventLoadingFailed:
		if _, tracked := n.inFlight[event.RequestID]; tracked {
			delete(n.inFlight, event.RequestID)
			n.lastActivity = now
		}
		if event.RequestID != n.request || n.state.Status == "stopped" {
			return
		}
		n.state.Status = "failed"
		n.state.Error = navigationError(errors.New(event.ErrorText))
	case *network.EventLoadingFinished:
		if _, tracked := n.inFlight[event.RequestID]; tracked {
			delete(n.inFlight, event.RequestID)
			n.lastActivity = now
		}
		if event.RequestID == n.request {
			n.documentFinished = true
		}
	case *page.EventDomContentEventFired:
		n.domLoaded = true
		n.lastActivity = now
	case *page.EventLoadEventFired:
		n.domLoaded = true
		n.lastActivity = now
		if n.documentFinished && n.state.Status == "loading" {
			n.state.Status = "ready"
			if n.state.HTTPStatus >= 400 {
				n.state.Status = "failed"
			}
		}
	}
}

func (n *navigationTracker) domReadySince(gen uint64) bool {
	if n == nil {
		return true
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.generation != gen {
		return n.domLoaded || n.state.Status == "ready" || n.state.Status == "failed"
	}
	return n.domLoaded
}

var nonBlockingIdleHostSuffixes = []string{
	"mmstat.com",
	"arms-retcode.aliyuncs.com",
	"retcode.aliyuncs.com",
	"google-analytics.com",
	"googletagmanager.com",
	"doubleclick.net",
	"googlesyndication.com",
	"hm.baidu.com",
	"cnzz.com",
	"umeng.com",
	"sentry.io",
	"browser-intake-datadoghq.com",
	"segment.io",
	"mixpanel.com",
	"amplitude.com",
	"hotjar.com",
	"clarity.ms",
	"log.1688.com",
	"fourier.alibaba.com",
	"fourier.taobao.com",
	"acjs.aliyun.com",
	"ynuf.aliapp.org",
}

var nonBlockingIdlePathSegments = map[string]bool{
	"heartbeat":    true,
	"keepalive":    true,
	"keep-alive":   true,
	"beacon":       true,
	"retcode":      true,
	"longpoll":     true,
	"long-poll":    true,
	"long_poll":    true,
	"telemetry":    true,
	"alilog":       true,
	"analytics":    true,
	"ping":         true,
	"comet":        true,
	"eventsource":  true,
	"event-stream": true,
	"sse":          true,
}

func isNonBlockingNetworkIdleRequest(resType network.ResourceType, rawURL string) bool {
	switch resType {
	case network.ResourceTypeWebSocket,
		network.ResourceTypeEventSource,
		network.ResourceTypePing,
		network.ResourceTypeCSPViolationReport,
		network.ResourceTypeMedia:
		return true
	}
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u == nil {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u.Hostname()), "."))
	for _, suffix := range nonBlockingIdleHostSuffixes {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	for _, seg := range strings.Split(strings.ToLower(u.Path), "/") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		if nonBlockingIdlePathSegments[seg] {
			return true
		}
		if dot := strings.LastIndexByte(seg, '.'); dot > 0 && nonBlockingIdlePathSegments[seg[:dot]] {
			return true
		}
	}
	return false
}

func isStreamingNetworkResponse(resp *network.Response) bool {
	if resp == nil {
		return false
	}
	if resp.Status == 101 {
		return true
	}
	mimeType := strings.ToLower(strings.TrimSpace(resp.MimeType))
	return strings.HasPrefix(mimeType, "text/event-stream") ||
		strings.HasPrefix(mimeType, "application/x-ndjson")
}

func (n *navigationTracker) isNetworkIdle(quiet time.Duration) bool {
	if n == nil {
		return true
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	now := time.Now()
	longPollLimit := n.longPollThreshold
	if longPollLimit <= 0 {
		longPollLimit = networkIdleLongPollThreshold
	}
	active := 0
	for id, req := range n.inFlight {
		limit := longPollLimit
		if req.isDocument {
			limit = networkIdleDocThreshold
		}
		// Streaming or long-polling HTTP requests open beyond threshold should not block networkidle.
		if now.Sub(req.started) > limit {
			delete(n.inFlight, id)
			continue
		}
		active++
	}
	if active > 0 {
		return false
	}
	return n.lastActivity.IsZero() || now.Sub(n.lastActivity) >= quiet
}

// Called only under the scope gate; callbacks touch their own tracker mutex.
func (sc *scope) trackNavigation(tab context.Context, id string) {
	if sc.navigations == nil {
		sc.navigations = make(map[string]*navigationTracker)
	}
	if sc.frameContexts == nil {
		sc.frameContexts = make(map[string]*frameContextTracker)
	}
	if sc.navigations[id] != nil {
		return
	}
	n := &navigationTracker{
		frame:    cdp.FrameID(id),
		state:    Navigation{Status: "ready"},
		inFlight: make(map[network.RequestID]inFlightRequest),
	}
	sc.navigations[id] = n
	chromedp.ListenTarget(tab, n.receive)
	ft := newFrameContextTracker()
	sc.frameContexts[id] = ft
	chromedp.ListenTarget(tab, ft.receive)
	if sc.window {
		chromedp.ListenTarget(tab, func(ev any) { sc.observeActivityDialog(id, ev) })
	}
	sc.trackWorkflows(tab, id)
	sc.trackDiagnostics(tab, id)
}

// Only explicit UI async navigation uses a background job. Agent tools and
// legacy callers keep their existing wait-until-loaded response contract.
func (sc *scope) startNavigation(ctx context.Context, a Action) error {
	if err := sc.withTab(ctx); err != nil {
		return err
	}
	sc.dropPointer(ctx)
	tab := sc.tabs[sc.tabID]
	n := sc.navigations[sc.tabID]
	op, cancel := context.WithTimeout(tab, 30*time.Second)
	url := a.URL
	if url == "" {
		url = n.snapshot().URL
	}
	generation := n.begin(url, cancel)
	var task chromedp.Action
	switch a.Action {
	case "navigate":
		task = chromedp.Navigate(a.URL)
	case "back":
		task = chromedp.NavigateBack()
	case "forward":
		task = chromedp.NavigateForward()
	case "reload":
		task = chromedp.Reload()
	}
	go func() {
		defer cancel()
		n.finish(generation, chromedp.Run(op, task))
	}()
	return nil
}

func (sc *scope) stopNavigation(ctx context.Context) error {
	if n := sc.navigations[sc.tabID]; n != nil {
		n.stop()
	}
	return sc.withTab(ctx, page.StopLoading())
}

func resolveNavTimeout(ctx context.Context, timeoutMs int, defaultDur time.Duration) time.Duration {
	timeout := defaultDur
	if timeoutMs > 0 {
		timeout = time.Duration(timeoutMs) * time.Millisecond
		if timeout < 500*time.Millisecond {
			timeout = 500 * time.Millisecond
		}
		if timeout > 30*time.Second {
			timeout = 30 * time.Second
		}
	}
	if deadline, ok := ctx.Deadline(); ok {
		rem := time.Until(deadline) - agentNavStateReserve
		if rem < agentNavMinWait {
			rem = agentNavMinWait
		}
		if rem < timeout {
			timeout = rem
		}
	}
	return timeout
}

func (sc *scope) waitDOMContentLoaded(ctx context.Context, n *navigationTracker, prevGen uint64, prevURL string, budget time.Duration) error {
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		if n != nil && n.domReadySince(prevGen) {
			if st := n.snapshot(); st.Status == "failed" {
				if st.Error != "" {
					return errors.New(st.Error)
				}
				return errors.New("navigation failed")
			}
			return nil
		}
		if n == nil {
			var ready string
			if err := sc.withTab(ctx, chromedp.Evaluate(`document.readyState`, &ready)); err == nil && (ready == "interactive" || ready == "complete") {
				return nil
			}
		}
		timer := time.NewTimer(60 * time.Millisecond)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
	if n != nil {
		if st := n.snapshot(); st.Status == "failed" {
			if st.Error != "" {
				return errors.New(st.Error)
			}
			return errors.New("navigation failed")
		}
	}
	var curURL string
	if sc != nil && sc.browser != nil {
		if st, err := sc.state(ctx); err == nil {
			curURL = strings.TrimSpace(st.URL)
		}
	}
	if curURL == "" && n != nil {
		curURL = strings.TrimSpace(n.snapshot().URL)
	}
	prevURL = strings.TrimSpace(prevURL)
	if curURL == "" || isBlankTabURL(curURL) || strings.HasPrefix(strings.ToLower(curURL), "chrome-error:") || (prevURL != "" && curURL == prevURL) {
		return context.DeadlineExceeded
	}
	return nil
}

func (sc *scope) waitNavNetworkIdle(ctx context.Context, budget time.Duration) {
	idleDeadline := time.Now().Add(budget)
	for time.Now().Before(idleDeadline) {
		if n := sc.navigations[sc.tabID]; n == nil || n.isNetworkIdle(networkIdleQuietDelay) {
			break
		}
		timer := time.NewTimer(80 * time.Millisecond)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return
		}
	}
}

func (sc *scope) performReloadOrHistory(ctx context.Context, a Action) error {
	sc.clearSnapshotRefs(sc.tabID)
	waitUntil := strings.ToLower(strings.TrimSpace(a.WaitUntil))
	if waitUntil == "domcontentloaded" && a.Action == "reload" {
		if err := sc.withTab(ctx); err != nil {
			return err
		}
		n := sc.navigations[sc.tabID]
		var prevGen uint64
		if n != nil {
			n.mu.Lock()
			prevGen = n.generation
			n.domLoaded = false
			n.mu.Unlock()
		}
		var prevURL string
		if before, bErr := sc.state(ctx); bErr == nil {
			prevURL = strings.TrimSpace(before.URL)
		}
		if prevURL == "" && n != nil {
			prevURL = strings.TrimSpace(n.snapshot().URL)
		}
		if err := sc.withTab(ctx, page.Reload()); err != nil {
			return err
		}
		return sc.waitDOMContentLoaded(ctx, n, prevGen, prevURL, resolveNavTimeout(ctx, a.TimeoutMs, 10*time.Second))
	}
	var task chromedp.Action
	switch a.Action {
	case "back":
		task = chromedp.NavigateBack()
	case "forward":
		task = chromedp.NavigateForward()
	default:
		task = chromedp.Reload()
	}
	navCtx, navCancel := context.WithTimeout(ctx, resolveNavTimeout(ctx, a.TimeoutMs, agentNavMaxWait))
	err := sc.withTab(navCtx, task)
	navCancel()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !isStoreNavRecoverableErr(err) {
			return err
		}
		st, sErr := sc.state(ctx)
		curURL := strings.TrimSpace(st.URL)
		if sErr != nil || isBlankTabURL(curURL) || strings.HasPrefix(strings.ToLower(curURL), "chrome-error:") {
			return err
		}
	}
	if waitUntil == "networkidle" {
		sc.waitNavNetworkIdle(ctx, resolveNavTimeout(ctx, a.TimeoutMs, 8*time.Second))
	}
	return nil
}

func (sc *scope) applyPostActionWait(ctx context.Context, a Action, extra map[string]any, isClick bool) (map[string]any, error) {
	hiddenText := strings.TrimSpace(a.WaitForHiddenText)
	waitSel := strings.TrimSpace(a.WaitForSelector)
	if hiddenText == "" && waitSel == "" {
		return extra, nil
	}
	postWait, err := sc.waitPostActionReady(ctx, hiddenText, waitSel, a.TimeoutMs, isClick)
	if err != nil {
		return nil, err
	}
	if postWait == nil {
		return extra, nil
	}
	if extra == nil {
		extra = map[string]any{}
	}
	extra["postWait"] = postWait
	return extra, nil
}

func (sc *scope) waitPostActionReady(ctx context.Context, hiddenText, waitSel string, timeoutMs int, isClick bool) (map[string]any, error) {
	start := time.Now()
	budget := 5 * time.Second
	if timeoutMs > 0 {
		budget = time.Duration(timeoutMs) * time.Millisecond
		if budget < 100*time.Millisecond {
			budget = 100 * time.Millisecond
		}
		if budget > 30*time.Second {
			budget = 30 * time.Second
		}
	}
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline) - agentNavStateReserve; rem > 0 && rem < budget {
			if rem < 300*time.Millisecond {
				rem = 300 * time.Millisecond
			}
			budget = rem
		}
	}
	deadline := start.Add(budget)

	var target snapshotTarget
	if waitSel != "" {
		var err error
		target, err = sc.resolveTarget(sc.tabID, waitSel)
		if err != nil {
			return nil, err
		}
	}

	// After a SPA click, wait one short frame before checking waitForHiddenText-only
	// so newly mounted loading skeletons are observed before settling.
	if isClick && hiddenText != "" && waitSel == "" {
		settle := time.NewTimer(100 * time.Millisecond)
		select {
		case <-settle.C:
		case <-ctx.Done():
			settle.Stop()
			return nil, ctx.Err()
		}
	}

	for {
		if sc.manual || sc.controlPending() {
			return map[string]any{"matched": false, "interrupted": true, "waitedMs": int(time.Since(start).Milliseconds())}, nil
		}
		if sc.workflows != nil && sc.tabID != "" {
			if wf := sc.workflows.snapshot(sc.tabID); wf.Dialog != nil {
				return map[string]any{"matched": false, "interrupted": true, "waitedMs": int(time.Since(start).Milliseconds())}, nil
			}
		}

		ready := true
		if hiddenText != "" {
			needleJSON, _ := json.Marshal(hiddenText)
			expr := checkTextPresenceJS + "(" + string(needleJSON) + ")"
			found, err := sc.evalBoolAnyFrame(ctx, expr)
			if err != nil {
				if isTransientNavigationCDPError(err) && time.Now().Before(deadline) {
					ready = false
				} else {
					return nil, err
				}
			} else if found {
				ready = false
			}
		}
		if ready && waitSel != "" {
			var visible bool
			var err error
			if target.BackendNodeID != 0 {
				err = sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
					_, visible = probeBackendDOMNode(tctx, target.BackendNodeID)
					return nil
				}))
			} else {
				optsJSON, _ := json.Marshal(map[string]any{
					"refKey":     target.RefKey,
					"selector":   target.Selector,
					"shadowPath": target.ShadowPath,
				})
				expr := checkSelectorPresenceJS + "(" + string(optsJSON) + ")"
				var probe struct {
					Visible bool   `json:"visible"`
					Invalid string `json:"invalid"`
				}
				err = sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
					return sc.evalInFrameJSON(tctx, target.FrameID, expr, &probe)
				}))
				if err == nil && probe.Invalid != "" {
					return nil, actionConflictError{msg: fmt.Sprintf("invalid waitForSelector %q (%s); use a valid CSS selector, :has-text(\"...\"), or a @eN ref from snapshot", waitSel, probe.Invalid)}
				}
				visible = probe.Visible
			}
			if err != nil {
				var conflictErr actionConflictError
				if errors.As(err, &conflictErr) {
					return nil, err
				}
				if isTransientNavigationCDPError(err) && time.Now().Before(deadline) {
					ready = false
				} else {
					return nil, err
				}
			} else if !visible {
				ready = false
			}
		}

		if ready {
			return map[string]any{"matched": true, "waitedMs": int(time.Since(start).Milliseconds())}, nil
		}
		if time.Now().After(deadline) {
			return map[string]any{"matched": false, "waitedMs": int(time.Since(start).Milliseconds())}, nil
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
	}
}
