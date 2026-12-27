package gateway

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi-agent/agent"
	"github.com/hoxiai/hoxi/internal/llm"
	"github.com/hoxiai/hoxi/internal/runner"
)

func TestNativeSubtaskCLIModelUsesNativeTools(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HOXI_HOME", t.TempDir())
	_, supported := any(&agent.TurnRequest{}).(subtaskTransportHost)
	for _, tc := range []struct{ name, role, action, failure string }{
		{"read", "explore", `{"tool":"read","input":{"filePath":"note.txt"}}`, ""},
		{"read-only", "explore", `{"tool":"write","input":{"filePath":"note.txt","content":"bad"}}`, "unavailable"},
		{"approval", "general", `{"tool":"bash","input":{"command":"echo no"}}`, ""},
		{"task-denied", "explore", `{"answer":"must not run"}`, "task admission denied"},
		{"unavailable", "scout", "", "CLI disconnected"},
		{"malformed", "review", `{"answer":"ok"} {"tool":"read","input":{}}`, "structured response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("read-via-native-42"), 0600); err != nil {
				t.Fatal(err)
			}
			const model = "gemini-4-neon-xhigh"
			stream := &hostScopeStream{}
			stream.call = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c_task","function":{"name":"task","arguments":"{\"subagent_type\":\"` + tc.role + `\",\"model\":\"other/ignore\",\"description\":\"check\",\"prompt\":\"inspect\"}"}}]}}]}`
			native := newGatewayNativeAgent(stream, nil, nil, nil, func() map[string]any {
				return map[string]any{"agent": map[string]any{tc.role: map[string]any{"model": "antigravity/" + model}}}
			}, nil)
			sid := "ses_cli_" + tc.name
			t.Cleanup(func() { native.ForgetSession(sid) })
			var cliSteps, admitted, permitted, starts, ends, usage int
			var toolErr, result string
			err := native.RunTurn(t.Context(), runner.NativeTurnRequest{
				SessionID: sid, WorktreeDir: dir, ProviderID: "primary", ModelID: "parent", Mode: "build", UserPrompt: "delegate",
				PermissionHook: func(_ context.Context, pr runner.NativePermissionRequest) error {
					if pr.ToolName == "task" {
						admitted++
						if !strings.Contains(string(pr.Input), "antigravity/"+model) || strings.Contains(string(pr.Input), "other/ignore") {
							t.Errorf("task permission did not identify the actual model: %s", pr.Input)
						}
						if tc.name == "task-denied" {
							return errors.New(tc.failure)
						}
						return nil
					}
					permitted++
					if pr.ToolName == "bash" {
						return errors.New("blocked-by-native-approval")
					}
					return nil
				},
				SubtaskCLI: func(role, p, m string) (runner.SubtaskCLICompletion, error) {
					if role != tc.role || p != "antigravity" || m != model {
						t.Errorf("wrong binding: %s %s/%s", role, p, m)
					}
					return func(_ context.Context, prompt string) (string, llm.TokenUsage, error) {
						cliSteps++
						if tc.action == "" {
							return "", llm.TokenUsage{}, errors.New(tc.failure)
						}
						if cliSteps == 1 {
							return tc.action, llm.TokenUsage{Input: 17}, nil
						}
						want := "read-via-native-42"
						if tc.role == "general" {
							want = "blocked-by-native-approval"
						}
						if !strings.Contains(prompt, want) {
							t.Errorf("native tool result %q missing", want)
						}
						return `{"answer":"child report"}`, llm.TokenUsage{}, nil
					}, nil
				},
				Emit: func(evt runner.NativeEvent) {
					switch evt.Kind {
					case runner.NativeEventSubtaskStart:
						starts++
						if evt.Metadata["model"] != "antigravity/"+model || evt.Metadata["routing"] != "agent_config" {
							t.Errorf("wrong task metadata: %+v", evt.Metadata)
						}
					case runner.NativeEventSubtaskEnd:
						ends++
					case runner.NativeEventTurnUsage:
						if evt.ParentCallID != "" && evt.Usage != nil {
							usage += evt.Usage.Input
						}
					case runner.NativeEventToolError, runner.NativeEventToolCompleted:
						if evt.ToolName == "task" {
							toolErr, result = evt.ErrorText, evt.Text
						}
					}
				},
			})
			if err != nil || len(stream.bodies) != 2 {
				t.Fatalf("parent calls = %d (no child HTTP calls expected), err=%v", len(stream.bodies), err)
			}
			if !supported {
				if starts != 0 || !strings.Contains(toolErr, "newer Hoxi agent SDK") {
					t.Fatalf("old SDK silently fell back: %s", toolErr)
				}
				return
			}
			if admitted != 1 {
				t.Fatalf("expected one task permission check, got %d", admitted)
			}
			if tc.name == "task-denied" {
				if starts != 0 || ends != 0 || cliSteps != 0 || !strings.Contains(toolErr, tc.failure) {
					t.Fatalf("task denial: start/end %d/%d, steps %d, error %s", starts, ends, cliSteps, toolErr)
				}
				return
			}
			if starts != 1 || ends != 1 || !strings.Contains(toolErr, tc.failure) {
				t.Fatalf("start/end %d/%d: %s", starts, ends, toolErr)
			}
			if tc.failure == "" && (cliSteps != 2 || permitted != 1 || toolErr != "" || !strings.Contains(result, "child report") || usage != 17) {
				t.Fatalf("steps %d, approval %d, usage %d, result=%q err=%q", cliSteps, permitted, usage, result, toolErr)
			}
			if tc.failure != "" && (cliSteps != 1 || permitted != 0) {
				t.Fatalf("unexpected retries/tool calls: %d/%d", cliSteps, permitted)
			}
		})
	}
}
