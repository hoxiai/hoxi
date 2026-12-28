package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/runner"
)

func installMockWorkflowRateLimitSleep(t *testing.T) (*sync.Mutex, *[]time.Duration) {
	t.Helper()
	orig := workflowRateLimitSleep
	var mu sync.Mutex
	var waits []time.Duration
	workflowRateLimitSleep = func(ctx context.Context, d time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		mu.Lock()
		waits = append(waits, d)
		mu.Unlock()
		return nil
	}
	t.Cleanup(func() {
		workflowRateLimitSleep = orig
	})
	return &mu, &waits
}

func newWorkflowRateLimitTestGateway(t *testing.T) (*Gateway, *workflowMCPGrant) {
	t.Helper()
	wsDir := t.TempDir()
	g := NewExtensionTestGateway(wsDir, nil, nil)
	grant := &workflowMCPGrant{
		sessionID: "ses_rl_test",
		directory: wsDir,
		runtime:   string(runner.RuntimeAntigravity),
		mode:      "build",
	}
	return g, grant
}

func makeWorkflowTestToolEntry(serverURL, toolName string) workflowToolEntry {
	return workflowToolEntry{
		Meta: runner.WorkflowToolMetadata{
			Server: "store-mcp",
			Name:   toolName,
		},
		Endpoint: workflowMCPEndpoint{
			ServerName: "store-mcp",
			URL:        serverURL,
		},
	}
}

func writeMCPSuccessResponse(w http.ResponseWriter, payload map[string]any) {
	raw, _ := json.Marshal(payload)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"result": map[string]any{
			"isError": false,
			"content": []map[string]any{{"type": "text", "text": string(raw)}},
		},
	})
}

func TestWorkflowRateLimitHTTP429RetryAfterSecondsAndHTTPDate(t *testing.T) {
	t.Run("integer Retry-After seconds", func(t *testing.T) {
		mu, waits := installMockWorkflowRateLimitSleep(t)
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte("slow down"))
				return
			}
			writeMCPSuccessResponse(w, map[string]any{"patched": 10})
		}))
		defer srv.Close()

		g, grant := newWorkflowRateLimitTestGateway(t)
		var sessionCache sync.Map
		res, err := g.invokeWorkflowToolEntry(
			context.Background(),
			grant,
			makeWorkflowTestToolEntry(srv.URL, "store_product_batch_patch"),
			map[string]any{"items": []int{1, 2}},
			&sessionCache,
		)
		if err != nil {
			t.Fatalf("expected HTTP 429 retry to succeed, got error: %v", err)
		}
		resMap, _ := res.(map[string]any)
		if resMap["patched"] != float64(10) {
			t.Fatalf("unexpected tool result: %#v", res)
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("expected 2 requests (1 initial + 1 retry), got %d", got)
		}
		mu.Lock()
		gotWaits := append([]time.Duration(nil), (*waits)...)
		mu.Unlock()
		if len(gotWaits) != 1 || gotWaits[0] != 2*time.Second {
			t.Fatalf("expected exact wait [2s], got %v", gotWaits)
		}
	})

	t.Run("HTTP-date Retry-After header", func(t *testing.T) {
		mu, waits := installMockWorkflowRateLimitSleep(t)
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				retryAt := time.Now().UTC().Add(5 * time.Second).Format(http.TimeFormat)
				w.Header().Set("Retry-After", retryAt)
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte("rate limited until date"))
				return
			}
			writeMCPSuccessResponse(w, map[string]any{"ok": true})
		}))
		defer srv.Close()

		g, grant := newWorkflowRateLimitTestGateway(t)
		var sessionCache sync.Map
		res, err := g.invokeWorkflowToolEntry(
			context.Background(),
			grant,
			makeWorkflowTestToolEntry(srv.URL, "store_product_batch_patch"),
			nil,
			&sessionCache,
		)
		if err != nil {
			t.Fatalf("expected HTTP-date Retry-After retry to succeed, got error: %v", err)
		}
		if m, _ := res.(map[string]any); m["ok"] != true {
			t.Fatalf("unexpected result: %#v", res)
		}
		mu.Lock()
		gotWaits := append([]time.Duration(nil), (*waits)...)
		mu.Unlock()
		if len(gotWaits) != 1 {
			t.Fatalf("expected 1 sleep call, got %v", gotWaits)
		}
		if gotWaits[0] < 3*time.Second || gotWaits[0] > 6*time.Second {
			t.Fatalf("expected HTTP-date wait near 4-5s, got %v", gotWaits[0])
		}
	})
}

func TestWorkflowRateLimitJSONRPC32005BackoffAndFallbacks(t *testing.T) {
	t.Run("retryAfterSeconds in JSON-RPC -32005 (Store MCP HTTP 200)", func(t *testing.T) {
		mu, waits := installMockWorkflowRateLimitSleep(t)
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      2,
					"error": map[string]any{
						"code":    -32005,
						"message": "MCP write request rate limit exceeded",
						"data": map[string]any{
							"errorCode":         "RATE_LIMITED",
							"retryAfterSeconds": 3,
						},
					},
				})
				return
			}
			writeMCPSuccessResponse(w, map[string]any{"updated": 25})
		}))
		defer srv.Close()

		g, grant := newWorkflowRateLimitTestGateway(t)
		var sessionCache sync.Map
		res, err := g.invokeWorkflowToolEntry(
			context.Background(),
			grant,
			makeWorkflowTestToolEntry(srv.URL, "store_product_seo_batch_update"),
			map[string]any{"count": 25},
			&sessionCache,
		)
		if err != nil {
			t.Fatalf("expected JSON-RPC -32005 retry to succeed, got error: %v", err)
		}
		if m, _ := res.(map[string]any); m["updated"] != float64(25) {
			t.Fatalf("unexpected result: %#v", res)
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("expected 2 requests, got %d", got)
		}
		mu.Lock()
		gotWaits := append([]time.Duration(nil), (*waits)...)
		mu.Unlock()
		if len(gotWaits) != 1 || gotWaits[0] != 3*time.Second {
			t.Fatalf("expected exact wait [3s], got %v", gotWaits)
		}
	})

	t.Run("retryAfter field and Retry-After header fallback on -32005", func(t *testing.T) {
		mu, waits := installMockWorkflowRateLimitSleep(t)
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			switch n {
			case 1:
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      2,
					"error": map[string]any{
						"code":    -32005,
						"message": "RATE_LIMITED",
						"data":    map[string]any{"retryAfter": 4},
					},
				})
			case 2:
				w.Header().Set("Retry-After", "6")
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      2,
					"error": map[string]any{
						"code":    -32005,
						"message": "RATE_LIMITED",
					},
				})
			default:
				writeMCPSuccessResponse(w, map[string]any{"mirrored": 3})
			}
		}))
		defer srv.Close()

		g, grant := newWorkflowRateLimitTestGateway(t)
		var sessionCache sync.Map
		res, err := g.invokeWorkflowToolEntry(
			context.Background(),
			grant,
			makeWorkflowTestToolEntry(srv.URL, "store_media_mirror_external"),
			nil,
			&sessionCache,
		)
		if err != nil {
			t.Fatalf("expected retry to succeed, got error: %v", err)
		}
		if m, _ := res.(map[string]any); m["mirrored"] != float64(3) {
			t.Fatalf("unexpected result: %#v", res)
		}
		mu.Lock()
		gotWaits := append([]time.Duration(nil), (*waits)...)
		mu.Unlock()
		if len(gotWaits) != 2 || gotWaits[0] != 4*time.Second || gotWaits[1] != 6*time.Second {
			t.Fatalf("expected waits [4s, 6s], got %v", gotWaits)
		}
	})
}

func TestWorkflowRateLimitWaitDurationClamping(t *testing.T) {
	t.Run("upper bound clamped at 15s for Retry-After: 120", func(t *testing.T) {
		mu, waits := installMockWorkflowRateLimitSleep(t)
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("Retry-After", "120")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			writeMCPSuccessResponse(w, map[string]any{"ok": true})
		}))
		defer srv.Close()

		g, grant := newWorkflowRateLimitTestGateway(t)
		var sessionCache sync.Map
		if _, err := g.invokeWorkflowToolEntry(
			context.Background(),
			grant,
			makeWorkflowTestToolEntry(srv.URL, "store_product_batch_patch"),
			nil,
			&sessionCache,
		); err != nil {
			t.Fatalf("expected retry to succeed: %v", err)
		}
		mu.Lock()
		gotWaits := append([]time.Duration(nil), (*waits)...)
		mu.Unlock()
		if len(gotWaits) != 1 || gotWaits[0] != 15*time.Second {
			t.Fatalf("expected clamped wait [15s], got %v", gotWaits)
		}
	})

	t.Run("lower bound clamped at 100ms for tiny/zero Retry-After and retryAfterSeconds", func(t *testing.T) {
		mu, waits := installMockWorkflowRateLimitSleep(t)
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch calls.Add(1) {
			case 1:
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
			case 2:
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      2,
					"error": map[string]any{
						"code":    -32005,
						"message": "RATE_LIMITED",
						"data":    map[string]any{"retryAfterSeconds": 0.02},
					},
				})
			default:
				writeMCPSuccessResponse(w, map[string]any{"ok": true})
			}
		}))
		defer srv.Close()

		g, grant := newWorkflowRateLimitTestGateway(t)
		var sessionCache sync.Map
		if _, err := g.invokeWorkflowToolEntry(
			context.Background(),
			grant,
			makeWorkflowTestToolEntry(srv.URL, "store_translation_batch_start"),
			nil,
			&sessionCache,
		); err != nil {
			t.Fatalf("expected retry to succeed: %v", err)
		}
		mu.Lock()
		gotWaits := append([]time.Duration(nil), (*waits)...)
		mu.Unlock()
		if len(gotWaits) != 2 || gotWaits[0] != 100*time.Millisecond || gotWaits[1] != 100*time.Millisecond {
			t.Fatalf("expected lower-clamped waits [100ms, 100ms], got %v", gotWaits)
		}
	})
}

func TestWorkflowRateLimitContextCancellationAbortsBackoffImmediately(t *testing.T) {
	// Use the real defaultWorkflowRateLimitSleep to verify ctx.Done() wakes immediately.
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "10")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	g, grant := newWorkflowRateLimitTestGateway(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(25 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	var sessionCache sync.Map
	_, err := g.invokeWorkflowToolEntry(
		ctx,
		grant,
		makeWorkflowTestToolEntry(srv.URL, "store_product_batch_patch"),
		nil,
		&sessionCache,
	)
	elapsed := time.Since(start)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got: %v", err)
	}
	if elapsed >= 1*time.Second {
		t.Fatalf("expected backoff to abort immediately on cancel, took %v", elapsed)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected no retry after context cancellation, got %d requests", got)
	}
}

func TestWorkflowRateLimitExhaustsMaxRetriesAndUsesExponentialFallback(t *testing.T) {
	t.Run("HTTP 429 without Retry-After uses 1s, 2s, 4s exponential backoff then fails", func(t *testing.T) {
		mu, waits := installMockWorkflowRateLimitSleep(t)
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("bucket empty"))
		}))
		defer srv.Close()

		g, grant := newWorkflowRateLimitTestGateway(t)
		var sessionCache sync.Map
		_, err := g.invokeWorkflowToolEntry(
			context.Background(),
			grant,
			makeWorkflowTestToolEntry(srv.URL, "store_product_batch_patch"),
			nil,
			&sessionCache,
		)
		if err == nil {
			t.Fatal("expected error after exhausting max retries")
		}
		if !strings.Contains(err.Error(), "rate limited after 3 retries") || !strings.Contains(err.Error(), "HTTP 429") {
			t.Fatalf("expected clear rate-limit exhaustion error, got: %v", err)
		}
		if got := calls.Load(); got != 1+workflowMaxRateLimitRetries {
			t.Fatalf("expected %d total attempts (1 + %d retries), got %d", 1+workflowMaxRateLimitRetries, workflowMaxRateLimitRetries, got)
		}
		mu.Lock()
		gotWaits := append([]time.Duration(nil), (*waits)...)
		mu.Unlock()
		wantWaits := []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second}
		if len(gotWaits) != len(wantWaits) {
			t.Fatalf("expected waits %v, got %v", wantWaits, gotWaits)
		}
		for i := range wantWaits {
			if gotWaits[i] != wantWaits[i] {
				t.Fatalf("wait[%d] = %v, want %v (all=%v)", i, gotWaits[i], wantWaits[i], gotWaits)
			}
		}
	})

	t.Run("JSON-RPC -32005 without retryAfter exhausts 3 retries with clear error", func(t *testing.T) {
		mu, waits := installMockWorkflowRateLimitSleep(t)
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      2,
				"error": map[string]any{
					"code":    -32005,
					"message": "MCP write request rate limit exceeded",
				},
			})
		}))
		defer srv.Close()

		g, grant := newWorkflowRateLimitTestGateway(t)
		var sessionCache sync.Map
		_, err := g.invokeWorkflowToolEntry(
			context.Background(),
			grant,
			makeWorkflowTestToolEntry(srv.URL, "store_product_seo_batch_update"),
			nil,
			&sessionCache,
		)
		if err == nil {
			t.Fatal("expected error after exhausting max retries on -32005")
		}
		if !strings.Contains(err.Error(), "rate limited after 3 retries") || !strings.Contains(err.Error(), "-32005") {
			t.Fatalf("expected clear JSON-RPC rate-limit error, got: %v", err)
		}
		if got := calls.Load(); got != 1+workflowMaxRateLimitRetries {
			t.Fatalf("expected %d total attempts, got %d", 1+workflowMaxRateLimitRetries, got)
		}
		mu.Lock()
		gotWaits := append([]time.Duration(nil), (*waits)...)
		mu.Unlock()
		wantWaits := []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second}
		if len(gotWaits) != len(wantWaits) {
			t.Fatalf("expected exponential waits %v, got %v", wantWaits, gotWaits)
		}
		for i := range wantWaits {
			if gotWaits[i] != wantWaits[i] {
				t.Fatalf("wait[%d] = %v, want %v", i, gotWaits[i], wantWaits[i])
			}
		}
	})
}

func TestWorkflowRateLimitDoesNotRetryNonRateLimitErrors(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		wantCalls int32
	}{
		{name: "HTTP 401 unauthorized", status: http.StatusUnauthorized, body: `{"error":"unauthorized"}`, wantCalls: 1},
		{name: "HTTP 403 forbidden", status: http.StatusForbidden, body: `{"error":"forbidden"}`, wantCalls: 1},
		{name: "HTTP 500 internal server error", status: http.StatusInternalServerError, body: `boom`, wantCalls: 1},
		{name: "HTTP 400 bad request (initialize also fails)", status: http.StatusBadRequest, body: `bad request`, wantCalls: 2},
		{name: "JSON-RPC -32602 invalid params", status: http.StatusOK, body: `{"jsonrpc":"2.0","id":2,"error":{"code":-32602,"message":"Invalid params"}}`, wantCalls: 1},
		{name: "JSON-RPC -32603 internal error", status: http.StatusOK, body: `{"jsonrpc":"2.0","id":2,"error":{"code":-32603,"message":"Internal error"}}`, wantCalls: 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mu, waits := installMockWorkflowRateLimitSleep(t)
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			g, grant := newWorkflowRateLimitTestGateway(t)
			var sessionCache sync.Map
			_, err := g.invokeWorkflowToolEntry(
				context.Background(),
				grant,
				makeWorkflowTestToolEntry(srv.URL, "store_product_batch_patch"),
				nil,
				&sessionCache,
			)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if got := calls.Load(); got != tc.wantCalls {
				t.Fatalf("expected %d request(s) for %s, got %d", tc.wantCalls, tc.name, got)
			}
			mu.Lock()
			nWaits := len(*waits)
			mu.Unlock()
			if nWaits != 0 {
				t.Fatalf("expected 0 rate-limit sleeps for %s, got %d", tc.name, nWaits)
			}
		})
	}
}
