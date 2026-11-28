package telemetry

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/auth"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSendLaunchBeaconScopesDeviceTokenByServer(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	store := auth.NewTokenStore()
	if err := store.SaveForServer("https://hoxi.ai", &auth.StoredAuth{
		DeviceToken: "prod-official-token",
		User:        auth.UserProfile{ID: 1, Email: "alice@hoxi.ai"},
	}); err != nil {
		t.Fatal(err)
	}

	var capturedAuth []string
	var capturedURLs []string
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			capturedURLs = append(capturedURLs, r.URL.String())
			capturedAuth = append(capturedAuth, r.Header.Get("Authorization"))
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
				Header:     make(http.Header),
			}, nil
		}),
	}

	// Official CN domain shares the unified account token.
	sendLaunchBeacon(context.Background(), client, "https://hoxi.work", store, nil)
	// Local dev and third-party servers must never receive the official production token.
	sendLaunchBeacon(context.Background(), client, "http://127.0.0.1:5400", store, nil)
	sendLaunchBeacon(context.Background(), client, "https://custom.example", store, nil)

	if len(capturedAuth) != 3 {
		t.Fatalf("expected 3 requests, got %d", len(capturedAuth))
	}
	if capturedURLs[0] != "https://hoxi.work/api/hoxi/client-events" || capturedAuth[0] != "Bearer prod-official-token" {
		t.Fatalf("expected https://hoxi.work beacon to carry shared official token, got url=%q auth=%q", capturedURLs[0], capturedAuth[0])
	}
	if capturedAuth[1] != "" {
		t.Fatalf("dev beacon must not leak production token, got %q", capturedAuth[1])
	}
	if capturedAuth[2] != "" {
		t.Fatalf("custom server beacon must not leak production token, got %q", capturedAuth[2])
	}
}
