//go:build windows

package app

import "testing"

func TestResolveWindowsLocale(t *testing.T) {
	noEnv := func(string) string { return "" }

	// Simplified Chinese (0x0804) and Traditional Chinese (0x0404) share primary LANGID 0x04.
	for _, langID := range []uint16{0x0804, 0x0404, 0x0c04, 0x1004} {
		got := resolveWindowsLocale(func() (uint16, bool) { return langID, true }, noEnv)
		if got != "zh-CN" {
			t.Fatalf("langID 0x%04x: got %q, want zh-CN", langID, got)
		}
	}

	// Non-Chinese UI language falls back to env, then en-US.
	if got := resolveWindowsLocale(func() (uint16, bool) { return 0x0409, true }, noEnv); got != "en-US" {
		t.Fatalf("en-US langID: got %q, want en-US", got)
	}
	envZH := func(k string) string {
		if k == "LANG" {
			return "zh_CN.UTF-8"
		}
		return ""
	}
	if got := resolveWindowsLocale(func() (uint16, bool) { return 0x0409, true }, envZH); got != "zh-CN" {
		t.Fatalf("LANG=zh_CN fallback: got %q, want zh-CN", got)
	}
	if got := resolveWindowsLocale(func() (uint16, bool) { return 0, false }, envZH); got != "zh-CN" {
		t.Fatalf("unavailable API + LANG=zh_CN fallback: got %q, want zh-CN", got)
	}
	if got := resolveWindowsLocale(func() (uint16, bool) { return 0, false }, noEnv); got != "en-US" {
		t.Fatalf("unavailable API + empty env: got %q, want en-US", got)
	}
}
