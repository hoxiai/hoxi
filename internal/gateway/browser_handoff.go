package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/hoxiai/hoxi/internal/browser"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/statusbar"
)

func (g *Gateway) initBrowserHandoff() {
	if g == nil {
		return
	}
	if g.runner != nil && g.browser != nil {
		g.runner.SetBrowserDomainResolver(func(sessionID, directory string) string {
			return g.browser.CurrentURL(sessionID, directory)
		})
	}
	if g.browser != nil {
		g.browser.SetHandoffListener(g.handleBrowserHandoffChange)
	}
}

func (g *Gateway) handleBrowserHandoffChange(rec browser.HandoffRecord) {
	if g == nil {
		return
	}
	props := map[string]any{
		"handoff":       rec,
		"handoffId":     rec.ID,
		"sessionID":     rec.SessionID,
		"reason":        rec.Reason,
		"status":        rec.Status,
		"workflowRunId": rec.WorkflowRunID,
		"appId":         rec.AppID,
		"storeId":       rec.StoreID,
	}
	switch rec.Status {
	case browser.HandoffStatusWaitingHuman:
		if g.runner != nil {
			g.runner.BroadcastEvent(rec.SessionID, "browser.handoff.required", props)
		}
		g.notifyBrowserHandoffRequired(rec)
	case browser.HandoffStatusResumed:
		if g.runner != nil {
			g.runner.BroadcastEvent(rec.SessionID, "browser.handoff.resumed", props)
		}
		g.onBrowserHandoffResolved(rec.ID, true, "")
	case browser.HandoffStatusCancelled:
		if g.runner != nil {
			g.runner.BroadcastEvent(rec.SessionID, "browser.handoff.cancelled", props)
		}
		g.onBrowserHandoffResolved(rec.ID, false, rec.Detail)
	}
}

func (g *Gateway) notifyBrowserHandoffRequired(rec browser.HandoffRecord) {
	title := "Hoxi Browser Needs Login"
	body := "Automation paused for manual login. Complete sign-in and return control to resume."
	if rec.Reason == browser.HandoffReasonNeedsHumanVerify {
		title = "Hoxi Browser Needs Human Verification"
		body = "Automation paused for security verification. Complete verification and return control to resume."
	}
	g.notifyMu.RLock()
	notifyFn := g.onDesktopNotify
	g.notifyMu.RUnlock()
	if notifyFn != nil {
		_ = notifyFn(DesktopNotification{
			Title:     title,
			Body:      body,
			SessionID: rec.SessionID,
		})
	}
	// Remote APNs push carries ONLY sanitized status/counts (never URLs, cookies, or page content).
	if g.tunnel != nil {
		_ = g.tunnel.Notify(statusbar.ApprovalNotice{
			Kind:       "approval",
			RequestID:  strings.TrimSpace(rec.ID),
			SessionID:  strings.TrimSpace(rec.SessionID),
			Permission: "browser_handoff",
			Pending:    1,
			Status:     strings.TrimSpace(rec.Reason),
		})
	}
}

func extractBrowserHandoffSignal(raw any) (browser.HandoffSignal, bool) {
	m, ok := raw.(map[string]any)
	if !ok || m == nil {
		return browser.HandoffSignal{}, false
	}
	if hObj, ok := m["handoffRequired"].(map[string]any); ok {
		reason, _ := hObj["reason"].(string)
		if reason == browser.HandoffReasonNeedsLogin || reason == browser.HandoffReasonNeedsHumanVerify {
			urlStr, _ := hObj["url"].(string)
			titleStr, _ := hObj["title"].(string)
			detailStr, _ := hObj["detail"].(string)
			return browser.HandoffSignal{
				Reason: reason,
				URL:    urlStr,
				Title:  titleStr,
				Detail: detailStr,
			}, true
		}
	}
	// Passive fallback check if a mocked/custom browser response includes login/verify URL/text directly.
	urlStr, _ := m["url"].(string)
	titleStr, _ := m["title"].(string)
	textStr, _ := m["text"].(string)
	if snap, ok := m["snapshot"].(map[string]any); ok {
		if t, ok := snap["text"].(string); ok && t != "" {
			textStr += "\n" + t
		}
	}
	if urlStr != "" || titleStr != "" || textStr != "" {
		return browser.DetectHandoffSignal(urlStr, titleStr, textStr)
	}
	return browser.HandoffSignal{}, false
}

func (g *Gateway) registerBrowserHandoffRoutes() {
	if g == nil || g.mux == nil {
		return
	}
	g.mux.HandleFunc("/api/hoxi/browser/handoff", g.handleBrowserHandoffList)
	g.mux.HandleFunc("/api/hoxi/browser/handoff/", g.handleBrowserHandoffAction)
}

func (g *Gateway) handleBrowserHandoffList(w http.ResponseWriter, r *http.Request) {
	if err := g.verifyStrictDesktopTokenRequest("Browser handoff controls")(r); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	if g.browser == nil {
		writeJSON(w, http.StatusOK, map[string]any{"handoffs": []browser.HandoffRecord{}})
		return
	}
	q := r.URL.Query()
	activeOnly := q.Get("active") == "1" || q.Get("active") == "true"
	sid := strings.TrimSpace(q.Get("sessionId"))
	if sid == "" {
		sid = strings.TrimSpace(q.Get("sessionID"))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"handoffs": g.browser.ListHandoffs(sid, activeOnly),
	})
}

func (g *Gateway) handleBrowserHandoffAction(w http.ResponseWriter, r *http.Request) {
	if err := g.verifyStrictDesktopTokenRequest("Browser handoff controls")(r); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}
	if g.browser == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "browser service unavailable")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/hoxi/browser/handoff/"), "/")
	id, action, hasAction := strings.Cut(rest, "/")
	id = strings.TrimSpace(id)
	if id == "" {
		writeJSONError(w, http.StatusNotFound, "handoff id required")
		return
	}
	if !hasAction {
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
			return
		}
		rec, ok := g.browser.GetHandoff(id)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "browser handoff not found")
			return
		}
		writeJSON(w, http.StatusOK, rec)
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	switch action {
	case "resume":
		rec, err := g.browser.ResumeHandoff(id)
		if err != nil {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "handoff": rec})
	case "cancel":
		var body struct {
			Reason string `json:"reason"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&body)
		rec, err := g.browser.CancelHandoff(id, body.Reason)
		if err != nil {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "handoff": rec})
	default:
		writeJSONError(w, http.StatusNotFound, "unknown browser handoff action")
	}
}

func (g *Gateway) maybeTriggerStandaloneBrowserHandoff(sessionID, directory string, parsed any) {
	if g == nil || g.browser == nil {
		return
	}
	sig, ok := extractBrowserHandoffSignal(parsed)
	if !ok {
		return
	}
	var appID, storeID string
	if g.runner != nil {
		if scope, bound := g.runner.SessionAutonomyScope(sessionID); bound {
			appID, storeID = scope.AppID, scope.StoreID
		}
	}
	g.browser.TriggerHandoff(browser.HandoffRequest{
		SessionID: sessionID,
		Directory: directory,
		AppID:     appID,
		StoreID:   storeID,
		Reason:    sig.Reason,
		URL:       sig.URL,
		Title:     sig.Title,
		Detail:    sig.Detail,
	})
}

// Keep unused runner import guard clean if future extensions reference runner types.
var _ = runner.BuiltInBrowserMCPToolName
