package browser

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// StoreProbe is declarative. No caller-supplied script, cookie export, click,
// arbitrary CDP method or reuse of a user's currently selected tab.
type StoreProbe struct {
	URL, StoreID             string
	Width, Height            int
	Focus, Visible, Contains string
}

type StoreObservation struct {
	PNG                                  []byte
	Overflow, Resources, Broken, Pending int
	Focused, Matched                     bool
}

func probeOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || strings.ContainsAny(raw, "\\\r\n\t") || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	host, _, ok := validatePublicSubresourceURL(u)
	if !ok || strings.HasSuffix(host, ".") || !strings.EqualFold(u.Host, host) {
		return ""
	}
	return "https://" + host
}

func (p StoreProbe) Valid() bool {
	return p.StoreID != "" && probeOrigin(p.URL) != "" && p.Width >= 240 && p.Height >= 240 && p.Width <= 2560 && p.Height <= 2560 && p.Height*p.Width <= 4000000 && len(p.Focus) <= 256 && len(p.Visible) <= 256 && len(p.Contains) <= 256 && (p.Visible != "" || p.Contains == "")
}

type probeMonitor struct {
	mu            sync.Mutex
	pending       map[network.RequestID]bool
	total, failed int
	blocked       bool
}

func (m *probeMonitor) watch(tab context.Context, origin string) {
	chromedp.ListenTarget(tab, func(event any) {
		m.mu.Lock()
		defer m.mu.Unlock()
		switch ev := event.(type) {
		case *fetch.EventRequestPaused:
			allowed := false
			if ev.Request != nil && ev.Request.Method == "GET" {
				u, err := url.Parse(ev.Request.URL)
				if err == nil {
					u.RawQuery = ""
					allowed = probeOrigin(u.String()) == origin
				}
			}
			if !allowed && ev.ResourceType == network.ResourceTypeDocument {
				m.blocked = true
			}
			go func() {
				op, cancel := context.WithTimeout(tab, 5*time.Second)
				defer cancel()
				if !allowed {
					_ = chromedp.Run(op, fetch.FailRequest(ev.RequestID, network.ErrorReasonBlockedByClient))
					return
				}
				_ = chromedp.Run(op, fetch.ContinueRequest(ev.RequestID))
			}()
		case *network.EventRequestWillBeSent:
			if ev.Request != nil && strings.HasPrefix(ev.Request.URL, "http") {
				m.pending[ev.RequestID] = true
				m.total++
			}
		case *network.EventResponseReceived:
			if ev.Response != nil && ev.Response.Status >= 400 {
				m.failed++
			}
		case *network.EventLoadingFailed:
			m.failed++
			delete(m.pending, ev.RequestID)
		case *network.EventLoadingFinished:
			delete(m.pending, ev.RequestID)
		case *page.EventJavascriptDialogOpening:
			m.blocked = true
			go func() { _ = chromedp.Run(tab, page.HandleJavaScriptDialog(false)) }()
		}
	})
}

// ProbeStore uses the exact store environment and an ephemeral, cookie-free
// browser context. Disposing it also closes child targets on abort.
func (s *Service) ProbeStore(ctx context.Context, session, directory string, p StoreProbe, allow func(string, string) bool) (StoreObservation, error) {
	var out StoreObservation
	denied := errors.New("store probe unavailable or outside authorized origin")
	if !p.Valid() || allow == nil || !allow(p.URL, "") {
		return out, denied
	}
	key, err := s.resolveStoreScopeKey(session, directory)
	if err != nil {
		return out, err
	}
	sc, err := s.acquire(ctx, key, true)
	if err != nil || sc == nil {
		return out, denied
	}
	defer func() { <-sc.gate }()
	if sc.manualReason() != "" || sc.extension != nil || sc.linkOnly {
		return out, denied
	}
	sc.lastUsed = s.now()
	if err = sc.start(ctx); err != nil {
		return out, err
	}
	if sc.manualReason() != "" || sc.env.StoreID != p.StoreID || sc.browser == nil || !allow(p.URL, "") {
		return out, denied
	}
	parent, stop := sc.browserOpCtx(ctx)
	defer stop()
	return runStoreProbe(parent, p, allow, sc.emulationActions())
}

func runStoreProbe(parent context.Context, p StoreProbe, allow func(string, string) bool, emulate []chromedp.Action) (StoreObservation, error) {
	var out StoreObservation
	denied := errors.New("probe incomplete or outside authorized origin")
	// As in the headless pool, recent Chrome requires a new window for
	// the first target of a newly allocated browser context.
	browser := chromedp.FromContext(parent).Browser
	exec := cdp.WithExecutor(parent, browser)
	bc, err := target.CreateBrowserContext().WithDisposeOnDetach(true).Do(exec)
	if err != nil {
		return out, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(exec), 3*time.Second)
		defer cancel()
		_ = target.DisposeBrowserContext(bc).Do(cleanup)
	}()
	id, err := target.CreateTarget("about:blank").WithBrowserContextID(bc).WithNewWindow(true).Do(exec)
	if err != nil {
		return out, err
	}
	tab, closeTab := chromedp.NewContext(parent, chromedp.WithTargetID(id))
	defer closeTab()
	if err := chromedp.Run(tab, emulate...); err != nil {
		return out, err
	}
	mon := probeMonitor{pending: map[network.RequestID]bool{}}
	origin := probeOrigin(p.URL)
	mon.watch(tab, origin)
	if err := chromedp.Run(tab, network.Enable(), network.SetBypassServiceWorker(true), fetch.Enable(),
		emulation.SetDeviceMetricsOverride(int64(p.Width), int64(p.Height), 1, false), chromedp.Navigate(p.URL)); err != nil {
		return out, err
	}
	check := func() bool {
		var loc, title string
		return chromedp.Run(tab, chromedp.Location(&loc), chromedp.Title(&title)) == nil && probeOrigin(loc) == origin && allow(loc, title)
	}
	if !check() {
		return out, denied
	}
	args, _ := json.Marshal([]string{origin, p.Focus, p.Visible, p.Contains})
	expr := `(([origin,focus,visible,text])=>{
  if(location.origin!==origin||document.readyState!=='complete')return null;
  const f=focus&&document.querySelector(focus); if(f)f.focus();
  const v=visible&&document.querySelector(visible);
  // Check the captured viewport without scrolling the assertion into view.
  const shown=!!v&&((el,opts)=>{
    if(el.checkVisibility&&!el.checkVisibility({checkOpacity:true,checkVisibilityCSS:true}))return false;
    const rect=el.getBoundingClientRect();
    if(rect.bottom<=0||rect.right<=0||rect.top>=innerHeight||rect.left>=innerWidth)return false;
    return (()=>{` + elementActionabilityJS + `})().status==='ok';
  })(v,{checkOcclusion:true});
  return {width:innerWidth,height:innerHeight,focused:!!f&&document.activeElement===f,matched:shown&&(!text||(v.innerText||'').includes(text)),
   overflow:Math.max(0,document.documentElement.scrollWidth-document.documentElement.clientWidth),
   broken:Array.from(document.images).filter(i=>i.complete&&i.currentSrc&&!i.naturalWidth).length,
   pending:Array.from(document.images).filter(i=>!i.complete).length}
 })(` + string(args) + `)`
	var v struct {
		Width, Height, Overflow, Broken, Pending int
		Focused, Matched                         bool
	}
	var png []byte
	if err := chromedp.Run(tab, chromedp.Evaluate(expr, &v), chromedp.CaptureScreenshot(&png)); err != nil {
		return out, err
	}
	if !check() || v.Width != p.Width || v.Height != p.Height || len(png) == 0 || len(png) > 12<<20 {
		return out, denied
	}
	mon.mu.Lock()
	defer mon.mu.Unlock()
	if mon.blocked || mon.total == 0 {
		return out, denied
	}
	return StoreObservation{PNG: png, Overflow: v.Overflow, Focused: v.Focused, Matched: v.Matched, Resources: mon.total, Broken: max(mon.failed, v.Broken), Pending: len(mon.pending) + v.Pending}, nil
}
