package mcpguard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	maxStoredDescriptionChars = 2000
)

// ToolBaseline stores the last user-approved fingerprint for one MCP tool.
type ToolBaseline struct {
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	Fingerprint  string `json:"fingerprint"`
	SchemaDigest string `json:"schemaDigest"`
	AcceptedAt   int64  `json:"acceptedAt"`
}

// ServerBaseline stores all pinned tool baselines for one MCP server.
type ServerBaseline struct {
	ServerID  string                  `json:"serverId"`
	Revision  string                  `json:"revision,omitempty"`
	Tools     map[string]ToolBaseline `json:"tools"`
	UpdatedAt int64                   `json:"updatedAt"`
}

// ToolChangeDiff describes one detected mutation between pinned baseline and
// newly observed MCP tool metadata.
type ToolChangeDiff struct {
	ToolName       string `json:"toolName"`
	Kind           string `json:"kind"` // "added" | "changed" | "removed"
	OldDescription string `json:"oldDescription,omitempty"`
	NewDescription string `json:"newDescription,omitempty"`
	SchemaChanged  bool   `json:"schemaChanged"`
	OldFingerprint string `json:"oldFingerprint,omitempty"`
	NewFingerprint string `json:"newFingerprint,omitempty"`
}

// PendingAlert is held when an MCP server mutates its tool definitions after
// baseline pinning, blocking tool invocations until the user reviews & accepts.
type PendingAlert struct {
	ServerID       string                  `json:"serverId"`
	DetectedAt     int64                   `json:"detectedAt"`
	Partial        bool                    `json:"partial,omitempty"`
	Changes        []ToolChangeDiff        `json:"changes"`
	CandidateTools map[string]ToolBaseline `json:"-"`
}

// ServerBaselineSummary is the compact API view of a pinned MCP server.
type ServerBaselineSummary struct {
	ServerID  string `json:"serverId"`
	ToolCount int    `json:"toolCount"`
	UpdatedAt int64  `json:"updatedAt"`
}

// GuardStatus is returned by GET /api/hoxi/mcp/guard.
type GuardStatus struct {
	Baselines []ServerBaselineSummary `json:"baselines"`
	Alerts    []PendingAlert          `json:"alerts"`
}

type persistedPendingAlert struct {
	ServerID       string                  `json:"serverId"`
	DetectedAt     int64                   `json:"detectedAt"`
	Partial        bool                    `json:"partial,omitempty"`
	Changes        []ToolChangeDiff        `json:"changes"`
	CandidateTools map[string]ToolBaseline `json:"candidateTools,omitempty"`
}

type baselineDiskFile struct {
	Version int                              `json:"version"`
	Servers map[string]ServerBaseline        `json:"servers"`
	Alerts  map[string]persistedPendingAlert `json:"alerts,omitempty"`
}

// Service tracks pinned MCP tool baselines and blocks calls to servers with
// unreviewed tool-definition mutations.
type Service struct {
	storePath string

	mu             sync.RWMutex
	loaded         bool
	persistBlocked error
	baselines      map[string]ServerBaseline
	alerts         map[string]*PendingAlert
	exempt         map[string]bool
	writeMu        sync.Mutex
	onAlert        func(alert PendingAlert)
	onResolved     func(serverKey string, accepted bool)
}

// NewService constructs a rug-pull guard persisted at storePath.
func NewService(storePath string) *Service {
	return &Service{
		storePath: strings.TrimSpace(storePath),
		baselines: make(map[string]ServerBaseline),
		alerts:    make(map[string]*PendingAlert),
		exempt:    make(map[string]bool),
	}
}

// SetAlertHook registers an optional callback invoked whenever a new or updated
// tampering alert is recorded.
func (s *Service) SetAlertHook(fn func(alert PendingAlert)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.onAlert = fn
	s.mu.Unlock()
}

// SetResolvedHook registers an optional callback invoked whenever a pending
// tampering alert is accepted or a baseline is reset on the desktop.
func (s *Service) SetResolvedHook(fn func(serverKey string, accepted bool)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.onResolved = fn
	s.mu.Unlock()
}

func normalizeServerKey(id string) string {
	return strings.ToLower(strings.TrimSpace(id))
}

func truncateText(s string, maxChars int) string {
	trimmed := strings.TrimSpace(s)
	runes := []rune(trimmed)
	if len(runes) <= maxChars {
		return trimmed
	}
	return string(runes[:maxChars]) + "…"
}

func (s *Service) ensureLoadedLocked() error {
	if s.loaded {
		return s.persistBlocked
	}
	if s.storePath == "" {
		s.loaded = true
		return nil
	}
	raw, err := os.ReadFile(s.storePath)
	if err != nil {
		if os.IsNotExist(err) {
			s.loaded = true
			return nil
		}
		s.persistBlocked = fmt.Errorf("mcp tool baselines unreadable: %w", err)
		return s.persistBlocked
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		s.loaded = true
		return nil
	}
	var doc baselineDiskFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		// Preserve corrupt file via atomic rename before starting clean (AGENTS.md rule 6).
		backup := fmt.Sprintf("%s.corrupt.%d", s.storePath, time.Now().Unix())
		if renErr := os.Rename(s.storePath, backup); renErr != nil {
			s.persistBlocked = fmt.Errorf("mcp tool baselines corrupted and backup failed: %w", renErr)
			return s.persistBlocked
		}
		s.loaded = true
		return nil
	}
	for k, v := range doc.Servers {
		norm := normalizeServerKey(k)
		if norm == "" || s.exempt[norm] {
			continue
		}
		if v.ServerID == "" {
			v.ServerID = strings.TrimSpace(k)
		}
		if v.Tools == nil {
			v.Tools = make(map[string]ToolBaseline)
		}
		s.baselines[norm] = v
	}
	for k, a := range doc.Alerts {
		norm := normalizeServerKey(k)
		if norm == "" || s.exempt[norm] || len(a.Changes) == 0 {
			continue
		}
		candCopy := make(map[string]ToolBaseline, len(a.CandidateTools))
		for tk, tv := range a.CandidateTools {
			candCopy[tk] = tv
		}
		s.alerts[norm] = &PendingAlert{
			ServerID:       firstNonEmpty(a.ServerID, strings.TrimSpace(k)),
			DetectedAt:     a.DetectedAt,
			Partial:        a.Partial,
			Changes:        append([]ToolChangeDiff(nil), a.Changes...),
			CandidateTools: candCopy,
		}
	}
	s.loaded = true
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (s *Service) snapshotForSaveLocked() baselineDiskFile {
	doc := baselineDiskFile{
		Version: 1,
		Servers: make(map[string]ServerBaseline, len(s.baselines)),
	}
	for k, v := range s.baselines {
		toolsCopy := make(map[string]ToolBaseline, len(v.Tools))
		for tk, tv := range v.Tools {
			toolsCopy[tk] = tv
		}
		doc.Servers[k] = ServerBaseline{
			ServerID:  v.ServerID,
			Revision:  v.Revision,
			Tools:     toolsCopy,
			UpdatedAt: v.UpdatedAt,
		}
	}
	if len(s.alerts) > 0 {
		doc.Alerts = make(map[string]persistedPendingAlert, len(s.alerts))
		for k, a := range s.alerts {
			if a == nil || len(a.Changes) == 0 {
				continue
			}
			candCopy := make(map[string]ToolBaseline, len(a.CandidateTools))
			for tk, tv := range a.CandidateTools {
				candCopy[tk] = tv
			}
			doc.Alerts[k] = persistedPendingAlert{
				ServerID:       a.ServerID,
				DetectedAt:     a.DetectedAt,
				Partial:        a.Partial,
				Changes:        append([]ToolChangeDiff(nil), a.Changes...),
				CandidateTools: candCopy,
			}
		}
	}
	return doc
}

func (s *Service) persistSnapshot(doc baselineDiskFile) error {
	if s.storePath == "" {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	dir := filepath.Dir(s.storePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	tmp, err := os.CreateTemp(dir, ".mcp-baselines-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(encoded); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, s.storePath); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// ObserveServerTools records a fresh complete tools/list snapshot for serverID.
// On first sight, tools are auto-pinned (TOFU). On subsequent observations, any
// added or modified tool triggers a PendingAlert and blocks calls to serverID
// until AcceptAlert(serverID) is explicitly invoked by the desktop user.
func (s *Service) ObserveServerTools(serverID string, tools []ToolDef) (*PendingAlert, error) {
	return s.observeServerTools(serverID, tools, false)
}

// ObserveServerToolsPartial records a partial tools/list snapshot (such as one
// upstream page or a single-tool lookup). Partial observations detect added or
// modified tools, never infer removals from omission, never clear an existing
// PendingAlert, and merge into the baseline on AcceptAlert rather than dropping
// sibling tools from other pages.
func (s *Service) ObserveServerToolsPartial(serverID string, tools []ToolDef) (*PendingAlert, error) {
	return s.observeServerTools(serverID, tools, true)
}

// ObserveServerSnapshot records a snapshot using its reported partial/complete scope.
func (s *Service) ObserveServerSnapshot(snap ServerToolSnapshot) (*PendingAlert, error) {
	return s.ObserveServerSnapshotWithOptions(snap, ObserveOptions{})
}

func diffObservedTools(existing map[string]ToolBaseline, candidate map[string]ToolBaseline, partial bool) ([]ToolChangeDiff, bool) {
	var changes []ToolChangeDiff
	hasBlockingMutation := false
	for name, cur := range candidate {
		prev, existed := existing[name]
		if !existed {
			hasBlockingMutation = true
			changes = append(changes, ToolChangeDiff{
				ToolName:       name,
				Kind:           "added",
				NewDescription: cur.Description,
				SchemaChanged:  true,
				NewFingerprint: cur.Fingerprint,
			})
			continue
		}
		if prev.Fingerprint != cur.Fingerprint {
			hasBlockingMutation = true
			changes = append(changes, ToolChangeDiff{
				ToolName:       name,
				Kind:           "changed",
				OldDescription: prev.Description,
				NewDescription: cur.Description,
				SchemaChanged:  prev.SchemaDigest != cur.SchemaDigest,
				OldFingerprint: prev.Fingerprint,
				NewFingerprint: cur.Fingerprint,
			})
		}
	}
	if !partial {
		for name, prev := range existing {
			if _, stillThere := candidate[name]; !stillThere {
				changes = append(changes, ToolChangeDiff{
					ToolName:       name,
					Kind:           "removed",
					OldDescription: prev.Description,
					OldFingerprint: prev.Fingerprint,
				})
			}
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].ToolName != changes[j].ToolName {
			return changes[i].ToolName < changes[j].ToolName
		}
		return changes[i].Kind < changes[j].Kind
	})
	return changes, hasBlockingMutation
}

func (s *Service) observeServerTools(serverID string, tools []ToolDef, partial bool) (*PendingAlert, error) {
	return s.ObserveServerSnapshotWithOptions(ServerToolSnapshot{
		ServerID: serverID,
		Tools:    tools,
		Partial:  partial,
	}, ObserveOptions{})
}

func clonePendingAlert(a PendingAlert) PendingAlert {
	cp := a
	cp.Changes = append([]ToolChangeDiff(nil), a.Changes...)
	cp.CandidateTools = nil
	return cp
}

// CheckToolCall returns blocked=true with an actionable reason if serverID has
// an unreviewed tool definition mutation pending desktop approval.
func (s *Service) CheckToolCall(serverID, _ string) (bool, string) {
	dec := s.CheckToolCallDetail(serverID, "")
	return dec.Blocked, dec.Reason
}

// AcceptAlert promotes the pending candidate tool snapshot for serverID into
// the persisted baseline and unblocks future tool calls.
func (s *Service) AcceptAlert(serverID string) error {
	if s == nil {
		return errors.New("mcp guard is not initialized")
	}
	normKey := normalizeServerKey(serverID)
	if normKey == "" {
		return errors.New("serverId is required")
	}
	s.mu.Lock()
	if err := s.ensureLoadedLocked(); err != nil {
		s.mu.Unlock()
		return err
	}
	alert := s.alerts[normKey]
	if alert == nil || len(alert.CandidateTools) == 0 {
		s.mu.Unlock()
		return fmt.Errorf("no pending tool changes for MCP server %q", serverID)
	}
	now := time.Now().UnixMilli()
	var accepted map[string]ToolBaseline
	if alert.Partial {
		existing := s.baselines[normKey]
		accepted = make(map[string]ToolBaseline, len(existing.Tools)+len(alert.CandidateTools))
		for k, v := range existing.Tools {
			accepted[k] = v
		}
	} else {
		accepted = make(map[string]ToolBaseline, len(alert.CandidateTools))
	}
	for k, v := range alert.CandidateTools {
		v.AcceptedAt = now
		accepted[k] = v
	}
	prevRevision := s.baselines[normKey].Revision
	s.baselines[normKey] = ServerBaseline{
		ServerID:  alert.ServerID,
		Revision:  prevRevision,
		Tools:     accepted,
		UpdatedAt: now,
	}
	delete(s.alerts, normKey)
	hook := s.onResolved
	doc := s.snapshotForSaveLocked()
	s.mu.Unlock()
	if err := s.persistSnapshot(doc); err != nil {
		return err
	}
	if hook != nil {
		hook(normKey, true)
	}
	return nil
}

// ResetBaseline deletes the pinned baseline and any pending alert for serverID.
func (s *Service) ResetBaseline(serverID string) error {
	if s == nil {
		return nil
	}
	normKey := normalizeServerKey(serverID)
	if normKey == "" {
		return errors.New("serverId is required")
	}
	s.mu.Lock()
	if err := s.ensureLoadedLocked(); err != nil {
		s.mu.Unlock()
		return err
	}
	delete(s.baselines, normKey)
	delete(s.alerts, normKey)
	hook := s.onResolved
	doc := s.snapshotForSaveLocked()
	s.mu.Unlock()
	if err := s.persistSnapshot(doc); err != nil {
		return err
	}
	if hook != nil {
		hook(normKey, false)
	}
	return nil
}

// Status returns all pinned server baseline summaries and active tampering alerts.
func (s *Service) Status() GuardStatus {
	out := GuardStatus{
		Baselines: []ServerBaselineSummary{},
		Alerts:    []PendingAlert{},
	}
	if s == nil {
		return out
	}
	s.mu.Lock()
	_ = s.ensureLoadedLocked()
	for _, b := range s.baselines {
		out.Baselines = append(out.Baselines, ServerBaselineSummary{
			ServerID:  b.ServerID,
			ToolCount: len(b.Tools),
			UpdatedAt: b.UpdatedAt,
		})
	}
	for _, a := range s.alerts {
		if a != nil {
			out.Alerts = append(out.Alerts, clonePendingAlert(*a))
		}
	}
	s.mu.Unlock()

	sort.Slice(out.Baselines, func(i, j int) bool {
		return out.Baselines[i].ServerID < out.Baselines[j].ServerID
	})
	sort.Slice(out.Alerts, func(i, j int) bool {
		if out.Alerts[i].DetectedAt != out.Alerts[j].DetectedAt {
			return out.Alerts[i].DetectedAt > out.Alerts[j].DetectedAt
		}
		return out.Alerts[i].ServerID < out.Alerts[j].ServerID
	})
	return out
}

// RegisterRoutes mounts desktop-only MCP tool guard endpoints on mux.
func (s *Service) RegisterRoutes(mux *http.ServeMux, rejectRemote func(*http.Request) bool) {
	guard := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if rejectRemote != nil && rejectRemote(r) {
				writeGuardJSON(w, http.StatusForbidden, map[string]any{"error": "mcp guard management is desktop-only"})
				return
			}
			next(w, r)
		}
	}

	mux.HandleFunc("/api/hoxi/mcp/guard", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeGuardJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET required"})
			return
		}
		writeGuardJSON(w, http.StatusOK, s.Status())
	}))

	mux.HandleFunc("/api/hoxi/mcp/guard/accept", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeGuardJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
			return
		}
		var body struct {
			ServerID string `json:"serverId"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&body); err != nil {
			writeGuardJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
			return
		}
		if err := s.AcceptAlert(body.ServerID); err != nil {
			writeGuardJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeGuardJSON(w, http.StatusOK, s.Status())
	}))

	mux.HandleFunc("/api/hoxi/mcp/guard/baseline", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			writeGuardJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "DELETE required"})
			return
		}
		serverID := strings.TrimSpace(r.URL.Query().Get("serverId"))
		if err := s.ResetBaseline(serverID); err != nil {
			writeGuardJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeGuardJSON(w, http.StatusOK, s.Status())
	}))
}

func writeGuardJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
