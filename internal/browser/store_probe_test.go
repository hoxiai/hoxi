package browser

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestStoreProbeRejectsUnsafeTargets(t *testing.T) {
	for _, raw := range []string{"http://merchant.example.org", "https://localhost/", "https://127.0.0.1/", "https://merchant.example.org:81/", "https://a@merchant.example.org/", "https://merchant.example.org/?secret=x", "https://[::1]/"} {
		if probeOrigin(raw) != "" {
			t.Fatal(raw)
		}
	}
}

func TestStoreProbeChrome(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("requires Chrome")
	}
	const origin = "https://merchant.example.org"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "https://other.example.org/", 302)
		case "/missing.png":
			http.NotFound(w, r)
		case "/visibility":
			_, _ = w.Write([]byte(`<!doctype html><link rel="icon" href="data:,">
			<div style="opacity:0"><span id="transparent">ready</span></div>
			<div style="height:0;overflow:hidden"><div id="clipped">ready</div></div>
			<div id="zero" style="width:0;height:0"></div>
			<div style="position:relative"><span id="covered">ready</span><div style="position:absolute;inset:0;background:white"></div></div>
			<div id="outside" style="position:absolute;top:2000px">ready</div>`))
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!doctype html><link rel="icon" href="data:,"><style>body{margin:0}#card{width:600px}#hint{display:none}input:focus+#hint{display:block}</style><div id="card"><input id="q"><span id="hint">ready</span></div>`))
			if r.URL.Path == "/broken" {
				_, _ = w.Write([]byte(`<img src="/missing.png">`))
			}
		}
	}))
	defer srv.Close()
	// Test-only resolver and the ephemeral fixture's public key. No public website.
	pin := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.Flag("host-resolver-rules", "MAP merchant.example.org "+srv.Listener.Addr().String()+", MAP * ~NOTFOUND"), chromedp.Flag("ignore-certificate-errors-spki-list", base64.StdEncoding.EncodeToString(pin[:])), chromedp.Flag("no-proxy-server", true))
	ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	alloc, cancel := chromedp.NewExecAllocator(ctx, opts...)
	defer cancel()
	parent, done := chromedp.NewContext(alloc)
	defer done()
	if err := chromedp.Run(parent); err != nil {
		t.Fatal(err)
	}
	allow := func(raw, title string) bool { return probeOrigin(raw) == origin }
	p := StoreProbe{StoreID: "one", Width: 390, Height: 760, URL: origin + "/", Focus: "#q", Visible: "#hint", Contains: "ready"}
	for _, width := range []int{390, 1280} {
		p.Width = width
		got, err := runStoreProbe(parent, p, allow, nil)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.DecodeConfig(bytes.NewReader(got.PNG))
		if err != nil || img.Width != width || img.Height != 760 || !got.Focused || !got.Matched || got.Overflow != max(0, 600-width) || got.Broken != 0 || got.Pending != 0 {
			t.Fatalf("%d %+v focused=%t matched=%t overflow=%d broken=%d pending=%d: %v", width, img, got.Focused, got.Matched, got.Overflow, got.Broken, got.Pending, err)
		}
	}
	p.URL = origin + "/broken"
	p.Contains = "absent"
	if got, err := runStoreProbe(parent, p, allow, nil); err != nil || got.Broken == 0 || got.Matched {
		t.Fatalf("resource or assertion missed: %v", err)
	}
	p.URL = origin + "/redirect"
	if got, err := runStoreProbe(parent, p, allow, nil); err == nil || len(got.PNG) != 0 {
		t.Fatal("redirect escaped")
	}
	p.URL, p.Focus, p.Contains = origin+"/visibility", "", ""
	for _, selector := range []string{"#transparent", "#clipped", "#zero", "#covered", "#outside"} {
		p.Visible = selector
		if got, err := runStoreProbe(parent, p, allow, nil); err != nil || got.Matched {
			t.Errorf("%s: matched=%v err=%v", p.Visible, got.Matched, err)
		}
	}
}
