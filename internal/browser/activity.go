package browser

import (
	"context"
	"net/url"
	"sort"
	"sync"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

type callerRequest struct {
	session string
	cancel  context.CancelFunc
	done    chan struct{}
}

func (s *Service) trackCaller(session string, cancel context.CancelFunc) (func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.forgetting[session] {
		return nil, false
	}
	if s.activeCallers == nil {
		s.activeCallers = make(map[*callerRequest]struct{})
	}
	req := &callerRequest{session, cancel, make(chan struct{})}
	s.activeCallers[req] = struct{}{}
	return func() {
		s.mu.Lock()
		delete(s.activeCallers, req)
		s.mu.Unlock()
		close(req.done)
	}, true
}

// Activity never goes to the web page, model, or tunnel. The opaque handle is
// scoped to the current browser lifetime, caller and hand-off generation.
type Activity struct {
	Handle, SessionID, Directory string
	Engine, Host, TabID          string
	Running, Manual, Pending     bool
	Waiting                      bool
	Updated                      time.Time
}

// Independent from gate: a manual takeover must be able to cancel an in-flight
// wait even while the request owns gate. Never wait for gate with mu held.
type controlActivity struct {
	mu        sync.Mutex
	reason    string // Cause of the committed manual lock, independent of HUD lifetime.
	handoffID string // Only this live workflow handoff can release the lock.
	view      Activity
	cancel    context.CancelFunc
	lost      <-chan struct{}
	stop      bool
	owner     scopeKey
	confirmed bool // A successful action returned this live tab, not a fallback.
}

func (s *Service) ControlChanges() <-chan struct{} { return s.controlChanged }

func (sc *scope) notifyControl() {
	if sc.service != nil {
		select {
		case sc.service.controlChanged <- struct{}{}:
		default:
		}
	}
}

func activityHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	return u.Hostname()
}

func (sc *scope) controlPending() bool {
	a := &sc.activity
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.view.Pending
}

// All control transitions hold activity.mu; committed changes also hold gate.
// The HUD may disappear before ownership is returned (e.g. Stop or tab close).
func (sc *scope) manualReason() string {
	a := &sc.activity
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.view.Pending {
		return "control_pending"
	}
	if !sc.manual {
		return ""
	}
	if a.reason != "" {
		return a.reason
	}
	return "user_takeover"
}

func (sc *scope) applyControl(result map[string]any) {
	reason := sc.manualReason()
	result["manual"] = reason != ""
	delete(result, "manualReason")
	if reason != "" {
		result["manualReason"] = reason
	}
}

func (sc *scope) baseState() State {
	reason := sc.manualReason()
	return State{Mode: sc.mode(), Tabs: []Tab{}, Manual: reason != "", ManualReason: reason}
}

// Called only after resolving the authenticated caller's tab, with gate held.
func (sc *scope) beginActivity(session, directory string, action Action, cancel context.CancelFunc) func() {
	if sc.extension == nil && (!sc.window || sc.browser == nil) {
		return func() {}
	}
	a := &sc.activity
	a.mu.Lock()
	if a.view.Pending {
		a.mu.Unlock()
		cancel()
		return func() {}
	}
	if a.view.SessionID != session || a.view.Directory != directory || a.view.Handle == "" ||
		(sc.extension == nil && a.view.TabID != sc.tabID) || action.Action == "tab_new" || action.Action == "tab_select" || action.Action == "tab_close" {
		a.view = Activity{Handle: requestID(), SessionID: session, Directory: directory}
	}
	if sc.extension != nil {
		a.view.Engine, a.lost = "link", sc.extension.done
	} else {
		a.view.Engine = sc.engine.name
		if c := chromedp.FromContext(sc.browser); c != nil && c.Browser != nil {
			a.lost = c.Browser.LostConnection
		}
		a.view.TabID = sc.tabID
		if n := sc.navigations[sc.tabID]; n != nil && a.view.Host == "" {
			a.view.Host = activityHost(n.snapshot().URL)
		}
	}
	switch action.Action {
	case "tab_new":
		a.view.TabID = ""
		fallthrough
	case "navigate":
		a.view.Host = activityHost(action.URL)
	case "tab_select", "tab_close":
		a.view.TabID, a.view.Host = action.TabID, ""
	}
	a.view.Running, a.view.Updated, a.cancel = true, time.Now(), cancel
	a.stop, a.confirmed = false, false
	handle, initialTab := a.view.Handle, a.view.TabID
	a.mu.Unlock()
	sc.notifyControl()
	sc.clearOutline()
	if action.Action != "screenshot" && action.Action != "tab_select" && action.Action != "tab_new" && action.Action != "tab_close" {
		sc.showOutline()
	}
	return func() {
		a.mu.Lock()
		// A failed request, destroyed target or tab_close must not advertise
		// a fallback tab. A pending takeover still has to commit under gate.
		if a.view.Handle != handle || (!a.view.Pending && (!a.confirmed || action.Action == "tab_close")) {
			if a.view.Handle == handle {
				a.view, a.cancel, a.lost = Activity{}, nil, nil
			}
			a.mu.Unlock()
			sc.clearOutline()
			sc.notifyControl()
			return
		}
		a.view.Running, a.view.Updated, a.cancel = false, time.Now(), nil
		pending := a.view.Pending
		if !pending && initialTab != "" && initialTab != a.view.TabID {
			a.view.Handle = requestID() // a click followed a popup
			a.view.Waiting = false
		}
		a.mu.Unlock()
		sc.notifyControl()
		if !pending && action.Action != "tab_close" && (sc.outline.tab == nil || navigationAction(action.Action) || action.Action == "tab_new") {
			sc.showOutline()
		}
		sc.expireOutline()
	}
}

// A slow new tab can be handed over before navigation completes. Publish
// the actual target ID immediately, but do not mark the action successful.
func (sc *scope) noteNewActivityTab(id string) bool {
	a := &sc.activity
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.view.Running && a.view.TabID == "" {
		a.view.TabID = id
		sc.notifyControl()
		return !a.view.Pending
	}
	return false
}

func (sc *scope) updateActivityTarget(tabID, raw string) {
	a := &sc.activity
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.view.Running && tabID != "" {
		a.view.TabID, a.view.Host = tabID, activityHost(raw)
		a.confirmed = true
	}
}

func (sc *scope) observeActivityDialog(tabID string, ev any) {
	var waiting bool
	switch ev.(type) {
	case *page.EventJavascriptDialogOpening:
		waiting = true
	case *page.EventJavascriptDialogClosed:
	default:
		return
	}
	a := &sc.activity
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.view.Handle != "" && a.view.TabID == tabID {
		a.view.Waiting = waiting
		sc.notifyControl()
	}
}

func (sc *scope) forgetActivityTab(id string) {
	a := &sc.activity
	a.mu.Lock()
	defer a.mu.Unlock()
	a.forgetTabLocked(sc, id)
}

// Out-of-band Chrome Link events never consume an ordered command reply or
// change a replacement connection. A badge is feedback, not a target grant.
func (sc *scope) observeLinkActivity(b *extensionBridge, reply extensionReply) {
	a := &sc.activity
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lost != b.done || a.view.Engine != "link" {
		return
	}
	if id := reply.ActiveTab; id != "" && len(id) <= 16 && a.view.Running && id != a.view.TabID {
		if a.view.TabID != "" {
			a.view.Host = ""
		}
		a.view.TabID = id
		sc.notifyControl()
	}
	a.forgetTabLocked(sc, reply.DetachedTab)
}

func (a *controlActivity) forgetTabLocked(sc *scope, id string) {
	if id != "" && a.view.TabID == id {
		if a.view.Pending {
			a.view.TabID, a.view.Host, a.view.Waiting = "", "", false
		} else {
			a.view, a.lost, a.cancel = Activity{}, nil, nil
		}
		sc.notifyControl()
	}
}

// A rejected pinned selection never reaches beginActivity. Retire only the
// caller's stale HUD target, without disturbing another caller or a takeover.
func (sc *scope) rejectActivitySelection(session, directory string) {
	a := &sc.activity
	a.mu.Lock()
	if a.view.Pending || a.view.Manual || a.view.SessionID != session || a.view.Directory != directory {
		a.mu.Unlock()
		return
	}
	a.view, a.cancel, a.lost = Activity{}, nil, nil
	a.mu.Unlock()
	sc.notifyControl()
	sc.clearOutline()
}

func (sc *scope) clearActivity(session string) {
	a := &sc.activity
	a.mu.Lock()
	defer a.mu.Unlock()
	if session != "" && a.owner.session == session {
		// Keep the manual lock; the user can return it from another inspector.
		a.owner = scopeKey{}
	}
	if a.view.Handle == "" || (session != "" && a.view.SessionID != session) {
		return
	}
	if a.cancel != nil {
		a.cancel()
	}
	a.view, a.cancel, a.lost = Activity{}, nil, nil
	sc.notifyControl()
}

// Check and commit together: a native takeover can start while the inspector
// holds gate. Manual control blocks the whole browser, but only the original
// conversation and directory may return it from the inspector.
func (sc *scope) handOff(session, directory string, manual bool) bool {
	a := &sc.activity
	a.mu.Lock()
	caller := scopeKey{directory, session}
	if a.view.Pending || (a.owner.session != "" && a.owner != caller) {
		a.mu.Unlock()
		return false
	}
	if manual {
		a.owner = caller
		if a.view.Handle != "" && (a.view.SessionID != session || a.view.Directory != directory) {
			a.view, a.lost = Activity{}, nil
			sc.notifyControl()
		}
	}
	reason := ""
	if manual {
		reason = "user_takeover"
	}
	sc.commitManualLocked(reason)
	a.mu.Unlock()
	sc.clearOutline()
	return true
}

func (sc *scope) commitManualLocked(reason string) {
	manual := reason != ""
	prevManual := sc.manual
	sc.manual = manual
	a := &sc.activity
	a.reason = reason
	a.handoffID = ""
	prevSession := a.owner.session
	if prevSession == "" {
		prevSession = a.view.SessionID
	}
	if !manual {
		a.owner = scopeKey{}
		a.view.Waiting = false
	}
	if a.view.Handle != "" {
		a.view.Manual, a.view.Pending = manual, false
		a.view.Handle, a.view.Updated = requestID(), time.Now()
		sc.notifyControl()
	}
	if prevManual && !manual && sc.service != nil && prevSession != "" {
		sc.service.notifyManualReturned(prevSession)
	}
}

func (s *Service) activityScopes() []*scope {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := make([]*scope, 0, len(s.scopes))
	for _, sc := range s.scopes {
		all = append(all, sc)
	}
	return all
}

// ControlActivities is sampled on changes and while the native control strip
// is visible. It never touches lastUsed or starts the browser/preview stream.
func (s *Service) ControlActivities() []Activity {
	s.mu.Lock()
	isBusy := s.isSessionBusy
	s.mu.Unlock()
	var list []Activity
	for _, sc := range s.activityScopes() {
		a := &sc.activity
		a.mu.Lock()
		view, lost := a.view, a.lost
		a.mu.Unlock()
		if view.Handle == "" {
			continue
		}
		select {
		case <-lost:
			continue
		default:
		}
		if !view.Pending && !view.Manual && !view.Running && time.Since(view.Updated) > 4*time.Second && (isBusy == nil || !isBusy(view.SessionID)) {
			a.mu.Lock()
			if a.view == view {
				a.view, a.lost = Activity{}, nil
			}
			a.mu.Unlock()
			continue
		}
		list = append(list, view)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Updated.After(list[j].Updated) })
	return list
}

// ControlFromDesktop is deliberately not an HTTP or agent action. Stop locks
// automation until explicit return in the inspector, without killing a shared
// process, another turn, or any user-owned Chrome tabs.
func (s *Service) ControlFromDesktop(handle, command string) bool {
	if handle == "" || (command != "take" && command != "resume" && command != "stop") {
		return false
	}
	for _, sc := range s.activityScopes() {
		a := &sc.activity
		a.mu.Lock()
		if a.view.Handle != handle || (command != "stop" && (command == "resume") != a.view.Manual) {
			a.mu.Unlock()
			continue
		}
		if a.view.Pending {
			if command != "stop" {
				a.mu.Unlock()
				return false
			}
			// Upgrade the existing handoff, with one gate waiter/commit only.
			a.stop = true
			if a.cancel != nil {
				a.cancel()
			}
			a.mu.Unlock()
			return true
		}
		select {
		case <-a.lost:
			a.mu.Unlock()
			return false
		default:
		}
		a.view.Pending = true
		a.stop = command == "stop"
		// Chrome Link has ordered replies: cancelling a call detaches the
		// extension. Takeover drains the current command; Stop interrupts it.
		if a.cancel != nil && (command == "stop" || a.view.Engine != "link") {
			a.cancel()
		}
		a.mu.Unlock()
		sc.notifyControl()
		select {
		case <-sc.ctx.Done():
			return false
		case sc.gate <- struct{}{}:
		}
		defer func() { <-sc.gate }()
		a.mu.Lock()
		if sc.closed || a.view.Handle != handle || !a.view.Pending {
			a.mu.Unlock()
			return false
		}
		a.owner = scopeKey{a.view.Directory, a.view.SessionID}
		reason := "user_takeover"
		if a.stop {
			reason = "user_stop"
		} else if command == "resume" {
			reason = ""
		}
		sc.commitManualLocked(reason)
		if a.stop {
			a.view, a.cancel, a.lost = Activity{}, nil, nil
		}
		a.mu.Unlock()
		sc.clearOutline()
		return true
	}
	return false
}
