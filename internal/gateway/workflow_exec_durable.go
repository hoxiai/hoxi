package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/browser"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/workflow"
)

type workflowRunOptions struct {
	Script            string
	Args              map[string]any
	TimeoutSeconds    int
	AppID             string
	StoreID           string
	LeaseID           string
	UntrustedScope    bool
	Durable           bool
	SuspendOnApproval bool
	DurableRunID      string
	ScheduleID        string
	TraceID           string
}

type durableCallOutcome struct {
	handled bool
	status  int
	payload map[string]any
}

func (g *Gateway) resolveSessionWorkScope(sessionID, directory string) (string, string) {
	if g == nil || strings.TrimSpace(sessionID) == "" {
		return "", ""
	}
	servers := g.extensionSessionMCPServers(sessionID, directory)
	if len(servers) == 0 {
		return "", ""
	}
	var foundApp, foundStore string
	matches := 0
	for name, raw := range servers {
		if !strings.HasPrefix(name, "work-local-") {
			continue
		}
		cfg, ok := raw.(map[string]any)
		if !ok || len(cfg) == 0 {
			continue
		}
		if enabled, ok := cfg["enabled"].(bool); ok && !enabled {
			continue
		}
		if disabled, ok := cfg["disabled"].(bool); ok && disabled {
			continue
		}
		appID := strings.TrimSpace(strings.TrimPrefix(name, "work-local-"))
		if appID == "" {
			continue
		}
		storeID := "default"
		if rawURL, _ := cfg["url"].(string); strings.TrimSpace(rawURL) != "" {
			if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil {
				if sid := strings.TrimSpace(u.Query().Get("storeId")); sid != "" && sid != "unbound" {
					storeID = sid
				}
			}
		} else if envMap, ok := cfg["environment"].(map[string]string); ok {
			if sid := strings.TrimSpace(envMap["HOXI_WORK_STORE_ID"]); sid != "" && sid != "unbound" {
				storeID = sid
			}
		}
		matches++
		if matches > 1 {
			return "", ""
		}
		foundApp = appID
		foundStore = storeID
	}
	return foundApp, foundStore
}

func randomWorkflowHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func workflowCanonicalArgsDigest(args map[string]any) string {
	if len(args) == 0 {
		sum := sha256.Sum256([]byte("{}"))
		return hex.EncodeToString(sum[:])
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (g *Gateway) resolveAuthoritativeSessionScope(grant *workflowMCPGrant) (appID, storeID, leaseID string, bound bool) {
	if g == nil || grant == nil || strings.TrimSpace(grant.sessionID) == "" {
		return "", "", "", false
	}
	if g.runner != nil {
		if scope, ok := g.runner.SessionAutonomyScope(grant.sessionID); ok {
			appID = strings.TrimSpace(scope.AppID)
			storeID = strings.TrimSpace(scope.StoreID)
			leaseID = strings.TrimSpace(scope.LeaseID)
		}
	}
	if appID == "" || storeID == "" {
		if wApp, wStore := g.resolveSessionWorkScope(grant.sessionID, grant.directory); wApp != "" {
			if appID == "" {
				appID = wApp
			}
			if storeID == "" {
				storeID = wStore
			}
		}
	}
	return appID, storeID, leaseID, appID != "" && storeID != ""
}

// resolveUntrustedWorkflowScope validates LLM-supplied appId/storeId/leaseId
// against the session's authoritative autonomy/work scope. When the session
// has a bound scope, any conflicting LLM-supplied scope is rejected. When the
// session has no bound scope, LLM-supplied values are ignored so an unbound
// session can never claim another store's lease or store lock.
func (g *Gateway) resolveUntrustedWorkflowScope(
	grant *workflowMCPGrant,
	reqAppID, reqStoreID, reqLeaseID string,
) (appID, storeID, leaseID string, err error) {
	reqAppID = strings.TrimSpace(reqAppID)
	reqStoreID = strings.TrimSpace(reqStoreID)
	reqLeaseID = strings.TrimSpace(reqLeaseID)
	boundApp, boundStore, boundLease, bound := g.resolveAuthoritativeSessionScope(grant)
	if !bound {
		return "", "", "", nil
	}
	if reqAppID != "" && !strings.EqualFold(reqAppID, boundApp) {
		return "", "", "", fmt.Errorf("appId %q conflicts with session autonomy scope %q", reqAppID, boundApp)
	}
	if reqStoreID != "" && !strings.EqualFold(reqStoreID, boundStore) {
		return "", "", "", fmt.Errorf("storeId %q conflicts with session autonomy scope %q", reqStoreID, boundStore)
	}
	if boundLease != "" && reqLeaseID != "" && reqLeaseID != boundLease {
		return "", "", "", fmt.Errorf("leaseId %q conflicts with session pinned lease %q", reqLeaseID, boundLease)
	}
	return boundApp, boundStore, firstNonEmptyGateway(boundLease, reqLeaseID), nil
}

func (g *Gateway) validateWorkflowMCPResume(grant *workflowMCPGrant, runID string) error {
	if g == nil || grant == nil {
		return errors.New("workflow session unavailable")
	}
	run, ok := g.DurableWorkflowStore().Get(runID)
	if !ok {
		return workflow.ErrRunNotFound
	}
	effMode := strings.TrimSpace(grant.mode)
	if effMode == "" && g.runner != nil && g.runner.Store() != nil {
		if rec, found := g.runner.Store().Meta(grant.sessionID); found {
			effMode = strings.TrimSpace(rec.Mode)
		}
	}
	if lowerMode := strings.ToLower(effMode); lowerMode == "plan" || lowerMode == "ask" {
		return fmt.Errorf("resuming durable workflows is denied in %s mode", effMode)
	}
	if strings.TrimSpace(grant.sessionID) == "" || strings.TrimSpace(run.SessionID) != strings.TrimSpace(grant.sessionID) {
		return errors.New("workflow run belongs to a different session")
	}
	if strings.TrimSpace(run.Directory) != "" && strings.TrimSpace(grant.directory) != "" && !sameDirectory(run.Directory, grant.directory) {
		return errors.New("workflow run directory does not match current session")
	}
	return nil
}

// A scheduled run may outlive a store lock wait, an approval or a restart.
// Neither discovery nor dispatch may silently follow a new session binding.
func (g *Gateway) checkScheduledWorkflowTarget(grant *workflowMCPGrant, opts workflowRunOptions) error {
	if opts.ScheduleID == "" || (opts.AppID == "" && opts.StoreID == "") {
		return nil
	}
	h := gatewaySchedulerHost{g: g}
	return h.checkScheduleTarget(opts.AppID, opts.StoreID, grant.directory, grant.sessionID, false)
}

func (g *Gateway) resolveWorkflowScope(grant *workflowMCPGrant, opts workflowRunOptions) (appID, storeID, leaseID string) {
	if opts.ScheduleID != "" && opts.AppID != "" {
		// Use the same identity as the acquired lock, including for audits.
		leaseID = opts.LeaseID
		if g.runner != nil {
			if scope, ok := g.runner.SessionAutonomyScope(grant.sessionID); ok && scope.AppID == opts.AppID && scope.StoreID == opts.StoreID {
				leaseID = firstNonEmptyGateway(scope.LeaseID, leaseID)
			}
		}
		return opts.AppID, opts.StoreID, leaseID
	}
	if boundApp, boundStore, boundLease, bound := g.resolveAuthoritativeSessionScope(grant); bound {
		return boundApp, boundStore, firstNonEmptyGateway(boundLease, strings.TrimSpace(opts.LeaseID))
	}
	if opts.UntrustedScope {
		return "", "", ""
	}
	return strings.TrimSpace(opts.AppID), strings.TrimSpace(opts.StoreID), strings.TrimSpace(opts.LeaseID)
}

func (g *Gateway) durableReplayStep(runID, stepKey string) (any, bool) {
	if g == nil || strings.TrimSpace(runID) == "" || strings.TrimSpace(stepKey) == "" {
		return nil, false
	}
	run, ok := g.DurableWorkflowStore().Get(runID)
	if !ok || run.StepCache == nil {
		return nil, false
	}
	step, exists := run.StepCache[stepKey]
	if !exists || step.Status != "completed" {
		return nil, false
	}
	return step.Result, true
}

func (g *Gateway) durableStepAlreadyApproved(runID, stepKey string) bool {
	if g == nil || strings.TrimSpace(runID) == "" || strings.TrimSpace(stepKey) == "" {
		return false
	}
	run, ok := g.DurableWorkflowStore().Get(runID)
	if !ok || run.ApprovedSteps == nil {
		return false
	}
	return run.ApprovedSteps[stepKey]
}

func (g *Gateway) suspendDurableForApproval(
	grant *workflowMCPGrant,
	opts workflowRunOptions,
	stepKey string,
	entry workflowToolEntry,
	callArgs map[string]any,
	decision runner.WorkflowToolDecision,
) durableCallOutcome {
	st := g.DurableWorkflowStore()
	run, ok := st.Get(opts.DurableRunID)
	if !ok {
		return durableCallOutcome{
			handled: true,
			status:  http.StatusForbidden,
			payload: map[string]any{"ok": false, "denied": true, "error": decision.Reason},
		}
	}
	approvalID := runner.NewDurableWorkflowApprovalID()
	susp := workflow.SuspensionInfo{
		Kind:        "approval",
		Reason:      decision.Reason,
		StepKey:     stepKey,
		Tool:        entry.Meta.Name,
		Server:      entry.Meta.Server,
		Arguments:   callArgs,
		Domain:      decision.Domain,
		Redline:     decision.RedlineReason,
		ApprovalID:  approvalID,
		SuspendedAt: time.Now().UnixMilli(),
	}
	// Persist suspended_approval BEFORE publishing the approval card so an
	// immediate user reply can never race ahead of the persisted SuspensionInfo.
	if _, err := st.Suspend(run.ID, susp); err != nil {
		return durableCallOutcome{
			handled: true,
			status:  http.StatusInternalServerError,
			payload: map[string]any{"ok": false, "error": err.Error()},
		}
	}
	registeredID, err := g.registerDurableApprovalWaiter(run, susp)
	if err != nil {
		_, _ = st.Update(run.ID, func(r *workflow.RunRecord) error {
			if r.Status == workflow.StatusSuspendedApproval && r.Suspension != nil && r.Suspension.ApprovalID == approvalID {
				r.Status = workflow.StatusFailed
				r.Error = err.Error()
				r.Suspension = nil
				r.CompletedAt = time.Now().UnixMilli()
			}
			return nil
		})
		return durableCallOutcome{
			handled: true,
			status:  http.StatusForbidden,
			payload: map[string]any{"ok": false, "denied": true, "error": err.Error()},
		}
	}
	approvalID = registeredID
	appID, storeID, _ := g.resolveWorkflowScope(grant, opts)
	if g.runner != nil && appID != "" && storeID != "" {
		g.runner.RecordAutonomyAudit(runner.AutonomyAuditEntry{
			TraceID:     opts.TraceID,
			RunID:       run.ID,
			SessionID:   grant.sessionID,
			AppID:       appID,
			StoreID:     storeID,
			Domain:      decision.Domain,
			Tool:        entry.Meta.Name,
			Action:      decision.Action,
			ArgsSummary: runner.SummarizeAutonomyArgs(callArgs),
			LeaseID:     decision.LeaseID,
			Decision:    "approval_required",
			Reason:      decision.Reason,
		})
	}
	return durableCallOutcome{
		handled: true,
		status:  http.StatusAccepted,
		payload: map[string]any{
			"ok":         true,
			"suspended":  true,
			"kind":       "approval",
			"status":     string(workflow.StatusSuspendedApproval),
			"runId":      run.ID,
			"approvalId": approvalID,
			"stepKey":    stepKey,
			"tool":       entry.Meta.Name,
			"reason":     decision.Reason,
		},
	}
}

func (g *Gateway) handleWorkflowBrowserHandoff(
	ctx context.Context,
	grant *workflowMCPGrant,
	opts workflowRunOptions,
	stepKey string,
	entry workflowToolEntry,
	callArgs map[string]any,
	sig browser.HandoffSignal,
	execBudget *workflowExecBudget,
	progress *workflowProgressReporter,
) (suspendOutcome *durableCallOutcome, retryAfterResume bool, err error) {
	if g == nil || g.browser == nil {
		return nil, false, nil
	}
	appID, storeID, _ := g.resolveWorkflowScope(grant, opts)
	// Durable mode: persist suspended_handoff BEFORE publishing the browser handoff
	// so an immediate resume/cancel can never race ahead of persisted SuspensionInfo.
	if opts.DurableRunID != "" {
		handoffID := "bhf_" + randomWorkflowHex(8)
		susp := workflow.SuspensionInfo{
			Kind:        "handoff",
			Reason:      sig.Reason,
			StepKey:     stepKey,
			Tool:        entry.Meta.Name,
			Server:      entry.Meta.Server,
			Arguments:   callArgs,
			Domain:      sig.URL,
			HandoffID:   handoffID,
			SuspendedAt: time.Now().UnixMilli(),
		}
		if _, sErr := g.DurableWorkflowStore().Suspend(opts.DurableRunID, susp); sErr != nil {
			out := durableCallOutcome{
				handled: true,
				status:  http.StatusInternalServerError,
				payload: map[string]any{"ok": false, "error": sErr.Error()},
			}
			return &out, false, nil
		}
		handoffRec, _ := g.browser.TriggerHandoff(browser.HandoffRequest{
			HandoffID:     handoffID,
			SessionID:     grant.sessionID,
			Directory:     grant.directory,
			AppID:         appID,
			StoreID:       storeID,
			WorkflowRunID: opts.DurableRunID,
			Reason:        sig.Reason,
			URL:           sig.URL,
			Title:         sig.Title,
			Detail:        sig.Detail,
		})
		out := durableCallOutcome{
			handled: true,
			status:  http.StatusAccepted,
			payload: map[string]any{
				"ok":        true,
				"suspended": true,
				"kind":      "handoff",
				"status":    string(workflow.StatusSuspendedHandoff),
				"runId":     opts.DurableRunID,
				"handoffId": handoffRec.ID,
				"reason":    sig.Reason,
				"url":       sig.URL,
				"title":     sig.Title,
				"detail":    sig.Detail,
			},
		}
		return &out, false, nil
	}

	handoffRec, doneCh := g.browser.TriggerHandoff(browser.HandoffRequest{
		SessionID:     grant.sessionID,
		Directory:     grant.directory,
		AppID:         appID,
		StoreID:       storeID,
		WorkflowRunID: opts.DurableRunID,
		Reason:        sig.Reason,
		URL:           sig.URL,
		Title:         sig.Title,
		Detail:        sig.Detail,
	})
	_ = handoffRec

	// Synchronous non-durable mode: pause execution budget while user logs in / verifies,
	// then retry this step in-place once control is returned.
	if progress != nil {
		progress.SetStage("waiting for human browser handoff (" + sig.Reason + ")")
		progress.Emit("hoxi_run_workflow: browser paused for human takeover (" + sig.Reason + ")")
	}
	if execBudget != nil {
		execBudget.Pause()
		defer execBudget.Resume()
	}
	select {
	case resolved := <-doneCh:
		if progress != nil {
			progress.SetStage("running workflow script")
		}
		if resolved.Status == browser.HandoffStatusResumed {
			return nil, true, nil
		}
		return nil, false, fmt.Errorf("browser handoff (%s) cancelled: %s", sig.Reason, resolved.Detail)
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
}

func (g *Gateway) recordWorkflowAutonomyAudit(
	grant *workflowMCPGrant,
	opts workflowRunOptions,
	decision runner.WorkflowToolDecision,
	toolName string,
	callArgs map[string]any,
	beforeSnap map[string]any,
	res any,
	auditDecision string,
	reason string,
) {
	if g == nil || g.runner == nil {
		return
	}
	appID, storeID, _ := g.resolveWorkflowScope(grant, opts)
	if appID == "" || storeID == "" {
		return
	}
	afterSnap := map[string]any{}
	if m, ok := res.(map[string]any); ok {
		afterSnap = m
	} else if res != nil {
		if raw, err := json.Marshal(res); err == nil {
			afterSnap["result"] = string(raw)
		}
	}
	g.runner.RecordAutonomyAudit(runner.AutonomyAuditEntry{
		TraceID:        opts.TraceID,
		RunID:          opts.DurableRunID,
		SessionID:      grant.sessionID,
		AppID:          appID,
		StoreID:        storeID,
		Domain:         decision.Domain,
		Tool:           toolName,
		Action:         firstNonEmptyGateway(decision.Action, strings.ToLower(toolName)),
		ArgsSummary:    runner.SummarizeAutonomyArgs(callArgs),
		BeforeSnapshot: beforeSnap,
		AfterSnapshot:  afterSnap,
		LeaseID:        decision.LeaseID,
		Decision:       auditDecision,
		Reason:         reason,
	})
}

// Only the external RPC waiter has a wall deadline. A durable worker remains
// owned by the gateway after that deadline, including while waiting for a lock.
// Before detaching, an explicit request cancellation still stops the worker.
func (g *Gateway) waitDurableWorkflowMCP(ctx context.Context, grant *workflowMCPGrant, id string) map[string]any {
	finish := func(run workflow.RunRecord, err error) map[string]any {
		if err != nil {
			return workflowMCPTextResult(map[string]any{"ok": false, "runId": id, "error": err.Error()}, true)
		}
		payload, failed := durableRunToMCPPayload(run)
		return workflowMCPTextResult(payload, failed)
	}
	limit := workflowExternalCLIWallBudget
	if limit <= 0 || strings.EqualFold(strings.TrimSpace(grant.runtime), string(runner.RuntimeNative)) {
		return finish(g.executeDurableRunSync(ctx, id))
	}
	g.durableWorkflow.mu.Lock()
	if g.durableWorkflow.closed {
		g.durableWorkflow.mu.Unlock()
		return finish(workflow.RunRecord{}, errors.New("gateway is shutting down"))
	}
	g.durableWorkflow.wg.Add(1)
	g.durableWorkflow.mu.Unlock()
	workerCtx, cancel := context.WithCancel(context.Background())
	if ctx.Err() != nil {
		cancel()
	}
	done := make(chan map[string]any, 1)
	go func() {
		defer g.durableWorkflow.wg.Done()
		defer cancel()
		done <- finish(g.executeDurableRunSync(workerCtx, id))
	}()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case result := <-done:
		return result
	case <-ctx.Done():
	case <-timer.C:
		if ctx.Err() == nil {
			run, ok := g.DurableWorkflowStore().Get(id)
			if !ok {
				cancel()
				return finish(workflow.RunRecord{}, workflow.ErrRunNotFound)
			}
			if run.Status != workflow.StatusRunning && run.Status != workflow.StatusPending {
				return finish(run, nil)
			}
			return workflowMCPTextResult(map[string]any{
				"ok": true, "background": true, "runId": id, "traceId": run.TraceID,
				"status": string(run.Status), "checkpoint": run.Checkpoint,
			}, false)
		}
	}
	cancel()
	return <-done
}

func durableRunToMCPPayload(run workflow.RunRecord) (map[string]any, bool) {
	out := map[string]any{
		"ok":         run.Status == workflow.StatusCompleted || run.Status == workflow.StatusSuspendedApproval || run.Status == workflow.StatusSuspendedHandoff,
		"runId":      run.ID,
		"traceId":    run.TraceID,
		"status":     string(run.Status),
		"checkpoint": run.Checkpoint,
		"logs":       run.Logs,
	}
	if run.Result != nil {
		out["result"] = run.Result
	}
	if run.Error != "" {
		out["error"] = run.Error
	}
	if run.Suspension != nil {
		out["suspended"] = run.Status == workflow.StatusSuspendedApproval || run.Status == workflow.StatusSuspendedHandoff
		out["suspension"] = run.Suspension
		if run.Suspension.ApprovalID != "" {
			out["approvalId"] = run.Suspension.ApprovalID
		}
		if run.Suspension.HandoffID != "" {
			out["handoffId"] = run.Suspension.HandoffID
		}
	}
	failed := run.Status == workflow.StatusFailed || run.Status == workflow.StatusCancelled
	return out, failed
}
