package runner

import (
	"context"
	"errors"
	"strings"
	"time"
)

// abortSettleTimeout bounds how long RunPromptAndWait waits for an aborted
// turn to wind down before returning.
const abortSettleTimeout = 10 * time.Second

// ErrSessionNotFound reports that a target Hoxi session does not exist.
var ErrSessionNotFound = errors.New("runner session not found")

// ErrTurnAborted reports that a conversation turn was aborted or stopped
// before completing normally.
var ErrTurnAborted = errors.New("runner turn aborted")

// startPrompt starts (or, for a busy OpenCode session, steers) one turn and
// returns the HTTP status that describes the outcome. directory is the
// caller's optional directory selector, checked against the session sandbox.
func (s *Service) startPrompt(ctx context.Context, sessionID, directory string, body PromptRequest) (int, error) {
	status, _, err := s.startPromptWithReceipt(ctx, sessionID, directory, body)
	return status, err
}

// WaitSessionIdle blocks until sessionID has no active turn or subagent turn.
// It returns ErrSessionNotFound if the session no longer exists, or ctx.Err()
// if cancelled while waiting.
func (s *Service) WaitSessionIdle(ctx context.Context, sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ErrSessionNotFound
	}
	waited := false
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, ok := s.store.Meta(sessionID); !ok {
			return ErrSessionNotFound
		}
		if !s.isSessionBusy(sessionID) {
			if waited {
				timer := time.NewTimer(150 * time.Millisecond)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				}
				if _, ok := s.store.Meta(sessionID); !ok {
					return ErrSessionNotFound
				}
				if s.isSessionBusy(sessionID) {
					continue
				}
			}
			return nil
		}
		waited = true
		s.mu.Lock()
		ap := s.procs[sessionID]
		s.mu.Unlock()
		timer := time.NewTimer(250 * time.Millisecond)
		if ap != nil {
			select {
			case <-ap.done:
				timer.Stop()
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		} else {
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
	}
}

// StartPromptIfIdle atomically checks that sessionID is idle under its
// per-session turn lock and dispatches req without steering or aborting an
// active user turn. Returns (false, nil) when the session is busy so the caller
// can wait for idle and retry.
func (s *Service) StartPromptIfIdle(ctx context.Context, sessionID string, req PromptRequest) (bool, error) {
	dispatched, _, err := s.StartPromptIfIdleWithReceipt(ctx, sessionID, req)
	return dispatched, err
}

// StartPromptIfIdleWithReceipt behaves like StartPromptIfIdle and also returns
// the dispatched turn's PromptReceipt (including its user MessageID).
func (s *Service) StartPromptIfIdleWithReceipt(ctx context.Context, sessionID string, req PromptRequest) (bool, PromptReceipt, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false, PromptReceipt{}, ErrSessionNotFound
	}
	unlock := s.turnMu.lock(sessionID)
	defer unlock()
	if _, ok := s.store.Meta(sessionID); !ok {
		return false, PromptReceipt{}, ErrSessionNotFound
	}
	if s.isSessionBusy(sessionID) {
		return false, PromptReceipt{}, nil
	}
	_, receipt, err := s.startPromptLocked(ctx, sessionID, "", req)
	if err != nil {
		return false, PromptReceipt{}, err
	}
	return true, receipt, nil
}

// WaitTurnOutcome blocks until the turn identified by userMsgID finishes (or
// ctx is cancelled) and returns that turn's assistant outcome without aborting
// the session when ctx cancels.
func (s *Service) WaitTurnOutcome(ctx context.Context, sessionID, userMsgID string) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	userMsgID = strings.TrimSpace(userMsgID)
	if sessionID == "" {
		return "", ErrSessionNotFound
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	outcome := func() (string, error) {
		id, _, _ := s.trackedUserMessage(sessionID, userMsgID)
		return s.turnOutcome(sessionID, id)
	}
	if userMsgID != "" {
		id, found, hasLater := s.trackedUserMessage(sessionID, userMsgID)
		if !found {
			return "", ErrSessionNotFound
		}
		if hasLater {
			return s.turnOutcome(sessionID, id)
		}
	}
	s.mu.Lock()
	ap := s.procs[sessionID]
	s.mu.Unlock()
	if ap != nil {
		select {
		case <-ap.done:
			if ap.wasRestarting() {
				if ctx.Err() != nil {
					return "", ctx.Err()
				}
				return "", context.Canceled
			}
			if ap.wasSteered() {
				if err := s.WaitSessionIdle(ctx, sessionID); err != nil {
					return "", err
				}
				return s.lastTurnOutcome(sessionID)
			}
			if ap.wasAborted() && ap.stall.abortError() == nil {
				out, err := outcome()
				if err != nil {
					return out, err
				}
				return out, ErrTurnAborted
			}
		case <-ctx.Done():
			return "", ctx.Err()
		}
		return outcome()
	}
	if err := s.WaitSessionIdle(ctx, sessionID); err != nil {
		return "", err
	}
	return outcome()
}

// A native step-boundary append moves the reply to the last consumed input.
// A late append after a completed answer starts a separate turn, as does an
// ordinary user prompt. Never attribute those replies to the tracked request.
func (s *Service) trackedUserMessage(sessionID, userMsgID string) (id string, found bool, hasLater bool) {
	id = userMsgID
	if id == "" {
		return id, true, false
	}
	found = s.store.VisitTurns(sessionID, func(rec SessionRecord) {
		seenTarget, settled := false, false
		for _, turn := range rec.Turns {
			info := turn.Info
			if !seenTarget {
				seenTarget = info.Role == "user" && info.ID == userMsgID
				continue
			}
			if info.Role == "assistant" {
				switch info.Finish {
				case "", "tool-calls", "tool_calls", "tool_use":
					settled = info.Error != nil || (info.Finish == "" && info.Time.Completed > 0)
				default:
					settled = true
				}
			}
			if info.Role != "user" {
				continue
			}
			if !settled && info.SteerMode == SteerModeAppend {
				switch info.SteerDelivery {
				case steerDeliveryPending:
					continue // wait for the active process, then resolve again
				case steerConsumed:
					id = info.ID
					continue
				}
			}
			hasLater = true
			return
		}
	})
	return id, found, hasLater
}

// RunPromptAndWait submits one turn to a Hoxi conversation and blocks until the
// turn ends, so in-process callers (convoys) get the same session plane as the
// UI: store persistence, status bar, approval gates and stall watchdog. It
// returns the final assistant text, or the turn's error. Cancelling ctx stops
// the turn.
func (s *Service) RunPromptAndWait(ctx context.Context, sessionID string, req PromptRequest) (string, error) {
	if _, err := s.startPrompt(ctx, sessionID, "", req); err != nil {
		return "", err
	}
	s.mu.Lock()
	ap := s.procs[sessionID]
	s.mu.Unlock()
	if ap != nil {
		select {
		case <-ap.done:
			if ap.wasAborted() && !ap.wasRestarting() && ap.stall.abortError() == nil {
				out, err := s.lastTurnOutcome(sessionID)
				if err != nil {
					return out, err
				}
				return out, ErrTurnAborted
			}
		case <-ctx.Done():
			s.AbortSession(sessionID)
			select {
			case <-ap.done:
			case <-time.After(abortSettleTimeout):
			}
			return "", ctx.Err()
		}
	}
	return s.lastTurnOutcome(sessionID)
}

// AbortSession stops a conversation's running turn, if any.
func (s *Service) AbortSession(sessionID string) {
	s.mu.Lock()
	ap := s.procs[sessionID]
	s.mu.Unlock()
	s.clearInflightTurn(sessionID)
	s.abortActiveProcess(sessionID)
	rootID := s.rootLeaseOwner(sessionID)
	if s.fileCoord != nil {
		s.fileCoord.ReleaseTurn(rootID)
	}
	s.releaseSubagentLeasesForRoot(rootID)
	props := map[string]any{"sessionID": sessionID, "status": SessionStatus{Type: "idle"}}
	if ap != nil && ap.cliRequestID != "" {
		props["cliRequestId"] = ap.cliRequestID
	}
	s.broadcast(sessionID, SSEEvent{Type: "session.status", Properties: props})
}

// LastTurnOutcome returns the latest assistant reply text and any turn error
// recorded for sessionID.
func (s *Service) LastTurnOutcome(sessionID string) (string, error) {
	if s == nil || s.store == nil {
		return "", ErrSessionNotFound
	}
	return s.lastTurnOutcome(strings.TrimSpace(sessionID))
}

// lastTurnOutcome reads the latest assistant message of a finished turn.
func (s *Service) lastTurnOutcome(sessionID string) (string, error) {
	return s.turnOutcome(sessionID, "")
}

// turnOutcome reads the response between the selected user message and the next
// user message. An empty userMsgID selects the latest turn.
func (s *Service) turnOutcome(sessionID, userMsgID string) (string, error) {
	var (
		text            string
		turnErr         error
		sawUser         bool
		sawAssistant    bool
		latestFinish    string
		latestCompleted int64
		matched         = userMsgID == ""
	)
	found := s.store.VisitTurns(sessionID, func(rec SessionRecord) {
		end := len(rec.Turns)
		if userMsgID != "" {
			for i := end - 1; i >= 0; i-- {
				if info := rec.Turns[i].Info; info.Role == "user" {
					if info.ID == userMsgID {
						matched = true
						sawUser = true
						break
					}
					end = i
				}
			}
			if !matched {
				return
			}
		}
		for i := end - 1; i >= 0; i-- {
			turn := rec.Turns[i]
			if turn.Info.Role == "user" {
				sawUser = true
				return
			}
			if turn.Info.Role != "assistant" {
				continue
			}
			if !sawAssistant {
				sawAssistant = true
				latestFinish = strings.ToLower(strings.TrimSpace(turn.Info.Finish))
				latestCompleted = turn.Info.Time.Completed
			}
			if turn.Info.Error != nil && turnErr == nil {
				turnErr = messageErrorValue(turn.Info.Error)
			}
			var texts []string
			for _, part := range turn.Parts {
				if part.Type == "text" && strings.TrimSpace(part.Text) != "" {
					texts = append(texts, part.Text)
				}
			}
			if len(texts) > 0 && text == "" {
				text = strings.Join(texts, "\n")
			}
		}
	})
	if !found {
		return "", ErrSessionNotFound
	}
	if !matched {
		return "", errors.New("runner task turn not found")
	}
	if turnErr != nil {
		return text, turnErr
	}
	if sawAssistant {
		switch latestFinish {
		case "aborted":
			return text, ErrTurnAborted
		case TurnFinishInterrupted:
			return text, errors.New("runner turn interrupted")
		case "error":
			return text, errors.New("runner turn failed")
		case "tool-calls", "tool_calls", "tool_use":
			return text, ErrTurnAborted
		case "":
			if latestCompleted == 0 {
				return text, ErrTurnAborted
			}
		}
	} else if sawUser {
		return "", ErrTurnAborted
	}
	return text, nil
}

func (s *Service) markAbortedTurnOnStore(sessionID, userMsgID string, nowMs int64, postFailed bool) {
	if s == nil || sessionID == "" {
		return
	}
	rec, ok := s.store.Get(sessionID)
	if !ok || len(rec.Turns) == 0 {
		return
	}
	last := rec.Turns[len(rec.Turns)-1].Info
	if last.Role != "assistant" || last.Error != nil {
		return
	}
	if userMsgID != "" {
		if last.ParentID != "" {
			if last.ParentID != userMsgID {
				return
			}
		} else {
			for i := len(rec.Turns) - 2; i >= 0; i-- {
				if rec.Turns[i].Info.Role == "user" {
					if rec.Turns[i].Info.ID != userMsgID {
						return
					}
					break
				}
			}
		}
	}
	finish := strings.ToLower(strings.TrimSpace(last.Finish))
	if finish == "aborted" || finish == "error" || finish == TurnFinishInterrupted {
		return
	}
	if !postFailed && (finish == "stop" || finish == "end_turn") {
		return
	}
	last.Finish = "aborted"
	if last.Time.Completed == 0 {
		last.Time.Completed = nowMs
	}
	s.broadcast(sessionID, SSEEvent{
		Type:       "message.updated",
		Properties: map[string]interface{}{"info": last},
	})
}

func messageErrorValue(e *MessageError) error {
	if e.Data != nil && strings.TrimSpace(e.Data.Message) != "" {
		return errors.New(e.Name + ": " + e.Data.Message)
	}
	return errors.New(e.Name)
}
