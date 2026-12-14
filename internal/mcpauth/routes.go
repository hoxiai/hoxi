package mcpauth

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// RegisterRoutes mounts desktop-only Remote MCP authentication endpoints on mux.
func (s *Service) RegisterRoutes(mux *http.ServeMux, rejectRemote func(*http.Request) bool) {
	guard := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if rejectRemote != nil && rejectRemote(r) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "mcp auth management is desktop-only"})
				return
			}
			next(w, r)
		}
	}

	mux.HandleFunc("/api/hoxi/mcp-auth/discover", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
			return
		}
		var body struct {
			ServerURL string `json:"serverUrl"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
			return
		}
		res, err := s.Discover(r.Context(), body.ServerURL)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("/api/hoxi/mcp-auth/start", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
			return
		}
		var req StartOAuthRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
			return
		}
		res, err := s.StartOAuth(r.Context(), req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("/api/hoxi/mcp-auth/poll", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET required"})
			return
		}
		state := strings.TrimSpace(r.URL.Query().Get("state"))
		if state == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "state parameter is required"})
			return
		}
		writeJSON(w, http.StatusOK, s.PollOAuth(state))
	}))

	mux.HandleFunc("/api/hoxi/mcp-auth/status", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET required"})
			return
		}
		tokens, err := s.ListAuthStatus()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"tokens": tokens})
	}))

	mux.HandleFunc("/api/hoxi/mcp-auth/token", guard(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost, http.MethodPut:
			var body struct {
				ServerID    string `json:"serverId"`
				ServerURL   string `json:"serverUrl"`
				AccessToken string `json:"accessToken"`
				Scope       string `json:"scope"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
				return
			}
			if err := s.SaveToken(body.ServerID, body.ServerURL, body.AccessToken, body.Scope); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"saved": true, "serverId": strings.TrimSpace(body.ServerID)})
		case http.MethodDelete:
			id := strings.TrimSpace(r.URL.Query().Get("id"))
			if err := s.DeleteToken(id); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"removed": true, "serverId": id})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		}
	}))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
