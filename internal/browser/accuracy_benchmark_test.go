package browser

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hoxiai/hoxi/internal/llm"
)

// TestBrowserAccuracyBenchmarkSuite runs a comprehensive 10-scenario real-Chrome
// accuracy regression benchmark covering post-action snapshot diffs, batch
// early-stop auto-snapshots, BYOK visual grounding on Canvas with password
// masking, 2x zoomed region screenshots, sanitized XHR/Fetch network capture,
// download tracking + safe text previews, passive handoff detection, pooled
// headless multi-session isolation, and live /api/hoxi/browser/metrics.
func TestBrowserAccuracyBenchmarkSuite(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("set HOXI_BROWSER_TEST=1 for Chrome integration")
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "")

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html>
<html><body style="margin:0;padding:24px;font-family:sans-serif;background:#fff">
  <h1 id="title">Hoxi 100-Point Benchmark</h1>
  <div style="display:flex;gap:12px;align-items:center;margin-bottom:16px">
    <input id="email" type="text" placeholder="Email" value="" />
    <input id="pwd" type="password" value="TopSecretPwd!" style="width:140px;height:28px;background:#ffe4e6" />
    <button id="toggle-btn" onclick="this.textContent='Saved';const b=document.createElement('button');b.id='after-save';b.textContent='Continue';document.getElementById('slot').appendChild(b)">Save Draft</button>
    <span id="slot"></span>
  </div>
  <div style="margin-bottom:16px">
    <button id="fetch-ok" onclick="fetch('/api/orders?page=3&access_token=tok_leak_999').then(r=>r.text()).then(t=>document.getElementById('net-out').textContent=t)">Load Orders</button>
    <button id="fetch-auth" onclick="fetch('/api/auth/token').then(r=>r.text())">Fetch Auth</button>
    <a id="dl-csv" href="/export/report.csv" download="report.csv">Download CSV</a>
    <span id="net-out"></span>
  </div>
  <canvas id="ui-canvas" width="240" height="80" style="display:block;border:1px solid #cbd5e1;cursor:pointer"></canvas>
  <div id="canvas-out"></div>
  <script>
    const cv = document.getElementById('ui-canvas');
    const ctx = cv.getContext('2d');
    ctx.fillStyle = '#2563eb';
    ctx.fillRect(60, 20, 120, 40);
    ctx.fillStyle = '#ffffff';
    ctx.font = 'bold 14px sans-serif';
    ctx.fillText('CANVAS OK', 78, 45);
    cv.addEventListener('click', (e) => {
      const r = cv.getBoundingClientRect();
      const lx = e.clientX - r.left, ly = e.clientY - r.top;
      if (lx >= 60 && lx <= 180 && ly >= 20 && ly <= 60) {
        document.getElementById('canvas-out').textContent = 'CanvasClicked';
      }
    });
  </script>
</body></html>`))
	})
	mux.HandleFunc("/api/orders", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"orders":[{"id":42,"total":99}],"api_key":"sk-live9999999999999999"}`))
	})
	mux.HandleFunc("/api/auth/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"ultra-secret-auth-payload"}`))
	})
	mux.HandleFunc("/export/report.csv", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="report.csv"`)
		_, _ = w.Write([]byte("sku,qty,note\nSKU-01,12,Bearer secret-token-xyz\n"))
	})
	mux.HandleFunc("/verify-human", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><title>Security Verification</title><body><h1>Please verify you are a human</h1><p>拖动滑块完成验证</p></body></html>`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	s.SetProfileRoot(filepath.Join(t.TempDir(), "profile"))
	s.SetDefaultWindowMode(true)
	if err := s.SetDefaultMode(DefaultModeBackground); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()

	// Configure deterministic BYOK vision grounding stub that records received
	// JPEGs (so we verify password black-box masking + 2-stage zoom refinement).
	var groundCalls atomic.Int32
	var receivedImages [][]byte
	var canvasTargetX, canvasTargetY float64
	var pwdCenterX, pwdCenterY float64
	var wantPwdHit atomic.Bool

	s.SetLLMClient(&stubBrowserLLM{
		readyTarget: llm.Target{ProviderID: "stub-vision", ModelID: "ui-tars-test", BaseURL: "http://127.0.0.1", HasEndpoint: true},
		completeFn: func(ctx context.Context, target llm.Target, req llm.Request) (string, error) {
			n := groundCalls.Add(1)
			if len(req.Images) == 1 {
				if raw, err := base64.StdEncoding.DecodeString(req.Images[0].Base64); err == nil {
					receivedImages = append(receivedImages, raw)
				}
			}
			if wantPwdHit.Load() {
				nx := pwdCenterX / 1280.0 * 1000.0
				ny := pwdCenterY / 800.0 * 1000.0
				return jsonMarshalStr(map[string]any{"found": true, "x": nx, "y": ny, "confidence": 0.99}), nil
			}
			if n%2 == 1 {
				// Stage 1 coarse normalized coordinate inside 1280x800 viewport.
				nx := canvasTargetX / 1280.0 * 1000.0
				ny := canvasTargetY / 800.0 * 1000.0
				return jsonMarshalStr(map[string]any{"found": true, "x": nx, "y": ny, "confidence": 0.91}), nil
			}
			// Stage 2 refined center of the zoom crop (500, 500).
			return `{"found":true,"x":500,"y":500,"confidence":0.98}`, nil
		},
	})
	s.SetGroundingConfigOverride(&GroundingConfig{
		Enabled:    true,
		ProviderID: "stub-vision",
		ModelID:    "ui-tars-test",
		Refine:     true,
	})

	callRaw := func(session, body string) *httptest.ResponseRecorder {
		t.Helper()
		return request(t, s, dir, session, "action", body, true)
	}
	call := func(session, body string) map[string]any {
		t.Helper()
		w := callRaw(session, body)
		if w.Code != 200 {
			t.Fatalf("[%s] %s -> HTTP %d: %s", session, body, w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 1. Navigate with includeSnapshot=true returns live controls in the same turn.
	nav := call("bench_main", `{"action":"navigate","url":`+strconv.Quote(server.URL)+`,"waitUntil":"networkidle","timeoutMs":10000,"includeSnapshot":true}`)
	if nav["snapshot"] == nil {
		t.Fatal("expected includeSnapshot=true on navigate to attach snapshot")
	}

	// 2. Click with includeSnapshot=true returns compact snapshotDiff showing added Continue button + changed Save Draft -> Saved.
	clickResp := call("bench_main", `{"action":"click","selector":"button:has-text(\"Save Draft\")","includeSnapshot":true}`)
	diff, _ := clickResp["snapshotDiff"].(map[string]any)
	if diff == nil || diff["changed"] != true {
		t.Fatalf("expected snapshotDiff.changed=true after click, got %+v", diff)
	}
	if added, _ := diff["addedControls"].([]any); len(added) == 0 {
		t.Fatalf("expected addedControls to include Continue button, got %+v", diff)
	}

	// 3. Measure exact canvas button center + password field center for visual grounding test.
	coords := call("bench_main", `{"action":"evaluate","text":"(()=>{const c=document.getElementById('ui-canvas').getBoundingClientRect(),p=document.getElementById('pwd').getBoundingClientRect();return {cx:c.left+120,cy:c.top+40,px:p.left+p.width/2,py:p.top+p.height/2}})()"}`)
	var boxInfo struct {
		CX float64 `json:"cx"`
		CY float64 `json:"cy"`
		PX float64 `json:"px"`
		PY float64 `json:"py"`
	}
	if err := json.Unmarshal([]byte(coords["result"].(string)), &boxInfo); err != nil {
		t.Fatal(err)
	}
	canvasTargetX, canvasTargetY = boxInfo.CX, boxInfo.CY
	pwdCenterX, pwdCenterY = boxInfo.PX, boxInfo.PY

	// 4. Region zoomed 2x screenshot returns high-res cropped JPEG.
	regShot := call("bench_main", `{"action":"screenshot","region":{"x":24,"y":80,"width":240,"height":90}}`)
	regBytes, err := base64.StdEncoding.DecodeString(regShot["image"].(string))
	if err != nil {
		t.Fatal(err)
	}
	regImg, err := jpeg.Decode(bytes.NewReader(regBytes))
	if err != nil {
		t.Fatal(err)
	}
	if regImg.Bounds().Dx() < 400 || regImg.Bounds().Dy() < 150 {
		t.Fatalf("expected 2x high-res region crop (~480x180), got %dx%d", regImg.Bounds().Dx(), regImg.Bounds().Dy())
	}

	// 5. BYOK visual grounding click(target="blue CANVAS OK button") clicks inside Canvas with 2-stage zoom refinement,
	//    AND masks out the password field pixels in the Stage-1 JPEG sent to the vision model.
	groundClick := call("bench_main", `{"action":"click","target":"blue CANVAS OK button","refine":true}`)
	locMap, _ := groundClick["located"].(map[string]any)
	if locMap == nil || locMap["found"] != true || locMap["refined"] != true {
		t.Fatalf("expected refined visual grounding click, got %+v", locMap)
	}
	call("bench_main", `{"action":"wait","text":"CanvasClicked","timeoutMs":3000}`)
	if len(receivedImages) < 2 {
		t.Fatalf("expected 2-stage grounding images (coarse + zoom refine), got %d", len(receivedImages))
	}
	stage1Img, err := jpeg.Decode(bytes.NewReader(receivedImages[0]))
	if err != nil {
		t.Fatal(err)
	}
	pr, pg, pb, _ := stage1Img.At(int(pwdCenterX), int(pwdCenterY)).RGBA()
	if pr > 5000 || pg > 5000 || pb > 5000 {
		t.Fatalf("password input was not masked black in Stage-1 grounding image: rgb=(%d,%d,%d)", pr, pg, pb)
	}

	// 6. Grounding that lands on a password input is refused with secure_field_requires_manual_input.
	wantPwdHit.Store(true)
	pwdRefused := callRaw("bench_main", `{"action":"locate","target":"password box","refine":false}`)
	if pwdRefused.Code != 409 || !strings.Contains(pwdRefused.Body.String(), "secure_field_requires_manual_input") {
		t.Fatalf("expected password grounding refusal 409, got %d: %s", pwdRefused.Code, pwdRefused.Body.String())
	}
	wantPwdHit.Store(false)

	// 7. Network XHR/Fetch observability captures /api/orders with query+body secret redaction
	//    and NEVER exposes /api/auth/token response body.
	call("bench_main", `{"action":"batch","steps":[
		{"action":"click","selector":"#fetch-ok"},
		{"action":"click","selector":"#fetch-auth"},
		{"action":"wait","text":"\"orders\"","timeoutMs":3000}
	]}`)
	netOrders := call("bench_main", `{"action":"network","url":"/api/orders","includeBody":true}`)
	entries, _ := netOrders["network"].([]any)
	if len(entries) == 0 {
		t.Fatalf("expected /api/orders network entry, got %+v", netOrders)
	}
	firstOrder := entries[len(entries)-1].(map[string]any)
	orderURL, _ := firstOrder["url"].(string)
	orderBody, _ := firstOrder["bodyPreview"].(string)
	if !strings.Contains(orderURL, "page=3") || strings.Contains(orderURL, "tok_leak_999") {
		t.Fatalf("unexpected sanitized network URL: %q", orderURL)
	}
	if !strings.Contains(orderBody, `"id":42`) || strings.Contains(orderBody, "sk-live9999999999999999") {
		t.Fatalf("unexpected redacted network bodyPreview: %q", orderBody)
	}
	netAuth := call("bench_main", `{"action":"network","url":"/api/auth/token","includeBody":true}`)
	authEntries, _ := netAuth["network"].([]any)
	if len(authEntries) > 0 {
		if body, _ := authEntries[0].(map[string]any)["bodyPreview"].(string); body != "" {
			t.Fatalf("auth endpoint body must never be returned: %q", body)
		}
	}

	// 8. Downloads observability tracks CSV export, waits for completion, and returns redacted preview.
	call("bench_main", `{"action":"click","selector":"#dl-csv"}`)
	dlResp := call("bench_main", `{"action":"downloads","text":"report.csv","timeoutMs":8000,"includeBody":true}`)
	dls, _ := dlResp["downloads"].([]any)
	if len(dls) == 0 {
		t.Fatalf("expected report.csv download entry, got %+v", dlResp)
	}
	dl0 := dls[0].(map[string]any)
	dlPreview, _ := dl0["preview"].(string)
	if dl0["status"] != "completed" || !strings.Contains(dlPreview, "SKU-01") || strings.Contains(dlPreview, "secret-token-xyz") {
		t.Fatalf("unexpected download preview: %+v", dl0)
	}

	// 9. Passive handoff detection freezes manual mode on human verification page.
	verifyResp := call("bench_main", `{"action":"navigate","url":`+strconv.Quote(server.URL+"/verify-human")+`,"waitUntil":"load"}`)
	if verifyResp["manual"] != true || verifyResp["handoffRequired"] == nil {
		t.Fatalf("expected passive handoffRequired + manual=true on verification gate, got %+v", verifyResp)
	}
	// Further agent actions must be blocked while manual handoff is active.
	blocked := callRaw("bench_main", `{"action":"snapshot"}`)
	if blocked.Code != 403 || !strings.Contains(blocked.Body.String(), "manual control") {
		t.Fatalf("expected 403 manual control block after handoff, got %d: %s", blocked.Code, blocked.Body.String())
	}

	// 10. Pooled headless multi-session isolation keeps cookies/storage strictly isolated.
	t.Setenv("HOXI_BROWSER_HEADLESS", "1")
	h1 := call("bench_pool_a", `{"action":"navigate","url":`+strconv.Quote(server.URL)+`}`)
	h2 := call("bench_pool_b", `{"action":"navigate","url":`+strconv.Quote(server.URL)+`}`)
	if h1["mode"] != nil && h1["mode"] != DefaultModeHeadless {
		t.Fatalf("expected temporary headless mode for bench_pool_a, got %v", h1["mode"])
	}
	if h2["mode"] != nil && h2["mode"] != DefaultModeHeadless {
		t.Fatalf("expected temporary headless mode for bench_pool_b, got %v", h2["mode"])
	}
	call("bench_pool_a", `{"action":"evaluate","text":"localStorage.setItem('iso_k','only_a');'ok'"}`)
	bVal := call("bench_pool_b", `{"action":"evaluate","text":"localStorage.getItem('iso_k')"}`)
	if bVal["result"] != "null" {
		t.Fatalf("pooled headless storage leaked across sessions: %v", bVal["result"])
	}

	// 11. Live accuracy metrics scorecard accurately reflects all benchmark calls across modes.
	scorecard := s.MetricsSnapshot()
	if total := scorecard["totalCalls"].(int64); total < 12 {
		t.Fatalf("expected >=12 recorded metric calls, got %d", total)
	}
	modes := scorecard["byMode"].(map[string]int64)
	if modes["background"] == 0 || modes["headless"] == 0 {
		t.Fatalf("expected metrics across both background and headless modes, got %v", modes)
	}
	t.Logf("100-Point Browser Benchmark Scorecard: totalCalls=%v failed=%v okRate=%v%% byMode=%v byErrorClass=%v",
		scorecard["totalCalls"], scorecard["totalFailed"], scorecard["okRate"], scorecard["byMode"], scorecard["byErrorClass"])
}

func jsonMarshalStr(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
