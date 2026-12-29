package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/page"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

const (
	maxSnapshotControls         = 200
	maxSnapshotFrames           = 8
	defaultSnapshotMaxTextChars = 32768
	maxSnapshotTextChars        = 65536
	hoxiRefWorldName            = "hoxi_browser_refs"
)

func resolveSnapshotMaxTextChars(requested int) int {
	if requested <= 0 {
		return defaultSnapshotMaxTextChars
	}
	if requested > maxSnapshotTextChars {
		return maxSnapshotTextChars
	}
	return requested
}

// snapshotTarget holds the server-side locator for a single @eN snapshot ref.
// Refs resolve primarily against the in-page WeakRef map (immune to DOM
// re-ordering and nth-of-type drift) and fall back to ShadowPath + Selector.
type snapshotTarget struct {
	Selector      string
	ShadowPath    []string
	FrameID       cdp.FrameID
	FrameOffX     float64
	FrameOffY     float64
	BackendNodeID cdp.BackendNodeID
	RefKey        string
	Tag           string
	Role          string
}

type frameEvalEntry struct {
	id         cdp.FrameID
	url        string
	name       string
	offX       float64
	offY       float64
	inViewport bool
	world      cdpruntime.ExecutionContextID
}

// snapshotFrameJS collects visible interactive controls (including open Shadow
// DOM), ranks viewport controls first so long pages never truncate on-screen
// actions, binds live DOM references into a non-invasive WeakRef map (zero DOM
// mutation), and omits secret/password field values.
const snapshotFrameJS = `((opts)=>{
 const maxCount = Math.max(0, Math.min(200, (opts && opts.maxCount) || 200));
 const startIdx = Math.max(1, (opts && opts.startIndex) || 1);
 const viewportOnly = Boolean(opts && opts.viewportOnly);
 const offX = Number(opts && opts.offX) || 0;
 const offY = Number(opts && opts.offY) || 0;
 const frameLabel = (opts && opts.frameLabel) || "";
 const includeText = !(opts && opts.skipText);
 const maxTextChars = Math.max(1, Math.min(65536, Number(opts && opts.maxTextChars) || 32768));
 const SKIP_TEXT_TAGS = new Set(["style", "script", "noscript", "template"]);

 const REG_KEY = Symbol.for("hoxi.browser.refs.v1");
 const refMap = new Map();
 globalThis[REG_KEY] = refMap;

 const vw = window.innerWidth || document.documentElement?.clientWidth || 0;
 const vh = window.innerHeight || document.documentElement?.clientHeight || 0;
 const docEl = document.documentElement;
 const body = document.body;
 const viewport = {
  width: Math.round(vw),
  height: Math.round(vh),
  scrollX: Math.round(window.scrollX || 0),
  scrollY: Math.round(window.scrollY || 0),
  scrollWidth: Math.round(Math.max(docEl?.scrollWidth || 0, body?.scrollWidth || 0)),
  scrollHeight: Math.round(Math.max(docEl?.scrollHeight || 0, body?.scrollHeight || 0)),
 };

 const INTERACTIVE_SEL = 'a[href],button,input:not([type="hidden"]),textarea,select,summary,label[for],[contenteditable="true"],[contenteditable=""],[role="button"],[role="link"],[role="menuitem"],[role="menuitemcheckbox"],[role="menuitemradio"],[role="option"],[role="tab"],[role="checkbox"],[role="radio"],[role="switch"],[role="combobox"],[role="listbox"],[role="textbox"],[role="searchbox"],[role="slider"],[role="spinbutton"],[role="treeitem"],[tabindex]:not([tabindex="-1"])';
 const CURSOR_TAGS = new Set(["div","span","li","p","td","article","section","img","svg"]);
 const CONTEXT_SEL = 'tr,[role="row"],li,[role="listitem"],dialog,[role="dialog"],[role="alertdialog"],form,nav,header,footer,aside,section[aria-label],section[aria-labelledby]';
 const SENSITIVE_RE = /(passw|pwd|secret|token|apikey|api_key|private.?key|access.?key|auth.?token|bearer|cookie|session.?id|otp|totp|cvv|cvc|ssn|\bpin\b|credit.?card|card.?number)/i;
 const SECRET_VALUE_RE = /^(sk-[A-Za-z0-9_-]{12,}|gh[pousr]_[A-Za-z0-9]{16,}|AKIA[0-9A-Z]{12,}|AIza[0-9A-Za-z_-]{20,}|xox[baprs]-[0-9A-Za-z-]{16,}|-----BEGIN [A-Z ]+PRIVATE KEY-----)/;

 const clean = (s, max) => (typeof s === "string" ? s.replace(/\s+/g, " ").trim().slice(0, max) : "");

 const selectorInRoot = (el, root) => {
  const parts = [];
  let cur = el;
  while (cur && cur.nodeType === 1) {
   let part = cur.localName;
   if (cur.id) {
    const id = "#" + CSS.escape(cur.id);
    try {
     if (root.querySelectorAll(id).length === 1) {
      parts.unshift(id);
      break;
     }
    } catch {}
   }
   const parent = cur.parentElement;
   if (parent) {
    const siblings = Array.from(parent.children).filter(x => x.localName === cur.localName);
    if (siblings.length > 1) part += ":nth-of-type(" + (siblings.indexOf(cur) + 1) + ")";
   }
   parts.unshift(part);
   cur = parent;
  }
  return parts.join(" > ").slice(0, 2048);
 };

 const isSensitive = (el) => {
  const tp = typeof el.type === "string" ? el.type.trim().toLowerCase() : "";
  if (tp === "password") return true;
  const ac = (el.getAttribute?.("autocomplete") || "").toLowerCase();
  if (ac.includes("password") || ac.includes("one-time-code") || ac.includes("cc-")) return true;
  const hint = [el.name, el.id, el.getAttribute?.("aria-label"), el.getAttribute?.("placeholder")].filter(Boolean).join(" ");
  return SENSITIVE_RE.test(hint);
 };

 const labelText = (el, root) => {
  const aria = clean(el.getAttribute?.("aria-label"), 200);
  if (aria) return aria;
  const labelledBy = (el.getAttribute?.("aria-labelledby") || "").trim();
  if (labelledBy) {
   const bits = [];
   for (const id of labelledBy.split(/\s+/)) {
    const refEl = root.getElementById ? root.getElementById(id) : root.querySelector("#" + CSS.escape(id));
    if (refEl) {
     const t = clean(refEl.innerText || refEl.textContent, 120);
     if (t) bits.push(t);
    }
   }
   if (bits.length) return clean(bits.join(" "), 200);
  }
  if ((el.localName === "input" || el.localName === "textarea" || el.localName === "select") && el.labels && el.labels.length) {
   const lt = clean(Array.from(el.labels).map(l => l.innerText || l.textContent || "").join(" "), 200);
   if (lt) return lt;
  }
  const inner = clean(el.innerText, 200);
  if (inner) return inner;
  const ph = clean(el.getAttribute?.("placeholder"), 200);
  if (ph) return ph;
  const title = clean(el.getAttribute?.("title"), 200);
  if (title) return title;
  const alt = clean(el.getAttribute?.("alt"), 200);
  if (alt) return alt;
  if (el.localName === "input" && (el.type === "submit" || el.type === "button" || el.type === "reset")) {
   return clean(el.value, 200);
  }
  return "";
 };

 const ancestorContext = (el, ownText) => {
  try {
   const host = el.parentElement?.closest?.(CONTEXT_SEL);
   if (!host) return "";
   let raw = clean(host.getAttribute("aria-label"), 80);
   if (!raw) {
    const heading = host.querySelector?.("h1,h2,h3,h4,legend,[role='heading']");
    if (heading && !heading.contains(el)) raw = clean(heading.innerText || heading.textContent, 72);
   }
   if (!raw && (host.localName === "tr" || host.getAttribute("role") === "row" || host.localName === "li" || host.getAttribute("role") === "listitem")) {
    raw = clean(host.innerText || host.textContent, 72);
   }
   if (!raw || raw === ownText) return "";
   return raw;
  } catch { return ""; }
 };

 const isVisible = (el) => {
  const rects = el.getClientRects();
  if (!rects || !rects.length) return null;
  const r = el.getBoundingClientRect();
  if (r.width < 1 || r.height < 1) return null;
  const cs = getComputedStyle(el);
  if (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse") return null;
  if (parseFloat(cs.opacity) <= 0.01) return null;
  try { if (el.closest && el.closest("[inert]")) return null; } catch {}
  return { r, cs };
 };

 const candidates = [];
 const seen = new Set();
 const shadowTexts = [];

 const extractVisibleShadowText = (shadowRoot, budget) => {
  if (!shadowRoot || budget <= 0) return "";
  const parts = [];
  let total = 0;
  const walkNodes = (node) => {
   if (!node || total >= budget) return;
   const nt = node.nodeType;
   if (nt === 3) {
    const s = (node.nodeValue || "").replace(/\s+/g, " ").trim();
    if (s) {
     const take = s.slice(0, budget - total);
     parts.push(take);
     total += take.length + 1;
    }
    return;
   }
   if (nt === 1) {
    const tag = (node.localName || node.tagName || "").toLowerCase();
    if (SKIP_TEXT_TAGS.has(tag)) return;
    if (node.hidden) return;
    try {
     const st = node.style;
     if (st && (st.display === "none" || st.visibility === "hidden" || st.visibility === "collapse")) return;
     const cs = getComputedStyle(node);
     if (cs && (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse")) return;
    } catch {}
   }
   if (nt === 1 || nt === 11) {
    for (let child = node.firstChild; child && total < budget; child = child.nextSibling) {
     walkNodes(child);
    }
   }
  };
  walkNodes(shadowRoot);
  return parts.join(" ").slice(0, budget);
 };

 const collectRoot = (root, shadowPath, depth) => {
  if (!root || depth > 5) return;
  const all = root.querySelectorAll ? root.querySelectorAll("*") : [];
  for (let i = 0; i < all.length; i++) {
   const el = all[i];
   if (el.shadowRoot) {
    const hostSel = selectorInRoot(el, root);
    if (includeText) {
     const st = extractVisibleShadowText(el.shadowRoot, Math.min(4096, maxTextChars));
     if (st) shadowTexts.push(st);
    }
    collectRoot(el.shadowRoot, shadowPath.concat(hostSel), depth + 1);
   }
   if (seen.has(el)) continue;
   let matched = false;
   try { matched = el.matches(INTERACTIVE_SEL); } catch {}
   let vis = null;
   if (!matched) {
    if (!CURSOR_TAGS.has(el.localName)) continue;
    if (el.childElementCount > 4) continue;
    const rawHint = el.getAttribute?.("aria-label") || el.getAttribute?.("title") || el.getAttribute?.("alt") || "";
    if (!rawHint) {
     const tc = el.textContent;
     if (!tc || tc.length > 240 || !tc.trim()) continue;
    }
    if (!el.getClientRects || !el.getClientRects().length) continue;
    vis = isVisible(el);
    if (!vis || vis.cs.cursor !== "pointer") continue;
    if (vis.r.width < 8 || vis.r.height < 8 || vis.r.width > 640 || vis.r.height > 320) continue;
    if (el.querySelector && el.querySelector(INTERACTIVE_SEL)) continue;
    let p = el.parentElement;
    let insideInteractive = false;
    while (p && p !== root) {
     if (seen.has(p)) { insideInteractive = true; break; }
     p = p.parentElement;
    }
    if (insideInteractive) continue;
    const t = labelText(el, root);
    if (!t) continue;
    matched = true;
   }
   if (!matched) continue;
   if (!vis) vis = isVisible(el);
   if (!vis) continue;
   seen.add(el);
   const r = vis.r;
   const inVP = r.bottom > 0 && r.top < vh && r.right > 0 && r.left < vw;
   if (viewportOnly && !inVP) continue;
   const cx = r.left + r.width / 2;
   const cy = r.top + r.height / 2;
   const dist = Math.hypot(cx - vw / 2, cy - vh / 2);
   candidates.push({ el, root, shadowPath, r, inVP, dist, order: candidates.length });
  }
 };

 collectRoot(document, [], 0);

 const totalControls = candidates.length;
 let picked = candidates;
 if (picked.length > maxCount) {
  const inView = picked.filter(c => c.inVP);
  const outView = picked.filter(c => !c.inVP);
  if (inView.length >= maxCount) {
   picked = inView.slice(0, maxCount);
  } else {
   outView.sort((a, b) => a.dist - b.dist);
   picked = inView.concat(outView.slice(0, maxCount - inView.length));
   picked.sort((a, b) => a.order - b.order);
  }
 }

 const activeEl = (() => {
  let a = document.activeElement;
  while (a && a.shadowRoot && a.shadowRoot.activeElement) a = a.shadowRoot.activeElement;
  return a;
 })();

 const controls = [];
 for (let i = 0; i < picked.length; i++) {
  const c = picked[i];
  const el = c.el;
  const ref = "@e" + (startIdx + i);
  refMap.set(ref, new WeakRef(el));
  const txt = labelText(el, c.root);
  const entry = {
   ref,
   selector: selectorInRoot(el, c.root),
   tag: el.localName,
   text: txt,
   box: [Math.round(c.r.left + offX), Math.round(c.r.top + offY), Math.round(c.r.width), Math.round(c.r.height)],
  };
  if (c.shadowPath.length) entry.shadowPath = c.shadowPath;
  if (frameLabel) entry.frame = frameLabel;
  if (c.inVP) entry.inViewport = true;
  const role = clean(el.getAttribute?.("role"), 40);
  if (role) entry.role = role;
  const tp = typeof el.type === "string" ? el.type.trim().toLowerCase() : "";
  if (tp && (el.localName === "input" || el.localName === "button")) entry.type = tp.slice(0, 32);
  if (el.disabled || el.getAttribute?.("aria-disabled") === "true") entry.disabled = true;
  if (el.readOnly || el.getAttribute?.("aria-readonly") === "true") entry.readonly = true;
  if (el.required || el.getAttribute?.("aria-required") === "true") entry.required = true;
  if (el.checked || el.getAttribute?.("aria-checked") === "true") entry.checked = true;
  if (el.getAttribute?.("aria-expanded") === "true") entry.expanded = true;
  if (el.getAttribute?.("aria-selected") === "true") entry.selected = true;
  if (el === activeEl) entry.focused = true;
  if ((el.localName === "input" || el.localName === "textarea") && tp !== "checkbox" && tp !== "radio" && tp !== "button" && tp !== "submit" && tp !== "reset" && tp !== "file" && !isSensitive(el)) {
   const v = clean(el.value, 120);
   if (v && !SECRET_VALUE_RE.test(v)) entry.value = v;
  } else if (el.localName === "select") {
   const opts = Array.from(el.options || []).slice(0, 30).map(o => {
    const item = { value: clean(o.value, 80), text: clean(o.label || o.text, 80) };
    if (o.selected) item.selected = true;
    return item;
   });
   if (opts.length) entry.options = opts;
   const selOpt = el.selectedOptions && el.selectedOptions[0];
   if (selOpt) entry.value = clean(selOpt.value || selOpt.text, 120);
  }
  const ctx = ancestorContext(el, txt);
  if (ctx) entry.context = ctx;
  controls.push(entry);
 }

 let text = "";
 let textTruncated = false;
 if (includeText) {
  const baseText = document.body?.innerText || "";
  const extra = shadowTexts.length ? ("\n" + shadowTexts.join("\n")) : "";
  const combined = baseText + extra;
  if (combined.length > maxTextChars) {
   textTruncated = true;
   text = combined.slice(0, maxTextChars);
  } else {
   text = combined;
  }
 }
 return { text, textTruncated, controls, totalControls, viewport };
})`

// renderAnnotationsJS draws a temporary Shadow-DOM isolated Set-of-Marks overlay
// labeling each viewport control with its @eN ref, then removeAnnotationsJS
// removes it cleanly right after screenshot capture.
const renderAnnotationsJS = `((boxes)=>{
 const ID = "__hoxi_som_overlay";
 const old = document.getElementById(ID);
 if (old) old.remove();
 const host = document.createElement("div");
 host.id = ID;
 host.style.cssText = "position:fixed;inset:0;pointer-events:none;z-index:2147483647;overflow:hidden;";
 const shadow = host.attachShadow ? host.attachShadow({ mode: "open" }) : host;
 const palette = ["#e11d48","#2563eb","#059669","#d97706","#7c3aed","#0891b2"];
 for (let i = 0; i < boxes.length; i++) {
  const item = boxes[i];
  const color = palette[i % palette.length];
  const rect = document.createElement("div");
  rect.style.cssText = "position:fixed;box-sizing:border-box;pointer-events:none;border:2px solid " + color + ";border-radius:3px;left:" + item.x + "px;top:" + item.y + "px;width:" + Math.max(4, item.w) + "px;height:" + Math.max(4, item.h) + "px;";
  const tag = document.createElement("span");
  tag.textContent = item.ref;
  const labelTop = item.y >= 18 ? "-18px" : "0px";
  tag.style.cssText = "position:absolute;left:-2px;top:" + labelTop + ";background:" + color + ";color:#fff;font:700 11px/15px ui-monospace,SFMono-Regular,Menlo,monospace;padding:1px 4px;border-radius:2px;white-space:nowrap;box-shadow:0 1px 2px rgba(0,0,0,.35);";
  rect.appendChild(tag);
  shadow.appendChild(rect);
 }
 (document.documentElement || document.body).appendChild(host);
 return boxes.length;
})`

const removeAnnotationsJS = `(()=>{const el=document.getElementById("__hoxi_som_overlay");if(el)el.remove();return true})()`

func evaluateFrameSnapshot(
	ctx context.Context,
	worldID cdpruntime.ExecutionContextID,
	opts map[string]any,
) (map[string]any, error) {
	optsJSON, err := json.Marshal(opts)
	if err != nil {
		return nil, err
	}
	expr := snapshotFrameJS + "(" + string(optsJSON) + ")"
	if worldID == 0 {
		var snap map[string]any
		if err := chromedp.Evaluate(expr, &snap).Do(ctx); err != nil {
			return nil, err
		}
		return snap, nil
	}
	rem, exp, err := cdpruntime.Evaluate(expr).
		WithContextID(worldID).
		WithReturnByValue(true).
		Do(ctx)
	if err != nil {
		return nil, err
	}
	if exp != nil {
		return nil, fmt.Errorf("frame snapshot failed: %s", exp.Text)
	}
	if rem == nil || len(rem.Value) == 0 {
		return nil, nil
	}
	var snap map[string]any
	if err := json.Unmarshal(rem.Value, &snap); err != nil {
		return nil, err
	}
	return snap, nil
}

func frameOriginLabel(rawURL, name string, idx int) string {
	name = strings.TrimSpace(name)
	if name != "" && len(name) <= 32 {
		return fmt.Sprintf("iframe:%s", name)
	}
	u := strings.TrimSpace(rawURL)
	if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
		if trimmed := strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://"); trimmed != "" {
			if slash := strings.IndexByte(trimmed, '/'); slash > 0 {
				trimmed = trimmed[:slash]
			}
			if len(trimmed) <= 48 {
				return fmt.Sprintf("iframe:%s", trimmed)
			}
		}
	}
	return fmt.Sprintf("iframe#%d", idx)
}

func collectChildFrames(ctx context.Context) []frameEvalEntry {
	tree, err := page.GetFrameTree().Do(ctx)
	if err != nil || tree == nil || len(tree.ChildFrames) == 0 {
		return nil
	}
	var inView, outView []frameEvalEntry
	var walk func(nodes []*page.FrameTree, parentOffX, parentOffY float64, parentInVP bool)
	walk = func(nodes []*page.FrameTree, parentOffX, parentOffY float64, parentInVP bool) {
		for _, node := range nodes {
			if node == nil || node.Frame == nil || len(inView)+len(outView) >= maxSnapshotFrames {
				return
			}
			u := strings.TrimSpace(node.Frame.URL)
			if u != "" && !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") && u != "about:blank" && u != "about:srcdoc" {
				continue
			}
			offX, offY, visible, inVP := childFrameOffset(ctx, node.Frame.ID, parentOffX, parentOffY)
			if !visible {
				continue
			}
			worldID, wErr := page.CreateIsolatedWorld(node.Frame.ID).WithWorldName(hoxiRefWorldName).Do(ctx)
			if wErr != nil || worldID == 0 {
				continue
			}
			effInVP := parentInVP && inVP
			entry := frameEvalEntry{
				id:         node.Frame.ID,
				url:        u,
				name:       node.Frame.Name,
				offX:       offX,
				offY:       offY,
				inViewport: effInVP,
				world:      worldID,
			}
			if effInVP {
				inView = append(inView, entry)
			} else {
				outView = append(outView, entry)
			}
			if len(node.ChildFrames) > 0 {
				walk(node.ChildFrames, offX, offY, effInVP)
			}
		}
	}
	walk(tree.ChildFrames, 0, 0, true)
	return append(inView, outView...)
}

func frameOwnerViewportBox(ctx context.Context, owner cdp.BackendNodeID) (ScreenshotRegion, bool, bool) {
	if owner == 0 {
		return ScreenshotRegion{}, false, false
	}
	obj, err := dom.ResolveNode().WithBackendNodeID(owner).Do(ctx)
	if err == nil && obj != nil && obj.ObjectID != "" {
		defer func() { _ = cdpruntime.ReleaseObject(obj.ObjectID).Do(ctx) }()
		const rectFn = `function(){
			const r = this.getBoundingClientRect();
			if (!r || r.width < 1 || r.height < 1) return { visible: false };
			const cs = getComputedStyle(this);
			if (cs.display === "none" || cs.visibility === "hidden" || parseFloat(cs.opacity) <= 0.01) return { visible: false };
			const vw = window.innerWidth || document.documentElement?.clientWidth || 0;
			const vh = window.innerHeight || document.documentElement?.clientHeight || 0;
			const inVP = r.bottom > 0 && r.top < vh && r.right > 0 && r.left < vw;
			const bx = (parseFloat(cs.borderLeftWidth) || 0) + (parseFloat(cs.paddingLeft) || 0);
			const by = (parseFloat(cs.borderTopWidth) || 0) + (parseFloat(cs.paddingTop) || 0);
			const brx = (parseFloat(cs.borderRightWidth) || 0) + (parseFloat(cs.paddingRight) || 0);
			const bry = (parseFloat(cs.borderBottomWidth) || 0) + (parseFloat(cs.paddingBottom) || 0);
			return {
				visible: true,
				inViewport: inVP,
				x: r.left + bx,
				y: r.top + by,
				width: Math.max(1, r.width - bx - brx),
				height: Math.max(1, r.height - by - bry),
			};
		}`
		rem, exp, cErr := cdpruntime.CallFunctionOn(rectFn).
			WithObjectID(obj.ObjectID).
			WithReturnByValue(true).
			Do(ctx)
		if cErr == nil && exp == nil && rem != nil && len(rem.Value) > 0 {
			var rect struct {
				Visible    bool    `json:"visible"`
				InViewport bool    `json:"inViewport"`
				X          float64 `json:"x"`
				Y          float64 `json:"y"`
				Width      float64 `json:"width"`
				Height     float64 `json:"height"`
			}
			if json.Unmarshal(rem.Value, &rect) == nil {
				return ScreenshotRegion{X: rect.X, Y: rect.Y, Width: rect.Width, Height: rect.Height}, rect.Visible, rect.InViewport
			}
		}
	}
	// Fallback to DOM.getBoxModel if the owner lives in an inaccessible context.
	box, err := dom.GetBoxModel().WithBackendNodeID(owner).Do(ctx)
	if err != nil || box == nil || box.Width < 1 || box.Height < 1 || len(box.Content) < 2 {
		return ScreenshotRegion{}, false, false
	}
	return ScreenshotRegion{X: box.Content[0], Y: box.Content[1], Width: float64(box.Width), Height: float64(box.Height)}, true, true
}

func frameOwnerViewportOffset(ctx context.Context, owner cdp.BackendNodeID) (float64, float64, bool, bool) {
	box, visible, inVP := frameOwnerViewportBox(ctx, owner)
	return box.X, box.Y, visible, inVP
}

func childFrameOffset(ctx context.Context, frameID cdp.FrameID, parentOffX, parentOffY float64) (float64, float64, bool, bool) {
	ownerBackend, _, err := dom.GetFrameOwner(frameID).Do(ctx)
	if err != nil || ownerBackend == 0 {
		return parentOffX, parentOffY, false, false
	}
	x, y, visible, inVP := frameOwnerViewportOffset(ctx, ownerBackend)
	if !visible {
		return parentOffX, parentOffY, false, false
	}
	return parentOffX + x, parentOffY + y, true, inVP
}

func (sc *scope) performSnapshotWithOpts(ctx context.Context, viewportOnly bool, maxTextChars int) (map[string]any, error) {
	textLimit := resolveSnapshotMaxTextChars(maxTextChars)
	var mainSnap map[string]any
	var allControls []any
	var textBuilder strings.Builder
	textRunes := 0
	textTruncated := false
	totalControls := 0
	targets := make(map[string]snapshotTarget)

	appendBoundedText := func(chunk string) {
		if chunk == "" {
			return
		}
		if textRunes >= textLimit {
			textTruncated = true
			return
		}
		rem := textLimit - textRunes
		rc := len([]rune(chunk))
		if rc > rem {
			textBuilder.WriteString(truncateRunes(chunk, rem))
			textRunes = textLimit
			textTruncated = true
			return
		}
		textBuilder.WriteString(chunk)
		textRunes += rc
	}

	err := sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
		// Discover visible child iframes first so heavy main documents (>=200
		// controls) never starve on-screen iframes (e.g. payment/SSO frames).
		allChildFrames := collectChildFrames(tctx)
		var childFrames []frameEvalEntry
		inViewFrameCount := 0
		for _, fr := range allChildFrames {
			if viewportOnly && !fr.inViewport {
				continue
			}
			childFrames = append(childFrames, fr)
			if fr.inViewport {
				inViewFrameCount++
			}
		}
		reservedForFrames := min(inViewFrameCount*20, 60)
		mainMax := maxSnapshotControls - reservedForFrames
		if mainMax < 100 {
			mainMax = 100
		}

		snap, err := evaluateFrameSnapshot(tctx, 0, map[string]any{
			"maxCount":     mainMax,
			"startIndex":   1,
			"viewportOnly": viewportOnly,
			"maxTextChars": textLimit,
		})
		if err != nil {
			return err
		}
		mainSnap = snap
		if trunc, _ := snap["textTruncated"].(bool); trunc {
			textTruncated = true
		}
		if txt, _ := snap["text"].(string); txt != "" {
			appendBoundedText(txt)
		}
		if tc, ok := snap["totalControls"].(float64); ok {
			totalControls += int(tc)
		}
		if ctrls, ok := snap["controls"].([]any); ok {
			for _, item := range ctrls {
				allControls = append(allControls, item)
				if cm, ok := item.(map[string]any); ok {
					addSnapshotTarget(targets, cm, "", 0, 0)
				}
			}
		}

		// Traverse visible child iframes (including cross-origin iframes via
		// CDP isolated worlds) while respecting the total 200-control budget.
		for idx, fr := range childFrames {
			remaining := maxSnapshotControls - len(allControls)
			if remaining <= 0 {
				break
			}
			label := frameOriginLabel(fr.url, fr.name, idx+1)
			remText := textLimit - textRunes
			fSnap, fErr := evaluateFrameSnapshot(tctx, fr.world, map[string]any{
				"maxCount":     remaining,
				"startIndex":   len(allControls) + 1,
				"viewportOnly": viewportOnly,
				"offX":         fr.offX,
				"offY":         fr.offY,
				"frameLabel":   label,
				"skipText":     remText <= 0,
				"maxTextChars": max(remText, 1),
			})
			if fErr != nil || fSnap == nil {
				continue
			}
			if tc, ok := fSnap["totalControls"].(float64); ok {
				totalControls += int(tc)
			}
			if trunc, _ := fSnap["textTruncated"].(bool); trunc {
				textTruncated = true
			}
			if fTxt, _ := fSnap["text"].(string); strings.TrimSpace(fTxt) != "" {
				if textRunes < textLimit {
					appendBoundedText("\n[" + label + "]\n")
					appendBoundedText(fTxt)
				} else {
					textTruncated = true
				}
			}
			if ctrls, ok := fSnap["controls"].([]any); ok {
				for _, item := range ctrls {
					allControls = append(allControls, item)
					if cm, ok := item.(map[string]any); ok {
						addSnapshotTarget(targets, cm, fr.id, fr.offX, fr.offY)
					}
				}
			}
		}

		// Supplement with Chrome's native Accessibility Tree so closed Shadow DOM
		// (`attachShadow({mode:"closed"})`) and pure-ARIA widgets also receive live @eN refs.
		if rem := maxSnapshotControls - len(allControls); rem > 0 {
			axAdded, axTargets := collectClosedAXControls(tctx, allControls, len(allControls)+1, rem, viewportOnly)
			if len(axAdded) > 0 {
				allControls = append(allControls, axAdded...)
				totalControls += len(axAdded)
				for k, v := range axTargets {
					targets[k] = v
				}
			}
		}
		return nil
	}))
	if err != nil {
		return nil, err
	}

	if allControls == nil {
		allControls = []any{}
	}
	outSnap := map[string]any{
		"text":          textBuilder.String(),
		"controls":      allControls,
		"totalControls": totalControls,
	}
	if textTruncated {
		outSnap["textTruncated"] = true
	}
	if mainSnap != nil {
		if vp, ok := mainSnap["viewport"]; ok {
			outSnap["viewport"] = vp
		}
	}
	sc.setSnapshotTargets(sc.tabID, targets)
	return map[string]any{"snapshot": outSnap}, nil
}

func addSnapshotTarget(dst map[string]snapshotTarget, cm map[string]any, frameID cdp.FrameID, offX, offY float64) {
	ref, _ := cm["ref"].(string)
	sel, _ := cm["selector"].(string)
	if ref == "" || sel == "" {
		return
	}
	var shadowPath []string
	if rawPath, ok := cm["shadowPath"].([]any); ok {
		for _, p := range rawPath {
			if s, ok := p.(string); ok && s != "" {
				shadowPath = append(shadowPath, s)
			}
		}
	}
	tag, _ := cm["tag"].(string)
	role, _ := cm["role"].(string)
	dst[ref] = snapshotTarget{
		Selector:   sel,
		ShadowPath: shadowPath,
		FrameID:    frameID,
		FrameOffX:  offX,
		FrameOffY:  offY,
		RefKey:     ref,
		Tag:        tag,
		Role:       role,
	}
}
