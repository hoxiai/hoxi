package browser

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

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
	mu               sync.Mutex
	state            Navigation
	frame            cdp.FrameID
	request          network.RequestID
	documentFinished bool
	domLoaded        bool
	generation       uint64
	cancel           context.CancelFunc
	inFlight         map[network.RequestID]time.Time
	lastActivity     time.Time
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
		if event.Type != network.ResourceTypeWebSocket && event.Type != network.ResourceTypeEventSource {
			if n.inFlight == nil {
				n.inFlight = make(map[network.RequestID]time.Time)
			}
			if len(n.inFlight) >= 256 {
				clear(n.inFlight)
			}
			n.inFlight[event.RequestID] = now
			n.lastActivity = now
		}
		if event.FrameID == n.frame && event.Type == network.ResourceTypeDocument {
			n.request = event.RequestID
			n.state.URL = event.Request.URL
		}
	case *network.EventResponseReceived:
		if event.RequestID == n.request && event.Type == network.ResourceTypeDocument {
			n.state.HTTPStatus = int(event.Response.Status)
		}
		n.lastActivity = now
	case *network.EventLoadingFailed:
		delete(n.inFlight, event.RequestID)
		n.lastActivity = now
		if event.RequestID != n.request || n.state.Status == "stopped" {
			return
		}
		n.state.Status = "failed"
		n.state.Error = navigationError(errors.New(event.ErrorText))
	case *network.EventLoadingFinished:
		delete(n.inFlight, event.RequestID)
		n.lastActivity = now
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

func (n *navigationTracker) isNetworkIdle(quiet time.Duration) bool {
	if n == nil {
		return true
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	now := time.Now()
	active := 0
	for id, started := range n.inFlight {
		// Stale or streaming HTTP requests older than 15s should not block networkidle forever.
		if now.Sub(started) > 15*time.Second {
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
	if sc.navigations[id] != nil {
		return
	}
	n := &navigationTracker{
		frame:    cdp.FrameID(id),
		state:    Navigation{Status: "ready"},
		inFlight: make(map[network.RequestID]time.Time),
	}
	sc.navigations[id] = n
	chromedp.ListenTarget(tab, n.receive)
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
