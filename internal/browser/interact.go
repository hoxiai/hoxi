package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

func mustMarshalJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("null")
	}
	return b
}

func jsExceptionMessage(exp *cdpruntime.ExceptionDetails) string {
	if exp == nil {
		return "javascript exception"
	}
	if exp.Exception != nil && strings.TrimSpace(exp.Exception.Description) != "" {
		return strings.TrimSpace(exp.Exception.Description)
	}
	if strings.TrimSpace(exp.Text) != "" {
		return strings.TrimSpace(exp.Text)
	}
	return "javascript exception"
}

func (sc *scope) performClick(ctx context.Context, a Action) (map[string]any, error) {
	x, y := a.X, a.Y
	if strings.TrimSpace(a.Selector) != "" {
		res, _, err := sc.resolveActionable(ctx, a.Selector, actionableOpts{
			requireEnabled: true,
			checkOcclusion: true,
			scroll:         true,
			stabilize:      true,
		})
		if err != nil {
			return nil, err
		}
		x, y = res.X, res.Y
	}
	btn := input.Left
	switch strings.ToLower(strings.TrimSpace(a.Button)) {
	case "right":
		btn = input.Right
	case "middle":
		btn = input.Middle
	}
	clicks := a.ClickCount
	if clicks <= 0 {
		clicks = 1
	}
	prevTab := sc.tabID
	sc.consumeRecentPopup(prevTab)

	tasks := chromedp.Tasks{
		input.DispatchMouseEvent(input.MouseMoved, x, y),
	}
	btnMask := pointerBit(string(btn))
	for i := 1; i <= clicks; i++ {
		tasks = append(tasks,
			input.DispatchMouseEvent(input.MousePressed, x, y).WithButton(btn).WithButtons(btnMask).WithClickCount(int64(i)),
			input.DispatchMouseEvent(input.MouseReleased, x, y).WithButton(btn).WithButtons(0).WithClickCount(int64(i)),
		)
	}
	if err := sc.withTab(ctx, tasks); err != nil {
		return nil, err
	}

	if sc.isPreviewScope() {
		return nil, nil
	}

	// Detect child/popup tabs opened by clicking target="_blank" or window.open.
	var openedTab string
	for i := 0; i < 4; i++ {
		if openedTab = sc.consumeRecentPopup(prevTab); openedTab != "" {
			break
		}
		if i < 3 {
			timer := time.NewTimer(25 * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return nil, nil
			}
		}
	}
	if openedTab != "" && openedTab != prevTab {
		sc.stopStream()
		sc.setTabID(openedTab)
		_ = sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
			return target.ActivateTarget(target.ID(openedTab)).Do(tctx)
		}))
		return map[string]any{"openedTabID": openedTab}, nil
	}
	return nil, nil
}

func (sc *scope) performHover(ctx context.Context, a Action) error {
	x, y := a.X, a.Y
	if strings.TrimSpace(a.Selector) != "" {
		res, _, err := sc.resolveActionable(ctx, a.Selector, actionableOpts{
			requireEnabled: false,
			checkOcclusion: false,
			scroll:         true,
			stabilize:      true,
		})
		if err != nil {
			return err
		}
		x, y = res.X, res.Y
	}
	return sc.withTab(ctx, input.DispatchMouseEvent(input.MouseMoved, x, y))
}

func (sc *scope) performType(ctx context.Context, a Action) error {
	var targetFrame cdp.FrameID
	var isContentEditable bool
	var useKeyClear bool
	if strings.TrimSpace(a.Selector) != "" {
		res, target, err := sc.resolveActionable(ctx, a.Selector, actionableOpts{
			requireEnabled: true,
			checkOcclusion: false,
			scroll:         true,
			focus:          true,
		})
		if err != nil {
			return err
		}
		targetFrame = target.FrameID
		isContentEditable = res.IsContentEditable
		useKeyClear = isContentEditable || target.BackendNodeID != 0
		// Click the element center if programmatic focus did not stick (common in
		// custom editors, closed/open Shadow DOM wrappers, or cross-origin iframes).
		if !res.Focused || targetFrame != "" || isContentEditable || target.BackendNodeID != 0 {
			if err := sc.withTab(ctx,
				input.DispatchMouseEvent(input.MouseMoved, res.X, res.Y),
				input.DispatchMouseEvent(input.MousePressed, res.X, res.Y).WithButton(input.Left).WithButtons(1).WithClickCount(1),
				input.DispatchMouseEvent(input.MouseReleased, res.X, res.Y).WithButton(input.Left).WithButtons(0).WithClickCount(1),
			); err != nil {
				return err
			}
		}
	}

	if a.Clear {
		if !useKeyClear {
			var ce bool
			_ = sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
				return sc.evalInFrameJSON(tctx, targetFrame, `(()=>{let a=document.activeElement;while(a&&a.shadowRoot&&a.shadowRoot.activeElement)a=a.shadowRoot.activeElement;return Boolean(a&&a.isContentEditable)})()`, &ce)
			}))
			useKeyClear = ce
		}
		if useKeyClear {
			// Use CDP selectAll + Backspace so ProseMirror/Slate/Quill/Monaco and
			// closed Shadow DOM inputs clear reliably without DOM activeElement access.
			selAll, err := keyAction("Control+a")
			if err != nil {
				return err
			}
			bs, err := keyAction("Backspace")
			if err != nil {
				return err
			}
			if err := sc.withTab(ctx, selAll, bs); err != nil {
				return err
			}
		} else {
			const clearFocusedJS = `(()=>{
				let el=document.activeElement;
				while(el&&el.shadowRoot&&el.shadowRoot.activeElement)el=el.shadowRoot.activeElement;
				if(!el)return;
				if(el instanceof HTMLInputElement){
					const d=Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value');
					if(d&&d.set)d.set.call(el,'');else el.value='';
					el.dispatchEvent(new Event('input',{bubbles:true}));
					el.dispatchEvent(new Event('change',{bubbles:true}));
				}else if(el instanceof HTMLTextAreaElement){
					const d=Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype,'value');
					if(d&&d.set)d.set.call(el,'');else el.value='';
					el.dispatchEvent(new Event('input',{bubbles:true}));
					el.dispatchEvent(new Event('change',{bubbles:true}));
				}else if(el.isContentEditable){
					el.textContent='';
					el.dispatchEvent(new Event('input',{bubbles:true}));
				}
			})()`
			if err := sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
				return sc.evalInFrameJSON(tctx, targetFrame, clearFocusedJS, nil)
			})); err != nil {
				return err
			}
		}
	}

	tasks := chromedp.Tasks{}
	if a.Text != "" {
		tasks = append(tasks, input.InsertText(a.Text))
	}
	if strings.TrimSpace(a.Key) != "" {
		ka, err := keyAction(a.Key)
		if err != nil {
			return err
		}
		tasks = append(tasks, ka)
	}
	if len(tasks) == 0 {
		return sc.withTab(ctx)
	}
	return sc.withTab(ctx, tasks)
}

func (sc *scope) performSelect(ctx context.Context, a Action) (map[string]any, error) {
	target, err := sc.resolveTarget(sc.tabID, a.Selector)
	if err != nil {
		return nil, err
	}
	const applySelectOptionFn = `function(want){
		if (!(this instanceof HTMLSelectElement)) throw new Error("target element is not a native <select> (for custom dropdowns, click to open and click the option)");
		const w = String(want ?? "");
		const wl = w.trim().toLowerCase();
		const optsList = Array.from(this.options);
		const hit = optsList.find(o => o.value === w)
			|| optsList.find(o => (o.label || "").trim() === w.trim() || (o.text || "").trim() === w.trim())
			|| optsList.find(o => o.value.toLowerCase() === wl || (o.label || "").trim().toLowerCase() === wl || (o.text || "").trim().toLowerCase() === wl);
		if (!hit) throw new Error("option not found in <select>: " + w);
		this.value = hit.value;
		this.dispatchEvent(new Event("input", { bubbles: true }));
		this.dispatchEvent(new Event("change", { bubbles: true }));
		return { selectedValue: hit.value, selectedText: (hit.label || hit.text || "").trim() };
	}`
	if target.BackendNodeID != 0 {
		var out map[string]any
		err = sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
			obj, rErr := dom.ResolveNode().WithBackendNodeID(target.BackendNodeID).Do(tctx)
			if rErr != nil || obj == nil || obj.ObjectID == "" {
				return actionConflictError{msg: fmt.Sprintf("snapshot ref %s is stale; call snapshot again", a.Selector)}
			}
			defer func() { _ = cdpruntime.ReleaseObject(obj.ObjectID).Do(tctx) }()
			res, exp, cErr := cdpruntime.CallFunctionOn(applySelectOptionFn).
				WithObjectID(obj.ObjectID).
				WithArguments([]*cdpruntime.CallArgument{{Value: mustMarshalJSON(a.Text)}}).
				WithReturnByValue(true).
				Do(tctx)
			if cErr != nil {
				return cErr
			}
			if exp != nil {
				return actionConflictError{msg: jsExceptionMessage(exp)}
			}
			if res == nil || len(res.Value) == 0 {
				return actionConflictError{msg: "select failed"}
			}
			return json.Unmarshal(res.Value, &out)
		}))
		if err != nil {
			return nil, err
		}
		return out, nil
	}
	optsJSON, _ := json.Marshal(map[string]any{
		"refKey":     target.RefKey,
		"selector":   target.Selector,
		"shadowPath": target.ShadowPath,
		"want":       a.Text,
	})
	const selectJS = `((opts)=>{
		let el = null;
		if (opts.refKey) {
			const reg = globalThis[Symbol.for("hoxi.browser.refs.v1")];
			if (reg && reg.has(opts.refKey)) {
				const d = reg.get(opts.refKey).deref();
				if (!d || !d.isConnected) throw new Error("snapshot ref " + opts.refKey + " is stale; call snapshot again");
				el = d;
			}
		}
		if (!el) {
			let root = document;
			const path = Array.isArray(opts.shadowPath) ? opts.shadowPath : [];
			if (path.length) {
				for (const h of path) {
					const host = root.querySelector(h);
					if (!host || !host.shadowRoot) throw new Error("element not found");
					root = host.shadowRoot;
				}
				el = root.querySelector(opts.selector);
			} else if (typeof opts.selector === "string" && opts.selector.includes(">>>")) {
				const parts = opts.selector.split(">>>").map(s => s.trim()).filter(Boolean);
				for (let i = 0; i < parts.length - 1; i++) {
					const host = root.querySelector(parts[i]);
					if (!host || !host.shadowRoot) throw new Error("element not found");
					root = host.shadowRoot;
				}
				el = root.querySelector(parts[parts.length - 1]);
			} else {
				const deepQuery = (r, sel) => {
					try { const hit = r.querySelector(sel); if (hit) return hit; } catch { return null; }
					const all = r.querySelectorAll ? r.querySelectorAll("*") : [];
					for (let i = 0; i < all.length; i++) {
						if (all[i].shadowRoot) {
							const hit = deepQuery(all[i].shadowRoot, sel);
							if (hit) return hit;
						}
					}
					return null;
				};
				el = deepQuery(document, opts.selector);
			}
		}
		if (!el) throw new Error("element not found");
		if (!(el instanceof HTMLSelectElement)) throw new Error("target element is not a native <select> (for custom dropdowns, click to open and click the option)");
		const want = String(opts.want ?? "");
		const wantLower = want.trim().toLowerCase();
		const optsList = Array.from(el.options);
		const hit = optsList.find(o => o.value === want)
			|| optsList.find(o => (o.label || "").trim() === want.trim() || (o.text || "").trim() === want.trim())
			|| optsList.find(o => o.value.toLowerCase() === wantLower || (o.label || "").trim().toLowerCase() === wantLower || (o.text || "").trim().toLowerCase() === wantLower);
		if (!hit) throw new Error("option not found in <select>: " + want);
		el.value = hit.value;
		el.dispatchEvent(new Event("input", { bubbles: true }));
		el.dispatchEvent(new Event("change", { bubbles: true }));
		return { selectedValue: hit.value, selectedText: (hit.label || hit.text || "").trim() };
	})`
	var out map[string]any
	err = sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
		return sc.evalInFrameJSON(tctx, target.FrameID, selectJS+"("+string(optsJSON)+")", &out)
	}))
	if err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			return nil, actionConflictError{msg: err.Error()}
		}
		return nil, err
	}
	return out, nil
}

func (sc *scope) performScroll(ctx context.Context, a Action) error {
	x, y := a.X, a.Y
	if strings.TrimSpace(a.Selector) != "" {
		res, _, err := sc.resolveActionable(ctx, a.Selector, actionableOpts{
			requireEnabled: false,
			checkOcclusion: false,
			scroll:         true,
		})
		if err != nil {
			return err
		}
		x, y = res.X, res.Y
	} else if x == 0 && y == 0 {
		// Default to the viewport center instead of (0,0) so scrolling actually
		// hits scrollable main/modal containers rather than a corner header.
		x = float64(max(sc.width, 1)) / 2
		y = float64(max(sc.height, 1)) / 2
		if sc.window {
			var dims struct {
				W float64 `json:"w"`
				H float64 `json:"h"`
			}
			if err := sc.withTab(ctx, chromedp.Evaluate(`({w:innerWidth||1280,h:innerHeight||800})`, &dims)); err == nil && dims.W > 0 && dims.H > 0 {
				x, y = dims.W/2, dims.H/2
			}
		}
	}
	return sc.withTab(ctx, input.DispatchMouseEvent(input.MouseWheel, x, y).WithDeltaX(a.DeltaX).WithDeltaY(a.DeltaY))
}

func (sc *scope) performDrag(ctx context.Context, a Action) error {
	sx, sy := a.X, a.Y
	if strings.TrimSpace(a.Selector) != "" {
		res, _, err := sc.resolveActionable(ctx, a.Selector, actionableOpts{
			requireEnabled: true,
			checkOcclusion: true,
			scroll:         true,
			stabilize:      true,
		})
		if err != nil {
			return err
		}
		sx, sy = res.X, res.Y
	}
	ex, ey := a.EndX, a.EndY
	if strings.TrimSpace(a.TargetSelector) != "" {
		res, _, err := sc.resolveActionable(ctx, a.TargetSelector, actionableOpts{
			requireEnabled: false,
			checkOcclusion: false,
			scroll:         true,
		})
		if err != nil {
			return err
		}
		ex, ey = res.X, res.Y
	}
	const steps = 6
	if err := sc.withTab(ctx,
		input.DispatchMouseEvent(input.MouseMoved, sx, sy),
		input.DispatchMouseEvent(input.MousePressed, sx, sy).WithButton(input.Left).WithButtons(1).WithClickCount(1),
	); err != nil {
		return err
	}
	releaseDrag := func(rx, ry float64) {
		if sc.browser == nil || sc.browser.Err() != nil {
			return
		}
		relCtx, relCancel := context.WithTimeout(sc.browser, 2*time.Second)
		defer relCancel()
		_ = sc.withTab(relCtx, input.DispatchMouseEvent(input.MouseReleased, rx, ry).WithButton(input.Left).WithButtons(0).WithClickCount(1))
	}
	for i := 1; i <= steps; i++ {
		frac := float64(i) / float64(steps)
		ix := sx + (ex-sx)*frac
		iy := sy + (ey-sy)*frac
		if err := sc.withTab(ctx, input.DispatchMouseEvent(input.MouseMoved, ix, iy).WithButton(input.Left).WithButtons(1)); err != nil {
			releaseDrag(ix, iy)
			return err
		}
		timer := time.NewTimer(20 * time.Millisecond)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			releaseDrag(ix, iy)
			return ctx.Err()
		}
	}
	return sc.withTab(ctx, input.DispatchMouseEvent(input.MouseReleased, ex, ey).WithButton(input.Left).WithButtons(0).WithClickCount(1))
}

func (sc *scope) performDialog(ctx context.Context, a Action) (map[string]any, error) {
	if a.Accept == nil {
		return nil, errors.New("accept boolean is required for dialog")
	}
	var currentDialog *PageDialog
	if sc.workflows != nil {
		st := sc.workflows.snapshot(sc.tabID)
		currentDialog = st.Dialog
	}
	if err := sc.withTab(ctx, page.HandleJavaScriptDialog(*a.Accept).WithPromptText(a.Text)); err != nil {
		return nil, err
	}
	if sc.workflows != nil {
		sc.workflows.mu.Lock()
		delete(sc.workflows.dialogs, sc.tabID)
		sc.workflows.mu.Unlock()
	}
	out := map[string]any{"accepted": *a.Accept}
	if currentDialog != nil {
		out["type"] = currentDialog.Type
		out["message"] = currentDialog.Message
	}
	return map[string]any{"handledDialog": out}, nil
}

func (sc *scope) performNavigate(ctx context.Context, a Action) error {
	sc.clearSnapshotRefs(sc.tabID)
	waitUntil := strings.ToLower(strings.TrimSpace(a.WaitUntil))
	if waitUntil == "domcontentloaded" {
		if err := sc.withTab(ctx); err != nil {
			return err
		}
		n := sc.navigations[sc.tabID]
		var prevGen uint64
		if n != nil {
			n.mu.Lock()
			prevGen = n.generation
			n.domLoaded = false
			n.mu.Unlock()
		}
		var loaderID cdp.LoaderID
		if err := sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
			var errText string
			var navErr error
			_, loaderID, errText, _, navErr = page.Navigate(a.URL).Do(tctx)
			if navErr != nil {
				return navErr
			}
			if errText != "" && !strings.Contains(strings.ToLower(errText), "err_aborted") {
				return errors.New(errText)
			}
			return nil
		})); err != nil {
			return err
		}
		if loaderID == "" {
			return nil
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if n != nil && n.domReadySince(prevGen) {
				if st := n.snapshot(); st.Status == "failed" {
					if st.Error != "" {
						return errors.New(st.Error)
					}
					return errors.New("navigation failed")
				}
				return nil
			}
			if n == nil {
				var ready string
				if err := sc.withTab(ctx, chromedp.Evaluate(`document.readyState`, &ready)); err == nil && (ready == "interactive" || ready == "complete") {
					return nil
				}
			}
			timer := time.NewTimer(60 * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
		return nil
	}

	// Bounded navigation wait so heavy SPAs or login redirects (ERR_ABORTED /
	// stalled window.onload) return committed live state instead of failing 502,
	// while still failing when the browser never left the previous URL or hit an error page.
	var prevURL string
	if before, bErr := sc.state(ctx); bErr == nil {
		prevURL = strings.TrimSpace(before.URL)
	}
	timeout := agentNavMaxWait
	if deadline, ok := ctx.Deadline(); ok {
		rem := time.Until(deadline) - agentNavStateReserve
		if rem < agentNavMinWait {
			rem = agentNavMinWait
		}
		if rem < timeout {
			timeout = rem
		}
	}
	navCtx, navCancel := context.WithTimeout(ctx, timeout)
	err := sc.withTab(navCtx, chromedp.Navigate(a.URL))
	navCancel()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !isStoreNavRecoverableErr(err) {
			return err
		}
		st, sErr := sc.state(ctx)
		curURL := strings.TrimSpace(st.URL)
		if sErr != nil || isBlankTabURL(curURL) || strings.HasPrefix(strings.ToLower(curURL), "chrome-error:") {
			return err
		}
		if prevURL != "" && !isBlankTabURL(prevURL) && curURL == prevURL && curURL != strings.TrimSpace(a.URL) {
			return err
		}
	}
	if waitUntil == "networkidle" {
		idleDeadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(idleDeadline) {
			if n := sc.navigations[sc.tabID]; n == nil || n.isNetworkIdle(networkIdleQuietDelay) {
				break
			}
			timer := time.NewTimer(80 * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
	}
	return nil
}

const (
	defaultEvaluateTimeout = 15 * time.Second
	minEvaluateTimeout     = 100 * time.Millisecond
	maxEvaluateTimeout     = 25 * time.Second
	evaluateStateReserve   = 3 * time.Second
)

func (sc *scope) performEvaluate(ctx context.Context, exprText string, timeoutMs int) (map[string]any, error) {
	if sc.workflows != nil && sc.tabID != "" {
		if wf := sc.workflows.snapshot(sc.tabID); wf.Dialog != nil {
			return nil, actionConflictError{
				msg: fmt.Sprintf("page has an open JavaScript %s dialog (%q); handle it with action='dialog' before calling evaluate", wf.Dialog.Type, wf.Dialog.Message),
			}
		}
	}
	evalTimeout := defaultEvaluateTimeout
	if timeoutMs > 0 {
		evalTimeout = time.Duration(timeoutMs) * time.Millisecond
		if evalTimeout < minEvaluateTimeout {
			evalTimeout = minEvaluateTimeout
		}
		if evalTimeout > maxEvaluateTimeout {
			evalTimeout = maxEvaluateTimeout
		}
	}
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline) - evaluateStateReserve; rem > 0 && rem < evalTimeout {
			if rem < minEvaluateTimeout {
				rem = minEvaluateTimeout
			}
			evalTimeout = rem
		}
	}
	timeoutMillis := evalTimeout.Milliseconds()
	// Support both synchronous expressions and async/Promise expressions while
	// bounding V8 execution (CDP WithTimeout), hanging Promises (Promise.race),
	// and serialized output size in-page before CDP transport.
	var result string
	wrapped := fmt.Sprintf(
		`(async()=>{let tid;const timer=new Promise((_,rej)=>{tid=setTimeout(()=>rej(new Error("evaluate timed out after %dms")),%d)});try{const v=await Promise.race([Promise.resolve().then(()=>(0,eval)(%q)),timer]);const s=JSON.stringify(v);return (s===undefined?"undefined":s).slice(0,65536)}finally{clearTimeout(tid)}})()`,
		timeoutMillis,
		timeoutMillis,
		exprText,
	)
	evalAction := chromedp.Evaluate(wrapped, &result, func(p *cdpruntime.EvaluateParams) *cdpruntime.EvaluateParams {
		return p.WithAwaitPromise(true).WithTimeout(cdpruntime.TimeDelta(timeoutMillis))
	})
	evalCtx, cancel := context.WithTimeout(ctx, evalTimeout+2*time.Second)
	defer cancel()
	if err := sc.withTab(evalCtx, evalAction); err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, actionConflictError{
				msg: fmt.Sprintf("evaluate timed out after %dms (page main thread or pending promise did not settle)", timeoutMillis),
			}
		}
		return nil, err
	}
	return map[string]any{"result": result}, nil
}

func (sc *scope) performScreenshot(ctx context.Context, annotate bool) (map[string]any, error) {
	if !annotate {
		image, err := sc.capture(ctx)
		return map[string]any{"image": image}, err
	}
	snapRes, err := sc.performSnapshotWithOpts(ctx, true)
	if err != nil {
		return nil, err
	}
	type somBox struct {
		Ref string `json:"ref"`
		X   int    `json:"x"`
		Y   int    `json:"y"`
		W   int    `json:"w"`
		H   int    `json:"h"`
	}
	var boxes []somBox
	var slimControls []map[string]any
	if snap, ok := snapRes["snapshot"].(map[string]any); ok {
		if ctrls, ok := snap["controls"].([]any); ok {
			for _, item := range ctrls {
				cm, ok := item.(map[string]any)
				if !ok {
					continue
				}
				ref, _ := cm["ref"].(string)
				rawBox, _ := cm["box"].([]any)
				if ref == "" || len(rawBox) != 4 {
					continue
				}
				toInt := func(v any) int {
					switch n := v.(type) {
					case float64:
						return int(math.Round(n))
					case int:
						return n
					default:
						return 0
					}
				}
				boxes = append(boxes, somBox{
					Ref: ref,
					X:   toInt(rawBox[0]),
					Y:   toInt(rawBox[1]),
					W:   toInt(rawBox[2]),
					H:   toInt(rawBox[3]),
				})
				slim := map[string]any{
					"ref": ref,
					"tag": cm["tag"],
				}
				if role, ok := cm["role"]; ok {
					slim["role"] = role
				}
				if text, ok := cm["text"]; ok {
					slim["text"] = text
				}
				if frame, ok := cm["frame"]; ok {
					slim["frame"] = frame
				}
				slimControls = append(slimControls, slim)
			}
		}
	}
	if len(boxes) > 0 {
		boxesJSON, _ := json.Marshal(boxes)
		if err := sc.withTab(ctx, chromedp.Evaluate(renderAnnotationsJS+"("+string(boxesJSON)+")", nil)); err == nil {
			defer func() {
				cleanCtx, cancel := context.WithTimeout(sc.browser, 2*time.Second)
				defer cancel()
				_ = sc.withTab(cleanCtx, chromedp.Evaluate(removeAnnotationsJS, nil))
			}()
		}
	}
	image, err := sc.capture(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"image":             image,
		"annotatedControls": slimControls,
	}, nil
}
