package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/hoxiai/hoxi-agent/agent"
	"github.com/hoxiai/hoxi/internal/llm"
)

// Host capabilities are not project configuration. Snapshot them at turn
// start, and recheck the extension and offline switch in invokeNativeHostTool.
func (g *gatewayNativeAgent) optionalHostTools() []string {
	if g.hostInvoke == nil {
		return nil
	}
	names := []string{"hoxi_browser", "hoxi_computer", "hoxi_data", "hoxi_image", "hoxi_schedule", "hoxi_speech", "hoxi_video"}
	// Older standalone SDK releases reject unknown optional names for the
	// entire turn. Negotiate the new schemas before extending the snapshot.
	if g.generatedAudio != nil && g.generatedAudio() {
		if sdk, ok := any(&agent.TurnRequest{}).(interface{ SupportsHostTool(string) bool }); ok {
			for _, name := range []string{"hoxi_music", "hoxi_sound"} {
				if sdk.SupportsHostTool(name) {
					names = append(names, name)
				}
			}
		}
	}
	if g.cloudTools != nil && g.cloudTools() {
		names = append(names, "hoxi_tools")
	}
	return names
}

type nativeHostToolLimiter interface {
	SetAllowedHostTools([]string) error
}

func (g *gatewayNativeAgent) runScopedTurn(ctx context.Context, turn *agent.TurnRequest) error {
	names := g.optionalHostTools()
	if scoped, ok := any(turn).(nativeHostToolLimiter); ok {
		if err := scoped.SetAllowedHostTools(names); err != nil {
			return err
		}
		return g.engine.RunTurn(ctx, *turn)
	}
	// Older SDKs create fresh drivers on subtask entry and model switches.
	// They share the root SessionID but not the driver or CacheKey. Bind the
	// snapshot for exactly one RunTurn, including cancellation and error exits.
	if _, busy := g.legacyScopes.LoadOrStore(turn.SessionID, names); busy {
		return errors.New("native session already has an active turn")
	}
	defer g.legacyScopes.Delete(turn.SessionID)
	// v0.1.18 may flatten the history into a summary transcript before
	// BuildRequest. At that point call IDs are no longer structured.
	turn.History = legacyHostHistory(turn.History, names)
	// v0.1.18 expands call_host_tool before permission checks. Guard schema
	// loads too, without manufacturing a permission hook for untrusted projects.
	if approve := turn.PermissionHook; approve != nil {
		turn.PermissionHook = func(ctx context.Context, pr agent.PermissionRequest) error {
			if pr.ToolName == "load_host_tool" {
				var in struct{ Name string }
				if json.Unmarshal(pr.Input, &in) != nil || !slices.Contains(names, in.Name) {
					return errors.New("host tool unavailable")
				}
			} else if pr.ToolName == "call_host_tool" || (pr.ToolName == "hoxi_tools" && !slices.Contains(names, pr.ToolName)) {
				return errors.New("host tool unavailable")
			}
			return approve(ctx, pr)
		}
	} else if invoke := turn.HostInvoke; invoke != nil && !slices.Contains(names, "hoxi_tools") {
		// No permission hook: a reconnect must not enable even discovery.
		turn.HostInvoke = func(ctx context.Context, tc agent.ToolContext, name string, input json.RawMessage) (agent.HostToolResult, error) {
			if name == "hoxi_tools" {
				return agent.HostToolResult{}, errors.New("host tool unavailable")
			}
			return invoke(ctx, tc, name, input)
		}
	}
	return g.engine.RunTurn(ctx, *turn)
}

// Project typed requests before protocol serialization, never mutate the
// shared SDK tool registry or the conversation's stored messages.
type nativeHostDriverFactory struct {
	agent.DriverFactory
	legacyScopes *sync.Map // only SDKs predating SetAllowedHostTools
}

func (f nativeHostDriverFactory) Create(proto llm.StreamProtocol) (agent.ModelDriver, error) {
	driver, err := f.DriverFactory.Create(proto)
	if err != nil {
		return nil, err
	}
	return nativeHostDriver{driver, f.legacyScopes}, nil
}

type nativeHostDriver struct {
	agent.ModelDriver
	legacyScopes *sync.Map
}

func (d nativeHostDriver) BuildRequest(req agent.ModelRequest) (llm.StreamHTTPRequest, error) {
	if d.legacyScopes != nil {
		d.applyLegacyScope(&req)
	}
	// Older SDKs lack network/snapshot or workflow script parameters.
	// Reuse the gateway schema only for an already exposed tool.
	for i, tool := range req.Tools {
		switch tool.Name {
		case "hoxi_browser":
			props, _ := tool.Parameters["properties"].(map[string]any)
			if props["minBodyBytes"] == nil || props["scriptToken"] == nil {
				req.Tools = slices.Clone(req.Tools)
				req.Tools[i].Parameters = browserMCPToolDefinition()["inputSchema"].(map[string]any)
			}
		case "load_host_tool":
			req.Messages = projectHostLoads(req.Messages, currentBrowserLoad)
		}
	}
	return d.ModelDriver.BuildRequest(req)
}

func currentBrowserLoad(name string, result agent.ContentBlock) string {
	const marker = "\ncall_host_tool name=hoxi_browser, args schema: "
	text := result.Text
	if result.IsError || name != "hoxi_browser" || (strings.Contains(text, `"minBodyBytes"`) && strings.Contains(text, `"scriptToken"`)) {
		return text
	}
	prefix, rest, ok := strings.Cut(text, marker)
	if !ok {
		return text
	}
	// Keep the SDK's safety instructions verbatim. Never expand an error,
	// unavailable tool or a compacted result back into a live schema.
	old, suffix, ok := strings.Cut(rest, "\n")
	if !ok || !json.Valid([]byte(old)) || !strings.Contains(suffix, "<hoxi_tool_safety>") {
		return text
	}
	schema, err := json.Marshal(browserMCPToolDefinition()["inputSchema"])
	if err != nil {
		return text
	}
	return prefix + marker + string(schema) + "\n" + suffix
}

func (d nativeHostDriver) applyLegacyScope(req *agent.ModelRequest) {
	value, _ := d.legacyScopes.Load(req.SessionID)
	names, _ := value.([]string) // No active turn: expose no optional tools.
	// Gateway root turns never set CacheKey; v0.1.18 sets it only for
	// subtasks (including the hashed form for long session IDs). This can
	// only narrow the catalog; the SDK enforces the depth restriction.
	if req.CacheKey != "" || (req.SessionID == "" && strings.HasPrefix(req.SystemSuffix, "Subagent role: ")) {
		names = slices.DeleteFunc(slices.Clone(names), func(s string) bool { return s == "hoxi_schedule" })
	}
	if !slices.Contains(names, "hoxi_tools") || !slices.Contains(names, "hoxi_schedule") {
		filterLegacyHostTools(req, names)
		req.Messages = legacyHostHistory(req.Messages, names)
	}
}

const legacyHostNames = "hoxi_browser, hoxi_computer, hoxi_data, hoxi_schedule, hoxi_tools, hoxi_image, hoxi_video, hoxi_speech"
const legacyHostHint = "\n- Optional host tools (" + legacyHostNames + ") are loaded on demand: call load_host_tool with the tool name first to expose its parameters, then invoke it via call_host_tool(name, args)."

var legacyMediaHints = strings.NewReplacer(
	" (fall back to hoxi_tools only if unavailable)", "",
	" Use external hoxi_tools only when requested.", "",
)

func filterLegacyHostTools(req *agent.ModelRequest, names []string) {
	cloud := slices.Contains(names, "hoxi_tools")
	hint := ""
	if len(names) > 0 {
		hint = strings.Replace(legacyHostHint, legacyHostNames, strings.Join(names, ", "), 1)
	}
	req.System = strings.ReplaceAll(req.System, legacyHostHint, hint)
	tools := make([]agent.ToolSpec, 0, len(req.Tools))
	for _, tool := range req.Tools {
		switch tool.Name {
		case "load_host_tool", "call_host_tool":
			if len(names) == 0 {
				continue
			}
			if tool.Name == "load_host_tool" {
				tool.Description = "Load an available host tool's parameters and safety instructions. Then use call_host_tool."
			}
			tool.Parameters = maps.Clone(tool.Parameters)
			props, _ := tool.Parameters["properties"].(map[string]any)
			if props == nil {
				continue
			}
			props = maps.Clone(props)
			props["name"] = map[string]any{"type": "string", "enum": names}
			tool.Parameters["properties"] = props
		case "hoxi_browser", "hoxi_computer", "hoxi_data", "hoxi_image", "hoxi_schedule", "hoxi_speech", "hoxi_video", "hoxi_tools":
			if !slices.Contains(names, tool.Name) {
				continue
			}
			if !cloud {
				tool.Description = legacyMediaHints.Replace(tool.Description)
			}
		}
		tools = append(tools, tool)
	}
	req.Tools = tools
}

func legacyHostHistory(messages []agent.Message, names []string) []agent.Message {
	cloud := slices.Contains(names, "hoxi_tools")
	return projectHostLoads(messages, func(name string, result agent.ContentBlock) string {
		if !slices.Contains(names, name) {
			return "[Previously loaded host tool is unavailable.]"
		}
		if !cloud {
			return legacyMediaHints.Replace(result.Text)
		}
		return result.Text
	})
}

func projectHostLoads(messages []agent.Message, project func(string, agent.ContentBlock) string) []agent.Message {
	// Match by call ID, not result text: a read of source code or a user
	// message may happen to quote the exact same schema.
	loads := make(map[string]string)
	cloned := false
	for i, msg := range messages {
		copied := false
		for j, b := range msg.Content {
			if msg.Role == agent.RoleAssistant && b.Type == agent.ContentToolUse && b.ID != "" {
				delete(loads, b.ID)
				if b.Name == "load_host_tool" {
					var in struct{ Name string }
					_ = json.Unmarshal(b.Input, &in)
					loads[b.ID] = in.Name
				}
			}
			name, ok := loads[b.ToolUseID]
			if msg.Role != agent.RoleUser || b.Type != agent.ContentToolResult || !ok {
				continue
			}
			b.Text = project(name, b)
			if b.Text == msg.Content[j].Text {
				continue
			}
			if !cloned {
				messages = slices.Clone(messages)
				cloned = true
			}
			if !copied {
				messages[i].Content = slices.Clone(msg.Content)
				copied = true
			}
			messages[i].Content[j] = b
		}
	}
	return messages
}
