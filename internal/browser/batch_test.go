package browser

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestBatchValidationRejectsUnsafeAndNonAgentCalls(t *testing.T) {
	validBatch := Action{
		Action: "batch",
		Steps: []BatchStep{
			{Action: "click", Selector: "#ok"},
			{Action: "type", Selector: "#name", Text: "alice", Clear: true},
		},
	}
	if err := validateAction(validBatch, true); err != nil {
		t.Fatalf("expected valid agent batch, got %v", err)
	}
	if err := validateAction(validBatch, false); err == nil {
		t.Fatal("expected non-agent batch to be rejected")
	}
	for _, disallowed := range []string{"upload", "evaluate", "navigate", "tab_new", "reload", "back", "forward", "dialog", "drag", "batch", "close", "mode"} {
		if err := validateAction(Action{Action: "batch", Steps: []BatchStep{{Action: disallowed}}}, true); err == nil {
			t.Fatalf("expected batch step %q to be rejected", disallowed)
		}
	}
	if err := validateAction(Action{Action: "batch", Steps: []BatchStep{{Action: "click", X: -1, Y: 5}}}, true); err == nil {
		t.Fatal("expected batch step with invalid click coordinates to fail validation")
	}
	if err := validateAction(Action{Action: "batch", Steps: []BatchStep{{Action: "click", Selector: "#a", TimeoutMs: 1000}}}, true); err == nil {
		t.Fatal("expected batch click step with timeoutMs to fail validation")
	}
}

func TestExtensionBatchExecutesAndStopsEarlyOnURLChange(t *testing.T) {
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	s.SetBridgeURL("ws://127.0.0.1:5420")
	dir := t.TempDir()

	pair := request(t, s, dir, "ext_batch", "action", `{"action":"pair"}`, false)
	if pair.Code != 200 {
		t.Fatalf("pair: %d %s", pair.Code, pair.Body.String())
	}
	var payload struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(pair.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(payload.Code)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Split(string(decoded), "#")[1]

	srv := httptest.NewServer(http.HandlerFunc(s.ServeExtension))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Origin": {"chrome-extension://" + strings.Repeat("b", 32)}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.WriteJSON(map[string]any{"token": token, "features": []string{"navigation"}}); err != nil {
		t.Fatal(err)
	}
	var hello map[string]any
	if err := conn.ReadJSON(&hello); err != nil || hello["connected"] != true {
		t.Fatalf("hello failed: %v %+v", err, hello)
	}

	seenActions := make(chan string, 10)
	go func() {
		urlNow := "https://example.com/form"
		for {
			var cmd map[string]any
			if err := conn.ReadJSON(&cmd); err != nil {
				return
			}
			act, _ := cmd["action"].(string)
			seenActions <- act
			if act == "click" && cmd["selector"] == "#go-next" {
				urlNow = "https://example.com/done"
			}
			_ = conn.WriteJSON(map[string]any{
				"result": map[string]any{
					"url":   urlNow,
					"title": "Demo",
					"tabID": "10",
					"tabs":  []map[string]any{{"id": "10", "title": "Demo", "url": urlNow}},
				},
			})
		}
	}()

	w := request(t, s, dir, "ext_batch", "action", `{"action":"batch","steps":[
		{"action":"type","selector":"#q","text":"hi"},
		{"action":"click","selector":"#go-next"},
		{"action":"click","selector":"#should-not-run"}
	]}`, true)
	if w.Code != 200 {
		t.Fatalf("ext batch -> HTTP %d: %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	bMap, _ := resp["batch"].(map[string]any)
	if bMap["ok"] != true || bMap["stoppedEarly"] != true || bMap["stoppedReason"] != "url_changed" || int(bMap["completedSteps"].(float64)) != 2 {
		t.Fatalf("unexpected extension batch response: %+v", bMap)
	}
	close(seenActions)
	var seq []string
	for a := range seenActions {
		seq = append(seq, a)
	}
	// Expect initial state probe + type + click + auto-snapshot on url_changed, and NEVER the 3rd click.
	if len(seq) != 4 || seq[0] != "state" || seq[1] != "type" || seq[2] != "click" || seq[3] != "snapshot" {
		t.Fatalf("unexpected extension command sequence: %v", seq)
	}
}

func TestExtensionBatchStopsBeforeStep1OnActiveDialog(t *testing.T) {
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	s.SetBridgeURL("ws://127.0.0.1:5420")
	dir := t.TempDir()

	pair := request(t, s, dir, "ext_dlg_batch", "action", `{"action":"pair"}`, false)
	if pair.Code != 200 {
		t.Fatalf("pair: %d", pair.Code)
	}
	var payload struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(pair.Body.Bytes(), &payload)
	decoded, _ := base64.RawURLEncoding.DecodeString(payload.Code)
	token := strings.Split(string(decoded), "#")[1]

	srv := httptest.NewServer(http.HandlerFunc(s.ServeExtension))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Origin": {"chrome-extension://" + strings.Repeat("e", 32)}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.WriteJSON(map[string]any{"token": token, "features": []string{"navigation"}})
	var hello map[string]any
	if err := conn.ReadJSON(&hello); err != nil || hello["connected"] != true {
		t.Fatalf("hello failed: %v %+v", err, hello)
	}

	seenActions := make(chan string, 10)
	go func() {
		for {
			var cmd map[string]any
			if err := conn.ReadJSON(&cmd); err != nil {
				return
			}
			act, _ := cmd["action"].(string)
			seenActions <- act
			_ = conn.WriteJSON(map[string]any{
				"result": map[string]any{
					"url":          "https://example.com/form",
					"title":        "Demo",
					"tabID":        "10",
					"tabs":         []map[string]any{{"id": "10", "title": "Demo", "url": "https://example.com/form"}},
					"activeDialog": map[string]any{"type": "confirm", "message": "Continue?"},
				},
			})
		}
	}()

	w := request(t, s, dir, "ext_dlg_batch", "action", `{"action":"batch","steps":[{"action":"click","selector":"#ok"}]}`, true)
	if w.Code != 200 {
		t.Fatalf("ext batch with activeDialog -> HTTP %d: %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	bMap, _ := resp["batch"].(map[string]any)
	if bMap["ok"] != true || bMap["stoppedEarly"] != true || bMap["stoppedReason"] != "active_dialog" || int(bMap["completedSteps"].(float64)) != 0 {
		t.Fatalf("expected early stop before step 1 on active_dialog, got %+v", bMap)
	}
	close(seenActions)
	var seq []string
	for a := range seenActions {
		seq = append(seq, a)
	}
	if len(seq) != 1 || seq[0] != "state" {
		t.Fatalf("expected only initial state probe without dispatching step 1, got %v", seq)
	}
}

func TestPrecisionNavParamsTextSelectorsAndBatchE2E(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("set HOXI_BROWSER_TEST=1 for Chrome integration")
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "")

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html>
<html><body style="font-family:sans-serif;padding:20px">
  <h1>Batch & Selector Fixture</h1>
  <input id="name" placeholder="Name" value="old" />
  <select id="plan">
    <option value="free">Free</option>
    <option value="pro">Pro Plan</option>
  </select>
  <button id="demo-btn" onclick="document.getElementById('status').textContent = document.getElementById('name').value + ':' + document.getElementById('plan').value">体验示例邮箱</button>
  <button id="exact-btn" onclick="document.getElementById('exact-out').textContent='ExactOK'">提交</button>
  <button id="longer-btn">提交并继续</button>
  <button id="disabled-btn" disabled>锁定按钮</button>
  <a id="next-link" href="/next">前往下一页</a>
  <button id="alert-btn" onclick="alert('BatchAlert')">触发弹窗</button>
  <div id="status"></div>
  <div id="exact-out"></div>
  <div id="shadow-host"></div>
  <script>
    const sr = document.getElementById('shadow-host').attachShadow({ mode: 'open' });
    sr.innerHTML = '<button id="sbtn">影子保存</button><span id="sout"></span>';
    sr.getElementById('sbtn').addEventListener('click', () => {
      sr.getElementById('sout').textContent = 'ShadowTextOK';
    });
  </script>
</body></html>`))
	})
	mux.HandleFunc("/next", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><body><h2 id="next-title">Next Page</h2><button id="after-nav" onclick="window.__afterNav=true">AfterNav</button></body></html>`))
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

	callRaw := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		return request(t, s, dir, "ses_batch_e2e", "action", body, true)
	}
	call := func(body string) map[string]any {
		t.Helper()
		w := callRaw(body)
		if w.Code != 200 {
			t.Fatalf("%s -> HTTP %d: %s", body, w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 1. Navigate with timeoutMs + waitUntil, reload with waitUntil + timeoutMs, screenshot with viewportOnly.
	call(`{"action":"navigate","url":` + strconv.Quote(server.URL) + `,"waitUntil":"networkidle","timeoutMs":10000}`)
	call(`{"action":"reload","waitUntil":"domcontentloaded","timeoutMs":8000}`)
	call(`{"action":"reload","waitUntil":"networkidle","timeoutMs":8000}`)
	shot := call(`{"action":"screenshot","viewportOnly":true}`)
	if img, _ := shot["image"].(string); img == "" {
		t.Fatal("expected screenshot image with viewportOnly=true")
	}

	// 2. Playwright-style :has-text, :text-is, text=, and Shadow DOM :has-text work cleanly.
	call(`{"action":"click","selector":"button:text-is(\"提交\")"}`)
	call(`{"action":"wait","text":"ExactOK","timeoutMs":2000}`)
	call(`{"action":"click","selector":"button:has-text(\"影子保存\")"}`)
	call(`{"action":"wait","text":"ShadowTextOK","timeoutMs":2000}`)

	// 3. Invalid CSS selector fails fast (well under 3.5s actionable timeout) on click and wait (including hidden).
	start := time.Now()
	badClick := callRaw(`{"action":"click","selector":"button::invalid-pseudo("}`)
	elapsed := time.Since(start)
	if badClick.Code != 409 || !strings.Contains(badClick.Body.String(), "invalid selector") {
		t.Fatalf("expected 409 invalid selector, got %d: %s", badClick.Code, badClick.Body.String())
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected invalid selector to fail fast (<2s), took %v", elapsed)
	}
	badWait := callRaw(`{"action":"wait","selector":"button::invalid-pseudo(","state":"hidden","timeoutMs":3000}`)
	if badWait.Code != 409 || !strings.Contains(badWait.Body.String(), "invalid selector") {
		t.Fatalf("expected wait(hidden) invalid selector to fail 409, got %d: %s", badWait.Code, badWait.Body.String())
	}

	// 4. Multi-step form batch (type + select + :has-text click + wait) succeeds in one round-trip.
	batchOK := call(`{"action":"batch","steps":[
		{"action":"type","selector":"#name","text":"Hoxi","clear":true},
		{"action":"select","selector":"#plan","text":"Pro Plan"},
		{"action":"click","selector":"button:has-text(\"体验示例邮箱\")"},
		{"action":"wait","text":"Hoxi:pro","timeoutMs":3000}
	]}`)
	bMap, _ := batchOK["batch"].(map[string]any)
	if bMap["ok"] != true || int(bMap["completedSteps"].(float64)) != 4 || int(bMap["totalSteps"].(float64)) != 4 {
		t.Fatalf("unexpected batch success payload: %+v", bMap)
	}

	// 5. Step 1 failure returns HTTP 409 immediately.
	failFirst := callRaw(`{"action":"batch","steps":[{"action":"click","selector":"#disabled-btn"}]}`)
	if failFirst.Code != 409 || !strings.Contains(failFirst.Body.String(), "disabled") {
		t.Fatalf("expected step-1 disabled failure 409, got %d: %s", failFirst.Code, failFirst.Body.String())
	}

	// 6. Partial failure after step 1 returns HTTP 200 with structured partial progress.
	partial := call(`{"action":"batch","steps":[
		{"action":"type","selector":"#name","text":"Partial","clear":true},
		{"action":"click","selector":"#disabled-btn"},
		{"action":"click","selector":"#exact-btn"}
	]}`)
	pMap, _ := partial["batch"].(map[string]any)
	if pMap["ok"] != false || int(pMap["completedSteps"].(float64)) != 1 || int(pMap["failedStep"].(float64)) != 2 || pMap["stoppedReason"] != "step_error" {
		t.Fatalf("unexpected partial batch payload: %+v", pMap)
	}

	// 7. Early stop when a click navigates to a new URL (subsequent step must not run).
	navBatch := call(`{"action":"batch","steps":[
		{"action":"click","selector":"#next-link"},
		{"action":"wait","timeoutMs":300},
		{"action":"click","selector":"#after-nav"}
	]}`)
	nMap, _ := navBatch["batch"].(map[string]any)
	if nMap["ok"] != true || nMap["stoppedEarly"] != true || nMap["stoppedReason"] != "url_changed" {
		// In case the URL hadn't committed yet on step 1 click, it must stop after step 2 wait.
		if nMap["stoppedEarly"] != true || nMap["stoppedReason"] != "url_changed" {
			t.Fatalf("expected url_changed early stop, got %+v", nMap)
		}
	}
	afterFlag := call(`{"action":"evaluate","text":"Boolean(window.__afterNav)"}`)
	if afterFlag["result"] != "false" {
		t.Fatalf("expected step after url_changed not to run, got __afterNav=%v", afterFlag["result"])
	}

	// 8. Back with waitUntil + timeoutMs returns to root page cleanly.
	backRes := call(`{"action":"back","waitUntil":"load","timeoutMs":8000}`)
	if u, _ := backRes["url"].(string); strings.Contains(u, "/next") {
		t.Fatalf("expected back to leave /next, got url=%q", u)
	}
}
