package orchestration

import (
	"context"
	"strings"
	"time"
)

const maxConvoyRestartRecoveries = 2

var convoyRestartMaxAge = 30 * time.Minute

// IsolatedTaskValidator prevents reuse of sessions that lost their worktree
// between a plan checkpoint and the next process start.
type IsolatedTaskValidator interface {
	ValidateIsolatedTask(sessionID, directory string) error
}

// ResumableSessions is an optional extension implemented by session backends
// that can attach to or resume an interrupted conversation turn across a Hoxi
// restart without discarding work already saved in its isolated worktree.
type ResumableSessions interface {
	Resume(ctx context.Context, sessionID, prompt string, req PlanRequest) (string, error)
}

func (s *Service) resumeOrRunSession(ctx context.Context, sessionID, prompt string, req PlanRequest, isResume bool) (string, error) {
	if isResume {
		if rs, ok := s.sessions.(ResumableSessions); ok {
			return rs.Resume(ctx, sessionID, prompt, req)
		}
	}
	return s.sessions.Run(ctx, sessionID, prompt, req)
}

func (s *Service) restorePlan(plan Plan, now int64) *planRun {
	epoch := plan.Epoch
	if epoch <= 0 {
		epoch = 1
		plan.Epoch = epoch
	}
	if plan.Status == StatusCancelled {
		// Cancel snapshots the plan before aborting its workers. After a
		// process restart no worker remains to settle that snapshot for Retry.
		changed := plan.RestartPending
		plan.RestartPending = false
		if plan.FinalizeStatus == FinalizePending {
			plan.FinalizeStatus = FinalizeSkipped
			changed = true
		}
		for i := range plan.Tasks {
			task := &plan.Tasks[i]
			if task.Status == StatusRunning || task.Status == StatusQueued {
				task.Status = StatusCancelled
				task.Error = "cancelled"
				task.EndedAt = now
				changed = true
			}
		}
		if changed {
			plan.UpdatedAt = now
			_ = s.store.SaveSeq(plan, 1)
		}
		return &planRun{plan: plan, epoch: epoch, seq: 1}
	}
	maxAgeMs := convoyRestartMaxAge.Milliseconds()
	fresh := maxAgeMs <= 0 || (plan.UpdatedAt > 0 && now-plan.UpdatedAt <= maxAgeMs)
	if terminal(plan.Status) {
		if plan.FinalizeStatus == FinalizePending {
			if plan.RestartPending && fresh && plan.RestartRecoveries < maxConvoyRestartRecoveries {
				return &planRun{plan: plan, epoch: epoch, seq: 1}
			}
			plan.RestartPending = false
			plan.FinalizeStatus = FinalizeFailed
			plan.FinalizeError = interruptedError
			plan.UpdatedAt = now
			_ = s.store.SaveSeq(plan, 1)
		} else if plan.FinalizeStatus == FinalizeDispatched && plan.FinalizeTurnStatus == FinalizeTurnRunning {
			if plan.RestartPending && fresh && plan.RestartRecoveries < maxConvoyRestartRecoveries {
				return &planRun{plan: plan, epoch: epoch, seq: 1}
			}
			plan.RestartPending = false
			plan.FinalizeTurnStatus = FinalizeTurnFailed
			plan.FinalizeTurnError = interruptedError
			plan.FinalizeCompletedAt = now
			plan.UpdatedAt = now
			_ = s.store.SaveSeq(plan, 1)
		} else if plan.RestartPending {
			// A cancelled/skipped wrap-up has no scheduler left to resume.
			plan.RestartPending = false
			_ = s.store.SaveSeq(plan, 1)
		}
		return &planRun{plan: plan, epoch: epoch, seq: 1}
	}
	if plan.RestartPending && fresh && plan.RestartRecoveries < maxConvoyRestartRecoveries {
		plan.Status = StatusRunning
		plan.Error = ""
		for i := range plan.Tasks {
			if plan.Tasks[i].Status == StatusRunning {
				// Re-queue while preserving SessionID and PrerequisitesMerged so
				// executeTask resumes the existing conversation and worktree.
				plan.Tasks[i].Status = StatusQueued
			}
		}
		return &planRun{plan: plan, epoch: epoch, seq: 1}
	}
	plan.RestartPending = false
	plan.Status = StatusFailed
	plan.Error = interruptedError
	if plan.FinalizeStatus == FinalizePending {
		plan.FinalizeStatus = FinalizeFailed
		plan.FinalizeError = interruptedError
	}
	for i := range plan.Tasks {
		task := &plan.Tasks[i]
		if task.Status == StatusRunning || task.Status == StatusQueued {
			task.Status = StatusFailed
			task.Error = interruptedError
			task.EndedAt = now
		}
	}
	plan.UpdatedAt = now
	_ = s.store.SaveSeq(plan, 1)
	return &planRun{plan: plan, epoch: epoch, seq: 1}
}

// PrepareForRestart checkpoints every active convoy plan as RestartPending and
// detaches its current scheduler epoch before child sessions are stopped, so
// shutdown aborts do not mark in-flight tasks as permanently failed.
func (s *Service) PrepareForRestart() {
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s.prepareForRestart(ctx)
}

func (s *Service) prepareForRestart(ctx context.Context) {
	// Wait for merge results and dispatch acceptance, not for the parent turn.
	// Recheck under mu so neither can start between the drain and checkpoint.
	for {
		s.lockPlanUpdates("")
		var pending <-chan struct{}
		for _, run := range s.plans {
			if run == nil || run.plan.FinalizeStatus != FinalizePending {
				continue
			}
			pending = run.autoMergeDone
			if pending == nil {
				pending = run.dispatchDone
			}
			if pending != nil {
				break
			}
		}
		if pending == nil || ctx.Err() != nil {
			break
		}
		s.mu.Unlock()
		select {
		case <-pending:
		case <-ctx.Done():
		}
	}
	now := time.Now().UnixMilli()
	var snaps []planSnapshot
	var cancels []context.CancelFunc

	for _, run := range s.plans {
		if run == nil {
			continue
		}
		activeTasks := !terminal(run.plan.Status)
		pendingFinalize := terminal(run.plan.Status) &&
			run.plan.FinalizeStatus == FinalizePending &&
			run.plan.AutoFinalize &&
			strings.TrimSpace(run.plan.ParentSessionID) != ""
		trackingFinalizeTurn := terminal(run.plan.Status) &&
			run.plan.FinalizeStatus == FinalizeDispatched &&
			run.plan.FinalizeTurnStatus == FinalizeTurnRunning &&
			strings.TrimSpace(run.plan.ParentSessionID) != ""
		if !activeTasks && !pendingFinalize && !trackingFinalizeTurn {
			continue
		}
		run.epoch++
		run.plan.Epoch = run.epoch
		run.plan.RestartPending = true
		if pendingFinalize && run.autoMergeDone != nil {
			// The merge may already have changed the parent workspace. Don't
			// replay it or dispatch a wrap-up claiming a known result.
			run.plan.RestartPending = false
			run.plan.FinalizeStatus = FinalizeFailed
			run.plan.MergeError = "automatic merge outcome unknown at restart; inspect the parent workspace before retrying"
			run.plan.FinalizeError = run.plan.MergeError
		} else if pendingFinalize && run.dispatchDone != nil {
			// An unacknowledged request may already have taken effect. Never
			// automatically replay it if shutdown cannot wait for its receipt.
			run.finishDispatchLocked()
			run.plan.RestartPending = false
			run.plan.FinalizeStatus = FinalizeFailed
			run.plan.FinalizeError = "parent dispatch outcome unknown at restart; check the parent session before retrying"
		}
		run.plan.UpdatedAt = now
		snaps = append(snaps, snapshotLocked(run))
		if run.cancel != nil {
			cancels = append(cancels, run.cancel)
			run.cancel = nil
		}
	}
	s.mu.Unlock()

	for _, snap := range snaps {
		_ = s.persist(snap)
	}
	for _, cancel := range cancels {
		cancel()
	}
}

// ResumeAfterRestart restarts scheduling for any convoy plans that were
// checkpointed via PrepareForRestart prior to the restart.
func (s *Service) ResumeAfterRestart(ctx context.Context) {
	if s == nil || s.sessions == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	type pendingLaunch struct {
		id            string
		req           PlanRequest
		epoch         int64
		ctx           context.Context
		snap          planSnapshot
		finalizeOnly  bool
		trackTurnOnly bool
		parentID      string
		finalizeMsgID string
	}
	var launches []pendingLaunch
	now := time.Now().UnixMilli()

	type pendingCandidate struct {
		id            string
		req           PlanRequest
		isolated      bool
		finalizeOnly  bool
		trackTurnOnly bool
		parentID      string
		finalizeMsgID string
	}
	var candidates []pendingCandidate

	s.mu.Lock()
	for id, run := range s.plans {
		if run == nil || !run.plan.RestartPending {
			continue
		}
		finalizeOnly := terminal(run.plan.Status) &&
			run.plan.FinalizeStatus == FinalizePending &&
			run.plan.AutoFinalize &&
			strings.TrimSpace(run.plan.ParentSessionID) != ""
		trackTurnOnly := terminal(run.plan.Status) &&
			run.plan.FinalizeStatus == FinalizeDispatched &&
			run.plan.FinalizeTurnStatus == FinalizeTurnRunning &&
			strings.TrimSpace(run.plan.ParentSessionID) != ""
		if terminal(run.plan.Status) && !finalizeOnly && !trackTurnOnly {
			continue
		}
		req := PlanRequest{
			Directory:       run.plan.Directory,
			ParentSessionID: run.plan.ParentSessionID,
			Title:           run.plan.Title,
			Mode:            run.plan.Mode,
			Model:           run.plan.Model,
			Provider:        run.plan.Provider,
			Concurrency:     run.plan.Concurrency,
			AutoFinalize:    boolPtr(run.plan.AutoFinalize),
			AutoMerge:       boolPtr(run.plan.AutoMerge),
			Tasks:           make([]TaskSpec, 0, len(run.plan.Tasks)),
		}
		for _, task := range run.plan.Tasks {
			req.Tasks = append(req.Tasks, TaskSpec{
				ID:           strings.TrimSpace(task.ID),
				Title:        task.Title,
				Agent:        task.Agent,
				WorkspaceDir: task.WorkspaceDir,
				Directory:    task.Directory,
				TargetPaths:  append([]string(nil), task.TargetPaths...),
				Prompt:       task.Prompt,
				DependsOn:    append([]string(nil), task.DependsOn...),
			})
		}
		candidates = append(candidates, pendingCandidate{
			id:            id,
			req:           req,
			isolated:      run.plan.Isolated,
			finalizeOnly:  finalizeOnly,
			trackTurnOnly: trackTurnOnly,
			parentID:      strings.TrimSpace(run.plan.ParentSessionID),
			finalizeMsgID: strings.TrimSpace(run.plan.FinalizeMessageID),
		})
	}
	s.mu.Unlock()

	capped := make(map[string]int, len(candidates))
	for _, c := range candidates {
		capped[c.id] = s.capConcurrency(c.req, c.isolated)
	}

	s.mu.Lock()
	for _, c := range candidates {
		run := s.plans[c.id]
		if run == nil || !run.plan.RestartPending {
			continue
		}
		req := c.req
		req.Concurrency = capped[c.id]
		run.plan.Concurrency = req.Concurrency
		run.plan.RestartPending = false
		run.plan.RestartRecoveries++
		if !c.finalizeOnly && !c.trackTurnOnly {
			run.plan.Status = StatusRunning
			run.plan.Error = ""
		}
		run.plan.UpdatedAt = now
		run.epoch++
		run.plan.Epoch = run.epoch
		planCtx, cancel := context.WithCancel(ctx)
		run.cancel = cancel
		run.wakeCh = make(chan struct{}, 1)
		launches = append(launches, pendingLaunch{
			id:            c.id,
			req:           req,
			epoch:         run.epoch,
			ctx:           planCtx,
			snap:          snapshotLocked(run),
			finalizeOnly:  c.finalizeOnly,
			trackTurnOnly: c.trackTurnOnly,
			parentID:      c.parentID,
			finalizeMsgID: c.finalizeMsgID,
		})
	}
	s.mu.Unlock()

	for _, item := range launches {
		_ = s.persistAndNotify(item.snap)
		launch := item
		switch {
		case launch.trackTurnOnly:
			s.spawn(func() {
				s.resumeParentFinalizeTurn(launch.ctx, launch.id, launch.parentID, launch.finalizeMsgID, launch.epoch)
			})
		case launch.finalizeOnly:
			s.spawn(func() { s.finalizeParent(launch.ctx, launch.id, launch.req, launch.epoch) })
		default:
			s.spawn(func() { s.run(launch.ctx, launch.id, launch.req, launch.epoch) })
		}
	}
}

func (s *Service) spawn(fn func()) {
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		fn()
	}()
}

// WaitIdle blocks until all background plan schedulers, task workers, and
// finalization/persistence goroutines started by this Service have exited.
func (s *Service) WaitIdle() {
	if s == nil {
		return
	}
	s.bg.Wait()
}

// Close cancels any active (non-restart-checkpointed) plan contexts and waits
// up to timeout for background orchestration goroutines to finish before
// shutdown tears down underlying session storage.
func (s *Service) Close(timeout time.Duration) {
	if s == nil {
		return
	}
	var cancels []context.CancelFunc
	s.mu.Lock()
	s.closed = true
	for _, run := range s.plans {
		if run != nil && run.cancel != nil {
			cancels = append(cancels, run.cancel)
			run.cancel = nil
		}
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	if timeout <= 0 {
		s.bg.Wait()
		return
	}
	done := make(chan struct{})
	go func() {
		s.bg.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}
