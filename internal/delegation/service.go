package delegation

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type Option func(*Service)

func WithStore(store *Store) Option {
	return func(s *Service) {
		s.store = store
	}
}

type Service struct {
	backend Backend
	store   *Store

	persistMu sync.Mutex
	mu        sync.RWMutex
	byID      map[string]Delegation
	byTarget  map[string]string   // targetSessionID -> delegation ID
	bySource  map[string][]string // sourceSessionID -> delegation IDs
	starting  map[string]bool     // delegation IDs whose initial prompt is still dispatching
}

func NewService(backend Backend, opts ...Option) *Service {
	svc := &Service{
		backend:  backend,
		byID:     make(map[string]Delegation),
		byTarget: make(map[string]string),
		bySource: make(map[string][]string),
		starting: make(map[string]bool),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(svc)
		}
	}
	if svc.store != nil {
		if loaded, err := svc.store.Load(); err == nil {
			for _, d := range loaded {
				svc.indexLocked(d)
			}
		}
	}
	return svc
}

func (s *Service) indexLocked(d Delegation) {
	if d.ID == "" {
		return
	}
	s.byID[d.ID] = d
	if d.TargetSessionID != "" {
		s.byTarget[d.TargetSessionID] = d.ID
	}
	if d.SourceSessionID != "" {
		list := s.bySource[d.SourceSessionID]
		found := false
		for _, id := range list {
			if id == d.ID {
				found = true
				break
			}
		}
		if !found {
			s.bySource[d.SourceSessionID] = append(list, d.ID)
		}
	}
}

func (s *Service) unindexLocked(d Delegation) {
	delete(s.byID, d.ID)
	if d.TargetSessionID != "" && s.byTarget[d.TargetSessionID] == d.ID {
		delete(s.byTarget, d.TargetSessionID)
	}
	if d.SourceSessionID != "" {
		prev := s.bySource[d.SourceSessionID]
		next := make([]string, 0, len(prev))
		for _, id := range prev {
			if id != d.ID {
				next = append(next, id)
			}
		}
		if len(next) == 0 {
			delete(s.bySource, d.SourceSessionID)
		} else {
			s.bySource[d.SourceSessionID] = next
		}
	}
}

func generateDelegationID() string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprintf("del_%x", time.Now().UnixNano())
	}
	return "del_" + hex.EncodeToString(raw[:])
}

func sameDirPath(a, b string) bool {
	ca := filepath.Clean(strings.TrimSpace(a))
	cb := filepath.Clean(strings.TrimSpace(b))
	if ca == "" || cb == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func trimRunes(text string, limit int) string {
	trimmed := strings.TrimSpace(text)
	if limit <= 0 || utf8.RuneCountInString(trimmed) <= limit {
		return trimmed
	}
	runes := []rune(trimmed)
	return strings.TrimSpace(string(runes[:limit])) + "…"
}

func deriveDelegationTitle(title, prompt string) string {
	if clean := strings.Join(strings.Fields(strings.TrimSpace(title)), " "); clean != "" {
		return trimRunes(clean, maxTitleRunes)
	}
	for _, line := range strings.Split(prompt, "\n") {
		clean := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#*-•> "))
		clean = strings.Join(strings.Fields(clean), " ")
		if clean != "" {
			return trimRunes(clean, 60)
		}
	}
	return "Delegated task"
}

func buildTargetInitialPrompt(d Delegation) string {
	var b strings.Builder
	sourceLabel := strings.TrimSpace(d.SourceWorkspaceName)
	if sourceLabel == "" {
		sourceLabel = filepath.Base(strings.TrimSpace(d.SourceDirectory))
	}
	titleLabel := strings.TrimSpace(d.SourceSessionTitle)
	if titleLabel != "" {
		fmt.Fprintf(&b, "[Delegated from workspace %q · session %q]\n", sourceLabel, titleLabel)
	} else {
		fmt.Fprintf(&b, "[Delegated from workspace %q]\n", sourceLabel)
	}
	if note := strings.TrimSpace(d.ContextNote); note != "" {
		b.WriteString("\nContext from source workspace:\n")
		b.WriteString(note)
		b.WriteString("\n")
	}
	b.WriteString("\nTask:\n")
	b.WriteString(strings.TrimSpace(d.Prompt))
	return b.String()
}

// Create validates boundaries, creates an independent root session in the
// target workspace, persists the bidirectional link, and dispatches the task.
func (s *Service) Create(ctx context.Context, req CreateRequest) (Delegation, error) {
	if s == nil || s.backend == nil {
		return Delegation{}, ErrBackendUnavailable
	}
	if s.backend.IsUnattendedMode() {
		return Delegation{}, ErrUnattendedForbidden
	}

	sourceID := strings.TrimSpace(req.SourceSessionID)
	if sourceID == "" {
		return Delegation{}, errors.New("sourceSessionID is required")
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return Delegation{}, errors.New("prompt is required")
	}
	if utf8.RuneCountInString(prompt) > maxPromptRunes {
		return Delegation{}, fmt.Errorf("prompt exceeds %d characters", maxPromptRunes)
	}
	contextNote := strings.TrimSpace(req.ContextNote)
	if utf8.RuneCountInString(contextNote) > maxContextNoteRunes {
		contextNote = trimRunes(contextNote, maxContextNoteRunes)
	}

	sandboxMode := strings.ToLower(strings.TrimSpace(req.SandboxMode))
	if sandboxMode != "" && sandboxMode != "worktree" && sandboxMode != "local" {
		return Delegation{}, ErrInvalidSandboxMode
	}

	src := s.backend.InspectSession(sourceID)
	if !src.Exists || src.Archived {
		return Delegation{}, ErrSourceSessionNotFound
	}
	if src.Restricted || strings.TrimSpace(src.ParentID) != "" || strings.EqualFold(strings.TrimSpace(src.Surface), "work") {
		return Delegation{}, ErrRestrictedSession
	}

	// Enforce depth-1 delegation: a session created via cross-workspace
	// delegation cannot itself delegate to a third workspace.
	s.mu.RLock()
	_, isAlreadyDelegatedTarget := s.byTarget[sourceID]
	s.mu.RUnlock()
	if isAlreadyDelegatedTarget {
		return Delegation{}, ErrNestedDelegation
	}

	srcWS, _ := s.backend.ResolveWorkspace(src.ProjectID, src.Directory)
	if strings.EqualFold(strings.TrimSpace(srcWS.Surface), "work") {
		return Delegation{}, ErrRestrictedSession
	}
	targetID := strings.TrimSpace(req.TargetProjectID)
	targetDir := strings.TrimSpace(req.TargetDirectory)
	if targetID != "" {
		// Strict ID lookup: an explicit unknown projectID must not silently fall back to directory.
		targetDir = ""
	}
	targetWS, ok := s.backend.ResolveWorkspace(targetID, targetDir)
	if !ok || targetWS.Hidden || targetWS.Archived || strings.TrimSpace(targetWS.PrimaryDir) == "" {
		return Delegation{}, ErrTargetWorkspaceNotFound
	}
	if strings.EqualFold(strings.TrimSpace(targetWS.Surface), "work") {
		return Delegation{}, ErrTargetWorkspaceNotFound
	}
	if (srcWS.ID != "" && targetWS.ID != "" && srcWS.ID == targetWS.ID) ||
		sameDirPath(srcWS.PrimaryDir, targetWS.PrimaryDir) ||
		sameDirPath(src.Directory, targetWS.PrimaryDir) {
		return Delegation{}, ErrSameWorkspace
	}

	if sandboxMode == "" {
		if s.backend.CanIsolate(targetWS.PrimaryDir) {
			sandboxMode = "worktree"
		} else {
			sandboxMode = "local"
		}
	}

	runtimeID := strings.TrimSpace(req.Runtime)
	providerID := strings.TrimSpace(req.ProviderID)
	modelID := strings.TrimSpace(req.ModelID)
	if runtimeID == "" && providerID == "" && modelID == "" {
		runtimeID = strings.TrimSpace(src.Runtime)
		providerID = strings.TrimSpace(src.ProviderID)
		modelID = strings.TrimSpace(src.ModelID)
	}

	title := deriveDelegationTitle(req.Title, prompt)
	targetSnap, err := s.backend.CreateTargetSession(ctx, TargetSessionSpec{
		Title:       title,
		Directory:   targetWS.PrimaryDir,
		SandboxMode: sandboxMode,
		Runtime:     runtimeID,
		ProviderID:  providerID,
		ModelID:     modelID,
		Mode:        "build",
	})
	if err != nil {
		return Delegation{}, err
	}

	now := time.Now().UnixMilli()
	sourceDir := strings.TrimSpace(srcWS.PrimaryDir)
	if sourceDir == "" {
		sourceDir = strings.TrimSpace(src.Directory)
	}
	sourceName := strings.TrimSpace(srcWS.Name)
	if sourceName == "" && sourceDir != "" {
		sourceName = filepath.Base(sourceDir)
	}
	targetName := strings.TrimSpace(targetWS.Name)
	if targetName == "" {
		targetName = filepath.Base(targetWS.PrimaryDir)
	}

	d := Delegation{
		ID:                   generateDelegationID(),
		SourceSessionID:      sourceID,
		SourceProjectID:      firstNonEmpty(srcWS.ID, src.ProjectID),
		SourceWorkspaceName:  sourceName,
		SourceWorkspaceColor: strings.TrimSpace(srcWS.Color),
		SourceDirectory:      sourceDir,
		SourceSessionTitle:   strings.TrimSpace(src.Title),
		SourceMessageID:      strings.TrimSpace(req.SourceMessageID),
		TargetSessionID:      targetSnap.ID,
		TargetProjectID:      targetWS.ID,
		TargetWorkspaceName:  targetName,
		TargetWorkspaceColor: strings.TrimSpace(targetWS.Color),
		TargetDirectory:      targetWS.PrimaryDir,
		TargetSessionTitle:   firstNonEmpty(targetSnap.Title, title),
		Title:                title,
		Prompt:               prompt,
		ContextNote:          contextNote,
		SandboxMode:          sandboxMode,
		Runtime:              firstNonEmpty(targetSnap.Runtime, runtimeID),
		ProviderID:           firstNonEmpty(targetSnap.ProviderID, providerID),
		ModelID:              firstNonEmpty(targetSnap.ModelID, modelID),
		Status:               StatusRunning,
		CreatedAt:            now,
		UpdatedAt:            now,
	}

	s.persistMu.Lock()
	s.mu.Lock()
	s.indexLocked(d)
	s.starting[d.ID] = true
	s.mu.Unlock()
	if s.store != nil {
		if saveErr := s.store.Save(d); saveErr != nil {
			s.mu.Lock()
			delete(s.starting, d.ID)
			s.unindexLocked(d)
			s.mu.Unlock()
			s.persistMu.Unlock()
			return Delegation{}, saveErr
		}
	}
	s.persistMu.Unlock()

	clearStarting := func() {
		s.mu.Lock()
		delete(s.starting, d.ID)
		s.mu.Unlock()
	}

	initialPrompt := buildTargetInitialPrompt(d)
	if startErr := s.backend.StartTargetPrompt(ctx, d.TargetSessionID, initialPrompt, "build", d.ProviderID, d.ModelID); startErr != nil {
		clearStarting()
		d.Status = StatusError
		d.Error = startErr.Error()
		d.UpdatedAt = time.Now().UnixMilli()
		s.saveAndNotify(d)
		return d, nil
	}
	clearStarting()

	s.backend.NotifyDelegationUpdated(d)
	return d, nil
}

func (s *Service) saveAndNotify(d Delegation) {
	s.persistMu.Lock()
	s.mu.Lock()
	if _, exists := s.byID[d.ID]; !exists {
		s.mu.Unlock()
		s.persistMu.Unlock()
		return
	}
	s.byID[d.ID] = d
	s.mu.Unlock()
	if s.store != nil {
		_ = s.store.Save(d)
	}
	s.persistMu.Unlock()
	if s.backend != nil {
		s.backend.NotifyDelegationUpdated(d)
	}
}

func (s *Service) isStarting(id string) bool {
	s.mu.RLock()
	v := s.starting[id]
	s.mu.RUnlock()
	return v
}

func (s *Service) hydrate(d Delegation) (Delegation, bool) {
	if s == nil || s.backend == nil {
		return d, false
	}
	next := d
	changed := false

	// Refresh workspace display metadata in case the user renamed or recolored a workspace.
	if srcWS, ok := s.backend.ResolveWorkspace(next.SourceProjectID, next.SourceDirectory); ok {
		if srcWS.Name != "" && srcWS.Name != next.SourceWorkspaceName {
			next.SourceWorkspaceName = srcWS.Name
			changed = true
		}
		if srcWS.Color != "" && srcWS.Color != next.SourceWorkspaceColor {
			next.SourceWorkspaceColor = srcWS.Color
			changed = true
		}
		if srcWS.PrimaryDir != "" && srcWS.PrimaryDir != next.SourceDirectory {
			next.SourceDirectory = srcWS.PrimaryDir
			changed = true
		}
	}
	if targetWS, ok := s.backend.ResolveWorkspace(next.TargetProjectID, next.TargetDirectory); ok {
		if targetWS.Name != "" && targetWS.Name != next.TargetWorkspaceName {
			next.TargetWorkspaceName = targetWS.Name
			changed = true
		}
		if targetWS.Color != "" && targetWS.Color != next.TargetWorkspaceColor {
			next.TargetWorkspaceColor = targetWS.Color
			changed = true
		}
		if targetWS.PrimaryDir != "" && targetWS.PrimaryDir != next.TargetDirectory {
			next.TargetDirectory = targetWS.PrimaryDir
			changed = true
		}
	}

	src := s.backend.InspectSession(next.SourceSessionID)
	if !src.Exists {
		if !next.SourceMissing {
			next.SourceMissing = true
			changed = true
		}
	} else {
		if next.SourceMissing {
			next.SourceMissing = false
			changed = true
		}
		if clean := strings.TrimSpace(src.Title); clean != "" && clean != next.SourceSessionTitle {
			next.SourceSessionTitle = clean
			changed = true
		}
	}

	target := s.backend.InspectSession(next.TargetSessionID)
	if !target.Exists {
		if !next.TargetMissing {
			next.TargetMissing = true
			changed = true
		}
		if next.Status == StatusRunning || next.Status == StatusAwaiting {
			next.Status = StatusError
			if next.Error == "" {
				next.Error = "target session was deleted"
			}
			changed = true
		}
	} else {
		if next.TargetMissing {
			next.TargetMissing = false
			changed = true
		}
		if clean := strings.TrimSpace(target.Title); clean != "" && clean != next.TargetSessionTitle {
			next.TargetSessionTitle = clean
			changed = true
		}
		summary := trimRunes(target.LastReply, maxSummaryRunes)
		if summary != "" && summary != next.ResultSummary {
			if next.ResultSummary != "" && next.SentBackAt != 0 {
				next.SentBackAt = 0
			}
			next.ResultSummary = summary
			changed = true
		}
		switch {
		case target.Busy:
			if next.Status != StatusRunning {
				next.Status = StatusRunning
				changed = true
			}
			if next.CompletedAt != 0 {
				next.CompletedAt = 0
				changed = true
			}
			if next.Error != "" {
				next.Error = ""
				changed = true
			}
		case target.AwaitingReply:
			if next.Status != StatusAwaiting {
				next.Status = StatusAwaiting
				changed = true
			}
			if next.Error != "" {
				next.Error = ""
				changed = true
			}
		case strings.TrimSpace(target.LastError) != "":
			errMsg := trimRunes(target.LastError, 400)
			if next.Status != StatusError || next.Error != errMsg || next.CompletedAt != 0 {
				next.Status = StatusError
				next.Error = errMsg
				next.CompletedAt = 0
				changed = true
			}
		case summary != "":
			if next.Status != StatusCompleted {
				next.Status = StatusCompleted
				changed = true
			}
			if next.Error != "" {
				next.Error = ""
				changed = true
			}
			if next.CompletedAt == 0 {
				next.CompletedAt = time.Now().UnixMilli()
				changed = true
			}
		case next.Status == StatusRunning && !s.isStarting(next.ID):
			// Target session went idle with no error and no text output yet.
			next.Status = StatusCompleted
			if next.CompletedAt == 0 {
				next.CompletedAt = time.Now().UnixMilli()
			}
			changed = true
		}
	}

	if changed {
		next.UpdatedAt = time.Now().UnixMilli()
	}
	return next, changed
}

func mergeHydratedDelegation(cur, hydrated Delegation) Delegation {
	merged := hydrated
	// Preserve a concurrent MarkSentBack timestamp unless a genuinely new
	// result summary superseded cur.ResultSummary.
	summaryChanged := hydrated.ResultSummary != "" &&
		cur.ResultSummary != "" &&
		hydrated.ResultSummary != cur.ResultSummary
	if cur.SentBackAt > merged.SentBackAt && !summaryChanged {
		merged.SentBackAt = cur.SentBackAt
	}
	return merged
}

func (s *Service) hydrateAndPersist(d Delegation, notify bool) Delegation {
	next, changed := s.hydrate(d)
	if !changed {
		s.mu.RLock()
		cur, exists := s.byID[d.ID]
		s.mu.RUnlock()
		if exists {
			return cur
		}
		return d
	}
	s.persistMu.Lock()
	s.mu.Lock()
	cur, exists := s.byID[next.ID]
	if !exists {
		s.mu.Unlock()
		s.persistMu.Unlock()
		return d
	}
	merged := mergeHydratedDelegation(cur, next)
	s.byID[next.ID] = merged
	s.mu.Unlock()
	if s.store != nil {
		_ = s.store.Save(merged)
	}
	s.persistMu.Unlock()
	if notify && s.backend != nil {
		s.backend.NotifyDelegationUpdated(merged)
	}
	return merged
}

// Get returns a single hydrated delegation by ID.
func (s *Service) Get(id string) (Delegation, bool) {
	if s == nil {
		return Delegation{}, false
	}
	s.mu.RLock()
	d, ok := s.byID[strings.TrimSpace(id)]
	s.mu.RUnlock()
	if !ok {
		return Delegation{}, false
	}
	return s.hydrateAndPersist(d, false), true
}

// ListAll returns recent delegations sorted by newest update first.
func (s *Service) ListAll() []Delegation {
	if s == nil {
		return []Delegation{}
	}
	s.mu.RLock()
	raw := make([]Delegation, 0, len(s.byID))
	for _, d := range s.byID {
		raw = append(raw, d)
	}
	s.mu.RUnlock()
	out := make([]Delegation, 0, len(raw))
	for _, d := range raw {
		out = append(out, s.hydrateAndPersist(d, false))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].CreatedAt > out[j].CreatedAt
	})
	if len(out) > maxListedItems {
		out = out[:maxListedItems]
	}
	return out
}

// ListForSession returns the incoming delegation (if sessionID is a delegated
// target) and all outgoing delegations spawned from sessionID.
func (s *Service) ListForSession(sessionID string) SessionDelegations {
	sid := strings.TrimSpace(sessionID)
	res := SessionDelegations{
		SessionID: sid,
		Outgoing:  []Delegation{},
	}
	if s == nil || sid == "" {
		return res
	}
	s.mu.RLock()
	inID := s.byTarget[sid]
	var inRaw Delegation
	hasIn := false
	if inID != "" {
		inRaw, hasIn = s.byID[inID]
	}
	outIDs := append([]string(nil), s.bySource[sid]...)
	outRaw := make([]Delegation, 0, len(outIDs))
	for _, id := range outIDs {
		if d, ok := s.byID[id]; ok {
			outRaw = append(outRaw, d)
		}
	}
	s.mu.RUnlock()

	if hasIn {
		hydrated := s.hydrateAndPersist(inRaw, false)
		res.Incoming = &hydrated
	}
	for _, d := range outRaw {
		res.Outgoing = append(res.Outgoing, s.hydrateAndPersist(d, false))
	}
	sort.Slice(res.Outgoing, func(i, j int) bool {
		if res.Outgoing[i].CreatedAt != res.Outgoing[j].CreatedAt {
			return res.Outgoing[i].CreatedAt > res.Outgoing[j].CreatedAt
		}
		return res.Outgoing[i].ID < res.Outgoing[j].ID
	})
	return res
}

// MarkSentBack records that the user brought this delegation's result back into
// the source session.
func (s *Service) MarkSentBack(id string) (Delegation, error) {
	if s == nil {
		return Delegation{}, ErrBackendUnavailable
	}
	cleanID := strings.TrimSpace(id)
	s.mu.RLock()
	d, ok := s.byID[cleanID]
	s.mu.RUnlock()
	if !ok {
		return Delegation{}, ErrNotFound
	}
	hydrated, _ := s.hydrate(d)
	now := time.Now().UnixMilli()
	s.persistMu.Lock()
	s.mu.Lock()
	cur, exists := s.byID[cleanID]
	if !exists {
		s.mu.Unlock()
		s.persistMu.Unlock()
		return Delegation{}, ErrNotFound
	}
	merged := mergeHydratedDelegation(cur, hydrated)
	merged.SentBackAt = now
	merged.UpdatedAt = now
	s.byID[cleanID] = merged
	s.mu.Unlock()
	if s.store != nil {
		_ = s.store.Save(merged)
	}
	s.persistMu.Unlock()
	if s.backend != nil {
		s.backend.NotifyDelegationUpdated(merged)
	}
	return merged, nil
}

// Delete removes a delegation link without deleting either underlying session.
func (s *Service) Delete(id string) error {
	if s == nil {
		return ErrBackendUnavailable
	}
	cleanID := strings.TrimSpace(id)
	s.persistMu.Lock()
	s.mu.Lock()
	d, ok := s.byID[cleanID]
	if ok {
		delete(s.starting, cleanID)
		s.unindexLocked(d)
	}
	s.mu.Unlock()
	if !ok {
		s.persistMu.Unlock()
		return ErrNotFound
	}
	if s.store != nil {
		_ = s.store.Delete(cleanID)
	}
	s.persistMu.Unlock()
	if s.backend != nil {
		s.backend.NotifyDelegationDeleted(d.ID, d.SourceSessionID, d.TargetSessionID)
	}
	return nil
}

// OnSessionEvent synchronizes any delegation referencing sessionID whenever the
// runner broadcasts a session lifecycle transition.
func (s *Service) OnSessionEvent(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if s == nil || sid == "" {
		return
	}
	s.mu.RLock()
	var affected []Delegation
	if inID := s.byTarget[sid]; inID != "" {
		if d, ok := s.byID[inID]; ok {
			affected = append(affected, d)
		}
	}
	for _, outID := range s.bySource[sid] {
		if d, ok := s.byID[outID]; ok {
			affected = append(affected, d)
		}
	}
	s.mu.RUnlock()
	for _, d := range affected {
		s.hydrateAndPersist(d, true)
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
