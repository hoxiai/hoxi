package provider

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

const (
	// DefaultStreamHeaderTimeout bounds how long OpenStream waits for initial
	// HTTP response headers before cancelling a silent/hung upstream request so
	// the agent can retry on a fresh connection. Matches hoxi-agent's transport
	// ResponseHeaderTimeout while preserving the longer post-header stall budget
	// for extended reasoning pauses.
	DefaultStreamHeaderTimeout = 120 * time.Second

	// DefaultStreamStallTimeout bounds how long an open model SSE body may remain
	// completely silent between reads before the request is cancelled as stalled.
	DefaultStreamStallTimeout = 180 * time.Second

	// reasoningStreamStallTimeout allows longer post-header silence for OpenAI
	// Responses/reasoning models (e.g. GPT-5/6/Codex/o3/o4 at high/xhigh effort).
	reasoningStreamStallTimeout = 360 * time.Second
)

func (s *Service) resolveStreamTimeouts(target llm.StreamTarget) (headerLimit, stallLimit time.Duration) {
	stallLimit = DefaultStreamStallTimeout
	if s.streamStallTimeout > 0 {
		stallLimit = s.streamStallTimeout
	} else if (target.Protocol == llm.ProtocolOpenAIResponses || target.Protocol == llm.ProtocolOpenAI) &&
		isOpenAIResponsesPromotableModel(target.ModelID) {
		stallLimit = reasoningStreamStallTimeout
	}

	headerLimit = DefaultStreamHeaderTimeout
	if s.streamHeaderTimeout > 0 {
		headerLimit = s.streamHeaderTimeout
	}
	if stallLimit > 0 && stallLimit < headerLimit {
		headerLimit = stallLimit
	}
	return headerLimit, stallLimit
}

type stallReadCloser struct {
	body    io.ReadCloser
	limit   time.Duration
	timer   *time.Timer
	cancel  context.CancelFunc
	stalled *atomic.Bool
	onClose func()
	once    sync.Once
}

func newStallReadCloser(body io.ReadCloser, limit time.Duration, cancel context.CancelFunc, stalled *atomic.Bool, timer *time.Timer, onClose func()) io.ReadCloser {
	if limit <= 0 && onClose == nil {
		return body
	}
	return &stallReadCloser{
		body:    body,
		limit:   limit,
		timer:   timer,
		cancel:  cancel,
		stalled: stalled,
		onClose: onClose,
	}
}

func (r *stallReadCloser) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	if r.stalled != nil && r.stalled.Load() {
		return n, fmt.Errorf("model stream stalled after %s without data: %w", r.limit, context.DeadlineExceeded)
	}
	if n > 0 && r.timer != nil && r.limit > 0 {
		r.timer.Reset(r.limit)
	}
	return n, err
}

func (r *stallReadCloser) Close() error {
	var closeErr error
	r.once.Do(func() {
		if r.timer != nil {
			r.timer.Stop()
		}
		if r.cancel != nil {
			r.cancel()
		}
		closeErr = r.body.Close()
		if r.onClose != nil {
			r.onClose()
		}
	})
	return closeErr
}
