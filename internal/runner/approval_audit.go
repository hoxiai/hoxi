package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hoxiai/hoxi/internal/diagnostics"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const (
	// ApprovalSourceHeader is stamped by the gateway on every request so the
	// approval plane can distinguish local desktop actions from GoPanel tunnel
	// requests without importing internal/gateway.
	ApprovalSourceHeader = "X-Hoxi-Request-Source"

	approvalAuditFile        = "approval-audit.json"
	maxApprovalAuditEntries  = 500
	maxOpenCodePermSnapshots = 256
)

// ApprovalAuditEntry records one completed permission decision on disk.
type ApprovalAuditEntry struct {
	ID                string `json:"id"`
	Timestamp         int64  `json:"timestamp"`
	RequestID         string `json:"requestID"`
	SessionID         string `json:"sessionID"`
	SubagentSessionID string `json:"subagentSessionID,omitempty"`
	SessionTitle      string `json:"sessionTitle,omitempty"`
	Runtime           string `json:"runtime,omitempty"`
	Permission        string `json:"permission"`
	Tool              string `json:"tool,omitempty"`
	Summary           string `json:"summary"`
	Directory         string `json:"directory,omitempty"`
	Destructive       bool   `json:"destructive,omitempty"`
	Decision          string `json:"decision"` // "once" | "always" | "reject" | "timeout" | "interrupted"
	Source            string `json:"source"`   // "desktop" | "tunnel" | "lan" | "relay" | "system" | "policy" | "unattended" | "timeout"
	Category          string `json:"category,omitempty"`
	Message           string `json:"message,omitempty"`
}

type openCodePermSnapshot struct {
	SessionID         string
	SubagentSessionID string
	Permission        string
	Tool              string
	Summary           string
	Directory         string
	Destructive       bool
	SeenAt            int64
}

type approvalAuditFileDoc struct {
	Version int                  `json:"version"`
	Entries []ApprovalAuditEntry `json:"entries"`
}

type approvalAuditStore struct {
	mu             sync.Mutex
	persistMu      sync.Mutex
	path           string
	entries        []ApprovalAuditEntry
	seq            uint64
	persistedSeq   uint64
	persistBlocked error
	ocOrder        []string
	ocSnapshots    map[string]openCodePermSnapshot
}

func newApprovalAuditStore(customStorePath string) *approvalAuditStore {
	path := ""
	if trimmed := strings.TrimSpace(customStorePath); trimmed != "" {
		path = filepath.Join(filepath.Dir(filepath.Clean(trimmed)), approvalAuditFile)
	} else {
		path = hoxipaths.Join(approvalAuditFile)
	}
	s := &approvalAuditStore{
		path:        path,
		entries:     []ApprovalAuditEntry{},
		ocSnapshots: make(map[string]openCodePermSnapshot),
	}
	if seq, snapshot, ok := s.loadFromDisk(); ok {
		// Best effort: the in-memory entries are already clean, and the next
		// record retries the write if this one fails.
		_ = s.persistSnapshot(s.path, seq, snapshot)
	}
	return s
}

// loadFromDisk reads the audit file and re-redacts entries written before the
// current redaction rules. It reports a snapshot to write back when any entry
// changed, so plaintext secrets do not survive on disk.
func (s *approvalAuditStore) loadFromDisk() (uint64, []ApprovalAuditEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" {
		return 0, nil, false
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.persistBlocked = fmt.Errorf("approval audit file is unreadable: %w", err)
		}
		return 0, nil, false
	}
	var doc approvalAuditFileDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		backup := fmt.Sprintf("%s.corrupt-%s", s.path, time.Now().UTC().Format("20060102T150405.000000000"))
		if renameErr := os.Rename(s.path, backup); renameErr != nil {
			s.persistBlocked = fmt.Errorf("approval audit file is corrupt and could not be backed up: %w", renameErr)
			return 0, nil, false
		}
		s.entries = []ApprovalAuditEntry{}
		return 0, nil, false
	}
	if len(doc.Entries) > maxApprovalAuditEntries {
		doc.Entries = trimApprovalAuditEntries(doc.Entries, maxApprovalAuditEntries)
	}
	changed := false
	deduped := make([]ApprovalAuditEntry, 0, len(doc.Entries))
	seenReq := make(map[string]bool, len(doc.Entries))
	for i := len(doc.Entries) - 1; i >= 0; i-- {
		e := doc.Entries[i]
		if e.RequestID != "" {
			key := e.RequestID + "\x00" + e.Decision + "\x00" + e.Source
			if seenReq[key] {
				changed = true
				continue
			}
			seenReq[key] = true
		}
		changed = reRedactApprovalAuditEntry(&e) || changed
		deduped = append(deduped, e)
	}
	for i, j := 0, len(deduped)-1; i < j; i, j = i+1, j-1 {
		deduped[i], deduped[j] = deduped[j], deduped[i]
	}
	s.entries = deduped
	if !changed {
		return 0, nil, false
	}
	s.seq++
	snapshot := make([]ApprovalAuditEntry, len(s.entries))
	copy(snapshot, s.entries)
	return s.seq, snapshot, true
}

// reRedactApprovalAuditEntry applies the current secret rules to a stored
// entry. It does not truncate again: stored fields are already bounded and a
// second "…" would change entries that hold no secret.
func reRedactApprovalAuditEntry(e *ApprovalAuditEntry) bool {
	changed := false
	if unwrapped := unwrapSandboxCommand(e.Summary); unwrapped != e.Summary {
		e.Summary = unwrapped
		changed = true
	}
	for _, field := range []*string{&e.Summary, &e.Message, &e.SessionTitle} {
		if clean := diagnostics.RedactSecrets(*field); clean != *field {
			*field = clean
			changed = true
		}
	}
	return changed
}

func (s *approvalAuditStore) record(e ApprovalAuditEntry) {
	if e.Timestamp <= 0 {
		e.Timestamp = time.Now().UnixMilli()
	}
	if strings.TrimSpace(e.ID) == "" {
		e.ID = "aud_" + randomHex(8)
	}
	e.Summary = redactApprovalText(unwrapSandboxCommand(e.Summary), 400)
	e.Message = redactApprovalText(e.Message, 240)
	e.SessionTitle = redactApprovalText(e.SessionTitle, 120)
	if e.Source == "" {
		e.Source = "desktop"
	}

	s.persistMu.Lock()
	defer s.persistMu.Unlock()

	s.mu.Lock()
	if e.RequestID != "" {
		for _, existing := range s.entries {
			if existing.RequestID == e.RequestID && existing.Decision == e.Decision && existing.Source == e.Source {
				s.mu.Unlock()
				return
			}
		}
	}
	s.entries = append([]ApprovalAuditEntry{e}, s.entries...)
	if len(s.entries) > maxApprovalAuditEntries {
		s.entries = trimApprovalAuditEntries(s.entries, maxApprovalAuditEntries)
	}
	s.seq++
	seq := s.seq
	snapshot := make([]ApprovalAuditEntry, len(s.entries))
	copy(snapshot, s.entries)
	blocked := s.persistBlocked
	path := s.path
	s.mu.Unlock()

	if path == "" {
		return
	}
	if blocked != nil && s.tryUnblockPersistenceLocked(path) != nil {
		return
	}
	_ = s.persistSnapshotLocked(path, seq, snapshot)
}

func isRoutinePolicyAuditEntry(e ApprovalAuditEntry) bool {
	return e.Source == "policy" && e.Decision != "reject" && e.Decision != "timeout" && e.Decision != "interrupted"
}

func trimApprovalAuditEntries(entries []ApprovalAuditEntry, limit int) []ApprovalAuditEntry {
	if limit <= 0 || len(entries) <= limit {
		return entries
	}
	excess := len(entries) - limit
	drop := make([]bool, len(entries))
	// Evict oldest routine policy auto-approvals first so manual approvals,
	// rejections, timeouts, and exemptions stay auditable across busy sessions.
	for i := len(entries) - 1; i >= 0 && excess > 0; i-- {
		if isRoutinePolicyAuditEntry(entries[i]) {
			drop[i] = true
			excess--
		}
	}
	for i := len(entries) - 1; i >= 0 && excess > 0; i-- {
		if !drop[i] {
			drop[i] = true
			excess--
		}
	}
	out := make([]ApprovalAuditEntry, 0, limit)
	for i, e := range entries {
		if !drop[i] {
			out = append(out, e)
		}
	}
	return out
}

func (s *approvalAuditStore) tryUnblockPersistenceLocked(path string) error {
	s.mu.Lock()
	blocked := s.persistBlocked
	s.mu.Unlock()
	if blocked == nil {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.mu.Lock()
			s.persistBlocked = nil
			s.mu.Unlock()
			return nil
		}
		err = fmt.Errorf("approval audit file is unreadable: %w", err)
		s.mu.Lock()
		s.persistBlocked = err
		s.mu.Unlock()
		return err
	}
	var doc approvalAuditFileDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		backup := fmt.Sprintf("%s.corrupt-%s", path, time.Now().UTC().Format("20060102T150405.000000000"))
		if renameErr := os.Rename(path, backup); renameErr != nil && !errors.Is(renameErr, os.ErrNotExist) {
			err = fmt.Errorf("approval audit file is corrupt and could not be backed up: %w", renameErr)
			s.mu.Lock()
			s.persistBlocked = err
			s.mu.Unlock()
			return err
		}
	}
	s.mu.Lock()
	s.persistBlocked = nil
	s.mu.Unlock()
	return nil
}

func (s *approvalAuditStore) persistSnapshot(path string, seq uint64, snapshot []ApprovalAuditEntry) error {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	return s.persistSnapshotLocked(path, seq, snapshot)
}

func (s *approvalAuditStore) persistSnapshotLocked(path string, seq uint64, snapshot []ApprovalAuditEntry) error {
	if seq <= s.persistedSeq {
		return nil
	}
	if err := hoxipaths.WriteJSONAtomic(path, approvalAuditFileDoc{
		Version: 1,
		Entries: snapshot,
	}, 0o600); err != nil {
		return err
	}
	s.persistedSeq = seq
	s.mu.Lock()
	s.persistBlocked = nil
	s.mu.Unlock()
	return nil
}

func writeApprovalAuditAtomic(path string, data []byte) error {
	return hoxipaths.WriteFileAtomic(path, data, 0o600)
}

func (s *approvalAuditStore) list(sessionID string, limit int) []ApprovalAuditEntry {
	if limit <= 0 || limit > maxApprovalAuditEntries {
		limit = 200
	}
	sid := strings.TrimSpace(sessionID)
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ApprovalAuditEntry, 0, min(len(s.entries), limit))
	for _, e := range s.entries {
		if sid != "" && e.SessionID != sid && e.SubagentSessionID != sid {
			continue
		}
		out = append(out, e)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func (s *approvalAuditStore) clear() error {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	s.entries = []ApprovalAuditEntry{}
	s.seq++
	seq := s.seq
	blocked := s.persistBlocked
	path := s.path
	s.mu.Unlock()
	if blocked != nil {
		if err := s.tryUnblockPersistenceLocked(path); err != nil {
			return err
		}
	}
	if path == "" {
		return nil
	}
	return s.persistSnapshotLocked(path, seq, []ApprovalAuditEntry{})
}

func (s *approvalAuditStore) rememberOpenCodePerm(item map[string]interface{}, directory string) {
	sanitizeOpenCodePermissionItem(item)
	id, _ := item["id"].(string)
	id = strings.TrimSpace(id)
	if id == "" || strings.HasPrefix(id, runnerPermissionID) {
		return
	}
	sid, _ := item["sessionID"].(string)
	perm, _ := item["permission"].(string)
	if perm == "" {
		perm, _ = item["type"].(string)
	}
	summary, tool := summarizePermissionItem(item)
	destructive := isDestructivePermissionRequest(item)

	s.mu.Lock()
	defer s.mu.Unlock()
	existing, exists := s.ocSnapshots[id]
	if !exists {
		s.ocOrder = append(s.ocOrder, id)
		if len(s.ocOrder) > maxOpenCodePermSnapshots {
			oldest := s.ocOrder[0]
			s.ocOrder = s.ocOrder[1:]
			delete(s.ocSnapshots, oldest)
		}
	}
	meta, _ := item["metadata"].(map[string]interface{})
	resolvedDir := firstNonEmptyStr(
		strings.TrimSpace(directory),
		strings.TrimSpace(firstString(meta["directory"], meta["cwd"])),
		existing.Directory,
	)
	subagentID := firstNonEmptyStr(
		firstString(item["subagentSessionID"]),
		firstString(meta["subagentSessionID"]),
		existing.SubagentSessionID,
	)
	s.ocSnapshots[id] = openCodePermSnapshot{
		SessionID:         firstNonEmptyStr(strings.TrimSpace(sid), existing.SessionID),
		SubagentSessionID: subagentID,
		Permission:        firstNonEmptyStr(strings.TrimSpace(perm), existing.Permission, "tool"),
		Tool:              firstNonEmptyStr(tool, existing.Tool),
		Summary:           firstNonEmptyStr(summary, existing.Summary),
		Directory:         resolvedDir,
		Destructive:       destructive,
		SeenAt:            time.Now().UnixMilli(),
	}
}

func (s *approvalAuditStore) lookupOpenCodePerm(id string) (openCodePermSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap, ok := s.ocSnapshots[strings.TrimSpace(id)]
	return snap, ok
}

func summarizePermissionItem(item map[string]interface{}) (string, string) {
	meta, _ := item["metadata"].(map[string]interface{})
	tool := firstString(meta["tool"], item["permission"], item["type"])
	if tool == "apply_patch" && firstString(meta["nativePatchReason"]) != "" {
		return fmt.Sprintf("apply_patch (%d files): %s", len(stringList(item["patterns"])), firstString(meta["filepath"])), tool
	}
	if cmd := unwrapSandboxCommand(firstString(meta["command"], meta["cmd"], item["pattern"])); cmd != "" {
		return cmd, firstNonEmptyStr(tool, "bash")
	}
	if args := firstString(meta["args"]); args != "" {
		return firstNonEmptyStr(tool, "tool") + " " + args, tool
	}
	if patterns, ok := item["patterns"].([]string); ok && len(patterns) > 0 {
		parts := make([]string, 0, len(patterns))
		for _, p := range patterns {
			if cleaned := strings.TrimSpace(unwrapSandboxCommand(p)); cleaned != "" {
				parts = append(parts, cleaned)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " "), tool
		}
	}
	if rawPatterns, ok := item["patterns"].([]interface{}); ok && len(rawPatterns) > 0 {
		parts := make([]string, 0, len(rawPatterns))
		for _, p := range rawPatterns {
			if s, ok := p.(string); ok {
				if cleaned := strings.TrimSpace(unwrapSandboxCommand(s)); cleaned != "" {
					parts = append(parts, cleaned)
				}
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " "), tool
		}
	}
	return firstNonEmptyStr(unwrapSandboxCommand(firstString(item["title"], meta["description"])), tool, "permission"), tool
}

func redactApprovalText(v string, limit int) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if len(v) > 4096 {
		v = v[:4096]
	}
	v = diagnostics.RedactSecrets(v)
	v = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, v)
	v = strings.Join(strings.Fields(v), " ")
	if limit > 0 && len(v) > limit {
		v = v[:limit]
		for !utf8.ValidString(v) {
			v = v[:len(v)-1]
		}
		v += "…"
	}
	return v
}

func requestApprovalSource(r *http.Request) string {
	if r == nil {
		return "desktop"
	}
	switch strings.ToLower(strings.TrimSpace(r.Header.Get(ApprovalSourceHeader))) {
	case "tunnel":
		return "tunnel"
	case "lan":
		return "lan"
	case "relay":
		return "relay"
	default:
		return "desktop"
	}
}

// isRemoteApprovalSource reports whether an approval originated from a paired
// remote controller (GoPanel tunnel, LAN pairing or a relay ingress) rather
// than the desktop. Remote sources may not change the approval policy, audit or
// grants.
func isRemoteApprovalSource(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "tunnel", "lan", "relay":
		return true
	default:
		return false
	}
}

func (s *Service) enrichSessionMeta(sessionID string) (title, runtime, dir string) {
	if rec, ok := s.store.Meta(sessionID); ok {
		return rec.Title, rec.Runtime, firstNonEmptyStr(rec.WorktreePath, rec.ProjectDir)
	}
	return "", "", ""
}

func (s *Service) recordRunnerApprovalAudit(cred hookCredential, req map[string]interface{}, decision string, answer approvalReply) {
	if s.audit == nil {
		return
	}
	reqID, _ := req["id"].(string)
	perm, _ := req["permission"].(string)
	summary, tool := summarizePermissionItem(req)
	meta, _ := req["metadata"].(map[string]interface{})
	cwd := firstString(meta["cwd"])
	title, rt, sessionDir := s.enrichSessionMeta(cred.sessionID)
	if rt == "" {
		rt = cred.runtime
	}
	if cwd == "" {
		cwd = sessionDir
	}
	source := answer.Source
	if source == "" {
		if decision == "timeout" || decision == "interrupted" {
			source = "system"
		} else {
			source = "desktop"
		}
	}
	destructive := isDestructivePermissionRequest(req) || source == approvalSourceExemption
	subagentID := firstNonEmptyStr(
		cred.subagentSessionID,
		firstString(req["subagentSessionID"]),
		firstString(meta["subagentSessionID"]),
	)
	s.audit.record(ApprovalAuditEntry{
		Timestamp:         time.Now().UnixMilli(),
		RequestID:         reqID,
		SessionID:         cred.sessionID,
		SubagentSessionID: subagentID,
		SessionTitle:      title,
		Runtime:           rt,
		Permission:        firstNonEmptyStr(perm, "tool"),
		Tool:              firstNonEmptyStr(tool, perm),
		Summary:           summary,
		Directory:         cwd,
		Destructive:       destructive,
		Decision:          decision,
		Source:            source,
		Message:           answer.Message,
		Category:          firstNonEmptyStr(answer.Category, firstString(req["hoxiCategory"]), firstString(meta[approvalOnceReasonKey]), firstString(meta["hoxiApprovalReason"]), firstString(meta["nativePatchReason"]), fallbackApprovalReason(req, source)),
	})
}

// recordUnattendedDeny writes the hard-refuse audit row and the deferred list
// entry. The summary is redacted by the audit store; the reason shown to the
// model never includes the command.
func (s *Service) recordUnattendedDeny(cred hookCredential, req map[string]interface{}, category string) {
	if req == nil {
		return
	}
	req["hoxiCategory"] = category
	if _, ok := req["id"].(string); !ok {
		req["id"] = runnerPermissionID + randomHex(12)
	}
	reason := unattendedDenyReason(category)
	s.recordRunnerApprovalAudit(cred, req, "reject", approvalReply{Reply: "reject", Message: reason, Source: approvalSourceUnattended})
	s.rememberDeferred(cred.sessionID, firstString(req["id"]), category, permissionSummaryText(req))
	s.noteTurn(cred.sessionID, "deny")
}

func permissionSummaryText(req map[string]interface{}) string {
	summary, _ := summarizePermissionItem(req)
	return summary
}

func (s *Service) recordOpenCodeApprovalAudit(id, directory, reply, message, source string) {
	s.recordOpenCodeAudit(id, "", directory, reply, message, source)
}

// recordOpenCodeAudit writes one OpenCode decision. fallbackSessionID covers
// decisions Hoxi makes itself (a stopped session's pending requests) and any
// reply that arrives before the permission snapshot was captured.
func (s *Service) recordOpenCodeAudit(id, fallbackSessionID, directory, reply, message, source string) {
	if s.audit == nil {
		return
	}
	snap, ok := s.audit.lookupOpenCodePerm(id)
	if !ok {
		snap = openCodePermSnapshot{
			SessionID:  strings.TrimSpace(fallbackSessionID),
			Permission: "permission",
			Tool:       "opencode",
			Summary:    id,
			Directory:  strings.TrimSpace(directory),
		}
	}
	title, rt, sessionDir := s.enrichSessionMeta(snap.SessionID)
	if rt == "" {
		rt = "opencode"
	}
	dir := firstNonEmptyStr(sessionDir, snap.Directory, directory)
	var category string
	if ask, ok := s.gate.openCodeAskFor(id); ok {
		meta := itemMetadata(ask.item)
		category = firstNonEmptyStr(firstString(meta[approvalOnceReasonKey]), ask.reason, fallbackApprovalReason(ask.item, source))
	}
	s.audit.record(ApprovalAuditEntry{
		Timestamp:         time.Now().UnixMilli(),
		RequestID:         id,
		SessionID:         snap.SessionID,
		SubagentSessionID: snap.SubagentSessionID,
		SessionTitle:      title,
		Runtime:           rt,
		Permission:        firstNonEmptyStr(snap.Permission, "permission"),
		Tool:              firstNonEmptyStr(snap.Tool, snap.Permission, "opencode"),
		Summary:           firstNonEmptyStr(snap.Summary, id),
		Directory:         dir,
		Destructive:       snap.Destructive || source == approvalSourceExemption,
		Decision:          reply,
		Source:            firstNonEmptyStr(source, "desktop"),
		Category:          category,
		Message:           message,
	})
}

func (s *Service) handleApprovalAudit(w http.ResponseWriter, r *http.Request) {
	if isRemoteApprovalSource(requestApprovalSource(r)) {
		writeJSONError(w, http.StatusForbidden, "route is not available for remote controllers")
		return
	}
	switch r.Method {
	case http.MethodGet:
		limit := 200
		if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 {
				limit = n
			}
		}
		sessionID := strings.TrimSpace(r.URL.Query().Get("sessionID"))
		entries := []ApprovalAuditEntry{}
		if s.audit != nil {
			entries = s.audit.list(sessionID, limit)
			for i := range entries {
				if entries[i].SessionTitle == "" && entries[i].SessionID != "" {
					title, rt, _ := s.enrichSessionMeta(entries[i].SessionID)
					entries[i].SessionTitle = title
					if entries[i].Runtime == "" {
						entries[i].Runtime = rt
					}
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"entries": entries})
	case http.MethodDelete:
		if s.audit != nil {
			if err := s.audit.clear(); err != nil {
				writeJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"entries": []ApprovalAuditEntry{}})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "GET or DELETE required")
	}
}
