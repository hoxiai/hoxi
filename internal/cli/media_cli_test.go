package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCLIHelpListsVideoAndSpeechCommands(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := Run(context.Background(), []string{"hoxi", "--help"}, strings.NewReader(""), &out, &errBuf, "", nil)
	if code != 0 {
		t.Fatalf("hoxi --help exited %d: %s", code, errBuf.String())
	}
	helpText := out.String()
	for _, want := range []string{"hoxi image", "hoxi video", "hoxi speech", "hoxi schedule"} {
		if !strings.Contains(helpText, want) {
			t.Fatalf("expected %q in hoxi --help output, got:\n%s", want, helpText)
		}
	}
}

func TestCLIVideoAndSpeechStructuredUnconfiguredAndFastImageModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/healthz":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/api/hoxi/media/capabilities":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"cached": true,
				"imageModels": []map[string]any{
					{"providerID": "demo", "modelID": "gpt-image-1", "name": "GPT Image 1"},
				},
				"videoModels":  []any{},
				"speechModels": []any{},
			})
		case "/api/hoxi/media/video":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":                false,
				"missingCapability": "video",
				"error":             "No video generation model is available.",
			})
		case "/api/hoxi/media/speech":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":                false,
				"missingCapability": "speech",
				"error":             "No speech synthesis model is available.",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")
	ws := t.TempDir()

	// 1. hoxi image models responds fast (<500ms).
	var out, errBuf bytes.Buffer
	start := time.Now()
	code := Run(context.Background(), []string{"hoxi", "image", "models", "--dir", ws, "--address", addr}, strings.NewReader(""), &out, &errBuf, "", nil)
	dur := time.Since(start)
	if code != 0 {
		t.Fatalf("hoxi image models failed (%d): %s", code, errBuf.String())
	}
	if dur >= 500*time.Millisecond {
		t.Fatalf("hoxi image models exceeded 500ms budget: %v", dur)
	}
	if !strings.Contains(out.String(), "demo/gpt-image-1") {
		t.Fatalf("unexpected image models output: %s", out.String())
	}

	// 2. hoxi video generate emits structured missingCapability when unconfigured.
	out.Reset()
	errBuf.Reset()
	code = Run(context.Background(), []string{"hoxi", "video", "generate", "product showcase", "--dir", ws, "--address", addr}, strings.NewReader(""), &out, &errBuf, "", nil)
	if code == 0 {
		t.Fatal("expected non-zero exit when video model unconfigured")
	}
	if !strings.Contains(errBuf.String(), `"missingCapability":"video"`) || !strings.Contains(errBuf.String(), `"configured":false`) {
		t.Fatalf("expected structured video unconfigured hint, got: %s", errBuf.String())
	}

	// 3. hoxi speech generate emits structured missingCapability when unconfigured.
	out.Reset()
	errBuf.Reset()
	code = Run(context.Background(), []string{"hoxi", "speech", "generate", "welcome", "--dir", ws, "--address", addr}, strings.NewReader(""), &out, &errBuf, "", nil)
	if code == 0 {
		t.Fatal("expected non-zero exit when speech model unconfigured")
	}
	if !strings.Contains(errBuf.String(), `"missingCapability":"speech"`) || !strings.Contains(errBuf.String(), `"configured":false`) {
		t.Fatalf("expected structured speech unconfigured hint, got: %s", errBuf.String())
	}
}
