import { batch, createEffect, createMemo, createSignal, onCleanup, untrack } from "solid-js";
import { BrowserInputBuffer } from "./browser-input";
import { workspace, setWorkspace } from "./workspace-state";
import { surfaceMode } from "./layout";
import { sessionDirectory } from "./session-query";
import { t } from "../i18n";
import { createBrowserClipboard } from "./browser-clipboard";
import { createBrowserWorkflows } from "./browser-workflows";
import { createBrowserDeveloper, browserViewportPresets } from "./browser-developer";
import { writeDesktopClipboard } from "../services/desktop-events";
import {
  connectBrowserStream, createChromePairing, displayBrowserAddress, executeBrowserAction, fetchBrowserState,
  formatBrowserError, normalizeBrowserAddress, releaseBrowserPointer, resolveBrowserInspectorSessionID,
  resolveChromeConnectPlan, observeBrowserVisibility, decodeBrowserFrame,
  browserLoadPhase, requiresBrowserTakeover, isPassiveBrowserPreview,
  type BrowserAction, type BrowserActionResult, type BrowserScope, type BrowserState, type BrowserStreamPhase,
} from "./browser";

interface Connection {
  scope: BrowserScope;
  controller: AbortController;
  tabEpoch: number;
  pageEpoch: number;
  pending: number;
  navPending: number;
  streamDirty: boolean;
  inputs: BrowserInputBuffer;
  pointerUsed: boolean;
  manualRequested: boolean;
  revision: number;
  flushScheduled: boolean;
  queue: Promise<void>;
}

const NAV_ACTIONS = new Set<BrowserAction["action"]>([
  "navigate", "back", "forward", "reload", "tab_new", "tab_select", "tab_close", "close", "control", "mode",
]);
const TAB_EPOCH_ACTIONS = new Set<BrowserAction["action"]>([
  "tab_new", "tab_select", "tab_close", "resize", "viewport_reset", "close", "mode",
]);

export function createBrowserController() {
  const [state, setState] = createSignal<BrowserState | null>(null);
  const [frame, setFrame] = createSignal<string | null>(null);
  const [url, setURL] = createSignal("");
  const [error, setError] = createSignal("");
  const [pollError, setPollError] = createSignal("");
  const [busy, setBusy] = createSignal(false);
  const [stopping, setStopping] = createSignal(false);
  const [streamPhase, setStreamPhase] = createSignal<BrowserStreamPhase>("connecting");
  const [now, setNow] = createSignal(Date.now());
  const [requestedURL, setRequestedURL] = createSignal("");
  const [pairCode, setPairCode] = createSignal("");
  const [pairExpires, setPairExpires] = createSignal(0);
  const [pairCopied, setPairCopied] = createSignal(false);
  const [visible, setVisible] = createSignal(true);
  const [previewEnabled, setPreviewEnabled] = createSignal(true);
  const [layoutViewport, setViewport] = createSignal<{ width: number; height: number; deviceScaleFactor: number } | null>(null);
  const [streamGeneration, setStreamGeneration] = createSignal(0);
  const [frameSize, setFrameSize] = createSignal({ width: 0, height: 0 });
  const scope = createMemo(() => {
    const sessionID = resolveBrowserInspectorSessionID(surfaceMode(), workspace.activeBrowserScopeID, workspace.activeSessionID);
    const directory = workspace.activeSessionID
      ? sessionDirectory(workspace.activeSessionID)
      : workspace.rootDir;
    return sessionID && directory ? { sessionID, directory } : null;
  }, null, { equals: (left, right) => left?.sessionID === right?.sessionID && left?.directory === right?.directory });
  let current: Connection | null = null;
  let editingURL = false;
  let frameEpoch = -1;
  const running = () => Boolean(state()?.tabs.length);
  const chromeLinked = () => state()?.mode === "chrome";
  const windowMode = () => {
    const currentState = state();
    return currentState ? currentState.mode === "window" : true;
  };
  const headlessMode = () => !windowMode() && !chromeLinked();
  const backgroundMode = () => state()?.mode === "background";
  const passivePreview = createMemo(() => isPassiveBrowserPreview(state()));
  const chromeViewportLinked = createMemo(() => chromeLinked() && state()?.connected !== false);
  // Memoized so the frame stream effect subscribes to a boolean that only
  // notifies on real flips, not to every poll/action state object. Reading
  // state() through a plain function re-ran the stream effect (and rebuilt the
  // WebSocket) on every state update, making the preview flicker.
  const effectivePreview = createMemo(() => headlessMode() || previewEnabled());
  const pairing = () => Boolean(pairCode() || state()?.pairing);
  const selectedTab = createMemo(() => state()?.tabID);
  onCleanup(observeBrowserVisibility(setVisible));

  function replaceFrame(next: string | null) {
    const previous = frame();
    setFrame(next);
    if (previous?.startsWith("blob:")) URL.revokeObjectURL(previous);
  }

  function valid(connection: Connection) {
    const active = scope();
    return current === connection && !connection.controller.signal.aborted &&
      active?.sessionID === connection.scope.sessionID && active?.directory === connection.scope.directory;
  }

  function applyState(next: BrowserState) {
    if (next.mode === "chrome") setPairCode("");
    const previous = state();
    batch(() => {
      if (previous?.tabID !== next.tabID || previous?.mode !== next.mode) replaceFrame(null);
      // Viewport emulation is opt-in per connection, not a cross-session preference.
      if (!previous || previous.mode !== next.mode || (previous.tabs.length && !next.tabs.length) ||
        (next.mode === "window" && !next.canFitPanel && developer.viewportMode() === "fit")) {
        developer.setViewportMode(next.mode === "window" || next.mode === "chrome" ? "actual" : "fit");
      }
      setState(next);
    });
    if (!editingURL) {
      const address = next.navigation?.status === "loading" || next.navigation?.status === "failed" ? next.navigation.url : next.url;
      if (address === "about:blank" || (!address && !next.tabs.length)) {
        setURL("");
      } else if (address) {
        setURL(displayBrowserAddress(address));
      }
    }
    if (!next.tabs.length) replaceFrame(null);
  }

  function enqueueAction(connection: Connection, action: BrowserAction, guard = () => true): Promise<BrowserActionResult | undefined> | undefined {
    if (!valid(connection)) return;
    const needsFrame = action.action === "wheel" || action.action === "zoom" || action.action === "context" ||
      (action.action === "pointer" && action.phase !== "up" && action.phase !== "cancel");
    const inputSize = needsFrame ? frameSize() : undefined;
    const sizing = action.action === "resize" || action.action === "viewport_reset";
    if (!sizing) connection.revision++;
    const isNav = NAV_ACTIONS.has(action.action);
    if (TAB_EPOCH_ACTIONS.has(action.action)) connection.tabEpoch++;
    if (["navigate", "back", "forward", "reload", "tab_new", "tab_select", "tab_close", "close"].includes(action.action) ||
      (action.action === "control" && action.manual === false)) connection.pageEpoch++;
    connection.pending++;
    if (TAB_EPOCH_ACTIONS.has(action.action)) {
      connection.streamDirty = true;
      setStreamGeneration(value => value + 1);
    }
    if (isNav) {
      connection.navPending++;
      setBusy(true);
    }
    // The error banner itself changes the viewport height; the resulting
    // layout-driven resize must not dismiss an error the user has not seen.
    if (!sizing) setError("");
    const result = connection.queue.then(async () => {
      try {
        if (!valid(connection) || !guard()) return;
        // A queued interaction must not hit a new viewport. Releases still
        // reach Chrome even after the previous frame becomes invalid.
        if (inputSize && (!isFrameCurrent() || frameSize() !== inputSize)) return;
        if (requiresBrowserTakeover(action) && !state()?.manual) throw new Error(t("inspector.browser.takeoverFailed"));
        const next = await executeBrowserAction(connection.scope, action, connection.controller.signal);
        if (valid(connection)) {
          // Selection text is a transient reply, never part of reactive state.
          const { clipboardText: _text, clipboardError: _error, context: _context, ...page } = next;
          applyState(page);
          if (action.action === "close" || action.action === "mode") { replaceFrame(null); setPairCode(""); }
          if (guard()) return next;
        }
      } catch (err) {
        if (valid(connection)) setError(formatBrowserError(err));
      } finally {
        if (action.action === "control") connection.manualRequested = false;
        connection.pending--;
        if (isNav) {
          connection.navPending--;
          if (valid(connection)) setBusy(connection.navPending > 0);
        }
        if (valid(connection)) {
          flushBufferedInputs(connection);
          if (connection.pending === 0 && connection.streamDirty) {
            connection.streamDirty = false;
            setStreamGeneration(value => value + 1);
          }
        }
      }
    });
    connection.queue = result.then(() => {});
    return result;
  }

  function pageIdentity() {
    // Read reactive sources even before the first connection is attached.
    const active = scope(), page = state();
    const connection = current;
    if (!active || !connection || !valid(connection)) return "";
    return JSON.stringify([connection.scope, connection.pageEpoch, connection.tabEpoch, page?.tabID, page?.url, page?.navigation?.startedAt]);
  }

  async function requestPageAction(action: BrowserAction) {
    const connection = current;
    if (!connection || !isFrameCurrent()) return;
    const identity = pageIdentity();
    const guard = () => pageIdentity() === identity;
    flushBufferedInputs(connection);
    if (!state()?.manual && !connection.manualRequested) {
      connection.manualRequested = true;
      enqueueAction(connection, { action: "control", manual: true }, guard);
    }
    return enqueueAction(connection, action, guard);
  }

  const clipboard = createBrowserClipboard({ identity: pageIdentity, isCurrent: isFrameCurrent,
    request: requestPageAction, send, pageURL: () => state()?.url || "", onError: setError });
  const workflows = createBrowserWorkflows({ scope, tab: () => state()?.tabID,
    enabled: () => workspace.inspectorOpen && workspace.inspectorTab === "browser" && visible() && headlessMode(),
    request: requestPageAction, send, error: setError });
  const developer = createBrowserDeveloper({ scope, tab: () => state()?.tabID, frame,
    enabled: () => workspace.inspectorOpen && workspace.inspectorTab === "browser" && visible(), error: setError });
  const viewport = createMemo(() => {
    if (passivePreview()) return null;
    const mode = developer.viewportMode();
    if (mode === "actual") return null;
    return mode === "fit" || mode === "page" ? layoutViewport() : browserViewportPresets[mode];
  });
  const desktopPanel = createMemo(() => windowMode() && state()?.canFitPanel && developer.viewportMode() === "fit" ? layoutViewport() : null);
  const headlessRunning = createMemo(() => running() && headlessMode() && !passivePreview());
  const fullPageMode = () => !passivePreview() && developer.viewportMode() === "page" && headlessMode();

  function flushBufferedInputs(connection: Connection) {
    if (!valid(connection)) return;
    for (const action of connection.inputs.drain()) enqueueAction(connection, action);
  }

  function scheduleInputFlush(connection: Connection) {
    if (connection.flushScheduled || connection.pending > 0) return;
    connection.flushScheduled = true;
    requestAnimationFrame(() => {
      connection.flushScheduled = false;
      if (valid(connection) && connection.pending === 0) {
        flushBufferedInputs(connection);
      }
    });
  }

  function send(action: BrowserAction) {
    // A user gesture proves the panel is interactive even when WKWebView's
    // visibility state lags behind showing/restoring the native window.
    const release = action.action === "pointer" && (action.phase === "cancel" || action.phase === "up");
    if (passivePreview() && !release && (action.action === "pointer" || requiresBrowserTakeover(action))) return;
    if (action.action !== "pointer" || action.phase !== "cancel") setVisible(true);
    const connection = current;
    // Releases are never dropped, or the page would stay pressed.
    if (!connection || !valid(connection) || (stopping() && !release)) return;
    if (requiresBrowserTakeover(action) && !state()?.manual && !connection.manualRequested) {
      connection.manualRequested = true;
      flushBufferedInputs(connection);
      enqueueAction(connection, { action: "control", manual: true });
    }
    if (["navigate", "back", "forward", "reload"].includes(action.action)) {
      action = { ...action, async: !chromeLinked() || state()?.navigationControls === true };
      if (action.url) setRequestedURL(action.url);
    }
    if (!running() && headlessMode() && (action.action === "navigate" || action.action === "tab_new")) {
      const size = viewport();
      if (size) enqueueAction(connection, { action: "resize", ...size, fullPage: fullPageMode() });
    }
    if (action.action === "pointer" && action.phase === "down") connection.pointerUsed = true;
    if (connection.inputs.add(action)) {
      scheduleInputFlush(connection);
      return;
    }
    flushBufferedInputs(connection);
    enqueueAction(connection, action);
  }

  function consumePendingBrowserURL() {
    const pendingURL = workspace.inspectedBrowserURL;
    if (
      !pendingURL ||
      !workspace.inspectorOpen ||
      workspace.inspectorTab !== "browser" ||
      !current ||
      !valid(current)
    ) {
      return;
    }
    setWorkspace("inspectedBrowserURL", null);
    editingURL = false;
    setPreviewEnabled(true);
    const target = normalizeBrowserAddress(pendingURL);
    if (!target) {
      setURL(pendingURL);
      setError(t("inspector.browser.invalidURL"));
      return;
    }
    setURL(displayBrowserAddress(target));
    send({ action: "navigate", url: target });
  }

  async function pairChrome() {
    const connection = current;
    if (!connection || !valid(connection) || connection.pending > 0) return;
    connection.pending++;
    setBusy(true);
    setError("");
    try {
      const result = await createChromePairing(connection.scope, connection.controller.signal);
      if (valid(connection)) { setPairCode(result.code); setPairExpires(Date.now() + result.expiresIn * 1000); setPairCopied(false); }
    } catch (err) {
      if (valid(connection)) setError(formatBrowserError(err));
    } finally {
      connection.pending--;
      if (valid(connection)) setBusy(false);
    }
  }

  async function copyChromeCode() {
    const connection = current;
    if (!connection || !valid(connection) || Date.now() >= pairExpires()) return;
    try { await writeDesktopClipboard(pairCode()); if (valid(connection)) setPairCopied(true); }
    catch { if (valid(connection)) setError(t("inspector.browser.clipboardUnavailable")); }
  }

  async function connectExistingChrome() {
    const connection = current;
    if (!connection || !valid(connection) || busy()) return;
    const plan = resolveChromeConnectPlan(state());
    if (plan === "already_connected") return;
    if (plan === "close_then_pair") {
      const closed = await enqueueAction(connection, { action: "close" });
      if (!closed) return;
    }
    if (valid(connection)) await pairChrome();
  }

  createEffect(() => {
    const active = scope();
    // Visibility only pauses background observation, never the command channel.
    const enabled = workspace.inspectorOpen && workspace.inspectorTab === "browser";
    setState(null);
    setURL("");
    setError("");
    setPollError("");
    setBusy(false);
    setStopping(false);
    setRequestedURL("");
    setStreamPhase("connecting");
    setPairCode(""); setPairCopied(false); setPairExpires(0);
    editingURL = false;
    if (!active || !enabled) return;
    const connection: Connection = {
      scope: { ...active },
      controller: new AbortController(),
      tabEpoch: 0,
      pageEpoch: 0,
      pending: 0,
      navPending: 0,
      streamDirty: false,
      inputs: new BrowserInputBuffer(),
      pointerUsed: false,
      manualRequested: false,
      revision: 0,
      flushScheduled: false,
      queue: Promise.resolve(),
    };
    current = connection;
    createEffect(() => {
      streamGeneration();
      const tabID = selectedTab();
      const showPreview = effectivePreview();
      const panel = desktopPanel();
      const base = workspace.wsBaseURL || `${location.protocol === "https:" ? "wss:" : "ws:"}//${location.host}`;
      if (!visible() || !tabID || !showPreview) {
        replaceFrame(null);
        return;
      }
      setStreamPhase(untrack(frame) ? "reconnecting" : "connecting");
      if (connection.pending > 0) { connection.streamDirty = true; return; }
      const epoch = connection.tabEpoch;
      let disposed = false;
      let raf = 0;
      let finish: (() => void) | undefined;
      let receivedFrame = false;
      let pendingFrameURL: string | undefined;
      const frameTimer = setTimeout(() => {
        if (!disposed && valid(connection) && !receivedFrame) setStreamPhase("delayed");
      }, 8000);
      const stop = connectBrowserStream(connection.scope, base, async next => {
        if (disposed || !valid(connection) || epoch !== connection.tabEpoch || next.tabID !== state()?.tabID) return;
        const src = await decodeBrowserFrame(next);
        if (disposed || !valid(connection) || epoch !== connection.tabEpoch || next.tabID !== state()?.tabID) {
          URL.revokeObjectURL(src);
          return;
        }
        await new Promise<void>(resolve => {
          pendingFrameURL = src;
          finish = resolve;
          raf = requestAnimationFrame(() => {
            pendingFrameURL = undefined;
            finish = undefined;
            if (!disposed && valid(connection) && epoch === connection.tabEpoch && next.tabID === state()?.tabID) {
              batch(() => {
                setFrameSize(size => size.width === next.width && size.height === next.height
                  ? size : { width: next.width, height: next.height });
                frameEpoch = epoch;
                replaceFrame(src);
                receivedFrame = true;
                clearTimeout(frameTimer);
                setStreamPhase("live");
              });
            } else URL.revokeObjectURL(src);
            resolve();
          });
        });
      }, () => { if (!disposed && valid(connection)) setStreamPhase("reconnecting"); }, status => {
        if (!disposed && valid(connection) && status === "reconnecting") setStreamPhase("reconnecting");
      }, panel ? { ...panel, tabID } : undefined);
      onCleanup(() => {
        disposed = true; clearTimeout(frameTimer); stop(); cancelAnimationFrame(raf);
        if (pendingFrameURL) URL.revokeObjectURL(pendingFrameURL);
        finish?.();
      });
    });
    createEffect(() => {
      if (!headlessRunning()) return;
      const size = viewport();
      const fullPage = developer.viewportMode() === "page";
      if (size) untrack(() => enqueueAction(connection, { action: "resize", ...size, fullPage },
        () => headlessRunning() && size === viewport() && fullPage === fullPageMode()));
    });
    createEffect(() => {
      // Restore any earlier Chrome Link override once on connection, never on
      // panel resizes while the user keeps the actual window size.
      if (!chromeViewportLinked()) return;
      const size = viewport();
      const actual = developer.viewportMode() === "actual";
      if (!actual && !size) return;
      untrack(() => enqueueAction(connection, actual ? { action: "viewport_reset" } : { action: "resize", ...size! },
        () => chromeViewportLinked() && size === viewport()));
    });
    let measuredPageKey = "";
    createEffect(() => {
      // Full page re-measures the document height after each load (and when the
      // panel width changes) so the preview can scroll the whole page.
      if (!fullPageMode() || !running()) { measuredPageKey = ""; return; }
      const nav = state()?.navigation;
      const tabID = state()?.tabID;
      if (!tabID || !nav || nav.status !== "ready") return;
      const key = `${tabID}|${nav.startedAt ?? 0}`;
      if (key === measuredPageKey) return;
      const size = viewport();
      if (!size) return;
      measuredPageKey = key;
      untrack(() => enqueueAction(connection, { action: "resize", ...size, fullPage: true },
        () => headlessRunning() && fullPageMode() && size === viewport()));
    });
    untrack(consumePendingBrowserURL);
    let timer: ReturnType<typeof setTimeout> | undefined;
    async function poll() {
      try {
        if (visible() && connection.pending === 0) {
          const revision = connection.revision;
          const next = await fetchBrowserState(connection.scope, connection.controller.signal);
          if (!valid(connection)) return;
          if (connection.pending === 0 && connection.revision === revision) applyState(next);
        }
        if (valid(connection)) { setPollError(""); setNow(Date.now()); }
      } catch (err) {
        if (valid(connection)) setPollError(formatBrowserError(err));
      } finally {
        if (valid(connection)) {
          const active = running() || pairing() || chromeLinked() || busy();
          timer = setTimeout(poll, active ? 1000 : 3500);
        }
      }
    }
    // Polling must not subscribe this connection lifecycle to browser state.
    untrack(() => { void poll(); });
    onCleanup(() => {
      connection.controller.abort();
      if (connection.pointerUsed) void connection.queue.finally(() => releaseBrowserPointer(connection.scope));
      clearTimeout(timer);
      if (current === connection) current = null;
      replaceFrame(null);
    });
  });

  createEffect(() => {
    if (workspace.inspectedBrowserURL) {
      untrack(consumePendingBrowserURL);
    }
  });

  function typeText(text: string) {
    if (text) send({ action: "type", text });
  }

  function isFrameCurrent() {
    return streamPhase() === "live" && current !== null && frameEpoch === current.tabEpoch && !stopping();
  }

  function navigateAddress(address = url()) {
    if (busy() || pairing() || state()?.connected === false) return;
    const target = normalizeBrowserAddress(address);
    if (!target) { setError(t("inspector.browser.invalidURL")); return; }
    setURL(displayBrowserAddress(target));
    editingURL = false;
    send({ action: "navigate", url: target });
  }

  const phase = createMemo(() => browserLoadPhase(state(), busy(), streamPhase(), error() || pollError(), now(), effectivePreview()));
  const loading = () => state()?.navigation?.status === "loading";
  const canStop = () => running() && (!chromeLinked() || state()?.navigationControls === true) && (loading() || busy());

  async function stopLoading() {
    const connection = current;
    if (!connection || !valid(connection) || stopping()) return;
    setStopping(true);
    connection.revision++;
    try {
      await connection.queue;
      if (!valid(connection)) return;
      const next = await executeBrowserAction(connection.scope, { action: "stop_loading" }, connection.controller.signal);
      if (valid(connection)) { applyState(next); setError(""); }
    } catch (err) { if (valid(connection)) setError(formatBrowserError(err)); }
    finally { if (valid(connection)) setStopping(false); }
  }

  function retry() {
    setError(""); setPollError("");
    const nav = state()?.navigation;
    if (!running() || nav?.status === "failed" || nav?.status === "stopped") {
      navigateAddress(nav?.url || requestedURL() || url());
    } else {
      setStreamGeneration(value => value + 1);
    }
  }

  return { scope, state, frame, url, setURL, error, setError, pollError, busy, pairCode,
    running, chromeLinked, windowMode, headlessMode, backgroundMode, passivePreview, previewEnabled, effectivePreview,
    togglePreview: () => setPreviewEnabled(value => !value),
    switchMode: (window: boolean) => send({ action: "mode", window }),
    switchToBackground: () => send({ action: "mode", window: false, background: true }),
    focusWindow: () => send({ action: "focus" }),
    pairing, send, pairChrome, copyChromeCode, pairCopied,
    pairSeconds: () => Math.max(0, Math.ceil((pairExpires() - now()) / 1000)), connectExistingChrome,
    typeText, navigateAddress, isFrameCurrent,
    frameSize, setViewport, setEditingURL: (value: boolean) => { editingURL = value; },
    phase, streamPhase, loading, stopping, canStop, stopLoading, retry, clipboard, workflows, developer,
  };
}
