package handoff

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

func (g *Service) handleLocalCLIImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req LocalCLIImportRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, LocalCLIImportResponse{Error: "Invalid JSON payload"})
		return
	}
	switch req.ToolID {
	case ExternalToolCodex:
		switch req.Mode {
		case "":
			writeJSON(w, http.StatusOK, selectCodexCLIProvider())
		case "direct":
			g.clearDismissedExternalProviders("openai")
			writeJSON(w, http.StatusOK, g.importCodexCLIProvider())
		default:
			writeJSON(w, http.StatusBadRequest, LocalCLIImportResponse{
				ToolID: string(req.ToolID),
				Error:  "Unsupported Codex import mode",
			})
		}
	case ExternalToolOpenCode:
		resp := g.importOpenCodeCLIProviderWithOptions(req.Overwrite)
		if resp.OK && strings.TrimSpace(resp.ProviderID) != "" {
			g.clearDismissedExternalProviders(resp.ProviderID)
		}
		writeJSON(w, http.StatusOK, resp)
	case ExternalToolGrok:
		g.clearDismissedExternalProviders("grok-cli")
		writeJSON(w, http.StatusOK, g.importGrokCLIProvider())
	case ExternalToolClaude:
		g.clearDismissedExternalProviders("claude-code")
		writeJSON(w, http.StatusOK, g.importClaudeCLIProvider())
	case ExternalToolGemini:
		g.clearDismissedExternalProviders("google")
		writeJSON(w, http.StatusOK, g.importGeminiCLIProvider())
	case ExternalToolCodeBuddy, ExternalToolTrae, ExternalToolQoder:
		writeJSON(w, http.StatusOK, LocalCLIImportResponse{
			OK:     false,
			ToolID: string(req.ToolID),
			Error:  "请通过「会话接管」导入历史会话与记忆 (Please use Session Handoff to import local conversations and memory)",
		})
	default:
		writeJSON(w, http.StatusOK, LocalCLIImportResponse{
			Error: "Unsupported toolID: " + string(req.ToolID),
		})
	}
}
