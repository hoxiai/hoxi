package browser

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// HandoffReasonNeedsLogin signals that the page requires human authentication
	// (e.g. session expired, login redirect, or QR/password login wall).
	HandoffReasonNeedsLogin = "needs_login"
	// HandoffReasonNeedsHumanVerify signals an interactive anti-bot, slider,
	// or CAPTCHA challenge. Hoxi never attempts to bypass verification; it
	// freezes automation and hands control to the user.
	HandoffReasonNeedsHumanVerify = "needs_human_verify"

	HandoffStatusWaitingHuman = "waiting_human"
	HandoffStatusResumed      = "resumed"
	HandoffStatusCancelled    = "cancelled"

	maxHandoffEntries = 128
)

// HandoffSignal is the passive detection result for a browser page requiring
// human takeover (login or human verification).
type HandoffSignal struct {
	Reason string `json:"reason"` // "needs_login" | "needs_human_verify"
	URL    string `json:"url,omitempty"`
	Title  string `json:"title,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// HandoffRequest creates or updates a human-in-the-loop browser handoff.
type HandoffRequest struct {
	HandoffID     string
	RestoreOnly   bool // Recover a suspended workflow, not ownership of a new browser.
	SessionID     string
	Directory     string
	AppID         string
	StoreID       string
	WorkflowRunID string
	Reason        string
	URL           string
	Title         string
	Detail        string
}

// HandoffRecord tracks an active or completed browser takeover handoff.
type HandoffRecord struct {
	ID              string `json:"id"`
	SessionID       string `json:"sessionId"`
	Directory       string `json:"directory,omitempty"`
	AppID           string `json:"appId,omitempty"`
	StoreID         string `json:"storeId,omitempty"`
	WorkflowRunID   string `json:"workflowRunId,omitempty"`
	Reason          string `json:"reason"`
	Status          string `json:"status"`
	URL             string `json:"url,omitempty"`
	Title           string `json:"title,omitempty"`
	Detail          string `json:"detail,omitempty"`
	VisiblePromoted bool   `json:"visiblePromoted,omitempty"`
	CreatedAt       int64  `json:"createdAt"`
	ResumedAt       int64  `json:"resumedAt,omitempty"`
}

type handoffEntry struct {
	record HandoffRecord
	done   chan HandoffRecord
}

type handoffManager struct {
	mu       sync.Mutex
	entries  map[string]*handoffEntry
	onChange func(HandoffRecord)
}

func newHandoffManager() *handoffManager {
	return &handoffManager{
		entries: make(map[string]*handoffEntry),
	}
}

func newHandoffID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "bhf_" + hex.EncodeToString(b[:])
}

// DetectHandoffSignal passively checks page URL, title, and visible text for
// login walls or CAPTCHA / slider / human verification gates. It never attempts
// to click, solve, or bypass any challenge.
func DetectHandoffSignal(rawURL, title, visibleText string) (HandoffSignal, bool) {
	uStr := strings.TrimSpace(rawURL)
	lowerURL := strings.ToLower(uStr)
	lowerTitle := strings.ToLower(strings.TrimSpace(title))
	lowerText := strings.ToLower(visibleText)
	if len(lowerText) > 8192 {
		lowerText = lowerText[:8192]
	}

	var host, urlPath string
	if u, err := url.Parse(uStr); err == nil {
		host = strings.ToLower(strings.TrimSpace(u.Hostname()))
		urlPath = strings.ToLower(strings.TrimSpace(u.Path))
	}

	// 1. Human verification / CAPTCHA / slider / anti-bot gates take precedence.
	verifyURLTokens := []string{
		"punish", "baxia", "captcha", "recaptcha", "hcaptcha", "turnstile",
		"arkoselabs", "geetest", "sufei", "nc_1_n1z", "challenge-platform",
		"/verify", "/challenge", "/security-check", "/human-check",
	}
	if strings.HasPrefix(host, "sec.") || strings.Contains(host, "captcha") {
		return HandoffSignal{
			Reason: HandoffReasonNeedsHumanVerify,
			URL:    uStr,
			Title:  strings.TrimSpace(title),
			Detail: "security verification host detected",
		}, true
	}
	for _, tok := range verifyURLTokens {
		if strings.Contains(lowerURL, tok) {
			return HandoffSignal{
				Reason: HandoffReasonNeedsHumanVerify,
				URL:    uStr,
				Title:  strings.TrimSpace(title),
				Detail: "human verification challenge URL detected (" + tok + ")",
			}, true
		}
	}
	verifyTextMarkers := []string{
		"滑动验证", "请按住滑块", "拖动滑块", "向右滑动完成验证", "安全验证", "人机验证",
		"verify you are human", "security verification", "i am not a robot",
		"cloudflare turnstile", "complete the captcha", "please verify you are a human",
	}
	for _, m := range verifyTextMarkers {
		if strings.Contains(lowerTitle, m) || strings.Contains(lowerText, m) {
			return HandoffSignal{
				Reason: HandoffReasonNeedsHumanVerify,
				URL:    uStr,
				Title:  strings.TrimSpace(title),
				Detail: "human verification prompt detected",
			}, true
		}
	}

	// 2. Login / session-expired gates.
	isLoginHost := strings.HasPrefix(host, "login.") ||
		strings.HasPrefix(host, "passport.") ||
		strings.HasPrefix(host, "signin.") ||
		strings.HasPrefix(host, "auth.") ||
		strings.HasPrefix(host, "accounts.")
	isLoginPath := false
	for _, p := range []string{"/login", "/signin", "/sign-in", "/passport", "/oauth/authorize", "/account/login"} {
		if urlPath == p || strings.HasPrefix(urlPath, p+"/") || strings.Contains(urlPath, p+".") {
			isLoginPath = true
			break
		}
	}
	if isLoginHost || isLoginPath {
		return HandoffSignal{
			Reason: HandoffReasonNeedsLogin,
			URL:    uStr,
			Title:  strings.TrimSpace(title),
			Detail: "login redirect or authentication page detected",
		}, true
	}
	loginTextMarkers := []string{
		"登录已失效", "登录已过期", "会话已过期", "请先登录", "请重新登录", "扫码登录",
		"session expired", "please sign in", "please log in", "sign in to continue",
	}
	for _, m := range loginTextMarkers {
		if strings.Contains(lowerTitle, m) || strings.Contains(lowerText, m) {
			return HandoffSignal{
				Reason: HandoffReasonNeedsLogin,
				URL:    uStr,
				Title:  strings.TrimSpace(title),
				Detail: "login or expired session prompt detected",
			}, true
		}
	}
	return HandoffSignal{}, false
}

func extractSnapshotTextForHandoff(extra map[string]any) string {
	if len(extra) == 0 {
		return ""
	}
	var parts []string
	if txt, ok := extra["text"].(string); ok && strings.TrimSpace(txt) != "" {
		parts = append(parts, txt)
	}
	if snap, ok := extra["snapshot"].(map[string]any); ok {
		if txt, ok := snap["text"].(string); ok && strings.TrimSpace(txt) != "" {
			parts = append(parts, txt)
		}
	}
	return strings.Join(parts, "\n")
}

// SetHandoffListener registers a callback invoked whenever a browser handoff
// is created, resumed, or cancelled.
func (s *Service) SetHandoffListener(fn func(HandoffRecord)) {
	if s == nil {
		return
	}
	s.ensureHandoffs()
	s.handoffs.mu.Lock()
	s.handoffs.onChange = fn
	s.handoffs.mu.Unlock()
}

func (s *Service) ensureHandoffs() *handoffManager {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.handoffs == nil {
		s.handoffs = newHandoffManager()
	}
	return s.handoffs
}

// CurrentURL returns the active tab URL observed for sessionID/directory
// without starting a browser or blocking on a busy scope gate.
func (s *Service) CurrentURL(sessionID, directory string) string {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return ""
	}
	sid := strings.TrimSpace(sessionID)
	sc := s.resolveHostScope(sid, directory, "")
	if sc == nil {
		return ""
	}
	sc.activity.mu.Lock()
	host := ""
	if sc.activity.view.SessionID == sid {
		host = sc.activity.view.Host
	}
	sc.activity.mu.Unlock()

	select {
	case sc.gate <- struct{}{}:
		defer func() { <-sc.gate }()
		tabID := sc.tabID
		if callerTab := sc.workflowTab(sid); callerTab != "" {
			tabID = callerTab
		}
		if tabID != "" && sc.navigations != nil {
			if n := sc.navigations[tabID]; n != nil {
				if u := strings.TrimSpace(n.snapshot().URL); u != "" {
					return u
				}
			}
		}
		return ""
	default:
	}
	return host
}

// TriggerHandoff freezes browser automation on the target session scope,
// marks the browser ready for visible human takeover, and returns the created
// HandoffRecord alongside a channel that resolves when the user returns control
// or cancels.
func (s *Service) TriggerHandoff(req HandoffRequest) (HandoffRecord, <-chan HandoffRecord) {
	hm := s.ensureHandoffs()
	reason := strings.TrimSpace(req.Reason)
	if reason != HandoffReasonNeedsHumanVerify {
		reason = HandoffReasonNeedsLogin
	}
	id := strings.TrimSpace(req.HandoffID)
	if id == "" {
		id = newHandoffID()
	}
	sid := strings.TrimSpace(req.SessionID)
	dir := strings.TrimSpace(req.Directory)

	visiblePromoted := false
	if !req.RestoreOnly {
		visiblePromoted = s.freezeScopeForHandoff(sid, dir, req.URL, reason, id)
	}

	rec := HandoffRecord{
		ID:              id,
		SessionID:       sid,
		Directory:       dir,
		AppID:           strings.TrimSpace(req.AppID),
		StoreID:         strings.TrimSpace(req.StoreID),
		WorkflowRunID:   strings.TrimSpace(req.WorkflowRunID),
		Reason:          reason,
		Status:          HandoffStatusWaitingHuman,
		URL:             strings.TrimSpace(req.URL),
		Title:           strings.TrimSpace(req.Title),
		Detail:          strings.TrimSpace(req.Detail),
		VisiblePromoted: visiblePromoted,
		CreatedAt:       s.now().UnixMilli(),
	}

	hm.mu.Lock()
	if existing, ok := hm.entries[id]; ok && existing.record.Status == HandoffStatusWaitingHuman {
		done := existing.done
		cp := existing.record
		hm.mu.Unlock()
		return cp, done
	}
	entry := &handoffEntry{
		record: rec,
		done:   make(chan HandoffRecord, 1),
	}
	hm.entries[id] = entry
	hm.pruneTerminalLocked()
	cb := hm.onChange
	hm.mu.Unlock()

	if cb != nil {
		cb(rec)
	}
	return rec, entry.done
}

func (s *Service) freezeScopeForHandoff(sessionID, directory, rawURL, reason, id string) bool {
	if s == nil || sessionID == "" {
		return false
	}
	sc := s.resolveHostScope(sessionID, directory, "")
	if sc == nil {
		return false
	}
	// Serialize with launch, teardown, explicit ownership changes and probes.
	select {
	case <-sc.ctx.Done():
		return false
	case sc.gate <- struct{}{}:
	}
	defer func() { <-sc.gate }()
	if sc.closed || (sc.browser == nil && sc.extension == nil) {
		return false
	}
	sc.activity.mu.Lock()
	if sc.activity.view.Pending || (sc.manual && (sc.activity.reason != reason || sc.activity.owner.session != sessionID)) {
		sc.activity.mu.Unlock()
		return false
	}
	if sc.activity.view.Handle == "" {
		sc.activity.view = Activity{
			Handle:    requestID(),
			SessionID: sessionID,
			Directory: directory,
			Host:      activityHost(rawURL),
			Updated:   time.Now(),
		}
	}
	if !sc.manual {
		sc.activity.owner = scopeKey{directory: directory, session: sessionID}
	}
	sc.activity.view.Waiting = true
	sc.commitManualLocked(reason)
	sc.activity.handoffID = id
	sc.activity.mu.Unlock()
	promoted := !sc.window && os.Getenv("HOXI_BROWSER_HEADLESS") != "1"
	if promoted {
		sc.setMode(true, false)
	}
	sc.notifyControl()
	return promoted
}

// ResumeHandoff returns browser control from the user back to Hoxi automation,
// unfreezing the scope and waking any suspended workflow waiting on handoffID.
func (s *Service) ResumeHandoff(handoffID string) (HandoffRecord, error) {
	return s.resolveHandoff(handoffID, HandoffStatusResumed, "")
}

// CancelHandoff aborts an active human-in-the-loop browser handoff.
func (s *Service) CancelHandoff(handoffID, detail string) (HandoffRecord, error) {
	return s.resolveHandoff(handoffID, HandoffStatusCancelled, detail)
}

func (s *Service) resolveHandoff(handoffID, targetStatus, detail string) (HandoffRecord, error) {
	if s == nil {
		return HandoffRecord{}, errors.New("browser service unavailable")
	}
	hm := s.ensureHandoffs()
	id := strings.TrimSpace(handoffID)

	hm.mu.Lock()
	entry, ok := hm.entries[id]
	if !ok {
		hm.mu.Unlock()
		return HandoffRecord{}, errors.New("browser handoff not found")
	}
	if entry.record.Status != HandoffStatusWaitingHuman {
		cp := entry.record
		hm.mu.Unlock()
		return cp, nil
	}
	entry.record.Status = targetStatus
	entry.record.ResumedAt = s.now().UnixMilli()
	if strings.TrimSpace(detail) != "" {
		entry.record.Detail = strings.TrimSpace(detail)
	}
	rec := entry.record
	done := entry.done
	hm.pruneTerminalLocked()
	cb := hm.onChange
	hm.mu.Unlock()

	if targetStatus == HandoffStatusResumed {
		s.unfreezeScopeAfterHandoff(rec.SessionID, rec.Directory, rec.ID)
	}
	select {
	case done <- rec:
	default:
	}
	close(done)
	if cb != nil {
		cb(rec)
	}
	return rec, nil
}

func (s *Service) unfreezeScopeAfterHandoff(sessionID, directory, id string) {
	if s == nil || sessionID == "" {
		return
	}
	sc := s.resolveHostScope(sessionID, directory, "")
	if sc == nil {
		return
	}
	select {
	case <-sc.ctx.Done():
		return
	case sc.gate <- struct{}{}:
	}
	defer func() { <-sc.gate }()
	sc.activity.mu.Lock()
	// A delayed workflow resume must not release a newer explicit takeover.
	if !sc.closed && !sc.activity.view.Pending && sc.activity.owner.session == sessionID && sc.activity.handoffID == id {
		sc.commitManualLocked("")
	}
	sc.activity.mu.Unlock()
	sc.notifyControl()
}

// notifyManualReturned resumes any active waiting_human handoffs bound to
// sessionID when the user returns control through the Browser HUD or Inspector.
func (s *Service) notifyManualReturned(sessionID string) {
	if s == nil || s.handoffs == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	sid := strings.TrimSpace(sessionID)
	s.handoffs.mu.Lock()
	var toResume []string
	for id, e := range s.handoffs.entries {
		if e.record.Status == HandoffStatusWaitingHuman && e.record.SessionID == sid {
			toResume = append(toResume, id)
		}
	}
	s.handoffs.mu.Unlock()
	// Snapshot under the control lock, but never call listeners or reacquire
	// gate there. A later handoff must not be consumed by this return.
	if len(toResume) != 0 {
		go func() {
			for _, id := range toResume {
				_, _ = s.ResumeHandoff(id)
			}
		}()
	}
}

// GetHandoff returns one browser handoff record by ID.
func (s *Service) GetHandoff(handoffID string) (HandoffRecord, bool) {
	if s == nil || s.handoffs == nil {
		return HandoffRecord{}, false
	}
	s.handoffs.mu.Lock()
	defer s.handoffs.mu.Unlock()
	e, ok := s.handoffs.entries[strings.TrimSpace(handoffID)]
	if !ok {
		return HandoffRecord{}, false
	}
	return e.record, true
}

// ListHandoffs lists browser handoff records (newest first).
func (s *Service) ListHandoffs(sessionID string, activeOnly bool) []HandoffRecord {
	if s == nil || s.handoffs == nil {
		return []HandoffRecord{}
	}
	wantSID := strings.TrimSpace(sessionID)
	s.handoffs.mu.Lock()
	out := make([]HandoffRecord, 0, len(s.handoffs.entries))
	for _, e := range s.handoffs.entries {
		if wantSID != "" && e.record.SessionID != wantSID {
			continue
		}
		if activeOnly && e.record.Status != HandoffStatusWaitingHuman {
			continue
		}
		out = append(out, e.record)
	}
	s.handoffs.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (hm *handoffManager) pruneTerminalLocked() {
	if len(hm.entries) <= maxHandoffEntries {
		return
	}
	type victim struct {
		id string
		ts int64
	}
	var terminal []victim
	for id, e := range hm.entries {
		if e.record.Status != HandoffStatusWaitingHuman {
			ts := e.record.ResumedAt
			if ts == 0 {
				ts = e.record.CreatedAt
			}
			terminal = append(terminal, victim{id: id, ts: ts})
		}
	}
	if len(terminal) == 0 {
		return
	}
	sort.Slice(terminal, func(i, j int) bool {
		if terminal[i].ts != terminal[j].ts {
			return terminal[i].ts < terminal[j].ts
		}
		return terminal[i].id < terminal[j].id
	})
	excess := len(hm.entries) - maxHandoffEntries
	for i := 0; i < len(terminal) && i < excess; i++ {
		delete(hm.entries, terminal[i].id)
	}
}

func (s *Service) forgetSessionHandoffs(sessionID string) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	s.mu.Lock()
	hm := s.handoffs
	s.mu.Unlock()
	if hm == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	nowMs := s.now().UnixMilli()
	type cancelledItem struct {
		rec  HandoffRecord
		done chan HandoffRecord
	}
	var cancelled []cancelledItem
	hm.mu.Lock()
	cb := hm.onChange
	for id, e := range hm.entries {
		if e.record.SessionID != sid {
			continue
		}
		if e.record.Status == HandoffStatusWaitingHuman {
			e.record.Status = HandoffStatusCancelled
			e.record.ResumedAt = nowMs
			e.record.Detail = "session deleted"
			cancelled = append(cancelled, cancelledItem{rec: e.record, done: e.done})
		}
		delete(hm.entries, id)
	}
	hm.mu.Unlock()
	for _, item := range cancelled {
		select {
		case item.done <- item.rec:
		default:
		}
		close(item.done)
		if cb != nil {
			cb(item.rec)
		}
	}
}

func (s *Service) cancelAllWaitingHandoffs(detail string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	hm := s.handoffs
	s.mu.Unlock()
	if hm == nil {
		return
	}
	nowMs := s.now().UnixMilli()
	type cancelledItem struct {
		rec  HandoffRecord
		done chan HandoffRecord
	}
	var cancelled []cancelledItem
	hm.mu.Lock()
	cb := hm.onChange
	for id, e := range hm.entries {
		if e.record.Status == HandoffStatusWaitingHuman {
			e.record.Status = HandoffStatusCancelled
			e.record.ResumedAt = nowMs
			if strings.TrimSpace(detail) != "" {
				e.record.Detail = strings.TrimSpace(detail)
			}
			cancelled = append(cancelled, cancelledItem{rec: e.record, done: e.done})
		}
		delete(hm.entries, id)
	}
	hm.mu.Unlock()
	for _, item := range cancelled {
		select {
		case item.done <- item.rec:
		default:
		}
		close(item.done)
		if cb != nil {
			cb(item.rec)
		}
	}
}
