package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/runner"
)

const (
	// DefaultAutoArchiveDays is the default idle threshold after which clean
	// root sessions are automatically moved to Archived. Zero disables it.
	DefaultAutoArchiveDays = 7
	// MaxAutoArchiveDays caps the configurable auto-archive window.
	MaxAutoArchiveDays = 365

	sessionArchiveSettingsFile   = "session-archive-settings.json"
	initialAutoArchiveDelay      = 20 * time.Second
	autoArchiveCheckInterval     = time.Hour
	autoArchiveRecentAccessGrace = time.Hour
)

type sessionArchiveSettings struct {
	AutoArchiveDays int `json:"autoArchiveDays"`
}

type sessionArchiveSettingsResponse struct {
	AutoArchiveDays int      `json:"autoArchiveDays"`
	ArchivedIDs     []string `json:"archivedIDs,omitempty"`
	UnarchivedIDs   []string `json:"unarchivedIDs,omitempty"`
}

type sessionArchiveState struct {
	mu      sync.RWMutex
	sweepMu sync.Mutex
	days    int
	loaded  bool
}

func validateAutoArchiveDays(days int) error {
	if days < 0 || days > MaxAutoArchiveDays {
		return fmt.Errorf("autoArchiveDays must be an integer between 0 and %d", MaxAutoArchiveDays)
	}
	return nil
}

func sessionArchiveSettingsPath() string {
	return hoxipaths.Join(sessionArchiveSettingsFile)
}

func loadSessionArchiveSettingsFrom(path string) int {
	if strings.TrimSpace(path) == "" {
		return DefaultAutoArchiveDays
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return DefaultAutoArchiveDays
	}
	var parsed struct {
		AutoArchiveDays *int `json:"autoArchiveDays"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.AutoArchiveDays == nil {
		// Preserve corrupt user settings before falling back to the default.
		_ = hoxipaths.WriteFileAtomic(fmt.Sprintf("%s.corrupt-%d", path, time.Now().UnixNano()), raw, 0o600)
		return DefaultAutoArchiveDays
	}
	if validateAutoArchiveDays(*parsed.AutoArchiveDays) != nil {
		return DefaultAutoArchiveDays
	}
	return *parsed.AutoArchiveDays
}

func saveSessionArchiveSettingsTo(path string, days int) error {
	if err := validateAutoArchiveDays(days); err != nil {
		return err
	}
	if strings.TrimSpace(path) == "" {
		return nil
	}
	return hoxipaths.WriteJSONAtomic(path, sessionArchiveSettings{AutoArchiveDays: days}, 0o600)
}

func (g *Gateway) loadSessionArchiveSettings() {
	if g == nil {
		return
	}
	days := loadSessionArchiveSettingsFrom(sessionArchiveSettingsPath())
	g.autoArchive.mu.Lock()
	g.autoArchive.days = days
	g.autoArchive.loaded = true
	g.autoArchive.mu.Unlock()
}

func (g *Gateway) autoArchiveDays() int {
	if g == nil {
		return DefaultAutoArchiveDays
	}
	g.autoArchive.mu.RLock()
	loaded, days := g.autoArchive.loaded, g.autoArchive.days
	g.autoArchive.mu.RUnlock()
	if !loaded {
		return DefaultAutoArchiveDays
	}
	return days
}

func (g *Gateway) setAutoArchiveDays(days int) {
	if g == nil {
		return
	}
	g.autoArchive.mu.Lock()
	g.autoArchive.days = days
	g.autoArchive.loaded = true
	g.autoArchive.mu.Unlock()
}

// handleSessionArchiveSettings reads or updates the desktop auto-archive
// window (0 disables auto-archive; default 7 days). Desktop-only: remote
// controllers cannot mutate host lifecycle settings.
func (g *Gateway) handleSessionArchiveSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if isRemoteRequest(r) {
		writeJSONError(w, http.StatusForbidden, "session archive settings are only available on the desktop")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, sessionArchiveSettingsResponse{AutoArchiveDays: g.autoArchiveDays()})
	case http.MethodPut, http.MethodPost:
		var input struct {
			AutoArchiveDays *int   `json:"autoArchiveDays"`
			ActiveSessionID string `json:"activeSessionID"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&input); err != nil || input.AutoArchiveDays == nil {
			writeJSONError(w, http.StatusBadRequest, "autoArchiveDays integer is required")
			return
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			writeJSONError(w, http.StatusBadRequest, "expected exactly one JSON object")
			return
		}
		if err := validateAutoArchiveDays(*input.AutoArchiveDays); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := saveSessionArchiveSettingsTo(sessionArchiveSettingsPath(), *input.AutoArchiveDays); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not persist session archive settings")
			return
		}
		g.setAutoArchiveDays(*input.AutoArchiveDays)
		archivedIDs, unarchivedIDs := g.runAutoArchiveSweep(r.Context(), strings.TrimSpace(input.ActiveSessionID), time.Now())
		writeJSON(w, http.StatusOK, sessionArchiveSettingsResponse{
			AutoArchiveDays: *input.AutoArchiveDays,
			ArchivedIDs:     archivedIDs,
			UnarchivedIDs:   unarchivedIDs,
		})
	default:
		w.Header().Set("Allow", "GET, PUT, POST")
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (g *Gateway) startAutoArchiveLoop(ctx context.Context) {
	go func() {
		timer := time.NewTimer(initialAutoArchiveDelay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			g.runAutoArchiveSweep(ctx, "", time.Now())
		}
		ticker := time.NewTicker(autoArchiveCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				g.runAutoArchiveSweep(ctx, "", now)
			}
		}
	}()
}

// runAutoArchiveSweep moves idle, clean root conversations into Archived once
// their entire session tree has been quiet for at least autoArchiveDays, and
// restores auto-archived sessions if the user later widens or disables the
// threshold. Manually archived sessions are never modified.
func (g *Gateway) runAutoArchiveSweep(ctx context.Context, activeSessionID string, now time.Time) (archivedIDs, unarchivedIDs []string) {
	if g == nil || g.runner == nil || g.runner.Store() == nil {
		return nil, nil
	}
	g.autoArchive.sweepMu.Lock()
	defer g.autoArchive.sweepMu.Unlock()

	days := g.autoArchiveDays()
	store := g.runner.Store()
	infos := store.List("")
	if len(infos) == 0 {
		return nil, nil
	}
	byID := make(map[string]runner.SessionRecord, len(infos))
	childrenByParent := make(map[string][]string)
	for _, info := range infos {
		if rec, ok := store.Meta(info.ID); ok && rec.ID != "" {
			byID[rec.ID] = rec
			if parentID := strings.TrimSpace(rec.ParentID); parentID != "" {
				childrenByParent[parentID] = append(childrenByParent[parentID], rec.ID)
			}
		}
	}
	hasLiveParent := func(rec runner.SessionRecord) bool {
		parentID := strings.TrimSpace(rec.ParentID)
		if parentID == "" || parentID == rec.ID {
			return false
		}
		_, ok := byID[parentID]
		return ok
	}

	nowMs := now.UnixMilli()
	var cutoff int64
	if days > 0 {
		cutoff = now.Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
	}

	for _, info := range infos {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		rec, ok := byID[info.ID]
		if !ok || hasLiveParent(rec) || rec.Subagent {
			continue
		}
		tree := sessionTreeFromIndex(rec, byID, childrenByParent)
		lastActive := int64(0)
		activeOrBusy := false
		recentlyAccessed := false
		for _, node := range tree {
			lastActive = max(lastActive, node.UpdatedAt, node.CreatedAt, node.UnarchivedAt)
			if node.ID == activeSessionID || g.runner.IsSessionBusy(node.ID) || g.runner.HasPendingApproval(node.ID) {
				activeOrBusy = true
			}
			if accessed := store.LastAccessAt(node.ID); accessed > 0 && nowMs-accessed < autoArchiveRecentAccessGrace.Milliseconds() {
				recentlyAccessed = true
			}
		}

		if days == 0 {
			if rec.ArchivedAt > 0 && rec.AutoArchived {
				if _, changed, err := g.runner.SetSessionAutoArchived(rec.ID, 0); err == nil && changed {
					unarchivedIDs = append(unarchivedIDs, rec.ID)
				}
			}
			continue
		}

		if rec.ArchivedAt > 0 {
			if rec.AutoArchived && lastActive >= cutoff {
				if _, changed, err := g.runner.SetSessionAutoArchived(rec.ID, 0); err == nil && changed {
					unarchivedIDs = append(unarchivedIDs, rec.ID)
				}
			}
			continue
		}

		if lastActive <= 0 || lastActive >= cutoff || activeOrBusy || recentlyAccessed {
			continue
		}
		if g.sessionTreeHasDirtyWorktree(tree) {
			continue
		}
		if _, changed, err := g.runner.SetSessionAutoArchived(rec.ID, nowMs); err == nil && changed {
			archivedIDs = append(archivedIDs, rec.ID)
		}
	}
	return archivedIDs, unarchivedIDs
}

func resolveCanonicalPath(p string) string {
	cleaned := filepath.Clean(strings.TrimSpace(p))
	if cleaned == "" || cleaned == "." {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && strings.TrimSpace(resolved) != "" {
		return filepath.Clean(resolved)
	}
	return cleaned
}

func isolatedWorktreeDirResolved(rec runner.SessionRecord) (wtDir, projectDir string) {
	wt := resolveCanonicalPath(rec.WorktreePath)
	project := resolveCanonicalPath(rec.ProjectDir)
	if wt == "" || project == "" || wt == project {
		return "", ""
	}
	if filepath.Dir(wt) != filepath.Join(project, ".hoxi", "worktrees") {
		return "", ""
	}
	if info, err := os.Stat(wt); err != nil || !info.IsDir() {
		return "", ""
	}
	return wt, project
}

func (g *Gateway) sessionTreeHasDirtyWorktree(tree []runner.SessionRecord) bool {
	for _, node := range tree {
		wtDir, projectDir := isolatedWorktreeDirResolved(node)
		if wtDir == "" {
			continue
		}
		if g.worktrees == nil {
			return true
		}
		st, err := g.worktrees.ForDirectory(projectDir).Status(node.ID)
		if err != nil || st.Dirty || st.ChangedFiles > 0 {
			return true
		}
	}
	return false
}
