package browser

import (
	"context"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/overlay"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// A DevTools overlay belongs to the actual target, not the screen coordinates
// of a potentially covered, moved or minimized window. No DOM, page bindings,
// hit targets, clipboard permissions or page-world control callbacks.
type tabOutline struct {
	tab   context.Context
	timer *time.Timer
}

func (sc *scope) showOutline() {
	tab := sc.tabs[sc.tabID]
	if !sc.window || sc.extension != nil || tab == nil || tab.Err() != nil || sc.manual {
		return
	}
	ctx, cancel := context.WithTimeout(tab, 200*time.Millisecond)
	defer cancel()
	_ = chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		_, _, _, _, v, _, err := page.GetLayoutMetrics().Do(ctx)
		if err != nil || v == nil || v.ClientWidth < 8 || v.ClientHeight < 8 {
			return err
		}
		if err := overlay.Enable().Do(ctx); err != nil {
			return err
		}
		err = overlay.HighlightRect(1, 1, int64(v.ClientWidth)-2, int64(v.ClientHeight)-2).
			WithOutlineColor(&cdp.RGBA{R: 42, G: 140, B: 255, A: 1}).Do(ctx)
		if err == nil {
			sc.outline.tab = tab
		} else {
			_ = overlay.Disable().Do(ctx)
		}
		return err
	}))
}

// Called with gate held, including on capture, target change and disposal.
func (sc *scope) clearOutline() {
	old := sc.outline
	sc.outline = tabOutline{}
	if old.timer != nil {
		old.timer.Stop()
	}
	if old.tab != nil && old.tab.Err() == nil {
		ctx, cancel := context.WithTimeout(old.tab, 200*time.Millisecond)
		defer cancel()
		_ = chromedp.Run(ctx, overlay.HideHighlight(), overlay.Disable())
	}
}

func (sc *scope) expireOutline() {
	if sc.outline.tab == nil {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(1200*time.Millisecond, func() {
		select {
		case sc.gate <- struct{}{}:
			if sc.outline.timer == timer {
				sc.clearOutline()
			}
			<-sc.gate
		case <-sc.ctx.Done():
		}
	})
	sc.outline.timer = timer
}
