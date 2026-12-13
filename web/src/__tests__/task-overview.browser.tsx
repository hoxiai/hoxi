import { render } from "solid-js/web";
import InspectorPane from "../components/inspector/InspectorPane";
import { surfaceExtension } from "../components/layout/surface-extension";
import { t } from "../i18n";
import {
  evictCachedConvoyPlan, formatSubmittedTime, loadTaskOverviewPlans, recordSessionConvoyPlan,
  setWorkspace, workspace, type ConvoyPlan,
} from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";

export async function runBrowserTest(): Promise<string[]> {
  const root = "ses_tasks_browser";
  const done = "ses_tasks_browser_done";
  const busy = "ses_tasks_browser_busy";
  const directory = "/task-overview-test";
  const plan: ConvoyPlan = {
    id: "plan_live", parentSessionID: root, title: "New live plan", directory, concurrency: 1,
    status: "running", tasks: [], createdAt: 1, updatedAt: 1,
  };
  const storageKey = "hoxi.task-overview.dismissed:v1";
  const intakeCreatedAt = new Date(2026, 10, 30, 14, 25, 0).getTime();
  const collabCreatedAt = new Date(2026, 10, 29, 9, 10, 0).getTime();
  const collabSubmittedAt = new Date(2026, 10, 30, 16, 40, 0).getTime();
  const originalFetch = window.fetch;
  const originalStorage = localStorage.getItem(storageKey);
  const requests: string[] = [];
  const listRequests: string[] = [];
  const linkRequests: string[] = [];
  window.fetch = async (input, init) => {
    requests.push(init?.method ?? "GET");
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    const path = url.split("?")[0];
    if (path === "/api/hoxi/intake/links" || path === "/api/hoxi/collab/links") {
      linkRequests.push(url);
      return Response.json({ links: [] });
    }
    if (path === "/api/hoxi/schedules" || path === "/api/hoxi/intake/tasks" || path === "/api/hoxi/orchestration/plans") {
      listRequests.push(url);
    }
    if (url.includes(`/api/hoxi/sessions/${busy}/message`)) {
      return Response.json([
        {
          info: { id: "msg_busy_a", sessionID: busy, role: "assistant", time: { created: 4 } },
          parts: [
            {
              id: "prt_busy_read",
              sessionID: busy,
              messageID: "msg_busy_a",
              type: "tool",
              callID: "call_busy_read",
              tool: "read",
              state: {
                status: "running",
                input: { filePath: "web/src/components/tasks/TaskOverviewView.tsx" },
                output: "",
                title: "Read TaskOverviewView.tsx",
                metadata: {},
                time: { start: 4 },
              },
            },
          ],
        },
      ]);
    }
    if (url.includes(`/api/hoxi/sessions/${done}/message`)) {
      return Response.json([
        {
          info: { id: "msg_done_a", sessionID: done, role: "assistant", time: { created: 5, completed: 6 } },
          parts: [
            {
              id: "prt_done_txt",
              sessionID: done,
              messageID: "msg_done_a",
              type: "text",
              text: "Audit finished cleanly",
            },
          ],
        },
      ]);
    }
    if (url.includes("/api/hoxi/intake/tasks")) {
      return Response.json({
        tasks: [
          {
            id: "tsk_time_1",
            linkId: "lnk_1",
            submitterLabel: "QA-Alex",
            directory,
            projectName: "demo",
            title: "Login button unresponsive",
            description: "No response on click",
            status: "resolved",
            createdAt: intakeCreatedAt,
            updatedAt: intakeCreatedAt,
          },
        ],
      });
    }
    if (url.includes("/api/hoxi/collab/items")) {
      return Response.json({
        items: [
          {
            id: "pmt_time_1",
            linkId: "clnk_1",
            authorLabel: "PM-Lin",
            directory,
            projectName: "demo",
            title: "Add export shortcut",
            mode: "build",
            status: "merged",
            busy: false,
            turnCount: 2,
            createdAt: collabCreatedAt,
            submittedAt: collabSubmittedAt,
            updatedAt: collabSubmittedAt,
          },
        ],
      });
    }
    if (url.includes("/api/hoxi/collab/preset-models")) {
      return Response.json({ models: [] });
    }
    return Response.json([]);
  };
  setWorkspace({
    activeSessionID: root,
    rootDir: directory,
    inspectorOpen: true,
    inspectorTab: "tasks",
    sessions: [
      { id: root, title: "Parent", directory, time: { created: 1, updated: 1 } },
      { id: done, title: "Finished child", parentID: root, time: { created: 2, updated: 2 } },
      { id: busy, title: "Running child", parentID: root, time: { created: 3, updated: 3 } },
    ],
    statusBySession: { [busy]: { type: "busy" } },
    messagesBySession: {},
  });
  const host = document.createElement("div");
  document.body.append(host);
  const dispose = render(() => <InspectorPane />, host);
  const settleMenu = () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
  const button = (scope: ParentNode, label: string) => Array.from(scope.querySelectorAll("button")).find(
    (element) => element.textContent?.trim().startsWith(label)
  );
  const actionSelector = `button[aria-label="${t("tasks.rowActions")}"]`;
  const openSessionSelector = `button[aria-label="${t("tasks.openSession")}"]`;
  const flushAsync = async () => {
    await Promise.resolve();
    await settleMenu();
    await new Promise<void>((resolve) => setTimeout(resolve, 10));
  };
  try {
    await flushAsync();
    const expectedLists = surfaceExtension.enabled ? 4 : 3;
    assertEqual(listRequests.length, expectedLists, `unexpected initial requests: ${listRequests.join(", ")}`);
    assertEqual(new Set(listRequests).size, expectedLists);
    assertEqual(listRequests.some((url) => url.includes("/intake/")), surfaceExtension.enabled);
    assertEqual(Boolean(host.querySelector("[data-collaboration-links]")), surfaceExtension.enabled);
    // Clicking a running subtask row expands its inline execution process instead of switching activeSessionID.
    assertEqual(host.querySelector(`[data-task-execution-panel="${busy}"]`), null, "subtask execution starts collapsed");
    button(host, "Running child")!.click();
    await flushAsync();
    assertEqual(workspace.activeSessionID, root, "clicking a subtask row must not switch activeSessionID");
    const busyPanel = host.querySelector(`[data-task-execution-panel="${busy}"]`);
    assertTrue(Boolean(busyPanel), "clicking a subtask row expands its inline execution panel");
    assertTrue(
      busyPanel?.textContent?.includes("TaskOverviewView.tsx") ?? false,
      `expanded execution panel renders child tool steps, got: ${busyPanel?.textContent}`
    );

    // Clicking the row surface again collapses the inline execution panel without switching sessions.
    host.querySelector<HTMLElement>(`[data-task-node="subagent:${busy}"]`)!.click();
    await settleMenu();
    assertEqual(host.querySelector(`[data-task-execution-panel="${busy}"]`), null, "second click collapses execution panel");
    assertEqual(workspace.activeSessionID, root, "collapsing subtask keeps activeSessionID on root");

    // Clicking a finished text-only subtask expands its final output reply inline, then collapses cleanly.
    button(host, "Finished child")!.click();
    await flushAsync();
    assertEqual(workspace.activeSessionID, root, "expanding finished subtask must not switch activeSessionID");
    const donePanel = host.querySelector(`[data-task-execution-panel="${done}"]`);
    assertTrue(
      donePanel?.textContent?.includes("Audit finished cleanly") ?? false,
      `finished subtask execution panel renders output summary, got: ${donePanel?.textContent}`
    );
    button(host, "Finished child")!.click();
    await settleMenu();
    assertEqual(host.querySelector(`[data-task-execution-panel="${done}"]`), null, "finished subtask collapses cleanly");

    // Clicking the explicit open-session action switches activeSessionID while keeping sibling subtasks visible.
    const runningRow = host.querySelector<HTMLElement>(`[data-task-node="subagent:${busy}"]`)!;
    runningRow.querySelector<HTMLButtonElement>(openSessionSelector)!.click();
    await flushAsync();
    assertEqual(workspace.activeSessionID, busy, "explicit open-session icon switches to child session");
    assertEqual(listRequests.filter((url) => !url.includes("/orchestration/")).length, expectedLists - 2, "opening a child in the same directory should not reload schedules or intake");
    assertTrue(Boolean(button(host, "Finished child")), "sibling subtasks remain visible when viewing a child session");
    assertTrue(Boolean(button(host, "Running child")), "active child subtask remains visible in the list");
    setWorkspace("activeSessionID", root);
    await settleMenu();

    assertEqual(host.querySelectorAll(actionSelector).length, 1, "only finished subtask has row actions");
    const trigger = host.querySelector<HTMLButtonElement>(actionSelector)!;
    trigger.click();
    await settleMenu();
    assertEqual(host.querySelector(`[data-task-execution-panel="${done}"]`), null, "opening row actions menu must not expand execution panel");
    assertEqual(trigger.getAttribute("aria-expanded"), "true", "menu opens");
    assertEqual(document.activeElement, button(document, t("tasks.removeFromList")), "menu focuses remove button");
    // A background plan poll while the menu is open must keep the row and menu intact.
    await loadTaskOverviewPlans(directory, [root]);
    await settleMenu();
    assertEqual(trigger.getAttribute("aria-expanded"), "true", "menu stays open across plan reload");
    assertEqual(document.activeElement, button(document, t("tasks.removeFromList")), "menu retains focus across plan reload");
    document.activeElement?.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    assertEqual(trigger.getAttribute("aria-expanded"), "false", "Escape closes menu");
    assertEqual(document.activeElement, trigger, "Escape restores focus to trigger");

    trigger.click();
    await settleMenu();
    button(document, t("tasks.removeFromList"))!.click();
    assertEqual(button(host, "Finished child"), undefined, "finished child row is removed from list");
    assertTrue(Boolean(button(host, "Running child")));
    assertTrue(workspace.sessions.some((session) => session.id === done));
    assertTrue(localStorage.getItem(storageKey)?.includes(`subagent:${done}`) ?? false);
    button(host, t("tasks.undoRemoval"))!.click();
    assertTrue(Boolean(button(host, "Finished child")));
    assertTrue(requests.every((method) => method === "GET"), "removal must not call a mutation API");

    await settleMenu();
    const expectedIntakeTime = formatSubmittedTime(intakeCreatedAt);
    const renderedTimes = Array.from(host.querySelectorAll("time")).map((el) =>
      el.textContent?.trim()
    );
    assertEqual(renderedTimes.includes(expectedIntakeTime), surfaceExtension.enabled, "only bundled QA tasks show submission times");
    if (surfaceExtension.enabled) {
      const expectedCollabTime = formatSubmittedTime(collabSubmittedAt);
      assertTrue(
        renderedTimes.includes(expectedCollabTime),
        `collapsed PM co-dev item shows submitted time (${expectedCollabTime}), got: ${renderedTimes.join(", ")}`
      );
    }
    recordSessionConvoyPlan(root, plan);
    await flushAsync();
    assertTrue(host.textContent?.includes(plan.title) ?? false, "new plan missing after the initial empty list");
    recordSessionConvoyPlan(root, { ...plan, title: "Settled live plan", updatedAt: 2, status: "succeeded" });
    await flushAsync();
    assertTrue(host.textContent?.includes("Settled live plan") ?? false, "new plan failed to settle");
    assertEqual(host.querySelectorAll('[data-task-node="convoy:plan_live"]').length, 1);

    assertEqual(linkRequests.length, 0);
    if (surfaceExtension.enabled) {
      host.querySelector<HTMLButtonElement>("[data-collaboration-links]")!.click();
      for (let i = 0; i < 120 && !host.textContent?.includes("(/qa)"); i++) await flushAsync();
      const qaTab = Array.from(host.querySelectorAll("button")).find((el) => el.textContent?.includes("(/qa)"));
      assertTrue(Boolean(qaTab), "missing translated QA tab in extension dialog");
      qaTab!.click();
      await flushAsync();
      assertTrue(linkRequests.some((url) => url === "/api/hoxi/intake/links?directory=%2Ftask-overview-test"));
      assertTrue(!host.textContent?.includes("tasks.intake"), "raw translation key in extension dialog");
    }

    listRequests.length = 0;
    const other = "ses_other_project";
    setWorkspace({
      activeSessionID: other, rootDir: "/other",
      sessions: [{ id: other, title: "Other", directory: "/other", time: { created: 1, updated: 1 } }],
    });
    await flushAsync();
    assertEqual(host.querySelector('[data-task-node="convoy:plan_live"]'), null, "previous project's plan leaked");
    assertEqual(host.textContent?.includes("(/qa)"), false, "previous project's links dialog leaked");
    assertEqual(listRequests.length, expectedLists - 1, "switching directories should reload only directory-scoped lists");
    assertEqual(listRequests.some((url) => url.includes("/intake/tasks?directory=%2Fother")), surfaceExtension.enabled);
    assertTrue(listRequests.some((url) => url.includes("/orchestration/plans?directory=%2Fother")));
    assertTrue(listRequests.some((url) => url.includes(`/orchestration/plans?session=${other}`)));
    return [
      "The inspector loads each task list once and refreshes only the changed scope",
      surfaceExtension.enabled ? "The QA links dialog loads localized controls and closes across projects" : "No links UI or link request without an extension",
      "Subtask execution, session switching, dismissal, undo and submission times verified",
      "An initially empty plan list picks up new and completed plans without reopening the Tasks tab",
    ];
  } finally {
    dispose();
    evictCachedConvoyPlan(plan.id);
    host.remove();
    window.fetch = originalFetch;
    if (originalStorage === null) localStorage.removeItem(storageKey);
    else localStorage.setItem(storageKey, originalStorage);
  }
}
