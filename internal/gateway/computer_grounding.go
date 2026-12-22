package gateway

import (
	"net/http"

	"github.com/hoxiai/hoxi/internal/computer"
)

func (g *Gateway) handleComputerGrounding(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"grounding": g.computer.GroundingConfig()})
	case http.MethodPut:
		var req computer.GroundingConfig
		if err := decodeComputerJSON(w, r, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_grounding_config")
			return
		}
		saved, err := g.computer.SetGroundingConfig(req)
		if err != nil {
			status := http.StatusInternalServerError
			if err.Error() == "grounding_model_required" {
				status = http.StatusBadRequest
			}
			writeJSONError(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"grounding": saved})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "GET_or_PUT_required")
	}
}
