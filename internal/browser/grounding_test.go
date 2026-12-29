package browser

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hoxiai/hoxi/internal/llm"
)

type stubBrowserLLM struct {
	readyTarget llm.Target
	completeFn  func(ctx context.Context, target llm.Target, req llm.Request) (string, error)
}

func (s *stubBrowserLLM) Resolve(providerID, modelID, baseURL, npm string) llm.Target {
	if s.readyTarget.ProviderID == providerID && s.readyTarget.ModelID == modelID {
		return s.readyTarget
	}
	return llm.Target{}
}

func (s *stubBrowserLLM) Complete(ctx context.Context, target llm.Target, req llm.Request) (string, error) {
	if s.completeFn != nil {
		return s.completeFn(ctx, target, req)
	}
	return `{"found":false}`, nil
}

func makeSolidJPEG(w, h int, c color.RGBA) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95})
	return buf.Bytes()
}

func TestGroundingValidationMaskingCroppingAndParsing(t *testing.T) {
	// 1. Validation rules for locate, target, refine, region, includeSnapshot, includeBody.
	refineTrue := true
	for _, valid := range []Action{
		{Action: "locate", Target: "blue upload icon", Refine: &refineTrue},
		{Action: "click", Target: "gear icon", IncludeSnapshot: true},
		{Action: "hover", Target: "profile menu"},
		{Action: "type", Target: "search box", Text: "hello", Clear: true},
		{Action: "screenshot", Region: &ScreenshotRegion{X: 10, Y: 20, Width: 200, Height: 120}},
		{Action: "network", URL: "/api/", Text: "POST", IncludeBody: true},
		{Action: "downloads", Text: ".csv", TimeoutMs: 5000, IncludeBody: true},
		{Action: "click", Selector: "@e1", IncludeSnapshot: true},
	} {
		if err := validateAction(valid, true); err != nil {
			t.Errorf("rejected valid action %+v: %v", valid, err)
		}
	}
	for _, invalid := range []Action{
		{Action: "locate"},
		{Action: "locate", Target: "icon"}, // checked below with agent=false
		{Action: "click", Selector: "#a", Target: "icon"},
		{Action: "scroll", Target: "panel"},
		{Action: "click", Selector: "#a", Refine: &refineTrue},
		{Action: "screenshot", Annotate: true, Region: &ScreenshotRegion{X: 0, Y: 0, Width: 100, Height: 100}},
		{Action: "screenshot", Region: &ScreenshotRegion{X: 0, Y: 0, Width: 8, Height: 100}},
		{Action: "click", Selector: "#a", Region: &ScreenshotRegion{X: 0, Y: 0, Width: 100, Height: 100}},
		{Action: "snapshot", IncludeSnapshot: true},
		{Action: "click", Selector: "#a", IncludeBody: true},
		{Action: "network", TimeoutMs: 1000},
	} {
		agent := invalid.Action != "locate" || invalid.Target == ""
		if validateAction(invalid, agent) == nil {
			t.Errorf("accepted invalid action %+v (agent=%v)", invalid, agent)
		}
	}

	// 2. Response parser supports JSON, <point>, [box], (x, y), normalized 0..1, and not-found.
	cases := []struct {
		raw   string
		found bool
		x, y  float64
	}{
		{`{"found":true,"x":500,"y":250,"box":[450,200,550,300],"confidence":0.94}`, true, 500, 250},
		{"```json\n{\"found\":true,\"point\":[0.5,0.25]}\n```", true, 500, 250},
		{`<point>420, 610</point>`, true, 420, 610},
		{`[100, 200, 300, 400]`, true, 200, 300},
		{`(750, 120)`, true, 750, 120},
		{`{"found":false}`, false, 0, 0},
		{`Target is not visible in the screenshot.`, false, 0, 0},
	}
	for _, tc := range cases {
		got, ok := parseBrowserGroundResponse(tc.raw)
		if !ok || got.found != tc.found || (tc.found && (got.x != tc.x || got.y != tc.y)) {
			t.Fatalf("parseBrowserGroundResponse(%q) = (%+v, %v), want found=%v (%v,%v)", tc.raw, got, ok, tc.found, tc.x, tc.y)
		}
	}

	// 3. No silent fallback when grounding provider/model is unset or "auto".
	svc := New()
	defer svc.Close()
	svc.SetLLMClient(&stubBrowserLLM{readyTarget: llm.Target{ProviderID: "openai", ModelID: "gpt-4o", BaseURL: "https://api.example", HasEndpoint: true}})
	svc.SetGroundingConfigOverride(&GroundingConfig{Enabled: true, ProviderID: "auto", ModelID: "gpt-4o"})
	if _, _, _, err := svc.resolveBrowserGrounding(); err == nil {
		t.Fatal("expected auto grounding provider to be rejected")
	}
	svc.SetGroundingConfigOverride(&GroundingConfig{Enabled: true, ProviderID: "anthropic", ModelID: "claude-sonnet"})
	if _, _, _, err := svc.resolveBrowserGrounding(); err == nil {
		t.Fatal("expected unready configured model not to silently fall back to another provider")
	}

	// 4. Sensitive box masking blacks out the password box pixels in the JPEG.
	whiteJPEG := makeSolidJPEG(200, 100, color.RGBA{255, 255, 255, 255})
	masked, err := maskBoxesInJPEG(whiteJPEG, ScreenshotRegion{X: 0, Y: 0, Width: 200, Height: 100}, []ScreenshotRegion{{X: 40, Y: 20, Width: 60, Height: 30}})
	if err != nil {
		t.Fatalf("maskBoxesInJPEG: %v", err)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(masked))
	if err != nil {
		t.Fatal(err)
	}
	rIn, gIn, bIn, _ := decoded.At(70, 35).RGBA()
	rOut, gOut, bOut, _ := decoded.At(10, 10).RGBA()
	if rIn > 4000 || gIn > 4000 || bIn > 4000 {
		t.Fatalf("expected password region center to be masked black, got (%d,%d,%d)", rIn, gIn, bIn)
	}
	if rOut < 50000 || gOut < 50000 || bOut < 50000 {
		t.Fatalf("expected outside pixel to stay bright, got (%d,%d,%d)", rOut, gOut, bOut)
	}

	// 5. Region JPEG crop returns expected sub-image dimensions.
	cropped, clamped, err := cropJPEGBytes(whiteJPEG, 200, 100, ScreenshotRegion{X: 50, Y: 20, Width: 80, Height: 40})
	if err != nil {
		t.Fatalf("cropJPEGBytes: %v", err)
	}
	cImg, err := jpeg.Decode(bytes.NewReader(cropped))
	if err != nil {
		t.Fatal(err)
	}
	if cImg.Bounds().Dx() != 80 || cImg.Bounds().Dy() != 40 || clamped.Width != 80 {
		t.Fatalf("unexpected crop dimensions: %dx%d clamped=%+v", cImg.Bounds().Dx(), cImg.Bounds().Dy(), clamped)
	}
}

func TestNetworkSanitizationSnapshotDiffAndMetricsAuth(t *testing.T) {
	// 1. Network URL sanitization preserves useful params and redacts secrets.
	gotURL := sanitizeNetworkURL("https://user:pass@api.example.com/v1/items?page=2&access_token=abc123&api_key=sk_test&lang=zh#frag")
	if strings.Contains(gotURL, "user:pass") || strings.Contains(gotURL, "abc123") || strings.Contains(gotURL, "sk_test") || strings.Contains(gotURL, "#frag") {
		t.Fatalf("network URL leaked sensitive data: %q", gotURL)
	}
	if !strings.Contains(gotURL, "page=2") || !strings.Contains(gotURL, "lang=zh") {
		t.Fatalf("network URL stripped benign query params: %q", gotURL)
	}

	// 2. Body secret redaction scrubs Bearer, sk-, JWT, and JSON secret fields.
	redacted := redactBodySecrets(`{"ok":true,"token":"secret-val","auth":"Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig1234567890","key":"sk-live1234567890abcdef"}`)
	for _, leak := range []string{"secret-val", "eyJhbGciOiJIUzI1NiJ9", "sk-live1234567890abcdef"} {
		if strings.Contains(redacted, leak) {
			t.Fatalf("redactBodySecrets leaked %q in %q", leak, redacted)
		}
	}

	// 3. Snapshot diff detects added, removed, and changed controls accurately.
	prev := summarizeSnapshot("https://a.test/1", "Step 1", map[string]any{
		"controls": []any{
			map[string]any{"ref": "@e1", "selector": "#save", "tag": "button", "text": "Save", "disabled": true},
			map[string]any{"ref": "@e2", "selector": "#old", "tag": "button", "text": "Old"},
		},
	})
	cur := summarizeSnapshot("https://a.test/1", "Step 1", map[string]any{
		"controls": []any{
			map[string]any{"ref": "@e1", "selector": "#save", "tag": "button", "text": "Save", "disabled": false},
			map[string]any{"ref": "@e2", "selector": "#toast", "tag": "button", "text": "Dismiss"},
		},
	})
	diff := computeSnapshotDiff(prev, cur)
	if diff["changed"] != true {
		t.Fatalf("expected changed=true, got %+v", diff)
	}
	if added, _ := diff["addedControls"].([]map[string]any); len(added) != 1 || added[0]["text"] != "Dismiss" {
		t.Fatalf("unexpected addedControls: %+v", diff["addedControls"])
	}
	if removed, _ := diff["removedControls"].([]map[string]any); len(removed) != 1 || removed[0]["text"] != "Old" {
		t.Fatalf("unexpected removedControls: %+v", diff["removedControls"])
	}
	if changed, _ := diff["changedControls"].([]map[string]any); len(changed) != 1 {
		t.Fatalf("unexpected changedControls: %+v", diff["changedControls"])
	}

	// 4. Metrics endpoint is strictly UI-only (rejects agent token) and aggregates errors.
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	dir := t.TempDir()
	// Trigger a validation error via agent action to populate metrics.
	wBad := request(t, s, dir, "m1", "action", `{"action":"oops"}`, true)
	if wBad.Code != 400 {
		t.Fatalf("expected 400, got %d", wBad.Code)
	}
	// Agent cannot read /metrics.
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	agentReq := httptest.NewRequest(http.MethodGet, "http://localhost/api/hoxi/browser/metrics", nil)
	agentReq.Header.Set("Authorization", "Bearer secret")
	agentReq.Header.Set("X-Hoxi-Agent", "true")
	wAgent := httptest.NewRecorder()
	mux.ServeHTTP(wAgent, agentReq)
	if wAgent.Code != 403 {
		t.Fatalf("expected agent /metrics to be 403, got %d", wAgent.Code)
	}
	// Desktop UI can read and reset /metrics.
	uiReq := httptest.NewRequest(http.MethodGet, "http://localhost/api/hoxi/browser/metrics", nil)
	uiReq.Header.Set("Origin", "wails://wails.localhost")
	wUI := httptest.NewRecorder()
	mux.ServeHTTP(wUI, uiReq)
	if wUI.Code != 200 {
		t.Fatalf("expected UI /metrics 200, got %d: %s", wUI.Code, wUI.Body.String())
	}
	var mOut map[string]any
	if err := json.Unmarshal(wUI.Body.Bytes(), &mOut); err != nil {
		t.Fatal(err)
	}
	if int(mOut["totalCalls"].(float64)) != 1 || int(mOut["totalFailed"].(float64)) != 1 {
		t.Fatalf("unexpected metrics snapshot: %+v", mOut)
	}
	errMap, _ := mOut["byErrorClass"].(map[string]any)
	if int(errMap["validation"].(float64)) != 1 {
		t.Fatalf("expected validation=1 in byErrorClass, got %+v", errMap)
	}
}

func TestExtensionIncludeSnapshotAndRegionCrop(t *testing.T) {
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	s.SetBridgeURL("ws://127.0.0.1:5420")
	dir := t.TempDir()

	pair := request(t, s, dir, "ext_obs", "action", `{"action":"pair"}`, false)
	if pair.Code != 200 {
		t.Fatalf("pair: %d", pair.Code)
	}
	var p struct{ Code string }
	_ = json.Unmarshal(pair.Body.Bytes(), &p)
	decoded, _ := base64.RawURLEncoding.DecodeString(p.Code)
	token := strings.Split(string(decoded), "#")[1]

	srv := httptest.NewServer(http.HandlerFunc(s.ServeExtension))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Origin": {"chrome-extension://" + strings.Repeat("c", 32)}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.WriteJSON(map[string]any{"token": token, "features": []string{"navigation"}})
	var hello map[string]any
	if err := conn.ReadJSON(&hello); err != nil || hello["connected"] != true {
		t.Fatalf("hello: %v %+v", err, hello)
	}

	sampleImg := base64.StdEncoding.EncodeToString(makeSolidJPEG(1280, 800, color.RGBA{120, 180, 240, 255}))
	go func() {
		for {
			var cmd map[string]any
			if err := conn.ReadJSON(&cmd); err != nil {
				return
			}
			res := map[string]any{
				"url": "https://example.com", "title": "Ext", "tabID": "1",
				"tabs": []map[string]any{{"id": "1", "title": "Ext", "url": "https://example.com"}},
			}
			switch cmd["action"] {
			case "screenshot":
				res["image"] = sampleImg
			case "snapshot":
				res["snapshot"] = map[string]any{
					"controls": []map[string]any{{"ref": "@e1", "selector": "#ok", "tag": "button", "text": "OK"}},
				}
			}
			_ = conn.WriteJSON(map[string]any{"result": res})
		}
	}()

	// 1. includeSnapshot on click fetches follow-up viewport snapshot from extension.
	wClick := request(t, s, dir, "ext_obs", "action", `{"action":"click","selector":"#ok","includeSnapshot":true}`, true)
	if wClick.Code != 200 {
		t.Fatalf("ext click+includeSnapshot -> %d: %s", wClick.Code, wClick.Body.String())
	}
	var clickResp map[string]any
	_ = json.Unmarshal(wClick.Body.Bytes(), &clickResp)
	if clickResp["snapshot"] == nil {
		t.Fatalf("expected snapshot attached on extension click with includeSnapshot=true: %+v", clickResp)
	}

	// 2. screenshot(region=...) crops JPEG cleanly on Chrome Link.
	wShot := request(t, s, dir, "ext_obs", "action", `{"action":"screenshot","region":{"x":100,"y":50,"width":200,"height":120}}`, true)
	if wShot.Code != 200 {
		t.Fatalf("ext screenshot region -> %d: %s", wShot.Code, wShot.Body.String())
	}
	var shotResp map[string]any
	_ = json.Unmarshal(wShot.Body.Bytes(), &shotResp)
	rawB64, _ := shotResp["image"].(string)
	rawBytes, err := base64.StdEncoding.DecodeString(rawB64)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(rawBytes))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != 200 || img.Bounds().Dy() != 120 {
		t.Fatalf("expected cropped 200x120 region, got %dx%d", img.Bounds().Dx(), img.Bounds().Dy())
	}
	_ = time.Now()
}
