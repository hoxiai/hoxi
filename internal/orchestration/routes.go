package orchestration

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
)

func (s *Service) handlePlans(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if sessionID := strings.TrimSpace(r.URL.Query().Get("session")); sessionID != "" {
			writeOrchestrationJSON(w, http.StatusOK, s.ListBySession(sessionID))
			return
		}
		writeOrchestrationJSON(w, http.StatusOK, s.List(r.URL.Query().Get("directory")))
	case http.MethodPost:
		var request PlanRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 512<<10)).Decode(&request); err != nil {
			writeOrchestrationError(w, http.StatusBadRequest, "invalid orchestration request")
			return
		}
		plan, err := s.Create(request)
		if err != nil {
			writeOrchestrationError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeOrchestrationJSON(w, http.StatusOK, plan)
	default:
		writeOrchestrationError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Service) handlePlan(w http.ResponseWriter, r *http.Request) {
	sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/hoxi/orchestration/plans/"), "/")
	parts := strings.SplitN(sub, "/", 2)
	id := strings.TrimSpace(parts[0])
	action := ""
	if len(parts) > 1 {
		action = strings.TrimSpace(parts[1])
	}
	if id == "" {
		writeOrchestrationError(w, http.StatusBadRequest, "plan id is required")
		return
	}
	switch {
	case action == "" && r.Method == http.MethodGet:
		plan, ok := s.Get(id)
		if !ok {
			writeOrchestrationError(w, http.StatusNotFound, "orchestration plan not found")
			return
		}
		writeOrchestrationJSON(w, http.StatusOK, plan)
	case action == "cancel" && r.Method == http.MethodPost:
		plan, err := s.Cancel(id)
		if err != nil {
			writeOrchestrationError(w, http.StatusNotFound, err.Error())
			return
		}
		writeOrchestrationJSON(w, http.StatusOK, plan)
	case action == "retry" && r.Method == http.MethodPost:
		plan, err := s.Retry(id)
		if err != nil {
			switch {
			case errors.Is(err, ErrPlanNotFound):
				writeOrchestrationError(w, http.StatusNotFound, err.Error())
			case errors.Is(err, ErrPlanActive), errors.Is(err, ErrPlanStopping), errors.Is(err, ErrPlanMergeInProgress), errors.Is(err, ErrPlanAlreadySucceeded):
				writeOrchestrationError(w, http.StatusConflict, err.Error())
			default:
				writeOrchestrationError(w, http.StatusInternalServerError, err.Error())
			}
			return
		}
		writeOrchestrationJSON(w, http.StatusOK, plan)
	case action == "merge" && r.Method == http.MethodPost:
		var req struct {
			SessionID string `json:"sessionID"`
		}
		if r.Body != nil {
			_ = json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req)
		}
		plan, err := s.Merge(id, req.SessionID)
		if err != nil {
			switch {
			case errors.Is(err, ErrPlanNotFound):
				writeOrchestrationError(w, http.StatusNotFound, err.Error())
			case errors.Is(err, ErrTargetSessionRequired), errors.Is(err, ErrTargetSessionMismatch):
				writeOrchestrationError(w, http.StatusBadRequest, err.Error())
			case errors.Is(err, ErrPlanNotSucceeded), errors.Is(err, ErrPlanNotIsolated):
				writeOrchestrationError(w, http.StatusConflict, err.Error())
			default:
				writeOrchestrationError(w, http.StatusConflict, err.Error())
			}
			return
		}
		writeOrchestrationJSON(w, http.StatusOK, plan)
	default:
		writeOrchestrationError(w, http.StatusNotFound, "unknown orchestration endpoint")
	}
}

func writeOrchestrationJSON(w http.ResponseWriter, status int, value interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeOrchestrationError(w http.ResponseWriter, status int, message string) {
	writeOrchestrationJSON(w, status, map[string]string{"error": message})
}

type scopeNormalizeTaskInput struct {
	Directory   string   `json:"directory,omitempty"`
	TargetPaths []string `json:"targetPaths,omitempty"`
}

type scopeNormalizeRequest struct {
	Directory       string                    `json:"directory"`
	ParentSessionID string                    `json:"parentSessionID,omitempty"`
	Tasks           []scopeNormalizeTaskInput `json:"tasks"`
}

type scopeNormalizeTaskOutput struct {
	WorkspaceDir string   `json:"workspaceDir,omitempty"`
	Directory    string   `json:"directory,omitempty"`
	TargetPaths  []string `json:"targetPaths,omitempty"`
	Valid        bool     `json:"valid"`
}

type scopeNormalizeResponse struct {
	Directory string                     `json:"directory"`
	Tasks     []scopeNormalizeTaskOutput `json:"tasks"`
}

func (s *Service) handleNormalizeScope(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOrchestrationError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req scopeNormalizeRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req); err != nil {
		writeOrchestrationError(w, http.StatusBadRequest, "invalid scope normalization request")
		return
	}
	planDir := strings.TrimSpace(req.Directory)
	if planDir == "" {
		writeOrchestrationError(w, http.StatusBadRequest, "directory is required")
		return
	}
	if canon, err := canonicalDirectory(planDir); err == nil {
		planDir = canon
	} else {
		planDir = filepath.Clean(planDir)
	}
	if len(req.Tasks) > 200 {
		writeOrchestrationError(w, http.StatusBadRequest, "too many tasks to normalize")
		return
	}
	additionalRoots := s.allowedWorkspaceRoots(planDir, req.ParentSessionID)
	out := make([]scopeNormalizeTaskOutput, len(req.Tasks))
	for i, task := range req.Tasks {
		entry := scopeNormalizeTaskOutput{Valid: true}
		taskRoot := planDir
		if dir := strings.TrimSpace(task.Directory); dir != "" {
			if normDir, err := normalizeTaskScopePath(planDir, dir); err == nil {
				entry.Directory = normDir
			} else if root, rel, ok := matchAdditionalRoot(additionalRoots, dir); ok {
				taskRoot = root
				entry.WorkspaceDir = root
				entry.Directory = joinAdditionalRootPath(root, rel)
			} else {
				entry.Directory = dir
				entry.Valid = false
			}
		}
		if len(task.TargetPaths) > 64 {
			entry.TargetPaths = append([]string(nil), task.TargetPaths...)
			entry.Valid = false
		} else if len(task.TargetPaths) > 0 {
			if strings.TrimSpace(task.Directory) == "" {
				if inferred := inferAdditionalRootForTargets(planDir, additionalRoots, task.TargetPaths); inferred != "" {
					taskRoot = inferred
					entry.WorkspaceDir = inferred
					entry.Directory = inferred
				}
			}
			normTargets := make([]string, 0, len(task.TargetPaths))
			seen := make(map[string]bool, len(task.TargetPaths))
			for _, rawTarget := range task.TargetPaths {
				trimmed := strings.TrimSpace(rawTarget)
				if trimmed == "" {
					entry.Valid = false
					continue
				}
				normTarget, err := normalizeTaskScopePath(taskRoot, trimmed)
				if err != nil {
					entry.Valid = false
					normTarget = trimmed
				}
				if !seen[normTarget] {
					seen[normTarget] = true
					normTargets = append(normTargets, normTarget)
				}
			}
			entry.TargetPaths = normTargets
		}
		out[i] = entry
	}
	writeOrchestrationJSON(w, http.StatusOK, scopeNormalizeResponse{
		Directory: planDir,
		Tasks:     out,
	})
}
