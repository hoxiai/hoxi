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
		strings.HasPrefix(s, "1//") ||
		strings.HasPrefix(s, "sk-ant-oat") ||
		strings.HasPrefix(s, "sk-ant-ort") ||
		s == "antigravity-local-oauth" ||
		s == "hoxi-local-antigravity-bridge" ||
		s == "claude-code-local-oauth" ||
		s == "hoxi-local-claude-code-bridge"
}

// IsBlockedConsumerOAuthHeaderValue checks raw header values including scheme
// prefixes such as "Bearer ya29...." or "Bearer sk-ant-oat...".
func IsBlockedConsumerOAuthHeaderValue(raw string) bool {
	v := strings.TrimSpace(raw)
	if v == "" {
		return false
	}
	if IsBlockedConsumerOAuthToken(v) {
		return true
	}
	if sp := strings.IndexAny(v, " \t"); sp > 0 {
		return IsBlockedConsumerOAuthToken(strings.TrimSpace(v[sp+1:]))
	}
	return false
}

// ScrubBlockedConsumerOAuthHeaders deletes any header entries carrying a
// blocked consumer OAuth token and reports whether any entry was removed.
func ScrubBlockedConsumerOAuthHeaders(headers map[string]any) bool {
	if len(headers) == 0 {
		return false
	}
	removed := false
	for k, v := range headers {
		if s, ok := v.(string); ok && IsBlockedConsumerOAuthHeaderValue(s) {
			delete(headers, k)
			removed = true
		}
	}
	return removed
}

// IsBlockedConsumerOAuthProviderConfig reports whether a provider config patch
// carries a blocked consumer OAuth credential (in options.apiKey, options.headers,
// or an oauth block on a restricted Google/Anthropic consumer provider).
func IsBlockedConsumerOAuthProviderConfig(providerID string, cfg map[string]any) bool {
	if cfg == nil {
		return false
	}
	if rawOAuth, ok := cfg["oauth"].(map[string]any); ok && len(rawOAuth) > 0 {
		if IsConsumerOAuthRestrictedProvider(providerID) || IsBlockedConsumerOAuthMap(providerID, rawOAuth) {
			return true
		}
	}
	if opts, ok := cfg["options"].(map[string]any); ok {
		if apiKey, _ := opts["apiKey"].(string); IsBlockedConsumerOAuthHeaderValue(apiKey) {
			return true
		}
		if hdrs, ok := opts["headers"].(map[string]any); ok {
			for _, v := range hdrs {
				if s, ok := v.(string); ok && IsBlockedConsumerOAuthHeaderValue(s) {
					return true
				}
			}
		}
	}
	return false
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
	if IsBlockedConsumerOAuthToken(key) || IsBlockedConsumerOAuthToken(access) || IsBlockedConsumerOAuthToken(refresh) {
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
