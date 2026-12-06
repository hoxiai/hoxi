package runner

import (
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
}
