package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoxiai/hoxi-agent/agent"
	"github.com/hoxiai/hoxi/internal/attachment"
	"github.com/hoxiai/hoxi/internal/llm"
	"github.com/hoxiai/hoxi/internal/provider"
	"github.com/hoxiai/hoxi/internal/runner"
)

type audioFixture struct{ quotes, runs atomic.Int32 }

func audioFrame() []byte { return append([]byte{0xff, 0xfb, 0x90, 0x64}, make([]byte, 413)...) }
func (*audioFixture) Supports(k llm.ModelSlot, id string) bool {
	return k == llm.ModelSlotMusic && id == "music_v1" || k == llm.ModelSlotSound && id == "eleven_text_to_sound_v2"
}
func (*audioFixture) CloudModels(k llm.ModelSlot) []llm.SlotModelOption {
	if k == llm.ModelSlotMusic {
		return []llm.SlotModelOption{{ProviderID: "cloud", ModelID: "music_v1"}}
	}
	return nil
}
func (*audioFixture) Build(k llm.ModelSlot, mid string, p llm.AudioPrompt) (llm.AudioOperation, error) {
	body, _ := json.Marshal(p)
	return llm.AudioOperation{Endpoint: "/v1/music", Body: body}, nil
}
func (a *audioFixture) Quote(context.Context, llm.AudioOperation) (llm.AudioQuote, error) {
	a.quotes.Add(1)
	return llm.AudioQuote{EstimatedPoints: 1500, Run: func(ctx context.Context) (llm.AudioOutput, error) {
		a.runs.Add(1)
		return llm.AudioOutput{Data: audioFrame(), Points: 1600}, ctx.Err()
	}}, nil
}
func (*audioFixture) Decode(data []byte) (llm.AudioOutput, error) {
	return llm.AudioOutput{Data: data}, nil
}

func TestGeneratedAudioBYOK(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	t.Setenv("HOXI_HOME", home)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var body map[string]any
		if r.URL.Path != "/v1/music" || r.Header.Get("xi-api-key") != "test" || r.Header.Get("Authorization") != "" || json.NewDecoder(r.Body).Decode(&body) != nil || body["prompt"] != "original" || len(body) != 1 {
			t.Errorf("unexpected request %s: %v", r.URL, body)
		}
		_, _ = w.Write(audioFrame())
	}))
	defer server.Close()
	cfg := fmt.Sprintf(`{"provider":{"test":{"options":{"baseURL":"%s/v1","apiKey":"test"},"mediaModels":{"music_v1":{"modalities":{"output":["audio"]}},"eleven_text_to_sound_v2":{},"udio":{}}}}}`, server.URL)
	if err := os.WriteFile(filepath.Join(home, "models.json"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	g := &Gateway{mux: http.NewServeMux(), providers: provider.NewService(0, "", dir, nil)}
	g.registerMediaRoutes()
	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		g.mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/hoxi/media/music?directory="+url.QueryEscape(dir), strings.NewReader(body)))
		return w
	}
	if post(`{}`).Code != 404 {
		t.Fatal("missing adapter must reserve route")
	}
	g.BindAudioGenerator(&audioFixture{})
	if g.providers.CanModelSynthesizeSpeech("test", "music_v1") || len(g.providers.ListSpeechModels()) != 0 {
		t.Fatal("misrouted to TTS")
	}
	capRes := httptest.NewRecorder()
	g.handleMediaCapabilities(capRes, httptest.NewRequest("GET", "/", nil))
	var caps struct{ MusicModels, SoundModels []llm.SlotModelOption }
	if json.Unmarshal(capRes.Body.Bytes(), &caps) != nil || len(caps.MusicModels) != 1 || len(caps.SoundModels) != 1 {
		t.Fatal(capRes.Body.String())
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "escape")); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"prompt":"x","directory":"/"}`, `{"prompt":"x","cloud":true}`, `{"prompt":"x","providerID":"other"}`, `{"prompt":"x","modelID":"udio"}`, `{"prompt":"x","modelID":"eleven_text_to_sound_v2"}`, `{"prompt":"x","outputPath":".git/hook.mp3"}`, `{"prompt":"x","outputPath":"escape/test.mp3"}`, `{"prompt":"x","outputPath":"../etc.mp3"}`, `{"prompt":"x","outputPath":"test.js"}`} {
		if w := post(body); strings.Contains(w.Body.String(), `"ok":true`) || hits.Load() != 0 {
			t.Fatalf("accepted %s: %s", body, w.Body.String())
		}
	}
	key := "test/music_v1"
	if _, err := g.providers.UpdateMediaRolePrefs(map[string]*string{"musicModel": &key}); err != nil {
		t.Fatal(err)
	}
	const generate = `{"prompt":"original","outputPath":"out/intro.mp3"}`
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	reservation := strings.ToLower(filepath.Join(real, "out", "intro.mp3"))
	g.audioWrites.Store(reservation, struct{}{})
	if post(generate).Code == 200 || hits.Load() != 0 {
		t.Fatal("duplicate request submitted")
	}
	g.audioWrites.Delete(reservation)
	w := post(generate)
	data, err := os.ReadFile(filepath.Join(dir, "out", "intro.mp3"))
	if err != nil || !bytes.Equal(data, audioFrame()) || !strings.Contains(w.Body.String(), `"resolution":"role_default"`) {
		t.Fatalf("%s: %v", w.Body.String(), err)
	}
	if post(generate).Code == 200 || hits.Load() != 1 {
		t.Fatal("existing file caused another paid request")
	}
	for _, data := range [][]byte{nil, []byte("ID3invalid"), []byte(`{"error":"not audio"}`), audioFrame()[:416]} {
		if validGeneratedMP3(data) {
			t.Fatal("invalid audio accepted")
		}
	}
}

func TestGeneratedAudioDestinationSwap(t *testing.T) {
	dir := t.TempDir()
	for _, part := range []string{"locked", "out"} {
		if err := os.Mkdir(filepath.Join(dir, part), 0700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := checkAudioDestination(root, dir, "out/intro.mp3"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "out"), filepath.Join(dir, "previous")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("locked", filepath.Join(dir, "out")); err != nil {
		t.Skip(err)
	}
	if err := publishAudio(root, "out/intro.mp3", audioFrame(), func() error { return nil }); err == nil {
		t.Fatal("followed substituted directory")
	}
	if files, err := os.ReadDir(filepath.Join(dir, "locked")); err != nil || len(files) != 0 {
		t.Fatal("wrote through a symlink")
	}
}

func TestGeneratedAudioDesktopApproval(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOXI_OFFLINE", "0")
	dir := t.TempDir()
	s := runner.NewService(dir, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(s.CloseAll)
	info, _, err := s.CreateSession(runner.CreateSessionRequest{Runtime: "native", ModelID: "test", SandboxMode: "local", ReadOnlyPaths: []string{"locked"}}, dir)
	if err != nil {
		t.Fatal(err)
	}
	g := &Gateway{runner: s, cloudTools: true, mux: http.NewServeMux()}
	s.RegisterRoutes(g.mux)
	adapter := &audioFixture{}
	g.BindAudioGenerator(adapter)
	tc := agent.ToolContext{SessionID: info.ID, WorktreeDir: dir, Mode: "build"}
	const raw = `{"cloud":true,"prompt":"original"}`
	if _, err := g.invokeNativeHostTool(t.Context(), tc, "hoxi_music", json.RawMessage(raw)); err == nil {
		t.Fatal("unvetted request")
	}
	tc.PermissionVetted = true
	if _, err := g.invokeNativeHostTool(t.Context(), tc, "hoxi_music", json.RawMessage(`{"cloud":true,"prompt":"x","outputPath":"locked/f.mp3"}`)); err == nil || adapter.quotes.Load() != 0 {
		t.Fatalf("scope: %v", err)
	}
	events, stop := s.Subscribe(info.ID)
	defer stop()
	for _, decision := range []string{"reject", "offline", "cancel", "once"} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var res agent.HostToolResult
		done := make(chan error, 1)
		go func() {
			var runErr error
			res, runErr = g.invokeNativeHostTool(ctx, tc, "hoxi_music", json.RawMessage(raw))
			done <- runErr
		}()
		var id string
		for id == "" {
			select {
			case err := <-done:
				t.Fatalf("exit before approval: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case ev := <-events:
				if ev.Type != "permission.asked" {
					continue
				}
				id, _ = ev.Properties["id"].(string)
				b, _ := json.Marshal(ev.Properties)
				if !bytes.Contains(b, []byte("1500")) || !bytes.Contains(b, []byte(`"desktopOnly":true`)) || adapter.runs.Load() != 0 {
					t.Fatalf("bad quote %s", b)
				}
			}
		}
		if decision == "cancel" {
			cancel()
		} else {
			reply := decision
			if decision == "offline" {
				t.Setenv("HOXI_OFFLINE", "1")
				reply = "once"
			}
			r := httptest.NewRequest("POST", "/api/hoxi/permission/"+id+"/reply?directory="+url.QueryEscape(dir), strings.NewReader(`{"reply":"`+reply+`"}`))
			r.Header.Set(runner.ApprovalSourceHeader, "desktop")
			w := httptest.NewRecorder()
			g.mux.ServeHTTP(w, r)
			if w.Code >= 400 {
				t.Fatalf("approval: %d %s", w.Code, w.Body.String())
			}
		}
		err := <-done
		t.Setenv("HOXI_OFFLINE", "0")
		if decision != "once" {
			if err == nil || adapter.runs.Load() != 0 {
				t.Fatalf("%s did not block", decision)
			}
			continue
		}
		if err != nil || adapter.runs.Load() != 1 || res.Metadata["points"] != float64(1600) {
			t.Fatalf("result %v %v", res, err)
		}
		att := res.Metadata["mediaAttachments"].([]map[string]any)[0]
		meta, data, err := s.Attachments().ReadBytes(attachment.ResolveRefID(att["url"].(string)))
		if err != nil || meta.SessionID != info.ID || !bytes.Equal(data, audioFrame()) || att["previewOnly"] != true {
			t.Fatal("missing scoped preview", err)
		}
	}
}
