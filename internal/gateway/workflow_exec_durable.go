package gateway

import (
	"context"
	"encoding/json"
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
	Durable           bool
	SuspendOnApproval bool
	DurableRunID      string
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

func (g *Gateway) resolveWorkflowScope(grant *workflowMCPGrant, opts workflowRunOptions) (appID, storeID, leaseID string) {
	appID = strings.TrimSpace(opts.AppID)
	storeID = strings.TrimSpace(opts.StoreID)
	leaseID = strings.TrimSpace(opts.LeaseID)
	if (appID == "" || storeID == "") && g != nil && g.runner != nil && grant != nil && grant.sessionID != "" {
		if bound, ok := g.runner.SessionAutonomyScope(grant.sessionID); ok {
			if appID == "" {
				appID = bound.AppID
			}
			if storeID == "" {
				storeID = bound.StoreID
			}
			if leaseID == "" {
				leaseID = bound.LeaseID
			}
		}
	}
	if (appID == "" || storeID == "") && g != nil && grant != nil && grant.sessionID != "" {
		if wApp, wStore := g.resolveSessionWorkScope(grant.sessionID, grant.directory); wApp != "" {
			if appID == "" {
				appID = wApp
			}
			if storeID == "" {
				storeID = wStore
			}
		}
	}
	return appID, storeID, leaseID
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
	susp := workflow.SuspensionInfo{
		Kind:        "approval",
		Reason:      decision.Reason,
		StepKey:     stepKey,
		Tool:        entry.Meta.Name,
		Server:      entry.Meta.Server,
		Arguments:   callArgs,
		Domain:      decision.Domain,
		Redline:     decision.RedlineReason,
		SuspendedAt: time.Now().UnixMilli(),
	}
	approvalID, err := g.registerDurableApprovalWaiter(run, susp)
	if err != nil {
		return durableCallOutcome{
			handled: true,
			status:  http.StatusForbidden,
			payload: map[string]any{"ok": false, "denied": true, "error": err.Error()},
		}
	}
	susp.ApprovalID = approvalID
	if _, err := st.Suspend(run.ID, susp); err != nil {
		return durableCallOutcome{
			handled: true,
			status:  http.StatusInternalServerError,
			payload: map[string]any{"ok": false, "error": err.Error()},
		}
	}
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

	// Durable mode: persist suspended_handoff cleanly, release store lock, and resume when user returns control.
	if opts.DurableRunID != "" {
		susp := workflow.SuspensionInfo{
			Kind:        "handoff",
			Reason:      sig.Reason,
			StepKey:     stepKey,
			Tool:        entry.Meta.Name,
			Server:      entry.Meta.Server,
			Arguments:   callArgs,
			Domain:      sig.URL,
			HandoffID:   handoffRec.ID,
			SuspendedAt: time.Now().UnixMilli(),
		}
		_, _ = g.DurableWorkflowStore().Suspend(opts.DurableRunID, susp)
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
