package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/hoxiai/hoxi/internal/browser"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

var browserSettingsMu sync.Mutex

func (g *Gateway) loadBrowserSettings() {
	if g == nil || g.browser == nil {
		return
	}
	if profileDir := hoxipaths.BrowserProfileDir(); profileDir != "" {
		g.browser.SetProfileRoot(profileDir)
		g.browser.SetDefaultWindowMode(true)
	}
	cfg := browser.LoadSettings(browser.SettingsPath())
	_ = g.browser.SetIdleMinutes(cfg.IdleMinutes)
	_ = g.browser.SetDefaultMode(cfg.DefaultMode)
	_ = g.browser.SetBackgroundProfileScope(cfg.BackgroundProfileScope)
}

func (g *Gateway) attachBrowserBootstrap(resp map[string]any) {
	resp["browserIdleMinutes"] = g.browserIdleMinutes()
	resp["browserDefaultMode"] = g.browserDefaultMode()
	resp["browserBackgroundScope"] = g.browserBackgroundScope()
}

func (g *Gateway) browserIdleMinutes() int {
	if g == nil || g.browser == nil {
		return browser.DefaultIdleMinutes
	}
	return g.browser.IdleMinutes()
}

func (g *Gateway) browserDefaultMode() string {
	if g == nil || g.browser == nil {
		return browser.DefaultModeWindow
	}
	return g.browser.DefaultMode()
}

func (g *Gateway) browserBackgroundScope() string {
	if g == nil || g.browser == nil {
		return browser.BackgroundScopeSession
	}
	return g.browser.BackgroundProfileScope()
}

func (g *Gateway) currentBrowserSettings() browser.Settings {
	return browser.Settings{
		IdleMinutes:            g.browserIdleMinutes(),
		DefaultMode:            g.browserDefaultMode(),
		BackgroundProfileScope: g.browserBackgroundScope(),
	}
}

// handleBrowserSettings reads or updates the built-in Chrome lifecycle settings
// (idle auto-close minutes, default launch mode, and background profile scope).
// Desktop-only: remote controllers cannot mutate host Chrome process policies.
func (g *Gateway) handleBrowserSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if isRemoteRequest(r) {
		writeJSONError(w, http.StatusForbidden, "browser settings are only available on the desktop")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, g.currentBrowserSettings())
	case http.MethodPut, http.MethodPost:
		var input struct {
			IdleMinutes            *int    `json:"idleMinutes"`
			DefaultMode            *string `json:"defaultMode"`
			BackgroundProfileScope *string `json:"backgroundProfileScope"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&input); err != nil || (input.IdleMinutes == nil && input.DefaultMode == nil && input.BackgroundProfileScope == nil) {
			writeJSONError(w, http.StatusBadRequest, "idleMinutes, defaultMode, or backgroundProfileScope is required")
			return
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			writeJSONError(w, http.StatusBadRequest, "expected exactly one JSON object")
			return
		}
		browserSettingsMu.Lock()
		defer browserSettingsMu.Unlock()
		next := browser.LoadSettings(browser.SettingsPath())
		if input.IdleMinutes != nil {
			if err := browser.ValidateIdleMinutes(*input.IdleMinutes); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			next.IdleMinutes = *input.IdleMinutes
		}
		if input.DefaultMode != nil {
			mode := strings.TrimSpace(*input.DefaultMode)
			if err := browser.ValidateDefaultMode(mode); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			next.DefaultMode = mode
		}
		if input.BackgroundProfileScope != nil {
			bgScope := strings.TrimSpace(*input.BackgroundProfileScope)
			if err := browser.ValidateBackgroundScope(bgScope); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			next.BackgroundProfileScope = bgScope
		}
		if err := browser.SaveFullSettings(browser.SettingsPath(), next); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not persist browser settings")
			return
		}
		if g.browser != nil {
			_ = g.browser.SetIdleMinutes(next.IdleMinutes)
			_ = g.browser.SetDefaultMode(next.DefaultMode)
			_ = g.browser.SetBackgroundProfileScope(next.BackgroundProfileScope)
		}
		writeJSON(w, http.StatusOK, g.currentBrowserSettings())
	default:
		w.Header().Set("Allow", "GET, PUT, POST")
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
