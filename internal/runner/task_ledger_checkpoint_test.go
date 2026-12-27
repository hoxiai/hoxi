package runner

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestRestartCheckpointCapturesInterruptedToolsSubagentsAndSchedules(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := initTestGitRepo(t)
	storeDir := filepath.Join(hoxiHome, "sessions")
	svc := NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), storeDir)
	t.Cleanup(svc.CloseAll)

	rec, _, err := svc.CreateSession(CreateSessionRequest{
		Title:     "Long Site Build",
		Directory: wsDir,
		Runtime:   string(RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	nowMs := time.Now().UnixMilli()
	svc.store.UpsertTurnInfo(rec.ID, MessageInfo{
		ID:        "msg_u_1",
		SessionID: rec.ID,
		Role:      "user",
		Time:      MessageTime{Created: nowMs - 5000},
	})
	svc.store.UpsertTurnPart(rec.ID, MessagePart{
		ID: "prt_u_1", SessionID: rec.ID, MessageID: "msg_u_1", Type: "text", Text: "Build catalog",
	})
	svc.store.UpsertTurnInfo(rec.ID, MessageInfo{
		ID:        "msg_a_1",
		SessionID: rec.ID,
		Role:      "assistant",
		Time:      MessageTime{Created: nowMs - 4000},
	})
	for _, part := range []MessagePart{
		{
			ID:        "prt_sch_active",
			SessionID: rec.ID,
			MessageID: "msg_a_1",
			Type:      "tool",
			CallID:    "call_sch_keep",
			Tool:      "schedule",
			State: &ToolState{
				Status: "completed",
				Input: map[string]any{
					"DurationSeconds": float64(45),
					"Prompt":          "Check batch publish progress",
				},
			},
		},
		{
			ID:        "prt_sch_cancelled",
			SessionID: rec.ID,
			MessageID: "msg_a_1",
			Type:      "tool",
			CallID:    "call_sch_drop",
			Tool:      "schedule",
			State: &ToolState{
				Status: "completed",
				Input: map[string]any{
					"CronExpression": "*/5 * * * *",
					"Prompt":         "Cancelled watcher",
				},
			},
		},
		{
			ID:        "prt_cancel",
			SessionID: rec.ID,
			MessageID: "msg_a_1",
			Type:      "tool",
			CallID:    "call_kill",
			Tool:      "manage_task",
			State: &ToolState{
				Status: "completed",
				Input: map[string]any{
					"Action": "kill",
					"TaskId": "call_sch_drop",
				},
			},
		},
		{
			ID:        "prt_sub",
			SessionID: rec.ID,
			MessageID: "msg_a_1",
			Type:      "tool",
			CallID:    "call_sub_1",
			Tool:      "invoke_subagent",
			State: &ToolState{
				Status: "running",
				Input: map[string]any{
					"Role":   "Product Copywriter",
					"Prompt": "Draft 10 product specs",
				},
			},
		},
		{
			ID:        "prt_mcp",
			SessionID: rec.ID,
			MessageID: "msg_a_1",
			Type:      "tool",
			CallID:    "call_mcp_write",
			Tool:      "demo_product_save_draft",
			State: &ToolState{
				Status: "running",
				Input: map[string]any{
					"title": "Heavy-Duty Gusset Pouch",
				},
			},
		},
	} {
		svc.store.UpsertTurnPart(rec.ID, part)
	}

	svc.recordInflightTurn(InflightTurnEntry{
		SessionID:  rec.ID,
		Runtime:    string(RuntimeAntigravity),
		ExternalID: "conv_ext_1",
		UserMsgID:  "msg_u_1",
		AsstMsgID:  "msg_a_1",
		PromptText: "Build catalog",
		StartedAt:  nowMs - 5000,
		UpdatedAt:  nowMs,
	})

	// Simulate active process + timed-out external bridge call.
	var closeOnce sync.Once
	ap := &activeProcess{sessionID: rec.ID, runtime: string(RuntimeAntigravity), done: make(chan struct{})}
	ap.cancel = func() { closeOnce.Do(func() { close(ap.done) }) }
	svc.mu.Lock()
	svc.procs[rec.ID] = ap
	svc.mu.Unlock()

	drainedCtx, cancel := context.WithCancel(context.Background())
	cancel()
	svc.PrepareForRestartWithExternalInflight(drainedCtx, map[string][]InterruptedToolCall{
		rec.ID: {{
			Tool:      "demo_remote_publish",
			Server:    "demo-mcp",
			Uncertain: true,
		}},
	})

	entry, ok := svc.ledger.GetEntry(rec.ID)
	if !ok || !entry.GracefulRestart {
		t.Fatalf("expected graceful restart ledger entry, got ok=%v entry=%+v", ok, entry)
	}
	prompt := buildRestartContinuationPrompt(entry)
	for _, want := range []string{
		"<restart_recovery_checkpoint>",
		"demo_product_save_draft",
		"demo_remote_publish (server: demo-mcp)",
		"MAY HAVE COMMITTED REMOTELY",
		"Product Copywriter: Draft 10 product specs",
		"timer=45s: Check batch publish progress",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected continuation prompt to contain %q, got:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "Cancelled watcher") {
		t.Fatalf("expected cancelled schedule not to be listed in recovery prompt:\n%s", prompt)
	}
}
