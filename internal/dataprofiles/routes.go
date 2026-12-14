package dataprofiles

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

func normalizeTier(raw string) string {
	t := strings.ToLower(strings.TrimSpace(raw))
	if t == "" {
		return TierStandard
	}
	return t
}

// RegisterRoutes mounts desktop-only management endpoints on mux.
func (s *Service) RegisterRoutes(mux *http.ServeMux, rejectRemote func(*http.Request) bool) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		if rejectRemote != nil && rejectRemote(r) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":"dataprofiles management is desktop-only"}`)
			return
		}
		if r.URL.Path == "/api/hoxi/dataprofiles/forwards" || strings.HasPrefix(r.URL.Path, "/api/hoxi/dataprofiles/forwards/") {
			s.handleForwardsRoute(w, r)
			return
		}
		if r.URL.Path == "/api/hoxi/dataprofiles/ssh-hosts" {
			if r.Method != http.MethodGet {
				writeProfileJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
				return
			}
			s.handleListSSHConfigHosts(w, r)
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/test") {
			var body struct {
				ID string `json:"id"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body)
			id := firstNonEmpty(body.ID, r.URL.Query().Get("id"))
			res, err := s.Invoke(r.Context(), InvokeRequest{Action: "test", Profile: id})
			if err != nil {
				writeProfileJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeProfileJSON(w, http.StatusOK, res)
			return
		}
		switch r.Method {
		case http.MethodGet:
			items, err := s.List()
			if err != nil {
				writeProfileJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
			writeProfileJSON(w, http.StatusOK, map[string]any{"profiles": items})
		case http.MethodPost, http.MethodPut:
			var in Profile
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
				writeProfileJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
				return
			}
			pub, err := s.Upsert(in)
			if err != nil {
				writeProfileJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeProfileJSON(w, http.StatusOK, map[string]any{"profile": pub})
		case http.MethodDelete:
			id := strings.TrimSpace(r.URL.Query().Get("id"))
			if id == "" && strings.HasPrefix(r.URL.Path, "/api/hoxi/dataprofiles/") {
				id = strings.TrimPrefix(r.URL.Path, "/api/hoxi/dataprofiles/")
			}
			removed, err := s.Delete(id)
			if err != nil {
				writeProfileJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeProfileJSON(w, http.StatusOK, map[string]any{"removed": removed})
		default:
			writeProfileJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		}
	}
	mux.HandleFunc("/api/hoxi/dataprofiles", handler)
	mux.HandleFunc("/api/hoxi/dataprofiles/", handler)
}

func writeProfileJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
