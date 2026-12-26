// web/src/__tests__/convoy-finalize-status.browser.tsx
// Verifies ComposerShelf accurately distinguishes failed subtasks, active parent
// handling, completed parent takeover, failed parent handling, and inline Retry.
import { render } from "solid-js/web";
import ComposerShelf from "../components/timeline/ComposerShelf";
import { t } from "../i18n";
import {
  forgetSessionConvoyPlans,
  recordSessionConvoyPlan,
  setWorkspace,
  type ConvoyPlan,
} from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";

async function flush(ticks = 5): Promise<void> {
  for (let i = 0; i < ticks; i++) {
    await new Promise<void>((resolve) => setTimeout(resolve, 12));
  }
}

export async function runBrowserTest(): Promise<string[]> {
  const sessionID = "ses_convoy_shelf_finalize";
  const planID = "plan_shelf_finalize_1";
  const originalFetch = window.fetch;
  let retryCalls = 0;

  const makePlan = (overrides: Partial<ConvoyPlan>): ConvoyPlan => ({
    id: planID,
    parentSessionID: sessionID,
    title: "Site Declutter",
    directory: "/tmp/haodiaoyu",
    concurrency: 2,
    isolated: true,
    autoFinalize: true,
    autoMerge: true,
    status: "failed",
    createdAt: 1000,
    updatedAt: 2000,
    tasks: [
      { id: "chrome", title: "Footer declutter", prompt: "declutter footer", status: "succeeded", sessionID: "ses_t1" },
      { id: "verify", title: "Build & verify", prompt: "verify", status: "failed", error: "could not combine prerequisite changes: merge conflict" },
    ],
    ...overrides,
  });

  window.fetch = async (input, init) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    const method = (init?.method || "GET").toUpperCase();
    if (url.includes(`/api/hoxi/orchestration/plans/${planID}/retry`) && method === "POST") {
      retryCalls++;
      return Response.json(
        makePlan({
          status: "running",
          finalizeStatus: "",
          finalizeTurnStatus: "",
          finalizeTurnError: "",
          updatedAt: 9000,
          tasks: [
            { id: "chrome", title: "Footer declutter", prompt: "declutter footer", status: "succeeded", sessionID: "ses_t1" },
            { id: "verify", title: "Build & verify", prompt: "verify", status: "running", sessionID: "ses_t2" },
          ],
        })
      );
    }
    if (url.includes(`/api/hoxi/orchestration/plans/${planID}`) && method === "GET") {
      return Response.json(makePlan({ finalizeStatus: "dispatched", finalizeTurnStatus: "running", updatedAt: 2500 }));
    }
    return Response.json({});
  };

  const container = document.createElement("div");
  document.body.appendChild(container);
  let dispose: (() => void) | undefined;

  try {
    setWorkspace("activeSessionID", sessionID);
    setWorkspace("sessions", [{ id: sessionID, title: "Main", directory: "/tmp/haodiaoyu", time: { created: 1, updated: 1 } } as never]);

    dispose = render(() => <ComposerShelf />, container);
    await flush();

    // 1. Mid-run failure shows running + attention count.
    recordSessionConvoyPlan(
      sessionID,
      makePlan({
        status: "running",
        updatedAt: 2100,
        tasks: [
          { id: "chrome", title: "Footer declutter", prompt: "declutter footer", status: "running", sessionID: "ses_t1" },
          { id: "verify", title: "Build & verify", prompt: "verify", status: "failed", error: "boom" },
        ],
      })
    );
    await flush();
    assertTrue(
      (container.textContent || "").includes(t("timeline.spawnedSubtasksShelfRunningAttention", { running: 1, failed: 1, total: 2 })),
      "mid-run failure surfaces failed count in shelf pill"
    );

    // 2. Parent actively handling failed convoy shows resolving issues state.
    recordSessionConvoyPlan(
      sessionID,
      makePlan({
        status: "failed",
        finalizeStatus: "dispatched",
        finalizeTurnStatus: "running",
        updatedAt: 3000,
      })
    );
    await flush();
    assertTrue(
      (container.textContent || "").includes(t("timeline.spawnedSubtasksShelfHandlingIssues")),
      "active parent wrap-up turn shows handling-issues pill"
    );

    // Expand popover to check badge while running.
    const pillBtn = container.querySelector("button") as HTMLButtonElement | null;
    assertTrue(Boolean(pillBtn), "shelf pill button present");
    pillBtn!.click();
    await flush();
    assertTrue(
      (container.textContent || "").includes(t("timeline.inlineSubtasksHandlingIssuesBadge")),
      "popover badge shows main task resolving issues"
    );

    // 3. Parent completes handling failed convoy -> pill flips to Handled by main task.
    recordSessionConvoyPlan(
      sessionID,
      makePlan({
        status: "failed",
        finalizeStatus: "dispatched",
        finalizeTurnStatus: "completed",
        finalizeCompletedAt: 4000,
        updatedAt: 4000,
      })
    );
    await flush();
    assertTrue(
      (container.textContent || "").includes(t("timeline.spawnedSubtasksShelfHandled", { succeeded: 1, total: 2 })),
      "completed parent takeover updates shelf pill instead of showing subtasks done"
    );
    assertTrue(
      (container.textContent || "").includes(t("timeline.inlineSubtasksHandledIssuesBadge")),
      "popover badge shows handled by main task"
    );

    // 4. Parent handling fails -> red badge, error banner, and direct Retry action in popover.
    recordSessionConvoyPlan(
      sessionID,
      makePlan({
        status: "failed",
        finalizeStatus: "dispatched",
        finalizeTurnStatus: "failed",
        finalizeTurnError: "quota exceeded",
        finalizeCompletedAt: 5000,
        updatedAt: 5000,
      })
    );
    await flush();
    assertTrue(
      (container.textContent || "").includes(t("timeline.spawnedSubtasksShelfHandleFailed", { succeeded: 1, total: 2 })),
      "failed parent wrap-up turn surfaces failure in shelf pill"
    );
    assertTrue(
      (container.textContent || "").includes(t("timeline.inlineSubtasksHandleFailedNotice", { error: "quota exceeded" })),
      "popover shows parent wrap-up failure reason"
    );

    const retryBtn = Array.from(container.querySelectorAll("button")).find((btn) =>
      (btn.textContent || "").includes(t("timeline.convoyRetry"))
    );
    assertTrue(Boolean(retryBtn), "Retry button is directly available in shelf popover");
    retryBtn!.click();
    await flush(6);
    assertEqual(retryCalls, 1, "clicking popover Retry invokes /retry endpoint");

    return ["convoy-finalize-status passed"];
  } finally {
    dispose?.();
    container.remove();
    forgetSessionConvoyPlans(sessionID);
    window.fetch = originalFetch;
  }
}
