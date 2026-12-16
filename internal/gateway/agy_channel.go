package gateway

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/runner"
)

// Desktop-only. Neither the endpoint nor the status exposes proxy addresses.
func (g *Gateway) handleAgyChannel(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if isRemoteRequest(r) {
		writeJSONError(w, http.StatusForbidden, "desktop only")
		return
	}
	var input struct {
		StrictProxy *bool `json:"strictProxy"`
		Reset       bool  `json:"reset"`
	}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		dec.DisallowUnknownFields()
		if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF || (input.StrictProxy != nil) == input.Reset {
			writeJSONError(w, http.StatusBadRequest, "specify strictProxy or reset")
			return
		}
		if input.StrictProxy != nil && agentcli.SetAgyStrictProxy(*input.StrictProxy) != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not update proxy setting")
			return
		}
	default:
		w.Header().Set("Allow", "GET, PUT")
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var until int64
	var probing bool
	if g.runner != nil {
		until, probing = g.runner.AgyChannelStatus(input.Reset)
	}
	status := map[string]any{"strictProxy": agentcli.AgyStrictProxy(), "cooldownUntil": until, "probing": probing}
	if model := r.URL.Query().Get("geminiModel"); r.Method == http.MethodGet && model != "" {
		// Gemini CLI may be standalone or an agy alias. Use the same resolver
		// as a real turn, but never launch a probe or expose the binary path.
		_, status["usesAgy"] = runner.ResolveGeminiTurnBinary(model)
	}
	writeJSON(w, 200, status)
}
