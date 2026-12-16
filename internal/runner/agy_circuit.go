package runner

import (
	"errors"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/runner/turnstream"
)

// A single agy channel is shared by all sessions, including Gemini aliases.
// An expired circuit admits one real user turn, never a background prompt.
type agyCircuit struct {
	mu                sync.Mutex
	generation        uint64
	lastDenial, until time.Time
	probing           bool
}

const agyCooldown = 2 * time.Minute

func agyOutcome(info MessageInfo, aborted bool) string {
	if aborted {
		return ""
	}
	if info.Error != nil && info.Error.Data != nil {
		return info.Error.Data.Kind
	}
	return info.Finish
}

type agyBlocked struct{ wait time.Duration }

func (e *agyBlocked) Error() string {
	return "Antigravity paused after repeated region eligibility failures"
}

func (c *agyCircuit) begin(now time.Time) (func(time.Time, string), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.probing || now.Before(c.until) {
		return nil, &agyBlocked{wait: max(0, c.until.Sub(now))}
	}
	c.probing = !c.until.IsZero()
	gen := c.generation
	return func(at time.Time, outcome string) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if gen != c.generation {
			return
		}
		probe := c.probing
		c.probing = false
		switch outcome {
		case turnstream.AgyRegionUnavailable:
			if probe || (!c.lastDenial.IsZero() && at.Sub(c.lastDenial) < agyCooldown) {
				c.generation++
				c.until = at.Add(agyCooldown)
			}
			c.lastDenial = at
		case "stop":
			c.lastDenial, c.until = time.Time{}, time.Time{}
		default:
			// Abort, startup failure or unrelated error: release the probe
			// without assuming Google has recovered or extending the pause.
			if !probe {
				c.lastDenial = time.Time{}
			}
		}
	}, nil
}

func (s *Service) AgyChannelStatus(reset bool) (until int64, probing bool) {
	c := &s.agyChannel
	c.mu.Lock()
	defer c.mu.Unlock()
	if reset {
		c.generation++
		c.lastDenial, c.until, c.probing = time.Time{}, time.Time{}, false
	}
	if !c.until.IsZero() {
		until = c.until.UnixMilli()
	}
	return until, c.probing
}

func agyLaunchError(err error) *MessageError {
	var blocked *agyBlocked
	switch {
	case errors.As(err, &blocked):
		return &MessageError{Name: "RunnerError", Data: &MessageErrorData{Message: blocked.Error(), Kind: "regionCooldown", RetryAfterMs: blocked.wait.Milliseconds()}}
	case errors.Is(err, agentcli.ErrAgyProxyUnavailable):
		return &MessageError{Name: "RunnerError", Data: &MessageErrorData{Message: agentcli.ErrAgyProxyUnavailable.Error(), Kind: "proxyUnavailable"}}
	}
	return nil
}

// A blocked launch is a completed, visible error turn, not a transport failure
// that could cause request-ledger retries. No CLI state has been delivered.
func (s *Service) publishBlockedAgyTurn(rec SessionRecord, mode, modelID, asstMsgID, requestID string, user MessageInfo, parts []MessagePart, failure *MessageError) {
	tr := NewTurnTranslator(rec.ID, rec.Runtime, asstMsgID, user.ID, rec.ProviderID, modelID, mode, rec.ExternalID)
	s.broadcast(rec.ID, tr.InitialEvents(user, parts)...)
	tr.MsgInfo.Time.Completed = time.Now().UnixMilli()
	tr.MsgInfo.Finish, tr.MsgInfo.Error = "error", failure
	s.broadcast(rec.ID, SSEEvent{Type: "message.updated", Properties: map[string]any{"info": tr.MsgInfo}})
	s.clearInflightTurnForUserMsg(rec.ID, user.ID)
	events := []SSEEvent{
		{Type: "session.error", Properties: map[string]any{"sessionID": rec.ID, "error": failure}},
		{Type: "session.status", Properties: map[string]any{"sessionID": rec.ID, "status": SessionStatus{Type: "idle"}}},
	}
	annotateCLIError(events, requestID, failure.Data.Kind == "regionCooldown")
	s.broadcast(rec.ID, events...)
}
