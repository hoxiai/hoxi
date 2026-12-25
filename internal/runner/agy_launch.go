package runner

import (
	"errors"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/runner/turnstream"
)

const (
	maxAgyModelCatalogRetries           = 1
	defaultAgyModelCatalogSlowThreshold = 15 * time.Second
)

func (s *Service) isKnownAgyModel(slug string) bool {
	if s != nil && s.knownAgyModelCheck != nil {
		return s.knownAgyModelCheck(slug)
	}
	return turnstream.IsKnownAgyModelSlug(slug)
}

func (s *Service) agyModelCatalogSlowAfter() time.Duration {
	if s != nil && s.agyModelCatalogSlowThreshold > 0 {
		return s.agyModelCatalogSlowThreshold
	}
	return defaultAgyModelCatalogSlowThreshold
}

func resolveAgyTargetModel(runtime, modelID, effort string, geminiUsesAgy bool) string {
	if runtime == string(RuntimeGeminiCLI) && geminiUsesAgy {
		m, _ := ResolveGeminiAgyModelAndEffort(modelID, effort)
		return m
	}
	m, _ := ResolveAgyModelAndEffort(modelID, effort)
	return m
}

// isAgyModelCatalogRetryable reports whether an agy "model is not recognized"
// failure should receive a single bounded retry while keeping the existing
// conversation handle. Dynamic models (e.g. gemini-4-neon-xhigh) are not in
// agy's local config and fail with this message when agy's remote catalog
// fetch stalls or times out at startup. Fast rejections of unknown slugs are
// never retried.
func (s *Service) isAgyModelCatalogRetryable(usesAgy bool, targetModel, errText string, attemptElapsed time.Duration) bool {
	if !usesAgy || !turnstream.IsAgyModelNotRecognizedError(errText) {
		return false
	}
	slug := strings.TrimSpace(targetModel)
	if slug == "" {
		slug = turnstream.ExtractAgyUnrecognizedModel(errText)
	}
	if s.isKnownAgyModel(slug) {
		return true
	}
	return attemptElapsed >= s.agyModelCatalogSlowAfter()
}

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
