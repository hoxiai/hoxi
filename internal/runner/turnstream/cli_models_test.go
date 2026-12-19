package turnstream

import (
	"strings"
	"testing"
)

func TestClaudeArgsEnablePartialMessages(t *testing.T) {
	t.Parallel()
	args := strings.Join(BuildClaudeArgs("build", "sonnet", "", ""), " ")
	for _, flag := range []string{"--output-format stream-json", "--include-partial-messages", "--verbose"} {
		if !strings.Contains(args, flag) {
			t.Fatalf("missing streaming flag %q: %s", flag, args)
		}
	}
}

func TestInferOfficialRunnerModelSpecClaudeContextLimits(t *testing.T) {
	t.Parallel()
	cases := []struct {
		slug    string
		ctx     int
		out     int
		inCost  float64
		outCost float64
	}{
		// Antigravity slugs carry an effort suffix; the 5.x window is 1M.
		{"claude-opus-5-5-high", 1000000, 128000, 5.00, 25.00},
		{"claude-sonnet-5-5-medium", 1000000, 128000, 3.00, 15.00},
		// Claude Code ids, including its explicit long-context tag.
		{"claude-opus-5-5", 1000000, 128000, 5.00, 25.00},
		{"claude-fable-5-1[1m]", 1000000, 128000, 5.00, 25.00},
		{"claude-sonnet-4-5[1m]", 1000000, 64000, 3.00, 15.00},
		// Claude 5.x (including Haiku 5.5) runs a 1M / 128K window; older or unversioned ids keep 200K.
		{"claude-opus-4-7", 200000, 64000, 5.00, 25.00},
		{"claude-3-5-sonnet", 200000, 64000, 3.00, 15.00},
		{"claude-haiku-4-5", 200000, 64000, 0.80, 4.00},
		{"claude-haiku-5-5", 1000000, 128000, 0.80, 4.00},
		{"sonnet", 200000, 64000, 3.00, 15.00},
		{"haiku", 200000, 64000, 0.80, 4.00},
		// GPT / Codex / Gemini 4 family parity with web/src/store/model-limits.ts.
		{"gpt-5.6-astra", 1050000, 128000, 6.00, 24.00},
		{"gpt-6-pro", 1050000, 128000, 6.00, 24.00},
		{"gpt-6-luna", 1050000, 128000, 0.25, 1.00},
		{"gpt-5.5-sol", 1000000, 128000, 3.00, 12.00},
		{"gpt-5.5-luna", 400000, 128000, 0.25, 1.00},
		{"gpt-5-codex", 400000, 128000, 2.00, 8.00},
		{"gemini-4-carbon", 1000000, 131072, 1.25, 10.00},
	}
	for _, tc := range cases {
		ctx, out, inCost, outCost, _, _ := inferOfficialRunnerModelSpec(tc.slug)
		if ctx != tc.ctx || out != tc.out || inCost != tc.inCost || outCost != tc.outCost {
			t.Errorf("%s: got ctx=%d out=%d cost=%.2f/%.2f, want ctx=%d out=%d cost=%.2f/%.2f",
				tc.slug, ctx, out, inCost, outCost, tc.ctx, tc.out, tc.inCost, tc.outCost)
		}
	}
}

func TestBuildAgyModelItemsReportsClaudeFiveWindow(t *testing.T) {
	t.Parallel()
	items := buildAgyModelItems([]string{"claude-opus-5-5-high", "gemini-3-pro"}, nil)
	byID := map[string]int{}
	for _, it := range items {
		byID[it.ID] = it.ContextLimit
	}
	if byID["claude-opus-5-5-high"] != 1000000 {
		t.Fatalf("claude-opus-5-5-high context = %d, want 1000000", byID["claude-opus-5-5-high"])
	}
	if byID["gemini-3-pro"] != 1000000 {
		t.Fatalf("gemini-3-pro context = %d, want 1000000", byID["gemini-3-pro"])
	}
}

func TestClaudeMajorVersion(t *testing.T) {
	t.Parallel()
	cases := map[string]int{
		"claude-opus-5-5-high": 5,
		"claude-3-5-sonnet":    3,
		"claude-fable-5-1[1m]": 5,
		"claude-opus-10-1":     10,
		"opus":                 0,
		"claude":               0,
		"gemini-3-pro":         0,
	}
	for slug, want := range cases {
		if got := claudeMajorVersion(slug); got != want {
			t.Errorf("claudeMajorVersion(%q) = %d, want %d", slug, got, want)
		}
	}
}

func TestResolveAgyModelAndEffortOmitsFlagForSuffixedSlugs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		model      string
		effort     string
		wantModel  string
		wantEffort string
		wantFlag   bool
	}{
		{"gemini-4-neon-xhigh", "xhigh", "gemini-4-neon-xhigh", "", false},
		{"gemini-4-neon-xhigh", "high", "gemini-4-neon-high", "", false},
		{"gemini-4-argon-low", "high", "gemini-4-argon-high", "", false},
		{"gemini-4-carbon-low", "high", "gemini-4-carbon-high", "", false},
		{"claude-opus-5-5-medium", "high", "claude-opus-5-5-high", "", false},
		{"gpt-oss-120b-medium", "high", "gpt-oss-120b-medium", "", false},
		{"gemini-4-argon-low", "", "gemini-4-argon-low", "", false},
		// Unsuffixed slugs keep the explicit --effort flag.
		{"claude-sonnet-4-6", "high", "claude-sonnet-4-6", "high", true},
		{"gemini-4-argon", "high", "gemini-4-argon", "high", true},
	}
	for _, tc := range cases {
		gotModel, gotEffort := ResolveAgyModelAndEffort(tc.model, tc.effort)
		if gotModel != tc.wantModel || gotEffort != tc.wantEffort {
			t.Errorf("ResolveAgyModelAndEffort(%q, %q) = (%q, %q), want (%q, %q)",
				tc.model, tc.effort, gotModel, gotEffort, tc.wantModel, tc.wantEffort)
		}
		joined := strings.Join(BuildAgyArgs("build", tc.model, tc.effort, ""), " ")
		if !strings.Contains(joined, "--model "+tc.wantModel) {
			t.Errorf("BuildAgyArgs(%q, %q) missing --model %s: %s", tc.model, tc.effort, tc.wantModel, joined)
		}
		hasEffort := strings.Contains(joined, "--effort")
		if hasEffort != tc.wantFlag {
			t.Errorf("BuildAgyArgs(%q, %q) has --effort=%v, want %v: %s", tc.model, tc.effort, hasEffort, tc.wantFlag, joined)
		}
	}
}

func TestInferClaudeModelEffortsHaiku5And46Bounds(t *testing.T) {
	t.Parallel()
	if effs, def, ok := InferClaudeModelEfforts("claude-haiku-5-5"); !ok || def != "medium" || len(effs) != 4 || effs[3] != "max" {
		t.Fatalf("claude-haiku-5-5 efforts = (%v, %q, %v), want ([low medium high max], medium, true)", effs, def, ok)
	}
	if effs, _, ok := InferClaudeModelEfforts("claude-haiku-4-5"); ok || len(effs) != 0 {
		t.Fatalf("claude-haiku-4-5 efforts = (%v, %v), want empty/false", effs, ok)
	}
	if effs, _, ok := InferClaudeModelEfforts("claude-opus-4-6[1m]"); !ok || len(effs) != 4 || effs[3] != "max" {
		t.Fatalf("claude-opus-4-6[1m] must omit xhigh, got (%v, %v)", effs, ok)
	}
	if effs, _, ok := InferClaudeModelEfforts("claude-opus-4-7[1m]"); !ok || len(effs) != 5 || effs[3] != "xhigh" {
		t.Fatalf("claude-opus-4-7[1m] must include xhigh, got (%v, %v)", effs, ok)
	}
	ctx, out, _, _, _, reasoning := inferOfficialRunnerModelSpec("claude-haiku-5-5")
	if ctx != 1000000 || out != 128000 || !reasoning {
		t.Fatalf("claude-haiku-5-5 spec = ctx:%d out:%d reasoning:%v, want 1M/128K/true", ctx, out, reasoning)
	}
}
