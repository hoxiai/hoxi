export function decodeConnectionCode(code) {
  const raw = atob(code.replace(/-/g, "+").replace(/_/g, "/"));
  const url = new URL(raw);
  if (url.protocol !== "http:" || url.hostname !== "127.0.0.1" || !url.port ||
      url.pathname !== "/api/hoxi/browser/extension" || url.search || url.username || url.password ||
      !/^#[a-f0-9]{64}$/.test(url.hash)) throw new Error("Invalid local Hoxi connection code");
  const token = url.hash.slice(1);
  url.hash = "";
  url.protocol = "ws:";
  return { url: url.href, token };
}

export function allowedURL(raw) {
  if (raw === "about:blank") return true;
  try { const u = new URL(raw); return ["https:", "http:"].includes(u.protocol) && !u.username && !u.password; }
  catch { return false; }
}

// Executed in the selected page, with no extension or Hoxi credentials in scope.
// Traverses open Shadow DOM, ranks viewport controls first, binds WeakRef handles
// without mutating the DOM, and omits password/sensitive input values.
export function snapshot(opts) {
  const maxCount = Math.max(0, Math.min(200, (opts && opts.maxCount) || 200));
  const viewportOnly = Boolean(opts && opts.viewportOnly);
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
  const CURSOR_TAGS = new Set(["div", "span", "li", "p", "td", "article", "section", "img", "svg"]);
  const CONTEXT_SEL = 'tr,[role="row"],li,[role="listitem"],dialog,[role="dialog"],[role="alertdialog"],form,nav,header,footer,aside,section[aria-label],section[aria-labelledby]';
  const SENSITIVE_RE = /(passw|pwd|secret|token|apikey|api_key|private.?key|access.?key|auth.?token|bearer|cookie|session.?id|otp|totp|cvv|cvc|ssn|\bpin\b|credit.?card|card.?number)/i;
  const SECRET_VALUE_RE = /^(sk-[A-Za-z0-9_-]{12,}|gh[pousr]_[A-Za-z0-9]{16,}|AKIA[0-9A-Z]{12,}|AIza[0-9A-Za-z_-]{20,}|xox[baprs]-[0-9A-Za-z-]{16,}|-----BEGIN [A-Z ]+PRIVATE KEY-----)/;

  const clean = (s, max) => (typeof s === "string" ? s.replace(/\s+/g, " ").trim().slice(0, max) : "");

  function selectorInRoot(el, root) {
    const parts = [];
    let cur = el;
    while (cur && cur.nodeType === 1) {
      let part = cur.localName;
      if (cur.id) {
        const id = "#" + CSS.escape(cur.id);
        try {
          if (root.querySelectorAll(id).length === 1) { parts.unshift(id); break; }
        } catch { /* ignore */ }
      }
      const parent = cur.parentElement;
      if (parent) {
        const peers = [...parent.children].filter(x => x.localName === cur.localName);
        if (peers.length > 1) part += `:nth-of-type(${peers.indexOf(cur) + 1})`;
      }
      parts.unshift(part);
      cur = parent;
    }
    return parts.join(" > ").slice(0, 2048);
  }

  function isSensitive(el) {
    const tp = typeof el.type === "string" ? el.type.trim().toLowerCase() : "";
    if (tp === "password") return true;
    const ac = (el.getAttribute?.("autocomplete") || "").toLowerCase();
    if (ac.includes("password") || ac.includes("one-time-code") || ac.includes("cc-")) return true;
    const hint = [el.name, el.id, el.getAttribute?.("aria-label"), el.getAttribute?.("placeholder")].filter(Boolean).join(" ");
    return SENSITIVE_RE.test(hint);
  }

  function labelText(el, root) {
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
  }

  function ancestorContext(el, ownText) {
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
  }

  function isVisible(el) {
    const rects = el.getClientRects();
    if (!rects || !rects.length) return null;
    const r = el.getBoundingClientRect();
    if (r.width < 1 || r.height < 1) return null;
    const cs = getComputedStyle(el);
    if (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse") return null;
    if (parseFloat(cs.opacity) <= 0.01) return null;
    try { if (el.closest && el.closest("[inert]")) return null; } catch { /* ignore */ }
    return { r, cs };
  }

  const SKIP_TEXT_TAGS = new Set(["style", "script", "noscript", "template"]);
  const candidates = [];
  const seen = new Set();
  const shadowTexts = [];

  function extractVisibleShadowText(shadowRoot, budget) {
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
        } catch { /* ignore */ }
      }
      if (nt === 1 || nt === 11) {
        for (let child = node.firstChild; child && total < budget; child = child.nextSibling) {
          walkNodes(child);
        }
      }
    };
    walkNodes(shadowRoot);
    return parts.join(" ").slice(0, budget);
  }

  function collectRoot(root, shadowPath, depth) {
    if (!root || depth > 5) return;
    const all = root.querySelectorAll ? root.querySelectorAll("*") : [];
    for (let i = 0; i < all.length; i++) {
      const el = all[i];
      if (el.shadowRoot) {
        const hostSel = selectorInRoot(el, root);
        const st = extractVisibleShadowText(el.shadowRoot, 4096);
        if (st) shadowTexts.push(st);
        collectRoot(el.shadowRoot, shadowPath.concat(hostSel), depth + 1);
      }
      if (seen.has(el)) continue;
      let matched = false;
      try { matched = el.matches(INTERACTIVE_SEL); } catch { /* ignore */ }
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
        if (!labelText(el, root)) continue;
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
      candidates.push({ el, root, shadowPath, r, inVP, dist: Math.hypot(cx - vw / 2, cy - vh / 2), order: candidates.length });
    }
  }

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

  let activeEl = document.activeElement;
  while (activeEl && activeEl.shadowRoot && activeEl.shadowRoot.activeElement) activeEl = activeEl.shadowRoot.activeElement;

  const controls = [];
  for (let i = 0; i < picked.length; i++) {
    const c = picked[i];
    const el = c.el;
    const ref = "@e" + (i + 1);
    refMap.set(ref, new WeakRef(el));
    const txt = labelText(el, c.root);
    const entry = {
      ref,
      selector: selectorInRoot(el, c.root),
      tag: el.localName,
      text: txt,
      box: [Math.round(c.r.left), Math.round(c.r.top), Math.round(c.r.width), Math.round(c.r.height)],
    };
    if (c.shadowPath.length) entry.shadowPath = c.shadowPath;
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
      const selectOpts = Array.from(el.options || []).slice(0, 30).map(o => {
        const item = { value: clean(o.value, 80), text: clean(o.label || o.text, 80) };
        if (o.selected) item.selected = true;
        return item;
      });
      if (selectOpts.length) entry.options = selectOpts;
      const selOpt = el.selectedOptions && el.selectedOptions[0];
      if (selOpt) entry.value = clean(selOpt.value || selOpt.text, 120);
    }
    const ctx = ancestorContext(el, txt);
    if (ctx) entry.context = ctx;
    controls.push(entry);
  }
  const baseText = document.body?.innerText || "";
  const extra = shadowTexts.length ? ("\n" + shadowTexts.join("\n")) : "";
  return { text: (baseText + extra).slice(0, 32768), controls, totalControls, viewport };
}

export function findPageElement(opts) {
  function parseTextSel(raw) {
    const s = typeof raw === "string" ? raw.trim() : "";
    if (!s) return null;
    if (/^text=/i.test(s)) {
      let body = s.slice(5).trim(), exact = false;
      if (body.length >= 2 && ((body[0] === '"' && body[body.length - 1] === '"') || (body[0] === "'" && body[body.length - 1] === "'"))) {
        exact = true; body = body.slice(1, -1);
      }
      return { base: "*", needle: body.replace(/\\(["'\\])/g, "$1").replace(/\s+/g, " ").trim(), exact };
    }
    const m = s.match(/^(.*?):(has-text|text-is|text)\(\s*(?:"((?:\\.|[^"\\])*)"|'((?:\\.|[^'\\])*)'|([^)]+))\s*\)$/i);
    if (!m) return null;
    const rawNeedle = m[3] !== undefined ? m[3] : (m[4] !== undefined ? m[4] : (m[5] || ""));
    return { base: (m[1] || "").trim() || "*", needle: rawNeedle.replace(/\\(["'\\])/g, "$1").replace(/\s+/g, " ").trim(), exact: m[2].toLowerCase() === "text-is" };
  }
  function collectRoots(root, out, depth) {
    if (!root || depth > 5) return;
    out.push(root);
    const all = root.querySelectorAll ? root.querySelectorAll("*") : [];
    for (let i = 0; i < all.length; i++) if (all[i].shadowRoot) collectRoots(all[i].shadowRoot, out, depth + 1);
  }
  function queryOneRoot(root, sel, deep) {
    const spec = parseTextSel(sel);
    if (spec) {
      if (!spec.needle) return { el: null };
      const roots = [];
      if (deep) collectRoots(root, roots, 0); else roots.push(root);
      const needleLow = spec.needle.toLowerCase(), matches = [];
      for (const r of roots) {
        let list;
        try { list = r.querySelectorAll(spec.base); } catch (err) { return { invalid: String(err?.message || err) }; }
        for (let i = 0; i < list.length; i++) {
          const el = list[i];
          const tx = (el.innerText || el.textContent || "").replace(/\s+/g, " ").trim();
          const aria = (el.getAttribute?.("aria-label") || "").replace(/\s+/g, " ").trim();
          const val = (el.localName === "input" && (el.type === "submit" || el.type === "button" || el.type === "reset"))
            ? (el.value || "").replace(/\s+/g, " ").trim() : "";
          const texts = [tx, aria, val].filter(Boolean);
          let exactHit = false, subHit = false, minLen = Infinity;
          for (const s of texts) {
            const low = s.toLowerCase();
            if (s === spec.needle || low === needleLow) { exactHit = true; minLen = Math.min(minLen, s.length); break; }
            if (!spec.exact && low.includes(needleLow)) { subHit = true; minLen = Math.min(minLen, s.length); }
          }
          if (!exactHit && !subHit) continue;
          const vis = Boolean(el.getClientRects?.().length) && getComputedStyle(el).display !== "none" && getComputedStyle(el).visibility !== "hidden";
          const interactive = spec.base === "*" && Boolean(el.matches?.('a[href],button,input,select,textarea,summary,label,[role="button"],[role="link"],[role="tab"],[role="menuitem"],[role="option"],[role="radio"],[role="checkbox"],[tabindex]:not([tabindex="-1"])'));
          matches.push({ el, exactHit, vis, interactive, len: minLen });
        }
      }
      if (!matches.length) return { el: null };
      const set = new Set(matches.map(m => m.el));
      for (const m of matches) m.hasChild = [...set].some(o => o !== m.el && m.el.contains?.(o));
      matches.sort((a, b) => (b.vis - a.vis) || (b.exactHit - a.exactHit) || (b.interactive - a.interactive) || (a.hasChild - b.hasChild) || (a.len - b.len));
      return { el: matches[0].el };
    }
    function dq(r) {
      let direct;
      try { direct = r.querySelector(sel); } catch (err) { return { invalid: String(err?.message || err) }; }
      if (direct) return { el: direct };
      if (!deep) return { el: null };
      const all = r.querySelectorAll ? r.querySelectorAll("*") : [];
      for (let i = 0; i < all.length; i++) {
        if (all[i].shadowRoot) { const hit = dq(all[i].shadowRoot); if (hit.invalid || hit.el) return hit; }
      }
      return { el: null };
    }
    return dq(root);
  }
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
      let h; try { h = root.querySelector(hostSel); } catch (err) { return { invalid: String(err?.message || err) }; }
      if (!h || !h.shadowRoot) return { el: null };
      root = h.shadowRoot;
    }
    return queryOneRoot(root, opts.selector, false);
  }
  if (typeof opts.selector === "string" && opts.selector.includes(">>>")) {
    const parts = opts.selector.split(">>>").map(s => s.trim()).filter(Boolean);
    for (let i = 0; i < parts.length - 1; i++) {
      let h; try { h = root.querySelector(parts[i]); } catch (err) { return { invalid: String(err?.message || err) }; }
      if (!h || !h.shadowRoot) return { el: null };
      root = h.shadowRoot;
    }
    return queryOneRoot(root, parts[parts.length - 1], false);
  }
  return queryOneRoot(document, opts.selector, true);
}

export function locatePageElement(opts, findFn = findPageElement) {
  const found = findFn(opts);
  if (found.stale) return { status: "stale" };
  if (found.invalid) return { status: "invalid_selector", blocker: found.invalid };
  const el = found.el;
  if (!el) return { status: "not_found" };
  if (opts.scroll) {
    try { el.scrollIntoView({ block: "center", inline: "center", behavior: "instant" }); }
    catch { try { el.scrollIntoView({ block: "center", inline: "center" }); } catch { /* ignore */ } }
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
  const clampX = x => Math.max(0.5, Math.min(Math.max(1, vw - 0.5), x));
  const clampY = y => Math.max(0.5, Math.min(Math.max(1, vh - 0.5), y));
  const cx = clampX(r.left + r.width / 2);
  const cy = clampY(r.top + r.height / 2);
  let focused = false;
  if (opts.focus) {
    try { el.focus({ preventScroll: true }); } catch { try { el.focus(); } catch { /* ignore */ } }
    let active = document.activeElement;
    while (active && active.shadowRoot && active.shadowRoot.activeElement) active = active.shadowRoot.activeElement;
    focused = active === el || (el.contains && el.contains(active));
  }
  let chosenX = cx, chosenY = cy;
  if (opts.checkOcclusion) {
    const deepHit = (x, y) => {
      let hit = document.elementFromPoint(x, y);
      let d = 0;
      while (hit && hit.shadowRoot && d < 6) {
        const inner = hit.shadowRoot.elementFromPoint(x, y);
        if (!inner || inner === hit) break;
        hit = inner; d++;
      }
      return hit;
    };
    const belongsTo = hit => {
      if (!hit) return false;
      if (hit === el || el.contains?.(hit)) return true;
      if (el.labels && Array.from(el.labels).some(l => l === hit || l.contains?.(hit))) return true;
      if (el.id) { const lbl = hit.closest?.("label"); if (lbl && lbl.htmlFor === el.id) return true; }
      const rn = el.getRootNode?.();
      return Boolean(rn && rn.host && (hit === rn.host || (rn.host.contains?.(hit) && hit.shadowRoot)));
    };
    const dx = Math.min(r.width * 0.22, 24), dy = Math.min(r.height * 0.22, 16);
    const pts = [[cx, cy]];
    if (r.width >= 12 && r.height >= 12) {
      pts.push([clampX(cx - dx), clampY(cy - dy)], [clampX(cx + dx), clampY(cy - dy)], [clampX(cx - dx), clampY(cy + dy)], [clampX(cx + dx), clampY(cy + dy)]);
    }
    let okPt = null, blocker = null;
    for (const [px, py] of pts) {
      const hit = deepHit(px, py);
      if (belongsTo(hit)) { okPt = [px, py]; break; }
      if (!blocker && hit) blocker = hit;
    }
    if (!okPt) {
      const desc = blocker ? `<${blocker.localName || "element"}${blocker.id ? "#" + blocker.id : ""}>` : "overlay";
      return { status: "obscured", x: cx, y: cy, blocker: desc };
    }
    chosenX = okPt[0]; chosenY = okPt[1];
  }
  return { status: "ok", x: chosenX, y: chosenY, focused, isContentEditable: Boolean(el.isContentEditable) };
}

export function selectPageOption(opts, findFn = findPageElement) {
  const found = findFn(opts);
  if (found.stale) throw new Error(`Snapshot ref ${opts.refKey} is stale; call snapshot again`);
  if (found.invalid) throw new Error(`Invalid selector "${opts.selector}" (${found.invalid})`);
  const el = found.el;
  if (!el) throw new Error("Element not found");
  if (!(el instanceof HTMLSelectElement)) throw new Error("Target element is not a native <select>");
  const want = String(opts.want || "");
  const wl = want.trim().toLowerCase();
  const optsList = Array.from(el.options);
  const hit = optsList.find(o => o.value === want)
    || optsList.find(o => (o.label || "").trim() === want.trim() || (o.text || "").trim() === want.trim())
    || optsList.find(o => o.value.toLowerCase() === wl || (o.label || "").trim().toLowerCase() === wl || (o.text || "").trim().toLowerCase() === wl);
  if (!hit) throw new Error("Option not found: " + want);
  el.value = hit.value;
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
  return { selectedValue: hit.value, selectedText: (hit.label || hit.text || "").trim() };
}

export function findUploadFileInput(opts, findFn = findPageElement) {
  const found = findFn(opts);
  if (found.stale) throw new Error(`Snapshot ref ${opts.refKey} is stale`);
  if (found.invalid) throw new Error(`Invalid selector "${opts.selector}" (${found.invalid})`);
  const el = found.el;
  if (!el) return null;
  if (!(el instanceof HTMLInputElement) || (el.type || "").toLowerCase() !== "file") {
    throw new Error('Target element is not an <input type="file">');
  }
  if (el.disabled) throw new Error("Target file input is disabled");
  if (opts.fileCount > 1 && !el.multiple) throw new Error("Target file input does not accept multiple files");
  return el;
}

export function clearActiveInput() {
  let el = document.activeElement;
  while (el && el.shadowRoot && el.shadowRoot.activeElement) el = el.shadowRoot.activeElement;
  if (!el) return;
  if (el instanceof HTMLInputElement) {
    const d = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value");
    if (d && d.set) d.set.call(el, ""); else el.value = "";
    el.dispatchEvent(new Event("input", { bubbles: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
  } else if (el instanceof HTMLTextAreaElement) {
    const d = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value");
    if (d && d.set) d.set.call(el, ""); else el.value = "";
    el.dispatchEvent(new Event("input", { bubbles: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
  } else if (el.isContentEditable) {
    el.textContent = "";
    el.dispatchEvent(new Event("input", { bubbles: true }));
  }
}

export function checkPageText(want) {
  const skipTags = new Set(["style", "script", "noscript", "template"]);
  const shadowHasText = (shadowRoot) => {
    const parts = [];
    const walk = (node) => {
      if (!node) return;
      if (node.nodeType === 3) {
        const s = (node.nodeValue || "").replace(/\s+/g, " ").trim();
        if (s) parts.push(s);
        return;
      }
      if (node.nodeType === 1) {
        const tag = (node.localName || node.tagName || "").toLowerCase();
        if (skipTags.has(tag) || node.hidden) return;
        try {
          const cs = getComputedStyle(node);
          if (cs && (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse")) return;
        } catch { /* ignore */ }
      }
      if (node.nodeType === 1 || node.nodeType === 11) {
        for (let c = node.firstChild; c; c = c.nextSibling) walk(c);
      }
    };
    walk(shadowRoot);
    return parts.join(" ").includes(want);
  };
  const check = (root, depth) => {
    if (!root || depth > 5) return false;
    if (root === document && (document.body?.innerText || "").includes(want)) return true;
    const all = root.querySelectorAll ? root.querySelectorAll("*") : [];
    for (let i = 0; i < all.length; i++) {
      if (all[i].shadowRoot) {
        if (shadowHasText(all[i].shadowRoot)) return true;
        if (check(all[i].shadowRoot, depth + 1)) return true;
      }
    }
    return false;
  };
  return check(document, 0);
}

export function buildLocateElementExpr(opts) {
  return `(${locatePageElement.toString()})(${JSON.stringify(opts)}, ${findPageElement.toString()})`;
}

export function buildSelectOptionExpr(opts) {
  return `(${selectPageOption.toString()})(${JSON.stringify(opts)}, ${findPageElement.toString()})`;
}

export function buildUploadInputExpr(opts) {
  return `(${findUploadFileInput.toString()})(${JSON.stringify(opts)}, ${findPageElement.toString()})`;
}

const MAX_VIEWPORT_DIM = 4096;
const MAX_VIEWPORT_PIXELS = 8388608;
export const FULL_PAGE_HEIGHT_EXPR = "(()=>{const d=document.documentElement,b=document.body;return Math.max(d?d.scrollHeight:0,b?b.scrollHeight:0,d?d.offsetHeight:0)||0})()";

export function parseViewport(a) {
  if (!a || typeof a !== "object") return null;
  const size = value => Number.isInteger(value) && value >= 1 && value <= MAX_VIEWPORT_DIM;
  const scale = a.deviceScaleFactor === undefined || a.deviceScaleFactor === null ? 1 : a.deviceScaleFactor;
  const fullPage = a.fullPage === undefined ? false : a.fullPage;
  if (!size(a.width) || !size(a.height) || typeof scale !== "number" || !Number.isFinite(scale) ||
    scale < 1 || scale > 2 || typeof fullPage !== "boolean" ||
    Math.ceil(a.width * scale) * Math.ceil(a.height * scale) > MAX_VIEWPORT_PIXELS) {
    return null;
  }
  return { width: a.width, height: a.height, deviceScaleFactor: scale, fullPage };
}

export function clampFullPageHeight(measured, width, deviceScaleFactor = 1, fallbackHeight = 1) {
  const base = Number.isFinite(measured) && measured > 0 ? Math.ceil(measured) : Math.ceil(fallbackHeight || 1);
  let height = Math.min(MAX_VIEWPORT_DIM, Math.max(1, base));
  const scale = Number.isFinite(deviceScaleFactor) && deviceScaleFactor >= 1 ? deviceScaleFactor : 1;
  if (Number.isFinite(width) && width > 0) {
    const scaledWidth = Math.ceil(width * scale);
    const maxHeight = Math.floor(MAX_VIEWPORT_PIXELS / (scaledWidth * scale));
    if (maxHeight >= 1 && height > maxHeight) height = maxHeight;
    while (height > 1 && scaledWidth * Math.ceil(height * scale) > MAX_VIEWPORT_PIXELS) height -= 1;
  }
  return Math.max(1, height);
}

export function resolveRefTarget(link, raw) {
  const s = typeof raw === "string" ? raw.trim() : "";
  if (!s || !s.startsWith("@")) return { selector: s, shadowPath: [], refKey: "" };
  if (!/^@e([1-9][0-9]{0,2})$/.test(s)) throw new Error(`Invalid snapshot ref ${s}`);
  const hit = link.snapshotRefs?.get(link.tabID)?.get(s);
  if (!hit) throw new Error(`Snapshot ref ${s} not found or expired; call snapshot first`);
  return typeof hit === "string" ? { selector: hit, shadowPath: [], refKey: s } : { ...hit, refKey: s };
}

const MOUSE_TYPES = new Set(["mousePressed", "mouseMoved", "mouseReleased"]);
export const MOUSE_BUTTONS = new Set(["none", "left", "middle", "right"]);

export function validatePointerInput(a) {
  const bounded = (value, max) => Number.isInteger(value) && value >= 0 && value <= max;
  const coordinate = value => Number.isFinite(value) && value >= 0 && value <= 16384;
  if (!MOUSE_TYPES.has(a.type) || !MOUSE_BUTTONS.has(a.button) || !coordinate(a.x) || !coordinate(a.y) ||
    !bounded(a.buttons, 7) || !bounded(a.clickCount, 3) || !bounded(a.modifiers, 15)) {
    throw new Error("Invalid pointer input");
  }
  return {
    type: a.type, x: a.x, y: a.y, button: a.button,
    buttons: a.buttons, clickCount: a.clickCount, modifiers: a.modifiers,
  };
}

export function storeSnapshotRefs(link, snap) {
  if (!link.snapshotRefs) link.snapshotRefs = new Map();
  const map = new Map();
  const boxes = [];
  const annotatedControls = [];
  for (const c of snap?.controls || []) {
    if (c?.ref && c?.selector) map.set(c.ref, { selector: c.selector, shadowPath: c.shadowPath || [] });
    if (c?.ref && Array.isArray(c.box) && c.box.length === 4) {
      boxes.push({ ref: c.ref, x: c.box[0], y: c.box[1], w: c.box[2], h: c.box[3] });
      annotatedControls.push({ ref: c.ref, tag: c.tag, ...(c.role ? { role: c.role } : {}), text: c.text });
    }
  }
  link.snapshotRefs.set(link.tabID, map);
  return { boxes, annotatedControls };
}

export function isValidSnapshotRef(raw) {
  return /^@e([1-9][0-9]{0,2})$/.test(String(raw || "").trim());
}

export function validateZoomInput(a) {
  if (![a.x, a.y, a.scaleFactor].every(Number.isFinite) ||
    a.x < 0 || a.y < 0 || a.x > 16384 || a.y > 16384 || a.scaleFactor < 0.25 || a.scaleFactor > 4) {
    throw new Error("Invalid zoom input");
  }
}

export function renderPageAnnotations(boxes) {
  const ID = "__hoxi_som_overlay";
  const old = document.getElementById(ID);
  if (old) old.remove();
  const host = document.createElement("div");
  host.id = ID;
  host.style.cssText = "position:fixed;inset:0;pointer-events:none;z-index:2147483647;overflow:hidden;";
  const shadow = host.attachShadow ? host.attachShadow({ mode: "open" }) : host;
  const palette = ["#e11d48", "#2563eb", "#059669", "#d97706", "#7c3aed", "#0891b2"];
  for (let i = 0; i < boxes.length; i++) {
    const item = boxes[i];
    const color = palette[i % palette.length];
    const rect = document.createElement("div");
    rect.style.cssText = `position:fixed;box-sizing:border-box;pointer-events:none;border:2px solid ${color};border-radius:3px;left:${item.x}px;top:${item.y}px;width:${Math.max(4, item.w)}px;height:${Math.max(4, item.h)}px;`;
    const tag = document.createElement("span");
    tag.textContent = item.ref;
    tag.style.cssText = `position:absolute;left:-2px;top:${item.y >= 18 ? "-18px" : "0px"};background:${color};color:#fff;font:700 11px/15px ui-monospace,SFMono-Regular,Menlo,monospace;padding:1px 4px;border-radius:2px;white-space:nowrap;box-shadow:0 1px 2px rgba(0,0,0,.35);`;
    rect.appendChild(tag);
    shadow.appendChild(rect);
  }
  (document.documentElement || document.body).appendChild(host);
  return boxes.length;
}

export function removePageAnnotations() {
  const el = document.getElementById("__hoxi_som_overlay");
  if (el) el.remove();
  return true;
}

