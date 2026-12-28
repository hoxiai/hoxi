package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/runner/shellpolicy"
	"github.com/hoxiai/hoxi/internal/sandbox"
	"github.com/hoxiai/hoxi/internal/subproc"
)

const (
	workflowMaxScriptBytes      = 64 << 10
	workflowMaxCallsPerRun      = 200
	workflowMaxOutputBytes      = 64 << 10
	workflowDefaultTimeoutSec   = 120
	workflowMaxTimeoutSec       = 300
	workflowMaxRateLimitRetries = 3
	workflowRateLimitMinWait    = 100 * time.Millisecond
	workflowRateLimitMaxWait    = 15 * time.Second
	workflowJSONRPCRateLimited  = -32005
)

var workflowRateLimitSleep = defaultWorkflowRateLimitSleep

func defaultWorkflowRateLimitSleep(ctx context.Context, wait time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

const workflowPythonHarness = `
import json, os, sys, time, traceback, urllib.request, urllib.error

_WF_ARGS = json.loads(os.environ.pop("HOXI_WF_ARGS", "{}") or "{}")
_WF_WORKSPACES = json.loads(os.environ.pop("HOXI_WF_WORKSPACES", "[]") or "[]")
_WF_SCRIPT = sys.stdin.read()

class ToolError(Exception):
    def __init__(self, tool, message, denied=False):
        super().__init__(f"{tool}: {message}")
        self.tool = tool
        self.message = message
        self.denied = bool(denied)

_WF_LOGS = []

def log(*values):
    line = " ".join(str(v) for v in values)
    _WF_LOGS.append(line)
    sys.stderr.write(line + "\n")
    sys.stderr.flush()

def _make_call_tool(_wf_url, _wf_token):
    def call_tool(_tool_name, /, *pos_args, **kwargs):
        if pos_args:
            if len(pos_args) == 1 and isinstance(pos_args[0], dict) and not kwargs:
                call_args = dict(pos_args[0])
            else:
                raise TypeError("call_tool expects call_tool(_tool_name, /, **kwargs) or call_tool(_tool_name, /, dict_args)")
        else:
            call_args = dict(kwargs)
        payload = json.dumps({"tool": str(_tool_name), "arguments": call_args}).encode("utf-8")
        req = urllib.request.Request(
            _wf_url,
            data=payload,
            method="POST",
            headers={
                "Content-Type": "application/json",
                "Authorization": "Bearer " + _wf_token,
            },
        )
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        try:
            with opener.open(req) as resp:
                body = resp.read().decode("utf-8", errors="replace")
        except urllib.error.HTTPError as e:
            body = e.read().decode("utf-8", errors="replace")
            try:
                err_doc = json.loads(body)
                raise ToolError(_tool_name, err_doc.get("error", body), denied=err_doc.get("denied", False))
            except ToolError:
                raise
            except Exception:
                raise ToolError(_tool_name, f"HTTP {e.code}: {body}", denied=(e.code == 403))
        except Exception as e:
            raise ToolError(_tool_name, str(e), denied=False)
        doc = json.loads(body)
        if not doc.get("ok"):
            raise ToolError(_tool_name, doc.get("error", "tool call failed"), denied=doc.get("denied", False))
        return doc.get("result")
    return call_tool

_call_tool = _make_call_tool(os.environ.pop("HOXI_WF_URL"), os.environ.pop("HOXI_WF_TOKEN"))

_ns = {
    "__name__": "__main__",
    "call_tool": _call_tool,
    "ToolError": ToolError,
    "log": log,
    "args": _WF_ARGS,
    "WORKSPACES": _WF_WORKSPACES,
    "json": json,
    "time": time,
}

_out = {"ok": True, "result": None, "logs": _WF_LOGS, "error": ""}
try:
    exec(compile(_WF_SCRIPT, "<hoxi_workflow>", "exec"), _ns, _ns)
    if "result" in _ns:
        _out["result"] = _ns["result"]
except ToolError as te:
    _out["ok"] = False
    _out["error"] = f"ToolError({te.tool}, denied={te.denied}): {te.message}"
    _out["denied"] = te.denied
except Exception:
    _out["ok"] = False
    _out["error"] = traceback.format_exc()

def _json_default(v):
    return str(v)

sys.stdout.write("\n__HOXI_WF_JSON__\n" + json.dumps(_out, default=_json_default) + "\n")
sys.stdout.flush()
`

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

func (g *Gateway) invokeWorkflowToolEntry(
	ctx context.Context,
	grant *workflowMCPGrant,
	entry workflowToolEntry,
	callArgs map[string]any,
	sessionCache *sync.Map,
) (any, error) {
	if entry.Meta.Name == runner.BuiltInBrowserMCPToolName {
		g.originMu.RLock()
		browserTok := g.browserAgentToken
		g.originMu.RUnlock()
		if browserTok == "" {
			return nil, errors.New("browser runtime unavailable")
		}
		rawArgs, _ := json.Marshal(callArgs)
		q := url.Values{}
		q.Set("sessionID", grant.sessionID)
		q.Set("directory", grant.directory)
		status, raw, err := g.doInternalMuxJSON(ctx, http.MethodPost, "/api/hoxi/browser/action?"+q.Encode(), rawArgs, browserTok)
		if err != nil {
			return nil, err
		}
		if status < 200 || status >= 300 {
			return nil, fmt.Errorf("hoxi_browser failed (HTTP %d): %s", status, strings.TrimSpace(string(raw)))
		}
		var parsed any
		if json.Unmarshal(raw, &parsed) == nil {
			return parsed, nil
		}
		return string(raw), nil
	}

	ep := entry.Endpoint
	callPayload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      entry.Meta.Name,
			"arguments": callArgs,
		},
	})
	if err != nil {
		return nil, err
	}

	for attempt := 0; ; attempt++ {
		sid := ""
		if sessionCache != nil {
			if v, ok := sessionCache.Load(ep.ServerName); ok {
				sid, _ = v.(string)
			}
		}
		status, hdr, raw, err := g.sendWorkflowEndpointRPC(ctx, ep, callPayload, sid)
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
				return nil, fmt.Errorf("remote MCP %s initialize failed (HTTP %d)", ep.ServerName, initStatus)
			}
			sid = strings.TrimSpace(initHdr.Get("Mcp-Session-Id"))
			if sid != "" && sessionCache != nil {
				sessionCache.Store(ep.ServerName, sid)
			}
			status, hdr, raw, err = g.sendWorkflowEndpointRPC(ctx, ep, callPayload, sid)
			if err != nil {
				return nil, err
			}
		}
		if newSID := strings.TrimSpace(hdr.Get("Mcp-Session-Id")); newSID != "" && sessionCache != nil {
			sessionCache.Store(ep.ServerName, newSID)
		}

		if status == http.StatusTooManyRequests {
			var rpcErr *workflowRPCError
			var rpcData json.RawMessage
			if payload := extractMCPJSONBody(hdr.Get("Content-Type"), raw); len(payload) > 0 {
				var env struct {
					Error *workflowRPCError `json:"error"`
				}
				if json.Unmarshal(payload, &env) == nil && env.Error != nil {
					if env.Error.Code != 0 {
						rpcErr = env.Error
					}
					rpcData = env.Error.Data
				}
			}
			if attempt >= workflowMaxRateLimitRetries {
				return nil, formatWorkflowRateLimitError(entry.Meta.Name, status, rpcErr, raw)
			}
			wait := computeWorkflowRateLimitWait(attempt, hdr, rpcData, true, time.Now())
			if sleepErr := workflowRateLimitSleep(ctx, wait); sleepErr != nil {
				return nil, sleepErr
			}
			continue
		}

		if status < 200 || status >= 300 {
			return nil, fmt.Errorf("MCP tool %s failed (HTTP %d): %s", entry.Meta.Name, status, strings.TrimSpace(string(raw)))
		}

		payload := extractMCPJSONBody(hdr.Get("Content-Type"), raw)
		var rpc struct {
			Result struct {
				IsError           bool `json:"isError"`
				StructuredContent any  `json:"structuredContent"`
				Content           []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
			Error *workflowRPCError `json:"error"`
		}
		if err := json.Unmarshal(payload, &rpc); err != nil {
			return nil, fmt.Errorf("decode MCP response: %w", err)
		}
		if rpc.Error != nil {
			if rpc.Error.Code == workflowJSONRPCRateLimited {
				if attempt >= workflowMaxRateLimitRetries {
					return nil, formatWorkflowRateLimitError(entry.Meta.Name, status, rpc.Error, raw)
				}
				wait := computeWorkflowRateLimitWait(attempt, hdr, rpc.Error.Data, false, time.Now())
				if sleepErr := workflowRateLimitSleep(ctx, wait); sleepErr != nil {
					return nil, sleepErr
				}
				continue
			}
			return nil, fmt.Errorf("MCP error (%d): %s", rpc.Error.Code, rpc.Error.Message)
		}

		var texts []string
		for _, c := range rpc.Result.Content {
			if strings.TrimSpace(c.Text) != "" {
				texts = append(texts, c.Text)
			}
		}
		joined := strings.Join(texts, "\n")
		if rpc.Result.IsError {
			if joined == "" {
				joined = "tool returned error"
			}
			return nil, errors.New(joined)
		}
		if rpc.Result.StructuredContent != nil {
			return rpc.Result.StructuredContent, nil
		}
		if strings.TrimSpace(joined) != "" {
			var parsed any
			if json.Unmarshal([]byte(strings.TrimSpace(joined)), &parsed) == nil {
				return parsed, nil
			}
		}
		return joined, nil
	}
}

type workflowRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func clampWorkflowRateLimitWait(wait time.Duration) time.Duration {
	if wait < workflowRateLimitMinWait {
		return workflowRateLimitMinWait
	}
	if wait > workflowRateLimitMaxWait {
		return workflowRateLimitMaxWait
	}
	return wait
}

func parseWorkflowRetryAfterHeader(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if secs, err := strconv.ParseInt(value, 10, 64); err == nil {
		if secs < 0 {
			return 0, false
		}
		if secs == 0 {
			return 0, true
		}
		maxSecs := int64(workflowRateLimitMaxWait / time.Second)
		if secs >= maxSecs {
			return workflowRateLimitMaxWait, true
		}
		return time.Duration(secs) * time.Second, true
	}
	if secs, err := strconv.ParseFloat(value, 64); err == nil && !math.IsNaN(secs) && !math.IsInf(secs, 0) {
		if secs < 0 {
			return 0, false
		}
		if secs == 0 {
			return 0, true
		}
		if secs >= float64(workflowRateLimitMaxWait/time.Second) {
			return workflowRateLimitMaxWait, true
		}
		return time.Duration(secs * float64(time.Second)), true
	}
	if at, err := http.ParseTime(value); err == nil {
		d := at.Sub(now)
		if d <= 0 {
			return 0, true
		}
		if d > workflowRateLimitMaxWait {
			return workflowRateLimitMaxWait, true
		}
		return d, true
	}
	return 0, false
}

func parseWorkflowRetryAfterJSONData(raw json.RawMessage, now time.Time) (time.Duration, bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return 0, false
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil || data == nil {
		return 0, false
	}
	sawZero := false
	for _, key := range []string{"retryAfterSeconds", "retryAfter"} {
		val, ok := data[key]
		if !ok || val == nil {
			continue
		}
		switch v := val.(type) {
		case float64:
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
				continue
			}
			if v == 0 {
				sawZero = true
				continue
			}
			if v >= float64(workflowRateLimitMaxWait/time.Second) {
				return workflowRateLimitMaxWait, true
			}
			return time.Duration(v * float64(time.Second)), true
		case string:
			d, parsed := parseWorkflowRetryAfterHeader(v, now)
			if !parsed {
				continue
			}
			if d > 0 {
				return d, true
			}
			sawZero = true
		}
	}
	if sawZero {
		return 0, true
	}
	return 0, false
}

func computeWorkflowRateLimitWait(
	attempt int,
	hdr http.Header,
	rpcData json.RawMessage,
	preferHeader bool,
	now time.Time,
) time.Duration {
	var hdrD time.Duration
	var hdrOK bool
	if hdr != nil {
		hdrD, hdrOK = parseWorkflowRetryAfterHeader(hdr.Get("Retry-After"), now)
	}
	dataD, dataOK := parseWorkflowRetryAfterJSONData(rpcData, now)

	var wait time.Duration
	hasExplicit := false
	consider := func(d time.Duration, ok bool) {
		if !ok {
			return
		}
		if d > 0 && (!hasExplicit || wait <= 0) {
			wait = d
			hasExplicit = true
		} else if !hasExplicit {
			wait = 0
			hasExplicit = true
		}
	}
	if preferHeader {
		consider(hdrD, hdrOK)
		consider(dataD, dataOK)
	} else {
		consider(dataD, dataOK)
		consider(hdrD, hdrOK)
	}
	if !hasExplicit {
		shift := attempt
		if shift < 0 {
			shift = 0
		}
		if shift > 4 {
			shift = 4
		}
		wait = time.Second << shift
	}
	return clampWorkflowRateLimitWait(wait)
}

func formatWorkflowRateLimitError(toolName string, status int, rpcErr *workflowRPCError, raw []byte) error {
	if rpcErr != nil {
		msg := strings.TrimSpace(rpcErr.Message)
		if msg == "" {
			msg = "RATE_LIMITED"
		}
		if status == http.StatusTooManyRequests {
			return fmt.Errorf("MCP tool %s rate limited after %d retries (HTTP %d, MCP error %d): %s",
				toolName, workflowMaxRateLimitRetries, status, rpcErr.Code, msg)
		}
		return fmt.Errorf("MCP tool %s rate limited after %d retries (MCP error %d): %s",
			toolName, workflowMaxRateLimitRetries, rpcErr.Code, msg)
	}
	body := strings.TrimSpace(string(raw))
	if body == "" {
		return fmt.Errorf("MCP tool %s rate limited after %d retries (HTTP %d)",
			toolName, workflowMaxRateLimitRetries, status)
	}
	return fmt.Errorf("MCP tool %s rate limited after %d retries (HTTP %d): %s",
		toolName, workflowMaxRateLimitRetries, status, body)
}

func (g *Gateway) executeWorkflowMCPTool(
	r *http.Request,
	grant *workflowMCPGrant,
	key [sha256.Size]byte,
	rawArgs json.RawMessage,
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
	execBudget := newWorkflowExecBudget(time.Duration(timeoutSec)*time.Second, cancelRun)
	defer execBudget.Stop()

	var (
		auditMu       sync.Mutex
		audits        []workflowCallAudit
		callCount     int
		sessionCache  sync.Map
		approvedInRun = make(map[string]bool)
		approvalLocks = make(map[string]*sync.Mutex)
		catalogMu     sync.Mutex
	)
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
					execBudget.Pause()
					ok, _, reason := g.runner.RequestWorkflowToolApproval(
						cbReq.Context(),
						grant.sessionID,
						grant.runtime,
						grant.mode,
						grant.messageID,
						entry.Meta,
						callReq.Arguments,
					)
					execBudget.Resume()
					if ok {
						auditMu.Lock()
						approvedInRun[runKey] = true
						auditMu.Unlock()
					} else {
						rkMu.Unlock()
						if strings.TrimSpace(reason) == "" {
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
						auditMu.Unlock()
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
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &boundedBuffer{buf: &stdout, limit: workflowMaxOutputBytes}
	cmd.Stderr = &boundedBuffer{buf: &stderr, limit: workflowMaxOutputBytes}

	execBudget.Start()
	runErr := cmd.Run()
	execBudget.Stop()

	auditMu.Lock()
	auditCopy := append([]workflowCallAudit(nil), audits...)
	auditMu.Unlock()

	rawOut := stdout.String()
	const marker = "\n__HOXI_WF_JSON__\n"
	if idx := strings.LastIndex(rawOut, marker); idx >= 0 {
		var pyOut map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(rawOut[idx+len(marker):])), &pyOut) == nil && pyOut != nil {
			pyOut["toolCalls"] = auditCopy
			if extra := strings.TrimSpace(rawOut[:idx]); extra != "" {
				pyOut["stdout"] = extra
			}
			okVal, _ := pyOut["ok"].(bool)
			return workflowMCPTextResult(pyOut, !okVal), nil
		}
	}

	stderrText := strings.TrimSpace(stderr.String())
	var partialLogs []string
	if stderrText != "" {
		for _, line := range strings.Split(stderrText, "\n") {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				partialLogs = append(partialLogs, trimmed)
			}
		}
	}
	errMsg := ""
	if execBudget.TimedOut() {
		errMsg = fmt.Sprintf("workflow execution timed out after %ds (excluding approval wait)", timeoutSec)
	} else if stderrText != "" {
		errMsg = stderrText
	} else if runErr != nil {
		errMsg = runErr.Error()
	} else {
		errMsg = "workflow exited without structured output"
	}
	payload := map[string]any{
		"ok":        false,
		"error":     errMsg,
		"stdout":    strings.TrimSpace(rawOut),
		"toolCalls": auditCopy,
	}
	if len(partialLogs) > 0 {
		payload["logs"] = partialLogs
	}
	return workflowMCPTextResult(payload, true), nil
}

type workflowExecBudget struct {
	mu          sync.Mutex
	limit       time.Duration
	remaining   time.Duration
	started     bool
	activeSince time.Time
	pausedCount int
	stopped     bool
	expired     bool
	timer       *time.Timer
	onExpire    func()
}

func newWorkflowExecBudget(limit time.Duration, onExpire func()) *workflowExecBudget {
	return &workflowExecBudget{
		limit:     limit,
		remaining: limit,
		onExpire:  onExpire,
	}
}

func (b *workflowExecBudget) Start() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.started || b.stopped {
		return
	}
	b.started = true
	if b.remaining <= 0 {
		b.expireLocked()
		return
	}
	if b.pausedCount == 0 {
		b.activeSince = time.Now()
		b.timer = time.AfterFunc(b.remaining, b.onTimer)
	}
}

func (b *workflowExecBudget) Pause() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		return
	}
	b.pausedCount++
	if b.pausedCount == 1 && b.started {
		if b.timer != nil {
			b.timer.Stop()
			b.timer = nil
		}
		if elapsed := time.Since(b.activeSince); elapsed > 0 {
			b.remaining -= elapsed
			if b.remaining < 0 {
				b.remaining = 0
			}
		}
	}
}

func (b *workflowExecBudget) Resume() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped || b.pausedCount == 0 {
		return
	}
	b.pausedCount--
	if b.pausedCount == 0 && b.started {
		if b.remaining <= 0 {
			b.expireLocked()
			return
		}
		b.activeSince = time.Now()
		b.timer = time.AfterFunc(b.remaining, b.onTimer)
	}
}

func (b *workflowExecBudget) Stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped = true
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
}

func (b *workflowExecBudget) TimedOut() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.expired
}

func (b *workflowExecBudget) onTimer() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped || b.pausedCount > 0 {
		return
	}
	b.expireLocked()
}

func (b *workflowExecBudget) expireLocked() {
	if b.stopped {
		return
	}
	b.stopped = true
	b.expired = true
	b.remaining = 0
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	if b.onExpire != nil {
		go b.onExpire()
	}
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
