package runner

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/runner/shellpolicy"
)

const projectGrantSource = "project_grant"

// The gateway stamps this source. Never infer desktop authority from a missing
// stamp and never overload the remotely available permission reply protocol.
func (s *Service) handleProjectGrants(w http.ResponseWriter, r *http.Request) {
	if src := r.Header.Values(ApprovalSourceHeader); len(src) != 1 || src[0] != "desktop" {
		writeJSONError(w, http.StatusForbidden, "desktop only")
		return
	}
	store := s.projectGrants
	switch r.Method {
	case http.MethodGet:
		if store.blocked {
			writeJSONError(w, http.StatusServiceUnavailable, "project grants unavailable")
			return
		}
	case http.MethodDelete:
		ids := r.URL.Query()["id"]
		if len(ids) != 1 || len(ids[0]) != 64 {
			writeJSONError(w, http.StatusBadRequest, "one grant ID required")
			return
		}
		if err := store.revoke(ids[0]); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "cannot revoke project grant")
			return
		}
	case http.MethodPost:
		s.approveDevelopment(w, r)
		return
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "GET, POST or DELETE required")
		return
	}
	writeJSON(w, http.StatusOK, store.list())
}

func (s *Service) approveDevelopment(w http.ResponseWriter, r *http.Request) {
	if !desktopRequest(r) || (s.ledger != nil && s.ledger.loadErr != nil) {
		writeJSONError(w, http.StatusForbidden, "desktop and session directory required")
		return
	}
	var body struct {
		RequestID string `json:"requestID"`
		ID        string `json:"id"`
		Scope     string `json:"scope"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF || (body.Scope != "project" && body.Scope != "session") || !strings.HasPrefix(body.RequestID, runnerPermissionID) {
		writeJSONError(w, http.StatusBadRequest, "invalid development grant")
		return
	}
	s.gate.mu.Lock()
	pa := s.gate.pending[body.RequestID]
	s.gate.mu.Unlock()
	if pa == nil {
		writeJSONError(w, http.StatusNotFound, "permission request not found")
		return
	}
	offer, ok := itemMetadata(pa.req)[devOfferKey].(developmentGrant)
	if !ok || offer.ID == "" || offer.ID != body.ID || offer.Directory != r.URL.Query().Get("directory") || !s.matchesPermissionDirectory(pa, offer.Directory) {
		writeJSONError(w, http.StatusForbidden, "development grant not offered for this checkout")
		return
	}
	status := s.commitDevelopmentGrant(r, pa, body.RequestID, offer, body.Scope)
	if status != http.StatusOK {
		writeJSONError(w, status, "cannot save grant: review the current request and tool, or allow once")
		return
	}
	writeJSON(w, http.StatusOK, true)
	go s.reconcilePendingApprovals()
}

func (s *Service) currentDevelopmentGrant(pa *pendingApproval) (developmentGrant, bool) {
	meta := itemMetadata(pa.req)
	offer, ok := meta[devOfferKey].(developmentGrant)
	command, _ := meta["command"].(string)
	if !ok || offer.ID == "" || pa.desktopOnce || permissionName(pa.req) != "bash" || meta["explicitAsk"] == true || meta[approvalOnceReasonKey] != nil || pa.req["subagentSessionID"] != nil {
		return developmentGrant{}, false
	}
	_, fresh := s.developmentOffer(pa.sid, firstString(meta["cwd"]), command)
	return fresh, fresh == offer
}

func (s *Service) commitDevelopmentGrant(r *http.Request, pa *pendingApproval, requestID string, offer developmentGrant, scope string) int {
	store := s.projectGrants
	var staged string
	var next []developmentGrant
	entry := offer
	entry.CreatedAt = time.Now().UnixMilli()
	if scope == "project" {
		store.writer.Lock()
		defer store.writer.Unlock()
		next = append([]developmentGrant{entry}, slices.DeleteFunc(store.list(), offer.sameScope)...)
		var err error
		staged, err = store.stage(next)
		if err != nil {
			return http.StatusInternalServerError
		}
		defer os.Remove(staged)
	}
	if fresh, ok := s.currentDevelopmentGrant(pa); !ok || fresh != offer {
		return http.StatusConflict
	}
	g := s.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pending[requestID] != pa || pa.answered || len(pa.reply) != 0 || g.desktopClosed || g.deletingSessions[pa.sid] > 0 || !time.Now().Before(pa.expiresAt) || r.Context().Err() != nil {
		return http.StatusConflict
	}
	select {
	case <-pa.callerDone:
		return http.StatusConflict
	default:
	}
	if !s.developmentModeActive() {
		return http.StatusConflict
	}
	if scope == "project" {
		if err := store.commit(staged, next); err != nil {
			return http.StatusInternalServerError
		}
	} else {
		if g.classGrants[pa.sid] == nil {
			g.classGrants[pa.sid] = make(map[string]ApprovalGrant)
		}
		key := "dev:" + offer.ID
		g.classGrants[pa.sid][key] = ApprovalGrant{ID: makeGrantID(pa.sid, "development", key), SessionID: pa.sid, Kind: "development", Tool: "bash", Key: key, Pattern: offer.Executable + " · " + offer.Action, Scope: "session_memory", Source: "desktop", CreatedAt: entry.CreatedAt}
		scope = "always"
	}
	// All contenders for a shell reply take gate.mu. No I/O or grant creation
	// occurs after waking the caller, and this never creates an exact-command grant.
	pa.tryReplyLocked(approvalReply{Reply: "once", Source: "desktop", GrantScope: scope})
	return http.StatusOK
}

func (s *Service) developmentGrantSource(sid string, grant developmentGrant) string {
	if grant.ID == "" {
		return ""
	}
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()
	return s.developmentGrantSourceLocked(sid, grant)
}

func (s *Service) developmentGrantSourceLocked(sid string, grant developmentGrant) string {
	if grant.ID != "" && !s.gate.desktopClosed && s.gate.deletingSessions[sid] == 0 && s.developmentModeActive() {
		if s.projectGrants.has(grant) {
			return projectGrantSource
		}
		if gr, ok := s.gate.classGrants[sid]["dev:"+grant.ID]; ok && gr.Kind == "development" {
			return grantSourceSession
		}
	}
	return ""
}

// Recheck after the potentially blocking audit write / human wait. This is
// a pre-tool check, not a claim of immutable filesystem state at exec time.
func (s *Service) verifyApprovedDevelopment(r *http.Request, sid string, ask approvalAsk) (bool, string) {
	_, grant := s.developmentOffer(sid, ask.cwd, ask.command)
	if r.Context().Err() != nil || grant != ask.devGrant || s.developmentGrantSource(sid, grant) == "" {
		return false, "development grant or executable changed before execution"
	}
	return true, ""
}

func (s *Service) reconcileDevelopmentGrant(pa *pendingApproval) bool {
	if _, ok := itemMetadata(pa.req)[devOfferKey].(developmentGrant); !ok {
		return false
	}
	if grant, ok := s.currentDevelopmentGrant(pa); ok {
		s.gate.mu.Lock()
		defer s.gate.mu.Unlock()
		if source := s.developmentGrantSourceLocked(pa.sid, grant); source != "" {
			pa.resolveLocked(approvalReply{Reply: "once", Source: source})
		}
	}
	return true
}

func (g *approvalGate) resolvePending(pa *pendingApproval, reply approvalReply) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return pa.resolveLocked(reply)
}

func (pa *pendingApproval) resolveLocked(reply approvalReply) bool {
	if reply.Reply != "reject" {
		if !pa.expiresAt.IsZero() && !time.Now().Before(pa.expiresAt) {
			return false
		}
		select {
		case <-pa.callerDone:
			return false
		default:
		}
	}
	return pa.tryReplyLocked(reply)
}

func fallbackApprovalReason(item map[string]any, source string) string {
	if source != "desktop" && source != "system" && !isRemoteApprovalSource(source) && source != "timeout" {
		return ""
	}
	meta := itemMetadata(item)
	if meta["explicitAsk"] == true {
		return "explicit_project_rule"
	}
	switch permissionName(item) {
	case "doom_loop", "hoxi_computer", "hoxi_schedule", "hoxi_mcp_guard", "video_read", "hoxi_music", "hoxi_sound":
		return permissionName(item)
	}
	if meta["externalDirectory"] == true {
		return "external_path"
	}
	if cls := shellpolicy.ClassifyHighRiskRequest(item, firstString(meta["worktree"])); len(cls.Categories) > 0 {
		return strings.Join(cls.Categories, ",")
	} else if cls.NonExemptable {
		return "structural_floor"
	}
	return "mode_policy"
}
