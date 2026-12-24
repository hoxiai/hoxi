package browser

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"

	"github.com/hoxiai/hoxi/internal/reclaim"
)

// headlessPool shares a single headless Chrome process across isolated
// temporary scopes via CDP Target.createBrowserContext, reducing per-scope
// memory from ~1 GB to ~30 MB and cold-start latency from ~1.5s to ~40ms while
// keeping cookies, storage, tabs, and downloads strictly isolated per scope.
type headlessPool struct {
	mu              sync.Mutex
	allocatorCancel context.CancelFunc
	browser         context.Context
	browserCancel   context.CancelFunc
	profile         string
	executable      string
	ledger          *reclaim.Ledger
	ledgerID        string
	refs            int

	listenersMu sync.Mutex
	targetCBs   map[cdp.BrowserContextID]func(any)
	downloadCBs map[cdp.BrowserContextID]func(any)
}

func newHeadlessPool() *headlessPool {
	return &headlessPool{
		targetCBs:   make(map[cdp.BrowserContextID]func(any)),
		downloadCBs: make(map[cdp.BrowserContextID]func(any)),
	}
}

func (sc *scope) canUseHeadlessPool() bool {
	if sc == nil || sc.service == nil || sc.service.headlessPool == nil {
		return false
	}
	if sc.window || sc.background || sc.isPreviewScope() {
		return false
	}
	if sc.previewProxy != nil || sc.proxyBridge != nil {
		return false
	}
	if strings.TrimSpace(sc.env.Timezone) != "" || strings.TrimSpace(sc.env.Locale) != "" {
		return false
	}
	return true
}

func (p *headlessPool) dispatchEvent(raw any) {
	p.listenersMu.Lock()
	var cbs []func(any)
	switch ev := raw.(type) {
	case *target.EventTargetCreated:
		if ev != nil && ev.TargetInfo != nil && ev.TargetInfo.BrowserContextID != "" {
			if fn := p.targetCBs[ev.TargetInfo.BrowserContextID]; fn != nil {
				cbs = append(cbs, fn)
			}
		}
	case *cdpbrowser.EventDownloadWillBegin, *cdpbrowser.EventDownloadProgress:
		for _, fn := range p.downloadCBs {
			if fn != nil {
				cbs = append(cbs, fn)
			}
		}
	}
	p.listenersMu.Unlock()
	for _, fn := range cbs {
		fn(raw)
	}
}

func (p *headlessPool) registerTargetListener(bcID cdp.BrowserContextID, fn func(any)) {
	if bcID == "" || fn == nil {
		return
	}
	p.listenersMu.Lock()
	p.targetCBs[bcID] = fn
	p.listenersMu.Unlock()
}

func (p *headlessPool) registerDownloadListener(bcID cdp.BrowserContextID, fn func(any)) {
	if bcID == "" || fn == nil {
		return
	}
	p.listenersMu.Lock()
	p.downloadCBs[bcID] = fn
	p.listenersMu.Unlock()
}

var errPoolEngineChanged = errors.New("temporary browser pool is running a different engine")

func (p *headlessPool) ensureHostLocked(ctx context.Context, ledger *reclaim.Ledger, path string) error {
	if p.browser != nil && p.browser.Err() == nil {
		// Keep existing conversations alive. New ones use a dedicated temporary
		// process until the old pool drains, never the wrong executable.
		if p.executable != path {
			return errPoolEngineChanged
		}
		return nil
	}
	p.shutdownHostLocked()

	profile, ledgerID, err := ledger.MkdirTemp("browser-profile", "hoxi-browser-profile-")
	if err != nil {
		return err
	}
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts,
		chromedp.UserDataDir(profile),
		chromedp.WindowSize(1280, 800),
		chromedp.Flag("disable-back-forward-cache", true),
		chromedp.Flag("disable-background-timer-throttling", true),
		chromedp.Flag("disable-backgrounding-occluded-windows", true),
		chromedp.Flag("disable-renderer-backgrounding", true),
		chromedp.Flag("disk-cache-size", strconv.Itoa(diskCacheBytes)),
	)
	opts = append(opts, chromedp.ExecPath(path))
	alloc, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	browserCtx, browserCancel := chromedp.NewContext(alloc)

	done := make(chan error, 1)
	go func() {
		done <- chromedp.Run(browserCtx)
	}()
	select {
	case err = <-done:
	case <-ctx.Done():
		browserCancel()
		allocCancel()
		<-done
		if os.RemoveAll(profile) == nil {
			ledger.Forget(ledgerID)
		}
		return ctx.Err()
	}
	if err != nil {
		browserCancel()
		allocCancel()
		if os.RemoveAll(profile) == nil {
			ledger.Forget(ledgerID)
		}
		return err
	}
	if proc := chromedp.FromContext(browserCtx).Browser.Process(); proc != nil {
		ledger.AttachProcess(ledgerID, proc.Pid, "--user-data-dir="+profile)
	}
	chromedp.ListenBrowser(browserCtx, p.dispatchEvent)
	p.allocatorCancel = allocCancel
	p.browser = browserCtx
	p.browserCancel = browserCancel
	p.profile = profile
	p.executable = path
	p.ledger = ledger
	p.ledgerID = ledgerID
	return nil
}

func (p *headlessPool) acquire(ctx context.Context, ledger *reclaim.Ledger, path string) (context.Context, cdp.BrowserContextID, target.ID, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if err := p.ensureHostLocked(ctx, ledger, path); err != nil {
		return nil, "", "", "", err
	}
	opCtx, cancel := context.WithTimeout(p.browser, 15*time.Second)
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	defer cancel()

	execCtx := cdp.WithExecutor(opCtx, chromedp.FromContext(p.browser).Browser)
	bcID, err := target.CreateBrowserContext().WithDisposeOnDetach(true).Do(execCtx)
	if err != nil {
		// Host may have died unexpectedly; restart once if no other scopes rely on it.
		if p.refs == 0 {
			p.shutdownHostLocked()
			if err2 := p.ensureHostLocked(ctx, ledger, path); err2 != nil {
				return nil, "", "", "", err2
			}
			opCtx2, cancel2 := context.WithTimeout(p.browser, 15*time.Second)
			stop2 := context.AfterFunc(ctx, cancel2)
			defer stop2()
			defer cancel2()
			execCtx = cdp.WithExecutor(opCtx2, chromedp.FromContext(p.browser).Browser)
			bcID, err = target.CreateBrowserContext().WithDisposeOnDetach(true).Do(execCtx)
		}
		if err != nil {
			return nil, "", "", "", err
		}
	}
	tabID, err := target.CreateTarget("about:blank").WithBrowserContextID(bcID).WithNewWindow(true).Do(execCtx)
	if err != nil {
		_ = target.DisposeBrowserContext(bcID).Do(execCtx)
		if p.refs == 0 {
			p.shutdownHostLocked()
		}
		return nil, "", "", "", err
	}
	p.refs++
	return p.browser, bcID, tabID, p.profile, nil
}

func (p *headlessPool) release(bcID cdp.BrowserContextID) {
	if bcID == "" {
		return
	}
	p.listenersMu.Lock()
	delete(p.targetCBs, bcID)
	delete(p.downloadCBs, bcID)
	p.listenersMu.Unlock()

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.browser != nil && p.browser.Err() == nil {
		dispCtx, cancel := context.WithTimeout(p.browser, 3*time.Second)
		if c := chromedp.FromContext(p.browser); c != nil && c.Browser != nil {
			_ = target.DisposeBrowserContext(bcID).Do(cdp.WithExecutor(dispCtx, c.Browser))
		}
		cancel()
	}
	if p.refs > 0 {
		p.refs--
	}
	if p.refs == 0 {
		p.shutdownHostLocked()
	}
}

func (p *headlessPool) shutdownHostLocked() {
	if p.browser != nil && p.browser.Err() == nil {
		if c := chromedp.FromContext(p.browser); c != nil && c.Browser != nil {
			graceCtx, cancel := context.WithTimeout(p.browser, browserGracefulCloseTimeout)
			_ = chromedp.Cancel(graceCtx)
			cancel()
		}
	}
	if p.browserCancel != nil {
		p.browserCancel()
		p.browserCancel = nil
	}
	if p.allocatorCancel != nil {
		p.allocatorCancel()
		p.allocatorCancel = nil
	}
	p.browser = nil
	if p.profile != "" {
		if os.RemoveAll(p.profile) == nil {
			p.ledger.Forget(p.ledgerID)
			p.ledgerID = ""
		}
		p.profile = ""
	}
}

func (p *headlessPool) close() {
	p.listenersMu.Lock()
	clear(p.targetCBs)
	clear(p.downloadCBs)
	p.listenersMu.Unlock()

	p.mu.Lock()
	defer p.mu.Unlock()
	p.refs = 0
	p.shutdownHostLocked()
}

func (sc *scope) startPooled(ctx context.Context) error {
	pool := sc.service.headlessPool
	browserCtx, bcID, tabID, profile, err := pool.acquire(ctx, sc.ledger, sc.engine.path)
	if err != nil {
		return err
	}
	sc.browser = browserCtx
	sc.pooled = true
	sc.browserContextID = bcID
	sc.profile = profile
	sc.persistentProfile = false

	tabCtx, tabCancel := chromedp.NewContext(browserCtx, chromedp.WithTargetID(tabID))
	done := make(chan error, 1)
	go func() {
		initActions := append([]chromedp.Action{sc.viewport().action(), page.SetInterceptFileChooserDialog(true)}, sc.emulationActions()...)
		done <- chromedp.Run(tabCtx, initActions...)
	}()
	select {
	case err = <-done:
	case <-ctx.Done():
		tabCancel()
		<-done
		sc.resetBrowser()
		return ctx.Err()
	case <-sc.ctx.Done():
		tabCancel()
		<-done
		sc.resetBrowser()
		return sc.ctx.Err()
	}
	if err != nil {
		tabCancel()
		sc.resetBrowser()
		return err
	}
	pool.registerTargetListener(bcID, func(raw any) {
		sc.handleBrowserTargetEventFor(bcID, raw)
	})
	sc.setTabID(string(tabID))
	sc.tabs[sc.tabID] = tabCtx
	sc.tabCancels[sc.tabID] = tabCancel
	sc.trackNavigation(tabCtx, sc.tabID)
	sc.viewports[sc.tabID] = sc.viewport()
	if err := sc.setupWorkflows(browserCtx); err != nil {
		sc.resetBrowser()
		return err
	}
	sc.workflows.recordTarget(string(tabID))
	return nil
}
