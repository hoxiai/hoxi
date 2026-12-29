package browser

import (
	"strings"
	"testing"
)

func TestScopedWindowProfileKey(t *testing.T) {
	prefix := "v2_5_store_" + strings.Repeat("a", 90)
	long := "workstore_v2_96_" + strings.Repeat("a", 96) + "_" + strings.Repeat("b", 96)
	if !sessionPattern.MatchString(long) || sessionPattern.MatchString(strings.Repeat("a", 129)) || sessionPattern.MatchString(long+"/bad") {
		t.Fatal("invalid session bounds")
	}
	first := sanitizeProfileSubKey(prefix + "A")
	if first == "" || first == sanitizeProfileSubKey(prefix+"a") || sanitizeProfileSubKey(prefix+"/bad") != "" {
		t.Fatal("scoped profile lost its identity or accepted a path")
	}
}
