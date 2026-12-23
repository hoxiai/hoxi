package gateway

import "strings"

func mcpEntryHasHeaders(raw any) bool {
	entry, ok := raw.(map[string]any)
	if !ok || len(entry) == 0 {
		return false
	}
	switch h := entry["headers"].(type) {
	case map[string]string:
		for k, v := range h {
			if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
				return true
			}
		}
	case map[string]any:
		for k, v := range h {
			if strings.TrimSpace(k) != "" {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					return true
				}
			}
		}
	}
	return false
}
