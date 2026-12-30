package browser

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// HostEvalResult holds the JSON string returned by evaluating a trusted,
// host-owned script inside a browser tab or child frame.
type HostEvalResult struct {
	TabID   string `json:"tabId"`
	TabURL  string `json:"tabUrl"`
	FrameID string `json:"frameId,omitempty"`
	Value   string `json:"value"`
}

func (s *Service) resolveHostScope(sessionID, directory, storeID string) *scope {
	sessionID = strings.TrimSpace(sessionID)
	directory = strings.TrimSpace(directory)
	storeID = strings.TrimSpace(storeID)
	// HTTP scopes are keyed by real path even without a session resolver.
	// Resolve aliases (e.g. /var -> /private/var) before taking the lock.
	if directory != "" {
		if cleanDir, err := filepath.EvalSymlinks(filepath.Clean(directory)); err == nil {
			directory = cleanDir
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}

	resolvedSession := sessionID
	if resolvedSession == "" && storeID != "" && sessionPattern.MatchString("workstore_"+storeID) {
		resolvedSession = "workstore_" + storeID
	}
	if resolvedSession != "" && s.resolveSession != nil && directory != "" {
		if st, statErr := os.Stat(directory); statErr == nil && st.IsDir() {
			if next, rErr := s.resolveSession(resolvedSession, directory); rErr == nil && sessionPattern.MatchString(next) {
				resolvedSession = next
			}
		}
	}

	compatible := func(sc *scope, requireStore bool) bool {
		if sc == nil || sc.background && (sc.sessionID != resolvedSession || sc.directory != directory) {
			return false
		}
		// Never wait for a scope gate under s.mu. A busy exact scope will be
		// checked under its gate by the caller, not replaced by a different one.
		select {
		case sc.gate <- struct{}{}:
			defer func() { <-sc.gate }()
		default:
			return !requireStore && sc.sessionID == resolvedSession && sc.directory == directory
		}
		if sc.closed || requireStore && sc.env.StoreID != storeID {
			return false
		}
		liveBrowser := sc.browser != nil && sc.browser.Err() == nil
		liveExt := sc.extension != nil && !sc.extension.isDisconnected()
		if !liveBrowser && !liveExt {
			return false
		}
		if storeID != "" && sc.env.StoreID != "" && sc.env.StoreID != storeID {
			return false
		}
		return true
	}

	if resolvedSession != "" && directory != "" {
		key := scopeKey{directory: directory, session: resolvedSession}
		exact := s.scopes[key]
		if compatible(exact, false) {
			return exact
		}
		if exact != nil && exact.background {
			return nil
		}
		// An idle/closed background session may never borrow a shared window.
		if path, err := backgroundMarker(s.profileRoot, key); err != nil {
			return nil
		} else if path != "" {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				return nil
			}
		}
	}

	unified := resolvedSession
	profKey := ""
	if s.resolveProfile != nil && resolvedSession != "" {
		if profKey = strings.TrimSpace(s.resolveProfile(resolvedSession, directory)); profKey != "" {
			if !(profKey == "default" && s.effectiveDefaultModeLocked() != DefaultModeWindow) && sessionPattern.MatchString("workstore_"+profKey) {
				unified = "workstore_" + profKey
			}
		}
	}

	for k, sc := range s.scopes {
		if !compatible(sc, false) {
			continue
		}
		if unified != "" && k.session == unified {
			return sc
		}
		if sessionID != "" && k.session == sessionID {
			return sc
		}
	}

	// An explicit Work scope already identifies its app and store. A
	// store-only fallback could select a tab owned by another app.
	if strings.HasPrefix(sessionID, "workstore_") || strings.HasPrefix(profKey, "v2_") {
		return nil
	}
	if storeID != "" {
		for _, sc := range s.scopes {
			if compatible(sc, true) {
				return sc
			}
		}
	}

	// Only match workstore_default when the resolved profile explicitly maps to "default".
	if profKey == "default" || sessionID == "workstore_default" {
		for k, sc := range s.scopes {
			if compatible(sc, false) && k.session == "workstore_default" {
				return sc
			}
		}
	}
	return nil
}

func (sc *scope) ensurePageTabContext(ctx context.Context, tabID string) (context.Context, error) {
	if tabID == "" {
		return nil, errors.New("empty tab id")
	}
	if existing := sc.tabs[tabID]; existing != nil {
		return existing, nil
	}
	tab, cancel := chromedp.NewContext(sc.browser, chromedp.WithTargetID(target.ID(tabID)))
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
			return nil, err
		}
	case <-ctx.Done():
		cancel()
		<-done
		return nil, ctx.Err()
	}
	sc.tabs[tabID] = tab
	sc.trackNavigation(tab, tabID)
	sc.tabCancels[tabID] = cancel
	sc.viewports[tabID] = sc.viewport()
	return tab, nil
}

func parseExtensionState(res map[string]any, manual bool) State {
	urlStr, _ := res["url"].(string)
	titleStr, _ := res["title"].(string)
	tabID, _ := res["tabID"].(string)
	var tabs []Tab
	if rawTabs, ok := res["tabs"].([]any); ok {
		for _, item := range rawTabs {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			id, _ := m["id"].(string)
			tURL, _ := m["url"].(string)
			tTitle, _ := m["title"].(string)
			if id == "" && tURL == "" && tTitle == "" {
				continue
			}
			tabs = append(tabs, Tab{ID: id, Title: tTitle, URL: tURL})
		}
	}
	if len(tabs) == 0 && (tabID != "" || urlStr != "" || titleStr != "") {
		tabs = []Tab{{ID: tabID, Title: titleStr, URL: urlStr}}
	}
	return State{
		Mode:   "chrome",
		Manual: manual,
		URL:    urlStr,
		Title:  titleStr,
		TabID:  tabID,
		Tabs:   tabs,
	}
}

// EvaluateHostScript executes a server-owned synchronous JS expression on the
// store's isolated browser (both Hoxi-managed Chrome and Chrome Link extension),
// without exposing arbitrary UI evaluate privileges or blocking on manual takeover.
func (s *Service) EvaluateHostScript(
	ctx context.Context,
	sessionID, directory, storeID, expression string,
	scanAllTabs bool,
) ([]HostEvalResult, State, error) {
	return s.EvaluateHostScriptFiltered(ctx, sessionID, directory, storeID, expression, scanAllTabs, nil)
}

// EvaluateHostScriptFiltered is like EvaluateHostScript but restricts JavaScript
// evaluation to tabs accepted by tabFilter (when non-nil), while still returning
// the live State for server-side tab/login classification.
func (s *Service) EvaluateHostScriptFiltered(
	ctx context.Context,
	sessionID, directory, storeID, expression string,
	scanAllTabs bool,
	tabFilter func(Tab) bool,
) ([]HostEvalResult, State, error) {
	if strings.TrimSpace(expression) == "" {
		return nil, emptyState(), errors.New("empty host script")
	}
	sc := s.resolveHostScope(sessionID, directory, storeID)
	if sc == nil {
		return nil, emptyState(), nil
	}

	select {
	case sc.gate <- struct{}{}:
		if sc.closed {
			<-sc.gate
			return nil, emptyState(), nil
		}
	case <-ctx.Done():
		return nil, emptyState(), ctx.Err()
	}
	defer func() {
		sc.lastUsed = s.now()
		<-sc.gate
	}()
	if err := sc.checkBackgroundBinding(); err != nil {
		return nil, emptyState(), err
	}
	if storeID != "" && sc.env.StoreID != "" && sc.env.StoreID != strings.TrimSpace(storeID) {
		return nil, emptyState(), errBindingChanged
	}
	if sc.background && sc.manual {
		return nil, emptyState(), errors.New("manual control is active; stop browser actions and ask the user to hand control back before retrying")
	}

	if sc.extension != nil {
		var preTabs []Tab
		if tabFilter != nil {
			stateRes, stateErr := sc.extension.call(ctx, Action{Action: "state"})
			if stateErr != nil {
				return nil, State{Mode: "chrome", Manual: sc.manual}, stateErr
			}
			st := parseExtensionState(stateRes, sc.manual)
			preTabs = st.Tabs
			activeTab := Tab{ID: st.TabID, Title: st.Title, URL: st.URL}
			if !tabFilter(activeTab) {
				return nil, st, nil
			}
		}
		res, err := sc.extension.call(ctx, Action{Action: "evaluate", Text: expression})
		if err != nil {
			return nil, State{Mode: "chrome", Manual: sc.manual}, err
		}
		raw, _ := res["result"].(string)
		st := parseExtensionState(res, sc.manual)
		if len(preTabs) > len(st.Tabs) {
			st.Tabs = preTabs
		}
		var out []HostEvalResult
		if strings.TrimSpace(raw) != "" {
			out = append(out, HostEvalResult{TabID: st.TabID, TabURL: st.URL, Value: raw})
		}
		return out, st, nil
	}

	if sc.browser == nil || sc.browser.Err() != nil {
		return nil, emptyState(), nil
	}

	opctx, opcancel := context.WithTimeout(sc.browser, 18*time.Second)
	stop := context.AfterFunc(ctx, opcancel)
	defer stop()
	defer opcancel()

	st, err := sc.state(opctx)
	if err != nil {
		return nil, emptyState(), err
	}
	if len(st.Tabs) == 0 {
		return nil, st, nil
	}

	var orderedTabs []Tab
	for _, t := range st.Tabs {
		if t.ID == st.TabID {
			orderedTabs = append(orderedTabs, t)
			break
		}
	}
	if scanAllTabs {
		for _, t := range st.Tabs {
			if t.ID == st.TabID {
				continue
			}
			u := strings.TrimSpace(t.URL)
			if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
				orderedTabs = append(orderedTabs, t)
			}
		}
	} else if len(orderedTabs) == 0 {
		orderedTabs = append(orderedTabs, st.Tabs[0])
	}

	var results []HostEvalResult
	for _, t := range orderedTabs {
		if tabFilter != nil && !tabFilter(t) {
			continue
		}
		tabCtx, attachErr := sc.ensurePageTabContext(opctx, t.ID)
		if attachErr != nil {
			continue
		}
		tabOp, tabCancel := context.WithTimeout(tabCtx, 7*time.Second)
		tabStop := context.AfterFunc(opctx, tabCancel)

		var mainVal string
		if evalErr := chromedp.Run(tabOp, chromedp.Evaluate(expression, &mainVal)); evalErr == nil && strings.TrimSpace(mainVal) != "" {
			results = append(results, HostEvalResult{TabID: t.ID, TabURL: t.URL, Value: mainVal})
		}

		_ = chromedp.Run(tabOp, chromedp.ActionFunc(func(c context.Context) error {
			tree, treeErr := page.GetFrameTree().Do(c)
			if treeErr != nil || tree == nil {
				return nil
			}
			var frames []*cdp.Frame
			var walk func(nodes []*page.FrameTree)
			walk = func(nodes []*page.FrameTree) {
				for _, node := range nodes {
					if node == nil || len(frames) >= 8 {
						return
					}
					if node.Frame != nil {
						u := strings.TrimSpace(node.Frame.URL)
						if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
							frames = append(frames, node.Frame)
						}
					}
					walk(node.ChildFrames)
				}
			}
			walk(tree.ChildFrames)
			for _, fr := range frames {
				worldID, wErr := page.CreateIsolatedWorld(fr.ID).WithWorldName("hoxi_catalog").Do(c)
				if wErr != nil || worldID == 0 {
					continue
				}
				rem, exp, eErr := cdpruntime.Evaluate(expression).WithContextID(worldID).WithReturnByValue(true).Do(c)
				if eErr != nil || exp != nil || rem == nil || rem.Type != cdpruntime.TypeString || len(rem.Value) == 0 {
					continue
				}
				var frameVal string
				if json.Unmarshal(rem.Value, &frameVal) == nil && strings.TrimSpace(frameVal) != "" {
					results = append(results, HostEvalResult{
						TabID:   t.ID,
						TabURL:  fr.URL,
						FrameID: string(fr.ID),
						Value:   frameVal,
					})
				}
			}
			return nil
		}))

		tabStop()
		tabCancel()
	}

	return results, st, nil
}
