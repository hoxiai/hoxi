package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/runner/shellpolicy"
	"github.com/hoxiai/hoxi/internal/sandbox"
	"github.com/hoxiai/hoxi/internal/subproc"
	"github.com/hoxiai/hoxi/internal/workflow"
)

const (
	workflowMaxScriptBytes    = 64 << 10
	workflowMaxCallsPerRun    = 200
	workflowMaxOutputBytes    = 64 << 10
	workflowDefaultTimeoutSec = 120
	workflowMaxTimeoutSec     = 300
)

var (
	workflowExternalCLIApprovalWaitCap = runner.ExternalCLIWorkflowApprovalMaxWait
	workflowExternalCLIWallBudget      = 270 * time.Second
	workflowProgressHeartbeatInterval  = 10 * time.Second
)

type workflowCallAudit struct {
	Tool       string `json:"tool"`
	Server     string `json:"server,omitempty"`
	AppID      string `json:"appId,omitempty"`
	ScriptKind string `json:"scriptKind,omitempty"`
	Domain     string `json:"domain,omitempty"`
	Allowed    bool   `json:"allowed"`
	Denied     bool   `json:"denied,omitempty"`
	Redline    string `json:"redlineReason,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMs int64  `json:"durationMs"`
}

func (g *Gateway) executeWorkflowMCPTool(
	r *http.Request,
	grant *workflowMCPGrant,
	key [sha256.Size]byte,
	rawArgs json.RawMessage,
	progress *workflowProgressReporter,
) (any, *hostMCPError) {
	if _, active := g.lookupWorkflowMCPGrant(key); !active {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "workflow MCP session is no longer active"}, true), nil
	}
	var params struct {
		Script            string                `json:"script"`
		Args              map[string]any        `json:"args"`
		TimeoutSeconds    int                   `json:"timeoutSeconds"`
		RunID             string                `json:"runId"`
		AppID             string                `json:"appId"`
		StoreID           string                `json:"storeId"`
		LeaseID           string                `json:"leaseId"`
		Durable           bool                  `json:"durable"`
		SuspendOnApproval bool                  `json:"suspendOnApproval"`
		ResumePolicy      workflow.ResumePolicy `json:"resumePolicy"`
		Checkpoint        map[string]any        `json:"checkpoint"`
	}
	if err := json.Unmarshal(rawArgs, &params); err != nil {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "invalid workflow arguments"}, true), nil
	}
	if runID := strings.TrimSpace(params.RunID); runID != "" {
		if err := g.validateWorkflowMCPResume(grant, runID); err != nil {
			return workflowMCPTextResult(map[string]any{"ok": false, "denied": true, "error": err.Error()}, true), nil
		}
		return g.waitDurableWorkflowMCP(r.Context(), grant, runID), nil
	}
	if strings.TrimSpace(params.Script) == "" {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "script is required"}, true), nil
	}
	if len(params.Script) > workflowMaxScriptBytes {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "workflow script exceeds 64 KiB limit"}, true), nil
	}
	appID, storeID, leaseID, scopeErr := g.resolveUntrustedWorkflowScope(grant, params.AppID, params.StoreID, params.LeaseID)
	if scopeErr != nil {
		return workflowMCPTextResult(map[string]any{"ok": false, "denied": true, "error": scopeErr.Error()}, true), nil
	}
	if params.Durable || params.SuspendOnApproval {
		run, err := g.createDurableWorkflow(workflow.CreateRunInput{
			SessionID:      grant.sessionID,
			Directory:      grant.directory,
			Runtime:        grant.runtime,
			Mode:           grant.mode,
			MessageID:      grant.messageID,
			AppID:          appID,
			StoreID:        storeID,
			LeaseID:        leaseID,
			Script:         params.Script,
			Args:           params.Args,
			TimeoutSeconds: params.TimeoutSeconds,
			ResumePolicy:   params.ResumePolicy,
			Checkpoint:     params.Checkpoint,
		})
		if err != nil {
			return workflowMCPTextResult(map[string]any{"ok": false, "error": err.Error()}, true), nil
		}
		return g.waitDurableWorkflowMCP(r.Context(), grant, run.ID), nil
	}

	payload, failed := g.executeWorkflowCore(r.Context(), grant, workflowRunOptions{
		Script:         params.Script,
		Args:           params.Args,
		TimeoutSeconds: params.TimeoutSeconds,
		AppID:          appID,
		StoreID:        storeID,
		LeaseID:        leaseID,
		UntrustedScope: true,
	}, progress)
	return workflowMCPTextResult(payload, failed), nil
}

func (g *Gateway) executeWorkflowCore(
	ctx context.Context,
	grant *workflowMCPGrant,
	opts workflowRunOptions,
	progress *workflowProgressReporter,
) (map[string]any, bool) {
	if strings.TrimSpace(opts.Script) == "" {
		return map[string]any{"ok": false, "error": "script is required"}, true
	}
	if len(opts.Script) > workflowMaxScriptBytes {
		return map[string]any{"ok": false, "error": "workflow script exceeds 64 KiB limit"}, true
	}

	effMode := strings.TrimSpace(grant.mode)
	if effMode == "" && g.runner != nil && g.runner.Store() != nil {
		if rec, ok := g.runner.Store().Meta(grant.sessionID); ok {
			effMode = strings.TrimSpace(rec.Mode)
		}
	}
	lowerMode := strings.ToLower(effMode)
	readOnlyMode := lowerMode == "plan" || lowerMode == "ask"
	policyMode := runner.ApprovalModeAuto
	if g.runner != nil {
		policyMode = g.runner.ApprovalPolicy().Mode
	}
	if readOnlyMode {
		if !shellpolicy.IsReadOnlyWorkflowScript(opts.Script) {
			return map[string]any{
				"ok":     false,
				"denied": true,
				"error":  "workflow script is not read-only and is denied in " + effMode + " mode",
			}, true
		}
		if !sandbox.CanApply() {
			return map[string]any{
				"ok":     false,
				"denied": true,
				"error":  "read-only workflow execution requires OS sandboxing",
			}, true
		}
	} else if policyMode == runner.ApprovalModeUnattended {
		if shellpolicy.IsRiskyWorkflowScript(opts.Script) {
			return map[string]any{
				"ok":     false,
				"denied": true,
				"error":  "workflow script exceeds deterministic call_tool policy and is denied in unattended mode",
			}, true
		}
		if !sandbox.CanApply() {
			return map[string]any{
				"ok":     false,
				"denied": true,
				"error":  "unattended workflow execution requires OS sandboxing",
			}, true
		}
	}

	timeoutSec := opts.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = workflowDefaultTimeoutSec
	}
	if timeoutSec > workflowMaxTimeoutSec {
		timeoutSec = workflowMaxTimeoutSec
	}
	pythonBin, err := exec.LookPath("python3")
	if err != nil {
		return map[string]any{"ok": false, "error": "python3 is required for hoxi_run_workflow but was not found on PATH"}, true
	}

	// Durable calls have a separate RPC waiter. Their stored runtime is not
	// evidence that a client is still waiting (e.g. startup recovery).
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	runStartedAt := time.Now()
	isExternalCLI := !opts.Durable && !strings.EqualFold(strings.TrimSpace(grant.runtime), string(runner.RuntimeNative))
	var wallBudget *workflowWallBudget
	if isExternalCLI && workflowExternalCLIWallBudget > 0 {
		wallBudget = newWorkflowWallBudget(workflowExternalCLIWallBudget, cancelRun)
		wallBudget.Start()
		defer wallBudget.Stop()
	}
	if err := g.checkScheduledWorkflowTarget(grant, opts); err != nil {
		return map[string]any{"ok": false, "denied": true, "error": err.Error()}, true
	}
	catalog := g.discoverWorkflowCatalog(runCtx, grant)
	byName := make(map[string]workflowToolEntry, len(catalog))
	for _, entry := range catalog {
		byName[entry.Meta.Name] = entry
	}

	runTokenBuf := make([]byte, 32)
	if _, err := rand.Read(runTokenBuf); err != nil {
		return map[string]any{"ok": false, "error": "failed to allocate workflow run token"}, true
	}
	runToken := hex.EncodeToString(runTokenBuf)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return map[string]any{"ok": false, "error": "failed to start workflow callback listener"}, true
	}
	defer ln.Close()

	execBudget := newWorkflowExecBudget(time.Duration(timeoutSec)*time.Second, cancelRun)
	defer execBudget.Stop()
	appID, storeID, leaseID := g.resolveWorkflowScope(grant, opts)
	traceID := firstNonEmptyGateway(opts.TraceID, "trc_"+runToken[:12])
	opts.TraceID = traceID
	ephemeralRunID := firstNonEmptyGateway(opts.DurableRunID, "wf_"+runToken[:12])

	var (
		auditMu               sync.Mutex
		audits                []workflowCallAudit
		callCount             int
		sessionCache          sync.Map
		approvedInRun         = make(map[string]bool)
		approvalLocks         = make(map[string]*sync.Mutex)
		catalogMu             sync.Mutex
		approvalTimedOut      bool
		approvalTimeoutReason string
	)
	if progress != nil {
		progress.SetCallCounter(func() int {
			auditMu.Lock()
			defer auditMu.Unlock()
			return len(audits)
		})
		progress.SetStage("running workflow script")
		progress.Emit("hoxi_run_workflow: starting execution")
		progress.StartHeartbeat(workflowProgressHeartbeatInterval)
		defer progress.Stop()
	}
	getApprovalLock := func(rk string) *sync.Mutex {
		auditMu.Lock()
		mu := approvalLocks[rk]
		if mu == nil {
			mu = &sync.Mutex{}
			approvalLocks[rk] = mu
		}
		auditMu.Unlock()
		return mu
	}

	cbMux := http.NewServeMux()
	cbMux.HandleFunc("/checkpoint", func(w http.ResponseWriter, cpReq *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if cpReq.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if subtle.ConstantTimeCompare([]byte(cpReq.Header.Get("Authorization")), []byte("Bearer "+runToken)) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body struct {
			Key   string `json:"key"`
			Value any    `json:"value"`
		}
		if err := json.NewDecoder(io.LimitReader(cpReq.Body, 1<<20)).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if opts.DurableRunID != "" {
			if _, err := g.DurableWorkflowStore().SetCheckpoint(opts.DurableRunID, body.Key, body.Value); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})
	cbMux.HandleFunc("/call", func(w http.ResponseWriter, cbReq *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if cbReq.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if subtle.ConstantTimeCompare([]byte(cbReq.Header.Get("Authorization")), []byte("Bearer "+runToken)) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "denied": true, "error": "unauthorized workflow callback"})
			return
		}
		var callReq struct {
			Tool      string         `json:"tool"`
			Arguments map[string]any `json:"arguments"`
			StepSeq   int            `json:"stepSeq"`
		}
		if err := json.NewDecoder(io.LimitReader(cbReq.Body, 4<<20)).Decode(&callReq); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid call_tool request"})
			return
		}
		toolName := strings.TrimSpace(callReq.Tool)
		start := time.Now()

		auditMu.Lock()
		callCount++
		seq := callReq.StepSeq
		if seq <= 0 {
			seq = callCount
		}
		overLimit := callCount > workflowMaxCallsPerRun
		auditMu.Unlock()
		if overLimit {
			msg := fmt.Sprintf("workflow exceeded max %d call_tool invocations", workflowMaxCallsPerRun)
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "denied": true, "error": msg})
			return
		}
		stepKey := durableStepKey(seq, toolName, callReq.Arguments)
		if opts.DurableRunID != "" {
			if cachedRes, hit := g.durableReplayStep(opts.DurableRunID, stepKey); hit {
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": cachedRes, "replayed": true})
				return
			}
		}

		catalogMu.Lock()
		entry, exists := byName[toolName]
		catalogMu.Unlock()
		if !exists {
			// Re-probe any previously failed/unready endpoints before denying.
			refreshed := g.discoverWorkflowCatalog(cbReq.Context(), grant)
			catalogMu.Lock()
			for _, item := range refreshed {
				byName[item.Meta.Name] = item
			}
			entry, exists = byName[toolName]
			catalogMu.Unlock()
		}
		if !exists {
			msg := fmt.Sprintf("tool %q is not mounted in this session's workflow catalog", toolName)
			auditMu.Lock()
			audits = append(audits, workflowCallAudit{Tool: toolName, Allowed: false, Denied: true, Error: msg, DurationMs: time.Since(start).Milliseconds()})
			auditMu.Unlock()
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "denied": true, "error": msg})
			return
		}

		scopeCtx := runner.WorkflowScopeContext{
			AppID:            appID,
			StoreID:          storeID,
			RunID:            ephemeralRunID,
			TraceID:          traceID,
			LeaseID:          leaseID,
			Directory:        grant.directory,
			ConsumeLease:     true,
			SuspendOnRedline: opts.SuspendOnApproval || opts.Durable,
		}
		decision := g.runner.EvaluateWorkflowToolCallWithContext(grant.sessionID, grant.mode, entry.Meta, callReq.Arguments, scopeCtx)
		stepApprovedViaResume := false
		if !decision.Allowed {
			if decision.RequiresApproval && opts.DurableRunID != "" && g.durableStepAlreadyApproved(opts.DurableRunID, stepKey) {
				stepApprovedViaResume = true
			} else if !decision.RequiresApproval {
				auditMu.Lock()
				audits = append(audits, workflowCallAudit{
					Tool:       toolName,
					Server:     entry.Meta.Server,
					AppID:      decision.AppID,
					ScriptKind: decision.ScriptKind,
					Domain:     decision.Domain,
					Allowed:    false,
					Denied:     true,
					Redline:    decision.RedlineReason,
					Error:      decision.Reason,
					DurationMs: time.Since(start).Milliseconds(),
				})
				auditMu.Unlock()
				if strings.EqualFold(toolName, runner.BuiltInBrowserMCPToolName) && (decision.Action == "browser.evaluate" || decision.ScriptKind != "") {
					g.recordWorkflowReadOnlyScriptAudit(grant, opts, decision, toolName, callReq.Arguments, nil, "denied", decision.Reason)
				} else {
					g.recordWorkflowAutonomyAudit(grant, opts, decision, toolName, callReq.Arguments, nil, nil, "denied", decision.Reason)
				}
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "denied": true, "error": decision.Reason})
				return
			} else if opts.DurableRunID != "" && opts.SuspendOnApproval {
				out := g.suspendDurableForApproval(grant, opts, stepKey, entry, callReq.Arguments, decision)
				w.WriteHeader(out.status)
				_ = json.NewEncoder(w).Encode(out.payload)
				return
			} else {
				runKey := strings.ToLower(strings.TrimSpace(entry.Meta.Server)) + "\x00" + strings.ToLower(toolName)
				argsDigest := workflowCanonicalArgsDigest(callReq.Arguments)
				onceKey := runKey + "\x00" + argsDigest
				// Serialize interactive approval prompts per (server, tool) within this run
				// so concurrent call_tool invocations do not pop duplicate approval dialogs.
				rkMu := getApprovalLock(runKey)
				rkMu.Lock()
				auditMu.Lock()
				alreadyApprovedInRun := approvedInRun[runKey] || (argsDigest != "" && approvedInRun[onceKey])
				auditMu.Unlock()
				if !alreadyApprovedInRun {
					// Re-check policy in case a prior serialized caller acquired an "always" grant.
					recheck := g.runner.EvaluateWorkflowToolCallWithContext(grant.sessionID, grant.mode, entry.Meta, callReq.Arguments, scopeCtx)
					if !recheck.Allowed {
						var approvalWaitCap time.Duration
						if isExternalCLI {
							approvalWaitCap = workflowExternalCLIApprovalWaitCap
							if workflowExternalCLIWallBudget > 0 {
								rem := workflowExternalCLIWallBudget - time.Since(runStartedAt)
								if rem <= 0 {
									rem = 50 * time.Millisecond
								}
								if approvalWaitCap <= 0 || rem < approvalWaitCap {
									approvalWaitCap = rem
								}
							}
						}
						if progress != nil {
							progress.SetStage("waiting for Hoxi approval on " + toolName)
							progress.Emit("hoxi_run_workflow: waiting for Hoxi approval on " + toolName)
						}
						execBudget.Pause()
						outcome := g.runner.RequestWorkflowToolApprovalWithScope(
							cbReq.Context(),
							grant.sessionID,
							grant.runtime,
							grant.mode,
							grant.messageID,
							entry.Meta,
							callReq.Arguments,
							scopeCtx,
							approvalWaitCap,
						)
						execBudget.Resume()
						if progress != nil {
							progress.SetStage("running workflow script")
						}
						if outcome.Approved {
							auditMu.Lock()
							if outcome.SessionGranted {
								approvedInRun[runKey] = true
							} else if argsDigest != "" {
								approvedInRun[onceKey] = true
							}
							auditMu.Unlock()
						} else {
							rkMu.Unlock()
							reason := strings.TrimSpace(outcome.Reason)
							if reason == "" {
								reason = recheck.Reason
							}
							auditMu.Lock()
							audits = append(audits, workflowCallAudit{
								Tool:       toolName,
								Server:     entry.Meta.Server,
								Allowed:    false,
								Denied:     true,
								Error:      reason,
								DurationMs: time.Since(start).Milliseconds(),
							})
							if outcome.TimedOut {
								approvalTimedOut = true
								approvalTimeoutReason = reason
							}
							auditMu.Unlock()
							if outcome.TimedOut {
								w.WriteHeader(http.StatusRequestTimeout)
								_ = json.NewEncoder(w).Encode(map[string]any{
									"ok":     false,
									"denied": true,
									"status": "approval_timed_out",
									"error":  reason,
								})
								return
							}
							w.WriteHeader(http.StatusForbidden)
							_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "denied": true, "error": reason})
							return
						}
					}
				}
				rkMu.Unlock()
			}
		}

		beforeSnap := map[string]any{"stepKey": stepKey, "tool": toolName, "domain": decision.Domain}
		var res any
		var callErr error
		for {
			if err := g.checkScheduledWorkflowTarget(grant, opts); err != nil {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "denied": true, "error": err.Error()})
				return
			}
			res, callErr = g.invokeWorkflowToolEntry(cbReq.Context(), grant, entry, callReq.Arguments, &sessionCache)
			if callErr == nil && strings.EqualFold(toolName, runner.BuiltInBrowserMCPToolName) {
				if sig, needsHandoff := extractBrowserHandoffSignal(res); needsHandoff {
					suspOut, retryNow, hErr := g.handleWorkflowBrowserHandoff(
						cbReq.Context(), grant, opts, stepKey, entry, callReq.Arguments, sig, execBudget, progress,
					)
					if suspOut != nil {
						w.WriteHeader(suspOut.status)
						_ = json.NewEncoder(w).Encode(suspOut.payload)
						return
					}
					if hErr != nil {
						callErr = hErr
						break
					}
					if retryNow {
						continue
					}
				}
			}
			break
		}
		rec := workflowCallAudit{
			Tool:       toolName,
			Server:     entry.Meta.Server,
			AppID:      decision.AppID,
			ScriptKind: decision.ScriptKind,
			Domain:     decision.Domain,
			Allowed:    true,
			DurationMs: time.Since(start).Milliseconds(),
		}
		if callErr != nil {
			rec.Error = callErr.Error()
		}
		auditMu.Lock()
		audits = append(audits, rec)
		auditMu.Unlock()

		if callErr != nil {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "denied": false, "error": callErr.Error()})
			return
		}
		if opts.DurableRunID != "" {
			_, _ = g.DurableWorkflowStore().RecordStep(opts.DurableRunID, workflow.StepRecord{
				Seq:        seq,
				Key:        stepKey,
				Tool:       toolName,
				Server:     entry.Meta.Server,
				Status:     "completed",
				Result:     res,
				LeaseID:    decision.LeaseID,
				DurationMs: time.Since(start).Milliseconds(),
			})
		}
		if decision.Classification == "trusted-readonly-script" {
			g.recordWorkflowReadOnlyScriptAudit(grant, opts, decision, toolName, callReq.Arguments, res, "readonly_script_allow", "")
		} else if decision.Classification == "lease-authorized" {
			g.recordWorkflowAutonomyAudit(grant, opts, decision, toolName, callReq.Arguments, beforeSnap, res, "lease_allow", "")
		} else if stepApprovedViaResume {
			g.recordWorkflowAutonomyAudit(grant, opts, decision, toolName, callReq.Arguments, beforeSnap, res, "approved", "resumed after user approval")
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": res})
	})

	cbServer := &http.Server{Handler: cbMux, ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return runCtx }}
	go func() { _ = cbServer.Serve(ln) }()
	defer func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = cbServer.Shutdown(shutCtx)
		shutCancel()
	}()

	workspaces := []string{grant.directory}
	if g.runner != nil {
		if roots := g.runner.SessionReadRoots(grant.sessionID); len(roots) > 0 {
			workspaces = roots
		}
	}
	argsJSON, _ := json.Marshal(opts.Args)
	if opts.Args == nil {
		argsJSON = []byte("{}")
	}
	wsJSON, _ := json.Marshal(workspaces)
	cpJSON := []byte("{}")
	if opts.DurableRunID != "" {
		if storedRun, ok := g.DurableWorkflowStore().Get(opts.DurableRunID); ok && len(storedRun.Checkpoint) > 0 {
			if rawCP, mErr := json.Marshal(storedRun.Checkpoint); mErr == nil {
				cpJSON = rawCP
			}
		}
	}

	scratchDir, err := os.MkdirTemp("", "hoxi-wf-*")
	if err != nil {
		return map[string]any{"ok": false, "error": "failed to allocate workflow scratch directory"}, true
	}
	defer os.RemoveAll(scratchDir)
	if realScratch, rErr := filepath.EvalSymlinks(scratchDir); rErr == nil && realScratch != "" {
		scratchDir = realScratch
	}
	resultPath := filepath.Join(scratchDir, "result.json")

	var cmd *exec.Cmd
	if sandbox.CanApply() {
		cbTCP, ok := ln.Addr().(*net.TCPAddr)
		if !ok || cbTCP.Port <= 0 {
			return map[string]any{"ok": false, "denied": true, "error": "invalid workflow callback address"}, true
		}
		prof, profErr := sandbox.WorkflowProfile(grant.directory, scratchDir, cbTCP.Port, readOnlyMode)
		if profErr != nil {
			return map[string]any{"ok": false, "denied": true, "error": "workflow sandbox unavailable: " + profErr.Error()}, true
		}
		execPath, execArgs, wrapErr := sandbox.WrapExec(prof, pythonBin, []string{"-u", "-c", workflowPythonHarness})
		if wrapErr != nil {
			return map[string]any{"ok": false, "denied": true, "error": "failed to apply workflow sandbox: " + wrapErr.Error()}, true
		}
		cmd = subproc.CommandContext(runCtx, execPath, execArgs...)
	} else {
		cmd = subproc.CommandContext(runCtx, pythonBin, "-u", "-c", workflowPythonHarness)
	}
	cmd.Dir = grant.directory
	cmd.Stdin = strings.NewReader(opts.Script)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"TMPDIR=" + scratchDir,
		"PYTHONDONTWRITEBYTECODE=1",
		"NO_PROXY=127.0.0.1,localhost,::1",
		"no_proxy=127.0.0.1,localhost,::1",
		"HOXI_WF_URL=http://" + ln.Addr().String() + "/call",
		"HOXI_WF_CHECKPOINT_URL=http://" + ln.Addr().String() + "/checkpoint",
		"HOXI_WF_CHECKPOINT=" + string(cpJSON),
		"HOXI_WF_RUN_ID=" + opts.DurableRunID,
		"HOXI_WF_TOKEN=" + runToken,
		"HOXI_WF_ARGS=" + string(argsJSON),
		"HOXI_WF_WORKSPACES=" + string(wsJSON),
		"HOXI_WF_RESULT_PATH=" + resultPath,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &boundedBuffer{buf: &stdout, limit: workflowMaxOutputBytes}
	cmd.Stderr = &boundedBuffer{buf: &stderr, limit: workflowMaxOutputBytes}

	var procMu sync.Mutex
	procReaped := false
	procDone := make(chan struct{})
	configureWorkflowCommandProcessGroup(cmd, resultPath, func() bool {
		procMu.Lock()
		defer procMu.Unlock()
		return procReaped
	}, procDone)

	execBudget.Start()
	runErr := cmd.Run()
	execBudget.Stop()
	wallBudget.Stop()
	procMu.Lock()
	procReaped = true
	procMu.Unlock()
	close(procDone)

	auditMu.Lock()
	auditCopy := append([]workflowCallAudit(nil), audits...)
	didApprovalTimeout := approvalTimedOut
	approvalTimeoutMsg := approvalTimeoutReason
	auditMu.Unlock()

	rawOut := stdout.String()
	stderrText := strings.TrimSpace(stderr.String())
	if pyOut, ok, _ := readWorkflowResultFile(grant.sessionID, resultPath, runErr); ok {
		if execBudget.TimedOut() {
			pyOut["ok"] = false
			pyOut["error"] = fmt.Sprintf("workflow execution timed out after %ds (excluding approval wait)", timeoutSec)
		} else if !didApprovalTimeout && wallBudget.TimedOut() {
			pyOut["ok"] = false
			pyOut["status"] = "wall_budget_exceeded"
			pyOut["error"] = wallBudget.TimeoutMessage()
		}
		if didApprovalTimeout {
			if okVal, _ := pyOut["ok"].(bool); !okVal {
				if st, _ := pyOut["status"].(string); strings.TrimSpace(st) == "" {
					pyOut["status"] = "approval_timed_out"
				}
			}
		}
		shaped := shapeWorkflowMCPPayload(grant.sessionID, pyOut, auditCopy, strings.TrimSpace(rawOut), stderrText)
		okVal, _ := shaped["ok"].(bool)
		return shaped, !okVal
	}

	const marker = "\n__HOXI_WF_JSON__\n"
	if idx := strings.LastIndex(rawOut, marker); idx >= 0 {
		var pyOut map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(rawOut[idx+len(marker):])), &pyOut) == nil && pyOut != nil {
			if execBudget.TimedOut() {
				pyOut["ok"] = false
				pyOut["error"] = fmt.Sprintf("workflow execution timed out after %ds (excluding approval wait)", timeoutSec)
			} else if !didApprovalTimeout && wallBudget.TimedOut() {
				pyOut["ok"] = false
				pyOut["status"] = "wall_budget_exceeded"
				pyOut["error"] = wallBudget.TimeoutMessage()
			}
			shaped := shapeWorkflowMCPPayload(grant.sessionID, pyOut, auditCopy, strings.TrimSpace(rawOut[:idx]), stderrText)
			okVal, _ := shaped["ok"].(bool)
			return shaped, !okVal
		}
	}

	partialLogs := splitNonEmptyLines(stderrText)
	errMsg := ""
	statusField := ""
	switch {
	case didApprovalTimeout:
		statusField = "approval_timed_out"
		errMsg = approvalTimeoutMsg
		if strings.TrimSpace(errMsg) == "" {
			errMsg = "workflow tool approval timed out in Hoxi"
		}
	case execBudget.TimedOut():
		errMsg = fmt.Sprintf("workflow execution timed out after %ds (excluding approval wait)", timeoutSec)
	case wallBudget.TimedOut():
		statusField = "wall_budget_exceeded"
		errMsg = wallBudget.TimeoutMessage()
	case runErr != nil:
		errMsg = formatWorkflowRunFailure(runErr, stderrText)
	default:
		// Never treat normal log() output on stderr as an error when runErr == nil.
		errMsg = "workflow exited without structured output"
	}
	payload := map[string]any{
		"ok":        false,
		"error":     errMsg,
		"stdout":    strings.TrimSpace(rawOut),
		"toolCalls": auditCopy,
	}
	if statusField != "" {
		payload["status"] = statusField
	}
	if len(partialLogs) > 0 {
		payload["logs"] = partialLogs
	}
	shaped := shapeWorkflowMCPPayload(grant.sessionID, payload, auditCopy, strings.TrimSpace(rawOut), stderrText)
	return shaped, true
}

func workflowMCPTextResult(payload map[string]any, failed bool) map[string]any {
	raw, _ := json.Marshal(payload)
	return map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(raw)}},
		"structuredContent": payload,
		"isError":           failed,
	}
}

type boundedBuffer struct {
	buf   *bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len() < b.limit {
		rem := b.limit - b.buf.Len()
		if len(p) > rem {
			_, _ = b.buf.Write(p[:rem])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}
