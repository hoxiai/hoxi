import { browserClipboard } from "./clipboard.js";
import { clearDiagnostics, deleteTabDiagnostics, getDiagnostics, observeDiagnostics } from "./diagnostics.js";
import { allowedURL, decodeConnectionCode, snapshot } from "./protocol.js";
import {
  beginNavigation,
  cachedNavigationState,
  deleteTabNavigation,
  finishNavigationCommand,
  observeNavigation,
  setNavigationReady,
  setTabMainFrame,
  stopNavigation,
} from "./navigation.js";

let current = null;
let savedEndpoint = null;
const send = (link, method, params = {}) => chrome.debugger.sendCommand({ tabId: link.tabID }, method, params);

const MAX_VIEWPORT_DIM = 4096;
const MAX_VIEWPORT_PIXELS = 8388608;
export const FULL_PAGE_HEIGHT_EXPR = "(()=>{const d=document.documentElement,b=document.body;return Math.max(d?d.scrollHeight:0,b?b.scrollHeight:0,d?d.offsetHeight:0)||0})()";

const MODIFIER_FLAGS = { Alt: 1, Control: 2, Meta: 4, Shift: 8 };

const NAMED_KEYS = {
  Enter: { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 },
  Tab: { key: "Tab", code: "Tab", windowsVirtualKeyCode: 9 },
  Backspace: { key: "Backspace", code: "Backspace", windowsVirtualKeyCode: 8 },
  Escape: { key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 },
  Delete: { key: "Delete", code: "Delete", windowsVirtualKeyCode: 46 },
  Insert: { key: "Insert", code: "Insert", windowsVirtualKeyCode: 45 },
  ArrowLeft: { key: "ArrowLeft", code: "ArrowLeft", windowsVirtualKeyCode: 37 },
  ArrowUp: { key: "ArrowUp", code: "ArrowUp", windowsVirtualKeyCode: 38 },
  ArrowRight: { key: "ArrowRight", code: "ArrowRight", windowsVirtualKeyCode: 39 },
  ArrowDown: { key: "ArrowDown", code: "ArrowDown", windowsVirtualKeyCode: 40 },
  Home: { key: "Home", code: "Home", windowsVirtualKeyCode: 36 },
  End: { key: "End", code: "End", windowsVirtualKeyCode: 35 },
  PageUp: { key: "PageUp", code: "PageUp", windowsVirtualKeyCode: 33 },
  PageDown: { key: "PageDown", code: "PageDown", windowsVirtualKeyCode: 34 },
  Space: { key: " ", code: "Space", windowsVirtualKeyCode: 32 },
  " ": { key: " ", code: "Space", windowsVirtualKeyCode: 32 },
  F1: { key: "F1", code: "F1", windowsVirtualKeyCode: 112 },
  F2: { key: "F2", code: "F2", windowsVirtualKeyCode: 113 },
  F3: { key: "F3", code: "F3", windowsVirtualKeyCode: 114 },
  F4: { key: "F4", code: "F4", windowsVirtualKeyCode: 115 },
  F5: { key: "F5", code: "F5", windowsVirtualKeyCode: 116 },
  F6: { key: "F6", code: "F6", windowsVirtualKeyCode: 117 },
  F7: { key: "F7", code: "F7", windowsVirtualKeyCode: 118 },
  F8: { key: "F8", code: "F8", windowsVirtualKeyCode: 119 },
  F9: { key: "F9", code: "F9", windowsVirtualKeyCode: 120 },
  F10: { key: "F10", code: "F10", windowsVirtualKeyCode: 121 },
  F11: { key: "F11", code: "F11", windowsVirtualKeyCode: 122 },
  F12: { key: "F12", code: "F12", windowsVirtualKeyCode: 123 },
};

const PUNCTUATION_KEYS = {
  ")": { code: "Digit0", windowsVirtualKeyCode: 48 },
  "!": { code: "Digit1", windowsVirtualKeyCode: 49 },
  "@": { code: "Digit2", windowsVirtualKeyCode: 50 },
  "#": { code: "Digit3", windowsVirtualKeyCode: 51 },
  "$": { code: "Digit4", windowsVirtualKeyCode: 52 },
  "%": { code: "Digit5", windowsVirtualKeyCode: 53 },
  "^": { code: "Digit6", windowsVirtualKeyCode: 54 },
  "&": { code: "Digit7", windowsVirtualKeyCode: 55 },
  "*": { code: "Digit8", windowsVirtualKeyCode: 56 },
  "(": { code: "Digit9", windowsVirtualKeyCode: 57 },
  ";": { code: "Semicolon", windowsVirtualKeyCode: 186 },
  ":": { code: "Semicolon", windowsVirtualKeyCode: 186 },
  "=": { code: "Equal", windowsVirtualKeyCode: 187 },
  "+": { code: "Equal", windowsVirtualKeyCode: 187 },
  ",": { code: "Comma", windowsVirtualKeyCode: 188 },
  "<": { code: "Comma", windowsVirtualKeyCode: 188 },
  "-": { code: "Minus", windowsVirtualKeyCode: 189 },
  "_": { code: "Minus", windowsVirtualKeyCode: 189 },
  ".": { code: "Period", windowsVirtualKeyCode: 190 },
  ">": { code: "Period", windowsVirtualKeyCode: 190 },
  "/": { code: "Slash", windowsVirtualKeyCode: 191 },
  "?": { code: "Slash", windowsVirtualKeyCode: 191 },
  "`": { code: "Backquote", windowsVirtualKeyCode: 192 },
  "~": { code: "Backquote", windowsVirtualKeyCode: 192 },
  "[": { code: "BracketLeft", windowsVirtualKeyCode: 219 },
  "{": { code: "BracketLeft", windowsVirtualKeyCode: 219 },
  "\\": { code: "Backslash", windowsVirtualKeyCode: 220 },
  "|": { code: "Backslash", windowsVirtualKeyCode: 220 },
  "]": { code: "BracketRight", windowsVirtualKeyCode: 221 },
  "}": { code: "BracketRight", windowsVirtualKeyCode: 221 },
  "'": { code: "Quote", windowsVirtualKeyCode: 222 },
  '"': { code: "Quote", windowsVirtualKeyCode: 222 },
};

export function resolveKeyChord(chord) {
  if (typeof chord !== "string" || !chord) throw new Error("Unsupported key");
  const parts = chord === "+" ? ["+"] : chord.endsWith("++") ? [...chord.slice(0, -2).split("+"), "+"] : chord.split("+");
  const name = parts.pop();
  if (!name) throw new Error("Unsupported key");
  let modifiers = 0;
  for (const part of parts) {
    const flag = Object.hasOwn(MODIFIER_FLAGS, part) ? MODIFIER_FLAGS[part] : 0;
    if (!flag || (modifiers & flag)) throw new Error("Invalid key modifier");
    modifiers |= flag;
  }
  let mapped = Object.hasOwn(NAMED_KEYS, name) ? NAMED_KEYS[name] : null;
  if (!mapped) {
    if (/^[a-zA-Z]$/.test(name)) {
      const upper = name.toUpperCase();
      mapped = { key: name, code: `Key${upper}`, windowsVirtualKeyCode: upper.charCodeAt(0) };
    } else if (/^[0-9]$/.test(name)) {
      mapped = { key: name, code: `Digit${name}`, windowsVirtualKeyCode: name.charCodeAt(0) };
    } else if (Object.hasOwn(PUNCTUATION_KEYS, name)) {
      mapped = { key: name, ...PUNCTUATION_KEYS[name] };
    }
  }
  if (!mapped) throw new Error("Unsupported key");
  const lower = mapped.key.toLowerCase();
  let commands;
  if ((modifiers === 2 || modifiers === 4) && lower === "a") {
    commands = ["selectAll"];
  } else if ((modifiers === 2 || modifiers === 4) && lower === "z") {
    commands = ["undo"];
  } else if ((modifiers === (2 | 8) || modifiers === (4 | 8)) && lower === "z") {
    commands = ["redo"];
  }
  const hasNonShiftModifier = (modifiers & (1 | 2 | 4)) !== 0;
  const text = !hasNonShiftModifier && (mapped.key.length === 1 || mapped.key === "Enter")
    ? (mapped.key === "Enter" ? "\r" : mapped.key)
    : undefined;
  return {
    key: mapped.key,
    code: mapped.code,
    modifiers,
    windowsVirtualKeyCode: mapped.windowsVirtualKeyCode,
    ...(text !== undefined ? { text } : {}),
    ...(commands ? { commands } : {}),
  };
}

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

async function loadSavedEndpoint() {
  if (savedEndpoint) return savedEndpoint;
  try {
    const stored = await chrome.storage?.local?.get?.("hoxiEndpoint");
    if (stored?.hoxiEndpoint?.url && stored?.hoxiEndpoint?.token) {
      savedEndpoint = stored.hoxiEndpoint;
    }
  } catch { /* storage unavailable */ }
  return savedEndpoint;
}

async function persistEndpoint(url, token) {
  if (!url || typeof token !== "string" || token.length !== 64) return;
  savedEndpoint = { url, token };
  try { await chrome.storage?.local?.set?.({ hoxiEndpoint: savedEndpoint }); } catch { /* ignore */ }
}

function cleanupTabState(link, tabID) {
  link.tabs.delete(tabID);
  link.snapshotRefs?.delete(tabID);
  deleteTabDiagnostics(link, tabID);
  deleteTabNavigation(link, tabID);
}

function fallbackTabID(link) {
  if (link.tabs.has(link.rootTabID)) return link.rootTabID;
  return link.tabs.keys().next().value;
}

async function activateTab(link, tabID) {
  link.tabID = tabID;
  const existing = link.tabs.get(tabID);
  link.mainFrame = existing?.mainFrame;
  try {
    const frame = await chrome.debugger.sendCommand({ tabId: tabID }, "Page.getFrameTree");
    const mainFrame = frame?.frameTree?.frame?.id;
    if (mainFrame) {
      link.mainFrame = mainFrame;
      if (existing) existing.mainFrame = mainFrame;
      setTabMainFrame(link, tabID, mainFrame);
    }
  } catch { /* ignore */ }
  try { await chrome.tabs.update?.(tabID, { active: true }); } catch { /* ignore */ }
}

async function detachOwnedTab(link, tabID) {
  if (!link.attachedTabs.delete(tabID)) return;
  try { await chrome.debugger.detach({ tabId: tabID }); } catch { /* already detached */ }
}

async function attachTab(link, tabID, title = "", url = "") {
  if (!link || link.closed || current !== link) throw new Error("Chrome connection ended");
  if (link.attachingTabs.has(tabID)) return link.attachingTabs.get(tabID);
  if (link.tabs.has(tabID)) return;
  const checkAttachment = () => {
    if (link.closed || current !== link || !link.attachedTabs.has(tabID)) {
      throw new Error("Chrome connection ended");
    }
  };
  const task = (async () => {
    try {
      await chrome.debugger.attach({ tabId: tabID }, "1.3");
      link.attachedTabs.add(tabID);
      for (const method of ["Page.enable", "Network.enable", "Runtime.enable"]) {
        checkAttachment();
        await chrome.debugger.sendCommand({ tabId: tabID }, method);
      }
      checkAttachment();
      const frame = await chrome.debugger.sendCommand({ tabId: tabID }, "Page.getFrameTree");
      checkAttachment();
      const mainFrame = frame?.frameTree?.frame?.id;
      link.tabs.set(tabID, { id: String(tabID), title, url, mainFrame });
      if (mainFrame) setTabMainFrame(link, tabID, mainFrame);
      if (link.tabID === tabID) link.mainFrame = mainFrame;
      if (link.viewport) {
        await applyViewport(link, tabID);
        checkAttachment();
      }
    } catch (error) {
      cleanupTabState(link, tabID);
      await detachOwnedTab(link, tabID);
      throw error;
    } finally {
      link.attachingTabs.delete(tabID);
    }
  })();
  link.attachingTabs.set(tabID, task);
  return task;
}

async function measureFullPageHeight(tabID, viewport) {
  try {
    const res = await chrome.debugger.sendCommand({ tabId: tabID }, "Runtime.evaluate",
      { expression: FULL_PAGE_HEIGHT_EXPR, returnByValue: true });
    if (!res?.exceptionDetails) {
      return clampFullPageHeight(res?.result?.value, viewport.width, viewport.deviceScaleFactor, viewport.height);
    }
  } catch { /* fallback to requested height */ }
  return clampFullPageHeight(0, viewport.width, viewport.deviceScaleFactor, viewport.height);
}

// Hoxi asks linked tabs to render at its inspector's size, like its own
// browser. Detaching the debugger drops the override, restoring the tab.
async function applyViewport(link, tabID) {
  const target = { tabId: tabID };
  if (!link.viewport) return chrome.debugger.sendCommand(target, "Emulation.clearDeviceMetricsOverride");
  const height = link.viewport.fullPage
    ? await measureFullPageHeight(tabID, link.viewport)
    : link.viewport.height;
  return chrome.debugger.sendCommand(target, "Emulation.setDeviceMetricsOverride", {
    width: link.viewport.width,
    height,
    deviceScaleFactor: link.viewport.deviceScaleFactor,
    mobile: false,
  });
}

async function setViewport(link, viewport) {
  link.viewport = viewport;
  for (const id of link.tabs.keys()) {
    try { await applyViewport(link, id); }
    catch (error) { if (id === link.tabID) throw error; }
  }
}

async function disconnect(link = current) {
  if (!link || link.closed) return;
  link.closed = true;
  clearInterval(link.heartbeat);
  link.socket?.close();
  // Revoke ownership before detach so a late setup failure cannot detach a
  // newer link on this tab. A not-yet-finished attach cleans itself up on return.
  await Promise.all([...link.attachedTabs].map(id => detachOwnedTab(link, id)));
  if (current === link) current = null;
}

async function handleDebuggerDetach(link, tabID) {
  if (!link || link.closed || !link.attachedTabs.delete(tabID) || !link.tabs.has(tabID)) return;
  if (link.rootTabID === tabID || link.tabs.size <= 1) {
    await disconnect(link);
    return;
  }
  cleanupTabState(link, tabID);
  if (link.tabID === tabID) {
    const nextID = fallbackTabID(link);
    if (nextID === undefined) {
      await disconnect(link);
      return;
    }
    await activateTab(link, nextID);
  }
}

async function evaluate(link, expression) {
  const result = await send(link, "Runtime.evaluate", { expression, returnByValue: true });
  if (result.exceptionDetails) throw new Error(result.exceptionDetails.text || "Page JavaScript failed");
  return result.result.value;
}

async function state(link) {
  const tab = await chrome.tabs.get(link.tabID);
  // activeTab metadata access can expire after a cross-origin navigation;
  // the explicitly attached debugger remains bound to the selected tab.
  const metadata = await evaluate(link, "({url:location.href,title:document.title})");
  const existing = link.tabs.get(link.tabID) || {};
  link.tabs.set(link.tabID, { ...existing, id: String(tab.id), title: metadata.title || "", url: metadata.url || "" });
  const tabs = [...link.tabs.values()].map(({ id, title, url }) => ({ id, title, url }));
  link.lastState = { url: metadata.url || "", title: metadata.title || "", tabID: String(tab.id), tabs };
  return cachedNavigationState(link, link.tabID);
}

function resolveRefSelector(link, raw) {
  const s = typeof raw === "string" ? raw.trim() : "";
  if (!s || !s.startsWith("@")) return s;
  if (!/^@e([1-9][0-9]{0,2})$/.test(s)) throw new Error(`Invalid snapshot ref ${s}`);
  const hit = link.snapshotRefs?.get(link.tabID)?.get(s);
  if (!hit) throw new Error(`Snapshot ref ${s} not found or expired; call snapshot first`);
  return hit;
}

async function navigate(link, a) {
  if (a.action === "navigate" && !allowedURL(a.url)) throw new Error("Only HTTP(S) navigation is supported");
  const tabID = link.tabID;
  const sendTab = (method, params = {}) => chrome.debugger.sendCommand({ tabId: tabID }, method, params);
  link.snapshotRefs?.delete(tabID);
  const currentURL = link.tabs.get(tabID)?.url || (link.lastState?.tabID === String(tabID) ? link.lastState.url : "") || "";
  const generation = beginNavigation(link, a.url || currentURL, tabID);
  const command = async () => {
    if (a.action === "navigate") return sendTab("Page.navigate", { url: a.url });
    if (a.action === "reload") return sendTab("Page.reload");
    const history = await sendTab("Page.getNavigationHistory");
    const entry = history.entries[history.currentIndex + (a.action === "back" ? -1 : 1)];
    if (entry) return sendTab("Page.navigateToHistoryEntry", { entryId: entry.id });
    setNavigationReady(link, tabID);
  };
  if (a.async) {
    void command().then(
      result => finishNavigationCommand(link, generation, result, null, tabID),
      error => finishNavigationCommand(link, generation, null, error, tabID),
    );
    return cachedNavigationState(link, tabID);
  }
  try { const result = await command(); finishNavigationCommand(link, generation, result, null, tabID); }
  catch (error) { finishNavigationCommand(link, generation, null, error, tabID); throw error; }
  return state(link);
}

async function key(link, chord) {
  const resolved = resolveKeyChord(chord);
  const params = {
    key: resolved.key,
    code: resolved.code,
    modifiers: resolved.modifiers,
    windowsVirtualKeyCode: resolved.windowsVirtualKeyCode,
  };
  try {
    await send(link, "Input.dispatchKeyEvent", {
      ...params,
      type: "keyDown",
      ...(resolved.text !== undefined ? { text: resolved.text } : {}),
      ...(resolved.commands ? { commands: resolved.commands } : {}),
    });
  } finally {
    await send(link, "Input.dispatchKeyEvent", { ...params, type: "keyUp", modifiers: 0 });
  }
}

const MOUSE_TYPES = new Set(["mousePressed", "mouseMoved", "mouseReleased"]);
const MOUSE_BUTTONS = new Set(["none", "left", "middle", "right"]);

// Hoxi tracks held buttons and sends complete CDP mouse events; only forward
// well-formed ones.
async function pointer(link, a) {
  const bounded = (value, max) => Number.isInteger(value) && value >= 0 && value <= max;
  const coordinate = value => Number.isFinite(value) && value >= 0 && value <= 16384;
  if (!MOUSE_TYPES.has(a.type) || !MOUSE_BUTTONS.has(a.button) || !coordinate(a.x) || !coordinate(a.y) ||
    !bounded(a.buttons, 7) || !bounded(a.clickCount, 3) || !bounded(a.modifiers, 15)) throw new Error("Invalid pointer input");
  await send(link, "Input.dispatchMouseEvent", { type: a.type, x: a.x, y: a.y, button: a.button,
    buttons: a.buttons, clickCount: a.clickCount, modifiers: a.modifiers });
}

async function execute(link, a) {
  if (current !== link) throw new Error("Chrome connection ended");
  if (a.action === "tab_select") {
    if (a.tabID === String(link.tabID)) return state(link);
    const targetID = Number(a.tabID);
    if (!link.tabs.has(targetID)) {
      throw new Error("Chrome Link controls only the selected tab; choose another tab in the extension");
    }
    await activateTab(link, targetID);
    return state(link);
  }
  if (a.action === "tab_new") {
    const nextURL = a.url || "about:blank";
    if (!allowedURL(nextURL)) throw new Error("Only HTTP(S) navigation is supported");
    if (typeof chrome.tabs?.create !== "function") {
      throw new Error("Chrome Link controls only the selected tab; choose another tab in the extension");
    }
    const created = await chrome.tabs.create({ url: nextURL, active: true });
    await attachTab(link, created.id, created.title || "", created.url || nextURL);
    link.tabID = created.id;
    link.mainFrame = link.tabs.get(created.id)?.mainFrame;
    return state(link);
  }
  if (a.action === "tab_close") {
    const targetID = Number(a.tabID);
    if (targetID === link.rootTabID || !link.tabs.has(targetID) || typeof chrome.tabs?.remove !== "function") {
      throw new Error("Chrome Link controls only the selected tab; choose another tab in the extension");
    }
    cleanupTabState(link, targetID);
    await detachOwnedTab(link, targetID);
    await chrome.tabs.remove(targetID);
    if (link.tabID === targetID) {
      const nextID = fallbackTabID(link);
      if (nextID !== undefined) await activateTab(link, nextID);
    }
    return state(link);
  }
  switch (a.action) {
    case "state": break;
    case "focus": {
      const tab = await chrome.tabs.get(link.tabID);
      await chrome.tabs.update?.(link.tabID, { active: true });
      if (tab?.windowId !== undefined) await chrome.windows?.update?.(tab.windowId, { focused: true });
      break;
    }
    case "diagnostics":
      if (a.clear) clearDiagnostics(link, link.tabID);
      return { ...await state(link), diagnostics: getDiagnostics(link, link.tabID) };
    case "zoom_reset": await send(link, "Emulation.setPageScaleFactor", { pageScaleFactor: 1 }); break;
    case "resize": {
      const viewport = parseViewport(a);
      if (!viewport) throw new Error("Invalid viewport size");
      await setViewport(link, viewport);
      break;
    }
    case "viewport_reset": await setViewport(link, null); break;
    case "navigate": case "back": case "forward": case "reload": return navigate(link, a);
    case "stop_loading":
      stopNavigation(link, link.tabID);
      await send(link, "Page.stopLoading");
      return cachedNavigationState(link, link.tabID);
    case "click": {
      let point = { x: a.x || 0, y: a.y || 0 };
      if (a.selector) {
        const sel = resolveRefSelector(link, a.selector);
        point = await evaluate(link, `(()=>{const e=document.querySelector(${JSON.stringify(sel)});if(!e)throw new Error('Element not found');e.scrollIntoView({block:'center',inline:'center'});const r=e.getBoundingClientRect();return {x:r.x+r.width/2,y:r.y+r.height/2}})()`);
      }
      await send(link, "Input.dispatchMouseEvent", { type: "mousePressed", ...point, button: "left", clickCount: 1 });
      await send(link, "Input.dispatchMouseEvent", { type: "mouseReleased", ...point, button: "left", clickCount: 1 });
      break;
    }
    case "hover": {
      let point = { x: a.x || 0, y: a.y || 0 };
      if (a.selector) {
        const sel = resolveRefSelector(link, a.selector);
        point = await evaluate(link, `(()=>{const e=document.querySelector(${JSON.stringify(sel)});if(!e)throw new Error('Element not found');e.scrollIntoView({block:'center',inline:'center'});const r=e.getBoundingClientRect();return {x:r.x+r.width/2,y:r.y+r.height/2}})()`);
      }
      await send(link, "Input.dispatchMouseEvent", { type: "mouseMoved", ...point });
      break;
    }
    case "context": case "copy": case "paste": {
      if (![a.x ?? 0, a.y ?? 0].every(value => Number.isFinite(value) && value >= 0 && value <= 16384) ||
        (a.action === "paste" && (typeof a.text !== "string" || a.text.length > 65536))) throw new Error("Invalid clipboard input");
      const result = await evaluate(link, `(${browserClipboard.toString()})(${JSON.stringify(a.action)},${a.x ?? 0},${a.y ?? 0})`);
      if (a.action === "paste" && !result.clipboardError) await send(link, "Input.insertText", { text: a.text });
      return { ...await state(link), ...result };
    }
    case "type": {
      if (a.selector) {
        const sel = resolveRefSelector(link, a.selector);
        await evaluate(link, `(()=>{const e=document.querySelector(${JSON.stringify(sel)});if(!e)throw new Error('Element not found');e.focus()})()`);
      }
      if (a.clear) {
        await evaluate(link, `(()=>{const el=document.activeElement;if(!el)return;if(el instanceof HTMLInputElement){const d=Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value');if(d&&d.set)d.set.call(el,'');else el.value='';el.dispatchEvent(new Event('input',{bubbles:true}))}else if(el instanceof HTMLTextAreaElement){const d=Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype,'value');if(d&&d.set)d.set.call(el,'');else el.value='';el.dispatchEvent(new Event('input',{bubbles:true}))}else if(el.isContentEditable){el.textContent='';el.dispatchEvent(new Event('input',{bubbles:true}))}})()`);
      }
      if (a.text) await send(link, "Input.insertText", { text: a.text });
      if (a.key) await key(link, a.key);
      break;
    }
    case "select": {
      const sel = resolveRefSelector(link, a.selector);
      const selected = await evaluate(link, `(()=>{const el=document.querySelector(${JSON.stringify(sel)});if(!el)throw new Error('Element not found');if(!(el instanceof HTMLSelectElement))throw new Error('Target element is not a <select>');const want=String(${JSON.stringify(a.text || "")});const wl=want.trim().toLowerCase();const opts=Array.from(el.options);const hit=opts.find(o=>o.value===want)||opts.find(o=>(o.label||'').trim()===want.trim()||(o.text||'').trim()===want.trim())||opts.find(o=>o.value.toLowerCase()===wl||(o.label||'').trim().toLowerCase()===wl||(o.text||'').trim().toLowerCase()===wl);if(!hit)throw new Error('Option not found: '+want);el.value=hit.value;el.dispatchEvent(new Event('input',{bubbles:true}));el.dispatchEvent(new Event('change',{bubbles:true}));return {selectedValue:hit.value,selectedText:(hit.label||hit.text||'').trim()}})()`);
      return { ...await state(link), ...selected };
    }
    case "wait": {
      const started = Date.now();
      if (!a.selector) {
        const ms = Math.min(5000, Math.max(100, Number(a.timeoutMs) || 1000));
        await new Promise(r => setTimeout(r, ms));
        return { ...await state(link), waitedMs: Date.now() - started };
      }
      const sel = resolveRefSelector(link, a.selector);
      const ms = Math.min(10000, Math.max(100, Number(a.timeoutMs) || 2000));
      let matched = false;
      while (true) {
        matched = Boolean(await evaluate(link, `(()=>{const e=document.querySelector(${JSON.stringify(sel)});return !!(e&&e.getClientRects().length&&getComputedStyle(e).visibility!=='hidden')})()`));
        if (matched || Date.now() - started >= ms) break;
        await new Promise(r => setTimeout(r, 100));
      }
      return { ...await state(link), matched, waitedMs: Date.now() - started };
    }
    case "key": await key(link, a.key); break;
    case "pointer": await pointer(link, a); break;
    case "zoom": {
      if (![a.x, a.y, a.scaleFactor].every(Number.isFinite) || a.x < 0 || a.y < 0 || a.x > 16384 || a.y > 16384 || a.scaleFactor < .25 || a.scaleFactor > 4) throw new Error("Invalid zoom input");
      await send(link, "Input.synthesizePinchGesture", { x: a.x, y: a.y, scaleFactor: a.scaleFactor, gestureSourceType: "mouse" });
      break;
    }
    case "scroll": await send(link, "Input.dispatchMouseEvent", { type: "mouseWheel", x: a.x || 0, y: a.y || 0, deltaX: a.deltaX || 0, deltaY: a.deltaY || 0 }); break;
    case "snapshot": {
      const snap = await evaluate(link, `(${snapshot.toString()})()`);
      if (!link.snapshotRefs) link.snapshotRefs = new Map();
      const map = new Map();
      for (const c of snap?.controls || []) { if (c?.ref && c?.selector) map.set(c.ref, c.selector); }
      link.snapshotRefs.set(link.tabID, map);
      return { ...await state(link), snapshot: snap };
    }
    case "evaluate": {
      const result = await evaluate(link, `(()=>{const v=(0,eval)(${JSON.stringify(a.text)});const s=JSON.stringify(v);return (s===undefined?'undefined':s).slice(0,65536)})()`);
      return { ...await state(link), result };
    }
    case "screenshot": {
      const { width, height, scale, x, y } = await evaluate(link, "({width:innerWidth,height:innerHeight,scale:devicePixelRatio,x:scrollX,y:scrollY})");
      if (width < 1 || height < 1 || width * height > 8388608) throw new Error("Chrome viewport exceeds capture budget");
      const shot = await send(link, "Page.captureScreenshot", { format: "jpeg", quality: 80, captureBeyondViewport: false,
        clip: { x, y, width, height, scale: 1 / Math.max(1, scale) } });
      return { ...await state(link), image: shot.data, width, height };
    }
    default: throw new Error("Unsupported Chrome action");
  }
  return state(link);
}

async function resolveConnection(code) {
  if (typeof code === "string" && code.trim()) return decodeConnectionCode(code.trim());
  const saved = await loadSavedEndpoint();
  if (saved?.url && saved?.token) return saved;
  throw new Error("Paste a Hoxi connection code for the first pairing");
}

async function connect(code, tabID) {
  if (current) throw new Error("Disconnect the existing Chrome Link first");
  const { url, token } = await resolveConnection(code);
  const tab = await chrome.tabs.get(tabID);
  if (!allowedURL(tab.url) || tab.url === "about:blank") throw new Error("Open an HTTP(S) page before connecting");
  if (current) throw new Error("Disconnect the existing Chrome Link first");
  const link = {
    rootTabID: tabID,
    tabID,
    tabs: new Map(),
    attachedTabs: new Set(),
    attachingTabs: new Map(),
    diagnostics: new Map(),
    diagnosticRequests: new Map(),
    navigations: new Map(),
    queue: Promise.resolve(),
    socket: null,
    heartbeat: null,
  };
  current = link;
  try {
    await attachTab(link, tabID, tab.title || "", tab.url);
    link.lastState = { url: tab.url, title: tab.title || "", tabID: String(tabID), tabs: [{ id: String(tabID), url: tab.url, title: tab.title || "" }] };
    if (link.closed || current !== link) throw new Error("Chrome connection cancelled");
    await new Promise((resolve, reject) => {
      const socket = new WebSocket(url);
      link.socket = socket;
      const timer = setTimeout(() => { reject(new Error("Hoxi handshake timed out")); socket.close(); }, 6000);
      let connected = false;
      // Features tell Hoxi which actions this extension version understands.
      socket.onopen = () => socket.send(JSON.stringify({ token, features: ["pointer", "zoom", "navigation", "clipboard", "developer", "viewport"] }));
      socket.onerror = () => reject(new Error("Cannot reach local Hoxi"));
      socket.onclose = () => { clearTimeout(timer); if (!connected) reject(new Error("Connection code expired or rejected")); void disconnect(link); };
      socket.onmessage = event => {
        if (!connected) {
          const hello = JSON.parse(event.data);
          if (!hello.connected) { reject(new Error("Invalid Hoxi handshake")); return; }
          connected = true; clearTimeout(timer);
          if (typeof hello.linkToken === "string" && hello.linkToken.length === 64) {
            void persistEndpoint(url, hello.linkToken);
          }
          link.heartbeat = setInterval(() => { if (socket.readyState === WebSocket.OPEN) socket.send(JSON.stringify({ heartbeat: true })); }, 20000);
          resolve(); return;
        }
        link.queue = link.queue.then(async () => {
          try { const result = await execute(link, JSON.parse(event.data)); if (socket.readyState === WebSocket.OPEN) socket.send(JSON.stringify({ result })); }
          catch (error) { if (socket.readyState === WebSocket.OPEN) socket.send(JSON.stringify({ error: error.message })); }
        });
      };
    });
  } catch (error) { await disconnect(link); throw error; }
}

if (typeof chrome !== "undefined") {
  chrome.runtime?.onMessage?.addListener((message, sender, respond) => {
    // No content script or external messaging endpoint exists. Only the popup can connect.
    if (sender.id !== chrome.runtime.id || sender.url !== chrome.runtime.getURL("popup.html")) return false;
    if (message.type === "status") {
      void loadSavedEndpoint().then(saved => respond({
        ok: true,
        connected: Boolean(current && !current.closed),
        hasSavedEndpoint: Boolean(saved?.url && saved?.token),
      }));
      return true;
    }
    const result = message.type === "connect" ? connect(message.code, message.tabID) :
      message.type === "disconnect" ? disconnect() : Promise.reject(new Error("Unknown request"));
    result.then(() => respond({ ok: true }), error => respond({ error: error.message }));
    return true;
  });
  chrome.debugger?.onDetach?.addListener(source => {
    void handleDebuggerDetach(current, source.tabId);
  });
  chrome.tabs?.onCreated?.addListener(tab => {
    const link = current;
    if (!link || link.closed || !tab?.id || !tab.openerTabId || !link.tabs.has(tab.openerTabId)) return;
    // Ignore background tabs opened manually by the user (e.g. Cmd/Ctrl+Click);
    // only auto-follow active child/popup tabs opened from a linked tab.
    if (tab.active === false) return;
    if (link.tabs.has(tab.id) || link.attachingTabs?.has(tab.id)) return;
    const nextURL = tab.pendingUrl || tab.url || "about:blank";
    if (!allowedURL(nextURL)) return;
    void attachTab(link, tab.id, tab.title || "", nextURL).then(() => {
      const switchTab = () => {
        if (current === link && !link.closed && link.tabs.has(tab.id)) {
          link.tabID = tab.id;
          link.mainFrame = link.tabs.get(tab.id)?.mainFrame;
        }
      };
      if (link.queue) {
        link.queue = link.queue.then(switchTab, switchTab);
      } else {
        switchTab();
      }
    }).catch(() => { /* ignore restricted or cancelled tab */ });
  });
  chrome.debugger?.onEvent?.addListener((source, method, params) => {
    if (current && !current.closed && current.tabs?.has(source.tabId)) {
      observeNavigation(current, method, params, source.tabId);
      observeDiagnostics(current, method, params, source.tabId);
    }
  });
}
