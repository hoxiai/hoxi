package runner

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
)

func (s *Service) registerAutonomyRoutes(mux *http.ServeMux) {
	if s == nil || mux == nil {
		return
	}
	mux.HandleFunc("/api/hoxi/permission/autonomy/leases", s.handleAutonomyLeases)
	mux.HandleFunc("/api/hoxi/permission/autonomy/leases/", s.handleAutonomyLeaseItem)
	mux.HandleFunc("/api/hoxi/permission/autonomy/kill-switch", s.handleAutonomyKillSwitch)
	mux.HandleFunc("/api/hoxi/permission/autonomy/audit", s.handleAutonomyAudit)
	mux.HandleFunc("/api/hoxi/permission/autonomy/session-scope", s.handleAutonomySessionScope)
}

func (s *Service) denyRemoteAutonomyRoute(w http.ResponseWriter, r *http.Request) bool {
	if isRemoteApprovalSource(requestApprovalSource(r)) {
		writeJSONError(w, http.StatusForbidden, "autonomy policy management is desktop-only")
		return true
	}
	if s != nil {
		s.mu.Lock()
		guard := s.autonomyRouteGuard
		s.mu.Unlock()
		if guard != nil {
			if err := guard(r); err != nil {
				writeJSONError(w, http.StatusForbidden, err.Error())
				return true
			}
		}
	}
	return false
}

func (s *Service) handleAutonomyLeases(w http.ResponseWriter, r *http.Request) {
	if s.denyRemoteAutonomyRoute(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		activeOnly := q.Get("active") == "1" || q.Get("active") == "true"
		writeJSON(w, http.StatusOK, map[string]any{
			"leases":     s.ListAutonomyLeases(q.Get("appId"), q.Get("storeId"), activeOnly),
			"killSwitch": s.AutonomyKillSwitchStatus(),
		})
	case http.MethodPost:
		var in AutonomyLeaseInput
		if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&in); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid autonomy lease payload")
			return
		}
		lease, err := s.SignAutonomyLease(in, requestApprovalSource(r))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "lease": lease})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "GET or POST required")
	}
}

func (s *Service) handleAutonomyLeaseItem(w http.ResponseWriter, r *http.Request) {
	if s.denyRemoteAutonomyRoute(w, r) {
		return
	}
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/hoxi/permission/autonomy/leases/"), "/")
	if id == "" || strings.Contains(id, "/") {
		writeJSONError(w, http.StatusNotFound, "lease id is required")
		return
	}
	if r.Method != http.MethodDelete {
		writeJSONError(w, http.StatusMethodNotAllowed, "DELETE required")
		return
	}
	reason := strings.TrimSpace(r.URL.Query().Get("reason"))
	lease, err := s.RevokeAutonomyLease(id, reason)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "lease": lease})
}

func (s *Service) handleAutonomyKillSwitch(w http.ResponseWriter, r *http.Request) {
	if s.denyRemoteAutonomyRoute(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.AutonomyKillSwitchStatus())
	case http.MethodPost:
		var body struct {
			Global  bool   `json:"global"`
			AppID   string `json:"appId"`
			StoreID string `json:"storeId"`
			Engaged *bool  `json:"engaged"`
			Reason  string `json:"reason"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid kill switch payload")
			return
		}
		engaged := true
		if body.Engaged != nil {
			engaged = *body.Engaged
		}
		snap, revoked, err := s.EngageAutonomyKillSwitch(body.Global, body.AppID, body.StoreID, engaged, body.Reason)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"revokedLeases": revoked,
			"killSwitch":    snap,
		})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "GET or POST required")
	}
}

func (s *Service) handleAutonomyAudit(w http.ResponseWriter, r *http.Request) {
	if s.denyRemoteAutonomyRoute(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	q := r.URL.Query()
	limit := 200
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	entries := s.ListAutonomyAudit(AutonomyAuditFilter{
		AppID:   q.Get("appId"),
		StoreID: q.Get("storeId"),
		TraceID: q.Get("traceId"),
		RunID:   q.Get("runId"),
		LeaseID: q.Get("leaseId"),
		Limit:   limit,
	})
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Service) handleAutonomySessionScope(w http.ResponseWriter, r *http.Request) {
	if s.denyRemoteAutonomyRoute(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		sid := strings.TrimSpace(r.URL.Query().Get("sessionId"))
		if sid == "" {
			sid = strings.TrimSpace(r.URL.Query().Get("sessionID"))
		}
		scope, ok := s.SessionAutonomyScope(sid)
		writeJSON(w, http.StatusOK, map[string]any{"bound": ok, "scope": scope})
	case http.MethodPost:
		var body struct {
			SessionID string `json:"sessionId"`
			AppID     string `json:"appId"`
			StoreID   string `json:"storeId"`
			LeaseID   string `json:"leaseId,omitempty"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid session scope payload")
			return
		}
		if err := s.BindSessionAutonomyScope(body.SessionID, AutonomySessionScope{
			AppID:   body.AppID,
			StoreID: body.StoreID,
			LeaseID: body.LeaseID,
		}); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case http.MethodDelete:
		sid := strings.TrimSpace(r.URL.Query().Get("sessionId"))
		if sid == "" {
			sid = strings.TrimSpace(r.URL.Query().Get("sessionID"))
		}
		s.ClearSessionAutonomyScope(sid)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "GET, POST, or DELETE required")
	}
}
