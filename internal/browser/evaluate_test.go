package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	cdpruntime "github.com/chromedp/cdproto/runtime"

	"github.com/hoxiai/hoxi/internal/subproc"
)

func TestMatchFrameTargetAndFrameNotFoundError(t *testing.T) {
	frames := []FrameInfo{
		{
			FrameID: "F_MAIN",
			URL:     "https://work.1688.com/home/page/index.htm",
			Host:    "work.1688.com",
			IsMain:  true,
		},
		{
			FrameID: "F_AIR",
			URL:     "https://air.1688.com/app/channel-fe/index.html?tab=orders",
			Host:    "air.1688.com",
			Name:    "airFrame",
			Label:   "iframe:air.1688.com",
		},
		{
			FrameID: "F_LOCAL",
			URL:     "http://127.0.0.1:43210/child/detail.html",
			Host:    "127.0.0.1:43210",
			Label:   "iframe:127.0.0.1:43210",
		},
		{
			FrameID: "F_OFFER",
			URL:     "https://offer.1688.com/offer/manage.htm",
			Host:    "offer.1688.com",
			Label:   "iframe:offer.1688.com",
		},
	}

	cases := []struct {
		query  string
		wantID string
		wantOK bool
	}{
		{query: "F_AIR", wantID: "F_AIR", wantOK: true},
		{query: "F_MAIN", wantID: "F_MAIN", wantOK: true},
		{query: "iframe:air.1688.com", wantID: "F_AIR", wantOK: true},
		{query: "iframe:AIR.1688.COM", wantID: "F_AIR", wantOK: true},
		{query: "iframe:airFrame", wantID: "F_AIR", wantOK: true},
		{query: "iframe:127.0.0.1:43210", wantID: "F_LOCAL", wantOK: true},
		{query: "iframe:127.0.0.1", wantID: "F_LOCAL", wantOK: true},
		{query: "iframe:channel-fe", wantID: "F_AIR", wantOK: true},
		{query: "offer.1688.com", wantID: "F_OFFER", wantOK: true},
		{query: "tab=orders", wantID: "F_AIR", wantOK: true},
		// Bare substring "1688.com" prefers child frames before main frame.
		{query: "1688.com", wantID: "F_AIR", wantOK: true},
		// Explicit iframe: prefix must not fall back to the main frame.
		{query: "iframe:work.1688.com", wantOK: false},
		{query: "iframe:jinrong.1688.com", wantOK: false},
		{query: "iframe:", wantOK: false},
		{query: "", wantOK: false},
	}
	for _, tc := range cases {
		got, ok := matchFrameTarget(frames, tc.query)
		if ok != tc.wantOK || (tc.wantOK && got.FrameID != tc.wantID) {
			t.Errorf("matchFrameTarget(%q) = (%+v, %v), want (id=%q, ok=%v)", tc.query, got, ok, tc.wantID, tc.wantOK)
		}
	}

	err := frameNotFoundError{Query: "iframe:missing.1688.com", Frames: frames}
	msg := err.Error()
	if !strings.Contains(msg, "missing.1688.com") || !strings.Contains(msg, "F_AIR") || !strings.Contains(msg, "air.1688.com") {
		t.Fatalf("frameNotFoundError missing details: %s", msg)
	}
}

func TestFrameContextTrackerLifecycle(t *testing.T) {
	tr := newFrameContextTracker()
	auxDefault := []byte(`{"isDefault":true,"frameId":"F_CHILD"}`)
	auxIsolated := []byte(`{"isDefault":false,"frameId":"F_CHILD"}`)

	// Isolated worlds must not overwrite main-world context tracking.
	tr.receive(&cdpruntime.EventExecutionContextCreated{
		Context: &cdpruntime.ExecutionContextDescription{
			ID:      10,
			AuxData: auxIsolated,
		},
	})
	if id, ok := tr.mainContext(cdp.FrameID("F_CHILD")); ok || id != 0 {
		t.Fatalf("isolated world should not be tracked as main context: id=%d ok=%v", id, ok)
	}

	tr.receive(&cdpruntime.EventExecutionContextCreated{
		Context: &cdpruntime.ExecutionContextDescription{
			ID:      21,
			AuxData: auxDefault,
		},
	})
	if id, ok := tr.mainContext(cdp.FrameID("F_CHILD")); !ok || id != 21 {
		t.Fatalf("expected tracked main context 21, got id=%d ok=%v", id, ok)
	}

	// Replacing default context updates mapping cleanly.
	tr.receive(&cdpruntime.EventExecutionContextCreated{
		Context: &cdpruntime.ExecutionContextDescription{
			ID:      22,
			AuxData: auxDefault,
		},
	})
	// Destroying the old ID must not drop the newer context.
	tr.receive(&cdpruntime.EventExecutionContextDestroyed{ExecutionContextID: 21})
	if id, ok := tr.mainContext(cdp.FrameID("F_CHILD")); !ok || id != 22 {
		t.Fatalf("destroying stale context dropped active context: id=%d ok=%v", id, ok)
	}

	tr.receive(&cdpruntime.EventExecutionContextDestroyed{ExecutionContextID: 22})
	if _, ok := tr.mainContext(cdp.FrameID("F_CHILD")); ok {
		t.Fatal("destroyed context should be cleared")
	}

	tr.receive(&cdpruntime.EventExecutionContextCreated{
		Context: &cdpruntime.ExecutionContextDescription{ID: 33, AuxData: auxDefault},
	})
	tr.receive(&cdpruntime.EventExecutionContextsCleared{})
	if _, ok := tr.mainContext(cdp.FrameID("F_CHILD")); ok {
		t.Fatal("cleared contexts should empty tracker")
	}
}

func TestResolveSafeEvaluateSavePathAndWrite(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "victim.json"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Valid JSON array writes atomically and computes itemCount + bytes + preview.
	arrJSON := `[{"id":1,"title":"商品A"},{"id":2,"title":"商品B"},{"id":3,"title":"商品C"}]`
	out, err := finalizeEvaluateSaveTo(ws, ".hoxi/tmp/orders/batch-1.json", arrJSON, "https://air.1688.com/orders", "F_AIR")
	if err != nil {
		t.Fatalf("finalizeEvaluateSaveTo valid array: %v", err)
	}
	if out["ok"] != true || out["savedTo"] != ".hoxi/tmp/orders/batch-1.json" || out["bytes"] != len(arrJSON) || out["itemCount"] != 3 {
		t.Fatalf("unexpected array summary: %+v", out)
	}
	if out["frameUrl"] != "https://air.1688.com/orders" || out["frameId"] != "F_AIR" {
		t.Fatalf("missing frame metadata in summary: %+v", out)
	}
	if preview, _ := out["preview"].(string); !strings.Contains(preview, "商品A") {
		t.Fatalf("unexpected preview: %q", preview)
	}
	if _, hasRaw := out["result"]; hasRaw {
		t.Fatalf("saveTo summary must omit raw result payload: %+v", out)
	}
	rawDisk, err := os.ReadFile(filepath.Join(ws, ".hoxi", "tmp", "orders", "batch-1.json"))
	if err != nil || string(rawDisk) != arrJSON {
		t.Fatalf("disk content mismatch: %q (%v)", string(rawDisk), err)
	}

	// 2. Non-array JSON object omits itemCount and truncates long preview safely.
	longText := `{"blob":"` + strings.Repeat("中", 700) + `"}`
	outObj, err := finalizeEvaluateSaveTo(ws, "./.hoxi/tmp/detail.json", longText, "", "")
	if err != nil {
		t.Fatalf("finalizeEvaluateSaveTo valid object: %v", err)
	}
	if _, hasCount := outObj["itemCount"]; hasCount {
		t.Fatalf("non-array JSON must not emit itemCount: %+v", outObj)
	}
	if preview, _ := outObj["preview"].(string); !strings.HasSuffix(preview, "...") {
		t.Fatalf("expected truncated preview ending in ellipsis, got len=%d preview=%q", len([]rune(preview)), preview)
	}

	// 3. Reject every path escape, non-tmp target, absolute path, and directory overwrite.
	if err := os.MkdirAll(filepath.Join(ws, ".hoxi", "tmp", "existing-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	blocked := []string{
		"",
		"   ",
		".hoxi/tmp",
		".hoxi/tmp/",
		".hoxi/tmp/.",
		".hoxi/tmp/..",
		".hoxi/tmp/../settings.json",
		".hoxi/tmp/sub/../../settings.json",
		".hoxi/settings.json",
		"orders.json",
		"../escape.json",
		filepath.Join(ws, ".hoxi", "tmp", "abs.json"),
		"~/.hoxi/tmp/home.json",
		"C:/Users/test/.hoxi/tmp/win.json",
		".hoxi/tmp/bad\x00name.json",
		".hoxi/tmp/existing-dir",
	}
	for _, bad := range blocked {
		if got, err := writeEvaluateSaveFile(ws, bad, []byte("{}")); err == nil {
			t.Errorf("expected saveTo rejection for %q, got %q", bad, got)
		} else {
			var conflict actionConflictError
			if !errors.As(err, &conflict) {
				t.Errorf("expected actionConflictError for %q, got %T (%v)", bad, err, err)
			}
		}
	}

	// 4. Reject symlink traversal (subdirectory symlink) and symlink leaf overwrite.
	symSub := filepath.Join(ws, ".hoxi", "tmp", "sym-dir")
	if err := os.Symlink(outside, symSub); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := writeEvaluateSaveFile(ws, ".hoxi/tmp/sym-dir/victim.json", []byte("pwned")); err == nil {
		t.Fatal("expected symlink directory escape to be blocked")
	}

	symLeaf := filepath.Join(ws, ".hoxi", "tmp", "sym-leaf.json")
	if err := os.Symlink(filepath.Join(outside, "victim.json"), symLeaf); err != nil {
		t.Fatal(err)
	}
	if _, err := writeEvaluateSaveFile(ws, ".hoxi/tmp/sym-leaf.json", []byte("pwned")); err == nil {
		t.Fatal("expected symlink leaf overwrite to be blocked")
	}

	// Verify symlinked .hoxi/tmp root itself is blocked.
	wsSym := t.TempDir()
	if err := os.MkdirAll(filepath.Join(wsSym, ".hoxi"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(wsSym, ".hoxi", "tmp")); err != nil {
		t.Fatal(err)
	}
	if _, err := writeEvaluateSaveFile(wsSym, ".hoxi/tmp/victim.json", []byte("pwned")); err == nil {
		t.Fatal("expected symlinked .hoxi/tmp root to be blocked")
	}

	// Ensure outside file remained untouched across all symlink tests.
	if b, err := os.ReadFile(filepath.Join(outside, "victim.json")); err != nil || string(b) != "keep" {
		t.Fatalf("outside victim modified: %q (%v)", string(b), err)
	}
}

func TestBrowserActionValidationNewParams(t *testing.T) {
	valid := []Action{
		{Action: "evaluate", Text: "document.title", Frame: "iframe:air.1688.com"},
		{Action: "evaluate", Text: "JSON.stringify([1,2])", SaveTo: ".hoxi/tmp/items.json"},
		{Action: "evaluate", Text: "location.href", Frame: "offer.1688.com", SaveTo: ".hoxi/tmp/sub/url.json", TimeoutMs: 10000},
		{Action: "snapshot", MaxTextChars: 4096},
		{Action: "navigate", URL: "https://work.1688.com", WaitUntil: "networkidle", WaitForHiddenText: "正在努力加载...", WaitForSelector: ".order-list", TimeoutMs: 20000},
		{Action: "click", Selector: "@e1", IncludeSnapshot: true, WaitForHiddenText: "正在努力加载...", TimeoutMs: 8000, MaxTextChars: 2048},
		{Action: "click", Selector: "#tab-2", WaitForSelector: "[data-tab='2']"},
		{Action: "reload", WaitForHiddenText: "Loading..."},
	}
	for _, a := range valid {
		if err := validateAction(a, true); err != nil {
			t.Errorf("rejected valid action %+v: %v", a, err)
		}
	}

	invalid := []struct {
		action Action
		agent  bool
	}{
		{Action{Action: "click", Selector: "#a", Frame: "iframe:air.1688.com"}, true},
		{Action{Action: "click", Selector: "#a", SaveTo: ".hoxi/tmp/a.json"}, true},
		{Action{Action: "evaluate", Text: "1", Frame: "iframe:air.1688.com"}, false},
		{Action{Action: "snapshot", MaxTextChars: -1}, true},
		{Action{Action: "snapshot", MaxTextChars: maxSnapshotTextChars + 1}, true},
		{Action{Action: "evaluate", Text: "1", MaxTextChars: 1024}, true},
		{Action{Action: "type", Selector: "#q", Text: "hi", WaitForHiddenText: "Loading"}, true},
		{Action{Action: "type", Selector: "#q", Text: "hi", WaitForSelector: ".done"}, true},
		{Action{Action: "click", Selector: "#a", TimeoutMs: 5000}, true}, // timeoutMs without post-wait still rejected
		{Action{Action: "navigate", URL: "https://work.1688.com", WaitForHiddenText: "   "}, true},
		{Action{Action: "navigate", URL: "https://work.1688.com", WaitForSelector: strings.Repeat("a", 513)}, true},
		{Action{Action: "evaluate", Text: "1", Frame: "   "}, true},
		{Action{Action: "evaluate", Text: "1", SaveTo: "   "}, true},
		{Action{Action: "evaluate", Text: "1", Frame: strings.Repeat("a", 513)}, true},
		{Action{Action: "evaluate", Text: "1", SaveTo: strings.Repeat("a", 513)}, true},
	}
	for _, tc := range invalid {
		if err := validateAction(tc.action, tc.agent); err == nil {
			t.Errorf("accepted invalid action %+v (agent=%v)", tc.action, tc.agent)
		}
	}
}

func TestSnapshotMaxTextCharsAndShadowDOMStyleFilteringScript(t *testing.T) {
	if got := resolveSnapshotMaxTextChars(0); got != defaultSnapshotMaxTextChars {
		t.Fatalf("resolveSnapshotMaxTextChars(0) = %d", got)
	}
	if got := resolveSnapshotMaxTextChars(999999); got != maxSnapshotTextChars {
		t.Fatalf("resolveSnapshotMaxTextChars(999999) = %d", got)
	}
	if got := truncateRunes("你好世界ABCD", 4); got != "你好世界" {
		t.Fatalf("truncateRunes = %q", got)
	}

	// Host-side maxTextChars clamping must preserve controls intact.
	sm := map[string]any{
		"text":          "订单编号1234567890",
		"controls":      []any{map[string]any{"ref": "@e1", "text": "提交"}},
		"totalControls": 1,
	}
	applyMaxTextCharsToSnapshotMap(sm, 6)
	if sm["text"] != "订单编号12" || sm["textTruncated"] != true {
		t.Fatalf("unexpected clamped snapshot: %+v", sm)
	}
	if ctrls, _ := sm["controls"].([]any); len(ctrls) != 1 {
		t.Fatalf("controls must not be dropped when maxTextChars clamps text: %+v", sm)
	}

	// Always-run Node unit test executing the exact snapshotFrameJS against a
	// mocked DOM tree containing an open ShadowRoot with <style>, <script>,
	// <noscript>, <template>, hidden nodes, and visible text/controls.
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; skipping JS harness execution (real Chrome test covers full DOM)")
	}
	harness := fmt.Sprintf(`
const snapFn = %s;
function makeText(v) { return { nodeType: 3, nodeValue: v, nextSibling: null }; }
function makeEl(tag, opts = {}) {
  const el = {
    nodeType: 1,
    localName: tag.toLowerCase(),
    tagName: tag.toUpperCase(),
    id: opts.id || "",
    hidden: Boolean(opts.hidden),
    style: opts.style || {},
    attrs: opts.attrs || {},
    children: [],
    childNodes: [],
    firstChild: null,
    nextSibling: null,
    parentElement: null,
    shadowRoot: null,
    getAttribute(k) { return Object.prototype.hasOwnProperty.call(this.attrs, k) ? this.attrs[k] : null; },
    matches(sel) { return tag.toLowerCase() === "button"; },
    getClientRects() { return this.hidden ? [] : [{ left: 10, top: 10, width: 100, height: 32, right: 110, bottom: 42 }]; },
    getBoundingClientRect() { return { left: 10, top: 10, width: 100, height: 32, right: 110, bottom: 42 }; },
    get innerText() { return opts.innerText || ""; },
    get textContent() { return this.childNodes.map(c => c.nodeType === 3 ? c.nodeValue : c.textContent).join(""); },
    querySelectorAll() { return []; },
  };
  return el;
}
function append(parent, child) {
  if (parent.childNodes.length) parent.childNodes[parent.childNodes.length - 1].nextSibling = child;
  else parent.firstChild = child;
  parent.childNodes.push(child);
  if (child.nodeType === 1) {
    if (parent.nodeType === 1) child.parentElement = parent;
    parent.children.push(child);
  }
  return child;
}
const shadowRoot = {
  nodeType: 11,
  childNodes: [],
  children: [],
  firstChild: null,
  querySelectorAll() { return flat(this); },
};
function flat(root) {
  const res = [];
  for (const c of root.children || []) {
    res.push(c);
    res.push(...flat(c));
  }
  return res;
}
const st = append(shadowRoot, makeEl("style"));
append(st, makeText(":host { display: block; } @keyframes spin { from { transform: rotate(0deg); } } .icon { background: url(data:image/svg+xml;base64,AAAA); }"));
const sc = append(shadowRoot, makeEl("script"));
append(sc, makeText("window.__SECRET_SCRIPT__ = 'SHOULD_NOT_APPEAR';"));
const ns = append(shadowRoot, makeEl("noscript"));
append(ns, makeText("NOSCRIPT_NOISE"));
const tp = append(shadowRoot, makeEl("template"));
append(tp, makeText("TEMPLATE_NOISE"));
const hid = append(shadowRoot, makeEl("div", { style: { display: "none" } }));
append(hid, makeText("HIDDEN_STYLE_NOISE"));
const vis = append(shadowRoot, makeEl("div"));
append(vis, makeText("店铺名称：华南优选工厂"));
const btn = append(shadowRoot, makeEl("button", { id: "sync-btn", innerText: "立即同步" }));
append(btn, makeText("立即同步"));

const host = makeEl("x-shop-card", { id: "card-1" });
host.shadowRoot = shadowRoot;

globalThis.CSS = { escape: (s) => s };
globalThis.getComputedStyle = (el) => ({
  display: el.style?.display || "block",
  visibility: el.style?.visibility || "visible",
  opacity: "1",
  cursor: "default",
});
globalThis.window = { innerWidth: 1280, innerHeight: 800, scrollX: 0, scrollY: 0 };
globalThis.document = {
  documentElement: { clientWidth: 1280, clientHeight: 800, scrollWidth: 1280, scrollHeight: 800 },
  body: { innerText: "顶层主文档文本", scrollWidth: 1280, scrollHeight: 800 },
  activeElement: null,
  querySelectorAll() { return [host]; },
};

const full = snapFn({ maxCount: 50, startIndex: 1, maxTextChars: 32768 });
const capped = snapFn({ maxCount: 50, startIndex: 1, maxTextChars: 12 });
console.log(JSON.stringify({ full, capped }));
`, snapshotFrameJS)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := subproc.CommandContext(ctx, nodePath, "-e", harness)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node harness failed: %v\n%s", err, string(raw))
	}
	var parsed struct {
		Full struct {
			Text          string `json:"text"`
			TextTruncated bool   `json:"textTruncated"`
			Controls      []struct {
				Ref  string `json:"ref"`
				Text string `json:"text"`
			} `json:"controls"`
		} `json:"full"`
		Capped struct {
			Text          string `json:"text"`
			TextTruncated bool   `json:"textTruncated"`
			Controls      []struct {
				Ref  string `json:"ref"`
				Text string `json:"text"`
			} `json:"controls"`
		} `json:"capped"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal harness output: %v\nraw=%s", err, string(raw))
	}
	for _, forbidden := range []string{":host", "@keyframes", "data:image/svg+xml", "SHOULD_NOT_APPEAR", "NOSCRIPT_NOISE", "TEMPLATE_NOISE", "HIDDEN_STYLE_NOISE"} {
		if strings.Contains(parsed.Full.Text, forbidden) {
			t.Errorf("snapshot.text leaked Shadow DOM noise %q: %q", forbidden, parsed.Full.Text)
		}
	}
	if !strings.Contains(parsed.Full.Text, "顶层主文档文本") || !strings.Contains(parsed.Full.Text, "店铺名称：华南优选工厂") {
		t.Fatalf("snapshot.text missing expected visible text: %q", parsed.Full.Text)
	}
	if len(parsed.Full.Controls) != 1 || parsed.Full.Controls[0].Text != "立即同步" {
		t.Fatalf("expected Shadow DOM button control, got %+v", parsed.Full.Controls)
	}
	if !parsed.Capped.TextTruncated || len([]rune(parsed.Capped.Text)) > 12 {
		t.Fatalf("maxTextChars did not truncate text properly: %+v", parsed.Capped)
	}
	if len(parsed.Capped.Controls) != 1 {
		t.Fatalf("maxTextChars must not drop controls: %+v", parsed.Capped.Controls)
	}
}

func TestNetworkIdleIgnoresHeartbeatsAndLongPolling(t *testing.T) {
	// 1. URL/resource-type classifier tests.
	nonBlocking := []struct {
		typ network.ResourceType
		url string
	}{
		{network.ResourceTypeWebSocket, "wss://im.1688.com/ws"},
		{network.ResourceTypeEventSource, "https://work.1688.com/api/events"},
		{network.ResourceTypePing, "https://work.1688.com/report"},
		{network.ResourceTypeCSPViolationReport, "https://work.1688.com/csp"},
		{network.ResourceTypeMedia, "https://cdn.1688.com/video.mp4"},
		{network.ResourceTypeXHR, "https://gm.mmstat.com/g.gif?t=1"},
		{network.ResourceTypeFetch, "https://arms-retcode.aliyuncs.com/r.png"},
		{network.ResourceTypeFetch, "https://work.1688.com/api/heartbeat?ts=1"},
		{network.ResourceTypeXHR, "https://air.1688.com/v1/keep-alive"},
		{network.ResourceTypeFetch, "https://air.1688.com/log/beacon.gif"},
	}
	for _, tc := range nonBlocking {
		if !isNonBlockingNetworkIdleRequest(tc.typ, tc.url) {
			t.Errorf("expected non-blocking idle classification for (%s, %q)", tc.typ, tc.url)
		}
	}
	blocking := []struct {
		typ network.ResourceType
		url string
	}{
		{network.ResourceTypeDocument, "https://work.1688.com/home/page/index.htm"},
		{network.ResourceTypeXHR, "https://air.1688.com/api/v1/orders/list"},
		{network.ResourceTypeFetch, "https://offer.1688.com/offer/query.json"},
		{network.ResourceTypeScript, "https://g.alicdn.com/app/bundle.js"},
	}
	for _, tc := range blocking {
		if isNonBlockingNetworkIdleRequest(tc.typ, tc.url) {
			t.Errorf("expected blocking idle classification for (%s, %q)", tc.typ, tc.url)
		}
	}

	// 2. Tracker state transitions: ignored requests never block or reset quiet window.
	tr := &navigationTracker{longPollThreshold: 40 * time.Millisecond}
	tr.mu.Lock()
	tr.domLoaded = true
	tr.lastActivity = time.Now().Add(-1 * time.Second)
	tr.mu.Unlock()

	tr.receive(&network.EventRequestWillBeSent{
		RequestID: "req_beacon",
		Type:      network.ResourceTypeFetch,
		Request:   &network.Request{URL: "https://gm.mmstat.com/aplus.gif"},
	})
	tr.receive(&network.EventResponseReceived{
		RequestID: "req_beacon",
		Type:      network.ResourceTypeFetch,
		Response:  &network.Response{Status: 200},
	})
	tr.receive(&network.EventLoadingFinished{RequestID: "req_beacon"})
	if !tr.isNetworkIdle(500 * time.Millisecond) {
		t.Fatal("ignored telemetry request must not disturb networkidle")
	}

	// 3. Streaming SSE response is immediately evicted from blocking set.
	tr.receive(&network.EventRequestWillBeSent{
		RequestID: "req_sse",
		Type:      network.ResourceTypeFetch,
		Request:   &network.Request{URL: "https://air.1688.com/api/orders/stream"},
	})
	if tr.isNetworkIdle(10 * time.Millisecond) {
		t.Fatal("active API fetch should block networkidle before response headers arrive")
	}
	tr.receive(&network.EventResponseReceived{
		RequestID: "req_sse",
		Type:      network.ResourceTypeFetch,
		Response:  &network.Response{Status: 200, MimeType: "text/event-stream"},
	})
	tr.mu.Lock()
	tr.lastActivity = time.Now().Add(-1 * time.Second)
	tr.mu.Unlock()
	if !tr.isNetworkIdle(100 * time.Millisecond) {
		t.Fatal("text/event-stream response must be excluded from networkidle")
	}

	// 4. Long-polling XHR open past longPollThreshold stops blocking networkidle.
	tr.receive(&network.EventRequestWillBeSent{
		RequestID: "req_longpoll",
		Type:      network.ResourceTypeXHR,
		Request:   &network.Request{URL: "https://air.1688.com/api/messages/pull"},
	})
	if tr.isNetworkIdle(10 * time.Millisecond) {
		t.Fatal("fresh XHR must block networkidle")
	}
	time.Sleep(60 * time.Millisecond)
	if !tr.isNetworkIdle(20 * time.Millisecond) {
		t.Fatal("long-polling XHR open past longPollThreshold should stop blocking networkidle")
	}
}

func TestChromeEvaluateCrossOriginIframeAndSaveTo(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") == "" {
		t.Skip("set HOXI_BROWSER_TEST=1 to run real Chrome integration tests")
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "1")
	t.Setenv("HOXI_HOME", t.TempDir())

	// Separate port => genuinely cross-origin iframe!
	childSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><body>
			<div id="child-title">1688 子帧订单列表</div>
			<script>
				window.__CHILD_ORDERS__ = [
					{ id: "ORD-1001", amount: 199 },
					{ id: "ORD-1002", amount: 349 }
				];
			</script>
		</body></html>`))
	}))
	defer childSrv.Close()

	childURL, err := url.Parse(childSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	// Use localhost vs 127.0.0.1 so Chromium runs the child iframe in a genuine
	// cross-site out-of-process iframe (OOPIF), exercising OOPIF attach/detach
	// without closing the live iframe target across repeated evaluations.
	childHostPort := "localhost:" + childURL.Port()
	childOOPIFBase := "http://" + childHostPort

	parentSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><body>
			<h1>Work Shell</h1>
			<iframe id="biz-frame" name="bizFrame" src="%s/orders?tab=pending" width="600" height="300"></iframe>
		</body></html>`, childOOPIFBase)
	}))
	defer parentSrv.Close()

	ws := t.TempDir()
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")

	act := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		return request(t, s, ws, "ses_iframe_eval", "action", body, true)
	}
	mustJSONMap := func(body string) map[string]any {
		t.Helper()
		w := act(body)
		if w.Code != http.StatusOK {
			t.Fatalf("action %s failed (%d): %s", body, w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	mustJSONMap(fmt.Sprintf(`{"action":"navigate","url":%q,"waitUntil":"load"}`, parentSrv.URL))

	// 1. Evaluate by snapshot-style "iframe:<host:port>" label reaches cross-origin child frame & main-world globals.
	res1 := mustJSONMap(fmt.Sprintf(`{"action":"evaluate","frame":%q,"text":"({text: document.getElementById('child-title').textContent, count: window.__CHILD_ORDERS__.length})"}`, "iframe:"+childHostPort))
	if gotURL, _ := res1["frameUrl"].(string); !strings.Contains(gotURL, "/orders?tab=pending") {
		t.Fatalf("expected child frameUrl, got %+v", res1)
	}
	if gotResult, _ := res1["result"].(string); !strings.Contains(gotResult, "1688 子帧订单列表") || !strings.Contains(gotResult, `"count":2`) {
		t.Fatalf("unexpected child evaluate result: %+v", res1)
	}
	childFrameID, _ := res1["frameId"].(string)
	if childFrameID == "" {
		t.Fatalf("expected frameId in evaluate response: %+v", res1)
	}

	// 2a. Evaluate by exact frameId + saveTo with raw JS array writes clean JSON array.
	res2a := mustJSONMap(fmt.Sprintf(`{"action":"evaluate","frame":%q,"text":"window.__CHILD_ORDERS__","saveTo":".hoxi/tmp/orders-raw.json"}`, childFrameID))
	if res2a["ok"] != true || res2a["savedTo"] != ".hoxi/tmp/orders-raw.json" || res2a["itemCount"] != float64(2) {
		t.Fatalf("unexpected saveTo raw array response: %+v", res2a)
	}
	if _, hasResult := res2a["result"]; hasResult {
		t.Fatalf("saveTo evaluate response must not inline raw result: %+v", res2a)
	}
	savedRawA, err := os.ReadFile(filepath.Join(ws, ".hoxi", "tmp", "orders-raw.json"))
	if err != nil || !strings.HasPrefix(strings.TrimSpace(string(savedRawA)), "[") || !strings.Contains(string(savedRawA), "ORD-1002") {
		t.Fatalf("saved raw array file invalid: %q (%v)", string(savedRawA), err)
	}

	// 2b. Evaluate with pre-stringified JSON.stringify(...) + saveTo also writes unescaped JSON array.
	res2 := mustJSONMap(fmt.Sprintf(`{"action":"evaluate","frame":%q,"text":"JSON.stringify(window.__CHILD_ORDERS__)","saveTo":".hoxi/tmp/orders.json"}`, childFrameID))
	if res2["ok"] != true || res2["savedTo"] != ".hoxi/tmp/orders.json" || res2["itemCount"] != float64(2) {
		t.Fatalf("unexpected saveTo stringified array response: %+v", res2)
	}
	savedRaw, err := os.ReadFile(filepath.Join(ws, ".hoxi", "tmp", "orders.json"))
	if err != nil || !strings.HasPrefix(strings.TrimSpace(string(savedRaw)), "[") || !strings.Contains(string(savedRaw), "ORD-1002") {
		t.Fatalf("saved file missing orders array: %q (%v)", string(savedRaw), err)
	}

	// 3. Missing frame returns HTTP 409 with error + available frames list.
	missW := act(`{"action":"evaluate","frame":"iframe:nonexistent.1688.com","text":"document.title"}`)
	if missW.Code != http.StatusConflict {
		t.Fatalf("expected 409 on missing frame, got %d: %s", missW.Code, missW.Body.String())
	}
	var missBody struct {
		Error  string      `json:"error"`
		Frames []FrameInfo `json:"frames"`
	}
	if err := json.Unmarshal(missW.Body.Bytes(), &missBody); err != nil {
		t.Fatal(err)
	}
	if len(missBody.Frames) < 2 || !strings.Contains(missBody.Error, "nonexistent.1688.com") {
		t.Fatalf("expected live frames list in 409 body, got %+v", missBody)
	}

	// 4. saveTo escape is blocked with 409.
	if badSaveW := act(`{"action":"evaluate","text":"'x'","saveTo":"../escape.json"}`); badSaveW.Code != http.StatusConflict {
		t.Fatalf("expected 409 for traversal saveTo, got %d: %s", badSaveW.Code, badSaveW.Body.String())
	}

	// 5. Manual mode still blocks evaluate(frame=...) with 403.
	if ctrlW := request(t, s, ws, "ses_iframe_eval", "action", `{"action":"control","manual":true}`, false); ctrlW.Code != http.StatusOK {
		t.Fatalf("enable manual failed: %d %s", ctrlW.Code, ctrlW.Body.String())
	}
	if blockedW := act(fmt.Sprintf(`{"action":"evaluate","frame":%q,"text":"document.title"}`, childFrameID)); blockedW.Code != http.StatusForbidden {
		t.Fatalf("manual mode must block evaluate(frame=...), got %d: %s", blockedW.Code, blockedW.Body.String())
	}
}

func TestChromeSnapshotShadowDOMAndPostActionWaits(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") == "" {
		t.Skip("set HOXI_BROWSER_TEST=1 to run real Chrome integration tests")
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "1")
	t.Setenv("HOXI_HOME", t.TempDir())

	pageHTML := `<!doctype html><html><body>
		<div id="shadow-host"></div>
		<div id="loader">正在努力加载...</div>
		<div id="content"></div>
		<button id="switch-tab" type="button">切换商品Tab</button>
		<script>
			const host = document.getElementById('shadow-host');
			const sr = host.attachShadow({ mode: 'open' });
			sr.innerHTML = '<style>:host { color: red; } @keyframes pulse { 0% { opacity: 0; } } /* 正在努力加载... */</style>' +
				'<script>var secretCssNoise = "SCRIPT_IN_SHADOW";<\/script>' +
				'<noscript>NOSCRIPT_IN_SHADOW</noscript>' +
				'<template>TEMPLATE_IN_SHADOW</template>' +
				'<p>真实商品卡片文本</p><button id="shadow-btn" type="button">编辑商品</button>';

			setTimeout(() => {
				document.getElementById('loader').style.display = 'none';
				document.getElementById('content').innerHTML = '<div class="ready-banner">首屏数据已加载</div>';
			}, 250);

			document.getElementById('switch-tab').addEventListener('click', () => {
				document.getElementById('loader').style.display = 'block';
				document.getElementById('content').innerHTML = '';
				setTimeout(() => {
					document.getElementById('loader').style.display = 'none';
					document.getElementById('content').innerHTML = '<div class="tab2-ready">Tab2商品详情完成</div>';
				}, 250);
			});
		</script>
	</body></html>`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(pageHTML))
	}))
	defer srv.Close()

	ws := t.TempDir()
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")

	mustAct := func(body string) map[string]any {
		t.Helper()
		w := request(t, s, ws, "ses_shadow_wait", "action", body, true)
		if w.Code != http.StatusOK {
			t.Fatalf("action %s failed (%d): %s", body, w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 1. navigate with waitForHiddenText + waitForSelector waits for skeleton to clear
	//    (and is NOT tricked by the matching comment inside ShadowRoot <style>).
	mustAct(fmt.Sprintf(`{"action":"navigate","url":%q,"waitUntil":"load","waitForHiddenText":"正在努力加载...","waitForSelector":".ready-banner","timeoutMs":8000}`, srv.URL))

	// 2. snapshot strips ShadowRoot <style>/<script>/<noscript>/<template> while keeping visible text & controls.
	snapRes := mustAct(`{"action":"snapshot"}`)
	snap := snapRes["snapshot"].(map[string]any)
	snapText, _ := snap["text"].(string)
	for _, noise := range []string{":host", "@keyframes", "SCRIPT_IN_SHADOW", "NOSCRIPT_IN_SHADOW", "TEMPLATE_IN_SHADOW"} {
		if strings.Contains(snapText, noise) {
			t.Fatalf("snapshot.text leaked %q: %q", noise, snapText)
		}
	}
	if !strings.Contains(snapText, "真实商品卡片文本") || !strings.Contains(snapText, "首屏数据已加载") {
		t.Fatalf("snapshot.text missing expected visible text: %q", snapText)
	}

	// 3. snapshot with small maxTextChars trims text without losing controls.
	smallRes := mustAct(`{"action":"snapshot","maxTextChars":16}`)
	smallSnap := smallRes["snapshot"].(map[string]any)
	if len([]rune(smallSnap["text"].(string))) > 16 || smallSnap["textTruncated"] != true {
		t.Fatalf("maxTextChars failed: %+v", smallSnap)
	}
	if ctrls, _ := smallSnap["controls"].([]any); len(ctrls) < 2 {
		t.Fatalf("maxTextChars dropped controls: %+v", ctrls)
	}

	// 4. click with includeSnapshot + waitForHiddenText + waitForSelector returns post-skeleton snapshot in one call.
	clickRes := mustAct(`{"action":"click","selector":"#switch-tab","includeSnapshot":true,"waitForHiddenText":"正在努力加载...","waitForSelector":".tab2-ready","timeoutMs":8000}`)
	clickSnap := clickRes["snapshot"].(map[string]any)
	if txt, _ := clickSnap["text"].(string); !strings.Contains(txt, "Tab2商品详情完成") {
		t.Fatalf("click post-wait snapshot returned before skeleton cleared: %q", txt)
	}
}
