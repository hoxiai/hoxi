package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

func TestBackgroundAllocatorUsesExplicitDebugPortAndAntiThrottle(t *testing.T) {
	collectArgs := func(sc *scope) []string {
		t.Helper()
		var captured []string
		opts := append(sc.allocatorOptions("/tmp/hoxi-bg-test"),
			chromedp.ExecPath("/nonexistent-chrome-binary"),
			chromedp.ModifyCmdFunc(func(cmd *exec.Cmd) {
				captured = append([]string(nil), cmd.Args...)
			}),
		)
		allocCtx, cancel := chromedp.NewExecAllocator(context.Background(), opts...)
		defer cancel()
		browserCtx, browserCancel := chromedp.NewContext(allocCtx)
		defer browserCancel()
		_ = chromedp.Run(browserCtx)
		if len(captured) == 0 {
			t.Fatal("failed to capture allocator args")
		}
		return captured
	}

	bgArgs := collectArgs(&scope{background: true, width: 1280, height: 800})
	for _, required := range []string{
		"--headless=new",
		"--disable-background-timer-throttling",
		"--disable-backgrounding-occluded-windows",
		"--disable-renderer-backgrounding",
	} {
		if !slices.Contains(bgArgs, required) {
			t.Fatalf("background mode missing %q in args: %v", required, bgArgs)
		}
	}
	if slices.Contains(bgArgs, "--remote-debugging-port=0") {
		t.Fatalf("background mode should not use port 0 (exposes AutomationControlled): %v", bgArgs)
	}
	foundPort := false
	for _, arg := range bgArgs {
		if raw, ok := strings.CutPrefix(arg, "--remote-debugging-port="); ok {
			p, err := strconv.Atoi(raw)
			if err == nil && p > 0 && p <= 65535 {
				foundPort = true
			}
		}
	}
	if !foundPort {
		t.Fatalf("background mode missing explicit non-zero --remote-debugging-port: %v", bgArgs)
	}

	winArgs := collectArgs(&scope{window: true, width: 1280, height: 800})
	for _, required := range []string{
		"--disable-background-timer-throttling",
		"--disable-backgrounding-occluded-windows",
		"--disable-renderer-backgrounding",
	} {
		if !slices.Contains(winArgs, required) {
			t.Fatalf("window mode missing anti-throttle flag %q in args: %v", required, winArgs)
		}
	}
}

func TestNormalizeHeadlessUAAndEvaluateGuards(t *testing.T) {
	rawUA := "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/133.0.6943.53 Safari/537.36"
	ua, meta, ok := normalizeHeadlessUA(rawUA, "HeadlessChrome/133.0.6943.53")
	if !ok {
		t.Fatal("expected HeadlessChrome UA to be normalized")
	}
	if strings.Contains(ua, "HeadlessChrome") || !strings.Contains(ua, "Chrome/133.0.6943.53") {
		t.Fatalf("unexpected normalized UA: %q", ua)
	}
	if meta == nil || meta.Platform != "macOS" || meta.Mobile || len(meta.Brands) < 2 {
		t.Fatalf("unexpected UA metadata: %+v", meta)
	}
	if meta.Brands[0].Version != "133" || meta.FullVersionList[0].Version != "133.0.6943.53" {
		t.Fatalf("unexpected UA metadata versions: brands=%+v full=%+v", meta.Brands, meta.FullVersionList)
	}
	for _, b := range meta.Brands {
		if strings.Contains(b.Brand, "Headless") {
			t.Fatalf("UA metadata brand leaked Headless: %+v", b)
		}
	}

	stdUA := "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.6943.53 Safari/537.36"
	if _, _, changed := normalizeHeadlessUA(stdUA, "Chrome/133.0.6943.53"); changed {
		t.Fatal("standard Chrome UA should not be rewritten")
	}

	if err := validateAction(Action{Action: "evaluate", Text: "1+1", TimeoutMs: 5000}, true); err != nil {
		t.Fatalf("expected evaluate timeoutMs=5000 valid, got %v", err)
	}
	if err := validateAction(Action{Action: "evaluate", Text: "1+1", TimeoutMs: 40000}, true); err == nil {
		t.Fatal("expected evaluate timeoutMs=40000 to be rejected")
	}

	sc := &scope{
		tabID: "tab_dlg",
		workflows: &workflowTracker{
			dialogs: map[string]PageDialog{
				"tab_dlg": {ID: "d1", Type: "alert", Message: "Confirm?"},
			},
		},
	}
	if _, err := sc.performEvaluate(context.Background(), "document.title", 0); err == nil || !strings.Contains(err.Error(), "open JavaScript alert dialog") {
		t.Fatalf("expected fast-fail dialog conflict error, got %v", err)
	}
}

func TestDefaultModeBackgroundAndSettingsPersistence(t *testing.T) {
	t.Setenv("HOXI_BROWSER_HEADLESS", "")
	cfgPath := filepath.Join(t.TempDir(), "browser-settings.json")
	if err := SaveFullSettings(cfgPath, Settings{IdleMinutes: 45, DefaultMode: DefaultModeBackground}); err != nil {
		t.Fatal(err)
	}
	loaded := LoadSettings(cfgPath)
	if loaded.IdleMinutes != 45 || loaded.DefaultMode != DefaultModeBackground {
		t.Fatalf("loaded = %+v, want 45/background", loaded)
	}
	// Legacy SaveSettings preserves saved DefaultMode.
	if err := SaveSettings(cfgPath, 20); err != nil {
		t.Fatal(err)
	}
	loaded = LoadSettings(cfgPath)
	if loaded.IdleMinutes != 20 || loaded.DefaultMode != DefaultModeBackground {
		t.Fatalf("after SaveSettings loaded = %+v, want 20/background", loaded)
	}

	s, _ := newProfileService(t)
	s.SetAgentToken("secret")
	s.SetDefaultWindowMode(true)
	if err := s.SetDefaultMode(DefaultModeBackground); err != nil {
		t.Fatal(err)
	}
	if got := s.DefaultMode(); got != DefaultModeBackground {
		t.Fatalf("DefaultMode = %q, want background", got)
	}
	dir := t.TempDir()
	// Idle state for a brand new session immediately reflects background mode.
	state := decodeState(t, request(t, s, dir, "ses_bg_default", "state", "", false))
	if state["mode"] != DefaultModeBackground {
		t.Fatalf("idle state mode = %v, want background", state["mode"])
	}
	// Acquired scope defaults to isolated background mode without opening desktop window.
	sc, err := s.acquire(context.Background(), canonicalKey(t, dir, "ses_bg_default"), true)
	if err != nil {
		t.Fatal(err)
	}
	bg, win := sc.background, sc.window
	<-sc.gate
	if !bg || win {
		t.Fatalf("new scope background=%v window=%v, want true/false", bg, win)
	}

	// HOXI_BROWSER_HEADLESS=1 still takes precedence over persisted defaultMode.
	t.Setenv("HOXI_BROWSER_HEADLESS", "1")
	if got := s.DefaultMode(); got != DefaultModeHeadless {
		t.Fatalf("DefaultMode with HOXI_BROWSER_HEADLESS=1 = %q, want headless", got)
	}
}

func TestChromePrecisionShadowIframeOcclusionPopupAndBackgroundStealth(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("set HOXI_BROWSER_TEST=1 for Chrome integration")
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "")

	mux := http.NewServeMux()
	mux.HandleFunc("/child", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html><body style="margin:0"><button id="frame-btn" onclick="window.parent.postMessage('iframe-clicked','*');this.textContent='FrameDone'">ClickInFrame</button></body>`)
	})
	mux.HandleFunc("/popup", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html><title>PopupPage</title><p>OpenedFromTargetBlank</p>`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html>
<title>Precision Fixture</title>
<style>
body { margin: 16px; font-family: sans-serif; }
#cover { position: fixed; left: 10px; top: 220px; width: 220px; height: 60px; background: rgba(0,0,0,0.6); z-index: 999; color: #fff; }
#blocked-btn { position: fixed; left: 20px; top: 230px; width: 160px; height: 40px; }
</style>
<div id="host"></div>
<iframe id="sub" src="/child" style="width:240px;height:60px;border:1px solid #ccc;display:block;margin-top:8px"></iframe>
<div id="editor" contenteditable="true" style="border:1px solid #999;padding:6px;margin-top:8px">InitialRichText</div>
<input id="secret-pwd" type="password" value="SuperSecret123">
<input id="secret-key-plain" type="text" value="sk-live1234567890abcdef">
<input id="public-query" type="text" value="visible-query">
<button id="remove-me" onclick="this.remove()">RemoveMe</button>
<button id="dlg-btn" onclick="setTimeout(()=>{ window.__dlgAns = confirm('Proceed?'); }, 20)">OpenDialog</button>
<div id="drag-box" style="width:80px;height:36px;background:#3b82f6;color:#fff;margin-top:8px;user-select:none">DragMe</div>
<div id="drop-zone" style="width:120px;height:44px;border:2px dashed #666;margin-top:8px">DropHere</div>
<a id="blank-link" href="/popup" target="_blank">OpenPopup</a>
<button id="blocked-btn" onclick="window.__blockedHit = true">BlockedButton</button>
<div id="cover">CookieBanner</div>
<div id="many-buttons" style="margin-top:24px"></div>
<div style="height:1500px"></div>
<button id="bottom-btn" onclick="window.__bottomHit = true">BottomAction</button>
<iframe id="sub-bottom" src="/child" style="width:240px;height:60px;border:1px solid #ccc;display:block;margin-top:8px"></iframe>
<script>
window.__iframeClicked = false;
window.__bottomHit = false;
window.__dragMoves = 0;
window.__dragDone = false;
window.addEventListener('message', e => { if (e.data === 'iframe-clicked') window.__iframeClicked = true; });
const many = document.getElementById('many-buttons');
for (let i = 0; i < 210; i++) {
  const b = document.createElement('button');
  b.textContent = 'Filler' + i;
  b.style.cssText = 'display:inline-block;margin:1px;font-size:10px';
  many.appendChild(b);
}
let dragging = false;
document.getElementById('drag-box').addEventListener('mousedown', () => { dragging = true; });
window.addEventListener('mousemove', () => { if (dragging) window.__dragMoves++; });
window.addEventListener('mouseup', () => { if (dragging) { dragging = false; window.__dragDone = true; } });
const host = document.getElementById('host');
const sr = host.attachShadow({ mode: 'open' });
sr.innerHTML = '<button id="shadow-btn">ShadowSave</button><span id="shadow-out"></span>';
sr.getElementById('shadow-btn').addEventListener('click', () => {
  sr.getElementById('shadow-out').textContent = 'ShadowSavedOK';
});
</script>`)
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
		return request(t, s, dir, "ses_prec", "action", body, true)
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

	// 1. Default background mode launches silently and avoids navigator.webdriver=true.
	nav := call(`{"action":"navigate","url":` + strconv.Quote(server.URL) + `}`)
	if nav["mode"] != DefaultModeBackground {
		t.Fatalf("expected background mode, got %v", nav["mode"])
	}
	wd := call(`{"action":"evaluate","text":"navigator.webdriver"}`)
	if wd["result"] != "false" {
		t.Fatalf("expected background navigator.webdriver=false, got %v", wd["result"])
	}

	// 2. Async Promise evaluate works.
	asyncRes := call(`{"action":"evaluate","text":"Promise.resolve(40 + 2)"}`)
	if asyncRes["result"] != "42" {
		t.Fatalf("expected async evaluate result 42, got %v", asyncRes["result"])
	}

	// 3. Snapshot discovers open Shadow DOM + child iframe controls, includes non-sensitive
	//    value and omits password value.
	snapResp := call(`{"action":"snapshot"}`)
	snap := snapResp["snapshot"].(map[string]any)
	controls := snap["controls"].([]any)
	findRef := func(text string) string {
		for _, item := range controls {
			cm := item.(map[string]any)
			if cm["text"] == text {
				return cm["ref"].(string)
			}
		}
		return ""
	}
	shadowRef := findRef("ShadowSave")
	frameRef := findRef("ClickInFrame")
	removeRef := findRef("RemoveMe")
	blockedRef := findRef("BlockedButton")
	popupRef := findRef("OpenPopup")
	if shadowRef == "" || frameRef == "" || removeRef == "" || blockedRef == "" || popupRef == "" {
		t.Fatalf("missing expected controls in snapshot: %+v", controls)
	}
	snapJSON, _ := json.Marshal(snap)
	if strings.Contains(string(snapJSON), "SuperSecret123") || strings.Contains(string(snapJSON), "sk-live1234567890abcdef") {
		t.Fatal("password or secret token value leaked into snapshot")
	}
	if !strings.Contains(string(snapJSON), "visible-query") {
		t.Fatal("non-sensitive input value missing from snapshot")
	}

	// 4. Click inside Shadow DOM via @eN works and waits for visible text in Shadow DOM.
	call(`{"action":"click","selector":` + strconv.Quote(shadowRef) + `}`)
	waitShadow := call(`{"action":"wait","text":"ShadowSavedOK","timeoutMs":3000}`)
	if waitShadow["matched"] != true {
		t.Fatalf("wait for shadow text failed: %+v", waitShadow)
	}

	// 5. Click inside child iframe via @eN hits the iframe button accurately.
	call(`{"action":"click","selector":` + strconv.Quote(frameRef) + `}`)
	if got := call(`{"action":"evaluate","text":"window.__iframeClicked"}`)["result"]; got != "true" {
		t.Fatalf("iframe click did not trigger postMessage: %v", got)
	}

	// 6. Contenteditable clear + type replaces text cleanly.
	call(`{"action":"type","selector":"#editor","clear":true,"text":"UpdatedRich"}`)
	if got := call(`{"action":"evaluate","text":"document.getElementById('editor').textContent.trim()"}`)["result"]; got != `"UpdatedRich"` {
		t.Fatalf("contenteditable clear+type failed: got %v", got)
	}

	// 7. Occluded element returns clear 409 diagnostic instead of clicking the overlay.
	obsResp := callRaw(`{"action":"click","selector":` + strconv.Quote(blockedRef) + `}`)
	if obsResp.Code != 409 || !strings.Contains(obsResp.Body.String(), "obscured") {
		t.Fatalf("expected 409 obscured diagnostic, got %d %s", obsResp.Code, obsResp.Body.String())
	}

	// 8. Stale @eN (element removed from DOM) returns explicit 409 stale error.
	call(`{"action":"click","selector":` + strconv.Quote(removeRef) + `}`)
	staleResp := callRaw(`{"action":"click","selector":` + strconv.Quote(removeRef) + `}`)
	if staleResp.Code != 409 || !strings.Contains(staleResp.Body.String(), "stale") {
		t.Fatalf("expected 409 stale ref error, got %d %s", staleResp.Code, staleResp.Body.String())
	}

	// 9. Annotated screenshot overlays markers, returns annotatedControls, and cleans up overlay.
	som := call(`{"action":"screenshot","annotate":true}`)
	imgRaw, _ := base64.StdEncoding.DecodeString(som["image"].(string))
	if len(imgRaw) < 1000 {
		t.Fatalf("unexpectedly small annotated screenshot: %d bytes", len(imgRaw))
	}
	if _, ok := som["annotatedControls"].([]any); !ok {
		t.Fatalf("missing annotatedControls: %+v", som)
	}
	if got := call(`{"action":"evaluate","text":"Boolean(document.getElementById('__hoxi_som_overlay'))"}`)["result"]; got != "false" {
		t.Fatalf("SoM overlay was not removed after screenshot: %v", got)
	}

	// 9b. Drag dispatches smooth mousedown -> mousemove -> mouseup sequence.
	call(`{"action":"drag","selector":"#drag-box","targetSelector":"#drop-zone"}`)
	if got := call(`{"action":"evaluate","text":"window.__dragDone && window.__dragMoves >= 3"}`)["result"]; got != "true" {
		t.Fatalf("drag did not complete smoothly: %v", got)
	}

	// 9c. Dialog handling: activeDialog surfaces and action='dialog' resolves confirm().
	call(`{"action":"click","selector":"#dlg-btn"}`)
	call(`{"action":"wait","timeoutMs":150}`)
	stWithDlg := decodeState(t, request(t, s, dir, "ses_prec", "state", "", true))
	if stWithDlg["activeDialog"] == nil {
		t.Fatalf("expected activeDialog in state, got %+v", stWithDlg)
	}
	dlgRes := call(`{"action":"dialog","accept":true}`)
	if dlgRes["handledDialog"] == nil {
		t.Fatalf("expected handledDialog in response: %+v", dlgRes)
	}
	if got := call(`{"action":"evaluate","text":"window.__dlgAns"}`)["result"]; got != "true" {
		t.Fatalf("confirm dialog did not receive accept=true: %v", got)
	}

	// 9d. Long page (>200 controls above): scrolling to bottom still yields viewport-priority
	//     refs for bottom button AND scrolled child iframe button, and clicking scrolled iframe hits accurately!
	call(`{"action":"evaluate","text":"window.__iframeClicked = false; window.scrollTo(0, document.body.scrollHeight); window.scrollY"}`)
	bottomSnap := call(`{"action":"snapshot","viewportOnly":true}`)
	bottomCtrls := bottomSnap["snapshot"].(map[string]any)["controls"].([]any)
	var bottomBtnRef, bottomFrameRef string
	for _, item := range bottomCtrls {
		cm := item.(map[string]any)
		switch cm["text"] {
		case "BottomAction":
			bottomBtnRef = cm["ref"].(string)
		case "ClickInFrame":
			bottomFrameRef = cm["ref"].(string)
		}
	}
	if bottomBtnRef == "" || bottomFrameRef == "" {
		t.Fatalf("viewport-priority snapshot after scroll missed bottom controls: bottom=%q frame=%q ctrls=%+v", bottomBtnRef, bottomFrameRef, bottomCtrls)
	}
	call(`{"action":"click","selector":` + strconv.Quote(bottomBtnRef) + `}`)
	if got := call(`{"action":"evaluate","text":"window.__bottomHit"}`)["result"]; got != "true" {
		t.Fatalf("bottom button click after scroll failed: %v", got)
	}
	call(`{"action":"click","selector":` + strconv.Quote(bottomFrameRef) + `}`)
	if got := call(`{"action":"evaluate","text":"window.__iframeClicked"}`)["result"]; got != "true" {
		t.Fatalf("scrolled child iframe click failed (scroll offset mismatch): %v", got)
	}
	call(`{"action":"evaluate","text":"window.scrollTo(0, 0); 0"}`)

	// 10. Clicking target="_blank" auto-follows the newly opened tab.
	snap2 := call(`{"action":"snapshot"}`)
	var freshPopupRef string
	for _, item := range snap2["snapshot"].(map[string]any)["controls"].([]any) {
		cm := item.(map[string]any)
		if cm["text"] == "OpenPopup" {
			freshPopupRef = cm["ref"].(string)
			break
		}
	}
	popupClick := call(`{"action":"click","selector":` + strconv.Quote(freshPopupRef) + `}`)
	if popupClick["openedTabID"] == nil || popupClick["openedTabID"] == "" {
		t.Fatalf("expected click on target=_blank to report openedTabID: %+v", popupClick)
	}
	waitPop := call(`{"action":"wait","text":"OpenedFromTargetBlank","timeoutMs":5000}`)
	if waitPop["matched"] != true {
		t.Fatalf("did not auto-follow target=_blank tab: %+v", waitPop)
	}
}
