const code = error => String(error?.message || error).match(/\bnet::ERR_[A-Z0-9_]{1,80}\b/)?.[0] || "navigation_failed";

function ensureNavigationStore(link) {
  if (!(link.navigations instanceof Map)) link.navigations = new Map();
  return link.navigations;
}

function tabKey(link, tabID) {
  return tabID ?? link.tabID ?? 0;
}

function getTabNav(link, tabID = link.tabID) {
  const id = tabKey(link, tabID);
  const store = ensureNavigationStore(link);
  let entry = store.get(id);
  if (!entry) {
    entry = {
      generation: 0,
      navigation: { status: "ready" },
      documentRequest: null,
      documentFinished: false,
      domLoaded: false,
      inFlight: new Map(),
      lastActivity: Date.now(),
      mainFrame: link.tabs?.get(id)?.mainFrame ?? (id === link.tabID ? link.mainFrame : undefined),
    };
    store.set(id, entry);
  }
  return entry;
}

export function setTabMainFrame(link, tabID, mainFrame) {
  if (!mainFrame) return;
  const entry = getTabNav(link, tabID);
  entry.mainFrame = mainFrame;
  const tab = link.tabs?.get(tabID);
  if (tab) tab.mainFrame = mainFrame;
  if (tabID === link.tabID) link.mainFrame = mainFrame;
}

export function getNavigation(link, tabID = link.tabID) {
  const id = tabKey(link, tabID);
  const entry = link.navigations instanceof Map ? link.navigations.get(id) : null;
  return { ...(entry?.navigation || { status: "ready" }) };
}

export function deleteTabNavigation(link, tabID) {
  if (link.navigations instanceof Map) link.navigations.delete(tabID);
}

export function beginNavigation(link, url, tabID = link.tabID) {
  const entry = getTabNav(link, tabID);
  entry.generation += 1;
  entry.navigation = { status: "loading", url, startedAt: Date.now() };
  entry.documentRequest = null;
  entry.documentFinished = false;
  entry.domLoaded = false;
  entry.inFlight?.clear();
  entry.lastActivity = Date.now();
  return entry.generation;
}

export function finishNavigationCommand(link, generation, result, error, tabID = link.tabID) {
  if (link.closed) return;
  const entry = getTabNav(link, tabID);
  if (generation !== entry.generation) return;
  if (error || result?.errorText) {
    entry.navigation = { ...entry.navigation, status: "failed", error: code(error || result.errorText) };
  }
}

export function stopNavigation(link, tabID = link.tabID) {
  const entry = getTabNav(link, tabID);
  entry.generation += 1;
  entry.navigation = { ...entry.navigation, status: "stopped", error: "" };
}

export function setNavigationReady(link, tabID = link.tabID) {
  const entry = getTabNav(link, tabID);
  entry.domLoaded = true;
  entry.navigation = { ...entry.navigation, status: "ready" };
}

export function isDOMLoaded(link, tabID = link.tabID) {
  const id = tabKey(link, tabID);
  const entry = link.navigations instanceof Map ? link.navigations.get(id) : null;
  if (!entry) return true;
  return Boolean(entry.domLoaded || entry.navigation?.status !== "loading");
}

export function observeNavigation(link, method, params, tabID = link.tabID) {
  const id = tabKey(link, tabID);
  const entry = getTabNav(link, id);
  const nav = entry.navigation || { status: "ready" };
  const mainFrame = entry.mainFrame ?? link.tabs?.get(id)?.mainFrame ?? (id === link.tabID ? link.mainFrame : undefined);
  if (method === "Page.frameNavigated" && !params.frame.parentId) {
    setTabMainFrame(link, id, params.frame.id);
    if (!params.frame.url.startsWith("chrome-error:")) entry.navigation = { ...nav, url: params.frame.url };
  } else if (method === "Page.frameStartedNavigating" && params.frameId === mainFrame) {
    if (nav.status !== "loading") beginNavigation(link, params.url, id);
    else {
      entry.domLoaded = false;
      entry.navigation = { ...nav, url: params.url };
    }
  } else if (method === "Network.requestWillBeSent") {
    const now = Date.now();
    entry.lastActivity = now;
    if (params.type !== "WebSocket" && params.type !== "EventSource" && params.requestId) {
      entry.inFlight.set(params.requestId, now);
    }
    if (params.frameId === mainFrame && params.type === "Document") {
      entry.documentRequest = params.requestId;
      entry.navigation = { ...nav, url: params.request.url };
    }
  } else if (method === "Network.responseReceived" && params.requestId === entry.documentRequest) {
    entry.navigation = { ...nav, httpStatus: params.response.status };
  } else if (method === "Network.loadingFailed") {
    entry.inFlight.delete(params.requestId);
    entry.lastActivity = Date.now();
    if (params.requestId === entry.documentRequest && nav.status !== "stopped") {
      entry.navigation = { ...nav, status: "failed", error: code(params.errorText) };
    }
  } else if (method === "Network.loadingFinished") {
    entry.inFlight.delete(params.requestId);
    entry.lastActivity = Date.now();
    if (params.requestId === entry.documentRequest) {
      entry.documentFinished = true;
    }
  } else if (method === "Page.domContentEventFired") {
    entry.domLoaded = true;
    entry.lastActivity = Date.now();
  } else if (method === "Page.loadEventFired") {
    entry.domLoaded = true;
    entry.lastActivity = Date.now();
    if (entry.documentFinished && nav.status === "loading") {
      entry.navigation = { ...nav, status: nav.httpStatus >= 400 ? "failed" : "ready" };
    }
  } else if (method === "Page.navigatedWithinDocument" && params.frameId === mainFrame) {
    entry.domLoaded = true;
    entry.navigation = { ...nav, status: "ready", url: params.url };
  }
}

export function isNetworkIdle(link, quietMs = 500, tabID = link.tabID) {
  const id = tabKey(link, tabID);
  const entry = link.navigations instanceof Map ? link.navigations.get(id) : null;
  if (!entry) return true;
  const now = Date.now();
  let active = 0;
  for (const [reqID, started] of entry.inFlight.entries()) {
    if (now - started > 15000) entry.inFlight.delete(reqID);
    else active++;
  }
  return active === 0 && (now - (entry.lastActivity || 0)) >= quietMs;
}

export function cachedNavigationState(link, tabID = link.tabID) {
  const id = tabKey(link, tabID);
  let prior = link.lastState;
  if (!prior || prior.tabID !== String(id)) {
    const tab = link.tabs?.get(id);
    const tabs = link.tabs
      ? [...link.tabs.values()].map(({ id: tid, title, url }) => ({ id: tid, title, url }))
      : [{ id: String(id), url: "", title: "" }];
    prior = { url: tab?.url || "", title: tab?.title || "", tabID: String(id), tabs };
  }
  return { ...prior, navigation: getNavigation(link, id), navigationControls: true };
}

export async function waitForNavigationSettle(link, tabID, a, shouldWait, checkAttached) {
  if (shouldWait) {
    const budget = a.timeoutMs > 0
      ? Math.min(30000, Math.max(500, Number(a.timeoutMs)))
      : (a.waitUntil === "domcontentloaded" ? 6000 : 10000);
    const deadline = Date.now() + budget;
    while (Date.now() < deadline && cachedNavigationState(link, tabID)?.navigation?.status === "loading") {
      checkAttached(link, tabID);
      if (a.waitUntil === "domcontentloaded" && isDOMLoaded(link, tabID)) break;
      await new Promise(r => setTimeout(r, 80));
    }
  }
  if (a.waitUntil === "networkidle") {
    const idleBudget = a.timeoutMs > 0 ? Math.min(30000, Math.max(500, Number(a.timeoutMs))) : 8000;
    const idleDeadline = Date.now() + idleBudget;
    while (Date.now() < idleDeadline && !isNetworkIdle(link, 500, tabID)) {
      checkAttached(link, tabID);
      await new Promise(r => setTimeout(r, 100));
    }
  }
}
