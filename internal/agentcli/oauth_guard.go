package agentcli

import "strings"

// IsBlockedConsumerOAuthToken reports whether secret is a consumer subscription
// OAuth access token or legacy local-bridge sentinel that must never be
// extracted from its official CLI runtime or replayed over direct HTTP APIs.
func IsBlockedConsumerOAuthToken(secret string) bool {
	s := strings.TrimSpace(secret)
	if s == "" {
		return false
	}
	return strings.HasPrefix(s, "ya29.") ||
		strings.HasPrefix(s, "sk-ant-oat") ||
		s == "antigravity-local-oauth" ||
		s == "hoxi-local-antigravity-bridge" ||
		s == "claude-code-local-oauth" ||
		s == "hoxi-local-claude-code-bridge"
}

// IsConsumerOAuthRestrictedProvider reports whether providerID belongs to a
// vendor (Google Antigravity / Gemini, Anthropic / Claude Code) whose consumer
// OAuth credentials must stay inside their official CLI runtimes instead of
// being imported, synced, or refreshed by Hoxi's direct HTTP provider plane.
func IsConsumerOAuthRestrictedProvider(providerID string) bool {
	lower := strings.ToLower(strings.TrimSpace(providerID))
	switch lower {
	case "google", "gemini", "gemini-cli", "antigravity", "gemini-antigravity", "google-antigravity",
		"anthropic", "claude", "claude-code":
		return true
	}
	return strings.Contains(lower, "antigravity")
}

// IsBlockedConsumerOAuthEntry reports whether a stored auth.json entry carries
// a prohibited consumer OAuth credential for Google/Antigravity or Anthropic/Claude.
// Real API keys (e.g. AIza..., sk-ant-api03-...) remain allowed.
func IsBlockedConsumerOAuthEntry(providerID, credType, key, access, refresh string) bool {
	if IsBlockedConsumerOAuthToken(key) || IsBlockedConsumerOAuthToken(access) {
		return true
	}
	if !IsConsumerOAuthRestrictedProvider(providerID) {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(credType), "oauth") {
		return true
	}
	return strings.TrimSpace(key) == "" && (strings.TrimSpace(access) != "" || strings.TrimSpace(refresh) != "")
}

// IsBlockedConsumerOAuthMap is the map-backed counterpart of
// IsBlockedConsumerOAuthEntry for unmarshaled auth.json objects.
func IsBlockedConsumerOAuthMap(providerID string, raw any) bool {
	m, ok := raw.(map[string]any)
	if !ok || m == nil {
		return false
	}
	str := func(k string) string {
		v, _ := m[k].(string)
		return v
	}
	return IsBlockedConsumerOAuthEntry(providerID, str("type"), str("key"), str("access"), str("refresh"))
}
