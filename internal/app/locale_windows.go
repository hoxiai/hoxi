//go:build windows

package app

import (
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

const winLangChinese = 0x04

var (
	modLocaleKernel32        = windows.NewLazySystemDLL("kernel32.dll")
	procGetUserDefaultUILang = modLocaleKernel32.NewProc("GetUserDefaultUILanguage")
)

// systemLocale maps the user's Windows UI language (with standard locale env
// fallback) to a Hoxi UI locale, for native dialogs raised before the web UI
// reported its locale.
func systemLocale() string {
	return resolveWindowsLocale(queryWindowsUserDefaultUILang, os.Getenv)
}

func queryWindowsUserDefaultUILang() (uint16, bool) {
	if procGetUserDefaultUILang.Find() != nil {
		return 0, false
	}
	langID, _, _ := procGetUserDefaultUILang.Call()
	return uint16(langID), true
}

func resolveWindowsLocale(getLang func() (uint16, bool), getenv func(string) string) string {
	if getLang != nil {
		if langID, ok := getLang(); ok && langID&0x3ff == winLangChinese {
			return "zh-CN"
		}
	}
	if getenv != nil {
		for _, key := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(getenv(key))), "zh") {
				return "zh-CN"
			}
		}
	}
	return "en-US"
}
