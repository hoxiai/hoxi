package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/hoxiai/hoxi/internal/provider"
)

func TestMediaRoutesRejectRemoteTunnelAndProtectedPaths(t *testing.T) {
	wsDir := t.TempDir()
	t.Setenv("HOME", wsDir)
	t.Setenv("HOXI_HOME", filepath.Join(wsDir, ".hoxi-home"))

	g := &Gateway{
		rootDir:   wsDir,
		mux:       http.NewServeMux(),
		providers: provider.NewService(0, "", wsDir, nil),
	}
	g.registerMediaRoutes()

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/hoxi/media/capabilities"},
		{http.MethodGet, "/api/hoxi/media/roles"},
		{http.MethodPut, "/api/hoxi/media/roles"},
		{http.MethodPost, "/api/hoxi/media/image"},
		{http.MethodPost, "/api/hoxi/media/video"},
		{http.MethodPost, "/api/hoxi/media/speech"},
		{http.MethodPost, "/api/hoxi/media/music"},
		{http.MethodPost, "/api/hoxi/media/sound"},
		{http.MethodPost, "/api/hoxi/media/transcribe"},
	} {
		// Blocked at tunnel allow-list layer
		recTunnel := httptest.NewRecorder()
		g.serveRemoteRequest(recTunnel, httptest.NewRequest(tc.method, tc.path, bytes.NewReader([]byte(`{}`))), remoteSourceRelay)
		if recTunnel.Code != http.StatusForbidden {
			t.Fatalf("expected tunnel allow-list HTTP 403 for %s, got %d", tc.path, recTunnel.Code)
		}

		// Defense-in-depth inside handler via isRemoteRequest(r)
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewReader([]byte(`{}`)))
		req = req.WithContext(context.WithValue(req.Context(), remoteSourceKey{}, remoteSourceRelay))
		recHandler := httptest.NewRecorder()
		g.mux.ServeHTTP(recHandler, req)
		if recHandler.Code != http.StatusForbidden {
			t.Fatalf("expected handler HTTP 403 for remote context on %s, got %d", tc.path, recHandler.Code)
		}
	}

	capRec := httptest.NewRecorder()
	g.mux.ServeHTTP(capRec, httptest.NewRequest(http.MethodGet, "/api/hoxi/media/capabilities", nil))
	if capRec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200 on local capabilities, got %d", capRec.Code)
	}
	var capBody map[string]any
	_ = json.Unmarshal(capRec.Body.Bytes(), &capBody)
	if capBody["ok"] != true {
		t.Fatalf("expected ok=true in capabilities response, got %+v", capBody)
	}

	for _, badOut := range []string{"../escape.png", ".env", ".git/hooks/pre-commit", ".opencode/plugin.js", ".hoxi/models.json"} {
		for _, ep := range []string{"/api/hoxi/media/image", "/api/hoxi/media/video", "/api/hoxi/media/speech"} {
			raw, _ := json.Marshal(map[string]any{
				"prompt":     "icon",
				"text":       "hello",
				"directory":  wsDir,
				"outputPath": badOut,
			})
			rec := httptest.NewRecorder()
			g.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, ep, bytes.NewReader(raw)))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("expected HTTP 403 on %s for unsafe outputPath %q, got %d (%s)", ep, badOut, rec.Code, rec.Body.String())
			}
			if ep != "/api/hoxi/media/speech" {
				inRaw, _ := json.Marshal(map[string]any{
					"prompt":     "animate",
					"directory":  wsDir,
					"inputPaths": []string{badOut},
				})
				inRec := httptest.NewRecorder()
				g.mux.ServeHTTP(inRec, httptest.NewRequest(http.MethodPost, ep, bytes.NewReader(inRaw)))
				if inRec.Code != http.StatusForbidden {
					t.Fatalf("expected HTTP 403 on %s for unsafe inputPaths %q, got %d (%s)", ep, badOut, inRec.Code, inRec.Body.String())
				}
			}
		}
	}

	// Symlink escape refusal: outside-workspace file, intra-workspace .env, directory symlink, and dangling symlink
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	_ = os.WriteFile(outsideFile, []byte("outside-secret"), 0o600)
	_ = os.WriteFile(filepath.Join(wsDir, ".env"), []byte("API_KEY=secret"), 0o600)

	_ = os.Symlink(outsideFile, filepath.Join(wsDir, "link_outside.png"))
	_ = os.Symlink(filepath.Join(wsDir, ".env"), filepath.Join(wsDir, "link_env.png"))
	_ = os.Symlink(outsideDir, filepath.Join(wsDir, "out_dir_link"))
	_ = os.Symlink(filepath.Join(outsideDir, "nonexistent.png"), filepath.Join(wsDir, "dangling.png"))

	for _, symPath := range []string{"link_outside.png", "link_env.png", "out_dir_link/nested/out.png", "dangling.png"} {
		for _, ep := range []string{"/api/hoxi/media/image", "/api/hoxi/media/video", "/api/hoxi/media/speech"} {
			rawOut, _ := json.Marshal(map[string]any{
				"prompt":     "icon",
				"text":       "hello",
				"directory":  wsDir,
				"outputPath": symPath,
			})
			outRec := httptest.NewRecorder()
			g.mux.ServeHTTP(outRec, httptest.NewRequest(http.MethodPost, ep, bytes.NewReader(rawOut)))
			if outRec.Code != http.StatusForbidden {
				t.Fatalf("expected HTTP 403 on %s for symlink outputPath %q, got %d (%s)", ep, symPath, outRec.Code, outRec.Body.String())
			}
		}
		for _, ep := range []string{"/api/hoxi/media/image", "/api/hoxi/media/video"} {
			rawIn, _ := json.Marshal(map[string]any{
				"prompt":     "animate",
				"directory":  wsDir,
				"inputPaths": []string{symPath},
			})
			inRec := httptest.NewRecorder()
			g.mux.ServeHTTP(inRec, httptest.NewRequest(http.MethodPost, ep, bytes.NewReader(rawIn)))
			if inRec.Code != http.StatusForbidden {
				t.Fatalf("expected HTTP 403 on %s for symlink inputPaths %q, got %d (%s)", ep, symPath, inRec.Code, inRec.Body.String())
			}
		}
	}

	// Output directory collision returns explicit error instead of silent success
	existingDirTarget := filepath.Join(wsDir, "existing_dir.mp3")
	_ = os.MkdirAll(existingDirTarget, 0o755)
	if _, dirWriteErr := writeMediaOutputFile(wsDir, existingDirTarget, []byte("audio")); dirWriteErr == nil {
		t.Fatalf("expected writeMediaOutputFile to fail when outputPath is an existing directory")
	}

	// Missing BYOK providers must not advertise an absent or offline extension.
	for _, tc := range []struct {
		ep   string
		want string
	}{
		{"/api/hoxi/media/image", "image"},
		{"/api/hoxi/media/video", "video"},
		{"/api/hoxi/media/speech", "speech"},
	} {
		raw, _ := json.Marshal(map[string]any{"prompt": "test", "text": "test", "directory": wsDir})
		for _, mode := range []string{"standalone", "extension", "offline"} {
			g.cloudTools = mode != "standalone"
			t.Setenv("HOXI_OFFLINE", "0")
			if mode == "offline" {
				t.Setenv("HOXI_OFFLINE", "1")
			}
			rec := httptest.NewRecorder()
			g.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, tc.ep, bytes.NewReader(raw)))
			var res map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &res)
			if res["ok"] != false || res["missingCapability"] != tc.want || (res["fallbackTool"] == "hoxi_tools") != (mode == "extension") ||
				(mode != "extension" && bytes.Contains(rec.Body.Bytes(), []byte("hoxi_tools"))) {
				t.Fatalf("unexpected media failure on %s in %s: %+v", tc.ep, mode, res)
			}
		}
	}
	g.cloudTools = false
	t.Setenv("HOXI_OFFLINE", "0")

	// Media role preferences round-trip via PUT / GET /api/hoxi/media/roles
	putRoleRec := httptest.NewRecorder()
	g.mux.ServeHTTP(putRoleRec, httptest.NewRequest(http.MethodPut, "/api/hoxi/media/roles", bytes.NewReader([]byte(`{"imageModel":"google/gemini-3-pro-image","videoModel":"google/veo-3.0-generate-001"}`))))
	if putRoleRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/hoxi/media/roles failed: %d %s", putRoleRec.Code, putRoleRec.Body.String())
	}
	getRoleRec := httptest.NewRecorder()
	g.mux.ServeHTTP(getRoleRec, httptest.NewRequest(http.MethodGet, "/api/hoxi/media/roles", nil))
	var roleBody struct {
		OK    bool              `json:"ok"`
		Roles map[string]string `json:"roles"`
	}
	_ = json.Unmarshal(getRoleRec.Body.Bytes(), &roleBody)
	if !roleBody.OK || roleBody.Roles["imageModel"] != "google/gemini-3-pro-image" || roleBody.Roles["videoModel"] != "google/veo-3.0-generate-001" {
		t.Fatalf("unexpected GET /api/hoxi/media/roles response: %+v", roleBody)
	}

	// Malformed specs, hoxi-auto, unknown fields, and non-string values return 400 without clobbering state
	for _, badPayload := range []string{
		`{"imageModel":"gpt-image-1"}`,
		`{"imageModel":"hoxi-auto/daily"}`,
		`{"unknownField":"openai/gpt-image-1"}`,
		`{"speechModel":123}`,
	} {
		badRec := httptest.NewRecorder()
		g.mux.ServeHTTP(badRec, httptest.NewRequest(http.MethodPut, "/api/hoxi/media/roles", bytes.NewReader([]byte(badPayload))))
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400 for malformed media role payload %s, got %d (%s)", badPayload, badRec.Code, badRec.Body.String())
		}
	}

	// Verify previously saved roles remained intact after rejected 400 payloads, and null clears a single field
	clearRec := httptest.NewRecorder()
	g.mux.ServeHTTP(clearRec, httptest.NewRequest(http.MethodPut, "/api/hoxi/media/roles", bytes.NewReader([]byte(`{"videoModel":null}`))))
	if clearRec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200 clearing videoModel, got %d", clearRec.Code)
	}
	afterRec := httptest.NewRecorder()
	g.mux.ServeHTTP(afterRec, httptest.NewRequest(http.MethodGet, "/api/hoxi/media/roles", nil))
	var afterBody struct {
		Roles map[string]string `json:"roles"`
	}
	_ = json.Unmarshal(afterRec.Body.Bytes(), &afterBody)
	if afterBody.Roles["imageModel"] != "google/gemini-3-pro-image" || afterBody.Roles["videoModel"] != "" {
		t.Fatalf("expected imageModel preserved and videoModel cleared, got %+v", afterBody.Roles)
	}
}

func TestMediaImageInputDataURLsValidation(t *testing.T) {
	wsDir := t.TempDir()
	t.Setenv("HOME", wsDir)
	t.Setenv("HOXI_HOME", filepath.Join(wsDir, ".hoxi-home"))

	g := &Gateway{
		rootDir:   wsDir,
		mux:       http.NewServeMux(),
		providers: provider.NewService(0, "", wsDir, nil),
	}
	g.registerMediaRoutes()

	for _, body := range []string{
		`{"prompt":"repaint","inputDataUrls":["data:text/plain;base64,aGVsbG8="]}`,
		`{"prompt":"repaint","inputDataUrls":["not-a-data-url"]}`,
		`{"prompt":"repaint","inputDataUrls":["data:image/png;base64,AA==","data:image/png;base64,AA==","data:image/png;base64,AA==","data:image/png;base64,AA==","data:image/png;base64,AA=="]}`,
		`{"prompt":"repaint","maskDataUrl":"data:text/plain;base64,aGVsbG8="}`,
		`{"prompt":"repaint","maskDataUrl":"not-a-mask"}`,
	} {
		rec := httptest.NewRecorder()
		g.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/hoxi/media/image", bytes.NewReader([]byte(body))))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid inline image payload %s, got %d (%s)", body, rec.Code, rec.Body.String())
		}
	}

	// Valid inline PNG + mask dataUrl proceeds past validation cleanly.
	tinyPNG := "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	validBody := `{"prompt":"repaint","aspectRatio":"1:1","returnDataUrl":true,"inputDataUrls":["` + tinyPNG + `"],"maskDataUrl":"` + tinyPNG + `"}`
	okRec := httptest.NewRecorder()
	g.mux.ServeHTTP(okRec, httptest.NewRequest(http.MethodPost, "/api/hoxi/media/image", bytes.NewReader([]byte(validBody))))
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200 structured response for valid inputDataUrls, got %d (%s)", okRec.Code, okRec.Body.String())
	}
}

func TestMediaImageAutoFallbackOnUnsupportedModelAndNoDropInputImages(t *testing.T) {
	wsDir := t.TempDir()
	hoxiHome := filepath.Join(wsDir, ".hoxi-home")
	t.Setenv("HOME", wsDir)
	t.Setenv("HOXI_HOME", hoxiHome)

	tinyPNGB64 := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	var seenCalls []string
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var model string
		if r.URL.Path == "/v1/images/edits" {
			_ = r.ParseMultipartForm(4 << 20)
			model = r.FormValue("model")
		} else {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			model, _ = body["model"].(string)
		}
		seenCalls = append(seenCalls, r.URL.Path+":"+model)
		if model == "gpt-image-1" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported model: gpt-image-1","type":"invalid_request_error","code":"unsupported_model"}}`))
			return
		}
		if model == "gpt-image-2.6" && r.URL.Path == "/v1/images/edits" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + tinyPNGB64 + `"}]}`))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"Unsupported model: ` + model + `"}}`))
	}))
	defer mockUpstream.Close()

	// Configure a stale model (gpt-image-1, higher alphabetical/order) alongside a working model (gpt-image-2.6).
	if err := os.MkdirAll(hoxiHome, 0o700); err != nil {
		t.Fatal(err)
	}
	modelsDoc := map[string]any{
		"provider": map[string]any{
			"mock-gw": map[string]any{
				"name": "Mock GW",
				"npm":  "@ai-sdk/openai-compatible",
				"options": map[string]any{
					"baseURL": mockUpstream.URL + "/v1",
					"apiKey":  "test-key",
				},
				"mediaModels": map[string]any{
					"gpt-image-1":   map[string]any{"name": "Stale GPT Image 1", "category": "image"},
					"gpt-image-2.6": map[string]any{"name": "Real GPT Image 2.6", "category": "image"},
				},
			},
		},
	}
	rawDoc, _ := json.Marshal(modelsDoc)
	if err := os.WriteFile(filepath.Join(hoxiHome, "models.json"), rawDoc, 0o600); err != nil {
		t.Fatal(err)
	}

	g := &Gateway{
		rootDir:   wsDir,
		mux:       http.NewServeMux(),
		providers: provider.NewService(0, "", wsDir, nil),
	}
	g.registerMediaRoutes()

	reqBody := `{"prompt":"pure white background","aspectRatio":"1:1","returnDataUrl":true,"inputDataUrls":["data:image/png;base64,` + tinyPNGB64 + `"]}`
	rec := httptest.NewRecorder()
	g.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/hoxi/media/image", bytes.NewReader([]byte(reqBody))))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var res struct {
		OK         bool   `json:"ok"`
		ModelID    string `json:"modelID"`
		Resolution string `json:"resolution"`
		Images     []struct {
			DataURL string `json:"dataUrl"`
		} `json:"images"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !res.OK || res.ModelID != "gpt-image-2.6" || len(res.Images) != 1 || res.Images[0].DataURL == "" {
		t.Fatalf("expected auto-fallback success on gpt-image-2.6, got %+v (calls=%v)", res, seenCalls)
	}
	for _, c := range seenCalls {
		if c == "/v1/images/generations:gpt-image-1" || c == "/v1/images/generations:gpt-image-2.6" {
			t.Fatalf("must NOT drop inputDataUrls into text-only /v1/images/generations, calls=%v", seenCalls)
		}
	}

	// If all configured models are rejected as unsupported, report missingCapability="image_edit" cleanly for image-to-image requests.
	staleOnlyDoc := map[string]any{
		"provider": map[string]any{
			"mock-gw": map[string]any{
				"name": "Mock GW",
				"npm":  "@ai-sdk/openai-compatible",
				"options": map[string]any{
					"baseURL": mockUpstream.URL + "/v1",
					"apiKey":  "test-key",
				},
				"mediaModels": map[string]any{
					"gpt-image-1": map[string]any{"name": "Stale GPT Image 1", "category": "image"},
				},
			},
		},
	}
	rawStale, _ := json.Marshal(staleOnlyDoc)
	if err := os.WriteFile(filepath.Join(hoxiHome, "models.json"), rawStale, 0o600); err != nil {
		t.Fatal(err)
	}
	rec2 := httptest.NewRecorder()
	g.mux.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/hoxi/media/image", bytes.NewReader([]byte(reqBody))))
	var res2 map[string]any
	_ = json.Unmarshal(rec2.Body.Bytes(), &res2)
	if res2["ok"] != false || res2["missingCapability"] != "image_edit" {
		t.Fatalf("expected missingCapability=image_edit when all auto candidates are unsupported, got %+v", res2)
	}
}

func TestMediaImageInputPathsRoutesThroughImageEditSlot(t *testing.T) {
	wsDir := t.TempDir()
	hoxiHome := filepath.Join(wsDir, ".hoxi-home")
	t.Setenv("HOME", wsDir)
	t.Setenv("HOXI_HOME", hoxiHome)

	tinyPNGB64 := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	tinyPNGBytes, err := base64.StdEncoding.DecodeString(tinyPNGB64)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "source.png"), tinyPNGBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	var seenCalls []string
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var model string
		if r.URL.Path == "/v1/images/edits" {
			_ = r.ParseMultipartForm(4 << 20)
			model = r.FormValue("model")
		} else {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			model, _ = body["model"].(string)
		}
		seenCalls = append(seenCalls, r.URL.Path+":"+model)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + tinyPNGB64 + `"}]}`))
	}))
	defer mockUpstream.Close()

	if err := os.MkdirAll(hoxiHome, 0o700); err != nil {
		t.Fatal(err)
	}
	writeModels := func(mediaModels map[string]any) {
		doc := map[string]any{
			"provider": map[string]any{
				"mock-gw": map[string]any{
					"name": "Mock GW",
					"npm":  "@ai-sdk/openai-compatible",
					"options": map[string]any{
						"baseURL": mockUpstream.URL + "/v1",
						"apiKey":  "test-key",
					},
					"mediaModels": mediaModels,
				},
			},
		}
		raw, _ := json.Marshal(doc)
		if err := os.WriteFile(filepath.Join(hoxiHome, "models.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeModels(map[string]any{
		"flux-schnell":    map[string]any{"name": "Flux Schnell", "category": "image", "capabilityTags": []string{"image_generate"}},
		"qwen-image-edit": map[string]any{"name": "Qwen Image Edit", "category": "image", "capabilityTags": []string{"image_edit"}},
	})

	g := &Gateway{
		rootDir:   wsDir,
		mux:       http.NewServeMux(),
		providers: provider.NewService(0, "", wsDir, nil),
	}
	g.registerMediaRoutes()

	// Pin generate-only flux-schnell as imageModel and qwen-image-edit as imageEditModel.
	roleRec := httptest.NewRecorder()
	g.mux.ServeHTTP(roleRec, httptest.NewRequest(http.MethodPut, "/api/hoxi/media/roles",
		bytes.NewReader([]byte(`{"imageModel":"mock-gw/flux-schnell","imageEditModel":"mock-gw/qwen-image-edit"}`))))
	if roleRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/hoxi/media/roles failed: %d %s", roleRec.Code, roleRec.Body.String())
	}

	// 1. Request with inputPaths (without explicit slot or mask) must resolve through ResolveImageEditModelForSession.
	editReq, _ := json.Marshal(map[string]any{
		"prompt":        "change background to studio white",
		"directory":     wsDir,
		"inputPaths":    []string{"source.png"},
		"returnDataUrl": true,
	})
	editRec := httptest.NewRecorder()
	g.mux.ServeHTTP(editRec, httptest.NewRequest(http.MethodPost, "/api/hoxi/media/image", bytes.NewReader(editReq)))
	if editRec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200 for image edit, got %d (%s)", editRec.Code, editRec.Body.String())
	}
	var editRes struct {
		OK         bool   `json:"ok"`
		ModelID    string `json:"modelID"`
		Resolution string `json:"resolution"`
	}
	if err := json.Unmarshal(editRec.Body.Bytes(), &editRes); err != nil {
		t.Fatalf("decode edit response: %v", err)
	}
	if !editRes.OK || editRes.ModelID != "qwen-image-edit" {
		t.Fatalf("expected inputPaths request to route to qwen-image-edit via image_edit slot, got %+v (calls=%v)", editRes, seenCalls)
	}

	// 2. Pure text-to-image request without inputPaths/mask still routes through image_generate (flux-schnell).
	genReq, _ := json.Marshal(map[string]any{
		"prompt":        "a red ceramic mug",
		"directory":     wsDir,
		"returnDataUrl": true,
	})
	genRec := httptest.NewRecorder()
	g.mux.ServeHTTP(genRec, httptest.NewRequest(http.MethodPost, "/api/hoxi/media/image", bytes.NewReader(genReq)))
	var genRes struct {
		OK      bool   `json:"ok"`
		ModelID string `json:"modelID"`
	}
	_ = json.Unmarshal(genRec.Body.Bytes(), &genRes)
	if !genRes.OK || genRes.ModelID != "flux-schnell" {
		t.Fatalf("expected text-to-image request to route to flux-schnell, got %+v (calls=%v)", genRes, seenCalls)
	}

	// 3. When only a generate-only model is configured (even if pinned as imageModel), inputPaths reports missingCapability="image_edit".
	clearRoleRec := httptest.NewRecorder()
	g.mux.ServeHTTP(clearRoleRec, httptest.NewRequest(http.MethodPut, "/api/hoxi/media/roles",
		bytes.NewReader([]byte(`{"imageModel":"mock-gw/flux-schnell","imageEditModel":null}`))))
	if clearRoleRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/hoxi/media/roles clear imageEditModel failed: %d %s", clearRoleRec.Code, clearRoleRec.Body.String())
	}
	writeModels(map[string]any{
		"flux-schnell": map[string]any{"name": "Flux Schnell", "category": "image", "capabilityTags": []string{"image_generate"}},
	})
	noEditRec := httptest.NewRecorder()
	g.mux.ServeHTTP(noEditRec, httptest.NewRequest(http.MethodPost, "/api/hoxi/media/image", bytes.NewReader(editReq)))
	var noEditRes map[string]any
	_ = json.Unmarshal(noEditRec.Body.Bytes(), &noEditRes)
	if noEditRes["ok"] != false || noEditRes["missingCapability"] != "image_edit" {
		t.Fatalf("expected missingCapability=image_edit when only generate-only model exists, got %+v", noEditRes)
	}
}

func TestMediaVideoInlineInputDataURLsAndValidation(t *testing.T) {
	wsDir := t.TempDir()
	t.Setenv("HOME", wsDir)
	t.Setenv("HOXI_HOME", filepath.Join(wsDir, ".hoxi-home"))

	g := &Gateway{
		rootDir:   wsDir,
		mux:       http.NewServeMux(),
		providers: provider.NewService(0, "", wsDir, nil),
	}
	g.registerMediaRoutes()

	tinyPNGB64 := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	validDataURL := "data:image/png;base64," + tinyPNGB64

	// Reject > 2 inline reference images
	tooMany, _ := json.Marshal(map[string]any{
		"prompt":        "animate product",
		"inputDataUrls": []string{validDataURL, validDataURL, validDataURL},
	})
	recMany := httptest.NewRecorder()
	g.mux.ServeHTTP(recMany, httptest.NewRequest(http.MethodPost, "/api/hoxi/media/video", bytes.NewReader(tooMany)))
	if recMany.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 for >2 video inputDataUrls, got %d (%s)", recMany.Code, recMany.Body.String())
	}

	// Reject non-image data URL
	nonImg, _ := json.Marshal(map[string]any{
		"prompt":        "animate product",
		"inputDataUrls": []string{"data:text/plain;base64,SGVsbG8="},
	})
	recNonImg := httptest.NewRecorder()
	g.mux.ServeHTTP(recNonImg, httptest.NewRequest(http.MethodPost, "/api/hoxi/media/video", bytes.NewReader(nonImg)))
	if recNonImg.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 for non-image video inputDataUrls, got %d (%s)", recNonImg.Code, recNonImg.Body.String())
	}

	// Valid inline image + returnDataUrl passes decoding and reports missingCapability="video" when unconfigured
	validBody, _ := json.Marshal(map[string]any{
		"prompt":          "slow studio turntable pan",
		"aspectRatio":     "16:9",
		"durationSeconds": 5,
		"inputDataUrls":   []string{validDataURL},
		"returnDataUrl":   true,
	})
	recOk := httptest.NewRecorder()
	g.mux.ServeHTTP(recOk, httptest.NewRequest(http.MethodPost, "/api/hoxi/media/video", bytes.NewReader(validBody)))
	if recOk.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200 structured response for valid video request, got %d (%s)", recOk.Code, recOk.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(recOk.Body.Bytes(), &out)
	if out["ok"] != false || out["missingCapability"] != "video" {
		t.Fatalf("expected missingCapability=video when unconfigured, got %+v", out)
	}
}

func TestResolveSafeWorkspaceMediaPathInDefaultWorkStoreWorkspace(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", "")

	storeWS := filepath.Join(home, ".hoxi", "workspaces", "default", "storeapp", "10")
	if err := os.MkdirAll(filepath.Join(storeWS, "images"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := resolveSafeWorkspaceMediaPath(storeWS, "images/hero.png", true)
	if err != nil {
		t.Fatalf("expected media path inside default Work store workspace to succeed, got err=%v", err)
	}
	if filepath.Base(got) != "hero.png" {
		t.Fatalf("unexpected resolved path %q", got)
	}
	if _, err := resolveSafeWorkspaceMediaPath(storeWS, ".hoxi/attachments/out.png", true); err != nil {
		t.Fatalf("expected attachment subdir inside store workspace to succeed, got err=%v", err)
	}

	for _, bad := range []string{
		".hoxi/secret.json",
		".git/config",
		".env",
		".env.local",
		"certs/site.key",
		"certs/site.pem",
		"../11/other.png",
		"../../../../auth.json",
	} {
		if _, err := resolveSafeWorkspaceMediaPath(storeWS, bad, true); err == nil {
			t.Fatalf("expected sensitive path %q inside store workspace to be blocked", bad)
		}
	}

	// Host work/stores directory must remain refused even if somehow supplied as workspace root.
	storesDir := filepath.Join(home, ".hoxi", "work", "stores")
	if err := os.MkdirAll(storesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveSafeWorkspaceMediaPath(storesDir, "token.png", false); err == nil {
		t.Fatal("expected ~/.hoxi/work/stores path to be blocked")
	}
}
