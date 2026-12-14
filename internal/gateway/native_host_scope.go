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

// Compatibility for the published v0.1.18 until the minimum SDK includes
// SetAllowedHostTools. Filter typed requests before protocol serialization,
// not JSON bytes, user prompts, or a shared tool registry.
type legacyHostDriverFactory struct {
	agent.DriverFactory
	scopes *sync.Map
}

func (f legacyHostDriverFactory) Create(proto llm.StreamProtocol) (agent.ModelDriver, error) {
	driver, err := f.DriverFactory.Create(proto)
	if err != nil {
		return nil, err
	}
	return legacyHostDriver{driver, f.scopes}, nil
}

type legacyHostDriver struct {
	agent.ModelDriver
	scopes *sync.Map
}

func (d legacyHostDriver) BuildRequest(req agent.ModelRequest) (llm.StreamHTTPRequest, error) {
	value, _ := d.scopes.Load(req.SessionID)
	names, _ := value.([]string) // No active turn: expose no optional tools.
	// Gateway root turns never set CacheKey; v0.1.18 sets it only for
	// subtasks (including the hashed form for long session IDs). This can
	// only narrow the catalog; the SDK enforces the depth restriction.
	if req.CacheKey != "" || (req.SessionID == "" && strings.HasPrefix(req.SystemSuffix, "Subagent role: ")) {
		names = slices.DeleteFunc(slices.Clone(names), func(s string) bool { return s == "hoxi_schedule" })
	}
	if !slices.Contains(names, "hoxi_tools") || !slices.Contains(names, "hoxi_schedule") {
		filterLegacyHostTools(&req, names)
		req.Messages = legacyHostHistory(req.Messages, names)
	}
	return d.ModelDriver.BuildRequest(req)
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
	// Match by call ID, not result text: a read of source code or a user
	// message may happen to quote the exact same schema.
	cloud := slices.Contains(names, "hoxi_tools")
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
			if !slices.Contains(names, name) {
				b.Text = "[Previously loaded host tool is unavailable.]"
			} else if !cloud {
				b.Text = legacyMediaHints.Replace(b.Text)
			}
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
