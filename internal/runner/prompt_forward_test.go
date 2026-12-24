package runner

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestForwardedPromptAdmission(t *testing.T) {
	root := initTestGitRepo(t)
	svc := NewService(root, worktree.NewManager(root), statusbar.NewTracker(), filepath.Join(t.TempDir(), "sessions"))
	t.Cleanup(svc.CloseAll)
	svc.SetNativeEngine(&scriptedNativeEngine{runFn: func(_ context.Context, req NativeTurnRequest) error {
		req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
		return nil
	}})
	info := createSandboxSession(t, svc, string(RuntimeNative), root, "local")
	request := PromptRequest{Runtime: "native", ClientRequestID: "forward-1", Text: "quoted reply",
		Model: &PromptModel{ProviderID: "test", ModelID: "chat"}}
	regular := PromptRequestDigest(info.ID, request)
	request.Forwarded = true
	if regular == PromptRequestDigest(info.ID, request) {
		t.Fatal("ordinary and idle-only requests need distinct receipts")
	}
	if code, err := svc.startPrompt(context.Background(), info.ID, "", request); code != http.StatusConflict || err == nil {
		t.Fatalf("missing confirmed directory accepted: %v %v", code, err)
	}
	if _, _, err := svc.SetSessionAutoArchived(info.ID, 100); err != nil {
		t.Fatal(err)
	}
	if code, err := svc.startPrompt(context.Background(), info.ID, root, request); code != http.StatusConflict || err == nil {
		t.Fatalf("archived target accepted: %v %v", code, err)
	}
	if _, _, err := svc.SetSessionAutoArchived(info.ID, 0); err != nil {
		t.Fatal(err)
	}
	if code, err := svc.startPrompt(context.Background(), info.ID, root, request); code != http.StatusOK || err != nil {
		t.Fatalf("idle target rejected: %v %v", code, err)
	}
	if _, receipt, err := svc.startPromptWithReceipt(context.Background(), info.ID, root, request); err != nil || !receipt.Deduplicated {
		t.Fatalf("forward not deduplicated: %+v %v", receipt, err)
	}
}
