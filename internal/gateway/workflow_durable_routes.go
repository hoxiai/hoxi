package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/hoxiai/hoxi/internal/workflow"
)

func (g *Gateway) registerDurableWorkflowRoutes() {
	if g == nil || g.mux == nil {
		return
	}
	g.mux.HandleFunc("/api/hoxi/workflows/runs", g.handleDurableWorkflowRuns)
	g.mux.HandleFunc("/api/hoxi/workflows/runs/", g.handleDurableWorkflowRunItem)
	g.mux.HandleFunc("/api/hoxi/workflows/locks", g.handleDurableWorkflowLocks)
}

func (g *Gateway) validateDurableWorkflowDirectory(rawDir, sessionID string) (string, int, error) {
	dir := strings.TrimSpace(rawDir)
	if dir == "" {
		return "", http.StatusBadRequest, errors.New("directory is required")
	}
	if !filepath.IsAbs(dir) {
		return "", http.StatusBadRequest, errors.New("directory must be an absolute path")
	}
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		return "", http.StatusBadRequest, errors.New("directory does not exist")
	}
	allowed := g.tunnelFilePathAllowed(dir, sessionID)
	if !allowed && strings.TrimSpace(sessionID) != "" && g.runner != nil && g.runner.Store() != nil {
		if rec, ok := g.runner.Store().Meta(strings.TrimSpace(sessionID)); ok {
			if (rec.WorktreePath != "" && isPathWithinDir(rec.WorktreePath, dir)) ||
				(rec.ProjectDir != "" && isPathWithinDir(rec.ProjectDir, dir)) {
				allowed = true
			}
		}
	}
	if !allowed {
		return "", http.StatusForbidden, errors.New("directory is outside registered workspaces")
	}
	return filepath.Clean(dir), http.StatusOK, nil
}

func (g *Gateway) handleDurableWorkflowRuns(w http.ResponseWriter, r *http.Request) {
	if err := g.verifyStrictDesktopTokenRequest("Durable workflow management")(r); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		limit := 100
		if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 {
				limit = n
			}
		}
		sessionID := strings.TrimSpace(q.Get("sessionId"))
		st := g.DurableWorkflowStore()
		runs := st.List(workflow.RunFilter{
			Status:    workflow.RunStatus(strings.TrimSpace(q.Get("status"))),
			SessionID: sessionID,
			AppID:     strings.TrimSpace(q.Get("appId")),
			StoreID:   strings.TrimSpace(q.Get("storeId")),
			Limit:     limit,
		})
		recovery := st.RecoveryMetadata(sessionID)
		writeJSON(w, http.StatusOK, map[string]any{
			"runs":            runs,
			"resumableRunIds": recovery.ResumableRunIDs,
			"recovery":        recovery,
		})
	case http.MethodPost:
		var body struct {
			SessionID      string                `json:"sessionId"`
			Directory      string                `json:"directory"`
			Runtime        string                `json:"runtime"`
			Mode           string                `json:"mode"`
			MessageID      string                `json:"messageId"`
			AppID          string                `json:"appId"`
			StoreID        string                `json:"storeId"`
			LeaseID        string                `json:"leaseId"`
			Script         string                `json:"script"`
			Args           map[string]any        `json:"args"`
			TimeoutSeconds int                   `json:"timeoutSeconds"`
			ResumePolicy   workflow.ResumePolicy `json:"resumePolicy"`
			Checkpoint     map[string]any        `json:"checkpoint"`
			Wait           bool                  `json:"wait"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid durable workflow payload")
			return
		}
		validDir, code, dirErr := g.validateDurableWorkflowDirectory(body.Directory, body.SessionID)
		if dirErr != nil {
			writeJSONError(w, code, dirErr.Error())
			return
		}
		run, err := g.StartDurableWorkflow(r.Context(), workflow.CreateRunInput{
			SessionID:      body.SessionID,
			Directory:      validDir,
			Runtime:        body.Runtime,
			Mode:           body.Mode,
			MessageID:      body.MessageID,
			AppID:          body.AppID,
			StoreID:        body.StoreID,
			LeaseID:        body.LeaseID,
			Script:         body.Script,
			Args:           body.Args,
			TimeoutSeconds: body.TimeoutSeconds,
			ResumePolicy:   body.ResumePolicy,
			Checkpoint:     body.Checkpoint,
		}, body.Wait)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		status := http.StatusAccepted
		if body.Wait {
			status = http.StatusOK
		}
		writeJSON(w, status, map[string]any{"ok": true, "run": run})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "GET or POST required")
	}
}

func (g *Gateway) handleDurableWorkflowRunItem(w http.ResponseWriter, r *http.Request) {
	if err := g.verifyStrictDesktopTokenRequest("Durable workflow management")(r); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/hoxi/workflows/runs/"), "/")
	id, action, hasAction := strings.Cut(rest, "/")
	id = strings.TrimSpace(id)
	if id == "" {
		writeJSONError(w, http.StatusNotFound, "workflow run id required")
		return
	}
	if !hasAction {
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
			return
		}
		run, ok := g.DurableWorkflowStore().Get(id)
		if !ok {
			writeJSONError(w, http.StatusNotFound, workflow.ErrRunNotFound.Error())
			return
		}
		writeJSON(w, http.StatusOK, run)
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	switch action {
	case "resume":
		var body struct {
			Wait bool `json:"wait"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&body)
		run, err := g.ResumeDurableWorkflow(r.Context(), id, body.Wait)
		if err != nil {
			if errors.Is(err, workflow.ErrRunNotFound) {
				writeJSONError(w, http.StatusNotFound, err.Error())
				return
			}
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "run": run})
	case "cancel":
		var body struct {
			Reason string `json:"reason"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&body)
		run, err := g.CancelDurableWorkflow(id, body.Reason)
		if err != nil {
			if errors.Is(err, workflow.ErrRunNotFound) {
				writeJSONError(w, http.StatusNotFound, err.Error())
				return
			}
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "run": run})
	default:
		writeJSONError(w, http.StatusNotFound, "unknown workflow run action")
	}
}

func (g *Gateway) handleDurableWorkflowLocks(w http.ResponseWriter, r *http.Request) {
	if err := g.verifyStrictDesktopTokenRequest("Durable workflow locks")(r); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"locks": g.StoreLockManager().List(),
	})
}
