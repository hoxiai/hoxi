package runner

import (
	"context"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

type defaultModelCaptureEngine struct {
	mu     sync.Mutex
	req    NativeTurnRequest
	events []NativeEvent
}

func (e *defaultModelCaptureEngine) RunTurn(_ context.Context, req NativeTurnRequest) error {
	e.mu.Lock()
	e.req = req
	evts := append([]NativeEvent(nil), e.events...)
	e.mu.Unlock()
	for _, ev := range evts {
		if req.Emit != nil {
			req.Emit(ev)
		}
	}
	return nil
}

func (e *defaultModelCaptureEngine) Summarize(_ context.Context, _, _, _ string) (string, error) {
	return "", nil
}

type stubDefaultModelStreamClient struct {
	targets map[string]llm.StreamTarget
}

func (s *stubDefaultModelStreamClient) ResolveStreamTarget(providerID, modelID string) llm.StreamTarget {
	if s != nil && s.targets != nil {
		if t, ok := s.targets[providerID+"/"+modelID]; ok {
			return t
		}
	}
	return llm.StreamTarget{ProviderID: providerID, ModelID: modelID}
}

func (s *stubDefaultModelStreamClient) OpenStream(context.Context, llm.StreamHTTPRequest) (*http.Response, error) {
	return nil, llm.ErrUnavailable
}

func TestNativeTurnMaterializesDefaultAutoModel(t *testing.T) {
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	svc.SetStreamClient(&stubDefaultModelStreamClient{
		targets: map[string]llm.StreamTarget{
			"auto/": {
				ProviderID:  "ainode-pro",
				ModelID:     "gpt-6.2-sol",
				BaseURL:     "https://api.ainode.invalid/v1",
				HasEndpoint: true,
			},
		},
	})
	eng := &defaultModelCaptureEngine{
		events: []NativeEvent{
			{Kind: NativeEventTextStart, PartID: "t1"},
			{Kind: NativeEventTextDelta, PartID: "t1", Text: "Fixed."},
			{Kind: NativeEventTextEnd, PartID: "t1", Text: "Fixed."},
		},
	}
	svc.SetNativeEngine(eng)

	info, status, err := svc.CreateConversation(context.Background(), CreateSessionRequest{
		Title:       "PM · 修复裂图",
		Directory:   ws,
		SandboxMode: "local",
	}, ws)
	if err != nil || status != http.StatusOK {
		t.Fatalf("CreateConversation: status=%d err=%v", status, err)
	}
	if info.ProviderID != "auto" || info.ModelID != "" {
		t.Fatalf("expected initial native session auto/, got %q/%q", info.ProviderID, info.ModelID)
	}

	evts, unsub := svc.Subscribe(info.ID)
	defer unsub()

	summary, err := svc.RunPromptAndWait(context.Background(), info.ID, PromptRequest{
		Text:  "修复素材弹窗预览裂图",
		Agent: "build",
	})
	if err != nil {
		t.Fatalf("RunPromptAndWait failed: %v", err)
	}
	if summary != "Fixed." {
		t.Fatalf("summary = %q, want Fixed.", summary)
	}

	eng.mu.Lock()
	gotReq := eng.req
	eng.mu.Unlock()
	if gotReq.ProviderID != "ainode-pro" || gotReq.ModelID != "gpt-6.2-sol" {
		t.Fatalf("NativeEngine.RunTurn received %q/%q, want ainode-pro/gpt-6.2-sol", gotReq.ProviderID, gotReq.ModelID)
	}

	rec, ok := svc.Store().Get(info.ID)
	if !ok {
		t.Fatal("session missing from store")
	}
	if rec.ProviderID != "ainode-pro" || rec.ModelID != "gpt-6.2-sol" {
		t.Fatalf("session metadata not materialized: got %q/%q, want ainode-pro/gpt-6.2-sol", rec.ProviderID, rec.ModelID)
	}
	if len(rec.Turns) < 2 {
		t.Fatalf("expected user + assistant turns, got %d", len(rec.Turns))
	}
	if rec.Turns[0].Info.ProviderID != "ainode-pro" || rec.Turns[0].Info.ModelID != "gpt-6.2-sol" {
		t.Fatalf("user turn stamped with %q/%q, want ainode-pro/gpt-6.2-sol", rec.Turns[0].Info.ProviderID, rec.Turns[0].Info.ModelID)
	}
	if rec.Turns[1].Info.ProviderID != "ainode-pro" || rec.Turns[1].Info.ModelID != "gpt-6.2-sol" {
		t.Fatalf("assistant turn stamped with %q/%q, want ainode-pro/gpt-6.2-sol", rec.Turns[1].Info.ProviderID, rec.Turns[1].Info.ModelID)
	}

	sawUpdated := false
	deadline := time.After(500 * time.Millisecond)
	for !sawUpdated {
		select {
		case evt := <-evts:
			if evt.Type == "session.updated" {
				if si, ok := evt.Properties["info"].(SessionInfo); ok && si.ProviderID == "ainode-pro" && si.ModelID == "gpt-6.2-sol" {
					sawUpdated = true
				}
			}
		case <-deadline:
			t.Fatal("expected session.updated event after materializing auto/ to ainode-pro/gpt-6.2-sol")
		}
	}
}

func TestNativeTurnResolvesHoxiAutoPoolWithoutClobberingSessionSelector(t *testing.T) {
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	svc.SetStreamClient(&stubDefaultModelStreamClient{
		targets: map[string]llm.StreamTarget{
			"hoxi-auto/daily": {
				ProviderID:  "google",
				ModelID:     "gemini-2.5-flash",
				BaseURL:     "https://generativelanguage.googleapis.com/v1beta",
				HasEndpoint: true,
			},
		},
	})
	eng := &defaultModelCaptureEngine{
		events: []NativeEvent{
			{Kind: NativeEventTextStart, PartID: "t1"},
			{Kind: NativeEventTextDelta, PartID: "t1", Text: "Done."},
			{Kind: NativeEventTextEnd, PartID: "t1", Text: "Done."},
		},
	}
	svc.SetNativeEngine(eng)

	info, _, err := svc.CreateConversation(context.Background(), CreateSessionRequest{
		Title:       "Auto Pool Session",
		Directory:   ws,
		SandboxMode: "local",
	}, ws)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	if _, err := svc.RunPromptAndWait(context.Background(), info.ID, PromptRequest{
		Text:  "check pool",
		Agent: "build",
		Model: &PromptModel{ProviderID: "hoxi-auto", ModelID: "daily"},
	}); err != nil {
		t.Fatalf("RunPromptAndWait: %v", err)
	}

	eng.mu.Lock()
	gotReq := eng.req
	eng.mu.Unlock()
	if gotReq.ProviderID != "google" || gotReq.ModelID != "gemini-2.5-flash" {
		t.Fatalf("NativeEngine.RunTurn received %q/%q, want google/gemini-2.5-flash", gotReq.ProviderID, gotReq.ModelID)
	}

	rec, ok := svc.Store().Get(info.ID)
	if !ok {
		t.Fatal("session missing from store")
	}
	if rec.ProviderID != "hoxi-auto" || rec.ModelID != "daily" {
		t.Fatalf("expected session record to retain hoxi-auto/daily pool selector, got %q/%q", rec.ProviderID, rec.ModelID)
	}
	if len(rec.Turns) < 2 || rec.Turns[1].Info.ProviderID != "google" || rec.Turns[1].Info.ModelID != "gemini-2.5-flash" {
		t.Fatalf("expected turn message to record concrete google/gemini-2.5-flash, got %+v", rec.Turns)
	}
}

func TestNativeTurnPreservesAutoWhenStreamTargetHasNoEndpoint(t *testing.T) {
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	svc.SetStreamClient(&stubDefaultModelStreamClient{})
	eng := &defaultModelCaptureEngine{
		events: []NativeEvent{
			{Kind: NativeEventTextStart, PartID: "t1"},
			{Kind: NativeEventTextDelta, PartID: "t1", Text: "Stub."},
			{Kind: NativeEventTextEnd, PartID: "t1", Text: "Stub."},
		},
	}
	svc.SetNativeEngine(eng)

	info, _, err := svc.CreateConversation(context.Background(), CreateSessionRequest{
		Title:       "No Endpoint Session",
		Directory:   ws,
		SandboxMode: "local",
	}, ws)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	if _, err := svc.RunPromptAndWait(context.Background(), info.ID, PromptRequest{
		Text:  "hello",
		Agent: "build",
	}); err != nil {
		t.Fatalf("RunPromptAndWait: %v", err)
	}
	eng.mu.Lock()
	gotReq := eng.req
	eng.mu.Unlock()
	if gotReq.ProviderID != "auto" || gotReq.ModelID != "" {
		t.Fatalf("expected unresolved auto/ passed through when HasEndpoint=false, got %q/%q", gotReq.ProviderID, gotReq.ModelID)
	}
}
