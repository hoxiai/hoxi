package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/hoxiai/hoxi/internal/runner"
)

func TestGatewayNativeDefaultAutoModelEndToEnd(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	t.Setenv("XDG_DATA_HOME", filepath.Join(t.TempDir(), "xdg-data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "xdg-config"))
	project := initGatewayGitRepo(t)

	var (
		reqMu     sync.Mutex
		gotModels []string
		gotAuths  []string
	)
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(raw, &body)
		reqMu.Lock()
		gotModels = append(gotModels, body.Model)
		gotAuths = append(gotAuths, r.Header.Get("Authorization"))
		reqMu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(
			"data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"Preview bug fixed.\"},\"finish_reason\":null}]}\n\n" +
				"data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":4}}\n\n" +
				"data: [DONE]\n\n",
		))
	}))
	defer mockLLM.Close()

	modelsDoc := map[string]any{
		"model": "mock-gw/gpt-default",
		"provider": map[string]any{
			"mock-gw": map[string]any{
				"npm": "@ai-sdk/openai-compatible",
				"options": map[string]any{
					"baseURL": mockLLM.URL + "/v1",
					"apiKey":  "sk-mock-default",
				},
				"models": map[string]any{
					"gpt-default": map[string]any{"name": "GPT Default"},
				},
			},
		},
	}
	rawCfg, err := json.Marshal(modelsDoc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hoxiHome, "models.json"), rawCfg, 0o600); err != nil {
		t.Fatal(err)
	}

	gw := New(0, "test-pass", project, nil, nil)
	t.Cleanup(gw.CloseBrowser)

	// Direct native session with empty ProviderID/ModelID.
	info, status, err := gw.runner.CreateConversation(context.Background(), runner.CreateSessionRequest{
		Title:       "PM · 素材预览修复",
		Directory:   project,
		Mode:        "build",
		SandboxMode: "worktree",
	}, project)
	if err != nil || status != http.StatusOK {
		t.Fatalf("CreateConversation: status=%d err=%v", status, err)
	}
	if info.ProviderID != "auto" || info.ModelID != "" {
		t.Fatalf("expected newly created native session to hold auto/, got %q/%q", info.ProviderID, info.ModelID)
	}

	reply, err := gw.runner.RunPromptAndWait(context.Background(), info.ID, runner.PromptRequest{
		Text:  "请修复素材弹窗上传后预览裂图问题",
		Agent: "build",
	})
	if err != nil {
		t.Fatalf("RunPromptAndWait failed (should resolve auto/ to mock-gw/gpt-default): %v", err)
	}
	if reply != "Preview bug fixed." {
		t.Fatalf("reply = %q, want %q", reply, "Preview bug fixed.")
	}
	rec, ok := gw.runner.Store().Get(info.ID)
	if !ok || rec.ProviderID != "mock-gw" || rec.ModelID != "gpt-default" {
		t.Fatalf("expected session materialized to mock-gw/gpt-default, got ok=%v %q/%q", ok, rec.ProviderID, rec.ModelID)
	}

	reqMu.Lock()
	defer reqMu.Unlock()
	if len(gotModels) == 0 {
		t.Fatal("expected a native model request")
	}
	for i, m := range gotModels {
		if m != "gpt-default" {
			t.Fatalf("call %d model = %q, want gpt-default", i, m)
		}
		if gotAuths[i] != "Bearer sk-mock-default" {
			t.Fatalf("call %d auth = %q, want Bearer sk-mock-default", i, gotAuths[i])
		}
	}
}
