package runner

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/sandbox"
)

// CreateSessionRequest describes a new Hoxi conversation: the JSON body of
// POST /api/hoxi/runner/sessions, also used in process (e.g. by convoys).
type CreateSessionRequest struct {
	Title          string   `json:"title"`
	Directory      string   `json:"directory"`
	ParentID       string   `json:"parentID,omitempty"`
	ScheduleID     string   `json:"scheduleID,omitempty"`
	Surface        string   `json:"surface"`
	Runtime        string   `json:"runtime"`
	ModelID        string   `json:"modelID"`
	ProviderID     string   `json:"providerID"`
	Mode           string   `json:"mode"`
	Agent          string   `json:"agent,omitempty"`
	SandboxMode    string   `json:"sandboxMode"`
	BaseCommit     string   `json:"baseCommit,omitempty"`
	CommandSandbox bool     `json:"commandSandbox"`
	ReadOnlyPaths  []string `json:"readOnlyPaths,omitempty"`
	DeniedPaths    []string `json:"deniedPaths,omitempty"`
	WritablePaths  []string `json:"writablePaths,omitempty"`
	DeniedTools    []string `json:"deniedTools,omitempty"`
}

func (s *Service) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	var body CreateSessionRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid session request")
		return
	}
	info, status, err := s.CreateSession(body, r.URL.Query().Get("directory"))
	if err != nil {
		writeJSONError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// CreateSession provisions and stores a new conversation; directory is the
// fallback project directory when body.Directory is empty.
func (s *Service) CreateSession(body CreateSessionRequest, directory string) (SessionInfo, int, error) {

	rt := strings.TrimSpace(body.Runtime)
	if rt == "" {
		rt = string(RuntimeNative)
	}
	if !IsValidRuntime(rt) && rt != string(RuntimeOpenCode) {
		return SessionInfo{}, http.StatusBadRequest, errors.New("unsupported runner runtime: " + rt)
	}
	projDir := strings.TrimSpace(body.Directory)
	if projDir == "" {
		projDir = strings.TrimSpace(directory)
	}
	if projDir == "" {
		projDir = s.rootDir
	}

	projDir, err := filepath.Abs(projDir)
	if err == nil {
		_, err = existingDirectory(projDir)
	}
	if err != nil {
		return SessionInfo{}, http.StatusBadRequest, err
	}
	sandboxMode, commandSandbox, err := s.unattendedSessionShape(body.SandboxMode, body.CommandSandbox)
	if err != nil {
		return SessionInfo{}, http.StatusBadRequest, err
	}
	baseCommit, err := normalizeBaseCommitRef(body.BaseCommit)
	if err != nil {
		return SessionInfo{}, http.StatusBadRequest, err
	}
	readOnlyPaths, writablePaths, err := normalizeCreatePathScope(projDir, body.ReadOnlyPaths, body.DeniedPaths, body.WritablePaths)
	if err != nil {
		return SessionInfo{}, http.StatusBadRequest, err
	}
	if (len(readOnlyPaths) > 0 || len(writablePaths) > 0) && !commandSandbox && sandbox.CanApply() {
		commandSandbox = true
	}
	surface := NormalizeSessionSurface(body.Surface, projDir)
	projectID, err := s.resolveSessionProjectID(projDir, surface, body.ParentID)
	if err != nil {
		return SessionInfo{}, http.StatusBadRequest, err
	}
	sessionID := GenerateRunnerSessionID(rt)

	modelID := strings.TrimSpace(body.ModelID)
	if modelID == "" {
		switch rt {
		case string(RuntimeClaudeCode):
			if ms := DiscoverClaudeModels(); len(ms) > 0 {
				modelID = ms[0].ID
			}
		case string(RuntimeGeminiCLI):
			if ms := DiscoverGeminiModels(); len(ms) > 0 {
				modelID = ms[0].ID
			}
		case string(RuntimeCodeBuddy):
			if ms := agentcli.DiscoverCodeBuddyModels(); len(ms) > 0 {
				modelID = ms[0].ID
			}
		case string(RuntimeQoder):
			if ms := agentcli.DiscoverQoderModels(); len(ms) > 0 {
				modelID = ms[0].ID
			}
		case string(RuntimeCodex):
			if snap := agentcli.DiscoverCodexCatalog(false); snap.DefaultModel != "" {
				modelID = snap.DefaultModel
			}
		case string(RuntimeOpenCode):
			if ms := agentcli.DiscoverOpenCodeCLIModelsWithRefresh(false); len(ms) > 0 {
				modelID = ms[0].ID
			}
		case string(RuntimeNative):
			// Native sessions use the user's configured provider/model or "auto".
		default:
			if ms, _, _ := DiscoverAgyModels(); len(ms) > 0 {
				modelID = ms[0].ID
			}
		}
	}
	provID := strings.TrimSpace(body.ProviderID)
	if provID == "" {
		if rt == string(RuntimeNative) {
			provID = "auto"
		} else {
			provID = rt
		}
	}
	title := strings.TrimSpace(body.Title)
	if title == "" {
		switch rt {
		case string(RuntimeClaudeCode):
			title = "Claude Code Session"
		case string(RuntimeGeminiCLI):
			title = "Gemini CLI Session"
		case string(RuntimeCodeBuddy):
			title = "CodeBuddy Session"
		case string(RuntimeQoder):
			title = "Qoder Session"
		case string(RuntimeCodex):
			title = "Codex CLI Session"
		case string(RuntimeOpenCode):
			title = "OpenCode CLI Session"
		case string(RuntimeNative):
			title = "Hoxi Native Session"
		default:
			title = "Antigravity Session"
		}
	}
	now := time.Now().UnixMilli()
	rec := SessionRecord{
		ID:             sessionID,
		ProjectID:      projectID,
		ParentID:       strings.TrimSpace(body.ParentID),
		ScheduleID:     strings.TrimSpace(body.ScheduleID),
		Surface:        surface,
		Runtime:        rt,
		ProjectDir:     projDir,
		SandboxMode:    sandboxMode,
		BaseCommit:     baseCommit,
		CommandSandbox: commandSandbox,
		ReadOnlyPaths:  readOnlyPaths,
		WritablePaths:  writablePaths,
		DeniedTools:    normalizeDeniedTools(body.DeniedTools),
		ModelID:        modelID,
		ProviderID:     provID,
		Mode:           firstNonEmptyStr(body.Mode, "build"),
		Agent:          strings.TrimSpace(body.Agent),
		Title:          title,
		CreatedAt:      now,
		UpdatedAt:      now,
		Turns:          []MessageTurn{},
	}
	if err := s.provisionSessionDirectory(&rec); err != nil {
		return SessionInfo{}, http.StatusBadRequest, err
	}
	if err := s.store.Put(rec); err != nil {
		return SessionInfo{}, http.StatusInternalServerError, err
	}
	info := s.sessionInfo(rec)
	s.broadcast(sessionID, SSEEvent{
		Type:       "session.created",
		Properties: map[string]interface{}{"info": info},
	})
	return info, http.StatusOK, nil
}

func (s *Service) resolveSessionProjectID(projDir, surface, parentID string) (string, error) {
	if pid := strings.TrimSpace(parentID); pid != "" && s.store != nil && s.projectResolver != nil {
		if parent, ok := s.store.Meta(pid); ok {
			parentProjID := strings.TrimSpace(parent.ProjectID)
			if canon, ok := s.canonicalProjectID(parentProjID); ok && canon != "" {
				parentProjID = canon
			}
			if parentProjID != "" && s.dirInProjectRoots(parentProjID, projDir) {
				return parentProjID, nil
			}
		}
	}
	return s.ensureProjectIDWithSurface(projDir, surface)
}

func (s *Service) dirInProjectRoots(projectID, dir string) bool {
	if s == nil || s.projectResolver == nil || strings.TrimSpace(projectID) == "" || strings.TrimSpace(dir) == "" {
		return false
	}
	target := normalizeComparePath(dir)
	if resolved, ok := resolvePathWithSymlinks(dir, 0); ok {
		target = normalizeComparePath(resolved)
	}
	if target == "" {
		return false
	}
	for _, rawRoot := range s.projectResolver.ProjectRoots(projectID) {
		root := strings.TrimSpace(rawRoot)
		if root == "" {
			continue
		}
		comp := normalizeComparePath(root)
		if resolved, ok := resolvePathWithSymlinks(root, 0); ok {
			comp = normalizeComparePath(resolved)
		}
		if comp != "" && comp == target {
			return true
		}
	}
	return false
}

// isPlaceholderSessionTitle reports whether title is an auto-generated default
// that may safely be replaced by an automatic prompt/engine summary.
func isPlaceholderSessionTitle(title string) bool {
	trimmed := strings.TrimSpace(title)
	switch trimmed {
	case "",
		"新会话",
		"新建会话",
		"新对话",
		"新话题",
		"新建话题",
		"未命名",
		"未命名会话",
		"图片会话":
		return true
	}
	lower := strings.ToLower(trimmed)
	switch lower {
	case "new session",
		"new thread",
		"new dialogue",
		"untitled",
		"untitled thread",
		"image session",
		"image prompt",
		"hoxi native session",
		"claude code session",
		"antigravity session",
		"gemini cli session",
		"codebuddy session",
		"qoder session",
		"codex session",
		"codex cli session",
		"opencode session",
		"opencode cli session":
		return true
	}
	return strings.HasPrefix(lower, "new session -") || strings.HasPrefix(lower, "child session -")
}

// stripLeadingReferencedFoldersHeader strips Hoxi's leading `Referenced folders:`
// prompt header so derived session titles use the user's actual request text
// (or fall back to the first folder label when no prose follows).
func stripLeadingReferencedFoldersHeader(text string) (body string, firstFolder string) {
	trimmed := strings.TrimLeft(text, "\r\n")
	if !strings.HasPrefix(trimmed, "Referenced folders:\n") && !strings.HasPrefix(trimmed, "Referenced folders:\r\n") {
		return text, ""
	}
	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	cursor := 1
	count := 0
	for cursor < len(lines) {
		line := lines[cursor]
		if line == "" {
			break
		}
		var label string
		switch {
		case strings.HasPrefix(line, "- `.` (workspace root: `") && strings.HasSuffix(line, "`)"):
			raw := strings.TrimSuffix(strings.TrimPrefix(line, "- `.` (workspace root: `"), "`)")
			label = filepath.Base(raw)
		case strings.HasPrefix(line, "- `") && strings.HasSuffix(line, "` (workspace folder)"):
			label = strings.TrimSuffix(strings.TrimPrefix(line, "- `"), "` (workspace folder)")
		case strings.HasPrefix(line, "- `") && strings.HasSuffix(line, "` (external folder outside workspace)"):
			raw := strings.TrimSuffix(strings.TrimPrefix(line, "- `"), "` (external folder outside workspace)")
			label = filepath.Base(raw)
		default:
			return text, ""
		}
		if label == "" || strings.Contains(label, "`") {
			return text, ""
		}
		if firstFolder == "" {
			firstFolder = label
		}
		count++
		cursor++
	}
	if count == 0 {
		return text, ""
	}
	for cursor < len(lines) && lines[cursor] == "" {
		cursor++
	}
	return strings.Join(lines[cursor:], "\n"), firstFolder
}
