package agentcli

import "testing"

func TestIsBlockedConsumerOAuthEntry(t *testing.T) {
	blocked := []struct {
		name                            string
		providerID, typ, key, acc, refr string
	}{
		{"google explicit oauth", "google", "oauth", "", "ya29.abc", "1//ref"},
		{"google refresh only", "google", "", "", "", "1//ref"},
		{"gemini oauth", "gemini", "oauth", "", "tok", "ref"},
		{"antigravity plugin provider", "opencode-antigravity-auth", "oauth", "", "tok", "ref"},
		{"anthropic explicit oauth", "anthropic", "oauth", "", "sk-ant-oat01-xyz", "ref"},
		{"claude-code refresh only", "claude-code", "", "", "", "ref"},
		{"custom provider carrying ya29 token", "my-proxy", "api", "ya29.leaked", "", ""},
		{"custom provider carrying claude oat token", "my-proxy", "api", "sk-ant-oat01-leaked", "", ""},
		{"legacy antigravity bridge sentinel", "google", "api", "hoxi-local-antigravity-bridge", "", ""},
		{"legacy claude bridge sentinel", "claude-code", "api", "claude-code-local-oauth", "", ""},
	}
	for _, tc := range blocked {
		t.Run("block/"+tc.name, func(t *testing.T) {
			if !IsBlockedConsumerOAuthEntry(tc.providerID, tc.typ, tc.key, tc.acc, tc.refr) {
				t.Fatalf("expected %+v to be blocked", tc)
			}
		})
	}

	allowed := []struct {
		name                            string
		providerID, typ, key, acc, refr string
	}{
		{"real google api key", "google", "api", "AIzaSyRealKey123", "", ""},
		{"real anthropic api key", "anthropic", "api", "sk-ant-api03-realkey", "", ""},
		{"openrouter oauth", "openrouter", "oauth", "", "or-access", "or-refresh"},
		{"github copilot oauth", "github-copilot", "oauth", "", "ghu_access", "ghu_refresh"},
		{"openai codex oauth", "openai", "oauth", "", "eyJhbGciOi...", "rt_openai"},
		{"custom enterprise pkce", "acme-oauth", "oauth", "", "tok_v1", "ref_v1"},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			if IsBlockedConsumerOAuthEntry(tc.providerID, tc.typ, tc.key, tc.acc, tc.refr) {
				t.Fatalf("expected %+v to be allowed", tc)
			}
		})
	}
}
