package llm

import (
	"testing"
	"time"
)

func TestClassifyFault(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 13, 24, 0, 0, time.FixedZone("CST", 8*3600))

	cases := []struct {
		name      string
		errName   string
		message   string
		status    int
		wantKind  FaultKind
		wantRetry bool
		wantMinMs int64
	}{
		{
			name:     "stalled turn",
			errName:  "RunnerStalledError",
			message:  "turn stalled after 90s",
			wantKind: FaultKindStalled,
		},
		{
			name:     "aborted turn",
			errName:  "MessageAbortedError",
			message:  "Aborted",
			wantKind: FaultKindAborted,
		},
		{
			name:     "context overflow",
			errName:  "APIError",
			message:  "This model's maximum context length is 128000 tokens",
			status:   400,
			wantKind: FaultKindContext,
		},
		{
			name:     "content policy",
			errName:  "APIError",
			message:  "Request blocked by content policy filter",
			status:   400,
			wantKind: FaultKindPolicy,
		},
		{
			name:     "model not found",
			errName:  "ProviderModelNotFoundError",
			message:  "Model not found: foo/bar",
			status:   500,
			wantKind: FaultKindModel,
		},
		{
			name:      "short rate limit 429",
			errName:   "APIError",
			message:   "Too Many Requests, please try again in 20s",
			status:    429,
			wantKind:  FaultKindRateLimit,
			wantRetry: true,
			wantMinMs: 20_000,
		},
		{
			name:      "long reset 429 promoted to quota",
			errName:   "APIError",
			message:   "429: 您的使用量已超出频率限制，将在 2026-10-30 22:48:16 UTC+8 重置",
			status:    429,
			wantKind:  FaultKindQuota,
			wantRetry: false,
			wantMinMs: 3600_000,
		},
		{
			name:     "auth error 401",
			errName:  "APIError",
			message:  "Invalid API key provided",
			status:   401,
			wantKind: FaultKindAuth,
		},
		{
			name:      "network reset",
			errName:   "RunnerError",
			message:   "read tcp 10.0.0.1:443: read: connection reset by peer",
			wantKind:  FaultKindNetwork,
			wantRetry: true,
		},
		{
			name:      "stream interrupted unexpected EOF is network not aborted",
			errName:   "APIError",
			message:   "stream was interrupted: unexpected EOF",
			wantKind:  FaultKindNetwork,
			wantRetry: true,
		},
		{
			name:      "connection aborted is network not aborted",
			errName:   "RunnerError",
			message:   "read tcp 10.0.0.1:443: software caused connection abort",
			wantKind:  FaultKindNetwork,
			wantRetry: true,
		},
		{
			name:      "rustls missing tls close_notify relay stream error",
			errName:   "NativeAgentError",
			message:   `openai responses stream error: {"code":null,"message":"ChatGPT Codex 流读取中断: error decoding response body → request or response body error → error reading a body from connection → peer closed connection without sending TLS close_notify: https://docs.rs/rustls/latest/rustls/manual/_03_howto/index.html#unexpected-eof","param":null,"sequence_number":887,"type":"error"}`,
			wantKind:  FaultKindNetwork,
			wantRetry: true,
		},
		{
			name:      "server 502",
			errName:   "APIError",
			message:   "502 Bad Gateway",
			status:    502,
			wantKind:  FaultKindServer,
			wantRetry: true,
		},
		{
			name:     "missing session 404 is not model fault",
			errName:  "NotFoundError",
			message:  "Session not found: ses_123",
			status:   404,
			wantKind: FaultKindNone,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyFault(tc.errName, tc.message, tc.status, now)
			if got.Kind != tc.wantKind {
				t.Fatalf("Kind = %q, want %q (got %+v)", got.Kind, tc.wantKind, got)
			}
			if got.IsRetryable != tc.wantRetry {
				t.Fatalf("IsRetryable = %v, want %v (got %+v)", got.IsRetryable, tc.wantRetry, got)
			}
			if tc.wantMinMs > 0 && got.RetryAfterMs < tc.wantMinMs {
				t.Fatalf("RetryAfterMs = %d, want >= %d", got.RetryAfterMs, tc.wantMinMs)
			}
		})
	}

	if IsPermanentTurnError("stream was interrupted: unexpected EOF") || !IsTransientTurnError("stream was interrupted: unexpected EOF") {
		t.Fatal("stream was interrupted: unexpected EOF must be transient and not permanent")
	}
	if IsPermanentTurnError("connection interrupted by peer") || !IsTransientTurnError("connection interrupted by peer") {
		t.Fatal("connection interrupted must be transient and not permanent")
	}
	if IsPermanentTurnError("stream interrupted") || !IsTransientTurnError("stream interrupted") {
		t.Fatal("stream interrupted must be transient and not permanent")
	}
	if IsPermanentTurnError("read tcp: connection aborted") || !IsTransientTurnError("read tcp: connection aborted") {
		t.Fatal("connection aborted must be transient and not permanent")
	}

	rustlsMsg := `openai responses stream error: {"code":null,"message":"ChatGPT Codex 流读取中断: error decoding response body → error reading a body from connection → peer closed connection without sending TLS close_notify: https://docs.rs/rustls/latest/rustls/manual/_03_howto/index.html#unexpected-eof","param":null,"sequence_number":887,"type":"error"}`
	if !IsStreamDisconnectMessage(rustlsMsg) {
		t.Fatal("expected rustls close_notify / unexpected-eof relay SSE error to match IsStreamDisconnectMessage")
	}
	if IsPermanentTurnError(rustlsMsg) || !IsTransientTurnError(rustlsMsg) {
		t.Fatal("expected rustls relay stream disconnect to be transient and not permanent")
	}
	for _, nonDisconnect := range []string{
		`openai responses stream error: {"type":"error","code":"server_error","message":"An error occurred"}`,
		`openai responses stream error: {"type":"error","code":"insufficient_quota","message":"You exceeded your current quota"}`,
		`content_policy_violation: blocked`,
		`invalid_request_error: bad schema`,
		`dial tcp 1.2.3.4:443: i/o timeout`,
	} {
		if IsStreamDisconnectMessage(nonDisconnect) {
			t.Fatalf("must not classify %q as stream disconnect", nonDisconnect)
		}
	}
}
