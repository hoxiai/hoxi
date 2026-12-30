package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/diagnostics"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const (
	autonomyAuditFile       = "autonomy-audit.json"
	maxAutonomyAuditEntries = 2000
)

// AutonomyAuditEntry records every lease-authorized automatic write and
// autonomy boundary/redline decision with full traceability.
type AutonomyAuditEntry struct {
	ID             string         `json:"id"`
	Timestamp      int64          `json:"timestamp"`
	TraceID        string         `json:"traceId"`
	RunID          string         `json:"runId,omitempty"`
	SessionID      string         `json:"sessionId,omitempty"`
	AppID          string         `json:"appId"`
	StoreID        string         `json:"storeId"`
	Domain         string         `json:"domain,omitempty"`
	Tool           string         `json:"tool"`
	Action         string         `json:"action"`
	ScriptKind     string         `json:"scriptKind,omitempty"`
	ArgsSummary    string         `json:"argsSummary"`
	BeforeSnapshot map[string]any `json:"beforeSnapshot,omitempty"`
	AfterSnapshot  map[string]any `json:"afterSnapshot,omitempty"`
	LeaseID        string         `json:"leaseId,omitempty"`
	Decision       string         `json:"decision"` // "lease_allow" | "approval_required" | "approved" | "denied" | "kill_switch" | "lease_signed" | "lease_revoked"
	Reason         string         `json:"reason,omitempty"`
}

// AutonomyAuditFilter selects subsets of structured autonomy audit records.
type AutonomyAuditFilter struct {
	AppID   string
	StoreID string
	TraceID string
	RunID   string
	LeaseID string
	Limit   int
}

type autonomyAuditFileDoc struct {
	Version int                  `json:"version"`
	Entries []AutonomyAuditEntry `json:"entries"`
}

type autonomyAuditStore struct {
	mu           sync.Mutex
	writeMu      sync.Mutex
	writeSeq     uint64
	persistedSeq uint64
	path         string
	blocked      error
	entries      []AutonomyAuditEntry
}

func (s *autonomyAuditStore) persistDoc(seq uint64, doc autonomyAuditFileDoc) error {
	if s.path == "" {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if seq < s.persistedSeq {
		return nil
	}
	if err := hoxipaths.WriteJSONAtomic(s.path, doc, 0o600); err != nil {
		return err
	}
	s.persistedSeq = seq
	return nil
}

func newAutonomyAuditStore(customStorePath string) *autonomyAuditStore {
	path := hoxipaths.AutonomyAuditPath()
	if trimmed := strings.TrimSpace(customStorePath); trimmed != "" {
		path = filepath.Join(filepath.Dir(filepath.Clean(trimmed)), autonomyAuditFile)
	}
	st := &autonomyAuditStore{
		path:    path,
		entries: []AutonomyAuditEntry{},
	}
	st.load()
	return st
}

func (s *autonomyAuditStore) load() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.blocked = fmt.Errorf("autonomy audit file is unreadable: %w", err)
		}
		return
	}
	var doc autonomyAuditFileDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		backup := fmt.Sprintf("%s.corrupt-%s", s.path, time.Now().UTC().Format("20060102T150405.000000000"))
		if renameErr := os.Rename(s.path, backup); renameErr != nil {
			s.blocked = fmt.Errorf("autonomy audit file is corrupt and could not be backed up: %w", renameErr)
			return
		}
		return
	}
	if len(doc.Entries) > maxAutonomyAuditEntries {
		doc.Entries = doc.Entries[:maxAutonomyAuditEntries]
	}
	s.entries = doc.Entries
}

// SummarizeAutonomyArgs produces a compact, secret-redacted parameter summary.
func SummarizeAutonomyArgs(args map[string]any) string {
	if len(args) == 0 {
		return "{}"
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return "{}"
	}
	return redactApprovalText(string(raw), 400)
}

// SanitizeAutonomySnapshot returns a bounded, secret-redacted shallow snapshot
// suitable for durable autonomy audit logging.
func SanitizeAutonomySnapshot(snap map[string]any) map[string]any {
	if len(snap) == 0 {
		return nil
	}
	out := make(map[string]any, min(len(snap), 16))
	count := 0
	for k, v := range snap {
		if count >= 16 {
			break
		}
		lowerK := strings.ToLower(strings.TrimSpace(k))
		if strings.Contains(lowerK, "token") || strings.Contains(lowerK, "secret") ||
			strings.Contains(lowerK, "password") || strings.Contains(lowerK, "cookie") ||
			strings.Contains(lowerK, "authorization") || strings.Contains(lowerK, "apikey") ||
			strings.Contains(lowerK, "api_key") {
			out[k] = "[REDACTED]"
			count++
			continue
		}
		switch val := v.(type) {
		case string:
			out[k] = redactApprovalText(val, 240)
		case bool, int, int64, float64:
			out[k] = val
		default:
			if raw, err := json.Marshal(val); err == nil {
				out[k] = redactApprovalText(string(raw), 240)
			}
		}
		count++
	}
	return out
}

// RecordAutonomyAudit appends one structured autonomy audit entry atomically.
func (s *Service) RecordAutonomyAudit(e AutonomyAuditEntry) {
	if s == nil || s.autonomyAudit == nil {
		return
	}
	if e.Timestamp <= 0 {
		e.Timestamp = time.Now().UnixMilli()
	}
	if strings.TrimSpace(e.ID) == "" {
		e.ID = "aaud_" + randomHex(8)
	}
	if strings.TrimSpace(e.TraceID) == "" {
		e.TraceID = "trc_" + randomHex(8)
	}
	e.ArgsSummary = redactApprovalText(diagnostics.RedactSecrets(e.ArgsSummary), 400)
	e.Reason = redactApprovalText(diagnostics.RedactSecrets(e.Reason), 240)
	e.BeforeSnapshot = SanitizeAutonomySnapshot(e.BeforeSnapshot)
	e.AfterSnapshot = SanitizeAutonomySnapshot(e.AfterSnapshot)

	st := s.autonomyAudit
	st.mu.Lock()
	if st.blocked != nil {
		st.mu.Unlock()
		return
	}
	st.entries = append([]AutonomyAuditEntry{e}, st.entries...)
	if len(st.entries) > maxAutonomyAuditEntries {
		st.entries = st.entries[:maxAutonomyAuditEntries]
	}
	st.writeSeq++
	seq := st.writeSeq
	snapshot := make([]AutonomyAuditEntry, len(st.entries))
	copy(snapshot, st.entries)
	st.mu.Unlock()

	_ = st.persistDoc(seq, autonomyAuditFileDoc{
		Version: 1,
		Entries: snapshot,
	})
}

// ListAutonomyAudit queries structured autonomy audit entries (newest first).
func (s *Service) ListAutonomyAudit(filter AutonomyAuditFilter) []AutonomyAuditEntry {
	if s == nil || s.autonomyAudit == nil {
		return []AutonomyAuditEntry{}
	}
	limit := filter.Limit
	if limit <= 0 || limit > maxAutonomyAuditEntries {
		limit = 200
	}
	st := s.autonomyAudit
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]AutonomyAuditEntry, 0, min(len(st.entries), limit))
	for _, e := range st.entries {
		if filter.AppID != "" && !strings.EqualFold(e.AppID, strings.TrimSpace(filter.AppID)) {
			continue
		}
		if filter.StoreID != "" && !strings.EqualFold(e.StoreID, strings.TrimSpace(filter.StoreID)) {
			continue
		}
		if filter.TraceID != "" && e.TraceID != strings.TrimSpace(filter.TraceID) {
			continue
		}
		if filter.RunID != "" && e.RunID != strings.TrimSpace(filter.RunID) {
			continue
		}
		if filter.LeaseID != "" && e.LeaseID != strings.TrimSpace(filter.LeaseID) {
			continue
		}
		out = append(out, e)
		if len(out) >= limit {
			break
		}
	}
	return out
}
