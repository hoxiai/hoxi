package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hoxiai/hoxi/internal/sandbox"
)

// The /api/hoxi/sessions collection: Hoxi conversations plus the OpenCode
// sessions Hoxi has not adopted yet. Engine handles never appear as chats.
// Per-session routes are mapped onto their owner by the gateway.

// OwnsSession reports whether Hoxi's store is the source of truth for id.
func (s *Service) OwnsSession(id string) bool {
	if _, ok := s.store.Meta(id); ok {
		return true
	}
	if (s.openCode == nil || !s.openCode.Available()) && s.tryMigrateSingleOpenCodeSession(id) {
		return true
	}
	return false
}

// SessionModel returns the persisted providerID and modelID for a session.
func (s *Service) SessionModel(id string) (providerID, modelID string) {
	if s == nil || s.store == nil {
		return "", ""
	}
	rec, ok := s.store.Meta(strings.TrimSpace(id))
	if !ok {
		return "", ""
	}
	return strings.TrimSpace(rec.ProviderID), strings.TrimSpace(rec.ModelID)
}

func (s *Service) openCodeRaw(ctx context.Context, method, path string, query url.Values, body []byte) (int, []byte, error) {
	return s.openCode.Raw(ctx, method, path, query, body)
}

func directoryQuery(directory string, extra url.Values) url.Values {
	q := url.Values{}
	for k, v := range extra {
		q[k] = v
	}
	if strings.TrimSpace(directory) != "" {
		q.Set("directory", directory)
	}
	return q
}

func (s *Service) handleConversationsRoot(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		directory := r.URL.Query().Get("directory")
		projectID := strings.TrimSpace(r.URL.Query().Get("projectID"))
		surface := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("surface")))
		if projectID == "" && directory != "" {
			if resolved, ok := s.projectIDForDirectory(directory); ok {
				projectID = resolved
			}
		}
		writeJSON(w, http.StatusOK, s.listConversationsWithSurface(r.Context(), projectID, directory, surface))
	case http.MethodPost:
		s.handleConversationCreate(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// listConversationsWithSurface degrades to Hoxi's own sessions when OpenCode is down.
func (s *Service) listConversationsWithSurface(ctx context.Context, projectID, directory, surfaceFilter string) []json.RawMessage {
	type entry struct {
		updated int64
		raw     json.RawMessage
	}
	var entries []entry
	owned := make(map[string]bool)
	engineToHoxi := make(map[string]string)
	for _, rec := range s.healAndListProjectRecords(projectID, directory) {
		info := s.sessionInfo(rec)
		owned[info.ID] = true
		if info.ExternalID != "" {
			engineToHoxi[info.ExternalID] = info.ID
		}
		for _, ocID := range rec.OpenCodeIDs {
			if ocID != "" {
				engineToHoxi[ocID] = info.ID
			}
		}
		for _, childID := range rec.OpenCodeChildIDs {
			if childID != "" {
				engineToHoxi[childID] = info.ID
			}
		}
		if (surfaceFilter == "work" || surfaceFilter == "code") && info.Surface != surfaceFilter {
			continue
		}
		resolved, _ := s.fillDerivedSessionTitle(rec)
		info.Title = resolved.Title
		raw, err := json.Marshal(info)
		if err != nil {
			continue
		}
		entries = append(entries, entry{info.Time.Updated, raw})
	}
	if s.openCode != nil && s.openCode.Available() {
		engineDirs := s.conversationDirectories(projectID, directory)
		batches := make([][]json.RawMessage, len(engineDirs))
		runIndexedByDirs(engineDirs, func(i int, engineDir string) {
			status, raw, err := s.openCodeRaw(ctx, http.MethodGet, "/session", directoryQuery(engineDir, url.Values{"limit": {"200"}}), nil)
			var items []json.RawMessage
			if err == nil && status == http.StatusOK && json.Unmarshal(raw, &items) == nil {
				batches[i] = items
			}
		})
		resolvedProjectByDir := make(map[string]string)
		projectForDir := func(d string) string {
			d = strings.TrimSpace(d)
			if d == "" {
				return ""
			}
			if id, ok := resolvedProjectByDir[d]; ok {
				return id
			}
			id, _ := s.projectIDForDirectory(d)
			resolvedProjectByDir[d] = id
			return id
		}
		seenEngine := make(map[string]bool)
		for i, engineDir := range engineDirs {
			items := batches[i]
			if len(items) == 0 {
				continue
			}
			normEngineDir := normalizeComparePath(engineDir)
			baseProjectID := projectID
			if baseProjectID == "" {
				baseProjectID = projectForDir(engineDir)
			}
			for _, item := range items {
				var info struct {
					ID        string `json:"id"`
					ParentID  string `json:"parentID"`
					Directory string `json:"directory"`
					Surface   string `json:"surface"`
					Time      struct {
						Updated int64 `json:"updated"`
					} `json:"time"`
					Metadata map[string]interface{} `json:"metadata"`
				}
				if json.Unmarshal(item, &info) != nil || info.ID == "" || owned[info.ID] || seenEngine[info.ID] ||
					info.Metadata["hoxiConversation"] != nil {
					continue
				}
				parentHoxiID := engineToHoxi[strings.TrimSpace(info.ParentID)]
				if parentHoxiID == "" {
					if v, ok := s.openCodeChildParent.Load(info.ID); ok {
						parentHoxiID = v
					}
				}
				if s.IsManagedOpenCodeSession(info.ID) && !s.isManagedOpenCodeChild(info.ID) && parentHoxiID == "" {
					continue
				}
				entryProjectID := baseProjectID
				itemProjectID := ""
				itemDir := strings.TrimSpace(info.Directory)
				if itemDir != "" {
					itemProjectID = projectForDir(itemDir)
					// OpenCode may return sessions from nested directories that share
					// its git workspace. Filter by the session's own directory instead
					// of trusting the query root.
					if entryProjectID != "" && itemProjectID != "" && itemProjectID != entryProjectID {
						continue
					}
					if entryProjectID != "" && itemProjectID == "" &&
						normalizeComparePath(itemDir) != normEngineDir {
						continue
					}
				}
				if entryProjectID == "" {
					entryProjectID = itemProjectID
				}
				inferredSurface := NormalizeSessionSurface(info.Surface, firstNonEmptyStr(itemDir, engineDir))
				if (surfaceFilter == "work" || surfaceFilter == "code") && inferredSurface != surfaceFilter {
					continue
				}
				seenEngine[info.ID] = true
				entries = append(entries, entry{info.Time.Updated, withProjectIDAndSurface(item, entryProjectID, inferredSurface, parentHoxiID)})
			}
		}
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].updated > entries[j].updated })
	out := make([]json.RawMessage, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.raw)
	}
	return out
}

// projectScopeDirectory supplies a legacy path fallback when a request only
// carries a project ID.
func (s *Service) projectScopeDirectory(projectID, directory string) string {
	if strings.TrimSpace(directory) != "" || projectID == "" || s.projectResolver == nil {
		return directory
	}
	if roots := s.projectResolver.ProjectRoots(projectID); len(roots) > 0 {
		return roots[0]
	}
	return directory
}

// conversationDirectories lists the engine roots that belong to one project.
// Falling back to the request directory keeps legacy/unresolved projects and
// the global feed working while still covering every folder of a multi-root
// project.
func (s *Service) conversationDirectories(projectID, directory string) []string {
	var dirs []string
	seen := make(map[string]bool)
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if seen[dir] {
			return
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}
	if projectID != "" && s.projectResolver != nil {
		for _, root := range s.projectResolver.ProjectRoots(projectID) {
			add(root)
		}
	}
	if len(dirs) == 0 {
		add(directory)
	}
	return dirs
}

// withProjectID gives unadopted OpenCode sessions the same stable attribution
// as Hoxi-owned conversations before they are adopted.
func withProjectIDAndSurface(item json.RawMessage, projectID, surface, parentHoxiID string) json.RawMessage {
	var object map[string]json.RawMessage
	if json.Unmarshal(item, &object) != nil {
		return item
	}
	changed := false
	if strings.TrimSpace(projectID) != "" {
		if _, exists := object["projectID"]; !exists {
			if raw, err := json.Marshal(projectID); err == nil {
				object["projectID"] = raw
				changed = true
			}
		}
	}
	if strings.TrimSpace(surface) != "" {
		if _, exists := object["surface"]; !exists {
			if raw, err := json.Marshal(surface); err == nil {
				object["surface"] = raw
				changed = true
			}
		}
	}
	if strings.TrimSpace(parentHoxiID) != "" {
		if raw, err := json.Marshal(parentHoxiID); err == nil {
			object["parentID"] = raw
			changed = true
		}
	}
	if !changed {
		return item
	}
	merged, err := json.Marshal(object)
	if err != nil {
		return item
	}
	return merged
}

func (s *Service) handleConversationStatuses(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	directory := r.URL.Query().Get("directory")
	projectID := strings.TrimSpace(r.URL.Query().Get("projectID"))
	if projectID == "" && directory != "" {
		if resolved, ok := s.projectIDForDirectory(directory); ok {
			projectID = resolved
		}
	}
	writeJSON(w, http.StatusOK, s.conversationStatuses(r.Context(), projectID, directory))
}

// conversationStatuses reports engine-handle activity under the conversation
// ID only, via the runner's own process table.
func (s *Service) conversationStatuses(ctx context.Context, projectID, directory string) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage)
	if s.openCode != nil && s.openCode.Available() {
		engineDirs := s.conversationDirectories(projectID, directory)
		batches := make([]map[string]json.RawMessage, len(engineDirs))
		runIndexedByDirs(engineDirs, func(i int, engineDir string) {
			status, raw, err := s.openCodeRaw(ctx, http.MethodGet, "/session/status", directoryQuery(engineDir, nil), nil)
			var engine map[string]json.RawMessage
			if err == nil && status == http.StatusOK && json.Unmarshal(raw, &engine) == nil {
				batches[i] = engine
			}
		})
		for i, engineDir := range engineDirs {
			for id, st := range batches[i] {
				if !s.IsManagedOpenCodeSession(id) || s.isManagedOpenCodeChild(id) {
					var parsed SessionStatus
					if json.Unmarshal(st, &parsed) == nil && parsed.Type == "retry" {
						if _, cut := shouldCutOffTurnRetry(parsed, time.Now()); cut {
							s.abortOpenCodeRunawayTurn(SessionRecord{ExternalID: id, WorktreePath: engineDir})
							continue
						}
					}
					out[id] = st
				}
			}
		}
	}
	active := make(map[string]bool)
	for _, id := range s.busySessionIDs() {
		active[id] = true
	}
	compacting, stalled := s.compactingSessions(), s.stalledSessions()
	for id := range compacting {
		active[id] = true
	}
	for id := range stalled {
		active[id] = true
	}
	for _, rec := range s.store.ProjectRecordsForIDs(projectID, s.projectScopeDirectory(projectID, directory), active) {
		id := rec.ID
		// Preserve the existing precedence for reconnecting clients.
		if since, ok := stalled[id]; ok {
			out[id] = json.RawMessage(fmt.Sprintf(`{"type":"busy","stalledSince":%d}`, since))
		} else if request, ok := compacting[id]; ok {
			out[id] = json.RawMessage(fmt.Sprintf(`{"type":"busy","compactionRequest":%d}`, request))
		} else {
			out[id] = json.RawMessage(`{"type":"busy"}`)
		}
	}
	return out
}

// ListSessionsByScope returns non-archived Hoxi sessions matching any explicit
// sessionID or residing in any of the given project directories (including
// isolated worktrees under those directories), along with descendant child
// sessions of matched parents and a live busy status map.
func (s *Service) ListSessionsByScope(sessionIDs []string, directories []string) ([]SessionInfo, map[string]string) {
	if s == nil || s.store == nil {
		return []SessionInfo{}, map[string]string{}
	}
	sidSet := make(map[string]bool, len(sessionIDs))
	for _, id := range sessionIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			sidSet[trimmed] = true
		}
	}
	var normDirs []string
	seenDir := make(map[string]bool, len(directories))
	for _, dir := range directories {
		if norm := normalizeComparePath(dir); norm != "" && !seenDir[norm] {
			seenDir[norm] = true
			normDirs = append(normDirs, norm)
		}
	}
	if len(sidSet) == 0 && len(normDirs) == 0 {
		return []SessionInfo{}, map[string]string{}
	}

	metas, _ := s.store.SnapshotMetas()
	byID := make(map[string]SessionRecord, len(metas))
	for _, rec := range metas {
		if rec.ID != "" {
			byID[rec.ID] = rec
		}
	}

	directMatch := func(rec SessionRecord) bool {
		if sidSet[rec.ID] {
			return true
		}
		for _, normDir := range normDirs {
			if sessionMatchesDirectory(rec, normDir) {
				return true
			}
		}
		return false
	}

	matched := make(map[string]SessionRecord)
	for _, rec := range metas {
		if rec.ID == "" || rec.ArchivedAt > 0 {
			continue
		}
		if directMatch(rec) {
			matched[rec.ID] = rec
			continue
		}
		// Walk parent chain so subagents of a matched root session are included.
		seenAnc := map[string]bool{rec.ID: true}
		cur := strings.TrimSpace(rec.ParentID)
		for cur != "" && !seenAnc[cur] {
			seenAnc[cur] = true
			parent, ok := byID[cur]
			if !ok {
				break
			}
			if parent.ArchivedAt == 0 && directMatch(parent) {
				matched[rec.ID] = rec
				break
			}
			cur = strings.TrimSpace(parent.ParentID)
		}
	}

	records := make([]SessionRecord, 0, len(matched))
	for _, rec := range matched {
		records = append(records, rec)
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].UpdatedAt != records[j].UpdatedAt {
			return records[i].UpdatedAt > records[j].UpdatedAt
		}
		return records[i].ID < records[j].ID
	})

	items := make([]SessionInfo, len(records))
	for i, rec := range records {
		rec, _ = s.fillDerivedSessionTitle(rec)
		items[i] = s.sessionInfo(rec)
	}

	statuses := make(map[string]string)
	for _, id := range s.busySessionIDs() {
		if _, ok := matched[id]; ok {
			statuses[id] = "busy"
		}
	}
	for id := range s.stalledSessions() {
		if _, ok := matched[id]; ok {
			statuses[id] = "busy"
		}
	}
	return items, statuses
}

// PendingAttentionCountsBySession returns the number of waiting approvals and
// questions keyed by Hoxi session ID across non-archived sessions.
func (s *Service) PendingAttentionCountsBySession() map[string]int {
	counts := make(map[string]int)
	if s == nil {
		return counts
	}
	seenReq := make(map[string]bool)
	addIfActive := func(reqID, sid string) {
		reqID = strings.TrimSpace(reqID)
		sid = strings.TrimSpace(sid)
		if sid == "" {
			return
		}
		if reqID != "" {
			if seenReq[reqID] {
				return
			}
			seenReq[reqID] = true
		}
		if s.store != nil {
			if rec, ok := s.store.Meta(sid); ok && rec.ArchivedAt > 0 {
				return
			}
		}
		counts[sid]++
	}
	if s.gate != nil {
		s.gate.mu.Lock()
		type pendingItem struct{ id, sid string }
		items := make([]pendingItem, 0, len(s.gate.pending)+len(s.gate.questions))
		for id, p := range s.gate.pending {
			items = append(items, pendingItem{id: id, sid: p.sid})
		}
		for id, q := range s.gate.questions {
			items = append(items, pendingItem{id: id, sid: q.sid})
		}
		s.gate.mu.Unlock()
		for _, item := range items {
			addIfActive(item.id, item.sid)
		}
	}
	if s.status != nil {
		for reqID, sid := range s.status.PendingRequestsByID() {
			addIfActive(reqID, sid)
		}
	}
	return counts
}

func sessionTitleFromUserText(text string) string {
	body, firstFolder := stripLeadingReferencedFoldersHeader(text)
	inCode := false
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") {
			inCode = !inCode
			continue
		}
		if inCode || strings.HasPrefix(line, "[Attachment:") {
			continue
		}
		line = strings.Join(strings.Fields(line), " ")
		if isPlaceholderSessionTitle(line) {
			continue
		}
		if utf8.RuneCountInString(line) > 36 {
			line = strings.TrimSpace(string([]rune(line)[:36])) + "…"
		}
		return line
	}
	if firstFolder != "" && !isPlaceholderSessionTitle(firstFolder) {
		if utf8.RuneCountInString(firstFolder) > 36 {
			return strings.TrimSpace(string([]rune(firstFolder)[:36])) + "…"
		}
		return firstFolder
	}
	return ""
}

// fillDerivedSessionTitle derives and persists a title from the first user turn
// for any Hoxi-owned session still carrying a placeholder title, recovering
// older cold records on list/detail reads without hydrating full history.
func (s *Service) fillDerivedSessionTitle(rec SessionRecord) (SessionRecord, bool) {
	if rec.Subagent || rec.ArchivedAt > 0 || !isPlaceholderSessionTitle(rec.Title) {
		return rec, false
	}
	// Let an active OpenCode daemon turn deliver its own LLM title summary first.
	if rec.Runtime == string(RuntimeOpenCode) && s.openCode != nil && s.openCode.Available() {
		s.mu.Lock()
		busy := s.procs[rec.ID] != nil
		s.mu.Unlock()
		if busy {
			return rec, false
		}
	}
	title := s.store.FindEarlyUserText(rec.ID, sessionTitleFromUserText)
	if title == "" {
		return rec, false
	}
	updated, changed, err := s.store.SetDerivedTitle(rec.ID, rec.Title, title)
	if err != nil {
		slog.Warn("failed to save derived session title", "sessionID", rec.ID, "error", err)
	}
	if updated.ID == "" {
		return rec, false
	}
	return updated, changed && err == nil
}

// GetSessionInfo returns the public SessionInfo for a non-archived Hoxi session ID.
func (s *Service) GetSessionInfo(id string) (SessionInfo, bool) {
	if s == nil || s.store == nil {
		return SessionInfo{}, false
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return SessionInfo{}, false
	}
	rec, ok := s.store.Meta(id)
	if !ok || rec.ArchivedAt > 0 {
		return SessionInfo{}, false
	}
	rec, _ = s.fillDerivedSessionTitle(rec)
	return s.sessionInfo(rec), true
}

// SetSessionAutoArchived applies or reverses automatic idle archiving on a
// session without bumping its UpdatedAt timestamp, broadcasting session.updated
// when the archived state changes.
func (s *Service) SetSessionAutoArchived(id string, archivedAt int64) (SessionInfo, bool, error) {
	if s == nil || s.store == nil {
		return SessionInfo{}, false, nil
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return SessionInfo{}, false, nil
	}
	updated, ok, changed, err := s.store.SetAutoArchived(id, archivedAt)
	if err != nil || !ok || !changed {
		return SessionInfo{}, false, err
	}
	if archivedAt > 0 {
		s.gate.forgetSession(id)
		if s.bgProcs != nil {
			s.bgProcs.stopSession(id)
		}
		if s.ownedProcs != nil {
			s.ownedProcs.Forget(id)
		}
		cleanupSessionTSCCache(id)
		clearDiagCooldownForSession(id)
	}
	info := s.sessionInfo(updated)
	s.broadcast(id, SSEEvent{Type: "session.updated", Properties: map[string]interface{}{"info": info}})
	return info, true, nil
}

// resumeAutoArchivedSession restores an auto-archived session when the user
// sends a follow-up prompt so approvals, questions and active list state resume.
func (s *Service) resumeAutoArchivedSession(id string) {
	if s == nil || s.store == nil {
		return
	}
	if rec, ok := s.store.Meta(id); ok && rec.ArchivedAt > 0 && rec.AutoArchived {
		_, _, _ = s.SetSessionAutoArchived(id, 0)
	}
}

// handleConversationCreate creates a Hoxi-owned SessionRecord for all runtimes.
// When the runtime is OpenCode, it also creates an OpenCode session as the
// backing execution handle and records it in OpenCodeIDs.
func (s *Service) handleConversationCreate(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var body CreateSessionRequest
	if len(bytes.TrimSpace(raw)) > 0 && json.Unmarshal(raw, &body) != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid session request")
		return
	}
	info, status, err := s.CreateConversation(r.Context(), body, r.URL.Query().Get("directory"))
	if err != nil {
		writeJSONError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// CreateConversation creates a Hoxi conversation on any runtime: the shared
// implementation of POST /api/hoxi/sessions, also used in process (convoys).
// directory is the fallback project directory when body.Directory is empty.
func (s *Service) CreateConversation(ctx context.Context, body CreateSessionRequest, directory string) (SessionInfo, int, error) {
	var err error
	if strings.TrimSpace(body.Runtime) == "" && (s.openCode == nil || !s.openCode.Available()) {
		body.Runtime = string(RuntimeNative)
	}
	if IsValidRuntime(body.Runtime) || (body.Runtime == string(RuntimeOpenCode) && (s.openCode == nil || !s.openCode.Available())) {
		return s.CreateSession(body, directory)
	}
	if body.Runtime != "" && body.Runtime != "opencode" {
		return SessionInfo{}, http.StatusBadRequest, errors.New("unsupported session runtime")
	}
	projDir := firstNonEmptyStr(body.Directory, directory, s.rootDir)
	projDir, err = filepath.Abs(projDir)
	if err == nil {
		projDir, err = existingDirectory(projDir)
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
	sessionID := GenerateRunnerSessionID("opencode")
	now := time.Now().UnixMilli()
	title := strings.TrimSpace(body.Title)
	rec := SessionRecord{
		ID:             sessionID,
		ProjectID:      projectID,
		ParentID:       strings.TrimSpace(body.ParentID),
		ScheduleID:     strings.TrimSpace(body.ScheduleID),
		Surface:        surface,
		Runtime:        "opencode",
		ProjectDir:     projDir,
		SandboxMode:    sandboxMode,
		BaseCommit:     baseCommit,
		CommandSandbox: commandSandbox,
		ReadOnlyPaths:  readOnlyPaths,
		WritablePaths:  writablePaths,
		DeniedTools:    normalizeDeniedTools(body.DeniedTools),
		ModelID:        strings.TrimSpace(body.ModelID),
		ProviderID:     strings.TrimSpace(body.ProviderID),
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
	rec.ProviderID, rec.ModelID = s.resolveOpenCodeModel(ctx, rec.WorktreePath, rec.ProviderID, rec.ModelID)
	payload := map[string]interface{}{
		"metadata": map[string]string{"hoxiConversation": rec.ID},
	}
	if rec.Title != "" {
		payload["title"] = rec.Title
	}
	var engineInfo SessionInfo
	if err := s.openCodeJSON(ctx, http.MethodPost, "/session", rec.WorktreePath, payload, &engineInfo); err != nil || strings.TrimSpace(engineInfo.ID) == "" {
		if !s.IsDedicatedMediaModel(rec.ProviderID, rec.ModelID) {
			if rec.SandboxMode == "worktree" {
				_ = s.worktrees.ForDirectory(rec.ProjectDir).RemoveWithOptions(rec.ID, true, false)
			}
			if err == nil {
				err = fmt.Errorf("OpenCode returned an empty session ID")
			}
			return SessionInfo{}, http.StatusBadGateway, fmt.Errorf("opencode service unavailable: %w", err)
		}
		if rec.Title == "" {
			rec.Title = "New Session"
		}
	} else {
		rec.ExternalID = strings.TrimSpace(engineInfo.ID)
		rec.OpenCodeIDs = []string{rec.ExternalID}
		rec.OpenCodeDirectories = map[string]string{rec.ExternalID: rec.WorktreePath}
		if rec.Title == "" {
			rec.Title = firstNonEmptyStr(strings.TrimSpace(engineInfo.Title), "New Session")
		}
	}
	if err := s.store.Put(rec); err != nil {
		return SessionInfo{}, http.StatusInternalServerError, err
	}
	if rec.ExternalID != "" {
		_ = syncOpenCodeCommandSandbox(rec)
		s.managedOpenCode.Store(rec.ExternalID, true)
	}
	info := s.sessionInfo(rec)
	s.broadcast(sessionID, SSEEvent{
		Type:       "session.created",
		Properties: map[string]interface{}{"info": info},
	})
	return info, http.StatusOK, nil
}
