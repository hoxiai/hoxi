import { render } from "solid-js/web";
import "../styles.css";
import ComputerActivityMark from "../components/computer/ComputerActivityMark";
import ComputerActivityPill from "../components/computer/ComputerActivityPill";
import { t } from "../i18n";
import { bumpComputerGrantRevision, setWorkspace, workspace, type ComputerGrant } from "../store/workspace";
import { assertDeepEqual, assertEqual, assertTrue } from "./test-harness";

const frames = () => new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve())));

export async function runBrowserTest(): Promise<string[]> {
  const first: ComputerGrant = {
    scope: { sessionID: "ses_alpha", directory: "/alpha" }, projectID: "a", projectName: "Alpha",
    sessionTitle: "Plan", active: true, paused: false, controlID: "grant-a",
    app: { id: "1:1", name: "Editor", path: "/Editor", pid: 1, started: "1", blocked: false, bundleID: "editor" },
  };
  const second: ComputerGrant = {
    ...first, app: { ...first.app, id: "2:2", name: "Preview" },
    scope: { sessionID: "ses_beta", directory: "/beta/.hoxi/worktrees/opaque" },
    projectName: "Beta", projectID: "b", sessionTitle: "Review <img>",
    primary: true, inFlight: true, inFlightAction: "click", killSwitchArmed: true, controlID: "grant-b",
  };
  let list = [first, second];
  const pauses: unknown[] = [];
  const originalFetch = window.fetch;
  window.fetch = async (url, init) => {
    const parsed = new URL(String(url), location.origin);
    switch (parsed.pathname) {
      case "/api/hoxi/computer/active": return Response.json({ grants: list });
      case "/api/hoxi/computer/pause": {
        const body = JSON.parse(String(init?.body));
        pauses.push({ ...Object.fromEntries(parsed.searchParams), ...body });
        first.paused = body.paused;
        return Response.json({ grant: first });
      }
      case "/api/hoxi/computer/stop": list = []; return Response.json({ stopped: true });
      default: return Response.json([]);
    }
  };
  setWorkspace({
    rootDir: "/alpha", activeSessionID: first.scope.sessionID, bootstrappingSessions: false,
    inspectorOpen: false, sessions: [], statusBySession: {},
  });
  const host = document.createElement("div");
  document.body.append(host);
  const dispose = render(() => <>
    <div id="markers">
      <ComputerActivityMark directory="/alpha" projectID="a" />
      <ComputerActivityMark directory="/beta" projectID="b" />
      <ComputerActivityMark sessionID={first.scope.sessionID} />
      <ComputerActivityMark sessionID={second.scope.sessionID} />
    </div>
    <ComputerActivityPill />
  </>, host);
  const buttons = () => Array.from(host.querySelectorAll("button"));
  const status = () => host.querySelector('[role="status"]');
  try {
    await frames();
    assertTrue(status()?.textContent?.includes("Beta→Preview") === true, "foreground selection must not win");
    assertTrue(status()?.textContent?.includes(t("computer.actionClick")) === true);
    assertEqual(host.querySelectorAll('#markers [role="img"]').length, 2);
    assertTrue(!host.textContent?.includes("opaque"));
    const pressed = buttons().find((b) => b.ariaLabel?.includes("Beta"))!;
    pressed.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    first.primary = true;
    second.primary = false;
    bumpComputerGrantRevision();
    await frames();
    assertTrue(!pressed.isConnected, "changing the owner must cancel the old press");
    first.primary = false;
    second.primary = true;
    bumpComputerGrantRevision();
    await frames();
    status()?.parentElement?.dispatchEvent(new MouseEvent("mouseenter"));
    assertTrue(host.textContent?.includes("Review <img>") === true);
    assertEqual(host.querySelectorAll("img").length, 0);
    buttons().find((b) => b.title === t("computer.allGrants"))!.click();
    assertTrue(host.textContent?.includes("Alpha→Editor") === true);
    buttons().find((b) => b.ariaLabel?.includes("Alpha"))!.click();
    await frames();
    assertDeepEqual(pauses, [{ ...first.scope, paused: true, appID: first.app.id, controlID: first.controlID }]);
    second.projectName = "Renamed";
    bumpComputerGrantRevision();
    await frames();
    assertTrue(status()?.textContent?.includes("Renamed") === true, "name-only change was ignored");
    setWorkspace({
      rootDir: "/beta", sessions: [{ id: second.scope.sessionID, title: "Review", directory: second.scope.directory, time: { created: 1, updated: 1 } }],
    });
    buttons().find((b) => b.title.includes("Review"))!.click();
    assertEqual(workspace.activeSessionID, second.scope.sessionID);
    assertEqual(workspace.inspectorTab, "computer");
    assertTrue(workspace.inspectorOpen);
    second.inFlight = false;
    bumpComputerGrantRevision();
    await frames();
    assertEqual(host.querySelectorAll('#markers [role="img"]').length, 0);
    buttons().find((b) => b.title === t("computer.stopAllTitle"))!.click();
    await frames();
    assertEqual(status(), null);
    return ["Background owner, activity badges and escaped hover details", "Per-app pause, rename, chat focus and global stop"];
  } finally {
    dispose();
    host.remove();
    window.fetch = originalFetch;
  }
}
