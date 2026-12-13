import { render } from "solid-js/web";
import BrowserInspector from "../components/inspector/BrowserInspector";
import { t } from "../i18n";
import type { BrowserAction, BrowserState } from "../services/browser";
import { setSurfaceMode } from "../store/layout";
import { setWorkspace } from "../store/workspace-state";
import "../styles.css";

// Exercise the real stream decoder, layout, wheel handling and controller with
// deterministic JPEG frames and no connection to the user's browser.
export async function runBrowserTest(): Promise<string[]> {
  const root = document.createElement("div");
  root.style.cssText = "width:560px;height:720px";
  document.body.append(root);
  const originalFetch = window.fetch, OriginalSocket = window.WebSocket;
  const sessions = ["window", "chrome", "headless", "background"].map(mode => ({
    id: `ses_${mode}`, directory: "/fixture", title: mode, time: { created: 1, updated: 1 },
  }));
  const tab = { id: "one", url: "https://example.com/", title: "A page with a long title to check narrow toolbar sizing" };
  const actions: BrowserAction[] = [];
  const sockets: Socket[] = [];
  let canFitPanel = true;
  let pendingHover: Promise<void> | undefined;
  const delay = (ms: number) => new Promise(resolve => setTimeout(resolve, ms));
  function check(ok: boolean, label: string) {
    if (!ok) throw new Error(`${label}; actions ${JSON.stringify(actions)}, sockets ${sockets.length}`);
  }
  async function wait(test: () => boolean, label: string) {
    for (let i = 0; i < 100; i++) {
      if (test()) return;
      await delay(20);
    }
    check(false, label);
  }
  const image = () => root.querySelector("img")!;
  const scroller = () => image().parentElement!;
  const button = (name: string) => root.querySelector<HTMLButtonElement>(`button[aria-label="${name}"]`)!;
  const scale = () => root.querySelector<HTMLSelectElement>(`select[aria-label="${t("inspector.browser.previewScale")}"]`)!;
  const change = async (value: string) => {
    scale().value = value;
    scale().dispatchEvent(new Event("change", { bubbles: true }));
    await delay(50);
  };
  const current = () => sockets[sockets.length - 1];
  class Socket {
    static OPEN = 1;
    readyState = 1;
    query: URLSearchParams;
    onmessage?: (message: { data: string }) => Promise<void>;
    constructor(url: string) {
      this.query = new URL(url).searchParams;
      sockets.push(this);
    }
    close() { this.readyState = 3; }
    send(message: string) { check(message === "ack", "invalid ACK"); }
    async display(width: number, height: number) {
      const canvas = document.createElement("canvas");
      canvas.width = width;
      canvas.height = height;
      const image = canvas.toDataURL("image/jpeg").split(",")[1];
      await this.onmessage?.({ data: JSON.stringify({ tabID: tab.id, image, width, height }) });
      await delay(50);
    }
  }
  window.WebSocket = Socket as unknown as typeof WebSocket;
  window.fetch = async (input, init) => {
    const url = new URL(String(input), location.origin);
    const mode = url.searchParams.get("sessionID")?.slice(4) as BrowserState["mode"];
    if (url.pathname.endsWith("/browser/action")) {
      const action = JSON.parse(String(init?.body));
      actions.push(action);
      if (action.phase === "move") await pendingHover;
    }
    if (url.pathname.endsWith("/browser/workflows")) return Response.json({ downloads: [] });
    if (url.pathname.endsWith("/browser/diagnostics")) return Response.json({ diagnostics: [] });
    return Response.json({ mode, canFitPanel: mode === "window" && canFitPanel, tabs: [tab], tabID: tab.id, title: tab.title, url: tab.url, manual: false });
  };
  setSurfaceMode("code");
  setWorkspace({ rootDir: "/fixture", activeSessionID: sessions[0].id, sessions, inspectorOpen: true, inspectorTab: "browser" });
  const dispose = render(() => <BrowserInspector />, root);
  try {
    await wait(() => sockets.length > 0, "initial stream");
    const native = current();
    await native.display(1280, 720);
    await delay(160);
    const scroll = scroller();
    const img = image();
    check(!img.hasAttribute("title") && root.querySelector('[role="tooltip"]')!.textContent!.includes(t("inspector.browser.gestureHint")), "gesture hint moved to help");
    check(scale().value === "fill" && img.clientHeight >= scroll.clientHeight - 1 && img.clientWidth > scroll.clientWidth,
      `fill ${img.clientWidth}x${img.clientHeight} in ${scroll.clientWidth}x${scroll.clientHeight}`);
    check(Math.abs(scroll.scrollLeft * 2 - (img.clientWidth - scroll.clientWidth)) < 3, "desktop content starts centered");
    const start = scroll.scrollLeft;
    img.dispatchEvent(new WheelEvent("wheel", { deltaX: 36, bubbles: true, cancelable: true }));
    await native.display(1280, 720);
    check(scroll.scrollLeft === start + 36 && !actions.length, "local pan survives frame refresh without takeover");
    await change("fit");
    check(img.clientWidth === scroll.clientWidth && img.clientHeight < scroll.clientHeight && !scroll.scrollLeft, "fit width restores both edges");
    await change("1");
    await native.display(1000, 900);
    check(img.clientWidth === 1000 && img.clientHeight === 900, "native size follows the new frame");
    img.dispatchEvent(new WheelEvent("wheel", { deltaX: 40, bubbles: true, cancelable: true }));
    img.dispatchEvent(new WheelEvent("wheel", { deltaY: 60, bubbles: true, cancelable: true }));
    check(scroll.scrollLeft === 40 && scroll.scrollTop === 60, "local pan and scroll moved preview");
    button(t("inspector.browser.developerTools")).click();
    await delay(50);
    check(scroll.scrollLeft === 40 && scroll.scrollTop === 60, "panel height resize must not reset manual scroll/pan");
    button(t("inspector.browser.developerTools")).click();
    await delay(50);
    const rect = img.getBoundingClientRect();
    img.dispatchEvent(new PointerEvent("pointermove", { clientX: rect.left + 120, clientY: rect.top + 80, button: -1, isPrimary: true, bubbles: true }));
    await wait(() => actions.length > 0, "hover mapped");
    check(actions.length === 1 && actions[0].action === "pointer" && actions[0].x === 120 && actions[0].y === 80, "correct live coordinates");
    await change("contain");
    check(img.clientHeight <= scroll.clientHeight && img.clientWidth <= scroll.clientWidth && current() === native, "full frame, no stream restart");
    const fit = () => button(t("inspector.browser.viewportFit"));
    fit().click();
    await wait(() => current().query.get("panelTabID") === tab.id, "follow the current desktop tab");
    check(native.readyState === 3 && current().query.get("panelWidth") === "560", "follow opt-in");
    const followed = current();
    await followed.display(560, Number(followed.query.get("panelHeight")));
    let releaseHover!: () => void;
    pendingHover = new Promise(resolve => { releaseHover = resolve; });
    const hover = () => img.dispatchEvent(new PointerEvent("pointermove", { clientX: 80, clientY: 200, button: -1, isPrimary: true, bubbles: true }));
    hover();
    await wait(() => actions.length === 2, "pending hover");
    root.style.width = "320px";
    await wait(() => followed.readyState === 3, "previous frame invalidated");
    hover();
    releaseHover();
    await wait(() => current().query.get("panelWidth") === "320", "follow inspector resize");
    check(actions.length === 2, "ignore input on obsolete frame");
    check(followed.readyState === 3 && root.scrollWidth <= root.clientWidth, "compact toolbar does not overflow");
    const narrow = current();
    await narrow.display(320, Number(narrow.query.get("panelHeight")));
    await delay(220);
    check(current() === narrow && img.clientWidth === scroll.clientWidth && Math.abs(img.clientHeight - scroll.clientHeight) <= 1, "stable follow layout");
    button(t("inspector.browser.hidePreview")).click();
    check(!image() && narrow.readyState === 3, "hiding releases the stream-bound override");
    button(t("inspector.browser.showPreview")).click();
    fit().click();
    await wait(() => !current().query.has("panelWidth"), "restore native desktop view");
    check(!actions.some(a => a.action === "resize"), "no scope-wide desktop resize");
    canFitPanel = false;
    await wait(() => fit().disabled, "disable follow on another conversation's desktop tab");
    button(t("inspector.browser.developerTools")).click();
    const preset = root.querySelector<HTMLSelectElement>("label select")!;
    check(preset.disabled && preset.value === "actual", "developer panel respects tab ownership");
    button(t("inspector.browser.developerTools")).click();

    actions.length = 0;
    setWorkspace("activeSessionID", sessions[1].id);
    await wait(() => actions.some(a => a.action === "viewport_reset"), "actual Chrome Link size");
    root.style.width = "440px";
    await delay(200);
    check(actions.length === 1 && !current().query.has("panelWidth"), "Chrome Link does not resize by default");
    fit().click();
    await wait(() => actions.some(a => a.action === "resize" && a.width === 440), "Chrome Link opt-in");
    actions.length = 0;
    setWorkspace("activeSessionID", sessions[2].id);
    await wait(() => actions.some(a => a.action === "resize"), "headless follows the panel");
    check(actions.every(a => a.action === "resize" && !a.fullPage) && scale().value === "fit", "no full-page emulation by default");
    actions.length = 0;
    setWorkspace("activeSessionID", sessions[3].id);
    await wait(() => current().query.get("sessionID") === sessions[3].id, "passive stream");
    await current().display(1280, 720);
    await change("fill");
    root.style.width = "360px";
    await delay(180);
    check(image().inert && !actions.length && !current().query.has("panelWidth"), "passive preview remains local");
    return ["Aspect ratio, fill, panning, live pointer coordinates and zoom", "Desktop fit, resize and cleanup", "Linked, temporary and read-only browser sizing"];
  } finally {
    dispose();
    root.remove();
    window.fetch = originalFetch;
    window.WebSocket = OriginalSocket;
  }
}
