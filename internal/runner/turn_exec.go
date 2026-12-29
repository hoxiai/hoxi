package runner

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/runner/turnstream"
	"github.com/hoxiai/hoxi/internal/subproc"
)

func unwrapTurnCommand(binPath string, args, procEnv []string) (string, []string) {
	if runtime.GOOS != "windows" {
		return binPath, args
	}
	nodeExe, prefixArgs, ok := agentcli.ResolveWindowsNodeShim(binPath, procEnv)
	if !ok {
		return binPath, args
	}
	merged := make([]string, 0, len(prefixArgs)+len(args))
	merged = append(merged, prefixArgs...)
	merged = append(merged, args...)
	return nodeExe, merged
}

// Subagents run silently for minutes; their transcripts are checked at this
// pace so the running task card keeps showing progress.
const subagentPollInterval = 3 * time.Second

// orphanDrainGrace is how long stdout/stderr may stay open after the CLI
// exits before leftover holders are treated as orphans.
var orphanDrainGrace = 2 * time.Second

// Allocate the caller-owned output pipe before StdinPipe so every failure
// before Start has a matching close, both at first launch and on retries.
func startCLIProcess(cmd *exec.Cmd, stderr *bytes.Buffer) (io.WriteCloser, *os.File, error) {
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	defer stdoutW.Close()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = stdoutR.Close()
		return nil, nil, err
	}
	// Wait must return even if an orphaned grandchild holds the write end.
	cmd.Stdout, cmd.Stderr = stdoutW, stderr
	cmd.WaitDelay = orphanDrainGrace
	setProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdoutR.Close()
		return nil, nil, err
	}
	return stdin, stdoutR, nil
}

func (s *Service) startTurnProcess(
	rec SessionRecord,
	binPath, mode, modelID, effort, promptText string,
	userInfo MessageInfo,
	storedParts []MessagePart,
	deliveryParts []MessagePart,
	asstMsgID string,
) error {
	return s.startTurnProcessWithMode(rec, binPath, mode, modelID, effort, promptText, userInfo, storedParts, deliveryParts, asstMsgID, true, "")
}

func (s *Service) startTurnProcessWithMode(
	rec SessionRecord,
	binPath, mode, modelID, effort, promptText string,
	userInfo MessageInfo,
	storedParts []MessagePart,
	deliveryParts []MessagePart,
	asstMsgID string,
	emitUserTurn bool,
	requestID string,
) error {
	geminiUsesAgy := rec.Runtime == string(RuntimeGeminiCLI) &&
		(ShouldGeminiCLIUseAgy(modelID) || isAgyBinary(binPath))
	usesAgy := rec.Runtime == string(RuntimeAntigravity) || geminiUsesAgy
	ap := s.reserveCLIProcess(rec, asstMsgID, requestID)
	rawBinPath := binPath
	priorTurns := append([]MessageTurn(nil), rec.Turns...)
	initialExternalID := strings.TrimSpace(rec.ExternalID)

	fastMode := userInfo.ServiceTier == "fast"
	mcpArgs, mcpEnv, geminiMCPServers, cleanupMCP := s.prepareSessionMCPForTurnWithMode(rec, mode, asstMsgID, geminiUsesAgy)
	var claudeHookArgs []string
	var hookEnv []string
	rawRevokeHook := func() {}
	if rec.Runtime == string(RuntimeClaudeCode) {
		claudeHookArgs, hookEnv, rawRevokeHook = s.issueClaudeTurnSettings(mode, modelID, rec.ID, asstMsgID, fastMode)
	} else if rec.Runtime == string(RuntimeGeminiCLI) {
		if geminiUsesAgy {
			s.ensureAgyHookInstalled()
			hookEnv, rawRevokeHook = s.issueHookEnv(rec.ID, asstMsgID)
		} else {
			hookEnv, rawRevokeHook = s.issueGeminiHookWithMCP(mode, rec.ID, asstMsgID, geminiMCPServers)
		}
	} else if rec.Runtime == string(RuntimeAntigravity) {
		s.ensureAgyHookInstalled()
		hookEnv, rawRevokeHook = s.issueHookEnv(rec.ID, asstMsgID)
	}
	agyHookActive := usesAgy && len(hookEnv) > 0
	if len(mcpEnv) > 0 {
		hookEnv = append(hookEnv, mcpEnv...)
	}
	var revokeOnce sync.Once
	revokeHook := func() {
		revokeOnce.Do(func() {
			rawRevokeHook()
			cleanupMCP()
		})
	}

	agyOpts := AgyCLIOptions{Sandbox: true}
	if usesAgy {
		agyOpts.Sandbox = s.shouldEnableAgySandbox(rec, mode, agyHookActive)
		agyOpts.NoServer = s.shouldPassAgyNoServer(rawBinPath)
	}
	extraWorkspaceDirs := s.sessionExtraWorkspaceDirs(rec)
	codexAllowWrite := s.codexAllowsExtraWorkspaceDirWrites()
	args := buildTurnCLIArgsForSessionWithAgyConfig(
		rec.Runtime, mode, rec.ProviderID, modelID, effort, rec.ExternalID,
		geminiUsesAgy, fastMode, agyOpts, codexAllowWrite, claudeHookArgs, extraWorkspaceDirs, mcpArgs,
	)
	if base := strings.TrimSpace(s.hookBaseURL()); base != "" {
		hookEnv = append(hookEnv, "HOXI_GATEWAY_URL="+base, "HOXI_BRIDGE_URL="+base)
	}
	launchFailed := func() {
		revokeHook()
		s.releaseActiveProcess(rec.ID, ap)
		close(ap.done)
	}
	parentEnv := os.Environ()
	baseEnv, err := cliTurnEnv(rec, usesAgy, parentEnv, hookEnv)
	if err != nil {
		launchFailed()
		return err
	}
	cmd, bundle, err := s.prepareCLICommand(rec, rawBinPath, args, baseEnv, nil)
	if err != nil {
		launchFailed()
		return err
	}

	var stderrBuf bytes.Buffer
	stdinPipe, stdoutR, err := ap.startCLI(cmd, &stderrBuf)
	if err != nil {
		launchFailed()
		return err
	}
	s.markContextDelivered(rec.ID)

	resolvedAgyModel := ""
	if usesAgy {
		resolvedAgyModel = resolveAgyTargetModel(rec.Runtime, modelID, effort, geminiUsesAgy)
	}
	var attemptStartedAt atomic.Int64
	attemptStartedAt.Store(time.Now().UnixNano())

	ap.stall.touch(time.Now())
	s.beginSessionFileTurn(rec.ID)

	if s.status != nil {
		s.status.SetSessionBusy(rec.ID, true)
	}
	go s.watchStall(ap)

	tr := NewTurnTranslator(rec.ID, rec.Runtime, asstMsgID, userInfo.ID, rec.ProviderID, modelID, mode, rec.ExternalID)
	if rec.Runtime == string(RuntimeAntigravity) || geminiUsesAgy {
		tr.CheckAgyHookCurrent = func() bool {
			return AgyApprovalHookStatus().Current
		}
		tr.CheckAgyHookObservation = ap.agyHookObservation
	}
	if rec.Runtime == string(RuntimeCodex) && fastMode && turnstreamSupportsCodexFast(modelID) {
		tr.MsgInfo.ServiceTier = "fast"
	}
	tr.CreateChild = s.childSessionFactory(rec, modelID, mode)
	tr.UpdateChildExternalID = func(childID, externalID string) {
		if strings.TrimSpace(childID) == "" || strings.TrimSpace(externalID) == "" {
			return
		}
		_, _, _ = s.store.UpdateMetadata(childID, func(meta *SessionMetadata) {
			if strings.TrimSpace(meta.ExternalID) == "" {
				meta.ExternalID = strings.TrimSpace(externalID)
			}
		})
		s.transferSyntheticSubagentLease(rec.ID, childID, externalID)
	}
	tr.IsKnownPriorSubagent = func(externalID string) bool {
		_, ok := s.store.SubagentChildByExternalID(rec.ID, externalID)
		return ok
	}
	tr.LookupPriorSubagent = func(externalID string) (PriorSubagent, bool) {
		childID, ok := s.store.SubagentChildByExternalID(rec.ID, externalID)
		if !ok {
			return PriorSubagent{}, false
		}
		childRec, ok := s.store.Get(childID)
		if !ok {
			return PriorSubagent{}, false
		}
		return PriorSubagent{
			Info:          s.sessionInfo(childRec),
			LastStepIndex: maxPersistedAgyChildStep(childRec),
		}, true
	}
	ap.setSubagentLookup(tr.LookupSubagentSessionID)
	if emitUserTurn {
		s.broadcast(rec.ID, tr.InitialEvents(userInfo, storedParts)...)
	} else {
		s.broadcast(rec.ID, tr.ResumeEvents()...)
	}
	if updated, changed := s.fillDerivedSessionTitle(rec); changed {
		s.broadcast(rec.ID, SSEEvent{Type: "session.updated", Properties: map[string]interface{}{"info": updated.ToSessionInfo()}})
	}

	inputRuntime := rec.Runtime
	if geminiUsesAgy {
		inputRuntime = string(RuntimeAntigravity)
	}
	inputBytes, _ := EncodeStreamInputTurnWithParts(inputRuntime, promptText, deliveryParts)
	if !ap.wasAborted() {
		_, _ = stdinPipe.Write(inputBytes)
	}
	_ = stdinPipe.Close()

	go func() {
		var terminalEvts []SSEEvent
		replaySafe := emitUserTurn && !rec.Subagent
		hasToolActivity := func() bool {
			return ap.hookObserved.Load() || ap.browserMCPSeen.Load() || ap.computerMCPSeen.Load() || tr.HasToolParts()
		}
		defer func() {
			for _, id := range tr.ChildSessionIDs() {
				s.setChildBusy(id, false)
				s.doomLoop.resetTurn(doomLoopScopedKey(rec.ID, id))
				s.doomLoop.resetTurn(id)
			}
			revokeHook()
			s.finishTurnApprovals(rec.ID, "the CLI process exited")
			if !ap.wasRestarting() {
				s.clearInflightTurnForUserMsg(rec.ID, userInfo.ID)
			}
			s.syncSessionMemoryFile(rec.ID)
			s.store.FlushSession(rec.ID)
			annotateCLIError(terminalEvts, requestID, replaySafe && !ap.wasAborted() && tr.IsTurnFinished() && tr.MsgInfo.Finish == "error" && !tr.HasParts() && !hasToolActivity())
			s.releaseActiveProcess(rec.ID, ap)
			if len(terminalEvts) > 0 && !ap.wasSteered() && !ap.wasRestarting() {
				s.broadcastRouted(rec.ID, terminalEvts)
			}
			s.clearSessionQuestionState(rec.ID)
			close(ap.done)
		}()

		// emitMu keeps translate+broadcast atomic so a poll snapshot can never
		// land after (and overwrite) a newer stdout snapshot of the same part.
		var emitMu sync.Mutex
		stopPoll := make(chan struct{})
		pollDone := make(chan struct{})
		go func() {
			defer close(pollDone)
			ticker := time.NewTicker(subagentPollInterval)
			defer ticker.Stop()
			for {
				select {
				case <-stopPoll:
					return
				case <-ticker.C:
					emitMu.Lock()
					if evts := tr.PollSubagentActivity(); len(evts) > 0 {
						s.noteActivity(ap)
						s.broadcastRouted(rec.ID, evts)
					}
					emitMu.Unlock()
				}
			}
		}()

		retryProcess := func(args []string, input []byte, busy bool, feed func(*os.File) <-chan struct{}) (bool, error) {
			attemptStartedAt.Store(time.Now().UnixNano())
			if usesAgy {
				fresh, proxyErr := cliTurnEnv(rec, true, parentEnv, hookEnv)
				if proxyErr != nil {
					stderrBuf.Reset()
					return false, proxyErr
				}
				baseEnv = fresh
			}
			return s.runRetrySubprocess(rec, rawBinPath, args, baseEnv, bundle, input, ap, &stderrBuf, busy, feed)
		}
		retryDelays := s.cliTurnRetryDelays()
		retryAttempt := 0
		emptyReplyAttempt := 0
		freshFallbackDone := false
		var heldFailedResultLine string
		var heldEmptyResultLine string
		canRetryGeminiWithoutResume := rec.Runtime == string(RuntimeGeminiCLI) && !usesAgy && initialExternalID != ""
		canRetryAgyWithoutResume := usesAgy && initialExternalID != ""
		permanentAgy := func(msg string) bool {
			return usesAgy && (turnstream.IsAgyRegionError(msg) || turnstream.IsAgyEffortError(msg))
		}
		isStartupRetryable := func(errText string) bool {
			return usesAgy && !freshFallbackDone && !tr.HasParts() && !permanentAgy(errText) && isAgyConversationStartError(errText)
		}
		isModelCatalogRetryable := func(errText string) bool {
			if tr.HasParts() || hasToolActivity() || permanentAgy(errText) {
				return false
			}
			return s.isAgyModelCatalogRetryable(usesAgy, resolvedAgyModel, errText, time.Since(time.Unix(0, attemptStartedAt.Load())))
		}
		maxAttemptsFor := func(errText string) int {
			limit := len(retryDelays)
			if permanentAgy(errText) {
				return 0
			}
			if isModelCatalogRetryable(errText) && limit > maxAgyModelCatalogRetries {
				limit = maxAgyModelCatalogRetries
			}
			if canRetryAgyWithoutResume && isStartupRetryable(errText) && limit > maxAgyResumeStartupRetries {
				limit = maxAgyResumeStartupRetries
			}
			return limit
		}
		canFreshRetryFor := func(errText string) bool {
			if tr.HasParts() || hasToolActivity() {
				return false
			}
			return canRetryGeminiWithoutResume || (canRetryAgyWithoutResume && isStartupRetryable(errText))
		}
		feedStdout := func(r *os.File) <-chan struct{} {
			done := make(chan struct{})
			go func() {
				defer close(done)
				readStreamLines(r, func(line string) {
					emitMu.Lock()
					defer emitMu.Unlock()
					// A stopped CLI reports its interruption as a failed result;
					// Hoxi finishes the turn itself as stopped (or stalled).
					if ap.wasAborted() && isStreamResultLine(line) {
						return
					}
					if usesAgy && !rec.Subagent && !ap.wasAborted() && ap.stall.abortError() == nil && tr.IsEmptyAgyFinalResult(line) {
						heldEmptyResultLine = line
						return
					}
					if isFailedStreamResultLine(line) && !tr.IsStaleAgyResultError(line) && !ap.wasAborted() && ap.stall.abortError() == nil {
						resErr := extractFailedStreamResultError(line, tr.LastErrorText())
						canResume := !hasToolActivity() || strings.TrimSpace(firstNonEmptyStr(tr.ExternalID(), rec.ExternalID)) != ""
						isTransient := isRetryableTurnError(resErr) || isStartupRetryable(resErr) || isModelCatalogRetryable(resErr)
						if (retryAttempt < maxAttemptsFor(resErr) && isTransient && canResume) ||
							canFreshRetryFor(resErr) {
							heldFailedResultLine = line
							return
						}
					}
					evts := tr.FeedLine(line)
					s.noteToolEvents(rec.ID, evts)
					// Only output the user can see counts as progress: CLIs keep
					// writing heartbeats (Claude Code's `tool_progress`) while a
					// tool hangs.
					if len(evts) > 0 {
						s.noteActivity(ap)
					}
					if extID := tr.ExternalID(); extID != "" && extID != rec.ExternalID {
						rec.ExternalID = extID
						_, _, _ = s.store.UpdateMetadata(rec.ID, func(sr *SessionMetadata) {
							sr.ExternalID = extID
						})
						s.updateInflightExternalID(rec.ID, extID)
					}
					var liveEvts []SSEEvent
					for _, evt := range evts {
						if evt.Type == "session.status" {
							if st, ok := parseSessionStatus(evt.Properties["status"]); ok && st.Type == "retry" {
								if retryErr, cut := shouldCutOffTurnRetry(st, time.Now()); cut {
									s.abortTurnAsync(ap, retryErr)
									continue
								}
							}
						}
						if shouldDeferCLIEvent(rec.ID, evt) {
							terminalEvts = append(terminalEvts, evt)
						} else {
							liveEvts = append(liveEvts, evt)
						}
					}
					s.broadcastRouted(rec.ID, liveEvts)
				})
			}()
			return done
		}

		readerDone := feedStdout(stdoutR)
		waitErr := cmd.Wait()
		reapOrphanedOutput(cmd.Process, stdoutR, readerDone)

		for !tr.IsTurnFinished() && !ap.wasAborted() && ap.stall.abortError() == nil {
			hasTools := hasToolActivity()
			resumeExtID := strings.TrimSpace(firstNonEmptyStr(tr.ExternalID(), rec.ExternalID))
			emptyReplyLimit := min(maxAgyEmptyReplyRetries, len(retryDelays))
			emptyReplyRetry := heldEmptyResultLine != "" && emptyReplyAttempt < emptyReplyLimit && (!hasTools || resumeExtID != "")
			if heldEmptyResultLine != "" && !emptyReplyRetry {
				break
			}

			transientErrText := ""
			if !emptyReplyRetry {
				if heldFailedResultLine != "" {
					transientErrText = extractFailedStreamResultError(heldFailedResultLine, tr.LastErrorText())
				}
				if transientErrText == "" {
					transientErrText = firstNonEmptyStr(tr.LastErrorText(), subproc.DecodeOutputBytes(stderrBuf.Bytes()))
					if transientErrText == "" && waitErr != nil {
						transientErrText = waitErr.Error()
					}
				}
			}
			startupRetry := !emptyReplyRetry && isStartupRetryable(transientErrText)
			modelCatalogRetry := !emptyReplyRetry && isModelCatalogRetryable(transientErrText)
			transientRetry := !emptyReplyRetry && retryAttempt < maxAttemptsFor(transientErrText) &&
				(isRetryableTurnError(transientErrText) || startupRetry || modelCatalogRetry) &&
				(!hasTools || resumeExtID != "")

			if emptyReplyRetry || transientRetry {
				var attemptNum int
				var delay time.Duration
				var statusMsg string
				resumePrompt := turnResumePrompt
				if emptyReplyRetry {
					emptyReplyAttempt++
					attemptNum = emptyReplyAttempt
					delay = agyStartupRetryDelay(retryDelays[emptyReplyAttempt-1])
					statusMsg = turnstream.AgyEmptyReplyRetryMessage
					resumePrompt = agyEmptyReplyResumePrompt
					heldEmptyResultLine = ""
					slog.Warn("retrying antigravity turn after empty final reply",
						"source", "runner", "sessionID", rec.ID, "providerID", rec.ProviderID, "modelID", modelID,
						"attempt", emptyReplyAttempt, "hasTools", hasTools, "hadExternalID", resumeExtID != "",
					)
				} else {
					retryAttempt++
					attemptNum = retryAttempt
					delay = retryDelays[retryAttempt-1]
					if hinted := parseTurnRetryDelay(transientErrText); hinted > delay {
						delay = hinted
					}
					if startupRetry || modelCatalogRetry {
						delay = agyStartupRetryDelay(delay)
						slog.Warn("retrying antigravity turn after startup error",
							"source", "runner", "sessionID", rec.ID, "providerID", rec.ProviderID, "modelID", modelID,
							"attempt", retryAttempt, "hadExternalID", initialExternalID != "",
							"commandSandbox", rec.CommandSandbox, "modelCatalog", modelCatalogRetry,
						)
					}
					statusMsg = transientErrText
					heldFailedResultLine = ""
				}
				terminalEvts = nil
				s.broadcastTurnRetryStatus(rec.ID, requestID, attemptNum, statusMsg, delay)
				s.noteActivity(ap)
				if !waitTurnRetryBackoff(ap, delay) {
					break
				}

				var retryArgs []string
				var retryInput []byte
				emitMu.Lock()
				if tr.HasParts() || hasTools {
					replaySafe = false
				}
				if !hasTools {
					resetEvts := tr.ResetUncommittedTurnForRetry(initialExternalID)
					rec.ExternalID = initialExternalID
					_, _, _ = s.store.UpdateMetadata(rec.ID, func(sr *SessionMetadata) {
						sr.ExternalID = initialExternalID
					})
					if len(resetEvts) > 0 {
						s.broadcastRouted(rec.ID, resetEvts)
					}
					retryArgs = buildTurnCLIArgsForSessionWithAgyConfig(
						rec.Runtime, mode, rec.ProviderID, modelID, effort, initialExternalID,
						geminiUsesAgy, fastMode, agyOpts, codexAllowWrite, claudeHookArgs, extraWorkspaceDirs, mcpArgs,
					)
					retryInput = inputBytes
				} else {
					settleEvts := tr.PrepareForResumeRetry(time.Now().UnixMilli())
					rec.ExternalID = resumeExtID
					_, _, _ = s.store.UpdateMetadata(rec.ID, func(sr *SessionMetadata) {
						sr.ExternalID = resumeExtID
					})
					if len(settleEvts) > 0 {
						s.broadcastRouted(rec.ID, settleEvts)
					}
					retryArgs = buildTurnCLIArgsForSessionWithAgyConfig(
						rec.Runtime, mode, rec.ProviderID, modelID, effort, resumeExtID,
						geminiUsesAgy, fastMode, agyOpts, codexAllowWrite, claudeHookArgs, extraWorkspaceDirs, mcpArgs,
					)
					retryInput, _ = EncodeStreamInputTurnWithParts(inputRuntime, resumePrompt, nil)
				}
				emitMu.Unlock()

				started, retryWaitErr := retryProcess(retryArgs, retryInput, true, feedStdout)
				waitErr = retryWaitErr
				if !started {
					break
				}
				continue
			}

			if canFreshRetryFor(transientErrText) {
				agyFreshFallback := canRetryAgyWithoutResume && !canRetryGeminiWithoutResume
				canRetryGeminiWithoutResume = false
				canRetryAgyWithoutResume = false
				freshFallbackDone = true
				if agyFreshFallback {
					retryAttempt = len(retryDelays)
				} else {
					initialExternalID = ""
				}
				heldFailedResultLine = ""
				rec.ExternalID = ""
				if !agyFreshFallback {
					_, _, _ = s.store.UpdateMetadata(rec.ID, func(sr *SessionMetadata) {
						sr.ExternalID = ""
					})
				}
				if usesAgy && startupRetry {
					slog.Warn("falling back to fresh antigravity conversation after empty conversation id",
						"source", "runner",
						"sessionID", rec.ID,
						"providerID", rec.ProviderID,
						"modelID", modelID,
						"commandSandbox", rec.CommandSandbox,
					)
				}
				emitMu.Lock()
				tr.ResetForFreshRetry()
				emitMu.Unlock()
				terminalEvts = nil

				histRec := rec
				histRec.ExternalID = ""
				histRec.ContextPending = len(priorTurns) > 0
				histRec.ContextTurnCount = len(priorTurns)
				histRec.Turns = priorTurns
				retryPrompt := promptText
				sysPrefix := ""
				if !strings.Contains(retryPrompt, commandExecutionGuidance) {
					if sys := s.fallbackCLISystemForFreshRetryWithModel(rec.ID, rec.Runtime, modelID, retryPrompt); sys != "" {
						sysPrefix = sys + "\n\n"
					}
				}
				ctxPrefix := runtimeMemoryContext(histRec) + runtimeContext(histRec)
				if !strings.Contains(promptText, "Continue the existing conversation") {
					retryPrompt = ctxPrefix + sysPrefix + promptText
				} else if sysPrefix != "" {
					retryPrompt = sysPrefix + promptText
				}
				retryInput, _ := EncodeStreamInputTurnWithParts(inputRuntime, retryPrompt, deliveryParts)
				retryArgs := buildTurnCLIArgsForSessionWithAgyConfig(
					rec.Runtime, mode, rec.ProviderID, modelID, effort, "",
					geminiUsesAgy, fastMode, agyOpts, codexAllowWrite, claudeHookArgs, extraWorkspaceDirs, mcpArgs,
				)
				started, retryWaitErr := retryProcess(retryArgs, retryInput, false, feedStdout)
				waitErr = retryWaitErr
				if started {
					if caller, ok := s.cliSystemDelivered.Load(rec.ID + "\x00" + rec.Runtime); ok {
						s.recordCLISystemDeliveredWithReset(rec.ID, rec.Runtime, caller, true)
					}
					if agyFreshFallback && tr.IsTurnFinished() && tr.MsgInfo.Error == nil && strings.TrimSpace(tr.ExternalID()) == "" {
						_, _, _ = s.store.UpdateMetadata(rec.ID, func(sr *SessionMetadata) {
							sr.ExternalID = ""
						})
					}
					continue
				}
			}
			break
		}

		if !tr.IsTurnFinished() && heldEmptyResultLine != "" && !ap.wasAborted() && ap.stall.abortError() == nil {
			emitMu.Lock()
			evts := tr.FinishEmptyAgyResult(heldEmptyResultLine, emptyReplyAttempt > 0)
			s.noteToolEvents(rec.ID, evts)
			s.routeCLIEvents(rec.ID, evts, &terminalEvts)
			emitMu.Unlock()
		}

		if !tr.IsTurnFinished() && heldFailedResultLine != "" && !ap.wasAborted() && ap.stall.abortError() == nil {
			emitMu.Lock()
			evts := tr.FeedLine(heldFailedResultLine)
			s.noteToolEvents(rec.ID, evts)
			s.routeCLIEvents(rec.ID, evts, &terminalEvts)
			emitMu.Unlock()
		}

		close(stopPoll)
		<-pollDone
		if !tr.IsTurnFinished() {
			nowMs := time.Now().UnixMilli()
			stallErr := ap.stall.abortError()
			userCancelled := ap.wasAborted() && stallErr == nil
			s.broadcastRouted(rec.ID, tr.AbandonTurn(nowMs))
			s.settleSessionInFlightParts(rec.ID, nowMs, userCancelled)
			if userCancelled {
				tr.MsgInfo.Time.Completed = nowMs
				tr.MsgInfo.Finish = "aborted"
				s.broadcast(rec.ID, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": tr.MsgInfo}})
				terminalEvts = append(terminalEvts, SSEEvent{Type: "session.status", Properties: map[string]interface{}{"sessionID": rec.ID, "status": SessionStatus{Type: "idle"}}})
				return
			}
			errText := strings.TrimSpace(subproc.DecodeOutputBytes(stderrBuf.Bytes()))
			if errText == "" && waitErr != nil {
				errText = waitErr.Error()
			}
			if errText == "" {
				errText = "CLI process exited unexpectedly without a result event"
			}
			msgErr := newClassifiedMessageError("RunnerProcessError", errText, 0)
			if usesAgy {
				msgErr = turnstream.NewAgyMessageError("RunnerProcessError", errText)
				if blocked := agyLaunchError(waitErr); blocked != nil {
					msgErr = blocked
				}
			}
			if stallErr != nil {
				msgErr = stallErr
			}
			tr.MsgInfo.Time.Completed = nowMs
			tr.MsgInfo.Error = msgErr
			tr.MsgInfo.Finish = "error"
			s.broadcast(rec.ID, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": tr.MsgInfo}})
			terminalEvts = append(terminalEvts,
				SSEEvent{Type: "session.error", Properties: map[string]interface{}{"sessionID": rec.ID, "error": msgErr}},
				SSEEvent{Type: "session.status", Properties: map[string]interface{}{"sessionID": rec.ID, "status": SessionStatus{Type: "idle"}}},
			)
		} else if tr.MsgInfo.Finish == "aborted" && tr.MsgInfo.Error == nil {
			nowMs := time.Now().UnixMilli()
			stallErr := ap.stall.abortError()
			s.settleSessionInFlightParts(rec.ID, nowMs, ap.wasAborted() && stallErr == nil)
			if !ap.wasAborted() || stallErr != nil {
				msgErr := stallErr
				if msgErr == nil {
					errText := strings.TrimSpace(subproc.DecodeOutputBytes(stderrBuf.Bytes()))
					if errText == "" && waitErr != nil {
						errText = waitErr.Error()
					}
					if errText == "" {
						errText = "CLI process was interrupted unexpectedly"
					}
					if usesAgy {
						msgErr = turnstream.NewAgyMessageError("RunnerProcessError", errText)
					} else {
						msgErr = newClassifiedMessageError("RunnerProcessError", errText, 0)
					}
				}
				tr.MsgInfo.Time.Completed = nowMs
				tr.MsgInfo.Error = msgErr
				tr.MsgInfo.Finish = "error"
				s.broadcast(rec.ID, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": tr.MsgInfo}})
				terminalEvts = []SSEEvent{
					{Type: "session.error", Properties: map[string]interface{}{"sessionID": rec.ID, "error": msgErr}},
					{Type: "session.status", Properties: map[string]interface{}{"sessionID": rec.ID, "status": SessionStatus{Type: "idle"}}},
				}
			}
		}
	}()

	return nil
}

// reapOrphanedOutput runs once the CLI has exited. A reader still blocked
// after the grace period means a grandchild (dev server, watch-mode test,
// `tail -f`) inherited stdout and would keep the turn busy forever: its group
// is killed, and the pipe is closed as a last resort for setsid escapees.
// Background jobs that redirected their output elsewhere are left running.
func reapOrphanedOutput(proc *os.Process, stdout *os.File, readerDone <-chan struct{}) {
	defer stdout.Close()
	select {
	case <-readerDone:
		return
	case <-time.After(orphanDrainGrace):
	}
	_ = signalProcessGroup(proc, os.Kill)
	select {
	case <-readerDone:
	case <-time.After(orphanDrainGrace):
		_ = stdout.Close()
		<-readerDone
	}
}

func (s *Service) abortActiveProcess(sessionID string) {
	s.mu.Lock()
	ap := s.procs[sessionID]
	s.mu.Unlock()
	if ap != nil {
		ap.beginAbort()
	}
	s.cancelSessionApprovals(sessionID, "the session was stopped")
	if ap != nil {
		s.broadcastPendingSteerIfNeeded(sessionID, ap.steerQueue)
		ap.terminateProcess()
	}
	if s.status != nil && (ap == nil || !ap.wasSteered()) {
		s.status.SetSessionBusy(sessionID, false)
	}
}

func (s *Service) handleSessionAbort(w http.ResponseWriter, r *http.Request, sessionID string) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	s.AbortSession(sessionID)
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]interface{}{"error": msg})
}

func turnstreamSupportsCodexFast(modelID string) bool {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	return !strings.Contains(lower, "oss-") &&
		!strings.Contains(lower, "nano") &&
		!strings.Contains(lower, "mini")
}

func fastServiceTierValue(enabled bool) string {
	if enabled {
		return "fast"
	}
	return ""
}
