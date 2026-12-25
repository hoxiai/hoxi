package gateway

import (
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/runner"
)

func TestBuildParentContextBrief(t *testing.T) {
	rec := runner.SessionRecord{
		ID:           "ses_parent",
		Title:        "Add OAuth callback validation",
		Mode:         "build",
		WorktreePath: "/repo/worktree",
		Turns: []runner.MessageTurn{
			{
				Info:  runner.MessageInfo{ID: "u1", Role: "user"},
				Parts: []runner.MessagePart{{Type: "text", Text: "Implement strict state token verification in OAuth callback"}},
			},
			{
				Info: runner.MessageInfo{ID: "a1", Role: "assistant"},
				Parts: []runner.MessagePart{
					{
						Type: "tool",
						Tool: "todowrite",
						State: &runner.ToolState{
							Status: "completed",
							Input: map[string]interface{}{
								"todos": []interface{}{
									map[string]interface{}{"id": "1", "content": "Verify state nonce", "status": "completed"},
									map[string]interface{}{"id": "2", "content": "Add unit tests", "status": "in_progress"},
								},
							},
						},
					},
					{
						Type: "tool",
						Tool: "edit",
						State: &runner.ToolState{
							Status: "completed",
							Input:  map[string]interface{}{"filePath": "/repo/worktree/internal/auth/callback.go"},
						},
					},
					{
						Type: "text",
						Text: "Updated callback handler to verify the signed state nonce.",
					},
				},
			},
			{
				Info:  runner.MessageInfo{ID: "u2", Role: "user", SteerDelivery: "not_delivered"},
				Parts: []runner.MessagePart{{Type: "text", Text: "abandoned undelivered steer should be omitted"}},
			},
		},
	}

	brief := buildParentContextBrief(rec)
	for _, want := range []string{
		"Parent session: Add OAuth callback validation (mode: build)",
		"Implement strict state token verification",
		"Latest parent progress: Updated callback handler",
		"[completed] Verify state nonce",
		"[in_progress] Add unit tests",
		"internal/auth/callback.go",
	} {
		if !strings.Contains(brief, want) {
			t.Fatalf("brief missing %q:\n%s", want, brief)
		}
	}
	if strings.Contains(brief, "abandoned undelivered steer") {
		t.Fatalf("undelivered steer must not leak into parent context brief:\n%s", brief)
	}
	if len([]rune(brief)) > maxParentBriefRunes+1 {
		t.Fatalf("brief exceeded rune budget: %d", len([]rune(brief)))
	}
}
