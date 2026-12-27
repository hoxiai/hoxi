package gateway

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeDrainExtension struct {
	mu     sync.Mutex
	calls  []InflightBridgeCall
	notify chan struct{}
}

func (f *fakeDrainExtension) HasSessionContext(string) bool { return false }
func (f *fakeDrainExtension) ForgetSession(string)          {}
func (f *fakeDrainExtension) RegisterRoutes(*http.ServeMux) {}
func (f *fakeDrainExtension) Close()                        {}

func (f *fakeDrainExtension) setCalls(calls []InflightBridgeCall) {
	f.mu.Lock()
	f.calls = append([]InflightBridgeCall(nil), calls...)
	if len(f.calls) == 0 && f.notify != nil {
		close(f.notify)
		f.notify = nil
	}
	f.mu.Unlock()
}

func (f *fakeDrainExtension) InflightToolCalls() []InflightBridgeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]InflightBridgeCall(nil), f.calls...)
}

func (f *fakeDrainExtension) WaitToolCallsDrained(ctx context.Context, maxWait time.Duration) bool {
	if maxWait > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, maxWait)
		defer cancel()
	}
	for {
		f.mu.Lock()
		if len(f.calls) == 0 {
			f.mu.Unlock()
			return true
		}
		if f.notify == nil {
			f.notify = make(chan struct{})
		}
		ch := f.notify
		f.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return len(f.InflightToolCalls()) == 0
		}
	}
}

func TestPrepareForRestartDrainsInFlightMCPWriteAndAdmitsBridgePaths(t *testing.T) {
	g := updateTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	})
	for _, p := range []string{
		"/api/hoxi/work/apps/demo/mcp",
		"/api/hoxi/work/apps/demo/remote-mcp/demo-mcp",
		"/api/hoxi/browser/mcp",
		"/api/hoxi/workflow/mcp",
		"/api/hoxi/sessions",
	} {
		g.mux.HandleFunc(p, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
	}

	ext := &fakeDrainExtension{}
	ext.setCalls([]InflightBridgeCall{{
		Kind:      "remote-mcp",
		ServerID:  "demo-mcp",
		SessionID: "ses_write_1",
		ToolName:  "demo_product_save_draft",
		StartedAt: time.Now(),
	}})
	g.AttachExtension(ext)
	g.SetRestartDrainTimeout(3 * time.Second)

	// Idle-only BeginUpdate MUST fail closed while a bridge call is in flight.
	if g.BeginUpdate() {
		t.Fatal("expected BeginUpdate to refuse update while MCP bridge call is in flight")
	}

	// Forced update admits active-turn MCP bridge paths while rejecting external mutations.
	if !g.BeginUpdateForced() {
		t.Fatal("BeginUpdateForced failed")
	}
	if code := serveUpdateTest(g, http.MethodPost, "/api/hoxi/sessions"); code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for external mutation during drain, got %d", code)
	}
	for _, p := range []string{
		"/api/hoxi/work/apps/demo/mcp",
		"/api/hoxi/work/apps/demo/remote-mcp/demo-mcp",
		"/api/hoxi/browser/mcp",
		"/api/hoxi/workflow/mcp",
	} {
		if code := serveUpdateTest(g, http.MethodPost, p); code != http.StatusNoContent {
			t.Fatalf("expected in-flight tool bridge %s admitted during drain, got %d", p, code)
		}
	}

	// Simulate an in-flight remote MCP write finishing 250ms after restart signal.
	var writeFinished atomic.Bool
	go func() {
		time.Sleep(250 * time.Millisecond)
		writeFinished.Store(true)
		ext.setCalls(nil)
	}()

	start := time.Now()
	g.PrepareForRestart(context.Background())
	elapsed := time.Since(start)

	if !writeFinished.Load() {
		t.Fatal("PrepareForRestart returned before in-flight MCP write completed")
	}
	if elapsed < 200*time.Millisecond {
		t.Fatalf("PrepareForRestart returned too early (%v); did not wait for drain", elapsed)
	}
}

func TestPrepareForRestartDrainTimeoutRespectsConfiguredWindow(t *testing.T) {
	t.Setenv("HOXI_RESTART_DRAIN_TIMEOUT_SEC", "25")
	g := updateTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	})
	if got := g.RestartDrainTimeout(); got != 25*time.Second {
		t.Fatalf("expected env drain timeout 25s, got %v", got)
	}

	ext := &fakeDrainExtension{}
	ext.setCalls([]InflightBridgeCall{{
		Kind:      "remote-mcp",
		ServerID:  "demo-mcp",
		SessionID: "ses_stuck_1",
		ToolName:  "demo_slow_write",
		StartedAt: time.Now(),
	}})
	g.AttachExtension(ext)
	g.SetRestartDrainTimeout(120 * time.Millisecond)

	start := time.Now()
	g.PrepareForRestart(context.Background())
	elapsed := time.Since(start)
	if elapsed < 100*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("expected PrepareForRestart to bound stuck MCP call near 120ms, elapsed=%v", elapsed)
	}
}
