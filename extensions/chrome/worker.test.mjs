import { test } from "node:test";
import assert from "node:assert/strict";
import { clampFullPageHeight, FULL_PAGE_HEIGHT_EXPR, parseViewport, resolveKeyChord } from "./worker.js";

test("resolveKeyChord maps F1-F12, Insert, Space, ASCII punctuation, and CDP edit commands without VK collisions", () => {
  // Punctuation collision fixes: '.' must not send VK_DELETE (46), '-' must not send VK_INSERT (45).
  assert.deepEqual(resolveKeyChord("."), { key: ".", code: "Period", modifiers: 0, windowsVirtualKeyCode: 190, text: "." });
  assert.deepEqual(resolveKeyChord("-"), { key: "-", code: "Minus", modifiers: 0, windowsVirtualKeyCode: 189, text: "-" });
  assert.deepEqual(resolveKeyChord("Delete"), { key: "Delete", code: "Delete", modifiers: 0, windowsVirtualKeyCode: 46 });
  assert.deepEqual(resolveKeyChord("Insert"), { key: "Insert", code: "Insert", modifiers: 0, windowsVirtualKeyCode: 45 });
  assert.deepEqual(resolveKeyChord("Space"), { key: " ", code: "Space", modifiers: 0, windowsVirtualKeyCode: 32, text: " " });
  assert.deepEqual(resolveKeyChord(" "), { key: " ", code: "Space", modifiers: 0, windowsVirtualKeyCode: 32, text: " " });

  for (let i = 1; i <= 12; i++) {
    assert.deepEqual(resolveKeyChord(`F${i}`), { key: `F${i}`, code: `F${i}`, modifiers: 0, windowsVirtualKeyCode: 111 + i });
  }

  const punctuationSamples = [
    [",", "Comma", 188],
    ["/", "Slash", 191],
    ["?", "Slash", 191],
    [";", "Semicolon", 186],
    [":", "Semicolon", 186],
    ["=", "Equal", 187],
    ["+", "Equal", 187],
    ["'", "Quote", 222],
    ['"', "Quote", 222],
    ["[", "BracketLeft", 219],
    ["]", "BracketRight", 221],
    ["\\", "Backslash", 220],
    ["`", "Backquote", 192],
    ["~", "Backquote", 192],
    ["!", "Digit1", 49],
    ["(", "Digit9", 57],
    [")", "Digit0", 48],
    ["_", "Minus", 189],
  ];
  for (const [ch, code, vk] of punctuationSamples) {
    assert.deepEqual(resolveKeyChord(ch), { key: ch, code, modifiers: 0, windowsVirtualKeyCode: vk, text: ch }, ch);
  }

  // Letters, digits, and chords.
  assert.deepEqual(resolveKeyChord("a"), { key: "a", code: "KeyA", modifiers: 0, windowsVirtualKeyCode: 65, text: "a" });
  assert.deepEqual(resolveKeyChord("7"), { key: "7", code: "Digit7", modifiers: 0, windowsVirtualKeyCode: 55, text: "7" });
  assert.deepEqual(resolveKeyChord("Control++"), { key: "+", code: "Equal", modifiers: 2, windowsVirtualKeyCode: 187 });
  assert.deepEqual(resolveKeyChord("Control+a"), { key: "a", code: "KeyA", modifiers: 2, windowsVirtualKeyCode: 65, commands: ["selectAll"] });
  assert.deepEqual(resolveKeyChord("Meta+A"), { key: "A", code: "KeyA", modifiers: 4, windowsVirtualKeyCode: 65, commands: ["selectAll"] });
  assert.deepEqual(resolveKeyChord("Control+z"), { key: "z", code: "KeyZ", modifiers: 2, windowsVirtualKeyCode: 90, commands: ["undo"] });
  assert.deepEqual(resolveKeyChord("Meta+Z"), { key: "Z", code: "KeyZ", modifiers: 4, windowsVirtualKeyCode: 90, commands: ["undo"] });
  assert.deepEqual(resolveKeyChord("Control+Shift+z"), { key: "z", code: "KeyZ", modifiers: 10, windowsVirtualKeyCode: 90, commands: ["redo"] });
  assert.deepEqual(resolveKeyChord("Meta+Shift+Z"), { key: "Z", code: "KeyZ", modifiers: 12, windowsVirtualKeyCode: 90, commands: ["redo"] });
  assert.deepEqual(resolveKeyChord("Shift+Control+z"), { key: "z", code: "KeyZ", modifiers: 10, windowsVirtualKeyCode: 90, commands: ["redo"] });

  for (const bad of ["", "++", "Control+", "Control+Control+a", "Hyper+a", "NotAKey", "toString", "constructor"]) {
    assert.throws(() => resolveKeyChord(bad), bad);
  }
});

test("parseViewport and clampFullPageHeight validate scale (1..2), fullPage, and 4096 / pixel caps", () => {
  assert.deepEqual(parseViewport({ width: 480, height: 720 }),
    { width: 480, height: 720, deviceScaleFactor: 1, fullPage: false });
  assert.deepEqual(parseViewport({ width: 480, height: 720, deviceScaleFactor: 2, fullPage: true }),
    { width: 480, height: 720, deviceScaleFactor: 2, fullPage: true });
  assert.equal(parseViewport({ width: 480, height: 720, deviceScaleFactor: 0 }), null);
  assert.equal(parseViewport({ width: 480, height: 720, deviceScaleFactor: 0.9 }), null);
  assert.equal(parseViewport({ width: 480, height: 720, deviceScaleFactor: 2.1 }), null);
  assert.equal(parseViewport({ width: 480, height: 720, deviceScaleFactor: "2" }), null);
  assert.equal(parseViewport({ width: 4096, height: 2048, deviceScaleFactor: 2 }), null);
  assert.equal(parseViewport({ width: 480, height: 720, fullPage: "true" }), null);

  assert.equal(clampFullPageHeight(2400, 800, 1, 600), 2400);
  assert.equal(clampFullPageHeight(9000, 800, 1, 600), 4096);
  assert.equal(clampFullPageHeight(5000, 1440, 2, 600), 1456);
  assert.equal(clampFullPageHeight(0, 800, 1, 600), 600);
});

test("worker confines commands to the selected tab and detaches without closing it", async () => {
  const oldChrome = globalThis.chrome, oldSocket = globalThis.WebSocket;
  let onMessage, onDetach;
  const commands = [], detached = [], sockets = [];
  let finishSlow;
  let docScrollHeight = 2600;
  globalThis.chrome = {
    runtime: { id: "hoxi-test", getURL: path => `chrome-extension://hoxi-test/${path}`,
      onMessage: { addListener: fn => { onMessage = fn; } } },
    debugger: {
      attach: async target => { assert.equal(target.tabId, 42); },
      detach: async target => { detached.push(target.tabId); },
      onDetach: { addListener: fn => { onDetach = fn; } },
      sendCommand: async (target, method, params) => {
        assert.equal(target.tabId, 42);
        commands.push({ method, params });
        if (method === "Page.navigate" && params.url === "https://example.com/slow") return new Promise(resolve => { finishSlow = resolve; });
        if (method === "Runtime.evaluate") {
          if (params.expression === FULL_PAGE_HEIGHT_EXPR) return { result: { value: docScrollHeight } };
          if (params.expression.includes("function browserClipboard")) return { result: { value: { clipboardText: "selected text" } } };
          return { result: { value: { url: "https://example.com", title: "Signed in" } } };
        }
        return {};
      },
    },
    tabs: { get: async id => { assert.equal(id, 42); return { id, title: "Signed in", url: "https://example.com" }; } },
  };
  let hello;
  class Socket {
    static OPEN = 1;
    readyState = 1;
    sent = [];
    constructor(url) {
      this.url = url;
      sockets.push(this);
      setTimeout(() => this.onopen(), 0);
    }
    send(text) {
      const data = JSON.parse(text);
      if (data.token) hello = data;
      if (data.token) queueMicrotask(() => this.onmessage({ data: '{"connected":true}' }));
      else this.sent.push(data);
    }
    close() { if (this.readyState !== 3) { this.readyState = 3; this.onclose?.(); } }
  }
  globalThis.WebSocket = Socket;
  const sender = { id: "hoxi-test", url: "chrome-extension://hoxi-test/popup.html" };
  const message = data => new Promise(resolve => onMessage(data, sender, resolve));
  try {
    await import(`./worker.js?test=${Date.now()}`);
    assert.equal(onMessage({ type: "connect" }, { ...sender, url: "https://example.com" }, () => assert.fail()), false);
    assert.equal(onMessage({ type: "connect" }, { ...sender, id: "other" }, () => assert.fail()), false);
    const token = "a".repeat(64);
    const code = Buffer.from(`http://127.0.0.1:5420/api/hoxi/browser/extension#${token}`).toString("base64url");
    assert.deepEqual(await message({ type: "connect", code, tabID: 42 }), { ok: true });
    const socket = sockets[0];
    async function action(input) {
      const count = socket.sent.length;
      socket.onmessage({ data: JSON.stringify(input) });
      for (let i = 0; i < 20 && socket.sent.length === count; i++) await new Promise(resolve => setTimeout(resolve, 1));
      assert.equal(socket.sent.length, count + 1);
      return socket.sent.at(-1);
    }
    assert.equal((await action({ action: "state" })).result.tabs.length, 1);
    assert.match((await action({ action: "type", tabID: "99", text: "wrong tab" })).error, /not active/);
    assert.equal((await action({ action: "state", tabID: "42" })).result.tabID, "42");
    assert.match((await action({ action: "tab_select", tabID: "99" })).error, /only the selected tab/);
    assert.match((await action({ action: "tab_close", tabID: "42" })).error, /only the selected tab/);
    assert.match((await action({ action: "navigate", url: "file:///private.txt" })).error, /HTTP/);
    assert.equal(commands.filter(c => !["Runtime.evaluate", "Page.enable", "Network.enable", "Runtime.enable", "Page.getFrameTree"].includes(c.method)).length, 0);
    await action({ action: "navigate", url: "https://example.com/account" });
    await action({ action: "type", text: "hello" });
    await action({ action: "key", key: "Control++" });
    await action({ action: "key", key: "." });
    await action({ action: "key", key: "Meta+z" });
    await action({ action: "key", key: "Meta+Shift+z" });
    assert.ok(commands.some(c => c.method === "Input.insertText" && c.params.text === "hello"));
    assert.ok(commands.some(c => c.method === "Input.dispatchKeyEvent" && c.params.type === "keyDown" && c.params.key === "+" && c.params.code === "Equal" && c.params.windowsVirtualKeyCode === 187));
    assert.ok(commands.some(c => c.method === "Input.dispatchKeyEvent" && c.params.type === "keyDown" && c.params.key === "." && c.params.code === "Period" && c.params.windowsVirtualKeyCode === 190));
    assert.ok(commands.some(c => c.method === "Input.dispatchKeyEvent" && c.params.type === "keyDown" && c.params.key === "z" && c.params.commands?.[0] === "undo"));
    assert.ok(commands.some(c => c.method === "Input.dispatchKeyEvent" && c.params.type === "keyDown" && c.params.key === "z" && c.params.commands?.[0] === "redo"));
    assert.deepEqual(hello.features, ["pointer", "zoom", "navigation", "clipboard", "developer", "viewport", "strictTab"]);

    await action({ action: "resize", width: 480, height: 720 });
    assert.deepEqual(commands.filter(c => c.method === "Emulation.setDeviceMetricsOverride").at(-1).params,
      { width: 480, height: 720, deviceScaleFactor: 1, mobile: false });
    await action({ action: "resize", width: 480, height: 720, deviceScaleFactor: 2 });
    assert.deepEqual(commands.filter(c => c.method === "Emulation.setDeviceMetricsOverride").at(-1).params,
      { width: 480, height: 720, deviceScaleFactor: 2, mobile: false });
    await action({ action: "resize", width: 800, height: 600, fullPage: true });
    assert.deepEqual(commands.filter(c => c.method === "Emulation.setDeviceMetricsOverride").at(-1).params,
      { width: 800, height: 2600, deviceScaleFactor: 1, mobile: false });
    docScrollHeight = 9999;
    await action({ action: "resize", width: 800, height: 600, fullPage: true });
    assert.deepEqual(commands.filter(c => c.method === "Emulation.setDeviceMetricsOverride").at(-1).params,
      { width: 800, height: 4096, deviceScaleFactor: 1, mobile: false });

    const resized = commands.length;
    for (const bad of [{ width: 0 }, { height: 4097 }, { width: 1.5 }, { width: "480" }, { width: 4096, height: 4096 },
      { deviceScaleFactor: 0 }, { deviceScaleFactor: 2.5 }, { deviceScaleFactor: "2" }, { width: 4096, height: 2048, deviceScaleFactor: 2 }]) {
      assert.match((await action({ action: "resize", width: 480, height: 720, ...bad })).error, /Invalid viewport/, JSON.stringify(bad));
    }
    assert.equal(commands.length, resized);
    await action({ action: "viewport_reset" });
    assert.equal(commands.at(-2).method, "Emulation.clearDeviceMetricsOverride");
    assert.equal((await action({ action: "copy" })).result.clipboardText, "selected text");
    assert.match((await action({ action: "paste", x: -1, y: 2, text: "no" })).error, /Invalid clipboard/);
    assert.match((await action({ action: "paste", x: 1, y: 2, text: "x".repeat(65537) })).error, /Invalid clipboard/);
    await action({ action: "paste", x: 1, y: 2, text: "clipboard paste" });
    assert.ok(commands.some(c => c.method === "Input.insertText" && c.params.text === "clipboard paste"));
    await action({ action: "zoom", x: 20, y: 30, scaleFactor: 1.5 });
    assert.deepEqual(commands.filter(c => c.method === "Input.synthesizePinchGesture").at(-1).params,
      { x: 20, y: 30, scaleFactor: 1.5, gestureSourceType: "mouse" });
    const zoomCount = commands.length;
    for (const bad of [{ x: -1 }, { y: 20000 }, { scaleFactor: 0 }, { scaleFactor: 5 }, { scaleFactor: "2" }]) {
      assert.match((await action({ action: "zoom", x: 20, y: 30, scaleFactor: 1.5, ...bad })).error, /Invalid zoom/);
    }
    assert.equal(commands.length, zoomCount);
    const loading = await action({ action: "navigate", url: "https://example.com/slow", async: true });
    assert.equal(loading.result.navigation.status, "loading");
    const stopped = await action({ action: "stop_loading" });
    assert.equal(stopped.result.navigation.status, "stopped");
    assert.ok(commands.some(c => c.method === "Page.stopLoading"));
    finishSlow({});
    await new Promise(resolve => setTimeout(resolve, 0));
    assert.equal((await action({ action: "state" })).result.navigation.status, "stopped");
    const press = { action: "pointer", type: "mousePressed", x: 10, y: 20, button: "right", buttons: 2, clickCount: 1, modifiers: 8 };
    assert.equal((await action(press)).result.tabs.length, 1);
    assert.deepEqual(commands.filter(c => c.method === "Input.dispatchMouseEvent").at(-1).params,
      { type: "mousePressed", x: 10, y: 20, button: "right", buttons: 2, clickCount: 1, modifiers: 8 });
    const dispatched = commands.length;
    for (const bad of [{ type: "mouseWheel" }, { button: "back" }, { x: -1 }, { y: Number.MAX_VALUE }, { buttons: 8 },
      { clickCount: 4 }, { modifiers: 16 }, { buttons: 1.5 }, { x: "10" }]) {
      assert.match((await action({ ...press, ...bad })).error, /Invalid pointer/, JSON.stringify(bad));
    }
    assert.equal(commands.length, dispatched);
    assert.deepEqual(await message({ type: "disconnect" }), { ok: true });
    assert.deepEqual(detached, [42]);
    assert.equal(socket.readyState, 3);
    onDetach({ tabId: 42 });
    assert.deepEqual(detached, [42]);
  } finally {
    await message({ type: "disconnect" });
    globalThis.chrome = oldChrome;
    globalThis.WebSocket = oldSocket;
  }
});

test("worker supports persistent linkToken reconnect, per-tab state isolation, tab_close and onDetach fallback", async () => {
  const oldChrome = globalThis.chrome, oldSocket = globalThis.WebSocket;
  let onMessage, onCreated, onDetach, onEvent;
  const attached = new Set(), removed = [], activated = [], sockets = [];
  const badges = new Map();
  const store = {};
  const tabMeta = new Map([
    [10, { id: 10, title: "Main Tab", url: "https://example.com", frame: "frame-10" }],
    [11, { id: 11, title: "Popup Tab", url: "https://example.com/popup", frame: "frame-11" }],
    [12, { id: 12, title: "New Tab", url: "https://example.com/new", frame: "frame-12" }],
  ]);
  globalThis.chrome = {
    action: {
      setBadgeText: async ({ tabId, text }) => { if (text) badges.set(tabId, text); else badges.delete(tabId); },
      setBadgeBackgroundColor: async () => {},
    },
    runtime: { id: "hoxi-test", getURL: path => `chrome-extension://hoxi-test/${path}`,
      onMessage: { addListener: fn => { onMessage = fn; } } },
    storage: {
      local: {
        get: async key => ({ [key]: store[key] }),
        set: async obj => { Object.assign(store, obj); },
      },
    },
    debugger: {
      attach: async target => { attached.add(target.tabId); },
      detach: async target => {
        attached.delete(target.tabId);
        // Simulate Chrome firing onDetach when detaching a closed secondary tab.
        onDetach?.({ tabId: target.tabId });
      },
      onDetach: { addListener: fn => { onDetach = fn; } },
      onEvent: { addListener: fn => { onEvent = fn; } },
      sendCommand: async (target, method) => {
        if (method === "Page.getFrameTree") {
          const info = tabMeta.get(target.tabId);
          return { frameTree: { frame: { id: info?.frame || `frame-${target.tabId}` } } };
        }
        if (method === "Runtime.evaluate") {
          const info = tabMeta.get(target.tabId) || { url: "https://example.com", title: "Tab" };
          return { result: { value: { url: info.url, title: info.title } } };
        }
        return {};
      },
    },
    tabs: {
      get: async id => tabMeta.get(id) || { id, title: "Tab", url: "https://example.com" },
      create: async ({ url }) => ({ id: 12, title: "New Tab", url }),
      update: async (id, props) => { if (props?.active) activated.push(id); },
      remove: async id => { removed.push(id); },
      onCreated: { addListener: fn => { onCreated = fn; } },
    },
  };
  const persistentToken = "b".repeat(64);
  class Socket {
    static OPEN = 1;
    readyState = 1;
    sent = [];
    events = [];
    lastToken = "";
    constructor(url) {
      this.url = url;
      sockets.push(this);
      setTimeout(() => this.onopen(), 0);
    }
    send(text) {
      const data = JSON.parse(text);
      if (data.token) {
        this.lastToken = data.token;
        queueMicrotask(() => this.onmessage({ data: JSON.stringify({ connected: true, linkToken: persistentToken }) }));
      } else if (data.heartbeat) {
        this.events.push(data);
      } else {
        this.sent.push(data);
      }
    }
    close() { if (this.readyState !== 3) { this.readyState = 3; this.onclose?.(); } }
  }
  globalThis.WebSocket = Socket;
  const sender = { id: "hoxi-test", url: "chrome-extension://hoxi-test/popup.html" };
  const message = data => new Promise(resolve => onMessage(data, sender, resolve));
  try {
    await import(`./worker.js?test=${Date.now() + 1}`);
    const oneTime = "a".repeat(64);
    const code = Buffer.from(`http://127.0.0.1:5420/api/hoxi/browser/extension#${oneTime}`).toString("base64url");
    assert.deepEqual(await message({ type: "connect", code, tabID: 10 }), { ok: true });
    assert.equal(sockets[0].lastToken, oneTime);
    await message({ type: "disconnect" });

    // Reconnect with an empty code using the persisted linkToken.
    const status = await message({ type: "status" });
    assert.equal(status.hasSavedEndpoint, true);
    assert.deepEqual(await message({ type: "connect", code: "", tabID: 10 }), { ok: true });
    const socket = sockets[1];
    assert.equal(socket.lastToken, persistentToken);

    async function action(input) {
      const count = socket.sent.length;
      socket.onmessage({ data: JSON.stringify(input) });
      for (let i = 0; i < 20 && socket.sent.length === count; i++) await new Promise(resolve => setTimeout(resolve, 1));
      return socket.sent.at(-1);
    }
    // Emit a diagnostic error and loading state on tab 10 before opening child tab 11.
    onEvent({ tabId: 10 }, "Runtime.consoleAPICalled", { type: "error", args: [{ type: "string", value: "tab10-only-error" }] });
    onEvent({ tabId: 10 }, "Page.frameStartedNavigating", { frameId: "frame-10", url: "https://example.com/loading10" });

    // Auto-follow child tab opened from tab 10.
    onCreated({ id: 11, openerTabId: 10, url: "https://example.com/popup", title: "Popup Tab" });
    await new Promise(resolve => setTimeout(resolve, 10));
    assert.equal(attached.has(11), true);
    const afterPopup = await action({ action: "state" });
    assert.equal(afterPopup.result.tabID, "11");
    assert.equal(afterPopup.result.tabs.length, 2);
    // Tab 11 must not inherit tab 10's loading status or diagnostics.
    assert.equal(afterPopup.result.navigation.status, "ready");
    assert.deepEqual((await action({ action: "diagnostics" })).result.diagnostics, []);
    assert.equal(badges.size, 0, "inspector polling must not indicate AI activity");
    await action({ action: "diagnostics", agentActivity: true });
    assert.deepEqual([...badges], [[11, "AI"]]);
    assert.equal(socket.events.at(-1).activeTab, "11");
    assert.ok((await action({ action: "tab_select", tabID: "999", agentActivity: true })).error);
    assert.equal(badges.size, 0, "failed selection must not highlight the fallback tab");

    // Record tab 11 diagnostics while tab 10 still keeps its own diagnostics.
    onEvent({ tabId: 11 }, "Runtime.consoleAPICalled", { type: "error", args: [{ type: "string", value: "tab11-only-error" }] });
    assert.equal((await action({ action: "diagnostics" })).result.diagnostics[0].message, "tab11-only-error");

    // Create a new tab via tab_new, then close the active tab 12 -> must activate fallback tab 10 and refresh mainFrame.
    const initialURLs = [], navigations = [];
    const sendBeforeWait = chrome.debugger.sendCommand;
    chrome.tabs.create = async ({ url }) => { initialURLs.push(url); return { id: 12, url }; };
    chrome.debugger.sendCommand = async (target, method, params) => {
      if (method !== "Page.navigate") return sendBeforeWait(target, method, params);
      assert.ok(attached.has(target.tabId));
      navigations.push([target.tabId, params.url]);
      return { frameId: "frame-12" };
    };
    const count = socket.sent.length;
    socket.onmessage({ data: JSON.stringify({ action: "tab_new", url: "https://example.com/new", waitUntil: "load", agentActivity: true }) });
    await new Promise(resolve => setTimeout(resolve, 10));
    assert.deepEqual(initialURLs, ["about:blank"]);
    assert.deepEqual(navigations, [[12, "https://example.com/new"]]);
    assert.equal(socket.sent.length, count, "must not reply before the new tab loads");
    onEvent({ tabId: 12 }, "Network.requestWillBeSent", { requestId: "doc12", frameId: "frame-12", type: "Document", request: { url: "https://example.com/new" } });
    onEvent({ tabId: 12 }, "Network.loadingFinished", { requestId: "doc12" });
    onEvent({ tabId: 12 }, "Page.loadEventFired", {});
    for (let i = 0; i < 100 && socket.sent.length === count; i++) await new Promise(resolve => setTimeout(resolve, 5));
    assert.equal(socket.sent.length, count + 1);
    const created = socket.sent.at(-1);
    chrome.debugger.sendCommand = sendBeforeWait;
    assert.deepEqual([...badges], [[12, "AI"]]);
    assert.equal(created.result.tabID, "12");
    assert.equal(created.result.tabs.length, 3);
    assert.deepEqual((await action({ action: "diagnostics" })).result.diagnostics, []);

    tabMeta.get(10).frame = "frame-10-refreshed";
    const closedActive = await action({ action: "tab_close", tabID: "12" });
    assert.equal(badges.size, 0);
    assert.equal(closedActive.result.tabID, "10");
    assert.equal(closedActive.result.tabs.length, 2);
    assert.deepEqual(removed, [12]);
    assert.equal(activated.at(-1), 10);
    // Tab 10 still has its own error and loading state, unaffected by tab 11 or 12.
    assert.equal(closedActive.result.navigation.status, "loading");
    assert.equal((await action({ action: "diagnostics" })).result.diagnostics[0].message, "tab10-only-error");

    // Switch to tab 11, then simulate debugger onDetach on active tab 11 -> must fall back & activate tab 10 and refresh mainFrame without disconnecting!
    await action({ action: "tab_select", tabID: "11" });
    tabMeta.get(10).frame = "frame-10-after-detach";
    const original = chrome.debugger.sendCommand;
    const input = [];
    chrome.debugger.sendCommand = async (target, method, params) => {
      if (method.startsWith("Input.")) {
        input.push(target.tabId);
        if (input.length === 1) onDetach({ tabId: 11 });
      }
      return original(target, method, params);
    };
    const interrupted = await action({ action: "click", x: 50, y: 50, agentActivity: true });
    assert.match(interrupted.error, /tab disconnected/);
    assert.deepEqual(input, [11], "detaching the target must not click the root tab");
    assert.equal(badges.size, 0);
    await new Promise(resolve => setTimeout(resolve, 10));
    assert.equal(socket.readyState, 1);
    assert.equal(activated.at(-1), 10);
    const afterDetach = await action({ action: "state" });
    assert.equal(socket.events.at(-1).detachedTab, "11");
    assert.equal(afterDetach.result.tabID, "10");
    assert.equal(afterDetach.result.tabs.length, 1);
    // Refreshed mainFrame works for subsequent navigation events on tab 10.
    onEvent({ tabId: 10 }, "Page.navigatedWithinDocument", { frameId: "frame-10-after-detach", url: "https://example.com/#settled" });
    assert.equal((await action({ action: "state" })).result.navigation.status, "ready");
  } finally {
    await message({ type: "disconnect" });
    globalThis.chrome = oldChrome;
    globalThis.WebSocket = oldSocket;
  }
});

test("worker detaches orphaned tabs without tearing down a replacement link and ignores background tabs", async () => {
  const oldChrome = globalThis.chrome, oldSocket = globalThis.WebSocket;
  let onMessage, onCreated;
  const attached = new Set(), detached = [], sockets = [];
  let releaseAttach11, releasePageEnable12;
  const tabMeta = new Map([
    [10, { id: 10, title: "Root", url: "https://example.com", frame: "f10" }],
    [11, { id: 11, title: "Late Attach", url: "https://example.com/late", frame: "f11" }],
    [12, { id: 12, title: "Slow Enable", url: "https://example.com/slow", frame: "f12" }],
    [13, { id: 13, title: "Background", url: "https://example.com/bg", frame: "f13" }],
  ]);
  globalThis.chrome = {
    runtime: { id: "hoxi-test", getURL: path => `chrome-extension://hoxi-test/${path}`,
      onMessage: { addListener: fn => { onMessage = fn; } } },
    debugger: {
      attach: async target => {
        if (target.tabId === 11) {
          await new Promise(resolve => { releaseAttach11 = resolve; });
        }
        attached.add(target.tabId);
      },
      detach: async target => {
        attached.delete(target.tabId);
        detached.push(target.tabId);
      },
      onDetach: { addListener: () => {} },
      onEvent: { addListener: () => {} },
      sendCommand: async (target, method) => {
        if (target.tabId === 12 && method === "Page.enable" && !releasePageEnable12) {
          await new Promise(resolve => { releasePageEnable12 = resolve; });
        }
        if (!attached.has(target.tabId)) throw new Error("Debugger is not attached");
        if (method === "Page.getFrameTree") return { frameTree: { frame: { id: tabMeta.get(target.tabId)?.frame || "f" } } };
        if (method === "Runtime.evaluate") {
          const info = tabMeta.get(target.tabId) || { url: "https://example.com", title: "Tab" };
          return { result: { value: { url: info.url, title: info.title } } };
        }
        return {};
      },
    },
    tabs: {
      get: async id => tabMeta.get(id),
      onCreated: { addListener: fn => { onCreated = fn; } },
    },
  };
  class Socket {
    static OPEN = 1;
    readyState = 1;
    sent = [];
    constructor(url) {
      this.url = url;
      sockets.push(this);
      setTimeout(() => this.onopen(), 0);
    }
    send(text) {
      const data = JSON.parse(text);
      if (data.token) queueMicrotask(() => this.onmessage({ data: '{"connected":true}' }));
      else this.sent.push(data);
    }
    close() { if (this.readyState !== 3) { this.readyState = 3; this.onclose?.(); } }
  }
  globalThis.WebSocket = Socket;
  const sender = { id: "hoxi-test", url: "chrome-extension://hoxi-test/popup.html" };
  const message = data => new Promise(resolve => onMessage(data, sender, resolve));
  try {
    await import(`./worker.js?test=${Date.now() + 2}`);
    const code = Buffer.from(`http://127.0.0.1:5420/api/hoxi/browser/extension#${"c".repeat(64)}`).toString("base64url");
    assert.deepEqual(await message({ type: "connect", code, tabID: 10 }), { ok: true });

    // Background tab opened by user (active: false) must not attach or steal active tabID.
    onCreated({ id: 13, openerTabId: 10, active: false, url: "https://example.com/bg", title: "Background" });
    await new Promise(resolve => setTimeout(resolve, 10));
    assert.equal(attached.has(13), false);

    // Start attaching two foreground tabs that stall during attach / Page.enable, then disconnect mid-flight.
    onCreated({ id: 11, openerTabId: 10, active: true, url: "https://example.com/late", title: "Late Attach" });
    onCreated({ id: 12, openerTabId: 10, active: true, url: "https://example.com/slow", title: "Slow Enable" });
    await new Promise(resolve => setTimeout(resolve, 10));
    assert.equal(attached.has(12), true);

    assert.deepEqual(await message({ type: "disconnect" }), { ok: true });
    assert.deepEqual(await message({ type: "connect", code, tabID: 12 }), { ok: true });
    releaseAttach11();
    releasePageEnable12();
    await new Promise(resolve => setImmediate(resolve));

    assert.deepEqual([...attached], [12], "old setup must only detach its own tabs");
    const replacement = sockets.at(-1);
    replacement.onmessage({ data: JSON.stringify({ action: "state" }) });
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(replacement.sent.at(-1)?.result?.tabID, "12");

    assert.deepEqual(await message({ type: "disconnect" }), { ok: true });
    assert.equal(attached.size, 0, `expected all tabs detached after disconnect race, still attached: ${[...attached]}`);
    assert.ok(detached.includes(10) && detached.includes(11) && detached.includes(12));
  } finally {
    await message({ type: "disconnect" });
    globalThis.chrome = oldChrome;
    globalThis.WebSocket = oldSocket;
  }
});

test("worker parity: reload/back wait, tab_new default load, invalid wait selector, text select, and click popup settle", async () => {
  const oldChrome = globalThis.chrome, oldSocket = globalThis.WebSocket;
  let onMessage, onCreated, onEvent;
  const attached = new Set(), sockets = [], createURLs = [], navCalls = [], evalExprs = [];
  const tabMeta = new Map([
    [20, { id: 20, title: "Main", url: "https://example.com/a", frame: "f20" }],
    [21, { id: 21, title: "Popup", url: "https://example.com/popup", frame: "f21" }],
    [22, { id: 22, title: "NewTab", url: "https://example.com/new", frame: "f22" }],
  ]);
  globalThis.chrome = {
    runtime: {
      id: "hoxi-test",
      getURL: path => `chrome-extension://hoxi-test/${path}`,
      onMessage: { addListener: fn => { onMessage = fn; } },
    },
    debugger: {
      attach: async target => { attached.add(target.tabId); },
      detach: async target => { attached.delete(target.tabId); },
      onDetach: { addListener: () => {} },
      onEvent: { addListener: fn => { onEvent = fn; } },
      sendCommand: async (target, method, params) => {
        if (method === "Page.getFrameTree") return { frameTree: { frame: { id: tabMeta.get(target.tabId)?.frame || "f" } } };
        if (method === "Page.reload") return {};
        if (method === "Page.getNavigationHistory") {
          return { currentIndex: 1, entries: [{ id: 101, url: "https://example.com/prev" }, { id: 102, url: "https://example.com/a" }] };
        }
        if (method === "Page.navigateToHistoryEntry") return {};
        if (method === "Page.navigate") {
          navCalls.push([target.tabId, params.url]);
          return { frameId: tabMeta.get(target.tabId)?.frame || "f" };
        }
        if (method === "Input.dispatchMouseEvent" && params.type === "mouseReleased" && params.x === 33) {
          setTimeout(() => {
            onCreated({ id: 21, openerTabId: 20, active: true, url: "https://example.com/popup", title: "Popup" });
          }, 5);
          return {};
        }
        if (method === "Runtime.evaluate") {
          evalExprs.push(params.expression);
          if (params.expression.includes("locatePageElement") && params.expression.includes("::bad-pseudo(")) {
            return { result: { value: { status: "invalid_selector", blocker: "SyntaxError" } } };
          }
          if (params.expression.includes("selectPageOption")) {
            assert.ok(params.expression.includes("parseTextSel"), "select expression must include shared text-selector helper");
            assert.ok(params.expression.includes('select:has-text(\\"Plan\\")') || params.expression.includes('select:has-text("Plan")'));
            return { result: { value: { selectedValue: "pro", selectedText: "Pro" } } };
          }
          const info = tabMeta.get(target.tabId) || { url: "https://example.com", title: "Tab" };
          return { result: { value: { url: info.url, title: info.title } } };
        }
        return {};
      },
    },
    tabs: {
      get: async id => tabMeta.get(id),
      create: async ({ url }) => { createURLs.push(url); return { id: 22, title: "NewTab", url }; },
      update: async () => {},
      onCreated: { addListener: fn => { onCreated = fn; } },
    },
  };
  class Socket {
    static OPEN = 1;
    readyState = 1;
    sent = [];
    constructor(url) { this.url = url; sockets.push(this); setTimeout(() => this.onopen(), 0); }
    send(text) {
      const data = JSON.parse(text);
      if (data.token) queueMicrotask(() => this.onmessage({ data: '{"connected":true}' }));
      else if (!data.heartbeat) this.sent.push(data);
    }
    close() { if (this.readyState !== 3) { this.readyState = 3; this.onclose?.(); } }
  }
  globalThis.WebSocket = Socket;
  const sender = { id: "hoxi-test", url: "chrome-extension://hoxi-test/popup.html" };
  const message = data => new Promise(resolve => onMessage(data, sender, resolve));
  try {
    await import(`./worker.js?test=${Date.now() + 3}`);
    const code = Buffer.from(`http://127.0.0.1:5420/api/hoxi/browser/extension#${"d".repeat(64)}`).toString("base64url");
    assert.deepEqual(await message({ type: "connect", code, tabID: 20 }), { ok: true });
    const socket = sockets[0];
    const sendAction = input => {
      const count = socket.sent.length;
      socket.onmessage({ data: JSON.stringify(input) });
      return async () => {
        for (let i = 0; i < 200 && socket.sent.length === count; i++) await new Promise(r => setTimeout(r, 5));
        assert.equal(socket.sent.length, count + 1);
        return socket.sent.at(-1);
      };
    };

    // 1. reload waits for domcontentloaded even though Page.reload returns {}.
    const waitReload = sendAction({ action: "reload", waitUntil: "domcontentloaded", timeoutMs: 2000 });
    await new Promise(r => setTimeout(r, 25));
    assert.equal(socket.sent.length, 0, "reload must wait until DOMContentLoaded fires");
    onEvent({ tabId: 20 }, "Page.domContentEventFired", {});
    const reloadRes = await waitReload();
    assert.equal(reloadRes.error, undefined);

    // 2. back waits for load when history entry exists even though navigateToHistoryEntry returns {}.
    const prevCount = socket.sent.length;
    const waitBack = sendAction({ action: "back", waitUntil: "load", timeoutMs: 2000 });
    await new Promise(r => setTimeout(r, 25));
    assert.equal(socket.sent.length, prevCount, "back must wait until load completes");
    onEvent({ tabId: 20 }, "Network.requestWillBeSent", { requestId: "doc-back", frameId: "f20", type: "Document", request: { url: "https://example.com/prev" } });
    onEvent({ tabId: 20 }, "Network.loadingFinished", { requestId: "doc-back" });
    onEvent({ tabId: 20 }, "Page.loadEventFired", {});
    const backRes = await waitBack();
    assert.equal(backRes.error, undefined);

    // 3. wait(state="hidden") fails fast on invalid_selector instead of returning matched=true.
    const badWait = await sendAction({ action: "wait", selector: "button::bad-pseudo(", state: "hidden", timeoutMs: 2000 })();
    assert.match(badWait.error || "", /Invalid selector/i);

    // 4. select uses shared text-selector helper from protocol.js.
    const selRes = await sendAction({ action: "select", selector: 'select:has-text("Plan")', text: "Pro" })();
    assert.equal(selRes.result?.selectedValue, "pro");

    // 5. click settles attaching child popup tab before returning state(link) so batch sees popup_opened.
    const clickRes = await sendAction({ action: "click", x: 33, y: 44 })();
    assert.equal(clickRes.result?.tabID, "21", "click must return newly opened popup tabID");

    // 6. tab_new with non-about:blank URL routes through navigate() even without explicit waitUntil.
    const tabNewCount = socket.sent.length;
    const waitTabNew = sendAction({ action: "tab_new", url: "https://example.com/new" });
    await new Promise(r => setTimeout(r, 25));
    assert.deepEqual(createURLs, ["about:blank"]);
    assert.deepEqual(navCalls, [[22, "https://example.com/new"]]);
    assert.equal(socket.sent.length, tabNewCount, "tab_new must wait for default load before replying");
    onEvent({ tabId: 22 }, "Network.requestWillBeSent", { requestId: "doc-22", frameId: "f22", type: "Document", request: { url: "https://example.com/new" } });
    onEvent({ tabId: 22 }, "Network.loadingFinished", { requestId: "doc-22" });
    onEvent({ tabId: 22 }, "Page.loadEventFired", {});
    const tabNewRes = await waitTabNew();
    assert.equal(tabNewRes.result?.tabID, "22");
  } finally {
    await message({ type: "disconnect" });
    globalThis.chrome = oldChrome;
    globalThis.WebSocket = oldSocket;
  }
});
