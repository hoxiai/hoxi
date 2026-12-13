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

func TestSendLaunchBeaconNeverUsesStoredAccount(t *testing.T) {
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

	for i, site := range []string{"https://hoxi.ai", "https://hoxi.work", "http://127.0.0.1:5400", "https://custom.example"} {
		sendLaunchBeacon(context.Background(), client, site, nil)
		if len(capturedAuth) != i+1 || capturedURLs[i] != site+"/api/hoxi/client-events" || capturedAuth[i] != "" {
			t.Fatalf("expected one anonymous launch event to %s", site)
		}
	}
}
