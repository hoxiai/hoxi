package gateway

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/hoxiai/hoxi/internal/agentcli"
)

// Desktop-only. Neither the endpoint nor the status exposes proxy addresses.
func (g *Gateway) handleAgyChannel(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if isRemoteRequest(r) {
		writeJSONError(w, http.StatusForbidden, "desktop only")
		return
	}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		var input struct {
			StrictProxy *bool `json:"strictProxy"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		dec.DisallowUnknownFields()
		if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF || input.StrictProxy == nil {
			writeJSONError(w, http.StatusBadRequest, "specify strictProxy")
			return
		}
		if agentcli.SetAgyStrictProxy(*input.StrictProxy) != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not update proxy setting")
			return
		}
	default:
		w.Header().Set("Allow", "GET, PUT")
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"strictProxy": agentcli.AgyStrictProxy()})
}
