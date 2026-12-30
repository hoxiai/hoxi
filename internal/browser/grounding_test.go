package browser

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

func TestGroundingFailClosedOnSensitiveFieldErrorAndIframeMasking(t *testing.T) {
	svc := New()
	defer svc.Close()
	llmCalls := 0
	var lastImgB64 string
	modelResp := `{"found":true,"x":500,"y":500,"confidence":0.95}`
	svc.SetLLMClient(&stubBrowserLLM{
		readyTarget: llm.Target{ProviderID: "openai", ModelID: "gpt-4o", BaseURL: "https://api.example", HasEndpoint: true},
		completeFn: func(_ context.Context, _ llm.Target, req llm.Request) (string, error) {
			llmCalls++
			if len(req.Images) > 0 {
				lastImgB64 = req.Images[0].Base64
			}
			return modelResp, nil
		},
	})
	svc.SetGroundingConfigOverride(&GroundingConfig{Enabled: true, ProviderID: "openai", ModelID: "gpt-4o", Refine: true})
	sc := &scope{service: svc, width: 1000, height: 600}

	// 1. sensitiveFieldBoxes fails closed when tab/eval is unavailable.
	if _, err := sc.sensitiveFieldBoxes(context.Background()); err == nil || !strings.Contains(err.Error(), "secure_field_mask_unavailable") {
		t.Fatalf("expected secure_field_mask_unavailable from sensitiveFieldBoxes without tab, got %v", err)
	}

	whiteShot := makeSolidJPEG(1000, 600, color.RGBA{255, 255, 255, 255})

	// 2. Coarse pass fail-closed: vision model must NEVER be invoked when mask eval fails.
	llmCalls = 0
	_, err := sc.performLocateWithOps(context.Background(), "login button", nil, groundingPageOps{
		viewportMetrics: func(context.Context) (pageViewportMetrics, error) {
			return pageViewportMetrics{Width: 1000, Height: 600}, nil
		},
		capture: func(context.Context) ([]byte, error) { return whiteShot, nil },
		captureRegion: func(_ context.Context, r ScreenshotRegion) ([]byte, ScreenshotRegion, error) {
			return whiteShot, r, nil
		},
		sensitiveBoxes: func(context.Context) ([]ScreenshotRegion, error) { return nil, errors.New("eval failed") },
	})
	var conflict actionConflictError
	if !errors.As(err, &conflict) || !strings.Contains(err.Error(), "secure_field_mask_unavailable") {
		t.Fatalf("expected fail-closed secure_field_mask_unavailable on coarse pass, got %v", err)
	}
	if llmCalls != 0 {
		t.Fatalf("expected 0 vision model calls when sensitiveFieldBoxes fails, got %d", llmCalls)
	}

	// 3. Refine pass fail-closed: second sensitiveFieldBoxes failure aborts before sending crop.
	llmCalls = 0
	maskCalls := 0
	_, err = sc.performLocateWithOps(context.Background(), "submit button", nil, groundingPageOps{
		viewportMetrics: func(context.Context) (pageViewportMetrics, error) {
			return pageViewportMetrics{Width: 1000, Height: 600}, nil
		},
		capture: func(context.Context) ([]byte, error) { return whiteShot, nil },
		captureRegion: func(_ context.Context, r ScreenshotRegion) ([]byte, ScreenshotRegion, error) {
			return makeSolidJPEG(int(r.Width), int(r.Height), color.RGBA{255, 255, 255, 255}), r, nil
		},
		sensitiveBoxes: func(context.Context) ([]ScreenshotRegion, error) {
			maskCalls++
			if maskCalls == 1 {
				return nil, nil
			}
			return nil, errors.New("iframe eval failed")
		},
	})
	if !errors.As(err, &conflict) || !strings.Contains(err.Error(), "secure_field_mask_unavailable") {
		t.Fatalf("expected fail-closed secure_field_mask_unavailable on refine pass, got %v", err)
	}
	if llmCalls != 1 {
		t.Fatalf("expected refine crop NOT to be sent to vision model on mask failure, got %d calls", llmCalls)
	}

	// 4. Iframe sensitive box coordinate shift/clip, JPEG masking, and pointHitsSensitiveBox refusal.
	iframeBox := ScreenshotRegion{X: 300, Y: 200, Width: 400, Height: 200}
	inFramePwd, ok := shiftAndClipFrameBox(ScreenshotRegion{X: 150, Y: 80, Width: 120, Height: 40}, iframeBox)
	if !ok || inFramePwd != (ScreenshotRegion{X: 450, Y: 280, Width: 120, Height: 40}) {
		t.Fatalf("unexpected shifted iframe box: ok=%v box=%+v", ok, inFramePwd)
	}
	if _, offOK := shiftAndClipFrameBox(ScreenshotRegion{X: 10, Y: 260, Width: 100, Height: 30}, iframeBox); offOK {
		t.Fatal("expected out-of-iframe scrolled box to be clipped out")
	}

	refineFalse := false
	llmCalls = 0
	modelResp = `{"found":true,"x":500,"y":500,"confidence":0.95}` // viewport (500, 300) -> inside inFramePwd [450..570, 280..320]
	_, err = sc.performLocateWithOps(context.Background(), "iframe password", &refineFalse, groundingPageOps{
		viewportMetrics: func(context.Context) (pageViewportMetrics, error) {
			return pageViewportMetrics{Width: 1000, Height: 600}, nil
		},
		capture: func(context.Context) ([]byte, error) { return whiteShot, nil },
		captureRegion: func(_ context.Context, r ScreenshotRegion) ([]byte, ScreenshotRegion, error) {
			return whiteShot, r, nil
		},
		sensitiveBoxes: func(context.Context) ([]ScreenshotRegion, error) { return []ScreenshotRegion{inFramePwd}, nil },
	})
	if !errors.As(err, &conflict) || !strings.Contains(err.Error(), "secure_field_requires_manual_input") {
		t.Fatalf("expected refusal when target lands inside iframe password field, got %v", err)
	}
	rawSent, decErr := base64.StdEncoding.DecodeString(lastImgB64)
	if decErr != nil {
		t.Fatal(decErr)
	}
	sentImg, decErr := jpeg.Decode(bytes.NewReader(rawSent))
	if decErr != nil {
		t.Fatal(decErr)
	}
	rIn, gIn, bIn, _ := sentImg.At(500, 300).RGBA()
	if rIn > 4000 || gIn > 4000 || bIn > 4000 {
		t.Fatalf("expected iframe password pixels to be masked black before vision call, got (%d,%d,%d)", rIn, gIn, bIn)
	}
}

func TestNetworkAndDownloadPreviewRedactsBeforeTruncatingAndBlocksSensitiveFiles(t *testing.T) {
	// 1. PEM private key spanning maxNetworkBodyBytes (4096) is redacted BEFORE slicing.
	pemPrefix := strings.Repeat("a", maxNetworkBodyBytes-20)
	pemSecret := "-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEASecretKeyMaterial1234567890\n-----END RSA PRIVATE KEY-----"
	preview, trunc, ok := redactAndTruncatePreview([]byte(pemPrefix+pemSecret), maxNetworkBodyBytes, maxNetworkScanBytes)
	if !ok {
		t.Fatal("expected valid UTF-8 preview")
	}
	if strings.Contains(preview, "MIIEpAIBAAKCAQEA") || strings.Contains(preview, "SecretKeyMaterial") || strings.Contains(preview, "BEGIN RSA PRIVATE KEY") {
		t.Fatalf("truncated PEM leaked in network preview (trunc=%v): tail=%q", trunc, preview[len(preview)-min(len(preview), 120):])
	}

	// 2. Unterminated PEM block spanning maxNetworkScanBytes (16384) is redacted by tail pattern.
	hugePEM := strings.Repeat("x", maxNetworkBodyBytes-40) + "-----BEGIN EC PRIVATE KEY-----\n" + strings.Repeat("SECRETBYTE", 2000)
	preview2, trunc2, ok2 := redactAndTruncatePreview([]byte(hugePEM), maxNetworkBodyBytes, maxNetworkScanBytes)
	if !ok2 || !trunc2 {
		t.Fatalf("expected valid truncated preview, got ok=%v trunc=%v", ok2, trunc2)
	}
	if strings.Contains(preview2, "SECRETBYTE") || strings.Contains(preview2, "BEGIN EC PRIVATE KEY") {
		t.Fatalf("unterminated PEM leaked across scan boundary: tail=%q", preview2[len(preview2)-min(len(preview2), 120):])
	}

	// 3. Truncated JSON secret fields (including csrf_token, session_token, set-cookie, passphrase) are redacted.
	for _, field := range []string{"token", "access_token", "csrf_token", "session_token", "set-cookie", "passphrase"} {
		body := `{"pad":"` + strings.Repeat("p", maxNetworkBodyBytes-35) + `","` + field + `":"super_secret_value_` + strings.Repeat("Z", 500) + `"}`
		got, _, valid := redactAndTruncatePreview([]byte(body), maxNetworkBodyBytes, maxNetworkScanBytes)
		if !valid {
			t.Fatalf("field %s: expected valid UTF-8", field)
		}
		if strings.Contains(got, "super_secret_value") || strings.Contains(got, "ZZZZ") {
			t.Fatalf("field %s leaked across truncation boundary: tail=%q", field, got[len(got)-min(len(got), 120):])
		}
	}
	// Direct unterminated JSON token & JWT tail redaction.
	unterm := redactBodySecrets(`{"csrf_token":"unterminated_csrf_secret_999`)
	if strings.Contains(unterm, "unterminated_csrf_secret_999") {
		t.Fatalf("unterminated JSON secret leaked: %q", unterm)
	}
	untermJWT := redactBodySecrets(`payload eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY`)
	if strings.Contains(untermJWT, "eyJhbGciOiJIUzI1NiJ9") {
		t.Fatalf("unterminated JWT leaked: %q", untermJWT)
	}

	// 4. readSafeDownloadPreview blocks tokens.json / auth.json / cookies.txt and redacts large safe files.
	root := t.TempDir()
	guid := "12345678-1234-1234-1234-1234567890ab"
	bigSafe := strings.Repeat("row,ok\n", 2330) + `{"passphrase":"my_top_secret_passphrase_` + strings.Repeat("Q", 200) + `"}` + "\n" + strings.Repeat("tail,ok\n", 30)
	if err := os.WriteFile(filepath.Join(root, guid), []byte(bigSafe), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, blocked := range []string{"tokens.json", "auth.json", "cookies.txt", "oauth_token.txt", "session_cookie.json"} {
		if prev, _, err := readSafeDownloadPreview(root, guid, blocked); err != nil || prev != "" {
			t.Fatalf("expected sensitive download %q to be blocked, got prev=%q err=%v", blocked, prev, err)
		}
	}
	safePrev, safeTrunc, err := readSafeDownloadPreview(root, guid, "export.csv")
	if err != nil || safePrev == "" || !safeTrunc {
		t.Fatalf("expected redacted truncated export.csv preview, got len=%d trunc=%v err=%v", len(safePrev), safeTrunc, err)
	}
	if strings.Contains(safePrev, "my_top_secret_passphrase") || strings.Contains(safePrev, "QQQQ") {
		t.Fatalf("download preview leaked passphrase across truncation boundary")
	}
}

func TestExtensionRegionCropErrorsSnapshotDiffAndFailedBatchMetrics(t *testing.T) {
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	s.SetBridgeURL("ws://127.0.0.1:5420")
	dir := t.TempDir()

	pair := request(t, s, dir, "ext_parity", "action", `{"action":"pair"}`, false)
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
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Origin": {"chrome-extension://" + strings.Repeat("d", 32)}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.WriteJSON(map[string]any{"token": token, "features": []string{"navigation"}})
	var hello map[string]any
	if err := conn.ReadJSON(&hello); err != nil || hello["connected"] != true {
		t.Fatalf("hello: %v %+v", err, hello)
	}

	shotImg := base64.StdEncoding.EncodeToString(makeSolidJPEG(1600, 900, color.RGBA{90, 140, 210, 255}))
	var wsMu sync.Mutex
	writeWS := func(v any) error {
		wsMu.Lock()
		defer wsMu.Unlock()
		return conn.WriteJSON(v)
	}
	snapCount := 0
	var badShotMu sync.Mutex
	badShot := false
	go func() {
		for {
			var cmd map[string]any
			if err := conn.ReadJSON(&cmd); err != nil {
				return
			}
			res := map[string]any{
				"url": "https://example.com", "title": "Ext", "tabID": "7",
				"tabs": []map[string]any{{"id": "7", "title": "Ext", "url": "https://example.com"}},
			}
			switch cmd["action"] {
			case "screenshot":
				badShotMu.Lock()
				isBad := badShot
				badShotMu.Unlock()
				if isBad {
					res["image"] = "not-a-valid-jpeg!!!"
				} else {
					res["image"] = shotImg
					res["width"] = 1600
					res["height"] = 900
				}
			case "snapshot":
				snapCount++
				label := "Save"
				if snapCount == 2 {
					label = "Saved"
				}
				res["snapshot"] = map[string]any{
					"controls": []map[string]any{{"ref": "@e1", "selector": "#save", "tag": "button", "text": label}},
				}
			case "click":
				if cmd["selector"] == "#fail-step" {
					_ = writeWS(map[string]any{"error": "Target #fail-step is disabled"})
					continue
				}
			case "wait":
				// worker.js returns matched at the top level, not under wait.
				if cmd["selector"] != "#malformed" {
					res["matched"] = cmd["selector"] == "#ready"
				}
			}
			_ = writeWS(map[string]any{"result": res})
		}
	}()
	if w := request(t, s, dir, "ext_parity", "action", `{"action":"click","selector":"#save","tabID":"999"}`, true); w.Code != 409 {
		t.Fatalf("legacy extension must not ignore explicit target: %d", w.Code)
	}
	for _, sel := range []string{"#missing", "#malformed", "#ready"} {
		res := decodeState(t, request(t, s, dir, "ext_parity", "action", `{"action":"click","selector":"#save","waitForSelector":"`+sel+`"}`, true))
		wait, _ := res["postWait"].(map[string]any)
		if wait["matched"] != (sel == "#ready") {
			t.Errorf("postWait %s: %v", sel, wait)
		}
	}

	// 1. screenshot(region=...) uses result["width"]/result["height"] (1600x900) and fails 409 when out of viewport.
	wOK := request(t, s, dir, "ext_parity", "action", `{"action":"screenshot","region":{"x":1400,"y":700,"width":150,"height":100}}`, true)
	if wOK.Code != 200 {
		t.Fatalf("expected 200 crop within 1600x900 viewport, got %d: %s", wOK.Code, wOK.Body.String())
	}
	wOut := request(t, s, dir, "ext_parity", "action", `{"action":"screenshot","region":{"x":1700,"y":100,"width":100,"height":100}}`, true)
	if wOut.Code != 409 {
		t.Fatalf("expected 409 for out-of-viewport crop on Chrome Link, got %d: %s", wOut.Code, wOut.Body.String())
	}
	badShotMu.Lock()
	badShot = true
	badShotMu.Unlock()
	wBad := request(t, s, dir, "ext_parity", "action", `{"action":"screenshot","region":{"x":10,"y":10,"width":100,"height":100}}`, true)
	if wBad.Code != 502 {
		t.Fatalf("expected 502 on corrupt screenshot crop, got %d: %s", wBad.Code, wBad.Body.String())
	}

	// 2. action="snapshot" records & diffs snapshots; detachedTab heartbeat clears stale tab diff state.
	wSnap1 := request(t, s, dir, "ext_parity", "action", `{"action":"snapshot"}`, true)
	if wSnap1.Code != 200 {
		t.Fatalf("snap1: %d", wSnap1.Code)
	}
	var r1 map[string]any
	_ = json.Unmarshal(wSnap1.Body.Bytes(), &r1)
	if r1["snapshotDiff"] != nil {
		t.Fatalf("expected no snapshotDiff on first snapshot, got %+v", r1["snapshotDiff"])
	}
	wSnap2 := request(t, s, dir, "ext_parity", "action", `{"action":"snapshot"}`, true)
	var r2 map[string]any
	_ = json.Unmarshal(wSnap2.Body.Bytes(), &r2)
	if diff, _ := r2["snapshotDiff"].(map[string]any); diff == nil || diff["changed"] != true {
		t.Fatalf("expected snapshotDiff.changed=true on second Chrome Link snapshot, got %+v", r2["snapshotDiff"])
	}
	_ = writeWS(map[string]any{"heartbeat": true, "detachedTab": "7"})
	time.Sleep(30 * time.Millisecond)
	wSnap3 := request(t, s, dir, "ext_parity", "action", `{"action":"snapshot"}`, true)
	var r3 map[string]any
	_ = json.Unmarshal(wSnap3.Body.Bytes(), &r3)
	if r3["snapshotDiff"] != nil {
		t.Fatalf("expected detachedTab to clear lastSnapshots[7], got diff=%+v", r3["snapshotDiff"])
	}

	// 3. Partial batch failure (HTTP 200, batch.ok=false) is counted as FAILED in metrics.
	s.MetricsSnapshot()
	s.metrics.snapshot(true)
	wBatch := request(t, s, dir, "ext_parity", "action", `{"action":"batch","steps":[
		{"action":"click","selector":"#ok"},
		{"action":"click","selector":"#fail-step"}
	]}`, true)
	if wBatch.Code != 200 {
		t.Fatalf("expected HTTP 200 partial batch, got %d: %s", wBatch.Code, wBatch.Body.String())
	}
	ms := s.MetricsSnapshot()
	if int(ms["totalFailed"].(int64)) != 1 {
		t.Fatalf("expected failed multi-step batch to count as totalFailed=1, got %+v", ms)
	}
	errClasses := ms["byErrorClass"].(map[string]int64)
	if errClasses["disabled"] != 1 {
		t.Fatalf("expected batch failure classified as disabled=1, got %+v", errClasses)
	}
	modes := ms["byMode"].(map[string]int64)
	if modes["chrome"] != 1 {
		t.Fatalf("expected chrome mode recorded in metrics, got %+v", modes)
	}
}

func TestChromeGroundingMasksIframeClosedShadowAndPostSnapshotHandoff(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("set HOXI_BROWSER_TEST=1 for Chrome integration")
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><body style="margin:0;padding:0;background:#fff">
			<iframe id="auth-frame" style="position:fixed;left:40px;top:40px;width:260px;height:100px;border:0"
				srcdoc='<!doctype html><html><body style="margin:0;padding:0;background:#fff"><input id="ifpwd" type="password" value="secret" style="position:fixed;left:20px;top:20px;width:160px;height:40px;background:#fff;border:0"/></body></html>'></iframe>
			<div id="closed-host" style="position:fixed;left:40px;top:200px;width:260px;height:80px"></div>
			<button id="show-login" style="position:fixed;left:400px;top:40px;width:120px;height:40px"
				onclick="document.getElementById('wall').textContent='请先登录后继续'">Open</button>
			<div id="wall" style="position:fixed;left:400px;top:100px"></div>
			<script>
				const sh = document.getElementById('closed-host').attachShadow({ mode: 'closed' });
				sh.innerHTML = '<input id="cspwd" type="password" value="secret2" style="width:160px;height:40px;background:#fff;border:0"/>';
			</script>
		</body></html>`))
	}))
	defer srv.Close()

	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	var capturedB64 string
	targetResp := `{"found":true,"x":109,"y":100,"confidence":0.95}` // ~(140, 80) inside iframe password [60..220, 60..100]
	s.SetLLMClient(&stubBrowserLLM{
		readyTarget: llm.Target{ProviderID: "openai", ModelID: "gpt-4o", BaseURL: "https://api.example", HasEndpoint: true},
		completeFn: func(_ context.Context, _ llm.Target, req llm.Request) (string, error) {
			if len(req.Images) > 0 {
				capturedB64 = req.Images[0].Base64
			}
			return targetResp, nil
		},
	})
	s.SetGroundingConfigOverride(&GroundingConfig{Enabled: true, ProviderID: "openai", ModelID: "gpt-4o", Refine: false})
	dir := t.TempDir()

	if w := request(t, s, dir, "ses_g_chrome", "action", `{"action":"navigate","url":`+jsonQuote(srv.URL)+`}`, true); w.Code != 200 {
		t.Fatalf("navigate failed: %d %s", w.Code, w.Body.String())
	}

	// 1. Visual locate inside iframe password box is refused AND iframe + closed Shadow password pixels are masked black.
	wLoc := request(t, s, dir, "ses_g_chrome", "action", `{"action":"locate","target":"password input"}`, true)
	if wLoc.Code != 409 || !strings.Contains(wLoc.Body.String(), "secure_field_requires_manual_input") {
		t.Fatalf("expected 409 secure_field_requires_manual_input for iframe password, got %d: %s", wLoc.Code, wLoc.Body.String())
	}
	raw, err := base64.StdEncoding.DecodeString(capturedB64)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, pt := range [][2]int{{140, 80}, {120, 220}} {
		r, g, b, _ := img.At(pt[0], pt[1]).RGBA()
		if r > 4000 || g > 4000 || b > 4000 {
			t.Fatalf("expected sensitive pixel at (%d,%d) to be masked black, got (%d,%d,%d)", pt[0], pt[1], r, g, b)
		}
	}

	// 2. Closed Shadow DOM password coordinate is also refused.
	targetResp = `{"found":true,"x":94,"y":275,"confidence":0.95}` // ~(120, 220) inside closed shadow password
	wLoc2 := request(t, s, dir, "ses_g_chrome", "action", `{"action":"locate","target":"closed password"}`, true)
	if wLoc2.Code != 409 || !strings.Contains(wLoc2.Body.String(), "secure_field_requires_manual_input") {
		t.Fatalf("expected 409 secure_field_requires_manual_input for closed shadow password, got %d: %s", wLoc2.Code, wLoc2.Body.String())
	}

	// 3. Post-action includeSnapshot revealing login text triggers DetectHandoffSignal.
	wClick := request(t, s, dir, "ses_g_chrome", "action", `{"action":"click","selector":"#show-login","includeSnapshot":true}`, true)
	if wClick.Code != 200 {
		t.Fatalf("click failed: %d %s", wClick.Code, wClick.Body.String())
	}
	var clickOut map[string]any
	_ = json.Unmarshal(wClick.Body.Bytes(), &clickOut)
	if clickOut["handoffRequired"] == nil || clickOut["manual"] != true {
		t.Fatalf("expected post-action snapshot handoff detection, got %+v", clickOut)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
