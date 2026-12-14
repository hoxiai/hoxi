package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

type workspaceStore struct {
	mu            sync.RWMutex
	storagePath   string
	workspaces    []workspaceProfile
	dismissed     []string
	removed       []removedProject
	relinkHandler func(projectID, oldPath, newPath string) error
	// persistBlocked is set when the existing file could not be read or
	// backed up; writing would destroy data the user may still recover.
	persistBlocked error
}

type Store = workspaceStore

func NewStore(rootDir string) *Store {
	return newWorkspaceStore(rootDir)
}

func (s *workspaceStore) RegisterRoutes(mux *http.ServeMux) {
	s.registerRoutes(mux)
}

func newWorkspaceStore(rootDir string) *workspaceStore {
	storagePath := userHoxiWorkspacesPath()
	if storagePath == "" && strings.TrimSpace(rootDir) != "" {
		storagePath = filepath.Join(strings.TrimSpace(rootDir), ".hoxi", "workspaces.json")
	}
	s := &workspaceStore{
		storagePath: storagePath,
		workspaces:  []workspaceProfile{},
		dismissed:   []string{},
	}
	s.loadFromDisk(rootDir)
	return s
}

// loadFromDisk reads the store file. A corrupt file is moved aside before the
// store reseeds, and an unreadable file blocks writes, so a parse error never
// silently replaces the user's projects.
func (s *workspaceStore) loadFromDisk(seedRootDir string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	loaded := false
	if s.storagePath != "" {
		data, err := os.ReadFile(s.storagePath)
		switch {
		case err == nil:
			var parsed workspaceStoreFile
			if parseErr := json.Unmarshal(data, &parsed); parseErr == nil {
				if parsed.Workspaces != nil {
					s.workspaces = parsed.Workspaces
				}
				if parsed.Dismissed != nil {
					s.dismissed = parsed.Dismissed
				}
				s.removed = parsed.Removed
				loaded = true
			} else if backup, backupErr := s.backupCorruptFileLocked(); backupErr != nil {
				s.persistBlocked = fmt.Errorf("workspaces file is corrupt and could not be backed up: %w", backupErr)
				slog.Warn("workspace store corrupt and backup failed", "source", "workspace", "error", s.persistBlocked, "parseError", parseErr)
				return
			} else {
				slog.Warn("workspace store corrupt file backed up", "source", "workspace", "path", s.storagePath, "backup", backup, "parseError", parseErr)
			}
		case !errors.Is(err, os.ErrNotExist):
			s.persistBlocked = fmt.Errorf("workspaces file is unreadable: %w", err)
			slog.Warn("workspace store file unreadable", "source", "workspace", "error", s.persistBlocked)
			return
		}
	}

	if !loaded && strings.TrimSpace(seedRootDir) != "" {
		if ws, err := s.buildSeededWorkspace(seedRootDir); err == nil {
			s.workspaces = []workspaceProfile{ws}
			if err := s.persistLocked(); err != nil {
				slog.Warn("workspace store persist seed failed", "source", "workspace", "error", err)
			}
		}
	}
}

func (s *workspaceStore) backupCorruptFileLocked() (string, error) {
	backup := fmt.Sprintf("%s.corrupt-%s", s.storagePath, time.Now().UTC().Format("20060102T150405.000000000"))
	if err := os.Rename(s.storagePath, backup); err != nil {
		return "", err
	}
	return backup, nil
}

func (s *workspaceStore) buildSeededWorkspace(rootDir string) (workspaceProfile, error) {
	if CleanValidProjectDir(rootDir) == "" {
		return workspaceProfile{}, errors.New("invalid seed rootDir")
	}
	folders, err := validateWorkspaceFolders([]workspaceFolderInput{{Path: rootDir, IsPrimary: true}})
	if err != nil || len(folders) == 0 {
		return workspaceProfile{}, errors.New("invalid seed rootDir")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	return workspaceProfile{
		ID:    generateWorkspaceUUID(),
		Name:  filepath.Base(folders[0].Path),
		Color: defaultWorkspaceIdentityColor,
		Folders: []workspaceFolder{
			{ID: generateWorkspaceUUID(), Path: folders[0].Path, IsPrimary: true, Position: 0},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}, nil
}

// persistLocked atomically replaces the store file: temp file in the same
// directory, fsync, then rename. Callers hold s.mu.
func (s *workspaceStore) persistLocked() error {
	if s.storagePath == "" {
		return nil
	}
	if s.persistBlocked != nil {
		return s.persistBlocked
	}
	payload := workspaceStoreFile{
		Workspaces: s.workspaces,
		Dismissed:  s.dismissed,
		Removed:    s.removed,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.storagePath, append(raw, '\n'), 0o644)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	return hoxipaths.WriteFileAtomic(path, data, mode)
}

// storeState is an in-memory snapshot used to roll back a mutation whose
// persistence failed, so memory never diverges from disk.
type storeState struct {
	workspaces []workspaceProfile
	dismissed  []string
	removed    []removedProject
}

func (s *workspaceStore) snapshotLocked() storeState {
	ws := make([]workspaceProfile, len(s.workspaces))
	for i, profile := range s.workspaces {
		ws[i] = cloneProfile(profile)
	}
	return storeState{
		workspaces: ws,
		dismissed:  append([]string(nil), s.dismissed...),
		removed:    append([]removedProject(nil), s.removed...),
	}
}

// commitLocked persists the current state or restores prev on failure.
func (s *workspaceStore) commitLocked(prev storeState) error {
	if err := s.persistLocked(); err != nil {
		s.workspaces, s.dismissed, s.removed = prev.workspaces, prev.dismissed, prev.removed
		slog.Warn("workspace store persist failed", "source", "workspace", "error", err)
		return fmt.Errorf("save workspaces: %w", err)
	}
	return nil
}

func cloneProfile(profile workspaceProfile) workspaceProfile {
	profile.Folders = append([]workspaceFolder(nil), profile.Folders...)
	profile.Aliases = append([]string(nil), profile.Aliases...)
	return profile
}

func cloneProfileWithDiskStatus(profile workspaceProfile) workspaceProfile {
	cloned := cloneProfile(profile)
	for i := range cloned.Folders {
		cloned.Folders[i].Missing = folderMissingOnDisk(cloned.Folders[i].Path)
	}
	return cloned
}

func (s *workspaceStore) addDismissedLocked(target string) {
	clean := strings.TrimSpace(target)
	if clean == "" {
		return
	}
	comp := comparableFolderPath(clean)
	for _, d := range s.dismissed {
		if d == clean || comparableFolderPath(d) == comp {
			return
		}
	}
	s.dismissed = append(s.dismissed, clean)
}

func (s *workspaceStore) removeDismissedLocked(target string) {
	clean := strings.TrimSpace(target)
	if clean == "" {
		return
	}
	comp := comparableFolderPath(clean)
	next := make([]string, 0, len(s.dismissed))
	for _, d := range s.dismissed {
		if d != clean && comparableFolderPath(d) != comp {
			next = append(next, d)
		}
	}
	s.dismissed = next
}

func (s *workspaceStore) PrimaryRootDir(fallback string) string {
	if valid := CleanValidProjectDir(fallback); valid != "" {
		return valid
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	savedRoot := func(includeHidden bool) string {
		for _, ws := range s.workspaces {
			if ws.Surface == "work" || ws.Archived {
				continue
			}
			if ws.Hidden && !includeHidden {
				continue
			}
			for _, f := range ws.Folders {
				if f.IsPrimary {
					if valid := CleanValidProjectDir(f.Path); valid != "" {
						return valid
					}
				}
			}
			for _, f := range ws.Folders {
				if valid := CleanValidProjectDir(f.Path); valid != "" {
					return valid
				}
			}
		}
		return ""
	}
	if root := savedRoot(false); root != "" {
		return root
	}
	return savedRoot(true)
}

func (s *workspaceStore) resolveNameLocked(rawName, primaryPath, excludeID string) string {
	candidate := strings.TrimSpace(rawName)
	if candidate == "" {
		candidate = filepath.Base(primaryPath)
	}
	if candidate == "" || candidate == "." || candidate == "/" {
		candidate = "Workspace"
	}
	occupied := make(map[string]struct{}, len(s.workspaces))
	for _, ws := range s.workspaces {
		if ws.ID != excludeID {
			occupied[strings.ToLower(ws.Name)] = struct{}{}
		}
	}
	if _, ok := occupied[strings.ToLower(candidate)]; !ok {
		return candidate
	}
	for i := 2; i < 1000; i++ {
		gen := fmt.Sprintf("%s (%d)", candidate, i)
		if _, ok := occupied[strings.ToLower(gen)]; !ok {
			return gen
		}
	}
	return candidate
}

func (s *workspaceStore) List() []workspaceProfile {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]workspaceProfile, len(s.workspaces))
	for i, profile := range s.workspaces {
		out[i] = cloneProfileWithDiskStatus(profile)
	}
	return out
}

func (s *workspaceStore) ListDismissed() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, len(s.dismissed))
	copy(out, s.dismissed)
	return out
}

// Remove drops the profile with the given ID or, when no profile has that ID,
// every profile whose primary folder is the given path. A folder that another
// remaining workspace still lists is left alone; other folders are dismissed
// and leave a tombstone so re-adding them later reuses the project ID. The
// removed profile's primary folder always gets a tombstone.
func (s *workspaceStore) Remove(idOrPath string) (bool, error) {
	target := strings.TrimSpace(idOrPath)
	if target == "" {
		return false, nil
	}
	compTarget := comparableFolderPath(target)
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.snapshotLocked()

	byID := s.indexOfLocked(target) >= 0
	matches := func(ws workspaceProfile) bool {
		if byID {
			return ws.ID == target
		}
		for _, f := range ws.Folders {
			if f.IsPrimary && comparableFolderPath(f.Path) == compTarget {
				return true
			}
		}
		return false
	}
	next := make([]workspaceProfile, 0, len(s.workspaces))
	var dropped []workspaceProfile
	for _, ws := range s.workspaces {
		if matches(ws) {
			dropped = append(dropped, ws)
			continue
		}
		next = append(next, ws)
	}
	s.workspaces = next

	for _, ws := range dropped {
		s.addDismissedLocked(ws.ID)
		for _, f := range ws.Folders {
			shared := s.folderOwnedByOtherLocked(comparableFolderPath(f.Path), "")
			if !shared {
				s.addDismissedLocked(f.Path)
			}
			if !shared || f.IsPrimary {
				s.addTombstoneLocked(f.Path, ws)
			}
		}
	}
	if byID || !s.folderOwnedByOtherLocked(compTarget, "") {
		s.addDismissedLocked(target)
	}
	removed := len(dropped) > 0
	if err := s.commitLocked(prev); err != nil {
		return false, err
	}
	return removed, nil
}

func (s *workspaceStore) registerRoutes(mux *http.ServeMux) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		pathID := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/hoxi/workspaces"))
		pathID = strings.TrimPrefix(pathID, "/")
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, map[string]any{
				"workspaces": s.List(),
				"dismissed":  s.ListDismissed(),
			})
		case http.MethodPost:
			var req saveWorkspaceRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			ws, err := s.Create(req)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, ws)
		case http.MethodPut, http.MethodPatch:
			var req saveWorkspaceRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			id := pathID
			if id == "" {
				id = req.ID
			}
			ws, err := s.Update(id, req)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, ws)
		case http.MethodDelete:
			id := pathID
			if id == "" {
				id = strings.TrimSpace(r.URL.Query().Get("id"))
			}
			if id == "" {
				id = strings.TrimSpace(r.URL.Query().Get("path"))
			}
			deleted, err := s.Remove(id)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":        true,
				"deleted":   deleted,
				"dismissed": s.ListDismissed(),
			})
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}
	mux.HandleFunc("/api/hoxi/workspaces/archive", s.handleArchiveWorkspace)
	mux.HandleFunc("/api/hoxi/workspaces", handler)
	mux.HandleFunc("/api/hoxi/workspaces/", handler)
	mux.HandleFunc("/api/hoxi/projects/resolve", s.handleResolveProject)
}

func (s *workspaceStore) handleArchiveWorkspace(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req archiveWorkspaceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	target := strings.TrimSpace(req.ID)
	if target == "" {
		target = strings.TrimSpace(req.Path)
	}
	ws, err := s.SetArchived(target, req.Archived, req.Surface)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ws)
}

func (s *workspaceStore) IsArchived(target string) bool {
	clean := strings.TrimSpace(target)
	if clean == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, ws := range s.workspaces {
		if ws.ID == clean {
			return !ws.Hidden && ws.Archived
		}
	}
	expanded := expandUserPath(clean)
	compTarget := comparableFolderPath(expanded)
	resolvedTarget := compTarget
	if realPath, err := filepath.EvalSymlinks(expanded); err == nil && realPath != "" {
		resolvedTarget = comparableFolderPath(realPath)
	}
	archivedMatch := false
	for _, ws := range s.workspaces {
		if ws.Hidden {
			continue
		}
		for _, f := range ws.Folders {
			if !f.IsPrimary {
				continue
			}
			comp := comparableFolderPath(f.Path)
			if comp != compTarget && comp != resolvedTarget {
				continue
			}
			if !ws.Archived {
				return false
			}
			archivedMatch = true
		}
	}
	return archivedMatch
}

func (s *workspaceStore) primaryProfileIndexLocked(idOrPath string, preferArchived bool) int {
	for i, ws := range s.workspaces {
		if ws.ID == idOrPath {
			return i
		}
	}
	expanded := expandUserPath(idOrPath)
	compTarget := comparableFolderPath(expanded)
	resolvedTarget := compTarget
	if realPath, err := filepath.EvalSymlinks(expanded); err == nil && realPath != "" {
		resolvedTarget = comparableFolderPath(realPath)
	}
	activeIdx := -1
	archivedIdx := -1
	hiddenIdx := -1
	for i, ws := range s.workspaces {
		for _, f := range ws.Folders {
			if !f.IsPrimary {
				continue
			}
			comp := comparableFolderPath(f.Path)
			if comp != compTarget && comp != resolvedTarget {
				continue
			}
			switch {
			case ws.Hidden:
				if hiddenIdx < 0 {
					hiddenIdx = i
				}
			case ws.Archived:
				if archivedIdx < 0 {
					archivedIdx = i
				}
			default:
				if activeIdx < 0 {
					activeIdx = i
				}
			}
			break
		}
	}
	if preferArchived {
		if archivedIdx >= 0 {
			return archivedIdx
		}
		if activeIdx >= 0 {
			return activeIdx
		}
		return hiddenIdx
	}
	if activeIdx >= 0 {
		return activeIdx
	}
	if archivedIdx >= 0 {
		return archivedIdx
	}
	return hiddenIdx
}

// SetArchived archives or restores a workspace profile while preserving its
// ID, folders, name, color, and session attribution. Archiving an unsaved
// directory promotes or creates a saved archived profile for that folder.
func (s *workspaceStore) SetArchived(idOrPath string, archived bool, surface string) (workspaceProfile, error) {
	target := strings.TrimSpace(idOrPath)
	if target == "" {
		return workspaceProfile{}, errors.New("workspace ID or path is required")
	}
	normSurface := normalizeWorkspaceSurface(surface)

	s.mu.Lock()
	defer s.mu.Unlock()

	if idx := s.primaryProfileIndexLocked(target, !archived); idx >= 0 {
		before := s.workspaces[idx]
		if !archived && before.Hidden {
			return workspaceProfile{}, errors.New("workspace not found")
		}
		if !archived {
			for _, f := range before.Folders {
				if f.IsPrimary && s.folderPrimaryOfOtherVisibleLocked(comparableFolderPath(f.Path), before.ID) {
					return workspaceProfile{}, fmt.Errorf("Folder %s is already the primary folder of another active workspace.", f.Path)
				}
			}
		}
		prev := s.snapshotLocked()
		now := time.Now().UTC().Format(time.RFC3339)
		updated := cloneProfile(before)
		updated.Hidden = false
		updated.Archived = archived
		if archived {
			if !before.Archived || updated.ArchivedAt == "" {
				updated.ArchivedAt = now
			}
		} else {
			updated.ArchivedAt = ""
		}
		if before.Hidden && len(updated.Folders) > 0 {
			updated.Name = s.resolveNameLocked(updated.Name, updated.Folders[0].Path, updated.ID)
		}
		if updated.Surface == "" {
			if normSurface != "" {
				updated.Surface = normSurface
			} else if len(updated.Folders) > 0 && isDefaultWorkSurfaceDir(updated.Folders[0].Path) {
				updated.Surface = "work"
			}
		}
		if updated.Color == "" {
			updated.Color = defaultWorkspaceIdentityColor
		}
		updated.UpdatedAt = now
		// Avoid creating duplicate archived profiles for the same primary folder:
		// merge any older archived profile's ID/aliases into updated so session attribution stays unified.
		if archived {
			var primaryComp string
			for _, f := range updated.Folders {
				if f.IsPrimary {
					primaryComp = comparableFolderPath(f.Path)
					break
				}
			}
			if primaryComp != "" {
				var dupIDs []string
				for _, ws := range s.workspaces {
					if ws.ID == updated.ID || ws.Hidden || !ws.Archived {
						continue
					}
					for _, f := range ws.Folders {
						if f.IsPrimary && comparableFolderPath(f.Path) == primaryComp {
							dupIDs = append(dupIDs, ws.ID)
							updated.Aliases = mergeIDs(updated.Aliases, append([]string{ws.ID}, ws.Aliases...))
							break
						}
					}
				}
				updated.Aliases = withoutID(updated.Aliases, updated.ID)
				for _, dupID := range dupIDs {
					s.dropProfileLocked(dupID)
				}
				idx = s.indexOfLocked(updated.ID)
			}
		}
		if idx >= 0 {
			s.workspaces[idx] = updated
		}
		s.afterSaveLocked(updated)
		if err := s.commitLocked(prev); err != nil {
			return workspaceProfile{}, err
		}
		return cloneProfileWithDiskStatus(updated), nil
	}

	if !archived {
		return workspaceProfile{}, errors.New("workspace not found")
	}
	folders, err := validateWorkspaceFolders([]workspaceFolderInput{{Path: target, IsPrimary: true}})
	if err != nil {
		return workspaceProfile{}, err
	}
	archivedFlag := true
	return s.createLocked(folders, saveWorkspaceRequest{
		Surface:  normSurface,
		Archived: &archivedFlag,
	})
}
