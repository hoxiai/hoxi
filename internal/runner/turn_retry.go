package runner

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"os"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

var defaultTurnRetryDelays = []time.Duration{
	2 * time.Second,
	4 * time.Second,
	8 * time.Second,
}

const (
	maxTurnRetryDelay          = 15 * time.Second
	maxTurnRetryAttempts       = 3
	maxAgyResumeStartupRetries = 2
	maxAgyEmptyReplyRetries    = 1
	agyStartupRetryMaxJitter   = 500 * time.Millisecond
	maxRetryStatusMsgRunes     = 300
	turnResumePrompt           = "Continue from where you left off."
	agyEmptyReplyResumePrompt  = "Your previous response ended without any visible reply text or tool calls. Continue from where you left off and provide your complete response."
)

func (s *Service) cliTurnRetryDelays() []time.Duration {
	if s != nil && s.turnRetryDelays != nil {
		return s.turnRetryDelays
	}
	return defaultTurnRetryDelays
}

// isRetryableTurnError reports whether a turn error message indicates a
// transient network, timeout, rate-limit, or upstream server failure that
// should be retried automatically.
func isRetryableTurnError(errText string) bool {
	return llm.IsTransientTurnError(errText)
}

// agyStartupRetryDelay adds a small bounded jitter to second-scale retry
// delays so concurrent sessions recovering from an Antigravity backend startup
// glitch do not stampede at the exact same instant, while keeping sub-second
// test delays deterministic and fast.
func agyStartupRetryDelay(base time.Duration) time.Duration {
	if base < time.Second {
		return base
	}
	jitter := time.Duration(rand.IntN(int(agyStartupRetryMaxJitter/time.Millisecond))) * time.Millisecond
	if base+jitter > maxTurnRetryDelay {
		return maxTurnRetryDelay
	}
	return base + jitter
}

func extractFailedStreamResultError(line, fallback string) string {
	var env struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
		Result  json.RawMessage `json:"result"`
	}
	if json.Unmarshal([]byte(line), &env) != nil {
		return strings.TrimSpace(fallback)
	}
	rawResult := strings.TrimSpace(string(env.Result))
	if strings.HasPrefix(rawResult, "\"") {
		var s string
		if json.Unmarshal(env.Result, &s) == nil && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	} else if strings.HasPrefix(rawResult, "{") {
		var nested struct {
			Error   json.RawMessage `json:"error"`
			Message string          `json:"message"`
		}
		if json.Unmarshal(env.Result, &nested) == nil {
			if msg := firstNonEmptyStr(geminiErrorText(nested.Error), nested.Message); msg != "" {
				return msg
			}
		}
	}
	return firstNonEmptyStr(geminiErrorText(env.Error), env.Message, fallback)
}

func summarizeTurnRetryReason(errText string) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(errText)), " ")
	if clean == "" {
		return "Transient API request failure"
	}
	runes := []rune(clean)
	if len(runes) > maxRetryStatusMsgRunes {
		return string(runes[:maxRetryStatusMsgRunes]) + "..."
	}
	return clean
}

func parseTurnRetryDelay(errText string) time.Duration {
	return llm.ParseRetryDelay(errText, time.Now(), maxTurnRetryDelay)
}

func waitTurnRetryBackoff(ap *activeProcess, delay time.Duration) bool {
	if ap == nil || ap.wasAborted() || ap.stall.abortError() != nil {
		return false
	}
	if delay <= 0 {
		return !ap.wasAborted() && ap.stall.abortError() == nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ap.abortCh:
		return false
	case <-timer.C:
		return !ap.wasAborted() && ap.stall.abortError() == nil
	}
}

func (s *Service) broadcastTurnRetryStatus(sessionID, requestID string, attempt int, message string, delay time.Duration) {
	s.broadcast(sessionID, SSEEvent{
		Type: "session.status",
		Properties: map[string]interface{}{
			"sessionID":    sessionID,
			"cliRequestId": requestID,
			"status": SessionStatus{
				Type:    "retry",
				Attempt: attempt,
				Message: summarizeTurnRetryReason(message),
				Next:    time.Now().Add(delay).UnixMilli(),
			},
		},
	})
}

func (s *Service) routeCLIEvents(sessionID string, evts []SSEEvent, terminalEvts *[]SSEEvent) {
	var liveEvts []SSEEvent
	for _, evt := range evts {
		if shouldDeferCLIEvent(sessionID, evt) {
			*terminalEvts = append(*terminalEvts, evt)
		} else {
			liveEvts = append(liveEvts, evt)
		}
	}
	s.broadcastRouted(sessionID, liveEvts)
}

func isStreamResultLine(line string) bool {
	if !strings.Contains(line, `"result"`) {
		return false
	}
	var env struct {
		Type  string `json:"type"`
		Event string `json:"event"`
	}
	return json.Unmarshal([]byte(line), &env) == nil && (env.Type == "result" || env.Event == "result")
}

func isFailedStreamResultLine(line string) bool {
	if !isStreamResultLine(line) {
		return false
	}
	var env struct {
		Status  string          `json:"status"`
		IsError bool            `json:"is_error"`
		Error   json.RawMessage `json:"error"`
		Result  json.RawMessage `json:"result"`
	}
	if json.Unmarshal([]byte(line), &env) != nil {
		return false
	}
	if env.IsError || strings.EqualFold(env.Status, "error") || strings.EqualFold(env.Status, "failed") {
		return true
	}
	if len(env.Error) > 0 && string(env.Error) != "null" && string(env.Error) != `""` {
		return true
	}
	if strings.HasPrefix(strings.TrimSpace(string(env.Result)), "{") {
		var nested struct {
			Status string          `json:"status"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(env.Result, &nested) == nil {
			if strings.EqualFold(nested.Status, "error") || strings.EqualFold(nested.Status, "failed") {
				return true
			}
			if len(nested.Error) > 0 && string(nested.Error) != "null" && string(nested.Error) != `""` {
				return true
			}
		}
	}
	return false
}

func parseSessionStatus(raw interface{}) (SessionStatus, bool) {
	switch v := raw.(type) {
	case SessionStatus:
		return v, v.Type != ""
	case *SessionStatus:
		if v == nil {
			return SessionStatus{}, false
		}
		return *v, v.Type != ""
	case map[string]interface{}:
		data, err := json.Marshal(v)
		if err != nil {
			return SessionStatus{}, false
		}
		var st SessionStatus
		if json.Unmarshal(data, &st) != nil {
			return SessionStatus{}, false
		}
		return st, st.Type != ""
	default:
		return SessionStatus{}, false
	}
}

// shouldCutOffTurnRetry reports whether a runtime `session.status` retry event
// exceeds Hoxi's retry bounds (wait > 15s, attempt > 3, or a permanent/quota
// failure) and must be aborted immediately instead of sleeping.
func shouldCutOffTurnRetry(st SessionStatus, now time.Time) (*MessageError, bool) {
	if st.Type != "retry" {
		return nil, false
	}
	var waitMs int64
	if st.Next > 0 {
		if delta := st.Next - now.UnixMilli(); delta > 0 {
			waitMs = delta
		}
	}
	msg := strings.TrimSpace(st.Message)
	if hinted := llm.ParseRetryDelay(msg, now, 0).Milliseconds(); hinted > waitMs {
		waitMs = hinted
	}
	cutOff := st.Attempt > maxTurnRetryAttempts ||
		waitMs > maxTurnRetryDelay.Milliseconds() ||
		(msg != "" && llm.IsPermanentTurnError(msg))
	if !cutOff {
		return nil, false
	}
	return buildRetryCutoffError(st, waitMs, now), true
}

func buildRetryCutoffError(st SessionStatus, waitMs int64, now time.Time) *MessageError {
	msg := boundEngineText(st.Message)
	if msg == "" {
		msg = "Model request failed after retry limit"
	}
	fault := llm.ClassifyFault("APIError", msg, 0, now)
	retryAfterMs := fault.RetryAfterMs
	if waitMs > retryAfterMs {
		retryAfterMs = min(waitMs, llm.MaxResetWait.Milliseconds())
	}
	kind := fault.Kind
	statusCode := 0
	isRetryable := fault.IsRetryable
	switch {
	case kind == llm.FaultKindPolicy:
		retryAfterMs = 0
	case retryAfterMs >= llm.QuotaResetPromoteAfter.Milliseconds():
		kind = llm.FaultKindQuota
		statusCode = 429
		isRetryable = false
	case retryAfterMs > maxTurnRetryDelay.Milliseconds() && (kind == "" || kind == llm.FaultKindServer || kind == llm.FaultKindRateLimit):
		kind = llm.FaultKindRateLimit
		statusCode = 429
		isRetryable = false
	case kind == llm.FaultKindQuota || kind == llm.FaultKindRateLimit:
		statusCode = 429
	}
	if st.Attempt > maxTurnRetryAttempts {
		isRetryable = false
	}
	return &MessageError{
		Name: "APIError",
		Data: &MessageErrorData{
			Message:      msg,
			StatusCode:   statusCode,
			IsRetryable:  isRetryable,
			Kind:         string(kind),
			RetryAfterMs: retryAfterMs,
		},
	}
}

func (s *Service) abortTurnAsync(ap *activeProcess, err *MessageError) {
	if ap == nil {
		return
	}
	ap.stall.mu.Lock()
	if ap.stall.abortErr == nil {
		ap.stall.abortErr = err
	}
	ap.stall.mu.Unlock()
	ap.notifyIdle()
	go s.abortActiveProcess(ap.sessionID)
}

func (s *Service) stampAbortedTurnErrorOnStore(sessionID string, abortErr *MessageError) {
	if s == nil || sessionID == "" || abortErr == nil {
		return
	}
	rec, ok := s.store.Get(sessionID)
	if !ok || len(rec.Turns) == 0 {
		return
	}
	last := rec.Turns[len(rec.Turns)-1].Info
	if last.Role != "assistant" {
		return
	}
	if last.Error != nil && !strings.Contains(strings.ToLower(last.Error.Name), "abort") {
		return
	}
	last.Error = abortErr
	if last.Finish == "" || last.Finish == "aborted" {
		last.Finish = "error"
	}
	if last.Time.Completed == 0 {
		last.Time.Completed = time.Now().UnixMilli()
	}
	s.broadcast(sessionID, SSEEvent{
		Type:       "message.updated",
		Properties: map[string]interface{}{"info": last},
	})
}

func resolveSlashCommandAndAgentOverrides(
	rawPrompt, worktreeDir, mode, providerID, modelID string,
) (renderedPrompt, outMode, outProviderID, outModelID string, spec llm.AgentSpec) {
	renderedPrompt = rawPrompt
	outMode = mode
	outProviderID = providerID
	outModelID = modelID

	if expanded, ok := llm.ExpandSlashCommand(rawPrompt, worktreeDir, nil); ok {
		renderedPrompt = expanded.RenderedPrompt
		if expanded.Agent != "" {
			outMode = expanded.Agent
		}
		if expanded.Model != "" {
			p, m := llm.SplitModelRef(expanded.Model)
			if m != "" {
				if p != "" {
					outProviderID = p
				}
				outModelID = m
			}
		}
	}

	_, agentMap := llm.LoadAgents(worktreeDir, nil)
	spec = agentMap[strings.ToLower(strings.TrimSpace(outMode))]
	if strings.TrimSpace(outModelID) == "" && strings.TrimSpace(spec.Model) != "" {
		if p, m := llm.SplitModelRef(spec.Model); m != "" {
			if p != "" {
				outProviderID = p
			}
			outModelID = m
		}
	}
	return renderedPrompt, outMode, outProviderID, outModelID, spec
}

func (s *Service) turnCallerSystem(rec SessionRecord, mode string, spec llm.AgentSpec, caller string, openCodeDaemonUp bool) sessionPrompt {
	result := s.sessionContextPolicy().sessionCallerSystem(rec, mode, spec.Prompt, caller)
	// Native injects the agent prompt inside RunTurn. The OpenCode daemon
	// mounts built-in primary agents via config; the standalone CLI does not.
	if rec.Runtime == string(RuntimeNative) ||
		(openCodeDaemonUp && rec.Runtime == string(RuntimeOpenCode) && spec.BuiltIn && (spec.Mode == "primary" || spec.Mode == "all")) {
		return result
	}
	if p := strings.TrimSpace(spec.Prompt); p != "" && !strings.Contains(result.text, p) {
		result.text = joinPromptSections(p, result.text)
	}
	return result
}

func isVirtualNativeProviderID(providerID string) bool {
	switch strings.ToLower(strings.TrimSpace(providerID)) {
	case "", "auto", "hoxi-auto", "hoxi-orchestrator":
		return true
	default:
		return false
	}
}

// resolveNativeTurnModel resolves virtual native selectors ("auto"/"",
// "hoxi-auto/<pool>", "hoxi-orchestrator/...") before persistence, attachment
// modality probing, history projection, and NativeEngine.RunTurn so the engine,
// timeline, subagent routing, and compaction all see the concrete model.
func (s *Service) resolveNativeTurnModel(providerID, modelID string) (turnProv, turnModel, persistProv, persistModel string) {
	prov := strings.TrimSpace(providerID)
	mdl := strings.TrimSpace(modelID)
	persistProv, persistModel = prov, mdl
	if s == nil || s.streamClient == nil || !isVirtualNativeProviderID(prov) {
		return prov, mdl, persistProv, persistModel
	}
	target := s.streamClient.ResolveStreamTarget(prov, mdl)
	if !target.HasEndpoint || strings.TrimSpace(target.ProviderID) == "" || strings.TrimSpace(target.ModelID) == "" {
		return prov, mdl, persistProv, persistModel
	}
	turnProv = strings.TrimSpace(target.ProviderID)
	turnModel = strings.TrimSpace(target.ModelID)
	if !strings.EqualFold(prov, "hoxi-auto") && !strings.EqualFold(prov, "hoxi-orchestrator") {
		persistProv, persistModel = turnProv, turnModel
	}
	return turnProv, turnModel, persistProv, persistModel
}

func (s *Service) runRetrySubprocess(
	rec SessionRecord,
	rawBinPath string,
	retryArgs []string,
	baseEnv []string,
	bundle SessionBundleSpec,
	retryInput []byte,
	ap *activeProcess,
	stderrBuf *bytes.Buffer,
	emitBusy bool,
	feedStdout func(*os.File) <-chan struct{},
) (bool, error) {
	stderrBuf.Reset()
	retryCmd, _, wrapErr := s.prepareCLICommand(rec, rawBinPath, retryArgs, baseEnv, &bundle)
	if wrapErr != nil {
		return false, wrapErr
	}
	var retryStderr bytes.Buffer
	retryStdin, retryOutR, err := ap.startCLI(retryCmd, &retryStderr)
	if err != nil {
		return false, err
	}
	s.noteActivity(ap)
	if emitBusy {
		s.broadcast(rec.ID, SSEEvent{
			Type: "session.status",
			Properties: map[string]interface{}{
				"sessionID": rec.ID,
				"status":    SessionStatus{Type: "busy"},
			},
		})
	}
	_, _ = retryStdin.Write(retryInput)
	_ = retryStdin.Close()

	retryReaderDone := feedStdout(retryOutR)
	waitErr := retryCmd.Wait()
	reapOrphanedOutput(retryCmd.Process, retryOutR, retryReaderDone)
	if retryStderr.Len() > 0 {
		*stderrBuf = retryStderr
	}
	return true, waitErr
}
