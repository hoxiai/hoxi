package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hoxiai/hoxi/internal/runner"
)

const defaultRestartDrainTimeout = 20 * time.Second

// InflightBridgeCall describes one active MCP/tool bridge HTTP request
// currently executing through Gateway or an attached host Extension.
type InflightBridgeCall struct {
	Kind      string
	ServerID  string
	SessionID string
	ToolName  string
	CallID    string
	StartedAt time.Time
}

// RestartDrainExtension may be implemented by an Extension to report and drain
// in-flight tool/MCP calls before Gateway tears down subprocesses on restart.
type RestartDrainExtension interface {
	InflightToolCalls() []InflightBridgeCall
	WaitToolCallsDrained(ctx context.Context, maxWait time.Duration) bool
}

// updateGateState coordinates mutation draining and active directory tracking
// before an in-place desktop update.
type updateGateState struct {
	updateMu          sync.Mutex
	updateCheckMu     sync.Mutex
	updateDraining    bool
	updateMutations   int
	updateDirectories map[string]bool
	restartOnce       sync.Once
	drainTimeout      time.Duration
}

func isInFlightRunnerHookPath(p string) bool {
	switch p {
	case "/api/hoxi/runner/hook/pretool",
		"/api/hoxi/runner/claude-hook/pretool",
		"/api/hoxi/runner/gemini-hook/pretool",
		"/api/hoxi/runner/sandbox/route":
		return true
	default:
		return false
	}
}

// isInFlightToolBridgePath identifies loopback MCP/tool bridge endpoints that
// belong to already-running agent turns and must be allowed to finish their
// current step during a graceful restart drain window instead of failing with 503.
func isInFlightToolBridgePath(p string) bool {
	if p == browserMCPPath || p == computerMCPPath || p == "/api/hoxi/workflow/mcp" || p == mediaMCPPath {
		return true
	}
	const workPrefix = "/api/hoxi/work/apps/"
	if strings.HasPrefix(p, workPrefix) {
		rest := strings.TrimPrefix(p, workPrefix)
		_, tail, ok := strings.Cut(rest, "/")
		if ok && (tail == "mcp" || strings.HasPrefix(tail, "remote-mcp/")) {
			return true
		}
	}
	return false
}

func updateMutation(r *http.Request) bool {
	return r.Method != http.MethodGet && r.Method != http.MethodOptions &&
		r.URL.Path != "/api/hoxi/updater" && !strings.HasPrefix(r.URL.Path, "/api/hoxi/updater/") &&
		!isInFlightRunnerHookPath(r.URL.Path) && !isInFlightToolBridgePath(r.URL.Path)
}

func (g *Gateway) admitUpdateRequest(w http.ResponseWriter, r *http.Request) bool {
	if g.reserveUpdateRequest(r) {
		return true
	}
	writeJSONError(w, http.StatusServiceUnavailable, "update in progress")
	return false
}

func (g *Gateway) reserveUpdateRequest(r *http.Request) bool {
	if !updateMutation(r) {
		return true
	}
	g.updateMu.Lock()
	defer g.updateMu.Unlock()
	if g.updateDraining {
		return false
	}
	g.updateMutations++
	return true
}

func (g *Gateway) finishUpdateRequest() {
	g.updateMu.Lock()
	g.updateMutations--
	g.updateMu.Unlock()
}

func (g *Gateway) rememberUpdateDirectory(r *http.Request) {
	if g.updateDirectories == nil {
		g.updateDirectories = make(map[string]bool)
	}
	dir, present, err := directoryQuery(r.URL.RawQuery)
	if err != nil {
		return
	}
	header := r.Header.Get(sessionDirectoryHeader)
	if present && header != "" && !sameDirectory(dir, header) {
		return
	}
	if !present {
		dir = header
	}
	if directorySelectorValid(dir) {
		g.updateDirectories[filepath.Clean(dir)] = true
	}
}

func (g *Gateway) observeUpdateDirectory(r *http.Request) {
	g.updateMu.Lock()
	g.rememberUpdateDirectory(r)
	g.updateMu.Unlock()
}

func (g *Gateway) updateLocallyIdle() bool {
	if g.status == nil {
		return false
	}
	st := g.status.Snapshot()
	return st.Available && st.Running == 0 && st.PendingApprovals == 0 &&
		(g.runner == nil || g.runner.ActiveProcessCount() == 0) &&
		g.InflightBridgeCallCount() == 0
}

func (g *Gateway) isAnySessionBusy() bool {
	if g.runner != nil && g.runner.ActiveProcessCount() > 0 {
		return true
	}
	if g.status != nil {
		st := g.status.Snapshot()
		if st.Running > 0 || st.PendingApprovals > 0 {
			return true
		}
	}
	if !g.openCode.Available() {
		return false
	}
	g.updateMu.Lock()
	dirs := make([]string, 0, len(g.updateDirectories)+1)
	if strings.TrimSpace(g.rootDir) != "" {
		dirs = append(dirs, filepath.Clean(g.rootDir))
	}
	for dir := range g.updateDirectories {
		if dir != "" && dir != filepath.Clean(g.rootDir) {
			dirs = append(dirs, dir)
		}
	}
	g.updateMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	for _, dir := range dirs {
		if updateDirectoryGone(dir) {
			continue
		}
		if g.openCodeDirectoryHasActiveSession(ctx, dir) {
			return true
		}
	}
	return false
}

func (g *Gateway) openCodeDirectoryHasActiveSession(ctx context.Context, dir string) bool {
	statuses, ok := g.openCodeSessionStatuses(ctx, dir)
	if !ok {
		return false
	}
	for _, status := range statuses {
		if status.Type != "" && status.Type != "idle" {
			return true
		}
	}
	return false
}

// openCodeSessionStatuses reads the engine's per-session busy states for dir.
func (g *Gateway) openCodeSessionStatuses(ctx context.Context, dir string) (map[string]struct {
	Type string `json:"type"`
}, bool) {
	const maxBody = 1 << 20
	status, body, err := g.openCode.Raw(ctx, http.MethodGet, "/session/status", url.Values{"directory": {dir}}, nil)
	if err != nil || status != http.StatusOK || len(body) > maxBody {
		return nil, false
	}
	var statuses map[string]struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(body, &statuses) != nil || statuses == nil {
		return nil, false
	}
	return statuses, true
}

var updateStatusTimeout = 10 * time.Second

// BeginUpdate closes mutation admission before consulting authoritative runtime
// state. Repeated calls revalidate, preserving an already-held drain on failure.
func (g *Gateway) BeginUpdate() bool {
	g.updateCheckMu.Lock()
	defer g.updateCheckMu.Unlock()
	g.updateMu.Lock()
	wasDraining := g.updateDraining
	if g.updateMutations != 0 || !g.updateLocallyIdle() {
		g.updateMu.Unlock()
		return false
	}
	g.updateDraining = true
	if !g.openCode.Available() {
		g.updateMu.Unlock()
		return true
	}
	g.updateMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), updateStatusTimeout)
	defer cancel()
	ok := false
	defer func() {
		if !ok && !wasDraining {
			g.updateMu.Lock()
			g.updateDraining = false
			g.updateMu.Unlock()
		}
	}()

	roots := []string{g.rootDir}
	if g.workspaces != nil {
		for _, ws := range g.workspaces.List() {
			for _, folder := range ws.Folders {
				roots = append(roots, folder.Path)
			}
		}
	}
	if g.worktrees != nil {
		var err error
		roots, err = g.worktrees.UpdateDirectories(roots)
		if err != nil {
			return false
		}
	}
	checked := make(map[string]bool)
	for {
		g.updateMu.Lock()
		for dir := range g.updateDirectories {
			if updateDirectoryGone(dir) {
				delete(g.updateDirectories, dir)
				continue
			}
			roots = append(roots, dir)
		}
		g.updateMu.Unlock()
		var batch []string
		for _, dir := range roots {
			if dir == "" || checked[dir] {
				continue
			}
			if updateDirectoryGone(dir) {
				checked[dir] = true
				continue
			}
			checked[dir] = true
			batch = append(batch, dir)
		}
		if !g.updateDirectoriesIdleBatch(ctx, batch) {
			return false
		}
		g.updateMu.Lock()
		complete := true
		for dir := range g.updateDirectories {
			if !checked[dir] {
				complete = false
				break
			}
		}
		if complete {
			ok = len(checked) > 0 && ctx.Err() == nil && g.updateMutations == 0 && g.updateLocallyIdle()
		}
		g.updateMu.Unlock()
		if complete || ctx.Err() != nil {
			return ok
		}
	}
}

// BeginUpdateForced closes mutation admission even when agent sessions are
// still running. The caller must have confirmed the interruption with the user.
// Existing in-flight mutations may finish, but new mutations are rejected.
func (g *Gateway) BeginUpdateForced() bool {
	g.updateCheckMu.Lock()
	defer g.updateCheckMu.Unlock()
	g.updateMu.Lock()
	g.updateDraining = true
	g.updateMu.Unlock()
	return true
}

func updateDirectoryGone(dir string) bool {
	info, err := os.Stat(dir)
	return os.IsNotExist(err) || (err == nil && !info.IsDir())
}

func (g *Gateway) updateDirectoryIdle(ctx context.Context, dir string) bool {
	statuses, ok := g.openCodeSessionStatuses(ctx, dir)
	if !ok {
		return false
	}
	for _, status := range statuses {
		if status.Type != "idle" {
			return false
		}
	}
	return true
}

func (g *Gateway) updateDirectoriesIdleBatch(ctx context.Context, dirs []string) bool {
	if len(dirs) == 0 {
		return true
	}
	if len(dirs) == 1 {
		dir := dirs[0]
		return g.updateDirectoryIdle(ctx, dir) || updateDirectoryGone(dir)
	}
	batchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	const maxConcurrent = 8
	sem := make(chan struct{}, maxConcurrent)
	var wg sync.WaitGroup
	var failed atomic.Bool

	for _, dir := range dirs {
		if failed.Load() {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(d string) {
			defer wg.Done()
			defer func() { <-sem }()
			if failed.Load() {
				return
			}
			if !g.updateDirectoryIdle(batchCtx, d) && !updateDirectoryGone(d) {
				failed.Store(true)
				cancel()
			}
		}(dir)
	}
	wg.Wait()
	return !failed.Load()
}

func (g *Gateway) ReleaseUpdate() {
	g.updateCheckMu.Lock()
	defer g.updateCheckMu.Unlock()
	g.updateMu.Lock()
	g.updateDraining = false
	g.updateMu.Unlock()
}

func (g *Gateway) UpdateDraining() bool {
	g.updateMu.Lock()
	defer g.updateMu.Unlock()
	return g.updateDraining
}

// RestartDrainTimeout returns the configured graceful drain window for
// in-flight MCP/tool calls before shutdown or restart (default 20s, overridable
// via HOXI_RESTART_DRAIN_TIMEOUT_SEC in [1, 60] seconds).
func (g *Gateway) RestartDrainTimeout() time.Duration {
	if g != nil {
		g.updateMu.Lock()
		custom := g.drainTimeout
		g.updateMu.Unlock()
		if custom > 0 {
			return custom
		}
	}
	if raw := strings.TrimSpace(os.Getenv("HOXI_RESTART_DRAIN_TIMEOUT_SEC")); raw != "" {
		if sec, err := strconv.Atoi(raw); err == nil && sec > 0 {
			if sec > 60 {
				sec = 60
			}
			return time.Duration(sec) * time.Second
		}
	}
	return defaultRestartDrainTimeout
}

// RestartDrainBudget returns the total context timeout budget for
// PrepareForRestart (drain window + 5s for checkpoint persistence and teardown).
func (g *Gateway) RestartDrainBudget() time.Duration {
	return g.RestartDrainTimeout() + 5*time.Second
}

// SetRestartDrainTimeout overrides the graceful drain window (primarily for tests).
func (g *Gateway) SetRestartDrainTimeout(d time.Duration) {
	if g == nil {
		return
	}
	g.updateMu.Lock()
	g.drainTimeout = d
	g.updateMu.Unlock()
}

// InflightBridgeToolCalls returns all currently active tool/MCP calls across
// built-in MCP bridges and attached host extensions.
func (g *Gateway) InflightBridgeToolCalls() []InflightBridgeCall {
	if g == nil {
		return nil
	}
	out := g.browserMCP.activeCalls()
	out = append(out, g.computerMCP.activeCalls()...)
	out = append(out, g.workflowMCP.activeCalls()...)
	out = append(out, g.mediaMCP.activeCalls()...)
	for _, ext := range g.extensions {
		if drainExt, ok := ext.(RestartDrainExtension); ok {
			out = append(out, drainExt.InflightToolCalls()...)
		}
	}
	return out
}

// InflightBridgeCallCount returns the number of active MCP/tool bridge calls.
func (g *Gateway) InflightBridgeCallCount() int {
	return len(g.InflightBridgeToolCalls())
}

// WaitBridgeCallsDrained waits up to maxWait for all in-flight MCP/tool bridge
// calls (remote/local Work MCP, browser MCP) to finish cleanly.
func (g *Gateway) WaitBridgeCallsDrained(ctx context.Context, maxWait time.Duration) bool {
	if g == nil {
		return true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.Now().Add(maxWait)
	if maxWait > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	rem := func() time.Duration {
		if maxWait <= 0 {
			return 0
		}
		d := time.Until(deadline)
		if d < 0 {
			return 0
		}
		return d
	}
	if !g.browserMCP.waitDrained(ctx, rem()) {
		return false
	}
	if !g.computerMCP.waitDrained(ctx, rem()) {
		return false
	}
	if !g.workflowMCP.waitDrained(ctx, rem()) {
		return false
	}
	if !g.mediaMCP.waitDrained(ctx, rem()) {
		return false
	}
	for _, ext := range g.extensions {
		if drainExt, ok := ext.(RestartDrainExtension); ok {
			if !drainExt.WaitToolCallsDrained(ctx, rem()) {
				return false
			}
		}
	}
	return g.InflightBridgeCallCount() == 0
}

// PrepareForRestart drains in-flight MCP/tool bridge calls and fast runner tool
// steps up to RestartDrainTimeout, then checkpoints active schedules, convoy
// plans, and conversation turns (including any remaining interrupted tool calls)
// so the next Hoxi launch resumes smoothly. Safe to invoke from both the
// self-updater and host shutdown.
func (g *Gateway) PrepareForRestart(ctx context.Context) {
	if g == nil {
		return
	}
	g.restartOnce.Do(func() {
		if ctx == nil {
			ctx = context.Background()
		}
		// Reject new external mutations while allowing already-active tool bridges to finish.
		g.updateMu.Lock()
		g.updateDraining = true
		g.updateMu.Unlock()

		drainWindow := g.RestartDrainTimeout()
		drainDeadline := time.Now().Add(drainWindow)
		drainCtx, drainCancel := context.WithDeadline(ctx, drainDeadline)

		// Drain MCP/tool bridge calls first (and wait concurrently for runner steps)
		// so remote writes receive their response before any subprocess is stopped.
		g.WaitBridgeCallsDrained(drainCtx, time.Until(drainDeadline))
		if g.runner != nil {
			if rem := time.Until(drainDeadline); rem > 0 {
				g.runner.WaitForToolStepDrain(drainCtx, rem)
			}
			// Re-check bridge calls in case a new call started right as the runner flushed.
			if rem := time.Until(drainDeadline); rem > 0 && g.InflightBridgeCallCount() > 0 {
				g.WaitBridgeCallsDrained(drainCtx, rem)
			}
		}
		drainCancel()

		// Snapshot any MCP/tool bridge calls that are STILL in flight after the
		// drain window so they are persisted into the session recovery prompt.
		remainingBySession := make(map[string][]runner.InterruptedToolCall)
		for _, call := range g.InflightBridgeToolCalls() {
			sid := strings.TrimSpace(call.SessionID)
			if sid == "" {
				continue
			}
			remainingBySession[sid] = append(remainingBySession[sid], runner.InterruptedToolCall{
				Tool:      call.ToolName,
				CallID:    call.CallID,
				Server:    call.ServerID,
				Uncertain: true,
			})
		}

		if g.scheduler != nil {
			g.scheduler.PrepareForRestart(ctx)
		}
		if g.orchestration != nil {
			g.orchestration.PrepareForRestart()
		}
		if g.runner != nil {
			drainedCtx, cancelDrained := context.WithCancel(ctx)
			cancelDrained()
			var resumableBySession map[string][]string
			if st := g.DurableWorkflowStore(); st != nil {
				resumableBySession = st.ResumableRunIDsBySession()
			}
			g.runner.PrepareForRestartWithRecovery(drainedCtx, remainingBySession, resumableBySession)
		}
	})
}

// ResumeAfterRestart resumes any conversation turns and convoy plans that were
// checkpointed during a graceful update or restart.
func (g *Gateway) ResumeAfterRestart(ctx context.Context) {
	if g == nil {
		return
	}
	g.RecoverDurableWorkflows(ctx)
	if g.runner != nil {
		g.runner.ResumeInterruptedTurns(ctx)
	}
	if g.orchestration != nil {
		g.orchestration.ResumeAfterRestart(ctx)
	}
}
