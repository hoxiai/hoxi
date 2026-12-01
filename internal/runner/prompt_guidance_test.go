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
