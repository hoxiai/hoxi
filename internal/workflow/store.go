package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/diagnostics"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const durableWorkflowStoreVersion = 1

type storeFileDoc struct {
	Version int         `json:"version"`
	Runs    []RunRecord `json:"runs"`
}

// Store persists durable workflow runs, checkpoints, step caches, and
// suspension states atomically across Hoxi restarts.
type Store struct {
	mu              sync.Mutex
	writeMu         sync.Mutex
	writeSeq        uint64
	persistedSeq    uint64
	path            string
	loadErr         error
	runs            map[string]RunRecord
	nowFn           func() time.Time
	lastRecoveredAt int64
	lastAutoResumed map[string]bool
}

// NewStore opens or creates a durable workflow checkpoint store at customPath
// (or ~/.hoxi/durable-workflows.json when customPath is empty).
func NewStore(customPath string) *Store {
	path := strings.TrimSpace(customPath)
	if path == "" {
		path = hoxipaths.DurableWorkflowsPath()
	}
	st := &Store{
		path:            path,
		runs:            make(map[string]RunRecord),
		nowFn:           time.Now,
		lastAutoResumed: make(map[string]bool),
	}
	st.load()
	return st
}

func (s *Store) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// LoadErr returns any unrecoverable load error encountered at startup.
func (s *Store) LoadErr() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadErr
}

func (s *Store) load() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.loadErr = fmt.Errorf("read durable workflow store: %w", err)
		}
		return
	}
	var doc storeFileDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		backup := fmt.Sprintf("%s.corrupt-%s", s.path, time.Now().UTC().Format("20060102T150405.000000000"))
		if renameErr := os.Rename(s.path, backup); renameErr != nil {
			s.loadErr = fmt.Errorf("corrupt durable workflow store (backup failed: %v): %w", renameErr, err)
			return
		}
		return
	}
	for _, r := range doc.Runs {
		id := strings.TrimSpace(r.ID)
		if id == "" {
			continue
		}
		s.runs[id] = cloneRunRecord(r)
	}
}

func (s *Store) snapshotLocked() (uint64, storeFileDoc) {
	s.writeSeq++
	list := make([]RunRecord, 0, len(s.runs))
	for _, r := range s.runs {
		list = append(list, cloneRunRecord(r))
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].UpdatedAt != list[j].UpdatedAt {
			return list[i].UpdatedAt > list[j].UpdatedAt
		}
		return list[i].ID < list[j].ID
	})
	if len(list) > MaxStoredRuns {
		// Keep all non-terminal runs first, then newest terminal runs up to cap.
		active := make([]RunRecord, 0)
		terminal := make([]RunRecord, 0)
		for _, r := range list {
			if !r.Status.IsTerminal() {
				active = append(active, r)
			} else {
				terminal = append(terminal, r)
			}
		}
		rem := MaxStoredRuns - len(active)
		if rem < 0 {
			rem = 0
		}
		if len(terminal) > rem {
			for _, dropped := range terminal[rem:] {
				delete(s.runs, dropped.ID)
			}
			terminal = terminal[:rem]
		}
		list = append(active, terminal...)
	}
	return s.writeSeq, storeFileDoc{
		Version: durableWorkflowStoreVersion,
		Runs:    list,
	}
}

// persistDocLocked writes doc atomically outside s.mu while caller holds s.writeMu.
// Stale snapshots with seq < s.persistedSeq are skipped so out-of-order writes
// can never regress disk state.
func (s *Store) persistDocLocked(seq uint64, doc storeFileDoc) error {
	if s.path == "" {
		return nil
	}
	if seq < s.persistedSeq {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	if err := hoxipaths.WriteJSONAtomic(s.path, doc, 0o600); err != nil {
		return err
	}
	s.persistedSeq = seq
	return nil
}

// Create persists a new durable workflow run in pending state.
func (s *Store) Create(in CreateRunInput) (RunRecord, error) {
	if s == nil {
		return RunRecord{}, ErrStorageUnavailable
	}
	if strings.TrimSpace(in.Script) == "" {
		return RunRecord{}, errors.New("workflow script is required")
	}
	policy := in.ResumePolicy
	if policy == "" {
		policy = ResumePolicyAuto
	}
	if policy != ResumePolicyAuto && policy != ResumePolicyConfirm {
		return RunRecord{}, fmt.Errorf("invalid resumePolicy %q", policy)
	}
	nowMs := s.now().UnixMilli()
	rec := RunRecord{
		ID:             newRandomID(RunIDPrefix),
		TraceID:        newRandomID(TraceIDPrefix),
		SessionID:      strings.TrimSpace(in.SessionID),
		Directory:      strings.TrimSpace(in.Directory),
		Runtime:        strings.TrimSpace(in.Runtime),
		Mode:           strings.TrimSpace(in.Mode),
		MessageID:      strings.TrimSpace(in.MessageID),
		AppID:          strings.TrimSpace(in.AppID),
		StoreID:        strings.TrimSpace(in.StoreID),
		LeaseID:        strings.TrimSpace(in.LeaseID),
		ScheduleID:     strings.TrimSpace(in.ScheduleID),
		Script:         in.Script,
		Args:           cloneAnyMap(in.Args),
		TimeoutSeconds: in.TimeoutSeconds,
		Status:         StatusPending,
		ResumePolicy:   policy,
		Checkpoint:     cloneAnyMap(in.Checkpoint),
		StepCache:      make(map[string]StepRecord),
		ApprovedSteps:  make(map[string]bool),
		CreatedAt:      nowMs,
		UpdatedAt:      nowMs,
	}
	if rec.Checkpoint == nil {
		rec.Checkpoint = map[string]any{}
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.Lock()
	if s.loadErr != nil {
		err := s.loadErr
		s.mu.Unlock()
		return RunRecord{}, fmt.Errorf("%w: %v", ErrStorageUnavailable, err)
	}
	s.runs[rec.ID] = cloneRunRecord(rec)
	seq, doc := s.snapshotLocked()
	s.mu.Unlock()

	if err := s.persistDocLocked(seq, doc); err != nil {
		s.mu.Lock()
		delete(s.runs, rec.ID)
		s.mu.Unlock()
		return RunRecord{}, err
	}
	return rec, nil
}

// Get returns a copy of a durable workflow run by ID.
func (s *Store) Get(id string) (RunRecord, bool) {
	if s == nil {
		return RunRecord{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[strings.TrimSpace(id)]
	if !ok {
		return RunRecord{}, false
	}
	return cloneRunRecord(r), true
}

// List returns persisted runs matching filter (newest updated first).
func (s *Store) List(filter RunFilter) []RunRecord {
	if s == nil {
		return []RunRecord{}
	}
	limit := filter.Limit
	if limit <= 0 || limit > MaxStoredRuns {
		limit = 100
	}
	s.mu.Lock()
	out := make([]RunRecord, 0, len(s.runs))
	for _, r := range s.runs {
		if filter.Status != "" && r.Status != filter.Status {
			continue
		}
		if filter.SessionID != "" && r.SessionID != strings.TrimSpace(filter.SessionID) {
			continue
		}
		if filter.AppID != "" && !strings.EqualFold(r.AppID, strings.TrimSpace(filter.AppID)) {
			continue
		}
		if filter.StoreID != "" && !strings.EqualFold(r.StoreID, strings.TrimSpace(filter.StoreID)) {
			continue
		}
		out = append(out, cloneRunRecord(r))
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Update atomically mutates and persists a run record.
func (s *Store) Update(id string, mutate func(*RunRecord) error) (RunRecord, error) {
	if s == nil {
		return RunRecord{}, ErrStorageUnavailable
	}
	id = strings.TrimSpace(id)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.Lock()
	if s.loadErr != nil {
		err := s.loadErr
		s.mu.Unlock()
		return RunRecord{}, fmt.Errorf("%w: %v", ErrStorageUnavailable, err)
	}
	cur, ok := s.runs[id]
	if !ok {
		s.mu.Unlock()
		return RunRecord{}, ErrRunNotFound
	}
	next := cloneRunRecord(cur)
	if err := mutate(&next); err != nil {
		s.mu.Unlock()
		return RunRecord{}, err
	}
	next.UpdatedAt = s.now().UnixMilli()
	s.runs[id] = cloneRunRecord(next)
	seq, doc := s.snapshotLocked()
	s.mu.Unlock()

	if err := s.persistDocLocked(seq, doc); err != nil {
		s.mu.Lock()
		s.runs[id] = cur
		s.mu.Unlock()
		return RunRecord{}, err
	}
	return next, nil
}

// RecordStep atomically persists one completed deterministic call_tool step so
// subsequent resumes or process restarts skip re-executing committed steps.
func (s *Store) RecordStep(id string, step StepRecord) (RunRecord, error) {
	return s.Update(id, func(r *RunRecord) error {
		if r.StepCache == nil {
			r.StepCache = make(map[string]StepRecord)
		}
		if step.CompletedAt <= 0 {
			step.CompletedAt = s.now().UnixMilli()
		}
		step.Result = cloneAnyValue(step.Result)
		r.StepCache[step.Key] = step
		if step.Seq >= r.NextStepSeq {
			r.NextStepSeq = step.Seq
		}
		// Clear one-shot approval marker once the step finishes.
		if r.ApprovedSteps != nil {
			delete(r.ApprovedSteps, step.Key)
		}
		return nil
	})
}

// SetCheckpoint persists a script-managed checkpoint key/value atomically.
func (s *Store) SetCheckpoint(id, key string, val any) (RunRecord, error) {
	k := strings.TrimSpace(key)
	if k == "" {
		return RunRecord{}, errors.New("checkpoint key is required")
	}
	return s.Update(id, func(r *RunRecord) error {
		if r.Checkpoint == nil {
			r.Checkpoint = make(map[string]any)
		}
		r.Checkpoint[k] = cloneAnyValue(val)
		return nil
	})
}

// Suspend transitions a run into suspended_approval or suspended_handoff.
func (s *Store) Suspend(id string, info SuspensionInfo) (RunRecord, error) {
	return s.Update(id, func(r *RunRecord) error {
		if info.SuspendedAt <= 0 {
			info.SuspendedAt = s.now().UnixMilli()
		}
		cp := info
		cp.Arguments = cloneAnyMap(info.Arguments)
		r.Suspension = &cp
		switch info.Kind {
		case "handoff":
			r.Status = StatusSuspendedHandoff
		default:
			r.Status = StatusSuspendedApproval
		}
		return nil
	})
}

// MarkApprovalResolved records the user's approval reply on a suspended run.
// When approved is true, the suspended step is marked approved for the next
// resume pass; when false, the run transitions to StatusFailed.
func (s *Store) MarkApprovalResolved(approvalID string, approved bool, reason string) (RunRecord, bool, error) {
	aid := strings.TrimSpace(approvalID)
	if s == nil || aid == "" {
		return RunRecord{}, false, nil
	}
	s.mu.Lock()
	var targetID string
	for id, r := range s.runs {
		if r.Status == StatusSuspendedApproval && r.Suspension != nil && r.Suspension.ApprovalID == aid {
			targetID = id
			break
		}
	}
	s.mu.Unlock()
	if targetID == "" {
		return RunRecord{}, false, nil
	}
	updated, err := s.Update(targetID, func(r *RunRecord) error {
		if r.Suspension == nil || r.Suspension.ApprovalID != aid {
			return nil
		}
		if approved {
			r.Suspension.Approved = true
			if r.Suspension.StepKey != "" {
				if r.ApprovedSteps == nil {
					r.ApprovedSteps = make(map[string]bool)
				}
				r.ApprovedSteps[r.Suspension.StepKey] = true
			}
			r.Status = StatusPending
		} else {
			r.Status = StatusFailed
			r.Error = diagnostics.RedactSecrets(strings.TrimSpace(reason))
			if r.Error == "" {
				r.Error = "workflow step approval was rejected"
			}
			r.CompletedAt = s.now().UnixMilli()
		}
		return nil
	})
	return updated, true, err
}

// MarkHandoffResolved records completion (or cancellation) of a browser human
// handoff on a suspended run.
func (s *Store) MarkHandoffResolved(handoffID string, resumed bool, reason string) (RunRecord, bool, error) {
	hid := strings.TrimSpace(handoffID)
	if s == nil || hid == "" {
		return RunRecord{}, false, nil
	}
	s.mu.Lock()
	var targetID string
	for id, r := range s.runs {
		if r.Status == StatusSuspendedHandoff && r.Suspension != nil && r.Suspension.HandoffID == hid {
			targetID = id
			break
		}
	}
	s.mu.Unlock()
	if targetID == "" {
		return RunRecord{}, false, nil
	}
	updated, err := s.Update(targetID, func(r *RunRecord) error {
		if r.Suspension == nil || r.Suspension.HandoffID != hid {
			return nil
		}
		if resumed {
			r.Suspension.Resumed = true
			r.Status = StatusPending
		} else {
			r.Status = StatusCancelled
			r.Error = diagnostics.RedactSecrets(strings.TrimSpace(reason))
			if r.Error == "" {
				r.Error = "browser handoff was cancelled by user"
			}
			r.CompletedAt = s.now().UnixMilli()
		}
		return nil
	})
	return updated, true, err
}

// CancelByStore marks all non-terminal runs matching (global || (appID, storeID))
// as cancelled and returns the cancelled runs so active processes can be stopped.
func (s *Store) CancelByStore(global bool, appID, storeID, reason string) []RunRecord {
	if s == nil {
		return nil
	}
	wantKey := normalizeStoreLockKey(appID, storeID)
	nowMs := s.now().UnixMilli()
	msg := diagnostics.RedactSecrets(strings.TrimSpace(reason))
	if msg == "" {
		msg = "cancelled by emergency kill switch"
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.Lock()
	var cancelled []RunRecord
	for id, r := range s.runs {
		if r.Status.IsTerminal() {
			continue
		}
		if !global && normalizeStoreLockKey(r.AppID, r.StoreID) != wantKey {
			continue
		}
		r.Status = StatusCancelled
		r.Error = msg
		r.CompletedAt = nowMs
		r.UpdatedAt = nowMs
		s.runs[id] = r
		cancelled = append(cancelled, cloneRunRecord(r))
	}
	var seq uint64
	var doc storeFileDoc
	if len(cancelled) > 0 {
		seq, doc = s.snapshotLocked()
	}
	s.mu.Unlock()

	if len(cancelled) > 0 {
		if err := s.persistDocLocked(seq, doc); err != nil {
			log.Printf("workflow store: persist CancelByStore failed: %v", err)
		}
	}
	return cancelled
}

// RecoveryPlan classifies unfinished runs discovered on disk after a restart.
type RecoveryPlan struct {
	ResumableRunIDs []string
	AutoResume      []RunRecord
	PendingApproval []RunRecord
	PendingHandoff  []RunRecord
	NeedsConfirm    []RunRecord
}

// PlanStartupRecovery inspects all persisted non-terminal runs after a process
// restart, increments RestartCount on interrupted running workflows, and
// classifies each run into auto-resume, pending-approval, pending-handoff, or
// restart-confirmation buckets.
func (s *Store) PlanStartupRecovery() RecoveryPlan {
	var plan RecoveryPlan
	if s == nil {
		return plan
	}
	nowMs := s.now().UnixMilli()
	changed := false

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.Lock()
	autoResumed := make(map[string]bool)
	for id, r := range s.runs {
		if r.Status.IsTerminal() {
			continue
		}
		switch r.Status {
		case StatusSuspendedApproval:
			if r.Suspension != nil && r.Suspension.Approved {
				r.Status = StatusPending
				r.UpdatedAt = nowMs
				s.runs[id] = r
				changed = true
				autoResumed[r.ID] = true
				plan.AutoResume = append(plan.AutoResume, cloneRunRecord(r))
			} else {
				plan.PendingApproval = append(plan.PendingApproval, cloneRunRecord(r))
			}
		case StatusSuspendedHandoff:
			if r.Suspension != nil && r.Suspension.Resumed {
				r.Status = StatusPending
				r.UpdatedAt = nowMs
				s.runs[id] = r
				changed = true
				autoResumed[r.ID] = true
				plan.AutoResume = append(plan.AutoResume, cloneRunRecord(r))
			} else {
				plan.PendingHandoff = append(plan.PendingHandoff, cloneRunRecord(r))
			}
		case StatusRunning, StatusPending:
			if r.RestartCount >= MaxRestartRetries {
				r.Status = StatusFailed
				r.Error = fmt.Sprintf("workflow exceeded max restart recovery attempts (%d)", MaxRestartRetries)
				r.CompletedAt = nowMs
				r.UpdatedAt = nowMs
				s.runs[id] = r
				changed = true
				continue
			}
			r.RestartCount++
			r.UpdatedAt = nowMs
			if r.ResumePolicy == ResumePolicyConfirm {
				r.Status = StatusSuspendedApproval
				r.Suspension = &SuspensionInfo{
					Kind:        "restart_confirm",
					Reason:      "workflow was interrupted by Hoxi restart; confirm to resume from checkpoint",
					ApprovalID:  "per_rnr_wf_" + newRandomID(""),
					SuspendedAt: nowMs,
				}
				s.runs[id] = r
				changed = true
				plan.NeedsConfirm = append(plan.NeedsConfirm, cloneRunRecord(r))
			} else {
				r.Status = StatusPending
				s.runs[id] = r
				changed = true
				autoResumed[r.ID] = true
				plan.AutoResume = append(plan.AutoResume, cloneRunRecord(r))
			}
		}
	}
	seenIDs := make(map[string]bool)
	for _, group := range [][]RunRecord{plan.AutoResume, plan.NeedsConfirm, plan.PendingApproval, plan.PendingHandoff} {
		for _, r := range group {
			if r.ID != "" && !seenIDs[r.ID] {
				seenIDs[r.ID] = true
				plan.ResumableRunIDs = append(plan.ResumableRunIDs, r.ID)
			}
		}
	}
	sort.Strings(plan.ResumableRunIDs)
	s.lastRecoveredAt = nowMs
	s.lastAutoResumed = autoResumed
	var seq uint64
	var doc storeFileDoc
	if changed {
		seq, doc = s.snapshotLocked()
	}
	s.mu.Unlock()

	if changed {
		if err := s.persistDocLocked(seq, doc); err != nil {
			log.Printf("workflow store: persist PlanStartupRecovery failed: %v", err)
		}
	}
	return plan
}

// ResumableRunIDs returns all non-terminal durable workflow run IDs matching
// sessionID (or across all sessions when sessionID is empty).
func (s *Store) ResumableRunIDs(sessionID string) []string {
	return s.RecoveryMetadata(sessionID).ResumableRunIDs
}

// ResumableRunIDsBySession groups non-terminal durable workflow run IDs by
// owning sessionID so graceful restart checkpoints can surface one-click resume.
func (s *Store) ResumableRunIDsBySession() map[string][]string {
	out := make(map[string][]string)
	if s == nil {
		return out
	}
	s.mu.Lock()
	for _, r := range s.runs {
		if r.Status.IsTerminal() || strings.TrimSpace(r.SessionID) == "" || strings.TrimSpace(r.ID) == "" {
			continue
		}
		sid := strings.TrimSpace(r.SessionID)
		out[sid] = append(out[sid], r.ID)
	}
	s.mu.Unlock()
	for sid := range out {
		sort.Strings(out[sid])
	}
	return out
}

// RecoveryMetadata computes structured recovery state (including resumableRunIds)
// for sessionID (or globally when sessionID is empty).
func (s *Store) RecoveryMetadata(sessionID string) RecoveryMetadata {
	meta := RecoveryMetadata{
		ResumableRunIDs: []string{},
	}
	if s == nil {
		return meta
	}
	wantSession := strings.TrimSpace(sessionID)
	s.mu.Lock()
	meta.RecoveredAt = s.lastRecoveredAt
	for _, r := range s.runs {
		if r.Status.IsTerminal() {
			continue
		}
		if wantSession != "" && strings.TrimSpace(r.SessionID) != wantSession {
			continue
		}
		meta.ResumableRunIDs = append(meta.ResumableRunIDs, r.ID)
		switch r.Status {
		case StatusSuspendedHandoff:
			meta.PendingHandoffIDs = append(meta.PendingHandoffIDs, r.ID)
		case StatusSuspendedApproval:
			if r.Suspension != nil && r.Suspension.Kind == "restart_confirm" {
				meta.NeedsConfirmIDs = append(meta.NeedsConfirmIDs, r.ID)
			} else {
				meta.PendingApprovalIDs = append(meta.PendingApprovalIDs, r.ID)
			}
		case StatusPending, StatusRunning:
			if s.lastAutoResumed != nil && s.lastAutoResumed[r.ID] {
				meta.AutoResumedIDs = append(meta.AutoResumedIDs, r.ID)
			}
		}
	}
	s.mu.Unlock()
	sort.Strings(meta.ResumableRunIDs)
	sort.Strings(meta.AutoResumedIDs)
	sort.Strings(meta.NeedsConfirmIDs)
	sort.Strings(meta.PendingApprovalIDs)
	sort.Strings(meta.PendingHandoffIDs)
	return meta
}
