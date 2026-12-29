package runner

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildTurnSystemPromptIncludesHoxiIdentityAndExecutionGuidance(t *testing.T) {
	got := buildTurnSystemPrompt(SessionRecord{}, "Caller instruction")
	for _, want := range []string{
		"<hoxi_identity>",
		"</hoxi_identity>",
		"https://hoxi.ai",
		"https://github.com/hoxiai/hoxi",
		"Apache-2.0 open-core",
		"Hoxi command execution:",
		"hoxi_browser",
		"hoxi-browser",
		"hoxi_computer",
		"hoxi-computer",
		"Caller instruction",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("buildTurnSystemPrompt missing %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "<hoxi_identity>") >= strings.Index(got, "Hoxi command execution:") {
		t.Fatalf("expected <hoxi_identity> before command execution guidance:\n%s", got)
	}
}

func TestRegisterPromptGuidanceAppendsAndDeduplicates(t *testing.T) {
	promptGuidanceMu.Lock()
	prev := append([]string(nil), extraPromptGuidance...)
	extraPromptGuidance = nil
	promptGuidanceMu.Unlock()
	t.Cleanup(func() {
		promptGuidanceMu.Lock()
		extraPromptGuidance = prev
		promptGuidanceMu.Unlock()
	})

	RegisterPromptGuidance("  extra rule line  ")
	RegisterPromptGuidance("extra rule line")
	RegisterPromptGuidance("")

	got := effectiveCommandExecutionGuidance()
	if count := strings.Count(got, "extra rule line"); count != 1 {
		t.Fatalf("expected extra rule line once, got %d in:\n%s", count, got)
	}
}

func TestBuildTurnSystemPromptUsesLeanGuidanceForNativeRuntime(t *testing.T) {
	cliPrompt := buildTurnSystemPrompt(SessionRecord{Runtime: string(RuntimeClaudeCode)}, "Caller instruction")
	nativePrompt := buildTurnSystemPrompt(SessionRecord{Runtime: string(RuntimeNative)}, "Caller instruction")

	if !strings.Contains(nativePrompt, "<hoxi_identity>") || !strings.Contains(nativePrompt, "Caller instruction") {
		t.Fatalf("native prompt missing identity or caller instruction:\n%s", nativePrompt)
	}
	if strings.Contains(nativePrompt, "hoxi code-index context") || strings.Contains(nativePrompt, "hoxi image generate") {
		t.Fatalf("native prompt should omit duplicated CLI shell commands:\n%s", nativePrompt)
	}
	if len(nativePrompt) >= len(cliPrompt) {
		t.Fatalf("expected native prompt (%d bytes) to be leaner than CLI prompt (%d bytes)", len(nativePrompt), len(cliPrompt))
	}
	for name, prompt := range map[string]string{"cli": cliPrompt, "native": nativePrompt} {
		for _, want := range []string{
			`"directory":""`,
			`"targetPaths":[]`,
			"nested Git repository",
		} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("%s guidance missing unified subtask scope contract %q:\n%s", name, want, prompt)
			}
		}
		// Keep the entire hoxi-subtasks schema + scope clause on the single line
		// containing "hoxi-subtasks" so child subagent prompt stripping drops it cleanly.
		var subtaskLines []string
		for _, line := range strings.Split(prompt, "\n") {
			if strings.Contains(line, "hoxi-subtasks") {
				subtaskLines = append(subtaskLines, line)
			}
		}
		if len(subtaskLines) != 1 || !strings.Contains(subtaskLines[0], `"targetPaths":[]`) || !strings.Contains(subtaskLines[0], "nested Git repository") {
			t.Fatalf("%s guidance must keep hoxi-subtasks schema and scope rule on a single strippable line, got %q", name, subtaskLines)
		}
	}
}

func TestBuildTurnSystemPromptAddsAgyGitGuidanceOnlyForAgyRuntimes(t *testing.T) {
	agyPrompt := buildTurnSystemPrompt(SessionRecord{Runtime: string(RuntimeAntigravity)}, "Caller instruction")
	if !strings.HasPrefix(agyPrompt, commandExecutionGuidance) {
		t.Fatalf("antigravity prompt must keep commandExecutionGuidance prefix:\n%s", agyPrompt)
	}
	if !strings.Contains(agyPrompt, agyGitPathGuidance) {
		t.Fatalf("antigravity prompt missing agyGitPathGuidance:\n%s", agyPrompt)
	}

	t.Setenv("GEMINI_BIN", "/nonexistent/gemini")
	for _, rt := range []RuntimeType{
		RuntimeNative,
		RuntimeClaudeCode,
		RuntimeCodex,
		RuntimeOpenCode,
		RuntimeGeminiCLI,
		RuntimeQoder,
		RuntimeCodeBuddy,
	} {
		got := buildTurnSystemPrompt(SessionRecord{Runtime: string(rt), ModelID: "gemini-2.5-pro"}, "Caller instruction")
		if strings.Contains(got, agyGitPathGuidance) {
			t.Fatalf("runtime %s unexpectedly received agyGitPathGuidance:\n%s", rt, got)
		}
	}

	svc := NewService(t.TempDir(), nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	if retryAgy := svc.fallbackCLISystemForFreshRetryWithModel("ses_agy", string(RuntimeAntigravity), "gemini-4-neon-high", "prompt"); !strings.Contains(retryAgy, agyGitPathGuidance) {
		t.Fatalf("antigravity fresh retry fallback missing agyGitPathGuidance:\n%s", retryAgy)
	}
	if retryClaude := svc.fallbackCLISystemForFreshRetryWithModel("ses_cc", string(RuntimeClaudeCode), "claude-sonnet-4-6", "prompt"); strings.Contains(retryClaude, agyGitPathGuidance) {
		t.Fatalf("claude fresh retry fallback unexpectedly included agyGitPathGuidance:\n%s", retryClaude)
	}
}
