package orchestration

import (
	"context"
	"errors"
	"strings"
	"time"
)

var (
	// ErrParentSessionNotFound reports that a plan's parent session no longer exists.
	ErrParentSessionNotFound = errors.New("parent session not found")
	// ErrPlanMergeInProgress reports that a merge is already running for this plan.
	ErrPlanMergeInProgress = errors.New("orchestration plan merge is already in progress")
)

// ParentFinalizer is an optional extension implemented by session backends that
// can wait until the parent conversation is idle and dispatch a wrap-up turn
// without interrupting or steering an active user turn.
type ParentFinalizer interface {
	WaitIdle(ctx context.Context, sessionID string) error
	IsBusy(sessionID string) bool
	DispatchIfIdle(ctx context.Context, sessionID, prompt string, req PlanRequest) (dispatched bool, err error)
}

// ParentTurnTracker is an optional extension to ParentFinalizer that returns
// the dispatched user message ID and lets orchestration observe when the
// parent wrap-up turn completes or fails.
type ParentTurnTracker interface {
	DispatchIfIdleWithID(ctx context.Context, sessionID, prompt string, req PlanRequest) (dispatched bool, messageID string, err error)
	WaitTurnOutcome(ctx context.Context, sessionID, messageID string) (string, error)
}

// PlanObserver is an optional extension implemented by session backends that
// forward convoy plan state transitions (e.g. over SSE) to connected clients.
type PlanObserver interface {
	NotifyPlanUpdated(plan Plan)
}

// WorktreeCleaner is an optional extension implemented by session backends that
// tear down clean temporary subtask worktrees after a merge while keeping every
// subtask's conversation transcript intact.
type WorktreeCleaner interface {
	CleanupWorktrees(sessionIDs []string) error
}

func mergedTaskSessionIDs(plan Plan, targetSessionID string) []string {
	targetID := strings.TrimSpace(targetSessionID)
	parentID := strings.TrimSpace(plan.ParentSessionID)
	seen := make(map[string]bool, len(plan.Tasks))
	ids := make([]string, 0, len(plan.Tasks))
	for _, task := range plan.Tasks {
		if task.Status != StatusSucceeded {
			continue
		}
		sid := strings.TrimSpace(task.SessionID)
		if sid == "" || sid == targetID || sid == parentID || seen[sid] {
			continue
		}
		seen[sid] = true
		ids = append(ids, sid)
	}
	return ids
}

func (s *Service) cleanupCleanTaskWorktree(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if s == nil || s.sessions == nil || sid == "" {
		return
	}
	cleaner, ok := s.sessions.(WorktreeCleaner)
	if !ok {
		return
	}
	// Best-effort non-force cleanup: removes an untouched empty worktree (e.g.
	// after a rolled-back prerequisite merge conflict) while preserving dirty worktrees.
	_ = cleaner.CleanupWorktrees([]string{sid})
}

func (s *Service) cleanupMergedWorktrees(plan Plan, targetSessionID string) {
	if s == nil || s.sessions == nil || !plan.Isolated || plan.MergedAt == 0 || strings.TrimSpace(plan.MergeError) != "" {
		return
	}
	cleaner, ok := s.sessions.(WorktreeCleaner)
	if !ok {
		return
	}
	ids := mergedTaskSessionIDs(plan, targetSessionID)
	if len(ids) == 0 {
		return
	}
	// Best-effort cleanup: a teardown error must never invalidate a clean merge
	// or prevent the parent session from running its wrap-up turn.
	_ = cleaner.CleanupWorktrees(ids)
}

func (s *Service) notifyPlan(plan Plan) {
	if s == nil || s.sessions == nil || plan.ID == "" {
		return
	}
	if obs, ok := s.sessions.(PlanObserver); ok {
		obs.NotifyPlanUpdated(plan)
	}
}

func (s *Service) persistAndNotify(snap planSnapshot) error {
	if snap.plan.ID == "" {
		return nil
	}
	err := s.persist(snap)
	s.notifyPlan(snap.plan)
	return err
}

func (s *Service) supportsParentFinalize() bool {
	if s == nil || s.sessions == nil {
		return false
	}
	_, ok := s.sessions.(ParentFinalizer)
	return ok
}

func (s *Service) canAutoFinalizeLocked(run *planRun, epoch int64) bool {
	if !s.supportsParentFinalize() || run == nil || run.epoch != epoch {
		return false
	}
	if !run.plan.AutoFinalize || strings.TrimSpace(run.plan.ParentSessionID) == "" {
		return false
	}
	if run.plan.Status != StatusSucceeded && run.plan.Status != StatusFailed {
		return false
	}
	return run.plan.FinalizedEpoch != epoch
}

func (s *Service) releaseRunCancel(planID string, epoch int64) {
	s.lockPlanUpdates(planID)
	var cancel context.CancelFunc
	if run := s.plans[planID]; run != nil && run.epoch == epoch && run.cancel != nil {
		cancel = run.cancel
		run.cancel = nil
	}
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (run *planRun) finishDispatchLocked() {
	if run.dispatchDone != nil {
		close(run.dispatchDone)
		run.dispatchDone = nil
	}
}

func (s *Service) recordFinalizeOutcome(planID string, epoch int64, status, errText string) {
	s.lockPlanUpdates(planID)
	run := s.plans[planID]
	if run == nil || run.epoch != epoch {
		s.mu.Unlock()
		return
	}
	run.finishDispatchLocked()
	if run.plan.FinalizeStatus == FinalizeSkipped {
		s.mu.Unlock()
		return
	}
	now := time.Now().UnixMilli()
	run.plan.FinalizeStatus = status
	run.plan.FinalizeError = clip(strings.TrimSpace(errText), 500)
	run.plan.UpdatedAt = now
	if status == FinalizeDispatched || status == FinalizeSkipped {
		run.plan.FinalizedEpoch = epoch
	}
	if status == FinalizeSkipped {
		run.plan.MergeError = ""
	}
	if status == FinalizeDispatched {
		run.plan.FinalizedAt = now
	}
	snap := snapshotLocked(run)
	s.mu.Unlock()
	_ = s.persistAndNotify(snap)
}

func (s *Service) recordFinalizeDispatched(planID string, epoch int64, msgID string, trackTurn bool) {
	s.lockPlanUpdates(planID)
	run := s.plans[planID]
	if run == nil || run.epoch != epoch {
		s.mu.Unlock()
		return
	}
	run.finishDispatchLocked()
	if run.plan.FinalizeStatus == FinalizeSkipped {
		s.mu.Unlock()
		return
	}
	now := time.Now().UnixMilli()
	run.plan.FinalizeStatus = FinalizeDispatched
	run.plan.FinalizeError = ""
	run.plan.FinalizedEpoch = epoch
	run.plan.FinalizedAt = now
	run.plan.FinalizeMessageID = strings.TrimSpace(msgID)
	if trackTurn {
		run.plan.FinalizeTurnStatus = FinalizeTurnRunning
		run.plan.FinalizeTurnError = ""
		run.plan.FinalizeCompletedAt = 0
	}
	run.plan.UpdatedAt = now
	snap := snapshotLocked(run)
	s.mu.Unlock()
	_ = s.persistAndNotify(snap)
}

func (s *Service) recordFinalizeTurnOutcome(planID string, epoch int64, turnStatus, errText string) {
	s.lockPlanUpdates(planID)
	run := s.plans[planID]
	if run == nil || run.epoch != epoch {
		s.mu.Unlock()
		return
	}
	if run.plan.FinalizeStatus != FinalizeDispatched || run.plan.FinalizeTurnStatus != FinalizeTurnRunning {
		s.mu.Unlock()
		return
	}
	now := time.Now().UnixMilli()
	run.plan.FinalizeTurnStatus = turnStatus
	run.plan.FinalizeTurnError = clip(strings.TrimSpace(errText), 500)
	if turnStatus == FinalizeTurnCompleted || turnStatus == FinalizeTurnFailed {
		run.plan.FinalizeCompletedAt = now
	}
	run.plan.UpdatedAt = now
	snap := snapshotLocked(run)
	s.mu.Unlock()
	_ = s.persistAndNotify(snap)
}

func (p Plan) finalizing() bool {
	return p.FinalizeStatus == FinalizePending || p.FinalizeTurnStatus == FinalizeTurnRunning
}

// Merge folds the uncommitted changes of a succeeded isolated plan's leaf task
// worktrees into targetSessionID (or the plan's ParentSessionID when omitted).
func (s *Service) Merge(id, targetSessionID string) (Plan, error) {
	if s.sessions == nil {
		return Plan{}, errors.New("convoy sessions are unavailable")
	}
	targetSessionID = strings.TrimSpace(targetSessionID)
	s.lockPlanUpdates(id)
	run := s.plans[id]
	if run == nil {
		s.mu.Unlock()
		return Plan{}, ErrPlanNotFound
	}
	if run.plan.Status != StatusSucceeded {
		s.mu.Unlock()
		return Plan{}, ErrPlanNotSucceeded
	}
	if !run.plan.Isolated {
		s.mu.Unlock()
		return Plan{}, ErrPlanNotIsolated
	}
	if targetSessionID == "" {
		targetSessionID = run.plan.ParentSessionID
	}
	if targetSessionID == "" {
		s.mu.Unlock()
		return Plan{}, ErrTargetSessionRequired
	}
	if run.plan.ParentSessionID != "" && targetSessionID != run.plan.ParentSessionID {
		s.mu.Unlock()
		return Plan{}, ErrTargetSessionMismatch
	}
	if run.plan.MergedAt > 0 {
		plan := clonePlan(run.plan)
		s.mu.Unlock()
		return plan, nil
	}
	if run.plan.finalizing() {
		s.mu.Unlock()
		return Plan{}, ErrPlanActive
	}
	if run.merging {
		s.mu.Unlock()
		return Plan{}, ErrPlanMergeInProgress
	}
	run.merging = true
	run.mergeToken++
	mergeToken := run.mergeToken
	sources := leafSessionIDs(run.plan)
	epoch := run.epoch
	s.mu.Unlock()

	var mergeErr error
	if len(sources) > 0 {
		mergeErr = s.sessions.Merge(targetSessionID, sources)
	}

	s.mu.Lock()
	run = s.plans[id]
	if run == nil {
		s.mu.Unlock()
		if mergeErr != nil {
			return Plan{}, mergeErr
		}
		return Plan{}, ErrPlanNotFound
	}
	if run.mergeToken == mergeToken {
		run.merging = false
	}
	if mergeErr != nil {
		s.mu.Unlock()
		return Plan{}, mergeErr
	}
	var snap planSnapshot
	if run.epoch == epoch {
		now := time.Now().UnixMilli()
		run.plan.MergedAt = now
		run.plan.MergeError = ""
		run.plan.UpdatedAt = now
		snap = snapshotLocked(run)
	}
	plan := clonePlan(run.plan)
	s.mu.Unlock()
	if snap.plan.ID != "" {
		_ = s.persistAndNotify(snap)
	}
	s.cleanupMergedWorktrees(plan, targetSessionID)
	return plan, nil
}

// ForgetParentSession stops any pending parent finalization bound to a deleted
// parent session so background waiters exit immediately.
func (s *Service) ForgetParentSession(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if s == nil || sessionID == "" {
		return
	}
	now := time.Now().UnixMilli()
	var snaps []planSnapshot
	var cancels []context.CancelFunc

	s.lockPlanUpdates("")
	for _, run := range s.plans {
		if run == nil || strings.TrimSpace(run.plan.ParentSessionID) != sessionID {
			continue
		}
		if run.plan.FinalizeStatus == FinalizePending {
			run.plan.FinalizeStatus = FinalizeSkipped
			run.plan.RestartPending = false
			run.plan.FinalizeError = ""
			run.plan.FinalizedEpoch = run.epoch
			run.plan.UpdatedAt = now
			snaps = append(snaps, snapshotLocked(run))
			if terminal(run.plan.Status) && run.cancel != nil {
				cancels = append(cancels, run.cancel)
				run.cancel = nil
			}
			continue
		}
		if run.plan.FinalizeTurnStatus == FinalizeTurnRunning {
			run.plan.FinalizeTurnStatus = FinalizeTurnNone
			run.plan.FinalizeTurnError = ""
			run.plan.RestartPending = false
			run.plan.UpdatedAt = now
			snaps = append(snaps, snapshotLocked(run))
			if terminal(run.plan.Status) && run.cancel != nil {
				cancels = append(cancels, run.cancel)
				run.cancel = nil
			}
		}
	}
	s.mu.Unlock()

	for _, snap := range snaps {
		_ = s.persistAndNotify(snap)
	}
	for _, cancel := range cancels {
		cancel()
	}
}

func (s *Service) finalizeParent(ctx context.Context, planID string, request PlanRequest, epoch int64) {
	finalizer, ok := s.sessions.(ParentFinalizer)
	if !ok {
		return
	}
	defer func() {
		if ctx.Err() == nil {
			s.releaseRunCancel(planID, epoch)
		}
	}()

	s.mu.Lock()
	run := s.plans[planID]
	if run == nil || run.epoch != epoch || !run.plan.AutoFinalize || run.plan.Status == StatusCancelled {
		s.mu.Unlock()
		return
	}
	parentID := strings.TrimSpace(run.plan.ParentSessionID)
	s.mu.Unlock()
	if parentID == "" {
		s.recordFinalizeOutcome(planID, epoch, FinalizeSkipped, "")
		return
	}

	release, acquired := s.finalizeLocks.acquire(ctx, parentID)
	if !acquired {
		return
	}
	released := false
	releaseOnce := func() {
		if !released {
			released = true
			release()
		}
	}
	defer releaseOnce()

	tracker, canTrackTurn := s.sessions.(ParentTurnTracker)

	for {
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		run = s.plans[planID]
		if run == nil || run.epoch != epoch || !run.plan.AutoFinalize || run.plan.Status == StatusCancelled || run.plan.FinalizedEpoch == epoch {
			s.mu.Unlock()
			return
		}
		needMerge := run.plan.Status == StatusSucceeded &&
			run.plan.Isolated &&
			run.plan.AutoMerge &&
			run.plan.MergedAt == 0 &&
			run.plan.MergeError == ""
		s.mu.Unlock()

		if err := finalizer.WaitIdle(ctx, parentID); err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return
			}
			if errors.Is(err, ErrParentSessionNotFound) {
				s.recordFinalizeOutcome(planID, epoch, FinalizeSkipped, "")
				return
			}
			s.recordFinalizeOutcome(planID, epoch, FinalizeFailed, err.Error())
			return
		}

		if needMerge {
			if finalizer.IsBusy(parentID) {
				continue
			}
			cont, mergeBusy := s.autoMergeLeafWorktrees(ctx, planID, parentID, epoch)
			if !cont {
				return
			}
			if mergeBusy {
				timer := time.NewTimer(100 * time.Millisecond)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return
				}
				continue
			}
		}

		s.lockPlanUpdates(planID)
		run = s.plans[planID]
		if run == nil || run.epoch != epoch || !run.plan.AutoFinalize || run.plan.FinalizeStatus != FinalizePending || run.plan.FinalizedEpoch == epoch || ctx.Err() != nil {
			s.mu.Unlock()
			return
		}
		run.dispatchDone = make(chan struct{})
		planCopy := clonePlan(run.plan)
		s.mu.Unlock()

		prompt := buildParentFinalizePrompt(planCopy)
		var (
			dispatched bool
			msgID      string
			err        error
		)
		if canTrackTurn {
			dispatched, msgID, err = tracker.DispatchIfIdleWithID(ctx, parentID, prompt, request)
		} else {
			dispatched, err = finalizer.DispatchIfIdle(ctx, parentID, prompt, request)
		}
		if err != nil {
			if errors.Is(err, ErrParentSessionNotFound) {
				s.recordFinalizeOutcome(planID, epoch, FinalizeSkipped, "")
				return
			}
			s.recordFinalizeOutcome(planID, epoch, FinalizeFailed, err.Error())
			return
		}
		if !dispatched {
			s.mu.Lock()
			if run.epoch == epoch {
				run.finishDispatchLocked()
			}
			s.mu.Unlock()
			// The parent session became busy right before dispatch; wait and retry
			// without interrupting the active turn.
			timer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return
			}
			continue
		}
		if canTrackTurn {
			s.recordFinalizeDispatched(planID, epoch, msgID, true)
			releaseOnce()
			s.trackParentFinalizeTurn(ctx, tracker, planID, parentID, msgID, epoch)
			return
		}
		s.recordFinalizeOutcome(planID, epoch, FinalizeDispatched, "")
		return
	}
}

func (s *Service) trackParentFinalizeTurn(ctx context.Context, tracker ParentTurnTracker, planID, parentID, msgID string, epoch int64) {
	if tracker == nil || strings.TrimSpace(parentID) == "" {
		return
	}
	_, err := tracker.WaitTurnOutcome(ctx, parentID, msgID)
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	if errors.Is(err, ErrParentSessionNotFound) {
		s.recordFinalizeTurnOutcome(planID, epoch, FinalizeTurnNone, "")
		return
	}
	if err != nil {
		s.recordFinalizeTurnOutcome(planID, epoch, FinalizeTurnFailed, err.Error())
		return
	}
	s.recordFinalizeTurnOutcome(planID, epoch, FinalizeTurnCompleted, "")
}

func (s *Service) resumeParentFinalizeTurn(ctx context.Context, planID, parentID, msgID string, epoch int64) {
	defer func() {
		if ctx.Err() == nil {
			s.releaseRunCancel(planID, epoch)
		}
	}()
	tracker, ok := s.sessions.(ParentTurnTracker)
	if !ok || strings.TrimSpace(parentID) == "" {
		s.recordFinalizeTurnOutcome(planID, epoch, FinalizeTurnNone, "")
		return
	}
	s.trackParentFinalizeTurn(ctx, tracker, planID, parentID, msgID, epoch)
}

// autoMergeLeafWorktrees folds succeeded isolated leaf worktrees into parentID.
// Returns cont=false if the plan epoch was superseded or cancelled, or
// mergeBusy=true if a manual merge is currently running for this plan.
func (s *Service) autoMergeLeafWorktrees(ctx context.Context, planID, parentID string, epoch int64) (cont bool, mergeBusy bool) {
	s.lockPlanUpdates(planID)
	run := s.plans[planID]
	if run == nil || run.epoch != epoch || run.plan.Status != StatusSucceeded || run.plan.FinalizeStatus != FinalizePending || ctx.Err() != nil {
		s.mu.Unlock()
		return false, false
	}
	if !run.plan.Isolated || !run.plan.AutoMerge || run.plan.MergedAt > 0 || run.plan.MergeError != "" {
		s.mu.Unlock()
		return true, false
	}
	if run.merging {
		s.mu.Unlock()
		return true, true
	}
	run.merging = true
	run.mergeToken++
	mergeToken := run.mergeToken
	done := make(chan struct{})
	run.autoMergeDone = done
	sources := leafSessionIDs(run.plan)
	s.mu.Unlock()

	var mergeErr error
	if len(sources) > 0 && ctx.Err() == nil {
		mergeErr = s.sessions.Merge(parentID, sources)
	}

	s.mu.Lock()
	close(done)
	run = s.plans[planID]
	if run == nil {
		s.mu.Unlock()
		return false, false
	}
	if run.mergeToken == mergeToken {
		run.merging = false
		run.autoMergeDone = nil
	}
	if run.epoch != epoch || ctx.Err() != nil {
		s.mu.Unlock()
		return false, false
	}
	now := time.Now().UnixMilli()
	if mergeErr == nil {
		run.plan.MergedAt = now
		run.plan.MergeError = ""
	} else {
		run.plan.MergeError = clip(strings.TrimSpace(mergeErr.Error()), 2000)
	}
	run.plan.UpdatedAt = now
	snap := snapshotLocked(run)
	s.mu.Unlock()
	_ = s.persistAndNotify(snap)
	if mergeErr == nil {
		s.cleanupMergedWorktrees(snap.plan, parentID)
	}
	return true, false
}
