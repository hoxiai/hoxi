import { browserClipboard } from "./clipboard.js";
import { clearDiagnostics, deleteTabDiagnostics, getDiagnostics, observeDiagnostics } from "./diagnostics.js";
import { resolveKeyChord } from "./keys.js";
import {
  allowedURL,
  buildLocateElementExpr,
  buildSelectOptionExpr,
  buildUploadInputExpr,
  checkPageText,
  clampFullPageHeight,
  clearActiveInput,
  decodeConnectionCode,
  FULL_PAGE_HEIGHT_EXPR,
  isValidSnapshotRef,
  MOUSE_BUTTONS,
  parseViewport,
  removePageAnnotations,
  renderPageAnnotations,
  resolveRefTarget,
  snapshot,
  storeSnapshotRefs,
  validatePointerInput,
  validateZoomInput,
} from "./protocol.js";
export { clampFullPageHeight, FULL_PAGE_HEIGHT_EXPR, parseViewport, resolveKeyChord };
import {
  beginNavigation,
  cachedNavigationState,
  deleteTabNavigation,
  finishNavigationCommand,
  isNetworkIdle,
  observeNavigation,
  setNavigationReady,
  setTabMainFrame,
  stopNavigation,
  waitForNavigationSettle,
} from "./navigation.js";

let current = null;
let savedEndpoint = null;
function requireAttachment(link, tabId) {
  if (current !== link || link.closed || !link.attachedTabs.has(tabId)) throw new Error("Chrome tab disconnected");
}
async function send(link, method, params = {}, tabId = link.tabID) {
  requireAttachment(link, tabId);
  const result = await chrome.debugger.sendCommand({ tabId }, method, params);
  requireAttachment(link, tabId);
  return result;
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

// Per-tab extension UI, not a page script. Preview polling and ordinary
// navigation never light up an unrelated tab in the user's daily browser.
function clearActivity(link) {
  clearTimeout(link.badgeTimer);
  if (link.badgeTab != null) {
    void chrome.action?.setBadgeText({ tabId: link.badgeTab, text: "" }).catch(() => {});
    link.badgeTab = null;
  }
}

function markActivity(link, tabId, finished = false) {
  if (link !== current || link.closed || !link.attachedTabs.has(tabId)) return;
  if (!finished && link.socket?.readyState === WebSocket.OPEN) {
    link.socket.send(JSON.stringify({ heartbeat: true, activeTab: String(tabId) }));
  }
  if (link.badgeTab !== tabId) clearActivity(link);
  clearTimeout(link.badgeTimer);
  link.badgeTab = tabId;
  void chrome.action?.setBadgeBackgroundColor({ tabId, color: "#175CD3" }).catch(() => {});
  void chrome.action?.setBadgeText({ tabId, text: "AI" }).catch(() => {});
  if (finished) link.badgeTimer = setTimeout(() => clearActivity(link), 1200);
}

async function executeWithIndicator(link, action) {
  if (!action.agentActivity) return execute(link, action);
  const targeted = action.action === "tab_select" || action.action === "tab_close";
  if (action.action === "tab_new") clearActivity(link);
  else markActivity(link, targeted ? Number(action.tabID) : link.tabID);
  try {
    const result = await execute(link, action);
    if (action.action === "tab_close" || !link.attachedTabs.has(link.tabID)) clearActivity(link);
    else markActivity(link, link.tabID, true);
    return result;
  } catch (error) {
    clearActivity(link);
    throw error;
  }
}

function cleanupTabState(link, tabID) {
  if (link.badgeTab === tabID) clearActivity(link);
  if (link === current && !link.closed && link.tabs.has(tabID) && link.socket?.readyState === WebSocket.OPEN) {
    link.socket.send(JSON.stringify({ heartbeat: true, detachedTab: String(tabID) }));
  }
  link.tabs.delete(tabID);
  link.pendingPopups?.delete(tabID);
  link.snapshotRefs?.delete(tabID);
  link.dialogs?.delete(tabID);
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
  clearActivity(link);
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
    // Never retarget the remaining steps of an in-flight click/type/drag.
    link.queue = link.queue.then(async () => {
      if (current !== link || link.closed || link.tabID !== tabID) return;
      const nextID = fallbackTabID(link);
      if (nextID === undefined) return disconnect(link);
      await activateTab(link, nextID);
    });
  }
}

async function evaluate(link, expression, awaitPromise = false) {
  const result = await send(link, "Runtime.evaluate", {
    expression,
    returnByValue: true,
    ...(awaitPromise ? { awaitPromise: true } : {}),
  });
  if (result.exceptionDetails) {
    const desc = result.exceptionDetails.exception?.description;
    const msg = typeof desc === "string" && desc.trim() ? desc.trim().split("\n")[0] : "";
    throw new Error(msg || result.exceptionDetails.text || "Page JavaScript failed");
  }
  return result.result.value;
}

async function state(link) {
  const tab = await chrome.tabs.get(link.tabID);
  requireAttachment(link, tab.id);
  const activeDialog = link.dialogs?.get(link.tabID);
  const existing = link.tabs.get(link.tabID) || {};
  // When a modal JS dialog is open, Runtime.evaluate blocks; return cached metadata + activeDialog immediately.
  const metadata = activeDialog
    ? { url: existing.url || tab.url || "", title: existing.title || tab.title || "" }
    : await evaluate(link, "({url:location.href,title:document.title})");
  link.tabs.set(link.tabID, { ...existing, id: String(tab.id), title: metadata.title || "", url: metadata.url || "" });
  const tabs = [...link.tabs.values()].map(({ id, title, url }) => ({ id, title, url }));
  link.lastState = { url: metadata.url || "", title: metadata.title || "", tabID: String(tab.id), tabs };
  const navState = cachedNavigationState(link, link.tabID);
  return activeDialog ? { ...navState, activeDialog } : navState;
}

async function resolveActionableTarget(link, raw, opts = {}) {
  const target = resolveRefTarget(link, raw);
  const deadline = Date.now() + 3500;
  let last = { status: "not_found" };
  while (true) {
    const res = await evaluate(link, buildLocateElementExpr({ ...target, ...opts }));
    last = res || { status: "not_found" };
    if (last.status === "ok") return { ...last, target };
    if (last.status === "stale") throw new Error(`Snapshot ref ${raw} is stale (element was removed); call snapshot again`);
    if (last.status === "invalid_selector") throw new Error(`Invalid selector "${raw}" (${last.blocker || "syntax error"}); use valid CSS, :has-text("..."), or @eN`);
    if (last.status === "disabled") throw new Error(`Target ${raw} is disabled`);
    if (Date.now() >= deadline) {
      if (last.status === "obscured") throw new Error(`Target ${raw} is obscured by ${last.blocker || "overlay"}; dismiss or scroll past it first`);
      if (last.status === "not_visible") throw new Error(`Target ${raw} is not visible`);
      throw new Error(`Element not found: ${raw}`);
    }
    await new Promise(r => setTimeout(r, 80));
  }
}

async function navigate(link, a) {
  if (a.action === "navigate" && !allowedURL(a.url)) throw new Error("Only HTTP(S) navigation is supported");
  const tabID = link.tabID;
  const sendTab = (method, params = {}) => send(link, method, params, tabID);
  link.snapshotRefs?.delete(tabID);
  const currentURL = link.tabs.get(tabID)?.url || (link.lastState?.tabID === String(tabID) ? link.lastState.url : "") || "";
  const generation = beginNavigation(link, a.url || currentURL, tabID);
  let historyMoved = false;
  const command = async () => {
    if (a.action === "navigate") return sendTab("Page.navigate", { url: a.url });
    if (a.action === "reload") return sendTab("Page.reload");
    const history = await sendTab("Page.getNavigationHistory");
    const entry = history.entries[history.currentIndex + (a.action === "back" ? -1 : 1)];
    if (entry) {
      historyMoved = true;
      return sendTab("Page.navigateToHistoryEntry", { entryId: entry.id });
    }
    setNavigationReady(link, tabID);
  };
  if (a.async) {
    void command().then(
      result => finishNavigationCommand(link, generation, result, null, tabID),
      error => finishNavigationCommand(link, generation, null, error, tabID),
    );
    return cachedNavigationState(link, tabID);
  }
  let navResult;
  try { navResult = await command(); finishNavigationCommand(link, generation, navResult, null, tabID); }
  catch (error) { finishNavigationCommand(link, generation, null, error, tabID); throw error; }
  // Wait for navigation/reload/history changes to commit rather than returning stale page state.
  const shouldWait = Boolean(navResult?.frameId || navResult?.loaderId || a.action === "reload" || historyMoved);
  await waitForNavigationSettle(link, tabID, a, shouldWait, requireAttachment);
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

// Hoxi tracks held buttons and sends complete CDP mouse events; only forward
// well-formed ones.
async function pointer(link, a) {
  await send(link, "Input.dispatchMouseEvent", validatePointerInput(a));
}

async function settleChildPopup(link, openerTabID) {
  const findPending = () => {
    if (!link.pendingPopups) return null;
    for (const [popupID, entry] of link.pendingPopups.entries()) {
      if (entry.openerTabId === openerTabID) return [popupID, entry];
    }
    return null;
  };
  let hit = findPending();
  if (!hit && typeof chrome.tabs?.onCreated?.addListener === "function") {
    for (let i = 0; i < 2 && !hit; i++) {
      await new Promise(r => setTimeout(r, 25));
      if (current !== link || link.closed) return;
      hit = findPending();
    }
  }
  if (!hit) return;
  const [popupID, entry] = hit;
  try { await Promise.race([entry.task, new Promise(r => setTimeout(r, 1500))]); }
  catch { /* ignore failed popup attach */ }
  if (current === link && !link.closed && link.tabs.has(popupID)) {
    link.pendingPopups?.delete(popupID);
    link.tabID = popupID;
    link.mainFrame = link.tabs.get(popupID)?.mainFrame;
  }
}

async function execute(link, a) {
  if (current !== link) throw new Error("Chrome connection ended");
  // Check inside the serialized action, not in a separate state request:
  // a detach or popup can change the active tab between messages.
  if (a.tabID && a.action !== "tab_select" && a.action !== "tab_close" &&
      (a.tabID !== String(link.tabID) || !link.attachedTabs.has(link.tabID))) {
    throw new Error("Requested Chrome tab is not active; refresh state and use tab_select first");
  }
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
    // Attach before navigating so we never miss load/network events and
    // match managed Chrome's wait/timeout parity for non-blank URLs.
    const shouldNavigate = nextURL !== "about:blank";
    const initialURL = shouldNavigate ? "about:blank" : nextURL;
    const created = await chrome.tabs.create({ url: initialURL, active: true });
    await attachTab(link, created.id, created.title || "", created.url || initialURL);
    link.tabID = created.id;
    link.mainFrame = link.tabs.get(created.id)?.mainFrame;
    if (shouldNavigate) return navigate(link, { ...a, action: "navigate", url: nextURL });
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
      const openerTabID = link.tabID;
      let point = { x: a.x || 0, y: a.y || 0 };
      if (a.selector) {
        const res = await resolveActionableTarget(link, a.selector, { requireEnabled: true, checkOcclusion: true, scroll: true });
        point = { x: res.x, y: res.y };
      }
      const button = MOUSE_BUTTONS.has(a.button) && a.button !== "none" ? a.button : "left";
      const clicks = a.clickCount >= 1 && a.clickCount <= 3 ? a.clickCount : 1;
      await send(link, "Input.dispatchMouseEvent", { type: "mouseMoved", ...point });
      for (let i = 1; i <= clicks; i++) {
        await send(link, "Input.dispatchMouseEvent", { type: "mousePressed", ...point, button, clickCount: i });
        await send(link, "Input.dispatchMouseEvent", { type: "mouseReleased", ...point, button, clickCount: i });
      }
      await settleChildPopup(link, openerTabID);
      break;
    }
    case "hover": {
      let point = { x: a.x || 0, y: a.y || 0 };
      if (a.selector) {
        const res = await resolveActionableTarget(link, a.selector, { scroll: true });
        point = { x: res.x, y: res.y };
      }
      await send(link, "Input.dispatchMouseEvent", { type: "mouseMoved", ...point });
      break;
    }
    case "drag": {
      let start = { x: a.x || 0, y: a.y || 0 };
      let end = { x: a.endX || 0, y: a.endY || 0 };
      if (a.selector) {
        const r = await resolveActionableTarget(link, a.selector, { requireEnabled: true, checkOcclusion: true, scroll: true });
        start = { x: r.x, y: r.y };
      }
      if (a.targetSelector) {
        const r = await resolveActionableTarget(link, a.targetSelector, { scroll: true });
        end = { x: r.x, y: r.y };
      }
      await send(link, "Input.dispatchMouseEvent", { type: "mouseMoved", ...start });
      await send(link, "Input.dispatchMouseEvent", { type: "mousePressed", ...start, button: "left", buttons: 1, clickCount: 1 });
      for (let i = 1; i <= 6; i++) {
        const frac = i / 6;
        await send(link, "Input.dispatchMouseEvent", { type: "mouseMoved", x: start.x + (end.x - start.x) * frac, y: start.y + (end.y - start.y) * frac, button: "left", buttons: 1 });
        await new Promise(r => setTimeout(r, 20));
      }
      await send(link, "Input.dispatchMouseEvent", { type: "mouseReleased", ...end, button: "left", buttons: 0, clickCount: 1 });
      break;
    }
    case "dialog": {
      await send(link, "Page.handleJavaScriptDialog", { accept: Boolean(a.accept), ...(a.text ? { promptText: a.text } : {}) });
      link.dialogs?.delete(link.tabID);
      return { ...await state(link), handledDialog: { accepted: Boolean(a.accept) } };
    }
    case "upload": {
      if (!a.selector || !Array.isArray(a.files) || !a.files.length) throw new Error("Upload requires selector and files");
      const target = resolveRefTarget(link, a.selector);
      const evalRes = await send(link, "Runtime.evaluate", {
        expression: buildUploadInputExpr({ ...target, fileCount: a.files.length }),
        returnByValue: false,
      });
      if (evalRes.exceptionDetails) {
        const desc = evalRes.exceptionDetails.exception?.description;
        const msg = typeof desc === "string" && desc.trim() ? desc.trim().split("\n")[0] : "";
        throw new Error(msg || evalRes.exceptionDetails.text || "Upload target lookup failed");
      }
      const objId = evalRes?.result?.objectId;
      if (!objId) throw new Error(`File input not found: ${a.selector}`);
      try {
        await send(link, "DOM.setFileInputFiles", { objectId: objId, files: a.files });
      } finally {
        await send(link, "Runtime.releaseObject", { objectId: objId }).catch(() => {});
      }
      return { ...await state(link) };
    }
    case "context": case "copy": case "paste": {
      if (![a.x ?? 0, a.y ?? 0].every(value => Number.isFinite(value) && value >= 0 && value <= 16384) ||
        (a.action === "paste" && (typeof a.text !== "string" || a.text.length > 65536))) throw new Error("Invalid clipboard input");
      const result = await evaluate(link, `(${browserClipboard.toString()})(${JSON.stringify(a.action)},${a.x ?? 0},${a.y ?? 0})`);
      if (a.action === "paste" && !result.clipboardError) await send(link, "Input.insertText", { text: a.text });
      return { ...await state(link), ...result };
    }
    case "type": {
      let isCE = false;
      if (a.selector) {
        const res = await resolveActionableTarget(link, a.selector, { requireEnabled: true, scroll: true, focus: true });
        isCE = Boolean(res.isContentEditable);
        if (!res.focused || isCE) {
          await send(link, "Input.dispatchMouseEvent", { type: "mouseMoved", x: res.x, y: res.y });
          await send(link, "Input.dispatchMouseEvent", { type: "mousePressed", x: res.x, y: res.y, button: "left", clickCount: 1 });
          await send(link, "Input.dispatchMouseEvent", { type: "mouseReleased", x: res.x, y: res.y, button: "left", clickCount: 1 });
        }
      }
      if (a.clear) {
        if (isCE) {
          await key(link, "Control+a");
          await key(link, "Backspace");
        } else {
          await evaluate(link, `(${clearActiveInput.toString()})()`);
        }
      }
      if (a.text) await send(link, "Input.insertText", { text: a.text });
      if (a.key) await key(link, a.key);
      break;
    }
    case "select": {
      const target = resolveRefTarget(link, a.selector);
      const selected = await evaluate(link, buildSelectOptionExpr({ ...target, want: a.text || "" }));
      return { ...await state(link), ...selected };
    }
    case "wait": {
      const started = Date.now();
      const wantHidden = a.state === "hidden";
      const wantIdle = a.state === "networkidle";
      const hasCond = Boolean(a.selector || a.text || a.url || wantIdle);
      if (!hasCond) {
        const ms = Math.min(10000, Math.max(100, Number(a.timeoutMs) || 1000));
        await new Promise(r => setTimeout(r, ms));
        return { ...await state(link), waitedMs: Date.now() - started };
      }
      let target = null;
      if (a.selector) {
        try { target = resolveRefTarget(link, a.selector); }
        catch (err) {
          if (wantHidden && isValidSnapshotRef(a.selector)) {
            if (!a.text && !a.url && !wantIdle) return { ...await state(link), matched: true, waitedMs: 0 };
          } else throw err;
        }
      }
      const ms = Math.min(30000, Math.max(100, Number(a.timeoutMs) || 5000));
      let matched = false;
      while (true) {
        let ok = !wantIdle || isNetworkIdle(link, 500, link.tabID);
        if (ok && a.url) {
          const href = await evaluate(link, "location.href");
          ok = typeof href === "string" && href.includes(a.url);
        }
        if (ok && target) {
          const res = await evaluate(link, buildLocateElementExpr({ ...target, scroll: false }));
          if (res?.status === "invalid_selector") {
            throw new Error(`Invalid selector "${a.selector}" (${res.blocker || "syntax error"}); use valid CSS, :has-text("..."), or @eN`);
          }
          ok = wantHidden ? res?.status !== "ok" : res?.status === "ok";
        }
        if (ok && a.text) {
          const hasText = Boolean(await evaluate(link, `(${checkPageText.toString()})(${JSON.stringify(a.text)})`));
          ok = wantHidden ? !hasText : hasText;
        }
        matched = ok;
        if (matched || Date.now() - started >= ms) break;
        await new Promise(r => setTimeout(r, 100));
      }
      return { ...await state(link), matched, waitedMs: Date.now() - started };
    }
    case "key": await key(link, a.key); break;
    case "pointer": await pointer(link, a); break;
    case "zoom": {
      validateZoomInput(a);
      await send(link, "Input.synthesizePinchGesture", { x: a.x, y: a.y, scaleFactor: a.scaleFactor, gestureSourceType: "mouse" });
      break;
    }
    case "scroll": {
      let x = a.x || 0, y = a.y || 0;
      if (a.selector) {
        const res = await resolveActionableTarget(link, a.selector, { scroll: true });
        x = res.x; y = res.y;
      } else if (x === 0 && y === 0) {
        const dims = await evaluate(link, "({w:innerWidth||1280,h:innerHeight||800})");
        x = (dims?.w || 1280) / 2; y = (dims?.h || 800) / 2;
      }
      await send(link, "Input.dispatchMouseEvent", { type: "mouseWheel", x, y, deltaX: a.deltaX || 0, deltaY: a.deltaY || 0 });
      break;
    }
    case "snapshot": {
      const snap = await evaluate(link, `(${snapshot.toString()})(${JSON.stringify({ viewportOnly: Boolean(a.viewportOnly) })})`);
      storeSnapshotRefs(link, snap);
      return { ...await state(link), snapshot: snap };
    }
    case "evaluate": {
      const result = await evaluate(link, `(async()=>{const v=await (0,eval)(${JSON.stringify(a.text)});const s=JSON.stringify(v);return (s===undefined?'undefined':s).slice(0,65536)})()`, true);
      return { ...await state(link), result };
    }
    case "screenshot": {
      let annotatedControls;
      if (a.annotate) {
        const snap = await evaluate(link, `(${snapshot.toString()})({viewportOnly:true})`);
        const ann = storeSnapshotRefs(link, snap);
        annotatedControls = ann.annotatedControls;
        if (ann.boxes.length) await evaluate(link, `(${renderPageAnnotations.toString()})(${JSON.stringify(ann.boxes)})`);
      }
      try {
        const { width, height, scale, x, y } = await evaluate(link, "({width:innerWidth,height:innerHeight,scale:devicePixelRatio,x:scrollX,y:scrollY})");
        if (width < 1 || height < 1 || width * height > 8388608) throw new Error("Chrome viewport exceeds capture budget");
        const shot = await send(link, "Page.captureScreenshot", { format: "jpeg", quality: 80, captureBeyondViewport: false,
          clip: { x, y, width, height, scale: 1 / Math.max(1, scale) } });
        return { ...await state(link), image: shot.data, width, height, ...(annotatedControls ? { annotatedControls } : {}) };
      } finally {
        if (a.annotate) await evaluate(link, `(${removePageAnnotations.toString()})()`).catch(() => {});
      }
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
      socket.onopen = () => socket.send(JSON.stringify({ token, features: ["pointer", "zoom", "navigation", "clipboard", "developer", "viewport", "strictTab"] }));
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
          try { const result = await executeWithIndicator(link, JSON.parse(event.data)); if (socket.readyState === WebSocket.OPEN) socket.send(JSON.stringify({ result })); }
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
    if (!link.pendingPopups) link.pendingPopups = new Map();
    const task = attachTab(link, tab.id, tab.title || "", nextURL);
    link.pendingPopups.set(tab.id, { openerTabId: tab.openerTabId, task });
    void task.then(() => {
      const switchTab = () => {
        if (current === link && !link.closed && link.tabs.has(tab.id) && link.pendingPopups?.delete(tab.id)) {
          link.tabID = tab.id;
          link.mainFrame = link.tabs.get(tab.id)?.mainFrame;
        }
      };
      if (link.queue) {
        link.queue = link.queue.then(switchTab, switchTab);
      } else {
        switchTab();
      }
    }).catch(() => {
      link.pendingPopups?.delete(tab.id);
    });
  });
  chrome.debugger?.onEvent?.addListener((source, method, params) => {
    if (current && !current.closed && current.tabs?.has(source.tabId)) {
      if (method === "Page.javascriptDialogOpening") {
        if (!current.dialogs) current.dialogs = new Map();
        current.dialogs.set(source.tabId, {
          type: params?.type || "",
          message: String(params?.message || "").slice(0, 4096),
          default: String(params?.defaultPrompt || "").slice(0, 4096),
        });
      } else if (method === "Page.javascriptDialogClosed") {
        current.dialogs?.delete(source.tabId);
      }
      observeNavigation(current, method, params, source.tabId);
      observeDiagnostics(current, method, params, source.tabId);
    }
  });
}
