package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/browser"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/workflow"
)

type durableWorkflowState struct {
	mu              sync.Mutex
	wg              sync.WaitGroup
	store           *workflow.Store
	locks           *workflow.StoreLockManager
	activeRuns      map[string]context.CancelFunc
	approvalCancels map[string]context.CancelFunc
	runDone         map[string]chan struct{}
	closed          bool
}

func (g *Gateway) initDurableWorkflows() {
	if g == nil {
		return
	}
	g.durableWorkflow.mu.Lock()
	if g.durableWorkflow.store == nil {
		g.durableWorkflow.store = workflow.NewStore(hoxipaths.DurableWorkflowsPath())
	}
	if g.durableWorkflow.locks == nil {
		g.durableWorkflow.locks = workflow.NewStoreLockManager()
	}
	if g.durableWorkflow.activeRuns == nil {
		g.durableWorkflow.activeRuns = make(map[string]context.CancelFunc)
	}
	if g.durableWorkflow.approvalCancels == nil {
		g.durableWorkflow.approvalCancels = make(map[string]context.CancelFunc)
	}
	if g.durableWorkflow.runDone == nil {
		g.durableWorkflow.runDone = make(map[string]chan struct{})
	}
	g.durableWorkflow.mu.Unlock()

	if g.runner != nil {
		g.runner.SetAutonomyKillSwitchHook(g.handleAutonomyKillSwitch)
		g.runner.SetAutonomyRouteGuard(g.verifyStrictDesktopTokenRequest("Autonomy policy management"))
	}
}

func (g *Gateway) isDurableWorkflowClosing() bool {
	if g == nil {
		return false
	}
	g.durableWorkflow.mu.Lock()
	closed := g.durableWorkflow.closed
	g.durableWorkflow.mu.Unlock()
	return closed
}

func (g *Gateway) closeDurableWorkflows() {
	if g == nil {
		return
	}
	g.durableWorkflow.mu.Lock()
	g.durableWorkflow.closed = true
	cancels := make([]context.CancelFunc, 0, len(g.durableWorkflow.activeRuns)+len(g.durableWorkflow.approvalCancels))
	for _, c := range g.durableWorkflow.activeRuns {
		if c != nil {
			cancels = append(cancels, c)
		}
	}
	for _, c := range g.durableWorkflow.approvalCancels {
		if c != nil {
			cancels = append(cancels, c)
		}
	}
	g.durableWorkflow.activeRuns = make(map[string]context.CancelFunc)
	g.durableWorkflow.approvalCancels = make(map[string]context.CancelFunc)
	g.durableWorkflow.mu.Unlock()
	for _, c := range cancels {
		c()
	}
	g.durableWorkflow.wg.Wait()
}

// DurableWorkflowStore exposes the persisted durable workflow store (auto-initialized on demand).
func (g *Gateway) DurableWorkflowStore() *workflow.Store {
	if g == nil {
		return nil
	}
	g.durableWorkflow.mu.Lock()
	if g.durableWorkflow.store == nil {
		g.durableWorkflow.store = workflow.NewStore(hoxipaths.DurableWorkflowsPath())
	}
	st := g.durableWorkflow.store
	g.durableWorkflow.mu.Unlock()
	return st
}

// SetDurableWorkflowStore overrides the durable workflow store (primarily for tests).
func (g *Gateway) SetDurableWorkflowStore(st *workflow.Store) {
	if g == nil || st == nil {
		return
	}
	g.initDurableWorkflows()
	g.durableWorkflow.mu.Lock()
	g.durableWorkflow.store = st
	g.durableWorkflow.mu.Unlock()
}

// StoreLockManager returns the gateway's (appId, storeId) mutual exclusion coordinator.
func (g *Gateway) StoreLockManager() *workflow.StoreLockManager {
	if g == nil {
		return nil
	}
	g.durableWorkflow.mu.Lock()
	if g.durableWorkflow.locks == nil {
		g.durableWorkflow.locks = workflow.NewStoreLockManager()
	}
	mgr := g.durableWorkflow.locks
	g.durableWorkflow.mu.Unlock()
	return mgr
}

func (g *Gateway) handleAutonomyKillSwitch(global bool, appID, storeID, reason string) {
	if g == nil {
		return
	}
	st := g.DurableWorkflowStore()
	cancelled := st.CancelByStore(global, appID, storeID, "kill switch: "+reason)
	g.durableWorkflow.mu.Lock()
	var cancels []context.CancelFunc
	for _, run := range cancelled {
		if c := g.durableWorkflow.activeRuns[run.ID]; c != nil {
			cancels = append(cancels, c)
			delete(g.durableWorkflow.activeRuns, run.ID)
		}
		if run.Suspension != nil && run.Suspension.ApprovalID != "" {
			if c := g.durableWorkflow.approvalCancels[run.Suspension.ApprovalID]; c != nil {
				cancels = append(cancels, c)
				delete(g.durableWorkflow.approvalCancels, run.Suspension.ApprovalID)
			}
		}
	}
	g.durableWorkflow.mu.Unlock()
	for _, c := range cancels {
		c()
	}
	if locks := g.StoreLockManager(); locks != nil {
		if global {
			locks.ForceReleaseAll()
		} else if appID != "" && storeID != "" {
			locks.ForceRelease(appID, storeID)
		}
	}
}

func durableStepKey(seq int, toolName string, args map[string]any) string {
	raw, _ := json.Marshal(args)
	sum := sha256.Sum256(raw)
	return fmt.Sprintf("step:%d:%s:%s", seq, strings.ToLower(strings.TrimSpace(toolName)), hex.EncodeToString(sum[:6]))
}

// StartDurableWorkflow creates a persisted durable workflow run and executes it
// either synchronously (wait=true, returning on completion or suspension) or
// asynchronously in the background (wait=false).
func (g *Gateway) StartDurableWorkflow(ctx context.Context, in workflow.CreateRunInput, wait bool) (workflow.RunRecord, error) {
	run, err := g.createDurableWorkflow(in)
	if err != nil {
		return workflow.RunRecord{}, err
	}
	if wait {
		return g.executeDurableRunSync(ctx, run.ID)
	}
	g.launchDurableRunAsync(run.ID)
	if latest, ok := g.DurableWorkflowStore().Get(run.ID); ok {
		return latest, nil
	}
	return run, nil
}

func (g *Gateway) createDurableWorkflow(in workflow.CreateRunInput) (workflow.RunRecord, error) {
	if g == nil {
		return workflow.RunRecord{}, errors.New("gateway unavailable")
	}
	g.initDurableWorkflows()
	if strings.TrimSpace(in.Directory) == "" {
		in.Directory = g.rootDir
	}
	if strings.TrimSpace(in.Mode) == "" {
		in.Mode = "build"
	}
	if strings.TrimSpace(in.Runtime) == "" {
		in.Runtime = string(runner.RuntimeNative)
	}
	return g.DurableWorkflowStore().Create(in)
}

// ResumeDurableWorkflow resumes a suspended or interrupted durable workflow
// from its persisted checkpoint.
func (g *Gateway) ResumeDurableWorkflow(ctx context.Context, runID string, wait bool) (workflow.RunRecord, error) {
	if g == nil {
		return workflow.RunRecord{}, errors.New("gateway unavailable")
	}
	g.initDurableWorkflows()
	st := g.DurableWorkflowStore()
	run, ok := st.Get(runID)
	if !ok {
		return workflow.RunRecord{}, workflow.ErrRunNotFound
	}
	if run.Status.IsTerminal() {
		return run, nil
	}
	if wait {
		return g.executeDurableRunSync(ctx, run.ID)
	}
	g.launchDurableRunAsync(run.ID)
	if latest, ok := st.Get(run.ID); ok {
		return latest, nil
	}
	return run, nil
}

// CancelDurableWorkflow stops an active or suspended durable workflow run.
func (g *Gateway) CancelDurableWorkflow(runID, reason string) (workflow.RunRecord, error) {
	if g == nil {
		return workflow.RunRecord{}, errors.New("gateway unavailable")
	}
	st := g.DurableWorkflowStore()
	updated, err := st.Update(runID, func(r *workflow.RunRecord) error {
		if r.Status.IsTerminal() {
			return nil
		}
		r.Status = workflow.StatusCancelled
		r.Error = firstNonEmptyGateway(strings.TrimSpace(reason), "cancelled by user")
		r.CompletedAt = time.Now().UnixMilli()
		return nil
	})
	if err != nil {
		return workflow.RunRecord{}, err
	}
	g.durableWorkflow.mu.Lock()
	cancel := g.durableWorkflow.activeRuns[updated.ID]
	delete(g.durableWorkflow.activeRuns, updated.ID)
	var appCancel context.CancelFunc
	if updated.Suspension != nil && updated.Suspension.ApprovalID != "" {
		appCancel = g.durableWorkflow.approvalCancels[updated.Suspension.ApprovalID]
		delete(g.durableWorkflow.approvalCancels, updated.Suspension.ApprovalID)
	}
	g.durableWorkflow.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if appCancel != nil {
		appCancel()
	}
	return updated, nil
}

func (g *Gateway) launchDurableRunAsync(runID string) {
	g.durableWorkflow.mu.Lock()
	if g.durableWorkflow.closed {
		g.durableWorkflow.mu.Unlock()
		return
	}
	if _, already := g.durableWorkflow.activeRuns[runID]; already {
		g.durableWorkflow.mu.Unlock()
		return
	}
	g.durableWorkflow.wg.Add(1)
	g.durableWorkflow.mu.Unlock()

	go func() {
		defer g.durableWorkflow.wg.Done()
		_, _ = g.executeDurableRunSync(context.Background(), runID)
	}()
}

func (g *Gateway) executeDurableRunSync(ctx context.Context, runID string) (workflow.RunRecord, error) {
	g.initDurableWorkflows()
	st := g.DurableWorkflowStore()
	run, ok := st.Get(runID)
	if !ok {
		return workflow.RunRecord{}, workflow.ErrRunNotFound
	}
	if run.Status.IsTerminal() {
		return run, nil
	}
	if g.runner != nil && run.AppID != "" && run.StoreID != "" {
		if halted, reason := g.runner.IsAutonomyKillSwitchEngaged(run.AppID, run.StoreID); halted {
			return g.CancelDurableWorkflow(runID, "kill switch engaged: "+reason)
		}
	}

	runCtx, cancel := context.WithCancel(ctx)
	doneCh := make(chan struct{})
	g.durableWorkflow.mu.Lock()
	if g.durableWorkflow.closed {
		g.durableWorkflow.mu.Unlock()
		cancel()
		return run, errors.New("gateway is shutting down")
	}
	if _, busy := g.durableWorkflow.activeRuns[runID]; busy {
		g.durableWorkflow.mu.Unlock()
		cancel()
		return run, errors.New("workflow run is already active")
	}
	g.durableWorkflow.activeRuns[runID] = cancel
	g.durableWorkflow.runDone[runID] = doneCh
	g.durableWorkflow.mu.Unlock()

	var enteredRunning bool
	var relaunch bool
	defer func() {
		cancel()
		g.durableWorkflow.mu.Lock()
		delete(g.durableWorkflow.activeRuns, runID)
		if ch := g.durableWorkflow.runDone[runID]; ch == doneCh {
			delete(g.durableWorkflow.runDone, runID)
		}
		closed := g.durableWorkflow.closed
		g.durableWorkflow.mu.Unlock()
		close(doneCh)
		if enteredRunning && !closed {
			if !relaunch {
				if cur, exists := st.Get(runID); exists && cur.Status == workflow.StatusPending {
					relaunch = true
				}
			}
			if relaunch {
				g.launchDurableRunAsync(runID)
			}
		}
	}()

	// Acquire (appId, storeId) store lock before touching store browser or writes.
	lockLease, lockErr := g.StoreLockManager().Acquire(runCtx, run.AppID, run.StoreID, run.ID, "workflow", "durable workflow execution")
	if lockLease != nil {
		defer lockLease.Release()
	}
	// A stopped caller must not leave a pending job that would run on the
	// next restart. Gateway shutdown cancels runCtx, not the owning caller.
	if cause := ctx.Err(); cause != nil && !g.isDurableWorkflowClosing() && !g.UpdateDraining() {
		if cause == context.DeadlineExceeded {
			// Preserve the busy result for the scheduler, but only after the
			// skipped run can no longer be replayed at startup.
			stopped, err := g.CancelDurableWorkflow(runID, "workflow deadline exceeded while waiting for store lock")
			if err != nil {
				return stopped, err
			}
			if lockErr != nil {
				return stopped, lockErr
			}
			return stopped, cause
		}
		return g.CancelDurableWorkflow(runID, "workflow request cancelled while waiting for store lock")
	}
	if lockErr != nil {
		return run, lockErr
	}

	// Mark running on disk.
	run, err := st.Update(runID, func(r *workflow.RunRecord) error {
		// Cancellation may have won while we were waiting for the store lock.
		if r.Status.IsTerminal() {
			return nil
		}
		r.Status = workflow.StatusRunning
		if r.Suspension != nil && (r.Suspension.Approved || r.Suspension.Resumed) {
			r.Suspension = nil
		}
		return nil
	})
	if err != nil {
		return workflow.RunRecord{}, err
	}
	if run.Status.IsTerminal() {
		return run, nil
	}
	enteredRunning = true
	if g.runner != nil {
		g.runner.BroadcastEvent(run.SessionID, "workflow.run.updated", map[string]any{"run": run})
	}

	grant := &workflowMCPGrant{
		sessionID: run.SessionID,
		directory: firstNonEmptyGateway(run.Directory, g.rootDir),
		runtime:   firstNonEmptyGateway(run.Runtime, string(runner.RuntimeNative)),
		mode:      firstNonEmptyGateway(run.Mode, "build"),
		messageID: run.MessageID,
		calls:     make(map[string]workflowActiveCall),
	}

	opts := workflowRunOptions{
		Script:            run.Script,
		Args:              run.Args,
		TimeoutSeconds:    run.TimeoutSeconds,
		AppID:             run.AppID,
		StoreID:           run.StoreID,
		LeaseID:           run.LeaseID,
		Durable:           true,
		SuspendOnApproval: true,
		DurableRunID:      run.ID,
		ScheduleID:        run.ScheduleID,
		TraceID:           run.TraceID,
	}
	payload, _ := g.executeWorkflowCore(runCtx, grant, opts, nil)

	// Re-fetch latest persisted state (may already have transitioned to suspended_*,
	// pending after fast approval/handoff resolution, or cancelled).
	latest, ok := st.Get(runID)
	if !ok {
		return run, nil
	}
	if latest.Status == workflow.StatusPending {
		relaunch = true
		return latest, nil
	}
	if latest.Status == workflow.StatusSuspendedApproval ||
		latest.Status == workflow.StatusSuspendedHandoff ||
		latest.Status == workflow.StatusCancelled {
		if g.runner != nil {
			g.runner.BroadcastEvent(latest.SessionID, "workflow.run.updated", map[string]any{"run": latest})
		}
		return latest, nil
	}

	okVal, _ := payload["ok"].(bool)
	errStr, _ := payload["error"].(string)
	logs := extractStringSlice(payload["logs"])
	interruptedByRestart := !okVal && runCtx.Err() != nil && (g.isDurableWorkflowClosing() || g.UpdateDraining())
	if interruptedByRestart {
		// Preserve non-terminal status across daemon shutdown/restart so
		// PlanStartupRecovery() surfaces this run in resumableRunIds instead
		// of permanently marking it StatusFailed.
		preserved, _ := st.Update(runID, func(r *workflow.RunRecord) error {
			if r.Status.IsTerminal() || r.Status == workflow.StatusSuspendedApproval || r.Status == workflow.StatusSuspendedHandoff {
				return nil
			}
			if len(logs) > 0 {
				r.Logs = logs
			}
			r.Status = workflow.StatusRunning
			r.CompletedAt = 0
			return nil
		})
		return preserved, nil
	}
	finalRec, _ := st.Update(runID, func(r *workflow.RunRecord) error {
		if r.Status.IsTerminal() || r.Status == workflow.StatusSuspendedApproval || r.Status == workflow.StatusSuspendedHandoff {
			return nil
		}
		if r.Status == workflow.StatusPending {
			relaunch = true
			return nil
		}
		r.Logs = logs
		r.Result = payload["result"]
		r.CompletedAt = time.Now().UnixMilli()
		if okVal {
			r.Status = workflow.StatusCompleted
			r.Error = ""
		} else if ctx.Err() == context.Canceled {
			r.Status = workflow.StatusCancelled
			r.Error = "workflow request cancelled"
		} else {
			r.Status = workflow.StatusFailed
			r.Error = errStr
		}
		return nil
	})
	if relaunch {
		return finalRec, nil
	}
	if g.runner != nil {
		g.runner.BroadcastEvent(finalRec.SessionID, "workflow.run.updated", map[string]any{"run": finalRec})
	}
	return finalRec, nil
}

func (g *Gateway) registerDurableApprovalWaiter(run workflow.RunRecord, susp workflow.SuspensionInfo) (string, error) {
	if g == nil || g.runner == nil {
		return "", errors.New("runner service unavailable")
	}
	g.durableWorkflow.mu.Lock()
	if g.durableWorkflow.closed {
		g.durableWorkflow.mu.Unlock()
		return "", errors.New("gateway is shutting down")
	}
	g.durableWorkflow.wg.Add(1)
	g.durableWorkflow.mu.Unlock()
	var doneOnce sync.Once
	markDone := func() { doneOnce.Do(func() { g.durableWorkflow.wg.Done() }) }

	approvalID, cancel, err := g.runner.StartDurableWorkflowApproval(
		context.Background(),
		runner.DurableWorkflowApprovalRequest{
			ApprovalID: susp.ApprovalID,
			SessionID:  run.SessionID,
			Directory:  firstNonEmptyGateway(run.Directory, g.rootDir),
			Runtime:    run.Runtime,
			MessageID:  run.MessageID,
			RunID:      run.ID,
			AppID:      run.AppID,
			StoreID:    run.StoreID,
			ToolName:   susp.Tool,
			ServerName: susp.Server,
			Action:     susp.Kind,
			Domain:     susp.Domain,
			Reason:     susp.Reason,
			Redline:    susp.Redline,
			Arguments:  susp.Arguments,
		},
		func(dec runner.DurableWorkflowApprovalDecision) {
			defer markDone()
			g.durableWorkflow.mu.Lock()
			delete(g.durableWorkflow.approvalCancels, dec.ApprovalID)
			closed := g.durableWorkflow.closed
			g.durableWorkflow.mu.Unlock()
			if closed || dec.Reply == "interrupted" {
				// Keep suspended state intact across clean shutdown/restart!
				return
			}
			updated, found, err := g.DurableWorkflowStore().MarkApprovalResolved(dec.ApprovalID, dec.Approved, dec.Message)
			if err != nil || !found {
				return
			}
			if g.runner != nil {
				g.runner.BroadcastEvent(updated.SessionID, "workflow.run.updated", map[string]any{"run": updated})
			}
			if dec.Approved {
				g.launchDurableRunAsync(updated.ID)
			}
		},
	)
	if err != nil {
		markDone()
		return "", err
	}
	g.durableWorkflow.mu.Lock()
	g.durableWorkflow.approvalCancels[approvalID] = cancel
	g.durableWorkflow.mu.Unlock()
	return approvalID, nil
}

func (g *Gateway) onBrowserHandoffResolved(handoffID string, resumed bool, reason string) {
	if g == nil || strings.TrimSpace(handoffID) == "" {
		return
	}
	updated, found, err := g.DurableWorkflowStore().MarkHandoffResolved(handoffID, resumed, reason)
	if err != nil || !found {
		return
	}
	if g.runner != nil {
		g.runner.BroadcastEvent(updated.SessionID, "workflow.run.updated", map[string]any{"run": updated})
	}
	if resumed {
		g.launchDurableRunAsync(updated.ID)
	}
}

// RecoverDurableWorkflows restores unfinished durable workflows persisted on
// disk after a process restart: re-hydrating pending approval cards, pending
// browser handoffs, restart confirmations, and auto-resuming eligible runs.
func (g *Gateway) RecoverDurableWorkflows(ctx context.Context) {
	if g == nil {
		return
	}
	g.initDurableWorkflows()
	plan := g.DurableWorkflowStore().PlanStartupRecovery()
	if g.runner != nil && len(plan.ResumableRunIDs) > 0 {
		sessions := make(map[string]bool)
		for _, group := range [][]workflow.RunRecord{plan.AutoResume, plan.NeedsConfirm, plan.PendingApproval, plan.PendingHandoff} {
			for _, run := range group {
				if sid := strings.TrimSpace(run.SessionID); sid != "" {
					sessions[sid] = true
				}
			}
		}
		st := g.DurableWorkflowStore()
		for sid := range sessions {
			meta := st.RecoveryMetadata(sid)
			g.runner.BroadcastEvent(sid, "workflow.recovery.ready", map[string]any{
				"resumableRunIds":    meta.ResumableRunIDs,
				"autoResumedIds":     meta.AutoResumedIDs,
				"needsConfirmIds":    meta.NeedsConfirmIDs,
				"pendingApprovalIds": meta.PendingApprovalIDs,
				"pendingHandoffIds":  meta.PendingHandoffIDs,
				"recoveredAt":        meta.RecoveredAt,
			})
		}
	}

	for _, run := range plan.PendingApproval {
		if run.Suspension == nil {
			continue
		}
		_, _ = g.registerDurableApprovalWaiter(run, *run.Suspension)
	}
	for _, run := range plan.NeedsConfirm {
		if run.Suspension == nil {
			continue
		}
		_, _ = g.registerDurableApprovalWaiter(run, *run.Suspension)
	}
	for _, run := range plan.PendingHandoff {
		if run.Suspension == nil || g.browser == nil {
			continue
		}
		g.browser.TriggerHandoff(browser.HandoffRequest{
			HandoffID:     run.Suspension.HandoffID,
			RestoreOnly:   true,
			SessionID:     run.SessionID,
			Directory:     run.Directory,
			AppID:         run.AppID,
			StoreID:       run.StoreID,
			WorkflowRunID: run.ID,
			Reason:        firstNonEmptyGateway(run.Suspension.Reason, browser.HandoffReasonNeedsLogin),
			URL:           run.Suspension.Domain,
		})
	}
	for _, run := range plan.AutoResume {
		if g.runner != nil && run.AppID != "" && run.StoreID != "" {
			if halted, _ := g.runner.IsAutonomyKillSwitchEngaged(run.AppID, run.StoreID); halted {
				continue
			}
		}
		g.launchDurableRunAsync(run.ID)
	}
}

func extractStringSlice(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return append([]string(nil), v...)
	case []any:
		out := make([]string, 0, len(v))
		for _, it := range v {
			out = append(out, fmt.Sprint(it))
		}
		return out
	default:
		return nil
	}
}
