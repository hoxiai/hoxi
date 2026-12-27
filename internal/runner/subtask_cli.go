package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/agyhook"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/llm"
)

// SubtaskCLICompletion is a single model step, not an independently running
// agent. Only the parent native turn owns the workspace, tools and history.
type SubtaskCLICompletion func(context.Context, string) (string, llm.TokenUsage, error)

func (s *Service) nativeSubtaskCLI(sessionID string) func(string, string, string) (SubtaskCLICompletion, error) {
	return func(role, provider, model string) (SubtaskCLICompletion, error) {
		if !isDedicatedLocalCLIRuntime(provider) {
			return nil, nil
		}
		if provider == string(RuntimeQoder) {
			return nil, errors.New("Qoder cannot isolate all local tools for native subagents; select another model in Settings")
		}
		// A project hoxi.json, Markdown agent or an LLM-supplied model is not
		// consent to start a local program or send it the task transcript.
		if err := checkSubtaskCLISelection(role, provider, model); err != nil {
			return nil, err
		}
		return func(ctx context.Context, prompt string) (string, llm.TokenUsage, error) {
			var usage llm.TokenUsage
			if err := ctx.Err(); err != nil {
				return "", usage, err
			}
			rec, ok := s.effectiveSessionRecord(sessionID)
			if !ok || rec.Runtime != string(RuntimeNative) {
				return "", usage, errors.New("native subagent parent is no longer available")
			}
			if err := checkSubtaskCLISelection(role, provider, model); err != nil {
				return "", usage, err
			}
			step, cancel := context.WithTimeout(ctx, 5*time.Minute)
			defer cancel()
			answer, _, _, err := s.completeIsolatedCLI(step, rec, provider, provider, model, prompt, &usage)
			if err != nil {
				if step.Err() != nil {
					return "", usage, step.Err()
				}
				return "", usage, fmt.Errorf("subagent %s (%s/%s): %s", role, provider, model, redactApprovalText(err.Error(), 1200))
			}
			return answer, usage, nil
		}, nil
	}
}

func checkSubtaskCLISelection(role, provider, model string) error {
	doc := readJSONConfigMap(hoxipaths.Join("models.json"))
	agents, _ := doc["agent"].(map[string]any)
	selected := false
	for id, raw := range agents {
		if !strings.EqualFold(id, role) {
			continue
		}
		spec, _ := raw.(map[string]any)
		ref, _ := spec["model"].(string)
		if selected || spec["disable"] == true || strings.TrimSpace(ref) != provider+"/"+model {
			return errors.New("local CLI does not match this role's dedicated model in Settings")
		}
		selected = true
	}
	if !selected || model == "" || strings.HasPrefix(model, "-") || strings.ContainsAny(model, "\x00\r\n\t ") {
		return errors.New("select a dedicated local CLI model for this role in Settings first")
	}
	if disabled, ok := doc["disabled_providers"].([]any); ok {
		for _, raw := range disabled {
			if pid, ok := raw.(string); ok && strings.EqualFold(strings.TrimSpace(pid), provider) {
				return errors.New("the configured CLI provider is disabled")
			}
		}
	}
	return nil
}

// Start from the isolated, read-only Side Chat invocation, never from a
// workspace-capable CLI turn. Refuse clients without tool isolation.
func subtaskCLIArgs(runtime string, usesAgy, noServer bool, args, hookEnv []string) ([]string, error) {
	switch {
	case usesAgy:
		if runtime != string(RuntimeAntigravity) {
			return nil, errors.New("select Antigravity explicitly instead of a Gemini CLI alias")
		}
		if !noServer || len(hookEnv) == 0 || !AgyApprovalHookStatus().Current {
			return nil, errors.New("Antigravity subagents require --no-server and the active Hoxi approval hook")
		}
		return append([]string{"--disable-slash-commands"}, args...), nil
	case runtime == string(RuntimeClaudeCode):
		return append(args, "--tools", "", "--strict-mcp-config", "--no-session-persistence", "--disable-slash-commands"), nil
	case runtime == string(RuntimeGeminiCLI):
		for _, v := range hookEnv {
			if strings.HasPrefix(v, agyhook.EnvHookToken+"=") {
				return args, nil
			}
		}
		return nil, errors.New("Gemini CLI subagents require the Hoxi approval hook")
	case runtime == string(RuntimeCodex):
		// Keep the stdin marker last. Do not load MCP servers or plugins.
		if len(args) == 0 || args[len(args)-1] != "-" {
			return nil, errors.New("expected Codex to read subagent input from stdin")
		}
		flags := []string{"--ephemeral", "--ignore-user-config", "-c", `web_search="disabled"`}
		for _, feature := range []string{"shell_tool", "unified_exec", "apps", "plugins", "browser_use", "computer_use", "multi_agent", "view_image", "image_generation"} {
			flags = append(flags, "--disable", feature)
		}
		return append(append(args[:len(args)-1], flags...), "-"), nil
	case runtime == string(RuntimeCodeBuddy):
		return args, nil // already --tools "" --strict-mcp-config
	default:
		return nil, fmt.Errorf("%s does not support isolated subagent model calls", runtime)
	}
}
