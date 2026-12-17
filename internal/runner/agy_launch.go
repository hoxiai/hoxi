package runner

import (
	"errors"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
)

func agyLaunchError(err error) *MessageError {
	if !errors.Is(err, agentcli.ErrAgyProxyUnavailable) {
		return nil
	}
	return &MessageError{Name: "RunnerError", Data: &MessageErrorData{Message: agentcli.ErrAgyProxyUnavailable.Error(), Kind: "proxyUnavailable"}}
}

// A strict proxy failure is a completed, visible error turn, not a transport
// failure that could cause request-ledger retries or automatic failover.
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
	annotateCLIError(events, requestID, false)
	s.broadcast(rec.ID, events...)
}
