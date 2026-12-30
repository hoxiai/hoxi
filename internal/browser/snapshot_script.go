package browser

import "strings"

const (
	snapshotScopeFull           = "full"
	snapshotScopeMain           = "main"
	minSnapshotMaxControls      = 40
	defaultSnapshotMaxControls  = 200
	maxSnapshotControls         = 200
	maxSnapshotFrames           = 8
	defaultSnapshotMaxTextChars = 32768
	maxSnapshotTextChars        = 65536
	hoxiRefWorldName            = "hoxi_browser_refs"
)

type snapshotOptions struct {
	ViewportOnly bool
	MaxTextChars int
	Scope        string
	MaxControls  int
}

func normalizeSnapshotScope(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case snapshotScopeMain:
		return snapshotScopeMain
	default:
		return snapshotScopeFull
	}
}

func resolveSnapshotMaxControls(requested int) int {
	if requested <= 0 {
		return defaultSnapshotMaxControls
	}
	if requested < minSnapshotMaxControls {
		return minSnapshotMaxControls
	}
	if requested > maxSnapshotControls {
		return maxSnapshotControls
	}
	return requested
}

func resolveSnapshotMaxTextChars(requested int) int {
	if requested <= 0 {
		return defaultSnapshotMaxTextChars
	}
	if requested > maxSnapshotTextChars {
		return maxSnapshotTextChars
	}
	return requested
}

// snapshotFrameJS collects visible interactive controls (including open Shadow
// DOM), supports optional scope="main" noise filtering (dropping nav, footer,
// fixed sidebars, and bottom copyright/external-link chrome), ranks viewport
// and main-content high-value controls first so maxControls (40..200) keeps
// essential actions, binds live DOM references into a non-invasive WeakRef map
// (zero DOM mutation), and omits secret/password field values.
const snapshotFrameJS = `((opts)=>{
 const maxCount = Math.max(0, Math.min(200, (opts && opts.maxCount) || 200));
 const startIdx = Math.max(1, (opts && opts.startIndex) || 1);
 const viewportOnly = Boolean(opts && opts.viewportOnly);
 const scopeMode = (opts && opts.scope === "main") ? "main" : "full";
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
 const HIGH_VALUE_ROLES = new Set(["button","textbox","searchbox","combobox","tab","checkbox","radio","switch","menuitem","menuitemcheckbox","menuitemradio","option","slider","spinbutton"]);
 const CURSOR_TAGS = new Set(["div","span","li","p","td","article","section","img","svg"]);
 const CONTEXT_SEL = 'tr,[role="row"],li,[role="listitem"],dialog,[role="dialog"],[role="alertdialog"],form,nav,header,footer,aside,section[aria-label],section[aria-labelledby]';
 const SENSITIVE_RE = /(passw|pwd|secret|token|apikey|api_key|private.?key|access.?key|auth.?token|bearer|cookie|session.?id|otp|totp|cvv|cvc|ssn|\bpin\b|credit.?card|card.?number)/i;
 const SECRET_VALUE_RE = /^(sk-[A-Za-z0-9_-]{12,}|gh[pousr]_[A-Za-z0-9]{16,}|AKIA[0-9A-Z]{12,}|AIza[0-9A-Za-z_-]{20,}|xox[baprs]-[0-9A-Za-z-]{16,}|-----BEGIN [A-Z ]+PRIVATE KEY-----)/;
 const NOISE_HINT_RE = /(?:^|[\s_-])(?:footer|site-footer|page-footer|copyright|friend[-_]?links?|icp[-_]?info|alibar|top[-_]?nav|topbar|site[-_]?nav|sub[-_]?nav|sidebar[-_]?nav|left[-_]?nav|side[-_]?menu|nav[-_]?menu|float[-_]?bar|floating[-_]?bar|fixed[-_]?bar|back[-_]?to[-_]?top|toolbar[-_]?float|buyer[-_]?nav|seller[-_]?nav|platform[-_]?nav|global[-_]?header|global[-_]?footer|global[-_]?nav|fixed[-_]?sidebar|sticky[-_]?sidebar|right[-_]?toolbar|left[-_]?sidebar)(?:$|[\s_-])/i;
 const COPYRIGHT_RE = /(?:©|copyright\s*©?|all\s+rights\s+reserved|版权所有|友情链接|隐私政策|服务条款|增值电信业务|icp备|公网安备|营业执照)/i;
 const BLOCK_TAGS = new Set(["address","article","aside","blockquote","dd","details","dialog","div","dl","dt","fieldset","figcaption","figure","footer","form","h1","h2","h3","h4","h5","h6","header","hr","li","main","nav","ol","p","pre","section","table","tbody","td","tfoot","th","thead","tr","ul"]);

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

 const activeDialogs = [];
 try {
  const dlgNodes = document.querySelectorAll('dialog[open],[role="dialog"],[role="alertdialog"],[aria-modal="true"]');
  for (let i = 0; i < dlgNodes.length; i++) {
   const d = dlgNodes[i];
   const v = isVisible(d);
   if (v && v.r.width >= 120 && v.r.height >= 60) activeDialogs.push(d);
  }
 } catch {}

 const isInsideDialog = (el) => {
  for (let i = 0; i < activeDialogs.length; i++) {
   if (activeDialogs[i] === el || activeDialogs[i].contains(el)) return true;
  }
  return false;
 };

 const containsDialog = (el) => {
  for (let i = 0; i < activeDialogs.length; i++) {
   if (el.contains(activeDialogs[i])) return true;
  }
  return false;
 };

 const findMainRoot = () => {
  const pickBest = (selector, minW, minH) => {
   let best = null;
   let bestArea = 0;
   let nodes = [];
   try { nodes = document.querySelectorAll(selector); } catch {}
   for (let i = 0; i < nodes.length; i++) {
    const n = nodes[i];
    if (n === body || n === docEl) continue;
    const v = isVisible(n);
    if (!v) continue;
    const w = v.r.width, h = v.r.height;
    if (w < minW || h < minH) continue;
    const area = w * h;
    if (area > bestArea) {
     bestArea = area;
     best = n;
    }
   }
   return best;
  };
  const semanticMain = pickBest('main,[role="main"]', 140, 50);
  if (semanticMain) return semanticMain;
  const articleOrMainId = pickBest('article,#main,#content,#main-content,.main-content,[data-role="main"],[data-testid="main"]', Math.max(160, vw * 0.3), 80);
  if (articleOrMainId) return articleOrMainId;
  return null;
 };

 const mainRoot = findMainRoot();
 const noiseCache = new WeakMap();

 const isNoiseContainer = (el) => {
  if (!el || el.nodeType !== 1 || el === docEl || el === body) return false;
  if (noiseCache.has(el)) return noiseCache.get(el);
  let noisy = false;
  if (el === mainRoot || (mainRoot && el.contains(mainRoot)) || containsDialog(el)) {
   noiseCache.set(el, false);
   return false;
  }
  const tag = (el.localName || "").toLowerCase();
  const role = (el.getAttribute?.("role") || "").trim().toLowerCase();
  if (tag === "footer" || tag === "nav" || tag === "aside" ||
      role === "navigation" || role === "contentinfo" || role === "complementary") {
   noisy = true;
  } else if ((tag === "header" || role === "banner") && (!mainRoot || !mainRoot.contains(el))) {
   noisy = true;
  }
  if (!noisy && !isInsideDialog(el)) {
   const hint = ((typeof el.id === "string" ? el.id : "") + " " + (typeof el.className === "string" ? el.className : "")).trim();
   if (hint && NOISE_HINT_RE.test(hint)) {
    noisy = true;
   }
  }
  if (!noisy && !isInsideDialog(el)) {
   try {
    const cs = getComputedStyle(el);
    if (cs && (cs.position === "fixed" || cs.position === "sticky")) {
     const r = el.getBoundingClientRect();
     const nearLeftOrRight = r.left <= 16 || (vw > 0 && r.right >= vw - 16);
     const isSideRail = nearLeftOrRight && ((r.width <= Math.max(280, vw * 0.25) && r.height >= Math.max(200, vh * 0.35)) || r.width <= 110);
     const isEdgeBar = (!mainRoot || !mainRoot.contains(el)) && !el.closest?.("form") &&
      r.height > 0 && r.height <= 96 && vw > 0 && r.width >= vw * 0.55 &&
      (r.top <= 8 || (vh > 0 && r.bottom >= vh - 8));
     if (isSideRail || isEdgeBar) noisy = true;
    }
   } catch {}
  }
  if (!noisy && !isInsideDialog(el) && (!mainRoot || !mainRoot.contains(el))) {
   if (tag === "div" || tag === "section" || tag === "ul" || tag === "p") {
    const hasFormInputs = Boolean(el.querySelector && el.querySelector('input,textarea,select,form'));
    if (!hasFormInputs) {
     const tc = (el.textContent || "").trim();
     if (tc.length > 0 && tc.length <= 1200 && COPYRIGHT_RE.test(tc)) {
      const r = el.getBoundingClientRect();
      const docBottom = Math.max(viewport.scrollHeight, vh);
      const absTop = r.top + (window.scrollY || 0);
      if (docBottom <= vh || absTop >= docBottom * 0.55 || r.top >= vh * 0.6) {
       noisy = true;
      }
     }
    }
   }
  }
  noiseCache.set(el, noisy);
  return noisy;
 };

 const isInMainContent = (el) => {
  if (!el) return false;
  if (isInsideDialog(el)) return true;
  if (mainRoot && mainRoot.contains(el)) return true;
  return false;
 };

 const isExcludedByMainScope = (el) => {
  if (scopeMode !== "main") return false;
  let cur = el;
  while (cur && cur.nodeType === 1) {
   if (isNoiseContainer(cur)) return true;
   if (cur === mainRoot || activeDialogs.includes(cur)) return false;
   cur = cur.parentElement;
  }
  if (mainRoot) return !mainRoot.contains(el) && !isInsideDialog(el);
  return false;
 };

 const isHighValueControl = (el) => {
  const tag = (el.localName || "").toLowerCase();
  if (tag === "button" || tag === "input" || tag === "textarea" || tag === "select" || tag === "summary") return true;
  if (el.isContentEditable) return true;
  const role = (el.getAttribute?.("role") || "").trim().toLowerCase();
  if (HIGH_VALUE_ROLES.has(role)) return true;
  return false;
 };

 const candidates = [];
 const seen = new Set();
 const shadowTexts = [];
 let filteredControls = 0;

 const extractVisibleText = (rootNode, budget, skipNoise) => {
  if (!rootNode || budget <= 0) return "";
  const parts = [];
  let total = 0;
  let needBreak = false;
  const walkNodes = (node) => {
   if (!node || total >= budget) return;
   const nt = node.nodeType;
   if (nt === 3) {
    const s = (node.nodeValue || "").replace(/\s+/g, " ").trim();
    if (s) {
     const sep = parts.length === 0 ? "" : (needBreak ? "\n" : " ");
     const rem = budget - total - sep.length;
     if (rem <= 0) { total = budget; return; }
     const take = s.slice(0, rem);
     parts.push(sep + take);
     total += sep.length + take.length;
     needBreak = false;
    }
    return;
   }
   if (nt === 1) {
    const tag = (node.localName || node.tagName || "").toLowerCase();
    if (SKIP_TEXT_TAGS.has(tag)) return;
    if (node.hidden) return;
    if (skipNoise && isNoiseContainer(node)) return;
    try {
     const st = node.style;
     if (st && (st.display === "none" || st.visibility === "hidden" || st.visibility === "collapse")) return;
     const cs = getComputedStyle(node);
     if (cs && (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse")) return;
    } catch {}
    if (BLOCK_TAGS.has(tag) && parts.length > 0) needBreak = true;
   }
   if (nt === 1 || nt === 11) {
    for (let child = node.firstChild; child && total < budget; child = child.nextSibling) {
     walkNodes(child);
    }
    if (nt === 1 && BLOCK_TAGS.has((node.localName || "").toLowerCase()) && parts.length > 0) needBreak = true;
   }
  };
  walkNodes(rootNode);
  return parts.join("").slice(0, budget);
 };

 const collectRoot = (root, shadowPath, depth, hostExcluded) => {
  if (!root || depth > 5) return;
  const all = root.querySelectorAll ? root.querySelectorAll("*") : [];
  for (let i = 0; i < all.length; i++) {
   const el = all[i];
   const excluded = hostExcluded || (depth === 0 && isExcludedByMainScope(el));
   if (el.shadowRoot) {
    const hostSel = selectorInRoot(el, root);
    if (includeText && !excluded) {
     const st = extractVisibleText(el.shadowRoot, Math.min(4096, maxTextChars), false);
     if (st) shadowTexts.push(st);
    }
    collectRoot(el.shadowRoot, shadowPath.concat(hostSel), depth + 1, excluded);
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
   if (excluded) {
    filteredControls++;
    continue;
   }
   const r = vis.r;
   const inVP = r.bottom > 0 && r.top < vh && r.right > 0 && r.left < vw;
   if (viewportOnly && !inVP) continue;
   const cx = r.left + r.width / 2;
   const cy = r.top + r.height / 2;
   const dist = Math.hypot(cx - vw / 2, cy - vh / 2);
   const inMain = depth === 0 ? isInMainContent(el) : true;
   const highVal = isHighValueControl(el);
   candidates.push({ el, root, shadowPath, r, inVP, inMain, highVal, dist, order: candidates.length });
  }
 };

 collectRoot(document, [], 0, false);

 const totalControls = candidates.length;
 let picked = candidates;
 if (picked.length > maxCount) {
  const ranked = picked.slice().sort((a, b) => {
   if (a.inVP !== b.inVP) return a.inVP ? -1 : 1;
   if (a.inMain !== b.inMain) return a.inMain ? -1 : 1;
   if (a.highVal !== b.highVal) return a.highVal ? -1 : 1;
   if (a.dist !== b.dist) return a.dist - b.dist;
   return a.order - b.order;
  });
  picked = ranked.slice(0, maxCount).sort((a, b) => a.order - b.order);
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
  let baseText = "";
  if (scopeMode === "main") {
   const textChunks = [];
   const primaryNode = mainRoot || body;
   if (primaryNode) {
    const mainTxt = extractVisibleText(primaryNode, maxTextChars + 1, true);
    if (mainTxt) textChunks.push(mainTxt);
   }
   for (let i = 0; i < activeDialogs.length; i++) {
    const dlg = activeDialogs[i];
    if (primaryNode && primaryNode.contains(dlg)) continue;
    const dlgTxt = extractVisibleText(dlg, maxTextChars + 1, false);
    if (dlgTxt) textChunks.push(dlgTxt);
   }
   baseText = textChunks.join("\n\n");
   if (!baseText && body) {
    baseText = body.innerText || "";
   }
  } else {
   baseText = body?.innerText || "";
  }
  const extra = shadowTexts.length ? ("\n" + shadowTexts.join("\n")) : "";
  const combined = baseText + extra;
  if (combined.length > maxTextChars) {
   textTruncated = true;
   text = combined.slice(0, maxTextChars);
  } else {
   text = combined;
  }
 }
 return { text, textTruncated, controls, totalControls, filteredControls, scope: scopeMode, viewport };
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
