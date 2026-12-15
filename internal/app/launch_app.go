package app

import (
	"flag"
	"strings"

	"github.com/hoxiai/hoxi/internal/appbridge"
	"github.com/hoxiai/hoxi/internal/gateway"
)

func registerLaunchAppFlags(cfg *Config) {
	flag.StringVar(&cfg.AppID, "app", envOr("HOXI_LAUNCH_APP", ""), "target app ID to open directly on launch")
	flag.StringVar(&cfg.AppTab, "app-tab", envOr("HOXI_LAUNCH_APP_TAB", ""), "optional main tab ID within the target app")
}

// parseLaunchAppArgs extracts validated --app and --app-tab arguments from a
// desktop invocation or second-instance handoff. Invalid identifiers are ignored.
func parseLaunchAppArgs(args []string) (appID, tab string) {
	for i := 0; i < len(args); i++ {
		arg := strings.TrimSpace(args[i])
		if arg == "" {
			continue
		}
		switch {
		case arg == "--app" || arg == "-app":
			if i+1 < len(args) {
				i++
				if cand := strings.TrimSpace(args[i]); appbridge.ValidAppID(cand) {
					appID = cand
				}
			}
		case strings.HasPrefix(arg, "--app="):
			if cand := strings.TrimSpace(strings.TrimPrefix(arg, "--app=")); appbridge.ValidAppID(cand) {
				appID = cand
			}
		case strings.HasPrefix(arg, "-app="):
			if cand := strings.TrimSpace(strings.TrimPrefix(arg, "-app=")); appbridge.ValidAppID(cand) {
				appID = cand
			}
		case arg == "--app-tab" || arg == "-app-tab":
			if i+1 < len(args) {
				i++
				if cand := strings.TrimSpace(args[i]); appbridge.ValidAppID(cand) {
					tab = cand
				}
			}
		case strings.HasPrefix(arg, "--app-tab="):
			if cand := strings.TrimSpace(strings.TrimPrefix(arg, "--app-tab=")); appbridge.ValidAppID(cand) {
				tab = cand
			}
		case strings.HasPrefix(arg, "-app-tab="):
			if cand := strings.TrimSpace(strings.TrimPrefix(arg, "-app-tab=")); appbridge.ValidAppID(cand) {
				tab = cand
			}
		}
	}
	if appID == "" {
		tab = ""
	}
	return appID, tab
}

func launchAppIntentFromArgs(args []string) (gateway.DesktopIntent, bool) {
	appID, tab := parseLaunchAppArgs(args)
	if appID == "" {
		return gateway.DesktopIntent{}, false
	}
	return gateway.DesktopIntent{
		Action: gateway.DesktopIntentActionOpenApp,
		AppID:  appID,
		Tab:    tab,
	}, true
}
