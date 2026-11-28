export function diagnosticURL(raw) {
  try {
    const url = new URL(raw);
    if (!["http:", "https:"].includes(url.protocol)) return "";
    url.username = url.password = url.search = url.hash = "";
    return url.href.slice(0, 1024);
  } catch { return ""; }
}

function ensureDiagnosticStores(link) {
  if (!(link.diagnostics instanceof Map)) link.diagnostics = new Map();
  if (!(link.diagnosticRequests instanceof Map)) link.diagnosticRequests = new Map();
}

function tabKey(link, tabID) {
  return tabID ?? link.tabID ?? 0;
}

export function getDiagnostics(link, tabID = link.tabID) {
  if (!(link.diagnostics instanceof Map)) return [];
  return [...(link.diagnostics.get(tabKey(link, tabID)) || [])];
}

export function clearDiagnostics(link, tabID = link.tabID) {
  if (!(link.diagnostics instanceof Map)) return;
  link.diagnostics.set(tabKey(link, tabID), []);
}

export function deleteTabDiagnostics(link, tabID) {
  if (link.diagnostics instanceof Map) link.diagnostics.delete(tabID);
  if (link.diagnosticRequests instanceof Map) link.diagnosticRequests.delete(tabID);
}

export function observeDiagnostics(link, method, event, tabID = link.tabID) {
  ensureDiagnosticStores(link);
  const id = tabKey(link, tabID);
  let items = link.diagnostics.get(id);
  if (!items) {
    items = [];
    link.diagnostics.set(id, items);
  }
  let requests = link.diagnosticRequests.get(id);
  if (!requests) {
    requests = new Map();
    link.diagnosticRequests.set(id, requests);
  }
  const append = (kind, level, message, url = "") => {
    link.diagnosticSequence = (link.diagnosticSequence || 0) + 1;
    items.push({ id: link.diagnosticSequence, kind, level, message: message.slice(0, 2048), url: diagnosticURL(url), time: Date.now() });
    if (items.length > 100) items.shift();
  };
  if (method === "Runtime.consoleAPICalled" && ["error", "warning"].includes(event.type)) {
    const text = (event.args || []).slice(0, 8).map(arg => String(arg.type === "string" ? arg.value || "" : arg.description || "").slice(0, 512)).join(" ");
    append("console", event.type, text);
  } else if (method === "Runtime.exceptionThrown") {
    const detail = event.exceptionDetails || {};
    append("console", "error", `${detail.text || ""} ${detail.exception?.description || ""}`, detail.url);
  } else if (method === "Network.requestWillBeSent") {
    if (requests.size >= 256) requests.clear();
    requests.set(event.requestId, diagnosticURL(event.request?.url));
  } else if (method === "Network.responseReceived" && event.response?.status >= 400) {
    append("request", "error", `HTTP ${event.response.status}`, event.response.url);
  } else if (method === "Network.loadingFailed") {
    if (!event.canceled) append("request", "error", /\bnet::ERR_[A-Z0-9_]{1,80}\b/.exec(event.errorText)?.[0] || "request_failed", requests.get(event.requestId));
    requests.delete(event.requestId);
  } else if (method === "Network.loadingFinished") {
    requests.delete(event.requestId);
  }
}
