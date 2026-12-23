package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

func TestResolveStreamTimeoutsSeparatesHeaderAndBodyLimits(t *testing.T) {
	svc := NewService(0, "", t.TempDir(), nil)

	hdr, stall := svc.resolveStreamTimeouts(llm.StreamTarget{
		Protocol: llm.ProtocolOpenAIResponses,
		ModelID:  "gpt-6.3-astra",
	})
	if hdr != DefaultStreamHeaderTimeout || stall != reasoningStreamStallTimeout {
		t.Fatalf("responses reasoning timeouts = (%v, %v), want (%v, %v)", hdr, stall, DefaultStreamHeaderTimeout, reasoningStreamStallTimeout)
	}

	hdr, stall = svc.resolveStreamTimeouts(llm.StreamTarget{
		Protocol: llm.ProtocolAnthropic,
		ModelID:  "claude-sonnet-4-6",
	})
	if hdr != DefaultStreamHeaderTimeout || stall != DefaultStreamStallTimeout {
		t.Fatalf("standard timeouts = (%v, %v), want (%v, %v)", hdr, stall, DefaultStreamHeaderTimeout, DefaultStreamStallTimeout)
	}

	svc.streamStallTimeout = 50 * time.Millisecond
	hdr, stall = svc.resolveStreamTimeouts(llm.StreamTarget{
		Protocol: llm.ProtocolOpenAIResponses,
		ModelID:  "gpt-6.3-astra",
	})
	if hdr != 50*time.Millisecond || stall != 50*time.Millisecond {
		t.Fatalf("tight custom stall timeout must clamp header timeout: got (%v, %v)", hdr, stall)
	}
}

func setupTestResponsesProvider(t *testing.T, serverURL string) (*Service, llm.StreamTarget) {
	t.Helper()
	_, workspace := setupIsolatedEnv(t)
	cfgPath := filepath.Join(workspace, ".hoxi", "models.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"provider":{"test-responses":{"npm":"@ai-sdk/openai","options":{"baseURL":"` + serverURL + `","apiKey":"sk-test"},"models":{"gpt-6.3-astra":{}}}}}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := NewService(0, "", workspace, nil)
	target := svc.ResolveStreamTarget("test-responses", "gpt-6.3-astra")
	return svc, target
}

func TestOpenStreamHeaderTimeoutFailsBeforeLongBodyStallLimit(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer func() {
		close(release)
		srv.Close()
	}()

	svc, target := setupTestResponsesProvider(t, srv.URL)
	svc.streamHeaderTimeout = 45 * time.Millisecond
	svc.streamStallTimeout = 800 * time.Millisecond

	start := time.Now()
	resp, err := svc.OpenStream(context.Background(), llm.StreamHTTPRequest{
		Target: target,
		Body:   []byte(`{"model":"gpt-6.3-astra","input":[]}`),
	})
	elapsed := time.Since(start)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil {
		t.Fatal("expected header timeout error")
	}
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "without response headers") {
		t.Fatalf("unexpected error: %v", err)
	}
	if elapsed >= 400*time.Millisecond {
		t.Fatalf("expected header timeout well before body stall limit, elapsed=%v", elapsed)
	}
	fault := llm.ClassifyError(err, time.Now())
	if fault.Kind != llm.FaultKindNetwork || !fault.IsRetryable {
		t.Fatalf("expected header timeout to be retryable network fault, got %+v", fault)
	}
}

func TestOpenStreamFastHeadersAllowLongBodyPauseWithinStallLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(110 * time.Millisecond):
		}
		_, _ = w.Write([]byte("data: {\"type\":\"response.completed\"}\n\n"))
	}))
	defer srv.Close()

	svc, target := setupTestResponsesProvider(t, srv.URL)
	svc.streamHeaderTimeout = 45 * time.Millisecond
	svc.streamStallTimeout = 500 * time.Millisecond

	resp, err := svc.OpenStream(context.Background(), llm.StreamHTTPRequest{
		Target: target,
		Body:   []byte(`{"model":"gpt-6.3-astra","input":[]}`),
	})
	if err != nil {
		t.Fatalf("OpenStream failed: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading delayed SSE body failed: %v", err)
	}
	if !strings.Contains(string(body), "response.completed") {
		t.Fatalf("unexpected body: %q", string(body))
	}
}

func TestOpenStreamBodyStallCancelsSilentStream(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer func() {
		close(release)
		srv.Close()
	}()

	svc, target := setupTestResponsesProvider(t, srv.URL)
	svc.streamHeaderTimeout = 200 * time.Millisecond
	svc.streamStallTimeout = 50 * time.Millisecond

	resp, err := svc.OpenStream(context.Background(), llm.StreamHTTPRequest{
		Target: target,
		Body:   []byte(`{"model":"gpt-6.3-astra","input":[]}`),
	})
	if err != nil {
		t.Fatalf("OpenStream failed: %v", err)
	}
	defer resp.Body.Close()

	_, err = io.ReadAll(resp.Body)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "without data") {
		t.Fatalf("expected post-header body stall error, got %v", err)
	}
}
