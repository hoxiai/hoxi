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
	Allowed    bool   `json:"allowed"`
	Denied     bool   `json:"denied,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMs int64  `json:"durationMs"`
}

func (g *Gateway) listToolsFromWorkflowEndpoint(ctx context.Context, ep workflowMCPEndpoint) ([]runner.WorkflowToolMetadata, error) {
	listBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/list",
		"params":  map[string]any{},
	})
	status, hdr, raw, err := g.sendWorkflowEndpointRPC(ctx, ep, listBody, "")
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound || status == http.StatusBadRequest {
		initBody, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "initialize",
			"params": map[string]any{
				"protocolVersion": hostMCPVersion,
				"capabilities":    map[string]any{},
				"clientInfo":      map[string]any{"name": "hoxi-workflow", "version": "1.0.0"},
			},
		})
		initStatus, initHdr, _, initErr := g.sendWorkflowEndpointRPC(ctx, ep, initBody, "")
		if initErr != nil || initStatus < 200 || initStatus >= 300 {
			return nil, fmt.Errorf("initialize failed (%d)", initStatus)
		}
		sid := strings.TrimSpace(initHdr.Get("Mcp-Session-Id"))
		status, hdr, raw, err = g.sendWorkflowEndpointRPC(ctx, ep, listBody, sid)
		if err != nil {
			return nil, err
		}
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("tools/list returned HTTP %d", status)
	}
	payload := extractMCPJSONBody(hdr.Get("Content-Type"), raw)
	var rpc struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Annotations struct {
					ReadOnlyHint    bool  `json:"readOnlyHint"`
					DestructiveHint *bool `json:"destructiveHint"`
					OpenWorldHint   bool  `json:"openWorldHint"`
				} `json:"annotations"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(payload, &rpc); err != nil {
		return nil, err
	}
	out := make([]runner.WorkflowToolMetadata, 0, len(rpc.Result.Tools))
	for _, t := range rpc.Result.Tools {
		name := strings.TrimSpace(t.Name)
		if name == "" {
			continue
		}
		out = append(out, runner.WorkflowToolMetadata{
			Server:             ep.ServerName,
			Name:               name,
			Description:        strings.TrimSpace(t.Description),
			ReadOnlyHint:       t.Annotations.ReadOnlyHint,
			DestructiveHint:    t.Annotations.DestructiveHint != nil && *t.Annotations.DestructiveHint,
			DestructiveHintSet: t.Annotations.DestructiveHint != nil,
			OpenWorldHint:      t.Annotations.OpenWorldHint,
			IsLocalWorkServer:  ep.IsLocalWorkServer,
		})
	}
	return out, nil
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
		Script         string         `json:"script"`
		Args           map[string]any `json:"args"`
		TimeoutSeconds int            `json:"timeoutSeconds"`
	}
	if err := json.Unmarshal(rawArgs, &params); err != nil || strings.TrimSpace(params.Script) == "" {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "script is required"}, true), nil
	}
	if len(params.Script) > workflowMaxScriptBytes {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "workflow script exceeds 64 KiB limit"}, true), nil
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
		if !shellpolicy.IsReadOnlyWorkflowScript(params.Script) {
			return workflowMCPTextResult(map[string]any{
				"ok":     false,
				"denied": true,
				"error":  "workflow script is not read-only and is denied in " + effMode + " mode",
			}, true), nil
		}
		if !sandbox.CanApply() {
			return workflowMCPTextResult(map[string]any{
				"ok":     false,
				"denied": true,
				"error":  "read-only workflow execution requires OS sandboxing",
			}, true), nil
		}
	} else if policyMode == runner.ApprovalModeUnattended {
		if shellpolicy.IsRiskyWorkflowScript(params.Script) {
			return workflowMCPTextResult(map[string]any{
				"ok":     false,
				"denied": true,
				"error":  "workflow script exceeds deterministic call_tool policy and is denied in unattended mode",
			}, true), nil
		}
		if !sandbox.CanApply() {
			return workflowMCPTextResult(map[string]any{
				"ok":     false,
				"denied": true,
				"error":  "unattended workflow execution requires OS sandboxing",
			}, true), nil
		}
	}

	timeoutSec := params.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = workflowDefaultTimeoutSec
	}
	if timeoutSec > workflowMaxTimeoutSec {
		timeoutSec = workflowMaxTimeoutSec
	}
	pythonBin, err := exec.LookPath("python3")
	if err != nil {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "python3 is required for hoxi_run_workflow but was not found on PATH"}, true), nil
	}

	catalog := g.discoverWorkflowCatalog(r.Context(), grant)
	byName := make(map[string]workflowToolEntry, len(catalog))
	for _, entry := range catalog {
		byName[entry.Meta.Name] = entry
	}

	runTokenBuf := make([]byte, 32)
	if _, err := rand.Read(runTokenBuf); err != nil {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "failed to allocate workflow run token"}, true), nil
	}
	runToken := hex.EncodeToString(runTokenBuf)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "failed to start workflow callback listener"}, true), nil
	}
	defer ln.Close()

	runCtx, cancelRun := context.WithCancel(r.Context())
	defer cancelRun()
	runStartedAt := time.Now()
	isExternalCLI := !strings.EqualFold(strings.TrimSpace(grant.runtime), string(runner.RuntimeNative))
	execBudget := newWorkflowExecBudget(time.Duration(timeoutSec)*time.Second, cancelRun)
	defer execBudget.Stop()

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
		overLimit := callCount > workflowMaxCallsPerRun
		auditMu.Unlock()
		if overLimit {
			msg := fmt.Sprintf("workflow exceeded max %d call_tool invocations", workflowMaxCallsPerRun)
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "denied": true, "error": msg})
			return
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

		decision := g.runner.EvaluateWorkflowToolCall(grant.sessionID, grant.mode, entry.Meta, callReq.Arguments)
		if !decision.Allowed {
			runKey := strings.ToLower(strings.TrimSpace(entry.Meta.Server)) + "\x00" + strings.ToLower(toolName)
			if !decision.RequiresApproval {
				auditMu.Lock()
				audits = append(audits, workflowCallAudit{
					Tool:       toolName,
					Server:     entry.Meta.Server,
					Allowed:    false,
					Denied:     true,
					Error:      decision.Reason,
					DurationMs: time.Since(start).Milliseconds(),
				})
				auditMu.Unlock()
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "denied": true, "error": decision.Reason})
				return
			}
			// Serialize interactive approval prompts per (server, tool) within this run
			// so concurrent call_tool invocations do not pop duplicate approval dialogs.
			rkMu := getApprovalLock(runKey)
			rkMu.Lock()
			auditMu.Lock()
			alreadyApprovedInRun := approvedInRun[runKey]
			auditMu.Unlock()
			if !alreadyApprovedInRun {
				// Re-check policy in case a prior serialized caller acquired an "always" grant.
				recheck := g.runner.EvaluateWorkflowToolCall(grant.sessionID, grant.mode, entry.Meta, callReq.Arguments)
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
					outcome := g.runner.RequestWorkflowToolApprovalWithTimeout(
						cbReq.Context(),
						grant.sessionID,
						grant.runtime,
						grant.mode,
						grant.messageID,
						entry.Meta,
						callReq.Arguments,
						approvalWaitCap,
					)
					execBudget.Resume()
					if progress != nil {
						progress.SetStage("running workflow script")
					}
					if outcome.Approved {
						auditMu.Lock()
						approvedInRun[runKey] = true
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

		res, callErr := g.invokeWorkflowToolEntry(cbReq.Context(), grant, entry, callReq.Arguments, &sessionCache)
		rec := workflowCallAudit{
			Tool:       toolName,
			Server:     entry.Meta.Server,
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
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": res})
	})

	cbServer := &http.Server{Handler: cbMux, ReadHeaderTimeout: 10 * time.Second}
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
	argsJSON, _ := json.Marshal(params.Args)
	if params.Args == nil {
		argsJSON = []byte("{}")
	}
	wsJSON, _ := json.Marshal(workspaces)

	scratchDir, err := os.MkdirTemp("", "hoxi-wf-*")
	if err != nil {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "failed to allocate workflow scratch directory"}, true), nil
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
			return workflowMCPTextResult(map[string]any{"ok": false, "denied": true, "error": "invalid workflow callback address"}, true), nil
		}
		prof, profErr := sandbox.WorkflowProfile(grant.directory, scratchDir, cbTCP.Port, readOnlyMode)
		if profErr != nil {
			return workflowMCPTextResult(map[string]any{"ok": false, "denied": true, "error": "workflow sandbox unavailable: " + profErr.Error()}, true), nil
		}
		execPath, execArgs, wrapErr := sandbox.WrapExec(prof, pythonBin, []string{"-u", "-c", workflowPythonHarness})
		if wrapErr != nil {
			return workflowMCPTextResult(map[string]any{"ok": false, "denied": true, "error": "failed to apply workflow sandbox: " + wrapErr.Error()}, true), nil
		}
		cmd = subproc.CommandContext(runCtx, execPath, execArgs...)
	} else {
		cmd = subproc.CommandContext(runCtx, pythonBin, "-u", "-c", workflowPythonHarness)
	}
	cmd.Dir = grant.directory
	cmd.Stdin = strings.NewReader(params.Script)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"TMPDIR=" + scratchDir,
		"PYTHONDONTWRITEBYTECODE=1",
		"NO_PROXY=127.0.0.1,localhost,::1",
		"no_proxy=127.0.0.1,localhost,::1",
		"HOXI_WF_URL=http://" + ln.Addr().String() + "/call",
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
	configureWorkflowCommandProcessGroup(cmd, func() bool {
		procMu.Lock()
		defer procMu.Unlock()
		return procReaped
	}, procDone)

	execBudget.Start()
	runErr := cmd.Run()
	execBudget.Stop()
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
		return workflowMCPTextResult(shaped, !okVal), nil
	}

	const marker = "\n__HOXI_WF_JSON__\n"
	if idx := strings.LastIndex(rawOut, marker); idx >= 0 {
		var pyOut map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(rawOut[idx+len(marker):])), &pyOut) == nil && pyOut != nil {
			if execBudget.TimedOut() {
				pyOut["ok"] = false
				pyOut["error"] = fmt.Sprintf("workflow execution timed out after %ds (excluding approval wait)", timeoutSec)
			}
			shaped := shapeWorkflowMCPPayload(grant.sessionID, pyOut, auditCopy, strings.TrimSpace(rawOut[:idx]), stderrText)
			okVal, _ := shaped["ok"].(bool)
			return workflowMCPTextResult(shaped, !okVal), nil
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
	return workflowMCPTextResult(shaped, true), nil
}

func workflowMCPTextResult(payload map[string]any, failed bool) map[string]any {
	raw, _ := json.Marshal(payload)
	return map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(raw)}},
		"structuredContent": payload,
		"isError":           failed,
	}
}

func extractMCPJSONBody(contentType string, raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if !strings.Contains(strings.ToLower(contentType), "text/event-stream") &&
		!bytes.HasPrefix(trimmed, []byte("event:")) &&
		!bytes.HasPrefix(trimmed, []byte("data:")) {
		return trimmed
	}
	lines := bytes.Split(trimmed, []byte("\n"))
	var cur [][]byte
	var last []byte
	flush := func() {
		if len(cur) == 0 {
			return
		}
		joined := bytes.TrimSpace(bytes.Join(cur, []byte("\n")))
		if len(joined) > 0 && json.Valid(joined) {
			last = joined
		}
		cur = nil
	}
	for _, line := range lines {
		t := bytes.TrimRight(line, "\r")
		if len(t) == 0 {
			flush()
			continue
		}
		if bytes.HasPrefix(t, []byte("data:")) {
			cur = append(cur, bytes.TrimSpace(t[len("data:"):]))
		}
	}
	flush()
	if len(last) > 0 {
		return last
	}
	return trimmed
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
