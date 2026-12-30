import { render } from "solid-js/web";
import BrowserInspector from "../components/inspector/BrowserInspector";
import ComputerInspector from "../components/computer/ComputerInspector";
import ToolCard from "../components/timeline/ToolCard";
import { t } from "../i18n";
import type { ToolPart } from "../services/sse-types";
import { upsertMessagePart } from "../store/session-stream";
import { setWorkspace, workspace } from "../store/workspace-state";
import { setSurfaceMode } from "../store/layout";
import "../styles.css";

// Real Solid DOM, fixture transport. Backend CDP and cookie round trips are
// covered separately by TestBackgroundChromeRealPersistence.
export async function runBrowserTest(): Promise<string[]> {
  const root = document.createElement("div");
  root.style.cssText = "width:340px;height:700px";
  document.body.append(root);
  const previous = window.fetch;
  let background = false, manual = false, locked = false;
  let installed = false, selectedEngine = "auto";
  let keychainLocked = true;
  const actions: string[] = [];
  const delay = (ms: number) => new Promise(resolve => setTimeout(resolve, ms));
  const wait = async (test: () => boolean, label: string) => {
    for (let i = 0; i < 100; i++) {
      if (test()) return;
      await delay(20);
    }
    throw new Error(`Timed out: ${label}, actions=${actions.join(",")}`);
  };
  const button = (text: string) => Array.from(root.querySelectorAll("button")).find(b => b.textContent?.trim() === text);
  const scope = { sessionID: "ses_bg", directory: "/fixture" };
  window.fetch = async (url, init) => {
    const path = new URL(String(url), location.origin).pathname;
    const body = init?.body ? JSON.parse(String(init.body)) : {};
    if (path.endsWith("/browser/settings")) {
      if (body.engine === "custom") return Response.json({ error: "browser picker unavailable" }, { status: 409 });
      if (body.engine) selectedEngine = body.engine;
      return Response.json({ engine: selectedEngine, detected: installed ? ["edge"] : [], effective: installed ? "edge" : "" });
    }
    if (path.endsWith("/computer/permissions")) return Response.json({
      supported: true, accessibility: true, screenRecording: true, backgroundOnly: locked,
    });
    if (path.endsWith("/computer/apps")) return Response.json({ apps: [] });
    if (path.endsWith("/computer/background-only")) {
      locked = body.enabled;
      return Response.json({ backgroundOnly: locked });
    }
    if (path.endsWith("/computer/state")) return Response.json({ grant: {
      scope, app: { id: "fixture", name: "Fixture" }, executionMode: locked ? "background" : "auto",
    } });
    if (path.endsWith("/browser/action")) {
      actions.push(body.action);
      if (body.action === "navigate" && keychainLocked) {
        return Response.json({ error: "macOS browser keychain locked: ask the user to unlock it in Keychain Access or choose Temporary mode" }, { status: 409 });
      }
      if (body.action === "mode") background = body.window === false && body.background === true;
      if (body.action === "control") manual = body.manual;
    }
    if (path.endsWith("/browser/state") || path.endsWith("/browser/action")) {
      return Response.json({ mode: background ? "background" : "window", manual, tabID: "", url: "",
        manualReason: manual ? (background ? "user_takeover" : "user_stop") : undefined,
        tabs: background ? [{ id: "one", title: "fixture", url: "about:blank" }] : [] });
    }
    return Response.json({ downloads: [] });
  };
  setSurfaceMode("code");
  setWorkspace({ rootDir: scope.directory, activeSessionID: scope.sessionID,
    sessions: [{ id: scope.sessionID, directory: scope.directory, title: "Test", time: { created: 1, updated: 1 } }],
    inspectorOpen: false, inspectorTab: "diffs" });
  const part: ToolPart = {
    id: "prt_browser", messageID: "msg_browser", sessionID: scope.sessionID,
    type: "tool", tool: "hoxi_browser", callID: "call_browser",
    state: { status: "running", input: { action: "navigate" }, time: { start: Date.now() } },
  };
  let dispose = render(() => <ToolCard part={part} />, root);
  try {
    upsertMessagePart(part);
    if (workspace.inspectorOpen || workspace.inspectorTab !== "diffs") throw new Error("Browser activity changed the layout");
    dispose();
    const unavailable: ToolPart = { ...part, state: { status: "error", input: {}, time: { start: 1, end: 2 },
      error: "HTTP 409: macOS browser keychain unavailable: ask the user to check it in Keychain Access or choose Temporary mode" } };
    dispose = render(() => <ToolCard part={unavailable} />, root);
    await wait(() => root.textContent!.includes(t("inspector.browser.keychainUnavailable")), "keychain recovery in the tool card");
    if (button(t("inspector.browser.engineInstall")) || workspace.inspectorOpen || actions.length) throw new Error("keychain error started browser setup");
    dispose();
    const failed: ToolPart = { ...part, state: { status: "error", input: {}, time: { start: 1, end: 2 },
      error: "HTTP 502: automation browser unavailable: install Chrome, Edge or Chromium, or choose a browser in Settings" } };
    dispose = render(() => <ToolCard part={failed} />, root);
    const engine = () => root.querySelector<HTMLSelectElement>(`select[aria-label="${t("inspector.browser.engineLabel")}"]`)!;
    await wait(() => !!button(t("inspector.browser.engineInstall")) && !engine().disabled, "install guidance");
    button(t("inspector.browser.enginePick"))!.click();
    await wait(() => root.textContent!.includes(t("inspector.browser.pickerUnavailable")), "picker error");
    installed = true;
    button(t("inspector.browser.engineRetry"))!.click();
    await wait(() => root.textContent!.includes(t("inspector.browser.engineRetryTask")), "Edge fallback detected");
    if (button(t("inspector.browser.engineInstall")) || engine().value !== "auto") throw new Error("wrong recovery state");
    engine().value = "edge";
    engine().dispatchEvent(new Event("change", { bubbles: true }));
    await wait(() => selectedEngine === "edge" && engine().value === "edge", "pin Edge");
    if (workspace.inspectorOpen || actions.length) throw new Error("engine selection reopened or replayed a browser action");
    root.querySelector<HTMLButtonElement>(`button[aria-label="${t("toolCard.openBrowser")}"]`)!.click();
    await wait(() => workspace.inspectorOpen && workspace.inspectorTab === "browser", "preview from tool card");
    dispose();
    dispose = render(() => <BrowserInspector />, root);
    const backgroundLabel = t("inspector.browser.modeBackground");
    await wait(() => !!button(backgroundLabel), "background button");
    button(t("inspector.browser.startWindow"))!.click();
    await wait(() => root.textContent!.includes(t("inspector.browser.keychainLocked")), "locked keychain in inspector");
    if (actions.join(",") !== "navigate") throw new Error("keychain failure replayed navigation or changed mode");
    keychainLocked = false;
    button(t("inspector.browser.retry"))!.click();
    await wait(() => actions.length === 2 && !root.textContent!.includes(t("inspector.browser.keychainLocked")), "explicit retry");
    if (actions.join(",") !== "navigate,navigate") throw new Error("retry did not preserve desktop mode");
    dispose();
    manual = true;
    dispose = render(() => <BrowserInspector />, root);
    await wait(() => !!button(t("inspector.browser.giveBackAI")) && root.textContent!.includes(t("inspector.browser.controlStopped")), "reason and release button without open tabs");
    button(t("inspector.browser.giveBackAI"))!.click();
    await wait(() => !manual && !button(t("inspector.browser.giveBackAI")), "return control without launching Chrome");
    if (actions.join(",") !== "navigate,navigate,control") throw new Error("empty window implicitly navigated or took control");
    actions.length = 0;
    button(backgroundLabel)!.click();
    await wait(() => button(backgroundLabel)?.getAttribute("aria-pressed") === "true", "background mode");
    root.style.width = "430px";
    await delay(250);
    if (actions.join(",") !== "mode") throw new Error(`Passive preview sent ${actions.join(",")}`);
    button(t("inspector.browser.takeOver"))!.click();
    await wait(() => !!button(t("inspector.browser.giveBackAI")), "manual takeover");
    button(t("inspector.browser.giveBackAI"))!.click();
    await wait(() => !manual, "return to AI");
    dispose();
    if (actions.includes("close")) throw new Error("Inspector teardown stopped the browser");
    setWorkspace("inspectorTab", "computer");
    dispose = render(() => <ComputerInspector />, root);
    const foreground = () => button(t("computer.modeForeground"));
    await wait(() => !!foreground(), "computer grant");
    const toggle = root.querySelector<HTMLInputElement>('input[role="switch"]');
    if (!toggle || toggle.checked || foreground()!.disabled) throw new Error("Invalid initial computer policy");
    toggle.click();
    await wait(() => locked && toggle.checked && !!foreground()?.disabled &&
      button(t("computer.modeBackground"))?.getAttribute("aria-checked") === "true", "restriction applied to existing grant");
    return ["macOS keychain recovery and explicit retry", "Missing browser recovery, local picker and Edge fallback", "Browser preview opens on tool card click only", "Browser mode selection, passive resize, takeover and teardown", "Computer policy restricts the active grant"];
  } finally {
    dispose();
    root.remove();
    window.fetch = previous;
  }
}
