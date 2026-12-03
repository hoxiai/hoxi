package runner

import (
	"errors"
	"strings"

	"github.com/hoxiai/hoxi/internal/llm"
)

func (s *Service) applyNativeModePromotion(sessionID, nextMode string, tr *TurnTranslator) {
	nextMode = strings.TrimSpace(nextMode)
	if s == nil || sessionID == "" || nextMode == "" {
		return
	}
	var promoted *MessageInfo
	if tr != nil {
		tr.MsgInfo.Mode = nextMode
		tr.MsgInfo.Agent = nextMode
		cp := tr.MsgInfo
		promoted = &cp
	}
	s.broadcastNativeModePromotion(sessionID, nextMode, promoted)
}

func (s *Service) broadcastNativeModePromotion(sessionID, nextMode string, info *MessageInfo) {
	nextMode = strings.TrimSpace(nextMode)
	if s == nil || sessionID == "" || nextMode == "" {
		return
	}
	if updated, ok, err := s.store.UpdateMetadata(sessionID, func(meta *SessionMetadata) {
		meta.Mode = nextMode
	}); err == nil && ok {
		s.broadcast(sessionID, SSEEvent{
			Type:       "session.updated",
			Properties: map[string]interface{}{"info": s.sessionInfo(updated)},
		})
	}
	if info != nil {
		s.broadcastRouted(sessionID, []SSEEvent{{
			Type:       "message.updated",
			Properties: map[string]interface{}{"info": *info},
		}})
	}
}

func isNativeTurnReplayBlocked(err error) bool {
	// Treat an engine-exhausted retry as terminal without coupling to a
	// particular engine version or matching provider error strings.
	var noReplay interface{ NoTurnReplay() }
	return errors.As(err, &noReplay)
}

func classifyNativeAgentFailureError(err error, hasSideEffect bool) *MessageError {
	if isNativeTurnReplayBlocked(err) {
		data := &MessageErrorData{Message: boundEngineText(err.Error()), Kind: "no_turn_replay"}
		if hasSideEffect {
			data.Kind = ToolOutcomeUnknown
		}
		return &MessageError{Name: "NativeAgentError", Data: data}
	}
	statusCode := 0
	var streamHTTPErr *llm.StreamHTTPError
	if errors.As(err, &streamHTTPErr) && streamHTTPErr != nil {
		statusCode = streamHTTPErr.StatusCode
	}
	classified := newClassifiedMessageError("NativeAgentError", boundEngineText(err.Error()), statusCode)
	if classified != nil && classified.Data != nil {
		if streamHTTPErr != nil {
			// A 499 response from the model service is not a local Stop. The
			// native turn handles local cancellation before reaching this path.
			if statusCode == 499 {
				classified.Data.Kind = "upstream_canceled"
				classified.Data.IsRetryable = false
			}
			if streamHTTPErr.RetryAfter > 0 && classified.Data.RetryAfterMs <= 0 {
				classified.Data.RetryAfterMs = streamHTTPErr.RetryAfter.Milliseconds()
			}
			if streamHTTPErr.Upstream != nil {
				upCopy := *streamHTTPErr.Upstream
				if upCopy.Headers != nil {
					upCopy.Headers = cloneStringMap(upCopy.Headers)
				}
				classified.Data.Upstream = &upCopy
			}
		}
		if hasSideEffect {
			classified.Data.IsRetryable = false
			classified.Data.Kind = ToolOutcomeUnknown
		}
	}
	return classified
}
