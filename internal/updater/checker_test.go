package updater

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/buildinfo"
)

func TestUpdaterCheckerWithMockServer(t *testing.T) {
	var capturedUA string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/hoxi/upgrade" {
			http.NotFound(w, r)
			return
		}
		capturedUA = r.Header.Get("User-Agent")

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":         0,
			"version":      "0.3.0",
			"versionCode":  300000,
			"needUpdate":   true,
			"title":        "Hoxi v0.3.0 Released",
			"releaseNotes": "- Feature: One-click auth\n- Feature: Auto update",
			"downloadUrl":  "https://github.com/hoxiai/hoxi/releases/download/v0.3.0/Hoxi.dmg",
			"mirrors": map[string]string{
				"global": "https://github.com/hoxiai/hoxi/releases/download/v0.3.0/Hoxi.dmg",
			},
			"mandatory": false,
			"sha256":    "abcdef1234567890",
		})
	}))
	defer ts.Close()

	checker := NewChecker("0.1.0", nil)
	checker.serverBaseURL = ts.URL

	res, err := checker.Check(context.Background())
	if err != nil {
		t.Fatalf("unexpected check error: %v", err)
	}

	if !res.NeedUpdate {
		t.Errorf("expected needUpdate=true, got false")
	}
	if res.LatestVersion != "0.3.0" {
		t.Errorf("expected version 0.3.0, got %s", res.LatestVersion)
	}
	if res.Mirrors.Global == "" {
		t.Errorf("expected the GitHub mirror populated, got %+v", res.Mirrors)
	}
	if res.SHA256 != "abcdef1234567890" {
		t.Errorf("expected sha256 abcdef1234567890, got %s", res.SHA256)
	}
	if !strings.HasPrefix(capturedUA, "HoxiDesktop/0.1.0 (") || !strings.HasSuffix(capturedUA, ")") {
		t.Errorf("User-Agent = %q, want HoxiDesktop/0.1.0 (<os>-<arch>)", capturedUA)
	}
}

func TestDefaultCheckerReportsEmbeddedVersion(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("version") != buildinfo.Version {
			t.Errorf("update request version = %q, want %q", r.URL.Query().Get("version"), buildinfo.Version)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"0.2.1","needUpdate":false}`))
	}))
	defer ts.Close()
	checker := NewChecker("", nil)
	checker.serverBaseURL = ts.URL
	result, err := checker.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.CurrentVersion != buildinfo.Version {
		t.Fatalf("reported current version = %q, want %q", result.CurrentVersion, buildinfo.Version)
	}
}

func TestCheckerNormalizesCDNAndGitHubMirrors(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":        0,
			"version":     "0.7.3",
			"needUpdate":  true,
			"downloadUrl": "https://cdn.hoxi.dev/hoxi-desktop/v0.7.3/Hoxi-0.7.3-darwin-arm64.dmg",
			"mirrors": map[string]string{
				"global": "https://cdn.hoxi.dev/hoxi-desktop/v0.7.3/Hoxi-0.7.3-darwin-arm64.dmg",
			},
			"sha256": "abcdef1234567890",
		})
	}))
	defer ts.Close()

	checker := NewChecker("0.7.2", nil)
	checker.serverBaseURL = ts.URL

	res, err := checker.Check(context.Background())
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	wantCDN := "https://cdn.hoxi.dev/hoxi-desktop/v0.7.3/Hoxi-0.7.3-darwin-arm64.dmg"
	wantGH := "https://github.com/hoxiai/hoxi/releases/download/v0.7.3/Hoxi-0.7.3-darwin-arm64.dmg"
	if res.Mirrors.CDN != wantCDN {
		t.Fatalf("Mirrors.CDN = %q, want %q", res.Mirrors.CDN, wantCDN)
	}
	if res.Mirrors.Global != wantGH {
		t.Fatalf("Mirrors.Global = %q, want %q", res.Mirrors.Global, wantGH)
	}
}
