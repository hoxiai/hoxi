package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi-agent/agent"
	"github.com/hoxiai/hoxi/internal/auth"
	"github.com/hoxiai/hoxi/internal/llm"
	"github.com/hoxiai/hoxi/internal/runner"
)

func TestNativeWorkflowScopeOnWire(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	stream := &captureSchemaStreamClient{}
	native := newGatewayNativeAgent(stream, nil, nil, nil, nil, nil)
	const instructions = "Use the supplied workflow tools."
	_, supported := any(&agent.TurnRequest{}).(interface{ SetWorkflowGuidance(string) })
	turn := runner.NativeTurnRequest{
		WorktreeDir: t.TempDir(), SessionID: "ses_workflow", Mode: "build", UserPrompt: "inspect",
		ProviderID: "anthropic", ModelID: "claude-sonnet-4-6", System: "<target>local</target>",
	}
	for _, guidance := range []string{"", instructions, ""} {
		turn.WorkflowGuidance = guidance
		if err := native.RunTurn(t.Context(), turn); err != nil {
			t.Fatal(err)
		}
		var payload struct{ Tools json.RawMessage }
		if err := json.Unmarshal(stream.lastBody, &payload); err != nil {
			t.Fatal(err)
		}
		enabled := supported && guidance != ""
		if bytes.Contains(payload.Tools, []byte(`"hoxi_code_index"`)) == enabled ||
			bytes.Contains(stream.lastBody, []byte(instructions)) != enabled || !bytes.Contains(stream.lastBody, []byte("hoxi_tool_safety")) {
			t.Fatalf("unexpected workflow visibility: SDK supports setter=%t, enabled=%t", supported, enabled)
		}
	}
}

// Run this contract both with the SDK workspace and with GOWORK=off -tags oss.
func TestNativeHostToolWireScope(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	for _, loading := range []string{"eager", "on-demand"} {
		t.Run(loading, func(t *testing.T) {
			ws := t.TempDir()
			if err := os.WriteFile(filepath.Join(ws, "hoxi.json"), []byte(`{"hostToolLoading":"`+loading+`"}`), 0600); err != nil {
				t.Fatal(err)
			}
			g := &Gateway{}
			stream := &captureSchemaStreamClient{}
			native := newGatewayNativeAgent(stream, nil, nil, nil, nil, g.invokeNativeHostTool)
			native.cloudTools = g.cloudToolsAvailable
			native.generatedAudio = func() bool { return g.audioGenerator != nil }
			turn := runner.NativeTurnRequest{
				WorktreeDir: ws, SessionID: "ses_tools", Mode: "build", UserPrompt: "Check capabilities",
				ProviderID: "anthropic", ModelID: "claude-sonnet-4-6",
				PermissionHook: func(context.Context, runner.NativePermissionRequest) error { return errors.New("deny") },
			}
			for _, state := range []string{"standalone", "connected", "offline", "reconnected"} {
				if state == "connected" {
					g.BindDesktopAccount(auth.NewService(nil), http.NotFoundHandler())
					g.BindAudioGenerator(&audioFixture{})
				}
				t.Setenv("HOXI_OFFLINE", fmt.Sprint(state == "offline"))
				if err := native.RunTurn(t.Context(), turn); err != nil {
					t.Fatal(err)
				}
				want := state == "connected" || state == "reconnected"
				body := string(stream.lastBody)
				if strings.Contains(body, "hoxi_tools") != want || (!want && (strings.Contains(body, "tools-gateway") || strings.Contains(body, "Tools Gateway"))) {
					t.Fatalf("%s: wrong hosted tool visibility", state)
				}
				var payload struct{ Tools json.RawMessage }
				if err := json.Unmarshal(stream.lastBody, &payload); err != nil {
					t.Fatal(err)
				}
				count := 1
				if loading == "on-demand" {
					count = 2 // exactly one entry each in load and call
				}
				for _, name := range []string{"hoxi_browser", "hoxi_computer", "hoxi_image", "hoxi_video", "hoxi_speech", "hoxi_data", "hoxi_schedule"} {
					if got := bytes.Count(payload.Tools, []byte(`"`+name+`"`)); got != count {
						t.Fatalf("%s: %s occurred %d times, want %d", state, name, got, count)
					}
				}
				for _, name := range []string{"hoxi_music", "hoxi_sound"} {
					sdk, ok := any(&agent.TurnRequest{}).(interface{ SupportsHostTool(string) bool })
					expected := 0
					if ok && sdk.SupportsHostTool(name) && state != "standalone" {
						expected = count
					}
					if got := bytes.Count(payload.Tools, []byte(`"`+name+`"`)); got != expected {
						t.Fatalf("%s: %s occurred %d times, want %d", state, name, got, expected)
					}
				}
				if !want {
					count = 0
				}
				if got := bytes.Count(payload.Tools, []byte(`"hoxi_tools"`)); got != count {
					t.Fatalf("%s: cloud tool appeared %d times, want %d", state, got, count)
				}
			}
		})
	}
}

type hostScopeStream struct {
	gatewayStubStream
	bodies   []string
	overflow bool
}

// The standalone tagged SDK and workspace SDK must advertise the same
// browser capabilities, including the default deferred loader path.
func TestNativeBrowserSchemaOnWire(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	for _, loading := range []string{"eager", "on-demand"} {
		t.Run(loading, func(t *testing.T) {
			ws := t.TempDir()
			if err := os.WriteFile(filepath.Join(ws, "hoxi.json"), []byte(`{"hostToolLoading":"`+loading+`"}`), 0600); err != nil {
				t.Fatal(err)
			}
			stream := &hostScopeStream{}
			stream.call = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"load","function":{"name":"load_host_tool","arguments":"{\"name\":\"hoxi_browser\"}"}}]}}]}`
			native := newGatewayNativeAgent(stream, nil, nil, nil, nil, (&Gateway{}).invokeNativeHostTool)
			if err := native.RunTurn(t.Context(), runner.NativeTurnRequest{
				WorktreeDir: ws, SessionID: "ses_browser_schema", Mode: "build", UserPrompt: "inspect",
				ProviderID: "openai", ModelID: "gpt-5",
				PermissionHook: func(context.Context, runner.NativePermissionRequest) error { return nil },
			}); err != nil {
				t.Fatal(err)
			}
			body := stream.bodies[0]
			if loading == "on-demand" {
				if len(stream.bodies) != 2 || strings.Contains(body, "minBodyBytes") {
					t.Fatal("browser schema must be deferred until load_host_tool")
				}
				body = stream.bodies[1]
				if !strings.Contains(body, "call_host_tool name=hoxi_browser") || !strings.Contains(body, "hoxi_tool_safety") {
					t.Fatal("missing browser loader result or safety instructions")
				}
			}
			for _, field := range []string{"scope", "maxControls", "frame", "maxTextChars", "saveTo", "waitForHiddenText", "waitForSelector", "resourceTypes", "excludeUrl", "minBodyBytes", "scriptToken", "appId", "scriptKind", "kind", "scriptSha256", "readOnly"} {
				if !strings.Contains(body, field) {
					t.Errorf("missing browser parameter %s", field)
				}
			}
		})
	}
}

func TestBrowserLoadProjectionPreservesUnrelatedResults(t *testing.T) {
	const text = "browser\ncall_host_tool name=hoxi_browser, args schema: {\"type\":\"object\",\"properties\":{\"minBodyBytes\":{}}}\n\n<hoxi_tool_safety>keep</hoxi_tool_safety>"
	load := agent.ContentBlock{Type: agent.ContentToolUse, ID: "load", Name: "load_host_tool", Input: json.RawMessage(`{"name":"hoxi_browser"}`)}
	failed := load
	failed.ID = "failed"
	history := []agent.Message{
		{Role: agent.RoleAssistant, Content: []agent.ContentBlock{load, failed, {Type: agent.ContentToolUse, ID: "read", Name: "read"}}},
		{Role: agent.RoleUser, Content: []agent.ContentBlock{
			{Type: agent.ContentToolResult, ToolUseID: "load", Text: text},
			{Type: agent.ContentToolResult, ToolUseID: "failed", IsError: true, Text: text},
			{Type: agent.ContentToolResult, ToolUseID: "read", Text: text},
			{Type: agent.ContentText, Text: text},
		}},
	}
	got := projectHostLoads(history, currentBrowserLoad)[1].Content
	if !strings.Contains(got[0].Text, `"scriptToken"`) || !strings.HasSuffix(got[0].Text, "<hoxi_tool_safety>keep</hoxi_tool_safety>") {
		t.Fatal("schema projection lost browser fields or safety instructions")
	}
	for i, b := range history[1].Content {
		if b.Text != text || (i != 0 && got[i].Text != text) {
			t.Fatalf("changed stored history or unrelated result at %d", i)
		}
	}
}

func (s *hostScopeStream) OpenStream(ctx context.Context, req llm.StreamHTTPRequest) (*http.Response, error) {
	s.bodies = append(s.bodies, string(req.Body))
	if !s.overflow {
		return s.gatewayStubStream.OpenStream(ctx, req)
	}
	if len(s.bodies) == 1 {
		return nil, &llm.StreamHTTPError{StatusCode: 400, Message: "context_length_exceeded"}
	}
	sse := "data: {\"choices\":[{\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
}

func TestNativeHostToolChildScope(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	for _, cloud := range []bool{false, true} {
		stream := &hostScopeStream{}
		stream.call = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c_task","function":{"name":"task","arguments":"{\"subagent_type\":\"general\",\"description\":\"check\",\"prompt\":\"inspect\"}"}}]}}]}`
		g := &Gateway{}
		native := newGatewayNativeAgent(stream, nil, nil, nil, nil, g.invokeNativeHostTool)
		// A reconnect or disconnect after the parent request must not change
		// the catalog when the SDK creates a driver for the subtask.
		native.cloudTools = func() bool {
			if stream.step.Load() > 0 {
				return !cloud
			}
			return cloud
		}
		sid := fmt.Sprintf("ses_child_%t", cloud)
		t.Cleanup(func() { native.ForgetSession(sid) })
		err := native.RunTurn(t.Context(), runner.NativeTurnRequest{
			WorktreeDir: t.TempDir(), SessionID: sid, UserPrompt: "delegate", Mode: "build", ProviderID: "openai", ModelID: "gpt-5",
			PermissionHook: func(context.Context, runner.NativePermissionRequest) error { return nil },
		})
		if err != nil || len(stream.bodies) != 3 {
			t.Fatalf("delegation requests=%d, err=%v", len(stream.bodies), err)
		}
		for i, body := range stream.bodies {
			if !strings.Contains(body, "hoxi_browser") || strings.Contains(body, "hoxi_schedule") != (i != 1) || strings.Contains(body, "hoxi_tools") != cloud {
				t.Fatalf("wrong child scope at step %d with cloud=%v", i, cloud)
			}
		}
	}
}

func TestNativeHostToolScopeReleasedAfterCancel(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	stream := &captureSchemaStreamClient{}
	native := newGatewayNativeAgent(stream, nil, nil, nil, nil, (&Gateway{}).invokeNativeHostTool)
	turn := runner.NativeTurnRequest{
		WorktreeDir: t.TempDir(), SessionID: "ses_cancel", UserPrompt: "scope", Mode: "build", ProviderID: "openai", ModelID: "gpt-5",
	}
	t.Cleanup(func() { native.ForgetSession(turn.SessionID) })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := native.RunTurn(ctx, turn); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancelled turn, got %v", err)
	}
	native.cloudTools = func() bool { return true }
	if err := native.RunTurn(t.Context(), turn); err != nil || !bytes.Contains(stream.lastBody, []byte("hoxi_tools")) {
		t.Fatalf("cancelled turn retained the previous scope: %v", err)
	}
}

func TestNativeHostToolReplayDoesNotRestoreSchemas(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	stream := &hostScopeStream{overflow: true}
	g := &Gateway{}
	native := newGatewayNativeAgent(stream, nil, nil, nil, nil, g.invokeNativeHostTool)
	const stale = "Tools Gateway\ncall_host_tool name=hoxi_tools, args schema: PRIVATE_SCHEMA"
	turn := runner.NativeTurnRequest{
		WorktreeDir: t.TempDir(), SessionID: "ses_replay", Mode: "build", UserPrompt: "continue",
		ProviderID: "anthropic", ModelID: "claude-sonnet-4-6",
		History: []runner.NativeMessage{
			{Role: "user", Content: []runner.NativeContentBlock{{Type: "text", Text: "Discuss hoxi_tools in code"}}},
			{Role: "assistant", Content: []runner.NativeContentBlock{
				{Type: "tool_use", ID: "prior_load", Name: "load_host_tool", Input: json.RawMessage(`{"name":"hoxi_tools"}`)},
				{Type: "tool_use", ID: "prior_read", Name: "read", Input: json.RawMessage(`{"filePath":"tools.go"}`)},
			}},
			{Role: "user", Content: []runner.NativeContentBlock{
				{Type: "tool_result", ToolUseID: "prior_load", Text: stale},
				{Type: "tool_result", ToolUseID: "prior_read", Text: "code\ncall_host_tool name=hoxi_tools, args schema: KEEP_FILE"},
			}},
			{Role: "assistant", Content: []runner.NativeContentBlock{{Type: "text", Text: "Previous work complete"}}},
		},
	}
	if err := native.RunTurn(t.Context(), turn); err != nil {
		t.Fatal(err)
	}
	if len(stream.bodies) != 3 || !strings.Contains(stream.bodies[1], "Summarize the following engineering conversation") || turn.History[2].Content[0].Text != stale {
		t.Fatalf("expected overflow, summary, retry with original history intact; got %d requests", len(stream.bodies))
	}
	for i, body := range stream.bodies {
		if strings.Contains(body, "PRIVATE_SCHEMA") || (i < 2 && (!strings.Contains(body, "KEEP_FILE") || !strings.Contains(body, "Discuss hoxi_tools in code"))) {
			t.Fatalf("loader projection leaked a stale schema or changed unrelated history at step %d", i)
		}
	}
}

func TestNativeHostToolNetworkChangesDuringDispatch(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	g := &Gateway{mux: http.NewServeMux()}
	g.browserAgentToken = "agent"
	g.reserveAccountRoutes()
	g.BindDesktopAccount(auth.NewService(nil), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("tool ran without both turn-start and live access")
	}))
	for _, action := range []string{"discover", "run"} {
		t.Setenv("HOXI_OFFLINE", "0")
		stream := &gatewayStubStream{call: fmt.Sprintf(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call1","function":{"name":"hoxi_tools","arguments":%q}}]}}]}`, `{"action":"`+action+`"}`)}
		native := newGatewayNativeAgent(stream, nil, nil, nil, nil, g.invokeNativeHostTool)
		turn := runner.NativeTurnRequest{WorktreeDir: t.TempDir(), Mode: "build", UserPrompt: action, ProviderID: "openai", ModelID: "gpt-5"}
		if action == "discover" {
			// Offline at turn start, then reconnected with no permission hook.
			native.cloudTools = func() bool { return stream.step.Load() > 0 }
		} else {
			native.cloudTools = g.cloudToolsAvailable
			turn.PermissionHook = func(context.Context, runner.NativePermissionRequest) error {
				t.Setenv("HOXI_OFFLINE", "1")
				return nil
			}
		}
		if err := native.RunTurn(t.Context(), turn); err != nil || stream.step.Load() != 2 || (action == "run" && g.cloudToolsAvailable()) {
			t.Fatalf("%s: expected blocked tool after network change, err=%v", action, err)
		}
	}
}

func TestNativeHostToolDispatchPermission(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOXI_OFFLINE", "0")
	for _, tc := range []struct {
		name, input    string
		linked, reject bool
		asks, calls    int
	}{
		{"load_host_tool", `{"name":"hoxi_tools"}`, false, false, 0, 0},
		{"hoxi_tools", `{"action":"run"}`, false, false, 0, 0},
		{"call_host_tool", `{"name":"hoxi_tools","args":{"action":"run"}}`, false, false, 0, 0},
		{"call_host_tool", `{"name":"hoxi_tools","args":{"action":"run"}}`, true, true, 1, 0},
		{"call_host_tool", `{"name":"hoxi_tools","args":{"action":"run"}}`, true, false, 1, 1},
	} {
		var asks, calls int
		g := &Gateway{mux: http.NewServeMux()}
		g.reserveAccountRoutes()
		g.browserAgentToken = "agent"
		if tc.linked {
			g.BindDesktopAccount(auth.NewService(nil), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Path != "/api/hoxi/tools/run" || r.Header.Get("Authorization") != "" {
					t.Error("unexpected bridge request")
				}
				writeJSON(w, 200, map[string]bool{"ok": true})
			}))
		}
		stream := &gatewayStubStream{call: fmt.Sprintf(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call1","function":{"name":%q,"arguments":%q}}]}}]}`, tc.name, tc.input)}
		native := newGatewayNativeAgent(stream, nil, nil, nil, nil, g.invokeNativeHostTool)
		native.cloudTools = g.cloudToolsAvailable
		err := native.RunTurn(t.Context(), runner.NativeTurnRequest{
			WorktreeDir: t.TempDir(), Mode: "build", UserPrompt: "run", ProviderID: "openai", ModelID: "gpt-5",
			PermissionHook: func(_ context.Context, pr runner.NativePermissionRequest) error {
				asks++
				if pr.ToolName != "hoxi_tools" || string(pr.Input) != `{"action":"run"}` {
					t.Error("approval was not scoped to the concrete tool")
				}
				if tc.reject {
					return errors.New("denied")
				}
				return nil
			},
		})
		if err != nil || stream.step.Load() != 2 || asks != tc.asks || calls != tc.calls {
			t.Fatalf("%s linked=%v: asks=%d calls=%d err=%v", tc.name, tc.linked, asks, calls, err)
		}
	}
}
