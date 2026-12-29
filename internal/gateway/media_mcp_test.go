package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/provider"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestMediaMCPProtocolToolsAndStructuredMissingCapability(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)
	ws := t.TempDir()

	// Tiny 1x1 PNG returned by mocked upstream image endpoint.
	tinyPNG, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"b64_json": base64.StdEncoding.EncodeToString(tinyPNG)},
			},
		})
	}))
	defer upstream.Close()

	modelsJSON := `{
  "provider": {
    "local-img": {
      "options": {
        "baseURL": "` + upstream.URL + `/v1",
        "apiKey": "sk-test-img"
      },
      "models": {
        "gpt-image-1": {"name": "GPT Image 1", "modality": "image"}
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(home, "models.json"), []byte(modelsJSON), 0o600); err != nil {
		t.Fatalf("write models.json: %v", err)
	}

	runnerSvc := runner.NewService(ws, worktree.NewManager(ws), statusbar.NewTracker(), filepath.Join(home, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	provSvc := provider.NewService(0, "", ws, nil)
	gw := NewExtensionTestGateway(ws, runnerSvc, nil)
	gw.providers = provSvc
	gw.SetWSBaseURL("ws://127.0.0.1:5490")
	gw.registerMediaRoutes()
	runnerSvc.SetMediaMCPProvider(gw.issueMediaMCPEntry)
	t.Cleanup(gw.closeBrowserMCP)

	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "External CLI Media MCP",
		Directory: ws,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rec, _ := runnerSvc.Store().Meta(info.ID)
	entry, cleanup := gw.issueMediaMCPEntry(rec, "build", "msg_media_1")
	defer cleanup()
	authHdr := entry["headers"].(map[string]string)["Authorization"]

	postMCP := func(body any, headers map[string]string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5490"+mediaMCPPath, strings.NewReader(string(raw)))
		req.Host = "127.0.0.1:5490"
		req.RemoteAddr = "127.0.0.1:22334"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", authHdr)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		gw.mux.ServeHTTP(w, req)
		return w
	}

	// 1. Remote tunnel requests MUST be rejected with 403.
	remoteReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5490"+mediaMCPPath, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	remoteReq = remoteReq.WithContext(context.WithValue(remoteReq.Context(), remoteSourceKey{}, "tunnel"))
	remoteReq.Host = "127.0.0.1:5490"
	remoteReq.RemoteAddr = "127.0.0.1:22334"
	remoteReq.Header.Set("Content-Type", "application/json")
	remoteReq.Header.Set("Accept", "application/json")
	remoteReq.Header.Set("Authorization", authHdr)
	remoteW := httptest.NewRecorder()
	gw.mux.ServeHTTP(remoteW, remoteReq)
	if remoteW.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for remote media MCP, got %d", remoteW.Code)
	}

	// 2. initialize identifies hoxi-media server.
	initW := postMCP(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}, nil)
	if initW.Code != http.StatusOK || !strings.Contains(initW.Body.String(), runner.BuiltInMediaMCPServerName) {
		t.Fatalf("unexpected initialize response (%d): %s", initW.Code, initW.Body.String())
	}

	// 3. tools/list exposes hoxi_image, hoxi_video, hoxi_speech, hoxi_media_models.
	listW := postMCP(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"}, nil)
	if listW.Code != http.StatusOK {
		t.Fatalf("tools/list HTTP %d: %s", listW.Code, listW.Body.String())
	}
	for _, tool := range []string{
		runner.BuiltInMediaImageToolName,
		runner.BuiltInMediaVideoToolName,
		runner.BuiltInMediaSpeechToolName,
		runner.BuiltInMediaModelsToolName,
	} {
		if !strings.Contains(listW.Body.String(), tool) {
			t.Fatalf("expected tool %s in tools/list, got %s", tool, listW.Body.String())
		}
	}

	// 4. hoxi_media_models returns cached capabilities well under 500ms.
	_ = postMCP(map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": runner.BuiltInMediaModelsToolName, "arguments": map[string]any{"kind": "image"}},
	}, nil)
	start := time.Now()
	modelsW := postMCP(map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{"name": runner.BuiltInMediaModelsToolName, "arguments": map[string]any{"kind": "image"}},
	}, nil)
	dur := time.Since(start)
	if modelsW.Code != http.StatusOK || dur >= 500*time.Millisecond {
		t.Fatalf("cached hoxi_media_models failed or exceeded 500ms (%v): %s", dur, modelsW.Body.String())
	}
	if !strings.Contains(modelsW.Body.String(), "gpt-image-1") || !strings.Contains(modelsW.Body.String(), `"cached":true`) {
		t.Fatalf("unexpected hoxi_media_models payload: %s", modelsW.Body.String())
	}

	// 5. hoxi_video & hoxi_speech return structured missingCapability when unconfigured.
	vidW := postMCP(map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "tools/call",
		"params": map[string]any{"name": runner.BuiltInMediaVideoToolName, "arguments": map[string]any{"prompt": "sunset over ocean"}},
	}, nil)
	if !strings.Contains(vidW.Body.String(), `"missingCapability":"video"`) || !strings.Contains(vidW.Body.String(), `"configured":false`) {
		t.Fatalf("expected structured missingCapability for video, got %s", vidW.Body.String())
	}
	ttsW := postMCP(map[string]any{
		"jsonrpc": "2.0", "id": 6, "method": "tools/call",
		"params": map[string]any{"name": runner.BuiltInMediaSpeechToolName, "arguments": map[string]any{"text": "hello world"}},
	}, nil)
	if !strings.Contains(ttsW.Body.String(), `"missingCapability":"speech"`) || !strings.Contains(ttsW.Body.String(), `"configured":false`) {
		t.Fatalf("expected structured missingCapability for speech, got %s", ttsW.Body.String())
	}

	// 6. hoxi_image executes via local configured provider and saves output into workspace.
	imgW := postMCP(map[string]any{
		"jsonrpc": "2.0", "id": 7, "method": "tools/call",
		"params": map[string]any{
			"name": runner.BuiltInMediaImageToolName,
			"arguments": map[string]any{
				"prompt":     "minimalist white studio mug",
				"outputPath": "out/mug.png",
			},
		},
	}, nil)
	if imgW.Code != http.StatusOK || !strings.Contains(imgW.Body.String(), `"isError":false`) {
		t.Fatalf("expected hoxi_image success, got (%d): %s", imgW.Code, imgW.Body.String())
	}
	if _, err := os.Stat(filepath.Join(ws, "out", "mug.png")); err != nil {
		t.Fatalf("expected generated image written to workspace out/mug.png: %v", err)
	}
}

func TestMediaMCPActiveCallsStartedAtAndCancelledNotification(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)
	ws := t.TempDir()

	inFlight := make(chan struct{})
	cancelledUpstream := make(chan struct{})
	testDone := make(chan struct{})
	var inFlightOnce, cancelOnce sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Drain request body so net/http starts background read to detect client disconnect.
		_, _ = io.Copy(io.Discard, r.Body)
		inFlightOnce.Do(func() { close(inFlight) })
		select {
		case <-r.Context().Done():
			cancelOnce.Do(func() { close(cancelledUpstream) })
		case <-testDone:
		}
	}))
	defer func() {
		close(testDone)
		upstream.Close()
	}()

	modelsJSON := `{
  "provider": {
    "local-img": {
      "options": {
        "baseURL": "` + upstream.URL + `/v1",
        "apiKey": "sk-test-cancel"
      },
      "models": {
        "gpt-image-1": {"name": "GPT Image 1", "modality": "image"}
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(home, "models.json"), []byte(modelsJSON), 0o600); err != nil {
		t.Fatalf("write models.json: %v", err)
	}

	runnerSvc := runner.NewService(ws, worktree.NewManager(ws), statusbar.NewTracker(), filepath.Join(home, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	provSvc := provider.NewService(0, "", ws, nil)
	gw := NewExtensionTestGateway(ws, runnerSvc, nil)
	gw.providers = provSvc
	gw.SetWSBaseURL("ws://127.0.0.1:5499")
	gw.registerMediaRoutes()

	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title: "Media MCP Cancel Test", Directory: ws, Runtime: string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := runnerSvc.Store().Meta(info.ID)
	entry, cleanup := gw.issueMediaMCPEntry(rec, "build", "msg_media_cancel")
	defer cleanup()
	authHdr := entry["headers"].(map[string]string)["Authorization"]

	postMCP := func(body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5499"+mediaMCPPath, strings.NewReader(string(raw)))
		req.Host = "127.0.0.1:5499"
		req.RemoteAddr = "127.0.0.1:22334"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", authHdr)
		w := httptest.NewRecorder()
		gw.mux.ServeHTTP(w, req)
		return w
	}

	doneCall := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		doneCall <- postMCP(map[string]any{
			"jsonrpc": "2.0",
			"id":      99,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      runner.BuiltInMediaImageToolName,
				"arguments": map[string]any{"prompt": "slow image"},
			},
		})
	}()

	select {
	case <-inFlight:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for media MCP call to reach upstream")
	}

	// Verify activeCalls() preserves the original startedAt timestamp and tool name.
	snap1 := gw.mediaMCP.activeCalls()
	if len(snap1) != 1 || snap1[0].ToolName != runner.BuiltInMediaImageToolName || snap1[0].StartedAt.IsZero() {
		t.Fatalf("unexpected activeCalls snapshot #1: %+v", snap1)
	}
	time.Sleep(35 * time.Millisecond)
	snap2 := gw.mediaMCP.activeCalls()
	if len(snap2) != 1 || !snap2[0].StartedAt.Equal(snap1[0].StartedAt) {
		t.Fatalf("expected stable StartedAt across polls: %v vs %v", snap1[0].StartedAt, snap2[0].StartedAt)
	}

	// Send notifications/cancelled for requestId=99 and verify the in-flight call cancels promptly!
	cancelW := postMCP(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/cancelled",
		"params":  map[string]any{"requestId": 99},
	})
	if cancelW.Code != http.StatusAccepted {
		t.Fatalf("notifications/cancelled HTTP %d: %s", cancelW.Code, cancelW.Body.String())
	}

	select {
	case <-cancelledUpstream:
	case <-time.After(3 * time.Second):
		t.Fatal("expected notifications/cancelled to cancel in-flight upstream media request")
	}
	select {
	case <-doneCall:
	case <-time.After(3 * time.Second):
		t.Fatal("expected cancelled media MCP call to finish promptly")
	}
}
