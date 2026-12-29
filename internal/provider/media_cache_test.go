package provider

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

func TestMediaCapabilitiesSnapshotFastCacheAndInvalidation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)
	ws := t.TempDir()

	// Simulate a slow OpenCode server (3s stall) to verify single-pass fast timeout
	// + cached <500ms behavior instead of N*3s (~18s) blocking!
	slowOpenCode := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		w.WriteHeader(http.StatusGatewayTimeout)
	}))
	defer slowOpenCode.Close()
	u, _ := url.Parse(slowOpenCode.URL)
	port, _ := strconv.Atoi(u.Port())

	modelsJSON := `{
  "provider": {
    "demo-media": {
      "options": {
        "baseURL": "https://api.example.com/v1",
        "apiKey": "sk-demo-123"
      },
      "models": {
        "gpt-image-1": {"name": "GPT Image 1", "modality": "image"},
        "veo-3": {"name": "Veo 3", "modality": "video"},
        "gpt-4o-mini-tts": {"name": "Mini TTS", "modality": "tts"},
        "whisper-large-v3": {"name": "Whisper v3", "modality": "asr"},
        "text-embedding-3-large": {"name": "Embedding Large", "modality": "embedding"}
      }
    },
    "no-key-provider": {
      "options": {
        "baseURL": "https://unused.example.com/v1"
      },
      "models": {
        "flux-pro": {"name": "Flux Pro", "modality": "image"}
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(home, "models.json"), []byte(modelsJSON), 0o600); err != nil {
		t.Fatalf("write models.json: %v", err)
	}

	svc := NewService(port, "", ws, nil)

	// Cold call must still complete well under 1s (bounded by single 300ms OpenCode probe, never 18s!).
	coldStart := time.Now()
	cold := svc.GetMediaCapabilitiesSnapshot(false)
	coldDur := time.Since(coldStart)
	if cold.Cached {
		t.Fatal("expected first snapshot to be uncached")
	}
	if coldDur > 900*time.Millisecond {
		t.Fatalf("cold media capabilities took too long: %v", coldDur)
	}
	if len(cold.ImageModels) != 1 || cold.ImageModels[0].ModelID != "gpt-image-1" {
		t.Fatalf("unexpected image models: %+v", cold.ImageModels)
	}
	if len(cold.VideoModels) != 1 || cold.VideoModels[0].ModelID != "veo-3" {
		t.Fatalf("unexpected video models: %+v", cold.VideoModels)
	}
	if len(cold.SpeechModels) != 1 || cold.SpeechModels[0].ModelID != "gpt-4o-mini-tts" {
		t.Fatalf("unexpected speech models: %+v", cold.SpeechModels)
	}
	if !cold.HasASR || !cold.HasEmbedding {
		t.Fatalf("expected HasASR=true and HasEmbedding=true, got asr=%v emb=%v", cold.HasASR, cold.HasEmbedding)
	}

	// Cached call MUST be strictly <500ms (in practice <1ms).
	hitStart := time.Now()
	hit := svc.GetMediaCapabilitiesSnapshot(false)
	hitDur := time.Since(hitStart)
	if !hit.Cached {
		t.Fatal("expected second snapshot to hit cache")
	}
	if hitDur >= 500*time.Millisecond {
		t.Fatalf("cached media capabilities exceeded 500ms budget: %v", hitDur)
	}

	// Mutating media roles MUST invalidate the cache immediately!
	imgRole := "demo-media/gpt-image-1"
	if _, err := svc.UpdateMediaRolePrefs(map[string]*string{"imageModel": &imgRole}); err != nil {
		t.Fatalf("UpdateMediaRolePrefs: %v", err)
	}
	afterRole := svc.GetMediaCapabilitiesSnapshot(false)
	if afterRole.Cached {
		t.Fatal("expected cache invalidated after UpdateMediaRolePrefs")
	}
	if afterRole.Roles.ImageModel != "demo-media/gpt-image-1" {
		t.Fatalf("expected updated imageModel role, got %+v", afterRole.Roles)
	}

	// Ensure mutating caller's returned snapshot does not corrupt the cache.
	afterRole.Slots[llm.ModelSlotImageGenerate] = nil
	again := svc.GetMediaCapabilitiesSnapshot(false)
	if !again.Cached || len(again.Slots[llm.ModelSlotImageGenerate]) != 1 {
		t.Fatalf("expected cached cloned snapshot to protect cached slot slice, got cached=%v slots=%+v", again.Cached, again.Slots[llm.ModelSlotImageGenerate])
	}

	// Concurrent cold calls after invalidation must coalesce and mark waiters Cached=true.
	svc.InvalidateMediaCapabilitiesCache()
	doneCh := make(chan MediaCapabilitiesSnapshot, 4)
	for range 4 {
		go func() {
			doneCh <- svc.GetMediaCapabilitiesSnapshot(false)
		}()
	}
	cachedHits := 0
	for range 4 {
		if snap := <-doneCh; snap.Cached {
			cachedHits++
		}
	}
	if cachedHits == 0 {
		t.Fatal("expected concurrent cold callers to coalesce onto in-flight snapshot with Cached=true")
	}

	// External disk modification to models.json must bust fingerprint cache automatically.
	updatedJSON := strings.Replace(modelsJSON, "gpt-image-1", "gpt-image-2", 1)
	time.Sleep(15 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(home, "models.json"), []byte(updatedJSON), 0o600); err != nil {
		t.Fatalf("rewrite models.json: %v", err)
	}
	reloaded := svc.GetMediaCapabilitiesSnapshot(false)
	if reloaded.Cached || len(reloaded.ImageModels) != 1 || reloaded.ImageModels[0].ModelID != "gpt-image-2" {
		t.Fatalf("expected disk edit to refresh cache, got cached=%v models=%+v", reloaded.Cached, reloaded.ImageModels)
	}
	hitAfterReload := svc.GetMediaCapabilitiesSnapshot(false)
	if !hitAfterReload.Cached {
		t.Fatal("expected subsequent call after reload to hit cache with Cached=true")
	}
}
