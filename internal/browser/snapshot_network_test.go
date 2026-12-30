package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
)

func TestValidateSnapshotScopeMaxControlsAndNetworkFilters(t *testing.T) {
	valid := []Action{
		{Action: "snapshot", Scope: "main", MaxControls: 50, MaxTextChars: 4000},
		{Action: "snapshot", Scope: "full", MaxControls: 200},
		{Action: "click", Selector: "@e1", IncludeSnapshot: true, Scope: "main", MaxControls: 40},
		{Action: "navigate", URL: "https://example.com", IncludeSnapshot: true, Scope: "main", MaxControls: 80},
		{Action: "network", ResourceTypes: []string{"XHR", "Fetch"}, ExcludeURL: "mtop.cbu.national.exchange,.js,.css", MinBodyBytes: 128, SaveTo: ".hoxi/tmp/net.json"},
		{Action: "network", ExcludeURL: `/exchange|beacon/i`, MinBodyBytes: 64},
	}
	for _, a := range valid {
		if err := validateAction(a, true); err != nil {
			t.Errorf("expected valid action %+v, got error: %v", a, err)
		}
	}

	invalid := []Action{
		{Action: "snapshot", Scope: "sidebar"},
		{Action: "snapshot", MaxControls: 39},
		{Action: "snapshot", MaxControls: 201},
		{Action: "click", Selector: "@e1", Scope: "main"},     // without includeSnapshot
		{Action: "click", Selector: "@e1", MaxControls: 50},   // without includeSnapshot
		{Action: "network", ResourceTypes: []string{"Image"}}, // unsupported resourceType
		{Action: "network", ExcludeURL: "   "},                // whitespace-only
		{Action: "network", ExcludeURL: `/[unclosed/i`},       // invalid regex
		{Action: "network", MinBodyBytes: -1},                 // negative minBodyBytes
		{Action: "snapshot", ResourceTypes: []string{"XHR"}},  // wrong action
		{Action: "snapshot", ExcludeURL: "beacon"},            // wrong action
		{Action: "snapshot", MinBodyBytes: 10},                // wrong action
		{Action: "snapshot", SaveTo: ".hoxi/tmp/snap.json"},   // saveTo not allowed on snapshot
	}
	for _, a := range invalid {
		if err := validateAction(a, true); err == nil {
			t.Errorf("expected validation error for invalid action %+v", a)
		}
	}
	// Non-agent cannot use saveTo on network.
	if err := validateAction(Action{Action: "network", SaveTo: ".hoxi/tmp/net.json"}, false); err == nil {
		t.Fatal("expected non-agent saveTo on network to be rejected")
	}
}

func TestSnapshotDiffScopeIsolationSuppressesOutOfScopeNoise(t *testing.T) {
	sc := &scope{}

	// First capture in full scope has 3 controls (2 nav/footer + 1 main).
	fullSnap := map[string]any{
		"scope": "full",
		"controls": []any{
			map[string]any{"ref": "@e1", "selector": "nav > a:nth-of-type(1)", "tag": "a", "text": "Nav 1"},
			map[string]any{"ref": "@e2", "selector": "footer > a:nth-of-type(1)", "tag": "a", "text": "Footer 1"},
			map[string]any{"ref": "@e3", "selector": "main > button#buy", "tag": "button", "text": "Buy Now"},
		},
	}
	if diff := sc.recordAndDiffSnapshot("tab1", "https://shop.example/item", "Item", fullSnap, "full"); diff != nil {
		t.Fatalf("first full capture must not emit diff, got %+v", diff)
	}

	// Switching to scope="main" must NOT expand removed nav/footer controls into snapshotDiff!
	mainSnap1 := map[string]any{
		"scope": "main",
		"controls": []any{
			map[string]any{"ref": "@e1", "selector": "main > button#buy", "tag": "button", "text": "Buy Now"},
		},
	}
	if diff := sc.recordAndDiffSnapshot("tab1", "https://shop.example/item", "Item", mainSnap1, "main"); diff != nil {
		t.Fatalf("first main-scope capture must establish clean main baseline without out-of-scope removals, got %+v", diff)
	}

	// Subsequent main-scope capture where only out-of-scope chrome changed (not in mainSnap2) reports changed=false.
	mainSnap2 := map[string]any{
		"scope": "main",
		"controls": []any{
			map[string]any{"ref": "@e1", "selector": "main > button#buy", "tag": "button", "text": "Buy Now"},
			map[string]any{"ref": "@e99", "selector": "nav > span#ticker", "tag": "span", "text": "Changed Ticker", "outsideScope": true},
		},
	}
	diff2 := sc.recordAndDiffSnapshot("tab1", "https://shop.example/item", "Item", mainSnap2, "main")
	if diff2 == nil || diff2["changed"] != false || diff2["scope"] != "main" {
		t.Fatalf("expected unchanged main-scope diff when only out-of-scope noise changed, got %+v", diff2)
	}
	if diff2["addedControls"] != nil || diff2["removedControls"] != nil || diff2["changedControls"] != nil {
		t.Fatalf("unexpected control diffs for out-of-scope noise: %+v", diff2)
	}

	// Real in-scope main control change is detected accurately.
	mainSnap3 := map[string]any{
		"scope": "main",
		"controls": []any{
			map[string]any{"ref": "@e1", "selector": "main > button#buy", "tag": "button", "text": "Added to Cart"},
		},
	}
	diff3 := sc.recordAndDiffSnapshot("tab1", "https://shop.example/item", "Item", mainSnap3, "main")
	if diff3 == nil || diff3["changed"] != true {
		t.Fatalf("expected changed=true for real main-scope change, got %+v", diff3)
	}
	if changed, ok := diff3["changedControls"].([]map[string]any); !ok || len(changed) != 1 {
		t.Fatalf("expected 1 changed control in main scope, got %+v", diff3)
	}
}

func TestApplySnapshotOptionsToMapFiltersNoiseAndCapsControls(t *testing.T) {
	ctrls := make([]any, 0, 120)
	for i := 1; i <= 50; i++ {
		ctrls = append(ctrls, map[string]any{
			"ref":        fmt.Sprintf("@e%d", i),
			"selector":   fmt.Sprintf("nav > ul > li:nth-of-type(%d) > a", i),
			"tag":        "a",
			"text":       fmt.Sprintf("Menu %d", i),
			"inViewport": true,
		})
	}
	for i := 51; i <= 120; i++ {
		ctrls = append(ctrls, map[string]any{
			"ref":        fmt.Sprintf("@e%d", i),
			"selector":   fmt.Sprintf("main > div.card:nth-of-type(%d) > button", i),
			"tag":        "button",
			"text":       fmt.Sprintf("Product %d", i),
			"inViewport": i <= 90,
		})
	}
	snap := map[string]any{
		"text":     strings.Repeat("x", 500),
		"controls": ctrls,
	}
	applySnapshotOptionsToMap(snap, 200, "main", 50)
	gotCtrls, _ := snap["controls"].([]any)
	if len(gotCtrls) != 50 {
		t.Fatalf("expected 50 controls after main+maxControls=50, got %d", len(gotCtrls))
	}
	if snap["scope"] != "main" || snap["filteredControls"] != 50 || snap["controlsTruncated"] != true {
		t.Fatalf("unexpected snapshot metadata: scope=%v filtered=%v trunc=%v", snap["scope"], snap["filteredControls"], snap["controlsTruncated"])
	}
	for _, item := range gotCtrls {
		cm := item.(map[string]any)
		if strings.HasPrefix(cm["selector"].(string), "nav ") {
			t.Fatalf("nav control leaked into main scope: %+v", cm)
		}
	}
}

func TestNetworkMinimumUsesDecodedChunksNotTransferBytes(t *testing.T) {
	d := &diagnosticTracker{requests: make(map[network.RequestID]string)}
	for _, id := range []network.RequestID{"compressed", "tiny"} {
		d.receive(&network.EventRequestWillBeSent{RequestID: id, Type: network.ResourceTypeFetch,
			Request: &network.Request{URL: "https://example.com/" + string(id), Method: "GET"}})
		d.receive(&network.EventResponseReceived{RequestID: id, Response: &network.Response{
			Status: 200, MimeType: "application/json", EncodedDataLength: 300,
			Headers: network.Headers{"content-encoding": "gzip", "content-length": "200"},
		}})
		d.receive(&network.EventDataReceived{RequestID: id, DataLength: 32})
		if id == "compressed" {
			d.receive(&network.EventDataReceived{RequestID: id, DataLength: 65536})
		}
		d.receive(&network.EventLoadingFinished{RequestID: id, EncodedDataLength: 500})
	}
	sc := &scope{tabID: "t", diagnostics: map[string]*diagnosticTracker{"t": d}}
	for _, minBytes := range []int{128, 8192} {
		res, err := sc.performNetworkAction(context.Background(), "", Action{MinBodyBytes: minBytes})
		entries, _ := res["network"].([]NetworkEntry)
		if err != nil || len(entries) != 1 || entries[0].BodyBytes != 65568 {
			t.Errorf("minBodyBytes=%d: entries=%+v err=%v", minBytes, entries, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ws := t.TempDir()
	if _, err := sc.performNetworkAction(ctx, ws, Action{SaveTo: ".hoxi/tmp/partial.json"}); err != context.Canceled {
		t.Errorf("cancelled capture returned %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, ".hoxi/tmp/partial.json")); !os.IsNotExist(err) {
		t.Error("cancelled capture must not save a partial file")
	}
}

func TestNetworkFilterRedactionAndSaveTo(t *testing.T) {
	ws := t.TempDir()
	nowMs := time.Now().UnixMilli()
	tracker := &diagnosticTracker{}
	tracker.mu.Lock()
	tracker.netEntries = []NetworkEntry{
		{
			ID:           1,
			Method:       "GET",
			URL:          "https://detail.1688.com/offer/123.html",
			ResourceType: "Document",
			Status:       200,
			MimeType:     "text/html",
			BodyBytes:    12000,
			Time:         nowMs,
			BodyPreview:  "<html><body>offer page</body></html>",
		},
		{
			ID:           2,
			Method:       "GET",
			URL:          "https://h5api.m.1688.com/h5/mtop.cbu.national.exchange/1.0/?appKey=12574478&sign=deadbeef1234",
			ResourceType: "Fetch",
			Status:       200,
			MimeType:     "application/json",
			BodyBytes:    1500,
			Time:         nowMs,
			BodyPreview:  `{"rate":7.2}`,
		},
		{
			ID:           3,
			Method:       "GET",
			URL:          "https://h5api.m.1688.com/h5/mtop.cbu.heartbeat/1.0/",
			ResourceType: "XHR",
			Status:       200,
			MimeType:     "application/json",
			BodyBytes:    18,
			Time:         nowMs,
			BodyPreview:  `{"ok":true}`,
		},
		{
			ID:           4,
			Method:       "GET",
			URL:          "https://h5api.m.1688.com/h5/mtop.1688.shop.offerlist/1.0/?appKey=99887766&sign=secretSignValue&token=myToken123&cookie=rawCookie",
			ResourceType: "XHR",
			Status:       200,
			MimeType:     "application/json",
			BodyBytes:    2048,
			Time:         nowMs,
			BodyPreview:  `{"items":[{"id":"1001","title":"Widget"}],"appKey":"99887766","app_key":12574478,"sign":"secretSignValue","token":"tok_abc123","cookie":"_m_h5_tk=xyz","nextUrl":"https://api.1688.com/next?sign=inlineSign&appKey=inlineAppKey&token=inlineTok"}`,
		},
		{
			ID:           5,
			Method:       "POST",
			URL:          "https://login.1688.com/oauth/token?sign=authSig",
			ResourceType: "Fetch",
			Status:       200,
			MimeType:     "application/json",
			BodyBytes:    600,
			Time:         nowMs,
			BodyPreview:  `{"access_token":"super-secret-oauth-token","cookie":"session=topsecret"}`,
		},
		{
			ID:           6,
			Method:       "GET",
			URL:          "https://g.alicdn.com/assets/app.bundle.js",
			ResourceType: "Fetch",
			Status:       200,
			MimeType:     "application/javascript",
			BodyBytes:    80000,
			Time:         nowMs,
			BodyPreview:  "console.log('static')",
		},
	}
	tracker.mu.Unlock()

	sc := &scope{
		directory:   ws,
		tabID:       "tab_net",
		diagnostics: map[string]*diagnosticTracker{"tab_net": tracker},
	}

	// 1. Filter to XHR+Fetch, exclude exchange rate + static .js, require minBodyBytes >= 500, saveTo .hoxi/tmp/offers.json.
	res, err := sc.performNetworkAction(context.Background(), ws, Action{
		Action:        "network",
		ResourceTypes: []string{"XHR", "Fetch"},
		ExcludeURL:    "mtop.cbu.national.exchange,.js,.css",
		MinBodyBytes:  500,
		SaveTo:        ".hoxi/tmp/net/offers.json",
	})
	if err != nil {
		t.Fatalf("performNetworkAction saveTo failed: %v", err)
	}
	if res["ok"] != true || res["savedTo"] != ".hoxi/tmp/net/offers.json" {
		t.Fatalf("unexpected saveTo summary: %+v", res)
	}
	if res["matchedCount"] != 2 {
		t.Fatalf("expected matchedCount=2 (offerlist + oauth filtered endpoint metadata without body), got %+v", res)
	}
	summary, ok := res["entriesSummary"].([]map[string]any)
	if !ok || len(summary) != 2 {
		t.Fatalf("expected 2 entriesSummary rows, got %+v", res["entriesSummary"])
	}
	if bytesWritten, _ := res["bytes"].(int); bytesWritten <= 0 {
		t.Fatalf("expected positive bytes written, got %+v", res["bytes"])
	}

	// Inspect disk file and verify full secret redaction (NO Cookie/Token/AppKey/Sign leaks!).
	savedRaw, err := os.ReadFile(filepath.Join(ws, ".hoxi", "tmp", "net", "offers.json"))
	if err != nil {
		t.Fatalf("read saved network file: %v", err)
	}
	savedText := string(savedRaw)
	for _, forbidden := range []string{
		"99887766",
		"12574478",
		"secretSignValue",
		"myToken123",
		"tok_abc123",
		"rawCookie",
		"_m_h5_tk=xyz",
		"inlineSign",
		"inlineAppKey",
		"inlineTok",
		"super-secret-oauth-token",
		"session=topsecret",
		"authSig",
	} {
		if strings.Contains(savedText, forbidden) {
			t.Fatalf("secret %q leaked into saved network file:\n%s", forbidden, savedText)
		}
	}
	if !strings.Contains(savedText, "Widget") || !strings.Contains(savedText, "[REDACTED]") {
		t.Fatalf("expected business payload + [REDACTED] markers in saved file:\n%s", savedText)
	}

	// 2. Verify regex excludeUrl works as well.
	regexRes, err := sc.performNetworkAction(context.Background(), ws, Action{
		Action:        "network",
		ResourceTypes: []string{"XHR", "Fetch"},
		ExcludeURL:    `/exchange|heartbeat|oauth|\.js$/i`,
		MinBodyBytes:  100,
	})
	if err != nil {
		t.Fatalf("regex excludeUrl failed: %v", err)
	}
	entries := regexRes["network"].([]NetworkEntry)
	if len(entries) != 1 || entries[0].ID != 4 {
		t.Fatalf("expected only entry #4 after regex exclude, got %+v", entries)
	}

	// 3. Path traversal & symlink escape on saveTo must be rejected.
	if _, err := sc.performNetworkAction(context.Background(), ws, Action{
		Action: "network",
		SaveTo: "../escape.json",
	}); err == nil {
		t.Fatal("expected path traversal saveTo to be rejected")
	}
	if _, err := sc.performNetworkAction(context.Background(), ws, Action{
		Action: "network",
		SaveTo: "outside-tmp.json",
	}); err == nil {
		t.Fatal("expected non-.hoxi/tmp/ saveTo to be rejected")
	}
}

func TestChromeNetworkFilteredSaveAndRedaction(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("set HOXI_BROWSER_TEST=1 for Chrome network capture")
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<main>Loading</main><script>
Promise.all(['/offers?sign=queryFixture','/tiny','/beacon'].map(u=>fetch(u).then(r=>r.text())))
.then(()=>document.querySelector('main').id='loaded');</script>`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/tiny" {
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"item":"Widget","password":123456789,"accessToken":"bodyFixture","next":"/page?refresh_token=nextFixture"}`))
	}))
	defer srv.Close()
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	dir := t.TempDir()
	call := func(body string) map[string]any {
		t.Helper()
		return decodeState(t, request(t, s, dir, "ses_net", "action", body, true))
	}
	call(fmt.Sprintf(`{"action":"navigate","url":%q,"waitForSelector":"#loaded"}`, srv.URL))
	res := call(`{"action":"network","resourceTypes":["Fetch"],"excludeUrl":"beacon","minBodyBytes":64,"saveTo":".hoxi/tmp/offers.json"}`)
	raw, err := os.ReadFile(filepath.Join(dir, ".hoxi", "tmp", "offers.json"))
	if err != nil {
		t.Fatal(err)
	}
	receipt, _ := json.Marshal(res)
	if res["matchedCount"] != float64(1) || res["savedTo"] != ".hoxi/tmp/offers.json" || strings.Contains(string(receipt), "Widget") ||
		!strings.Contains(string(raw), "Widget") || !strings.Contains(string(raw), "/offers?") || !strings.Contains(string(raw), "[REDACTED]") {
		t.Fatalf("incorrect filtered receipt or dump: %s %s", receipt, raw)
	}
	for _, forbidden := range []string{"queryFixture", "bodyFixture", "nextFixture", "123456789", "/tiny", "/beacon"} {
		if strings.Contains(string(raw), forbidden) || strings.Contains(string(receipt), forbidden) {
			t.Fatalf("unfiltered field %q", forbidden)
		}
	}
}

func TestSnapshotMainScopeRealChromeNoiseReduction(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("set HOXI_BROWSER_TEST=1 to run real Chrome snapshot scope E2E test")
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "1")

	var navLinks, sidebarLinks, footerLinks, mainCards strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&navLinks, `<a href="#top-%d">TopNavItem %d</a> `, i, i)
		fmt.Fprintf(&sidebarLinks, `<a href="#side-%d">BuyerMenu %d</a><br>`, i, i)
		fmt.Fprintf(&footerLinks, `<a href="#foot-%d">FriendLink %d</a> `, i, i)
	}
	for i := 1; i <= 25; i++ {
		fmt.Fprintf(&mainCards, `<div class="offer-card"><h3>Offer Title %d</h3><button type="button" id="offer-btn-%d">Inspect Offer %d</button></div>`, i, i, i)
	}

	html := fmt.Sprintf(`<!doctype html><html><head><title>Heavy 1688 Shop</title>
	<style>
	.fixed-side { position: fixed; left: 0; top: 60px; width: 180px; height: 600px; background: #eee; }
	main { margin-left: 200px; padding: 20px; width: 900px; }
	</style></head><body>
	<header role="banner"><nav id="top-nav">%s</nav></header>
	<aside class="fixed-side left-sidebar">%s</aside>
	<main id="shop-main"><h1>Main Shop Offers</h1><input id="search-box" placeholder="Search offers"><button id="search-btn">Search</button>%s</main>
	<footer id="site-footer"><div>版权所有 © 2026 ICP备123456号 友情链接</div>%s</footer>
	</body></html>`, navLinks.String(), sidebarLinks.String(), mainCards.String(), footerLinks.String())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
	}))
	defer srv.Close()

	ws := t.TempDir()
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")

	if w := request(t, s, ws, "ses_main_scope", "action", fmt.Sprintf(`{"action":"navigate","url":%q}`, srv.URL), true); w.Code != 200 {
		t.Fatalf("navigate failed: %d %s", w.Code, w.Body.String())
	}

	wFull := request(t, s, ws, "ses_main_scope", "action", `{"action":"snapshot","scope":"full"}`, true)
	if wFull.Code != 200 {
		t.Fatalf("full snapshot failed: %d %s", wFull.Code, wFull.Body.String())
	}
	wMain := request(t, s, ws, "ses_main_scope", "action", `{"action":"snapshot","scope":"main","maxControls":50}`, true)
	if wMain.Code != 200 {
		t.Fatalf("main snapshot failed: %d %s", wMain.Code, wMain.Body.String())
	}

	var fullResp, mainResp struct {
		Snapshot struct {
			Text             string           `json:"text"`
			Scope            string           `json:"scope"`
			FilteredControls int              `json:"filteredControls"`
			Controls         []map[string]any `json:"controls"`
		} `json:"snapshot"`
	}
	if err := json.Unmarshal(wFull.Body.Bytes(), &fullResp); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(wMain.Body.Bytes(), &mainResp); err != nil {
		t.Fatal(err)
	}

	if len(fullResp.Snapshot.Controls) <= 100 {
		t.Fatalf("expected heavy page full snapshot > 100 controls, got %d", len(fullResp.Snapshot.Controls))
	}
	if len(mainResp.Snapshot.Controls) > 50 || len(mainResp.Snapshot.Controls) == 0 {
		t.Fatalf("expected main snapshot controls in 1..50, got %d", len(mainResp.Snapshot.Controls))
	}
	if len(wMain.Body.Bytes()) >= len(wFull.Body.Bytes())/2 {
		t.Fatalf("expected main snapshot payload (%d bytes) to be < 50%% of full snapshot (%d bytes)", len(wMain.Body.Bytes()), len(wFull.Body.Bytes()))
	}
	if mainResp.Snapshot.Scope != "main" || mainResp.Snapshot.FilteredControls < 80 {
		t.Fatalf("expected filtered nav/sidebar/footer controls >= 80, got scope=%q filtered=%d", mainResp.Snapshot.Scope, mainResp.Snapshot.FilteredControls)
	}
	if strings.Contains(mainResp.Snapshot.Text, "TopNavItem") || strings.Contains(mainResp.Snapshot.Text, "BuyerMenu") || strings.Contains(mainResp.Snapshot.Text, "FriendLink") {
		t.Fatalf("noise text leaked into main snapshot text:\n%s", mainResp.Snapshot.Text)
	}
	if !strings.Contains(mainResp.Snapshot.Text, "Main Shop Offers") || !strings.Contains(mainResp.Snapshot.Text, "Offer Title 1") {
		t.Fatalf("main content missing from main snapshot text:\n%s", mainResp.Snapshot.Text)
	}
}
