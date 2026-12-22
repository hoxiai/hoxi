package delegation

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/hoxi/delegations", s.handleRoot)
	mux.HandleFunc("/api/hoxi/delegations/", s.handleItem)
}

func (s *Service) handleRoot(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if sessionID := strings.TrimSpace(r.URL.Query().Get("session")); sessionID != "" {
			writeDelegationJSON(w, http.StatusOK, s.ListForSession(sessionID))
			return
		}
		writeDelegationJSON(w, http.StatusOK, s.ListAll())
	case http.MethodPost:
		var req CreateRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 512<<10)).Decode(&req); err != nil {
			writeDelegationError(w, http.StatusBadRequest, "invalid delegation request")
			return
		}
		created, err := s.Create(r.Context(), req)
		if err != nil {
			writeDelegationError(w, statusForError(err), err.Error())
			return
		}
		writeDelegationJSON(w, http.StatusOK, created)
	default:
		writeDelegationError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Service) handleItem(w http.ResponseWriter, r *http.Request) {
	sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/hoxi/delegations/"), "/")
	parts := strings.SplitN(sub, "/", 2)
	id := strings.TrimSpace(parts[0])
	action := ""
	if len(parts) > 1 {
		action = strings.TrimSpace(parts[1])
	}
	if id == "" {
		writeDelegationError(w, http.StatusBadRequest, "delegation id is required")
		return
	}
	switch {
	case action == "" && r.Method == http.MethodGet:
		d, ok := s.Get(id)
		if !ok {
			writeDelegationError(w, http.StatusNotFound, ErrNotFound.Error())
			return
		}
		writeDelegationJSON(w, http.StatusOK, d)
	case action == "" && r.Method == http.MethodDelete:
		if err := s.Delete(id); err != nil {
			writeDelegationError(w, statusForError(err), err.Error())
			return
		}
		writeDelegationJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
	case action == "mark-sent-back" && r.Method == http.MethodPost:
		updated, err := s.MarkSentBack(id)
		if err != nil {
			writeDelegationError(w, statusForError(err), err.Error())
			return
		}
		writeDelegationJSON(w, http.StatusOK, updated)
	default:
		writeDelegationError(w, http.StatusNotFound, "unknown delegation endpoint")
	}
}

func statusForError(err error) int {
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrSourceSessionNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrUnattendedForbidden), errors.Is(err, ErrRestrictedSession), errors.Is(err, ErrNestedDelegation):
		return http.StatusForbidden
	case errors.Is(err, ErrTargetWorkspaceNotFound), errors.Is(err, ErrSameWorkspace), errors.Is(err, ErrInvalidSandboxMode):
		return http.StatusBadRequest
	case errors.Is(err, ErrBackendUnavailable):
		return http.StatusServiceUnavailable
	default:
		return http.StatusBadRequest
	}
}

func writeDelegationJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeDelegationError(w http.ResponseWriter, status int, msg string) {
	writeDelegationJSON(w, status, map[string]string{"error": msg})
}
