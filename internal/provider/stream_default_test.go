package provider

import (
	"path/filepath"
	"testing"
)

func TestResolveStreamTargetDefaultAutoModelResolution(t *testing.T) {
	t.Run("prefers configured global default model and keeps background Resolve strict", func(t *testing.T) {
		home, root := setupIsolatedEnv(t)
		t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
		svc := NewService(0, "test", root, nil)
		if err := writeJSONMapFile(userHoxiModelsPath(), map[string]interface{}{
			"model": "primary-gw/gpt-6.2-sol",
			"provider": map[string]interface{}{
				"alpha-gw": map[string]interface{}{
					"npm": "@ai-sdk/openai-compatible",
					"options": map[string]interface{}{
						"baseURL":      "https://alpha.invalid/v1",
						"apiKey":       "sk-alpha",
						"defaultModel": "alpha-default",
					},
					"models": map[string]interface{}{
						"alpha-default": map[string]interface{}{"name": "Alpha Default"},
					},
				},
				"primary-gw": map[string]interface{}{
					"npm": "@ai-sdk/openai-compatible",
					"options": map[string]interface{}{
						"baseURL": "https://primary.invalid/v1",
						"apiKey":  "sk-primary",
					},
					"models": map[string]interface{}{
						"gpt-6.2-sol": map[string]interface{}{"name": "GPT 6.2 Sol"},
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		for _, tc := range []struct {
			pid string
			mid string
		}{
			{"auto", ""},
			{"", ""},
			{"auto", "auto"},
			{"AUTO", "AUTO"},
		} {
			got := svc.ResolveStreamTarget(tc.pid, tc.mid)
			if !got.HasEndpoint || got.ProviderID != "primary-gw" || got.ModelID != "gpt-6.2-sol" {
				t.Fatalf("ResolveStreamTarget(%q, %q) = %+v, want primary-gw/gpt-6.2-sol with endpoint", tc.pid, tc.mid, got)
			}
		}

		// Background llm.Client.Resolve MUST NOT silently fall back to an unselected provider
		// when no model was configured for that assist role.
		for _, tc := range []struct {
			pid string
			mid string
		}{
			{"", ""},
			{"auto", ""},
		} {
			if bg := svc.Resolve(tc.pid, tc.mid, "", ""); bg.Ready() {
				t.Fatalf("llm.Client.Resolve(%q, %q) unexpectedly ready: %+v", tc.pid, tc.mid, bg)
			}
		}

		// Explicit concrete provider must NEVER be silently redirected to another provider.
		if missing := svc.ResolveStreamTarget("unconfigured-gw", "some-model"); missing.HasEndpoint || missing.ProviderID != "unconfigured-gw" {
			t.Fatalf("ResolveStreamTarget(unconfigured-gw, some-model) = %+v, want unconfigured-gw without endpoint", missing)
		}
		if missingEmpty := svc.ResolveStreamTarget("unconfigured-gw", ""); missingEmpty.HasEndpoint || missingEmpty.ProviderID != "unconfigured-gw" {
			t.Fatalf("ResolveStreamTarget(unconfigured-gw, \"\") = %+v, want unconfigured-gw without endpoint", missingEmpty)
		}
	})

	t.Run("falls back to connected provider defaultModel and skips disabled, CLI-only, and utility models", func(t *testing.T) {
		home, root := setupIsolatedEnv(t)
		t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
		svc := NewService(0, "test", root, nil)
		if err := writeJSONMapFile(userHoxiModelsPath(), map[string]interface{}{
			"model":              "disabled-gw/disabled-model",
			"disabled_providers": []interface{}{"disabled-gw"},
			"provider": map[string]interface{}{
				"disabled-gw": map[string]interface{}{
					"npm": "@ai-sdk/openai-compatible",
					"options": map[string]interface{}{
						"baseURL": "https://disabled.invalid/v1",
						"apiKey":  "sk-disabled",
					},
					"models": map[string]interface{}{
						"disabled-model": map[string]interface{}{},
					},
				},
				"nokey-gw": map[string]interface{}{
					"npm": "@ai-sdk/openai-compatible",
					"options": map[string]interface{}{
						"baseURL": "https://nokey.invalid/v1",
					},
					"models": map[string]interface{}{
						"chat-model": map[string]interface{}{},
					},
				},
				"util-only-gw": map[string]interface{}{
					"npm": "@ai-sdk/openai-compatible",
					"options": map[string]interface{}{
						"baseURL":      "https://util.invalid/v1",
						"apiKey":       "sk-util",
						"defaultModel": "text-embedding-3-small",
					},
					"models": map[string]interface{}{
						"text-embedding-3-small": map[string]interface{}{},
						"whisper-1":              map[string]interface{}{},
						"no-tools-chat":          map[string]interface{}{"tool_call": false},
					},
				},
				"workhorse-gw": map[string]interface{}{
					"npm": "@ai-sdk/openai-compatible",
					"options": map[string]interface{}{
						"baseURL":      "https://workhorse.invalid/v1",
						"apiKey":       "sk-workhorse",
						"defaultModel": "preferred-chat",
					},
					"models": map[string]interface{}{
						"aaa-other-chat": map[string]interface{}{},
						"preferred-chat": map[string]interface{}{},
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		got := svc.ResolveStreamTarget("auto", "")
		if !got.HasEndpoint || got.ProviderID != "workhorse-gw" || got.ModelID != "preferred-chat" {
			t.Fatalf("ResolveStreamTarget(auto, \"\") = %+v, want workhorse-gw/preferred-chat", got)
		}
	})

	t.Run("ignores stale provider defaultModel not in selected models and accepts loopback/auth-header providers", func(t *testing.T) {
		home, root := setupIsolatedEnv(t)
		t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
		svc := NewService(0, "test", root, nil)
		if err := writeJSONMapFile(userHoxiModelsPath(), map[string]interface{}{
			"provider": map[string]interface{}{
				"local-ollama": map[string]interface{}{
					"npm": "@ai-sdk/openai-compatible",
					"options": map[string]interface{}{
						"baseURL":      "http://127.0.0.1:11434/v1",
						"defaultModel": "deleted-model",
					},
					"models": map[string]interface{}{
						"qwen2.5-coder:32b": map[string]interface{}{},
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		got := svc.ResolveStreamTarget("auto", "")
		if !got.HasEndpoint || got.ProviderID != "local-ollama" || got.ModelID != "qwen2.5-coder:32b" {
			t.Fatalf("ResolveStreamTarget(auto, \"\") = %+v, want local-ollama/qwen2.5-coder:32b", got)
		}

		// Explicit auth header without apiKey is also usable.
		if err := writeJSONMapFile(userHoxiModelsPath(), map[string]interface{}{
			"model": "hdr-gw/hdr-chat",
			"provider": map[string]interface{}{
				"hdr-gw": map[string]interface{}{
					"npm": "@ai-sdk/openai-compatible",
					"options": map[string]interface{}{
						"baseURL": "https://hdr.invalid/v1",
						"headers": map[string]interface{}{
							"Authorization": "Bearer hdr-token",
						},
					},
					"models": map[string]interface{}{
						"hdr-chat": map[string]interface{}{},
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
		gotHdr := svc.ResolveStreamTarget("auto", "")
		if !gotHdr.HasEndpoint || gotHdr.ProviderID != "hdr-gw" || gotHdr.ModelID != "hdr-chat" {
			t.Fatalf("ResolveStreamTarget(auto, \"\") with auth header = %+v, want hdr-gw/hdr-chat", gotHdr)
		}
	})

	t.Run("resolves global hoxi-auto and hoxi-orchestrator defaults while preserving empty customized pool semantics", func(t *testing.T) {
		home, root := setupIsolatedEnv(t)
		t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
		svc := NewService(0, "test", root, nil)
		if err := writeJSONMapFile(userHoxiModelsPath(), map[string]interface{}{
			"model": "hoxi-auto/daily",
			"provider": map[string]interface{}{
				"gw": map[string]interface{}{
					"npm": "@ai-sdk/openai-compatible",
					"options": map[string]interface{}{
						"baseURL": "https://gw.invalid/v1",
						"apiKey":  "sk-gw",
					},
					"models": map[string]interface{}{
						"daily-pick": map[string]interface{}{},
						"orch-pick":  map[string]interface{}{},
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
		if err := writeJSONMapFile(userAutoPoolsPath(), map[string]interface{}{
			"autoPools": map[string]interface{}{
				"daily": map[string]interface{}{
					"id":         "daily",
					"preset":     true,
					"strategy":   "priority",
					"customized": true,
					"candidates": []interface{}{
						map[string]interface{}{"providerID": "gw", "modelID": "daily-pick"},
					},
				},
				"free": map[string]interface{}{
					"id":         "free",
					"preset":     true,
					"strategy":   "round-robin",
					"customized": true,
					"candidates": []interface{}{},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		gotDaily := svc.ResolveStreamTarget("auto", "")
		if !gotDaily.HasEndpoint || gotDaily.ProviderID != "gw" || gotDaily.ModelID != "daily-pick" {
			t.Fatalf("ResolveStreamTarget(auto, \"\") with hoxi-auto/daily default = %+v, want gw/daily-pick", gotDaily)
		}

		// Explicit empty customized hoxi-auto/free pool must remain unresolved (never fall back to paid).
		if gotEmptyFree := svc.ResolveStreamTarget("hoxi-auto", "free"); gotEmptyFree.HasEndpoint {
			t.Fatalf("ResolveStreamTarget(hoxi-auto, free) on empty customized pool = %+v, want HasEndpoint=false", gotEmptyFree)
		}

		// Global default model set to an emptied hoxi-auto/free pool must ALSO remain
		// unresolved on implicit ("auto", "") requests rather than scanning out-of-pool paid models.
		if err := writeJSONMapFile(userHoxiModelsPath(), map[string]interface{}{
			"model": "hoxi-auto/free",
			"provider": map[string]interface{}{
				"gw": map[string]interface{}{
					"npm": "@ai-sdk/openai-compatible",
					"options": map[string]interface{}{
						"baseURL": "https://gw.invalid/v1",
						"apiKey":  "sk-gw",
					},
					"models": map[string]interface{}{
						"daily-pick": map[string]interface{}{},
						"orch-pick":  map[string]interface{}{},
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
		if gotImplicitEmptyFree := svc.ResolveStreamTarget("auto", ""); gotImplicitEmptyFree.HasEndpoint {
			t.Fatalf("ResolveStreamTarget(auto, \"\") with global default hoxi-auto/free on empty pool = %+v, want HasEndpoint=false", gotImplicitEmptyFree)
		}
		if gotImplicitBlank := svc.ResolveStreamTarget("", ""); gotImplicitBlank.HasEndpoint {
			t.Fatalf("ResolveStreamTarget(\"\", \"\") with global default hoxi-auto/free on empty pool = %+v, want HasEndpoint=false", gotImplicitBlank)
		}

		// Orchestrator virtual provider resolves from orchestrator.json.
		orchModel := "gw/orch-pick"
		if _, err := svc.UpdateOrchestratorConfig(map[string]*string{"orchestratorModel": &orchModel}); err != nil {
			t.Fatal(err)
		}
		gotOrch := svc.ResolveStreamTarget(OrchestratorProviderID, "default")
		if !gotOrch.HasEndpoint || gotOrch.ProviderID != "gw" || gotOrch.ModelID != "orch-pick" {
			t.Fatalf("ResolveStreamTarget(hoxi-orchestrator, default) = %+v, want gw/orch-pick", gotOrch)
		}
	})

	t.Run("returns no endpoint when zero HTTP providers are configured", func(t *testing.T) {
		home, root := setupIsolatedEnv(t)
		t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
		svc := NewService(0, "test", root, nil)
		got := svc.ResolveStreamTarget("auto", "")
		if got.HasEndpoint {
			t.Fatalf("ResolveStreamTarget(auto, \"\") without providers = %+v, want HasEndpoint=false", got)
		}
	})
}

func TestResolveEconomyModelResolvesDefaultAutoProvider(t *testing.T) {
	home, root := setupIsolatedEnv(t)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	svc := NewService(0, "test", root, nil)
	if err := writeJSONMapFile(userHoxiModelsPath(), map[string]interface{}{
		"model": "anthropic-custom/claude-opus-4-6",
		"provider": map[string]interface{}{
			"anthropic-custom": map[string]interface{}{
				"npm": "@ai-sdk/anthropic",
				"options": map[string]interface{}{
					"baseURL": "https://anthropic-custom.invalid/v1",
					"apiKey":  "sk-ant",
				},
				"models": map[string]interface{}{
					"claude-opus-4-6":  map[string]interface{}{},
					"claude-haiku-4-5": map[string]interface{}{},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	eco, ok := svc.ResolveEconomyModel("auto", "")
	if !ok || eco != "claude-haiku-4-5" {
		t.Fatalf("ResolveEconomyModel(auto, \"\") = (%q, %v), want (claude-haiku-4-5, true)", eco, ok)
	}
}
