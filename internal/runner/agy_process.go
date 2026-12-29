package runner

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hoxiai/hoxi/internal/runner/turnstream"
	"github.com/hoxiai/hoxi/internal/subproc"
)

type activeProcess struct {
	cliMessageID     string
	cliRequestID     string
	hookObserved     atomic.Bool
	browserMCPSeen   atomic.Bool    // Prevent CLI prompt replay without claiming an agy hook ran.
	computerMCPSeen  atomic.Bool    // Same for non-hook CLI calls via hoxi-computer MCP.
	agyHookDecisions map[int]string // stepIdx -> last parent PreToolUse decision (bounded; released with activeProcess)
	sessionID        string
	runtime          string
	cmd              *exec.Cmd
	stdin            io.WriteCloser
	done             chan struct{}
	abortCh          chan struct{}
	aborted          bool
	steered          bool
	restarting       bool
	retrying         bool
	idleCh           chan struct{}
	cancel           func()
	steerQueue       *nativeSteerQueue
	mu               sync.Mutex
	stall            stallState
	toolFails        toolFailureStreak
	reasoningLoop    openCodeReasoningGuard
	pendingErr       *SSEEvent
	openCodeRec      SessionRecord
	// Owned by the live turn under Service.mu, never persisted in a transcript.
	compactionRequest int
	// openCodeChildren holds the OpenCode subagent session IDs spawned by
	// this turn, so their activity counts toward the parent's watchdog.
	openCodeChildren syncMap[string, bool]
	fileURLs         syncMap[string, string]
	subagentLookup   func(runtimeAgentID, toolCallID string) string
}

func (ap *activeProcess) setSubagentLookup(fn func(runtimeAgentID, toolCallID string) string) {
	if ap == nil {
		return
	}
	ap.mu.Lock()
	ap.subagentLookup = fn
	ap.mu.Unlock()
}

func (ap *activeProcess) lookupSubagentSessionID(runtimeAgentID, toolCallID string) string {
	if ap == nil {
		return ""
	}
	ap.mu.Lock()
	fn := ap.subagentLookup
	ap.mu.Unlock()
	if fn == nil {
		return ""
	}
	return fn(runtimeAgentID, toolCallID)
}

func (ap *activeProcess) recordAgyHookDecision(stepIdx int, decision string) {
	if ap == nil {
		return
	}
	ap.hookObserved.Store(true)
	dec := strings.TrimSpace(decision)
	if stepIdx < 0 || dec == "" {
		return
	}
	ap.mu.Lock()
	if ap.agyHookDecisions == nil {
		ap.agyHookDecisions = make(map[int]string)
	}
	if len(ap.agyHookDecisions) < 256 || ap.agyHookDecisions[stepIdx] != "" {
		ap.agyHookDecisions[stepIdx] = dec
	}
	ap.mu.Unlock()
}

func (ap *activeProcess) agyHookObservation(stepIdx int) turnstream.AgyHookObservation {
	if ap == nil {
		return turnstream.AgyHookObservation{}
	}
	obs := turnstream.AgyHookObservation{
		TurnObserved: ap.hookObserved.Load(),
	}
	if stepIdx >= 0 {
		ap.mu.Lock()
		if dec, ok := ap.agyHookDecisions[stepIdx]; ok {
			obs.StepObserved = true
			obs.StepDecision = dec
		}
		ap.mu.Unlock()
	}
	return obs
}

func (s *Service) recordParentAgyHookDecision(cred hookCredential, stepIdx int, decision string) {
	if s == nil || cred.sessionID == "" || cred.messageID == "" {
		return
	}
	s.mu.Lock()
	ap := s.procs[cred.sessionID]
	s.mu.Unlock()
	if ap != nil && ap.cliMessageID == cred.messageID {
		ap.recordAgyHookDecision(stepIdx, decision)
	}
}

func (ap *activeProcess) setOpenCodeRecord(rec SessionRecord) {
	if ap == nil {
		return
	}
	ap.mu.Lock()
	ap.openCodeRec = rec
	ap.mu.Unlock()
}

func (ap *activeProcess) openCodeRecord() SessionRecord {
	if ap == nil {
		return SessionRecord{}
	}
	ap.mu.Lock()
	rec := ap.openCodeRec
	ap.mu.Unlock()
	return rec
}

var abortInterruptGrace = 2 * time.Second

func (ap *activeProcess) Abort() {
	ap.beginAbort()
	ap.terminateProcess()
}

// beginAbort marks the turn aborted, closes any native steer queue so racing
// steer commits roll back instead of acknowledging a doomed turn, closes
// abortCh, and cancels the turn context without blocking on OS subprocess exit.
func (ap *activeProcess) beginAbort() {
	ap.mu.Lock()
	alreadyAborted := ap.aborted
	ap.aborted = true
	abortCh := ap.abortCh
	cancel := ap.cancel
	steerQ := ap.steerQueue
	ap.mu.Unlock()
	steerQ.CloseAndClear()
	if !alreadyAborted && abortCh != nil {
		close(abortCh)
	}
	if cancel != nil {
		cancel()
	}
}

func (ap *activeProcess) terminateProcess() {
	ap.mu.Lock()
	var proc *os.Process
	if ap.cmd != nil {
		proc = ap.cmd.Process
	}
	stdin := ap.stdin
	ap.mu.Unlock()

	if stdin != nil {
		_ = stdin.Close()
	}
	if proc == nil {
		return
	}
	// Stop means the whole turn: whatever survives the interrupt (background
	// jobs that ignore SIGINT, tool commands in their own process groups) is
	// killed with the group and the process tree captured before it.
	tree := descendantPIDs(proc.Pid)
	_ = signalProcessGroup(proc, os.Interrupt)
	select {
	case <-ap.done:
	case <-time.After(abortInterruptGrace):
		tree = append(tree, descendantPIDs(proc.Pid)...)
	}
	_ = signalProcessGroup(proc, os.Kill)
	killPIDs(tree)
}

func (ap *activeProcess) wasAborted() bool {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	return ap.aborted
}

func (ap *activeProcess) markSteered() {
	ap.mu.Lock()
	ap.steered = true
	ap.mu.Unlock()
}

func (ap *activeProcess) wasSteered() bool {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	return ap.steered
}

func (ap *activeProcess) markRestarting() {
	ap.mu.Lock()
	ap.restarting = true
	ap.mu.Unlock()
}

func (ap *activeProcess) wasRestarting() bool {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	return ap.restarting
}

func (ap *activeProcess) notifyIdle() {
	if ap.idleCh == nil {
		return
	}
	select {
	case ap.idleCh <- struct{}{}:
	default:
	}
}

func (ap *activeProcess) setPendingError(evt SSEEvent) {
	ap.mu.Lock()
	ap.pendingErr = &evt
	ap.mu.Unlock()
}

func (ap *activeProcess) hasPendingError() bool {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	return ap.pendingErr != nil
}

func (ap *activeProcess) takePendingError() (SSEEvent, bool) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if ap.pendingErr == nil {
		return SSEEvent{}, false
	}
	evt := *ap.pendingErr
	ap.pendingErr = nil
	return evt, true
}

func (s *Service) releaseActiveProcess(sessionID string, ap *activeProcess) {
	s.mu.Lock()
	stillActive := false
	if s.procs[sessionID] == ap {
		delete(s.procs, sessionID)
	} else if s.procs[sessionID] != nil {
		stillActive = true
	}
	s.mu.Unlock()
	if !stillActive && (ap == nil || (!ap.wasSteered() && !ap.wasRestarting())) {
		rootID := s.rootLeaseOwner(sessionID)
		if s.fileCoord != nil {
			s.fileCoord.ReleaseTurn(rootID)
		}
		s.releaseSubagentLeasesForRoot(rootID)
		deletePrefixedKeys(&s.stoppedTools, []string{sessionID + "\x00"})
	}
	if s.status != nil {
		if ap == nil || !ap.wasSteered() {
			s.status.SetSessionBusy(sessionID, false)
		}
		if ap != nil {
			ap.openCodeChildren.Range(func(childID string, _ bool) bool {
				s.status.SetSessionBusy(childID, false)
				return true
			})
		}
	}
}

func readStreamLines(r io.Reader, onLine func(string)) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		onLine(subproc.DecodeOutputBytes(scanner.Bytes()))
	}
}
