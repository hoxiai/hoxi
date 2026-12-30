package gateway

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const (
	workflowMaxResultFileBytes  = 4 << 20  // 4 MiB max structured result file parsed in memory
	workflowMaxSpillCopyBytes   = 32 << 20 // 32 MiB hard cap when spilling oversized result file
	workflowMaxMCPResponseBytes = 48 << 10 // 48 KiB per-payload cap (encoded in text + structuredContent => <= ~100 KiB total)
	workflowMaxLogsTailLines    = 80       // fallback tail cap when shaping oversized responses
	workflowMaxPreviewItems     = 8
	workflowMaxPreviewStrBytes  = 1024
)

var workflowSessionSegRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// Windows cannot send SIGTERM to the Python harness. Signal via a marker in
// the per-run scratch directory instead. WaitDelay bounds both an unresponsive
// interpreter (e.g. blocked in a native call) and inherited output pipes.
func configureWorkflowCancelMarker(cmd *exec.Cmd, resultPath string) {
	marker := resultPath + ".cancel"
	cmd.Env = append(cmd.Env, "HOXI_WF_CANCEL_PATH="+marker)
	cmd.WaitDelay = time.Second
	cmd.Cancel = func() error {
		f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return cmd.Process.Kill()
		}
		return f.Close()
	}
}

const workflowPythonHarness = `
import json, os, signal, sys, threading, time, traceback, urllib.request, urllib.error

_WF_ARGS = json.loads(os.environ.pop("HOXI_WF_ARGS", "{}") or "{}")
_WF_WORKSPACES = json.loads(os.environ.pop("HOXI_WF_WORKSPACES", "[]") or "[]")
_WF_RESULT_PATH = os.environ.pop("HOXI_WF_RESULT_PATH", "")
_WF_CANCEL_PATH = os.environ.pop("HOXI_WF_CANCEL_PATH", "")
_WF_CHECKPOINT = json.loads(os.environ.pop("HOXI_WF_CHECKPOINT", "{}") or "{}")
_WF_CHECKPOINT_URL = os.environ.pop("HOXI_WF_CHECKPOINT_URL", "")
_WF_RUN_ID = os.environ.pop("HOXI_WF_RUN_ID", "")
_WF_SCRIPT = sys.stdin.read()

class _WorkflowTimeoutInterrupt(BaseException):
    pass

class _WorkflowSuspended(BaseException):
    def __init__(self, doc):
        super().__init__(doc.get("reason") or doc.get("error") or "workflow suspended")
        self.doc = doc

def _handle_sigterm(_signum, _frame):
    raise _WorkflowTimeoutInterrupt("workflow execution timed out")

try:
    signal.signal(signal.SIGTERM, _handle_sigterm)
except Exception:
    pass

class ToolError(Exception):
    def __init__(self, tool, message, denied=False, status=""):
        super().__init__(f"{tool}: {message}")
        self.tool = tool
        self.message = message
        self.denied = bool(denied)
        self.status = str(status or "")

_WF_LOGS = []
_WF_STEP_LOCK = threading.Lock()
_WF_STEP_SEQ = 0

def log(*values):
    line = " ".join(str(v) for v in values)
    _WF_LOGS.append(line)
    sys.stderr.write(line + "\n")
    sys.stderr.flush()

def _make_runtime_helpers(_wf_url, _wf_token, _wf_cp_url):
    def checkpoint_get(key, default=None):
        return _WF_CHECKPOINT.get(str(key), default)

    def checkpoint_set(key, value):
        k = str(key)
        _WF_CHECKPOINT[k] = value
        if _wf_cp_url:
            payload = json.dumps({"key": k, "value": value}, default=str).encode("utf-8")
            req = urllib.request.Request(
                _wf_cp_url,
                data=payload,
                method="POST",
                headers={
                    "Content-Type": "application/json",
                    "Authorization": "Bearer " + _wf_token,
                },
            )
            opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
            with opener.open(req) as resp:
                resp.read()
        return value

    def call_tool(_tool_name, /, *pos_args, **kwargs):
        global _WF_STEP_SEQ
        if pos_args:
            if len(pos_args) == 1 and isinstance(pos_args[0], dict) and not kwargs:
                call_args = dict(pos_args[0])
            else:
                raise TypeError("call_tool expects call_tool(_tool_name, /, **kwargs) or call_tool(_tool_name, /, dict_args)")
        else:
            call_args = dict(kwargs)
        with _WF_STEP_LOCK:
            _WF_STEP_SEQ += 1
            step_seq = _WF_STEP_SEQ
        payload = json.dumps({"tool": str(_tool_name), "arguments": call_args, "stepSeq": step_seq}).encode("utf-8")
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
                if err_doc.get("suspended"):
                    raise _WorkflowSuspended(err_doc)
                raise ToolError(
                    _tool_name,
                    err_doc.get("error", body),
                    denied=err_doc.get("denied", False),
                    status=err_doc.get("status", ""),
                )
            except (_WorkflowSuspended, ToolError):
                raise
            except Exception:
                raise ToolError(_tool_name, f"HTTP {e.code}: {body}", denied=(e.code == 403))
        except Exception as e:
            raise ToolError(_tool_name, str(e), denied=False)
        doc = json.loads(body)
        if doc.get("suspended"):
            raise _WorkflowSuspended(doc)
        if not doc.get("ok"):
            raise ToolError(
                _tool_name,
                doc.get("error", "tool call failed"),
                denied=doc.get("denied", False),
                status=doc.get("status", ""),
            )
        return doc.get("result")
    return call_tool, checkpoint_get, checkpoint_set

_call_tool, _checkpoint_get, _checkpoint_set = _make_runtime_helpers(
    os.environ.pop("HOXI_WF_URL"),
    os.environ.pop("HOXI_WF_TOKEN"),
    _WF_CHECKPOINT_URL,
)

_ns = {
    "__name__": "__main__",
    "call_tool": _call_tool,
    "checkpoint_get": _checkpoint_get,
    "checkpoint_set": _checkpoint_set,
    "checkpoint": _WF_CHECKPOINT,
    "RUN_ID": _WF_RUN_ID,
    "ToolError": ToolError,
    "log": log,
    "args": _WF_ARGS,
    "WORKSPACES": _WF_WORKSPACES,
    "json": json,
    "time": time,
}

def _json_default(v):
    return str(v)

def _write_result_atomic(path, doc):
    encoded = json.dumps(doc, default=_json_default, ensure_ascii=False).encode("utf-8")
    tmp_path = path + ".tmp"
    with open(tmp_path, "wb") as f:
        f.write(encoded)
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp_path, path)

# Windows: snapshot even when the main thread is asleep or waiting for a
# callback. Join on normal exit so only one writer ever owns the result file.
def _watch_cancel():
    while not _finished.wait(0.05):
        if os.path.exists(_WF_CANCEL_PATH):
            try:
                _write_result_atomic(_WF_RESULT_PATH, {
                    "ok": False, "error": "workflow interrupted", "logs": list(_WF_LOGS),
                    "result": _ns.get("result"),
                })
            finally:
                os._exit(1)

if _WF_CANCEL_PATH:
    _finished = threading.Event()
    _watcher = threading.Thread(target=_watch_cancel, daemon=True)
    _watcher.start()

_out = {"ok": True, "result": None, "logs": _WF_LOGS, "error": ""}
try:
    exec(compile(_WF_SCRIPT, "<hoxi_workflow>", "exec"), _ns, _ns)
    if "result" in _ns:
        _out["result"] = _ns["result"]
except _WorkflowSuspended as susp:
    _out["ok"] = True
    _out["suspended"] = True
    _out["status"] = susp.doc.get("status") or ("suspended_" + str(susp.doc.get("kind") or "approval"))
    _out["suspension"] = susp.doc
    _out["checkpoint"] = _WF_CHECKPOINT
    if _WF_RUN_ID:
        _out["runId"] = _WF_RUN_ID
except _WorkflowTimeoutInterrupt as ti:
    if "result" in _ns:
        _out["result"] = _ns["result"]
    _out["ok"] = False
    _out["timedOut"] = True
    _out["error"] = str(ti) or "workflow execution timed out"
except ToolError as te:
    if "result" in _ns:
        _out["result"] = _ns["result"]
    _out["ok"] = False
    _out["error"] = f"ToolError({te.tool}, denied={te.denied}): {te.message}"
    _out["denied"] = te.denied
    if te.status:
        _out["status"] = te.status
except Exception:
    if "result" in _ns:
        _out["result"] = _ns["result"]
    _out["ok"] = False
    _out["error"] = traceback.format_exc()
finally:
    if _WF_CANCEL_PATH:
        _finished.set()
        _watcher.join()
    try:
        sys.stdout.flush()
        sys.stderr.flush()
    except Exception:
        pass
    if _WF_RESULT_PATH:
        _write_result_atomic(_WF_RESULT_PATH, _out)
    else:
        sys.stdout.write("\n__HOXI_WF_JSON__\n" + json.dumps(_out, default=_json_default) + "\n")
        sys.stdout.flush()
`

// readWorkflowResultFile reads the atomic JSON output written by the Python
// workflow harness to HOXI_WF_RESULT_PATH. When the file exists but exceeds
// workflowMaxResultFileBytes, it spills a copy to a persistent session temp
// file so callers never lose large results or flip ok:true to ok:false.
func readWorkflowResultFile(sessionID, resultPath string, runErr error) (pyOut map[string]any, ok bool, spilled bool) {
	info, err := os.Stat(resultPath)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return nil, false, false
	}
	if info.Size() > workflowMaxResultFileBytes {
		spillPath, spillErr := copyWorkflowFileToSpill(sessionID, resultPath)
		out := map[string]any{
			"ok":              runErr == nil,
			"error":           "",
			"resultTruncated": true,
			"resultBytes":     info.Size(),
			"result": map[string]any{
				"_truncated": true,
				"message":    fmt.Sprintf("workflow result file (%d bytes) exceeded %d byte in-memory parse cap", info.Size(), workflowMaxResultFileBytes),
			},
		}
		if spillErr == nil && spillPath != "" {
			out["resultPath"] = spillPath
		}
		if runErr != nil {
			out["error"] = runErr.Error()
		}
		return out, true, true
	}
	raw, err := os.ReadFile(resultPath)
	if err != nil || len(raw) == 0 {
		return nil, false, false
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed == nil {
		return nil, false, false
	}
	return parsed, true, false
}

// shapeWorkflowMCPPayload normalizes logs, toolCalls, stdout, and enforces the
// MCP response size budget without ever flipping ok:true to ok:false.
func shapeWorkflowMCPPayload(
	sessionID string,
	pyOut map[string]any,
	audits []workflowCallAudit,
	extraStdout string,
	stderrText string,
) map[string]any {
	if pyOut == nil {
		pyOut = map[string]any{"ok": false, "error": "empty workflow payload"}
	}
	pyOut["toolCalls"] = audits
	if extraStdout != "" {
		pyOut["stdout"] = extraStdout
	}
	// Preserve normal logs from stderr if harness did not populate logs (e.g. spilled file).
	if existingLogs, hasLogs := pyOut["logs"]; !hasLogs || existingLogs == nil {
		if lines := splitNonEmptyLines(stderrText); len(lines) > 0 {
			pyOut["logs"] = lines
		}
	}

	raw, err := json.Marshal(pyOut)
	if err != nil || len(raw) <= workflowMaxMCPResponseBytes {
		return pyOut
	}

	// Preserve ok, error, denied, status, and toolCalls verbatim; shrink result
	// first by spilling the full result JSON to a session temp file and
	// replacing it with a compact structured summary.
	if resVal, hasRes := pyOut["result"]; hasRes && resVal != nil {
		resBytes, mErr := json.Marshal(resVal)
		if mErr == nil && len(resBytes) > 4096 {
			if spillPath, sErr := writeWorkflowBytesToSpill(sessionID, resBytes); sErr == nil && spillPath != "" {
				pyOut["resultPath"] = spillPath
			}
			pyOut["resultTruncated"] = true
			pyOut["resultBytes"] = len(resBytes)
			pyOut["result"] = summarizeWorkflowValue(resVal, 0)
		}
	}

	raw, err = json.Marshal(pyOut)
	if err == nil && len(raw) <= workflowMaxMCPResponseBytes {
		return pyOut
	}

	// Next trim stdout tail if still oversized.
	if s, ok := pyOut["stdout"].(string); ok && len(s) > 4096 {
		pyOut["stdout"] = "[... truncated ...]\n" + s[len(s)-4096:]
	}

	raw, err = json.Marshal(pyOut)
	if err == nil && len(raw) <= workflowMaxMCPResponseBytes {
		return pyOut
	}

	// Next keep only the tail of logs (most recent progress).
	if trimmedLogs, changed := trimWorkflowLogsTail(pyOut["logs"], workflowMaxLogsTailLines, 16<<10); changed {
		pyOut["logs"] = trimmedLogs
	}

	raw, err = json.Marshal(pyOut)
	if err == nil && len(raw) <= workflowMaxMCPResponseBytes {
		return pyOut
	}

	// Final safety pass: keep minimal summary for result and compact tail logs so
	// ok, error, status, and toolCalls remain intact within the response budget.
	if _, hasRes := pyOut["result"]; hasRes {
		pyOut["resultTruncated"] = true
		pyOut["result"] = map[string]any{"_truncated": true}
	}
	if trimmedLogs, changed := trimWorkflowLogsTail(pyOut["logs"], 20, 4<<10); changed {
		pyOut["logs"] = trimmedLogs
	}
	return pyOut
}

func summarizeWorkflowValue(v any, depth int) any {
	if depth >= 2 {
		switch x := v.(type) {
		case []any:
			return map[string]any{"_type": "array", "length": len(x)}
		case map[string]any:
			return map[string]any{"_type": "object", "keyCount": len(x)}
		case string:
			if len(x) > 256 {
				return x[:256] + "... [truncated]"
			}
			return x
		default:
			return v
		}
	}
	switch x := v.(type) {
	case string:
		if len(x) <= workflowMaxPreviewStrBytes {
			return x
		}
		return map[string]any{
			"_type":   "string",
			"bytes":   len(x),
			"preview": x[:workflowMaxPreviewStrBytes] + "... [truncated]",
		}
	case []any:
		n := len(x)
		limit := n
		if limit > workflowMaxPreviewItems {
			limit = workflowMaxPreviewItems
		}
		preview := make([]any, 0, limit)
		for i := 0; i < limit; i++ {
			preview = append(preview, summarizeWorkflowValue(x[i], depth+1))
		}
		return map[string]any{
			"_type":   "array",
			"length":  n,
			"preview": preview,
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		limit := len(keys)
		if limit > workflowMaxPreviewItems {
			limit = workflowMaxPreviewItems
		}
		preview := make(map[string]any, limit)
		for i := 0; i < limit; i++ {
			k := keys[i]
			preview[k] = summarizeWorkflowValue(x[k], depth+1)
		}
		return map[string]any{
			"_type":    "object",
			"keyCount": len(keys),
			"keys":     keys[:workflowMinInt(len(keys), 32)],
			"preview":  preview,
		}
	default:
		return v
	}
}

func trimWorkflowLogsTail(rawLogs any, maxLines, maxBytes int) ([]string, bool) {
	var lines []string
	switch v := rawLogs.(type) {
	case []string:
		lines = v
	case []any:
		lines = make([]string, 0, len(v))
		for _, item := range v {
			lines = append(lines, fmt.Sprint(item))
		}
	default:
		return nil, false
	}
	if len(lines) == 0 {
		return nil, false
	}
	totalBytes := 0
	for _, l := range lines {
		totalBytes += len(l) + 1
	}
	if len(lines) <= maxLines && totalBytes <= maxBytes {
		return lines, false
	}
	kept := make([]string, 0, workflowMinInt(len(lines), maxLines)+1)
	used := 0
	for i := len(lines) - 1; i >= 0 && len(kept) < maxLines; i-- {
		line := lines[i]
		if len(line) > 512 {
			line = line[:512] + "... [truncated]"
		}
		if used+len(line)+1 > maxBytes && len(kept) > 0 {
			break
		}
		kept = append(kept, line)
		used += len(line) + 1
	}
	// Reverse to restore chronological order.
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}
	omitted := len(lines) - len(kept)
	if omitted > 0 {
		kept = append([]string{fmt.Sprintf("[... %d earlier log lines omitted ...]", omitted)}, kept...)
	}
	return kept, true
}

func splitNonEmptyLines(s string) []string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return nil
	}
	parts := strings.Split(trimmed, "\n")
	out := make([]string, 0, len(parts))
	for _, line := range parts {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func workflowSpillDir(sessionID string) (string, error) {
	safeSID := workflowSessionSegRe.ReplaceAllString(strings.TrimSpace(sessionID), "_")
	if safeSID == "" {
		safeSID = "default"
	}
	if home := strings.TrimSpace(hoxipaths.Home()); home != "" {
		sharedDir := filepath.Join(home, "sandbox", "session-mcp-"+safeSID, "shared")
		if st, err := os.Stat(sharedDir); err == nil && st.IsDir() {
			return sharedDir, nil
		}
	}
	fallback := filepath.Join(os.TempDir(), "hoxi-wf-results")
	if err := os.MkdirAll(fallback, 0o700); err != nil {
		return "", err
	}
	return fallback, nil
}

func workflowSpillFilename(sessionID string) string {
	safeSID := workflowSessionSegRe.ReplaceAllString(strings.TrimSpace(sessionID), "_")
	if len(safeSID) > 32 {
		safeSID = safeSID[:32]
	}
	if safeSID == "" {
		safeSID = "run"
	}
	buf := make([]byte, 4)
	_, _ = rand.Read(buf)
	return fmt.Sprintf("wf-result-%s-%d-%s.json", safeSID, time.Now().UnixMilli(), hex.EncodeToString(buf))
}

func writeWorkflowBytesToSpill(sessionID string, data []byte) (string, error) {
	dir, err := workflowSpillDir(sessionID)
	if err != nil {
		return "", err
	}
	dst := filepath.Join(dir, workflowSpillFilename(sessionID))
	if err := hoxipaths.WriteFileAtomic(dst, data, 0o600); err != nil {
		return "", err
	}
	return dst, nil
}

func copyWorkflowFileToSpill(sessionID, srcPath string) (string, error) {
	dir, err := workflowSpillDir(sessionID)
	if err != nil {
		return "", err
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer in.Close()

	dst := filepath.Join(dir, workflowSpillFilename(sessionID))
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	committed := false
	defer func() {
		if !committed {
			_ = out.Close()
			_ = os.Remove(tmp)
		}
	}()
	if _, err := io.Copy(out, io.LimitReader(in, workflowMaxSpillCopyBytes)); err != nil {
		return "", err
	}
	if err := out.Sync(); err != nil {
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return "", err
	}
	committed = true
	return dst, nil
}

func workflowMinInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// isWorkflowSyntaxOrRuntimeStderr returns true only when stderr looks like a
// Python failure (and runErr != nil), keeping error text bounded.
func formatWorkflowRunFailure(runErr error, stderrText string) string {
	if runErr == nil {
		return "workflow exited without structured output"
	}
	if errors.Is(runErr, os.ErrDeadlineExceeded) {
		return runErr.Error()
	}
	trimmed := strings.TrimSpace(stderrText)
	if trimmed == "" {
		return runErr.Error()
	}
	if len(trimmed) > 2048 {
		trimmed = "[... truncated ...]\n" + trimmed[len(trimmed)-2048:]
	}
	return fmt.Sprintf("%s: %s", runErr.Error(), trimmed)
}
