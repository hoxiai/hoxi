package opencode

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/llm"
)

func TestBuiltinModesOverlayEnforcesReadOnlyAsk(t *testing.T) {
	raw := `{"agent":{"ask":{"model":"p/m","permission":{"edit":"allow","bash":"allow","webfetch":"allow"}},"custom":{"prompt":"mine"}}}`
	t.Setenv("OPENCODE_CONFIG_CONTENT", raw)
	env, cleanup, err := PrepareBrowserPlugin("http://127.0.0.1:9000", "secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)

	var config struct {
		Agent map[string]struct {
			Mode        string            `json:"mode"`
			Description string            `json:"description"`
			Prompt      string            `json:"prompt"`
			Model       string            `json:"model"`
			Permission  map[string]string `json:"permission"`
		} `json:"agent"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(env[0], "OPENCODE_CONFIG_CONTENT=")), &config); err != nil {
		t.Fatal(err)
	}

	ask := config.Agent["ask"]
	if ask.Model != "p/m" {
		t.Fatalf("user model for ask was dropped: %+v", ask)
	}
	if ask.Mode != "primary" || ask.Description == "" || !strings.Contains(ask.Prompt, "read-only") {
		t.Fatalf("ask built-in definition incomplete: %+v", ask)
	}
	if len(ask.Permission) != 7 ||
		ask.Permission["hoxi_music"] != "deny" || ask.Permission["hoxi_sound"] != "deny" ||
		ask.Permission["edit"] != "deny" ||
		ask.Permission["bash"] != "deny" ||
		ask.Permission["hoxi_browser"] != "deny" ||
		ask.Permission["hoxi_computer"] != "deny" ||
		ask.Permission["hoxi_tools"] != "deny" {
		t.Fatalf("ask must deny edit, bash, and mutating Hoxi tools regardless of user config, got %v", ask.Permission)
	}

	debug := config.Agent["debug"]
	if debug.Mode != "primary" || debug.Description == "" || debug.Prompt == "" {
		t.Fatalf("debug built-in definition incomplete: %+v", debug)
	}
	if debug.Permission != nil {
		t.Fatalf("debug should inherit global permissions, got %v", debug.Permission)
	}

	if custom := config.Agent["custom"]; custom.Prompt != "mine" {
		t.Fatalf("user-defined agent was altered: %+v", custom)
	}
}

func TestBuiltinModesRejectMalformedAgentWithoutLeakingOverlay(t *testing.T) {
	t.Setenv("OPENCODE_CONFIG_CONTENT", `{"agent":"not-an-object"}`)
	env, cleanup, err := PrepareBrowserPlugin("http://127.0.0.1:9000", "secret", nil)
	if err == nil {
		cleanup()
		t.Fatalf("expected malformed agent config to fail, got %v", env)
	}
	if cleanup == nil {
		t.Fatal("error path must return a cleanup function for the overlay directory")
	}
	cleanup()
}

func TestBuiltinModesOverlayIncludesExtensionPrimaryModeOnlyWhenRegistered(t *testing.T) {
	llm.UnregisterBuiltinAgent("ext-builder")
	t.Cleanup(func() { llm.UnregisterBuiltinAgent("ext-builder") })

	t.Setenv("OPENCODE_CONFIG_CONTENT", `{"agent":{"ext-builder":{"model":"openai/gpt-5"}}}`)

	llm.RegisterBuiltinAgent(llm.AgentSpec{
		Name:        "ext-builder",
		Description: "Extension builder mode",
		Mode:        "primary",
		Prompt:      "Build extension packages carefully.",
	})

	env, cleanup, err := PrepareBrowserPlugin("http://127.0.0.1:9000", "secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)

	var config struct {
		Agent map[string]struct {
			Mode        string `json:"mode"`
			Description string `json:"description"`
			Prompt      string `json:"prompt"`
			Model       string `json:"model"`
		} `json:"agent"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(env[0], "OPENCODE_CONFIG_CONTENT=")), &config); err != nil {
		t.Fatal(err)
	}

	ext := config.Agent["ext-builder"]
	if ext.Mode != "primary" || ext.Description != "Extension builder mode" || ext.Prompt != "Build extension packages carefully." || ext.Model != "openai/gpt-5" {
		t.Fatalf("unexpected overlaid extension mode: %+v", ext)
	}

	llm.UnregisterBuiltinAgent("ext-builder")
	t.Setenv("OPENCODE_CONFIG_CONTENT", `{}`)
	cleanEnv, cleanCleanup, err := PrepareBrowserPlugin("http://127.0.0.1:9000", "secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanCleanup)

	var cleanCfg struct {
		Agent map[string]json.RawMessage `json:"agent"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(cleanEnv[0], "OPENCODE_CONFIG_CONTENT=")), &cleanCfg); err != nil {
		t.Fatal(err)
	}
	if _, exists := cleanCfg.Agent["ext-builder"]; exists {
		t.Fatalf("expected unregistered extension mode to be omitted in OSS overlay, got %v", cleanCfg.Agent)
	}
}
