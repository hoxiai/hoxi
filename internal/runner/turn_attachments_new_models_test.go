package runner

import "testing"

func TestInferNativeModalityByModelIDNewModels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		prov, model, mod string
		want             bool
	}{
		{"anthropic", "claude-opus-5-5", "pdf", true},
		{"anthropic", "claude-haiku-5-5", "pdf", true},
		{"anthropic", "claude-fable", "pdf", true},
		{"anthropic", "claude-mythos", "pdf", true},
		{"anthropic", "claude-3-opus-20240229", "pdf", false},
		{"openai", "gpt-6.3-astra", "pdf", true},
		{"openai", "gpt-6.1-sol", "pdf", true},
		{"openai", "gpt-7", "pdf", true},
		{"openai", "o5-mini", "pdf", true},
		{"openrouter", "openai/gpt-5.4", "pdf", true},
		{"subapi", "subapi-gpt-6.1-sol", "pdf", true},
		{"groq", "openai/gpt-oss-120b", "pdf", false},
		{"deepseek", "deepseek-chat", "pdf", false},
		{"dashscope", "qwen3.8-max", "video", true},
		{"dashscope", "qwen4-plus", "video", true},
		{"dashscope", "qwen3-coder-plus", "video", false},
	} {
		if got := inferNativeModalityByModelID(tc.prov, tc.model, tc.mod); got != tc.want {
			t.Errorf("inferNativeModalityByModelID(%q, %q, %q) = %v, want %v", tc.prov, tc.model, tc.mod, got, tc.want)
		}
	}
}
