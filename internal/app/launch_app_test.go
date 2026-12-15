package app

import "testing"

func TestParseLaunchAppArgs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantApp string
		wantTab string
	}{
		{
			name:    "split flags",
			args:    []string{"--app", "cutark", "--app-tab", "studio"},
			wantApp: "cutark",
			wantTab: "studio",
		},
		{
			name:    "equals flags",
			args:    []string{"--app=my-app.1", "-app-tab=overview"},
			wantApp: "my-app.1",
			wantTab: "overview",
		},
		{
			name:    "tab without app ignored",
			args:    []string{"--app-tab", "studio"},
			wantApp: "",
			wantTab: "",
		},
		{
			name:    "reject path traversal and control chars",
			args:    []string{"--app", "../etc", "--app-tab", "a/b"},
			wantApp: "",
			wantTab: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotApp, gotTab := parseLaunchAppArgs(tc.args)
			if gotApp != tc.wantApp || gotTab != tc.wantTab {
				t.Fatalf("parseLaunchAppArgs(%v) = (%q, %q), want (%q, %q)", tc.args, gotApp, gotTab, tc.wantApp, tc.wantTab)
			}
		})
	}
}

func TestLaunchAppIntentFromArgs(t *testing.T) {
	intent, ok := launchAppIntentFromArgs([]string{"--app", "cutark", "--app-tab", "studio"})
	if !ok {
		t.Fatal("expected launch app intent")
	}
	if intent.AppID != "cutark" || intent.Tab != "studio" || intent.Action != "open-app" {
		t.Fatalf("unexpected intent: %+v", intent)
	}
	if _, ok := launchAppIntentFromArgs([]string{"--app", "../bad"}); ok {
		t.Fatal("expected invalid app id to be rejected")
	}
}
