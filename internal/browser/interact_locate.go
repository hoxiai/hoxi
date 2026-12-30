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
	"github.com/chromedp/cdproto/page"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

const (
	actionableTimeout     = 3500 * time.Millisecond
	actionablePollDelay   = 80 * time.Millisecond
	agentNavMaxWait       = 15 * time.Second
	agentNavStateReserve  = 3 * time.Second
	agentNavMinWait       = 3 * time.Second
	networkIdleQuietDelay = 400 * time.Millisecond
)

type actionableOpts struct {
	requireEnabled bool
	checkOcclusion bool
	scroll         bool
	focus          bool
	stabilize      bool
}

type locateElementResult struct {
	Status            string  `json:"status"`
	X                 float64 `json:"x"`
	Y                 float64 `json:"y"`
	Width             float64 `json:"width"`
	Height            float64 `json:"height"`
	Blocker           string  `json:"blocker,omitempty"`
	Focused           bool    `json:"focused,omitempty"`
	IsContentEditable bool    `json:"isContentEditable,omitempty"`
	Tag               string  `json:"tag,omitempty"`
}

// querySelectorHelperJS defines findElementByOpts(opts) supporting live WeakRef
// snapshot refs, shadowPath, ">>>" shadow piercing, standard CSS selectors,
// Playwright-style :has-text("...") / :text("...") / :text-is("...") / text=...
// selectors across open Shadow DOM, and immediate invalid-CSS detection.
const querySelectorHelperJS = `
 const parseTextSel = (raw) => {
  const s = typeof raw === "string" ? raw.trim() : "";
  if (!s) return null;
  if (/^text=/i.test(s)) {
   let body = s.slice(5).trim();
   let exact = false;
   if (body.length >= 2 && ((body[0] === '"' && body[body.length - 1] === '"') || (body[0] === "'" && body[body.length - 1] === "'"))) {
    exact = true;
    body = body.slice(1, -1);
   }
   return { base: "*", needle: body.replace(/\\(["'\\])/g, "$1").replace(/\s+/g, " ").trim(), exact };
  }
  const m = s.match(/^(.*?):(has-text|text-is|text)\(\s*(?:"((?:\\.|[^"\\])*)"|'((?:\\.|[^'\\])*)'|([^)]+))\s*\)$/i);
  if (!m) return null;
  const base = (m[1] || "").trim() || "*";
  const kind = m[2].toLowerCase();
  const rawNeedle = m[3] !== undefined ? m[3] : (m[4] !== undefined ? m[4] : (m[5] || ""));
  const needle = rawNeedle.replace(/\\(["'\\])/g, "$1").replace(/\s+/g, " ").trim();
  return { base, needle, exact: kind === "text-is" };
 };
 const elemText = (el) => {
  const parts = [];
  const t = (el.innerText || el.textContent || "").replace(/\s+/g, " ").trim();
  if (t) parts.push(t);
  const aria = (el.getAttribute?.("aria-label") || "").replace(/\s+/g, " ").trim();
  if (aria && aria !== t) parts.push(aria);
  if (el.localName === "input" && (el.type === "submit" || el.type === "button" || el.type === "reset")) {
   const v = (el.value || "").replace(/\s+/g, " ").trim();
   if (v && v !== t) parts.push(v);
  }
  return parts;
 };
 const queryTextInRoots = (roots, spec) => {
  if (!spec.needle) return { el: null };
  const needleLow = spec.needle.toLowerCase();
  const matches = [];
  for (const r of roots) {
   let list;
   try { list = r.querySelectorAll(spec.base); }
   catch (err) { return { invalid: String(err?.message || err) }; }
   for (let i = 0; i < list.length; i++) {
    const el = list[i];
    const texts = elemText(el);
    let exactHit = false, subHit = false, minLen = Infinity;
    for (const tx of texts) {
     const low = tx.toLowerCase();
     if (tx === spec.needle || low === needleLow) { exactHit = true; minLen = Math.min(minLen, tx.length); break; }
     if (!spec.exact && low.includes(needleLow)) { subHit = true; minLen = Math.min(minLen, tx.length); }
    }
    if (!exactHit && !subHit) continue;
    const vis = Boolean(el.getClientRects?.().length) && (() => {
     const cs = getComputedStyle(el);
     return cs.display !== "none" && cs.visibility !== "hidden" && cs.visibility !== "collapse";
    })();
    const interactive = spec.base === "*" && Boolean(el.matches?.('a[href],button,input,select,textarea,summary,label,[role="button"],[role="link"],[role="tab"],[role="menuitem"],[role="option"],[role="radio"],[role="checkbox"],[tabindex]:not([tabindex="-1"])'));
    matches.push({ el, exactHit, vis, interactive, len: minLen });
   }
  }
  if (!matches.length) return { el: null };
  const elSet = new Set(matches.map(m => m.el));
  for (const m of matches) {
   m.hasMatchingChild = Array.from(elSet).some(other => other !== m.el && m.el.contains?.(other));
  }
  matches.sort((a, b) =>
   (b.vis - a.vis) ||
   (b.exactHit - a.exactHit) ||
   (b.interactive - a.interactive) ||
   (a.hasMatchingChild - b.hasMatchingChild) ||
   (a.len - b.len)
  );
  return { el: matches[0].el };
 };
 const collectRoots = (root, out, depth) => {
  if (!root || depth > 5) return;
  out.push(root);
  const all = root.querySelectorAll ? root.querySelectorAll("*") : [];
  for (let i = 0; i < all.length; i++) {
   if (all[i].shadowRoot) collectRoots(all[i].shadowRoot, out, depth + 1);
  }
 };
 const queryOneRoot = (root, sel, deep) => {
  const spec = parseTextSel(sel);
  if (spec) {
   const roots = deep ? (() => { const o = []; collectRoots(root, o, 0); return o; })() : [root];
   return queryTextInRoots(roots, spec);
  }
  const dq = (r) => {
   let direct;
   try { direct = r.querySelector(sel); }
   catch (err) { return { invalid: String(err?.message || err) }; }
   if (direct) return { el: direct };
   if (!deep) return { el: null };
   const all = r.querySelectorAll ? r.querySelectorAll("*") : [];
   for (let i = 0; i < all.length; i++) {
    if (all[i].shadowRoot) {
     const hit = dq(all[i].shadowRoot);
     if (hit.invalid || hit.el) return hit;
    }
   }
   return { el: null };
  };
  return dq(root);
 };
 const findEl = () => {
  if (opts.refKey) {
   const reg = globalThis[Symbol.for("hoxi.browser.refs.v1")];
   if (reg && reg.has(opts.refKey)) {
    const el = reg.get(opts.refKey).deref();
    if (!el || !el.isConnected) return { stale: true };
    return { el };
   }
  }
  let root = document;
  const path = Array.isArray(opts.shadowPath) ? opts.shadowPath : [];
  if (path.length) {
   for (const hostSel of path) {
    let h;
    try { h = root.querySelector(hostSel); } catch (err) { return { invalid: String(err?.message || err) }; }
    if (!h || !h.shadowRoot) return { el: null };
    root = h.shadowRoot;
   }
   return queryOneRoot(root, opts.selector, false);
  }
  if (typeof opts.selector === "string" && opts.selector.includes(">>>")) {
   const parts = opts.selector.split(">>>").map(s => s.trim()).filter(Boolean);
   for (let i = 0; i < parts.length - 1; i++) {
    let h;
    try { h = root.querySelector(parts[i]); } catch (err) { return { invalid: String(err?.message || err) }; }
    if (!h || !h.shadowRoot) return { el: null };
    root = h.shadowRoot;
   }
   return queryOneRoot(root, parts[parts.length - 1], false);
  }
  return queryOneRoot(document, opts.selector, true);
 };
`

// locateElementJS locates an element (preferring the live WeakRef map, then
// shadowPath / ">>>" shadow selectors / text pseudo-selectors / deep CSS
// fallback), scrolls it into view, checks visibility, enabled state, and
// hit-test occlusion across 5 candidate points inside the element.
const locateElementJS = `((opts)=>{` + querySelectorHelperJS + `
 const found = findEl();
 if (found.stale) return { status: "stale" };
 if (found.invalid) return { status: "invalid_selector", blocker: found.invalid };
 const el = found.el;
 if (!el) return { status: "not_found" };
` + elementActionabilityJS + `})`

// DOM and AX snapshot refs must use the same visibility and hit tests.
const elementActionabilityJS = `
 if (opts.scroll) {
  try { el.scrollIntoView({ block: "center", inline: "center", behavior: "instant" }); }
  catch { try { el.scrollIntoView({ block: "center", inline: "center" }); } catch {} }
 }

 if (!el.getClientRects || !el.getClientRects().length) return { status: "not_visible" };
 const r = el.getBoundingClientRect();
 if (r.width < 1 || r.height < 1) return { status: "not_visible" };
 const cs = getComputedStyle(el);
 if (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse" || parseFloat(cs.opacity) <= 0.01) {
  return { status: "not_visible" };
 }
 if (opts.requireEnabled && (el.disabled || el.getAttribute?.("aria-disabled") === "true")) {
  return { status: "disabled", tag: el.localName };
 }

 const vw = window.innerWidth || document.documentElement?.clientWidth || 0;
 const vh = window.innerHeight || document.documentElement?.clientHeight || 0;
 const clampX = (x) => Math.max(0.5, Math.min(Math.max(1, vw - 0.5), x));
 const clampY = (y) => Math.max(0.5, Math.min(Math.max(1, vh - 0.5), y));
 const cx = clampX(r.left + r.width / 2);
 const cy = clampY(r.top + r.height / 2);

 let focused = false;
 if (opts.focus) {
  try { el.focus({ preventScroll: true }); } catch { try { el.focus(); } catch {} }
  let active = document.activeElement;
  while (active && active.shadowRoot && active.shadowRoot.activeElement) active = active.shadowRoot.activeElement;
  focused = active === el || (el.contains && el.contains(active));
 }

 const shadowRoots = new Map();
 for (let root = el.getRootNode(); root.host; root = root.host.getRootNode()) {
  shadowRoots.set(root.host, root);
 }
 const deepHit = (x, y) => {
  let hit = document.elementFromPoint(x, y);
  let depth = 0;
  while (hit && depth < 6) {
   const shadow = shadowRoots.get(hit) || hit.shadowRoot;
   if (!shadow) break;
   const inner = shadow.elementFromPoint(x, y);
   if (!inner || inner === hit) break;
   hit = inner;
   depth++;
  }
  return hit;
 };

 const belongsTo = (hit) => {
  if (!hit) return false;
  if (hit === el || el.contains?.(hit)) return true;
  if (el.labels && Array.from(el.labels).some(l => l === hit || l.contains?.(hit))) return true;
  if (el.id) {
   const lbl = hit.closest?.("label");
   if (lbl && lbl.htmlFor === el.id) return true;
  }
  const rootNode = el.getRootNode?.();
  if (rootNode && rootNode.host && (hit === rootNode.host || rootNode.host.contains?.(hit) && hit.shadowRoot)) return true;
  return false;
 };

 const describe = (node) => {
  if (!node) return "unknown";
  let out = "<" + (node.localName || "element");
  if (node.id) out += "#" + node.id;
  if (typeof node.className === "string" && node.className.trim()) {
   const cls = node.className.trim().split(/\s+/).slice(0, 2).join(".");
   if (cls) out += "." + cls;
  }
  const txt = (node.innerText || node.getAttribute?.("aria-label") || "").replace(/\s+/g, " ").trim().slice(0, 40);
  if (txt) out += ' "' + txt + '"';
  return out + ">";
 };

 let chosenX = cx, chosenY = cy;
 if (opts.checkOcclusion) {
  const dx = Math.min(r.width * 0.22, 24);
  const dy = Math.min(r.height * 0.22, 16);
  const points = [[cx, cy]];
  if (r.width >= 12 && r.height >= 12) {
   points.push(
    [clampX(cx - dx), clampY(cy - dy)],
    [clampX(cx + dx), clampY(cy - dy)],
    [clampX(cx - dx), clampY(cy + dy)],
    [clampX(cx + dx), clampY(cy + dy)],
   );
  }
  let clearPoint = null;
  let firstBlocker = null;
  for (const [px, py] of points) {
   const hit = deepHit(px, py);
   if (belongsTo(hit)) {
    clearPoint = [px, py];
    break;
   }
   if (!firstBlocker && hit) firstBlocker = hit;
  }
  if (!clearPoint) {
   return {
    status: "obscured",
    x: cx,
    y: cy,
    width: r.width,
    height: r.height,
    blocker: describe(firstBlocker),
    tag: el.localName,
   };
  }
  chosenX = clearPoint[0];
  chosenY = clearPoint[1];
 }

 return {
  status: "ok",
  x: chosenX,
  y: chosenY,
  width: r.width,
  height: r.height,
  focused,
  isContentEditable: Boolean(el.isContentEditable),
  tag: el.localName,
 };
`

func (sc *scope) ensureFrameWorld(ctx context.Context, frameID cdp.FrameID) (cdpruntime.ExecutionContextID, error) {
	if frameID == "" {
		return 0, nil
	}
	worldID, err := page.CreateIsolatedWorld(frameID).WithWorldName(hoxiRefWorldName).Do(ctx)
	if err != nil || worldID == 0 {
		if err == nil {
			err = errors.New("failed to access iframe execution context")
		}
		return 0, err
	}
	return worldID, nil
}

func (sc *scope) evalInFrameJSON(ctx context.Context, frameID cdp.FrameID, expr string, out any) error {
	if frameID == "" {
		return chromedp.Evaluate(expr, out).Do(ctx)
	}
	worldID, err := sc.ensureFrameWorld(ctx, frameID)
	if err != nil {
		return err
	}
	rem, exp, err := cdpruntime.Evaluate(expr).WithContextID(worldID).WithReturnByValue(true).Do(ctx)
	if err != nil {
		return err
	}
	if exp != nil {
		msg := exp.Text
		if exp.Exception != nil && exp.Exception.Description != "" {
			msg = exp.Exception.Description
		}
		return errors.New(msg)
	}
	if out == nil || rem == nil || len(rem.Value) == 0 {
		return nil
	}
	return json.Unmarshal(rem.Value, out)
}

func (sc *scope) resolveFrameOffset(ctx context.Context, frameID cdp.FrameID) (float64, float64) {
	if frameID == "" {
		return 0, 0
	}
	tree, err := page.GetFrameTree().Do(ctx)
	if err != nil || tree == nil {
		return 0, 0
	}
	var chain []cdp.FrameID
	var find func(nodes []*page.FrameTree) bool
	find = func(nodes []*page.FrameTree) bool {
		for _, node := range nodes {
			if node == nil || node.Frame == nil {
				continue
			}
			if node.Frame.ID == frameID {
				chain = append(chain, node.Frame.ID)
				return true
			}
			if len(node.ChildFrames) > 0 && find(node.ChildFrames) {
				chain = append([]cdp.FrameID{node.Frame.ID}, chain...)
				return true
			}
		}
		return false
	}
	if !find(tree.ChildFrames) {
		return 0, 0
	}
	var offX, offY float64
	for _, id := range chain {
		owner, _, err := dom.GetFrameOwner(id).Do(ctx)
		if err != nil || owner == 0 {
			continue
		}
		_ = dom.ScrollIntoViewIfNeeded().WithBackendNodeID(owner).Do(ctx)
		x, y, visible, _ := frameOwnerViewportOffset(ctx, owner)
		if !visible {
			continue
		}
		offX += x
		offY += y
	}
	return offX, offY
}

func (sc *scope) resolveActionable(ctx context.Context, rawSel string, opts actionableOpts) (locateElementResult, snapshotTarget, error) {
	target, err := sc.resolveTarget(sc.tabID, rawSel)
	if err != nil {
		return locateElementResult{}, snapshotTarget{}, err
	}
	deadline := time.Now().Add(actionableTimeout)
	var last locateElementResult

	probe := func(scroll bool) (locateElementResult, error) {
		if target.BackendNodeID != 0 {
			var res locateElementResult
			err := sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
				pOpts := opts
				pOpts.scroll = scroll
				var lErr error
				res, lErr = locateBackendNodeActionable(tctx, target.BackendNodeID, pOpts)
				return lErr
			}))
			return res, err
		}
		payload, _ := json.Marshal(map[string]any{
			"refKey":         target.RefKey,
			"selector":       target.Selector,
			"shadowPath":     target.ShadowPath,
			"requireEnabled": opts.requireEnabled,
			"checkOcclusion": opts.checkOcclusion,
			"scroll":         scroll,
			"focus":          opts.focus,
		})
		expr := locateElementJS + "(" + string(payload) + ")"
		var res locateElementResult
		err := sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
			if target.FrameID != "" && scroll {
				if owner, _, oErr := dom.GetFrameOwner(target.FrameID).Do(tctx); oErr == nil && owner != 0 {
					_ = dom.ScrollIntoViewIfNeeded().WithBackendNodeID(owner).Do(tctx)
				}
			}
			return sc.evalInFrameJSON(tctx, target.FrameID, expr, &res)
		}))
		return res, err
	}

	for {
		res, pErr := probe(opts.scroll)
		if pErr != nil {
			return locateElementResult{}, target, pErr
		}
		last = res
		switch res.Status {
		case "ok":
			if opts.stabilize {
				prevX, prevY := res.X, res.Y
				for range 3 {
					timer := time.NewTimer(40 * time.Millisecond)
					select {
					case <-timer.C:
					case <-ctx.Done():
						timer.Stop()
						return locateElementResult{}, target, ctx.Err()
					}
					next, nErr := probe(false)
					if nErr != nil || next.Status != "ok" {
						break
					}
					res = next
					if math.Hypot(next.X-prevX, next.Y-prevY) <= 2.5 {
						break
					}
					prevX, prevY = next.X, next.Y
				}
			}
			if target.FrameID != "" {
				var offX, offY float64
				_ = sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
					offX, offY = sc.resolveFrameOffset(tctx, target.FrameID)
					return nil
				}))
				res.X += offX
				res.Y += offY
			}
			return res, target, nil
		case "stale":
			return res, target, actionConflictError{msg: fmt.Sprintf("snapshot ref %s is stale (element was removed from the page); call snapshot again", strings.TrimSpace(rawSel))}
		case "invalid_selector":
			return res, target, actionConflictError{msg: fmt.Sprintf("invalid selector %q (%s); use a valid CSS selector, :has-text(\"...\"), or a @eN ref from snapshot", strings.TrimSpace(rawSel), res.Blocker)}
		case "disabled":
			return res, target, actionConflictError{msg: fmt.Sprintf("target %s is disabled and cannot be interacted with (check required fields/validation or wait until enabled)", strings.TrimSpace(rawSel))}
		}
		if time.Now().After(deadline) {
			switch last.Status {
			case "obscured":
				return last, target, actionConflictError{msg: fmt.Sprintf("target %s is obscured by %s at (%.0f, %.0f); dismiss or scroll past the overlay first", strings.TrimSpace(rawSel), last.Blocker, last.X, last.Y)}
			case "not_visible":
				return last, target, actionConflictError{msg: fmt.Sprintf("target %s is not visible", strings.TrimSpace(rawSel))}
			default:
				return last, target, actionConflictError{msg: fmt.Sprintf("target %s not found", strings.TrimSpace(rawSel))}
			}
		}
		timer := time.NewTimer(actionablePollDelay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return locateElementResult{}, target, ctx.Err()
		}
	}
}

func (sc *scope) handleBrowserTargetEvent(raw any) {
	if ev, ok := raw.(*target.EventTargetDestroyed); ok && ev != nil {
		id := string(ev.TargetID)
		sc.forgetActivityTab(id)
		// A popup can close without ever having an attached tab context.
		sc.tabMu.Lock()
		delete(sc.retiredTabs, id)
		delete(sc.tabOwners, id)
		sc.tabMu.Unlock()
	}
	sc.handleBrowserTargetEventFor("", raw)
}

func (sc *scope) handleBrowserTargetEventFor(expectedBCID cdp.BrowserContextID, raw any) {
	ev, ok := raw.(*target.EventTargetCreated)
	if !ok || ev == nil || ev.TargetInfo == nil {
		return
	}
	if expectedBCID != "" && ev.TargetInfo.BrowserContextID != expectedBCID {
		return
	}
	if sc.workflows != nil && ev.TargetInfo.TargetID != "" {
		sc.workflows.recordTarget(string(ev.TargetInfo.TargetID))
	}
	if ev.TargetInfo.Type != "page" || ev.TargetInfo.OpenerID == "" {
		return
	}
	sc.tabMu.Lock()
	if sc.recentPopups == nil {
		sc.recentPopups = make(map[string]string)
	}
	opener, child := string(ev.TargetInfo.OpenerID), string(ev.TargetInfo.TargetID)
	sc.recentPopups[opener] = child
	// Not every popup is followed by performClick (for example, a delayed
	// window.open). Don't let a private opener create a shared target.
	if sc.retiredTabs[opener] {
		sc.retiredTabs[child] = true
	} else if owner := sc.tabOwners[opener]; owner != "" && sc.tabOwners[child] == "" {
		sc.tabOwners[child] = owner
	}
	sc.tabMu.Unlock()
}

func (sc *scope) consumeRecentPopup(openerTabID string) string {
	sc.tabMu.Lock()
	defer sc.tabMu.Unlock()
	if sc.recentPopups == nil {
		return ""
	}
	id := sc.recentPopups[openerTabID]
	delete(sc.recentPopups, openerTabID)
	return id
}
