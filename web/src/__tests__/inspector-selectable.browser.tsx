import { render } from "solid-js/web";
import {
  FileDiffBlock,
  getCachedFullDiffDetail,
  releaseDiffCaches,
} from "../components/inspector/pierre-diff-parts";
import PierreDiffViewer from "../components/inspector/PierreDiffViewer";
import PaneErrorBoundary from "../components/layout/PaneErrorBoundary";
import { watchRendererMemory } from "../store/renderer-memory";
import { setWorkspace } from "../store/workspace";
import "../styles.css";

function check(condition: unknown, message: string): asserts condition {
  if (!condition) throw new Error(message);
}

async function waitForDiff(root: HTMLElement) {
  const deadline = performance.now() + 5_000;
  do {
    const host = root.querySelector<HTMLElement>("diffs-container");
    const line = host?.shadowRoot?.querySelector<HTMLElement>("[data-line]");
    if (host && line) return { host, line };
    await new Promise<void>((resolve) => setTimeout(resolve, 30));
  } while (performance.now() < deadline);
  throw new Error("Timed out waiting for the diff worker to render a code line");
}

/**
 * Real DOM regression; run with `npm run test:inspector-selectable`
 * (Chrome required). The diff body renders inside an open shadow root, so the
 * app-wide `user-select: none` must be re-enabled there or the inspector cannot
 * be copied from.
 */
export async function runBrowserTest(): Promise<string[]> {
  window.fetch = async () => new Response("{}", { headers: { "Content-Type": "application/json" } });
  const results: string[] = [];

  // No `.selectable-text` ancestor here: the diff host must opt in on its own,
  // because the shadow root does not inherit the app's selection opt-out.
  const root = document.createElement("div");
  root.style.width = "640px";
  document.body.append(root);

  const patch = [
    "--- a/src/task.ts",
    "+++ b/src/task.ts",
    "@@ -1,3 +1,4 @@",
    " const alpha = 1;",
    "-const beta = 2;",
    "+const beta = 3;",
    "+const gamma = 4;",
  ].join("\n");

  const stop = watchRendererMemory();
  const dispose = render(
    () => (
      <FileDiffBlock patch={patch} diffStyle="unified" />
    ),
    root,
  );

  try {
    // The host can exist before the worker renders any code or applies the diff styles.
    const { host, line } = await waitForDiff(root);

    const bodySelect = getComputedStyle(document.body).userSelect;
    check(bodySelect === "none", `body user-select should stay none, got ${bodySelect}`);

    const hostSelect = getComputedStyle(host).userSelect;
    check(
      hostSelect === "text",
      `diff host should opt into text selection, got ${hostSelect}`,
    );

    const lineSelect = getComputedStyle(line).userSelect;
    check(
      lineSelect === "text",
      `diff code line should inherit text selection, got ${lineSelect}`,
    );

    const range = document.createRange();
    range.selectNodeContents(line);
    const selection = window.getSelection();
    check(selection, "no window selection available");
    selection!.removeAllRanges();
    selection!.addRange(range);
    const copied = selection!.toString();
    check(
      copied.trim().length > 0,
      `selecting a diff line should yield text, got ${JSON.stringify(copied)}`,
    );
    selection!.removeAllRanges();

    results.push("diff shadow root and code lines opt into text selection");
    results.push("selecting a diff line yields copyable text");
    for (const detail of [1, 0]) {
      window.dispatchEvent(new CustomEvent("hoxi:renderer-memory", { detail }));
      const current = await waitForDiff(root);
      check(current.line.textContent?.trim(), "pressure transition lost diff content");
      check(getComputedStyle(current.line).userSelect === "text", "pressure transition disabled selection");
    }
    results.push("diff stays readable when renderer memory protection enters and exits");

    // `.selectable-text` on an ancestor must also reach open shadow content,
    // otherwise the inspector's other tabs would stay non-selectable.
    const ancestorHost = document.createElement("div");
    ancestorHost.className = "selectable-text";
    const ancestorShadowHost = document.createElement("div");
    ancestorHost.append(ancestorShadowHost);
    document.body.append(ancestorHost);
    const ancestorShadow = ancestorShadowHost.attachShadow({ mode: "open" });
    const ancestorLine = document.createElement("span");
    ancestorLine.textContent = "const alpha = 1;";
    ancestorShadow.append(ancestorLine);
    const ancestorSelect = getComputedStyle(ancestorLine).userSelect;
    check(
      ancestorSelect === "text",
      `ancestor .selectable-text should reach shadow content, got ${ancestorSelect}`,
    );
    ancestorHost.remove();
    results.push("ancestor .selectable-text reaches open shadow content");

    // Negative control: without either opt-in, shadow content inherits the
    // body's `user-select: none`, which is the bug this fix targets.
    const controlHost = document.createElement("div");
    document.body.append(controlHost);
    const controlShadow = controlHost.attachShadow({ mode: "open" });
    const controlLine = document.createElement("span");
    controlLine.textContent = "const alpha = 1;";
    controlShadow.append(controlLine);
    const controlSelect = getComputedStyle(controlLine).userSelect;
    check(
      controlSelect === "none",
      `an unconfigured shadow root should stay non-selectable, got ${controlSelect}`,
    );
    controlHost.remove();
    results.push("an unconfigured shadow root inherits the non-selectable body style");

    // Mount the full PierreDiffViewer inside PaneErrorBoundary to guard against
    // reactive initialization-order (TDZ) regressions in the diffs inspector tab.
    const viewerHost = document.createElement("div");
    viewerHost.style.width = "480px";
    viewerHost.style.height = "600px";
    document.body.append(viewerHost);
    const sid = "ses_diff_viewer_smoke";
    setWorkspace({
      rootDir: "/tmp/hoxi-diff-smoke",
      activeSessionID: sid,
      inspectorOpen: true,
      inspectorTab: "diffs",
      diffScope: "worktree",
      inspectedDiffFile: null,
      worktreeBySession: {
        [sid]: {
          sessionID: sid,
          directory: "/tmp/hoxi-diff-smoke",
          branch: "main",
          baseBranch: "main",
          isolated: false,
          dirty: true,
          createdAt: "2026-12-22T00:00:00Z",
        },
      },
      worktreeDiffsBySession: {
        [sid]: [
          {
            file: "src/task.ts",
            additions: 2,
            deletions: 1,
            patch,
          },
        ],
      },
    });
    const disposeViewer = render(
      () => (
        <PaneErrorBoundary compact>
          <PierreDiffViewer />
        </PaneErrorBoundary>
      ),
      viewerHost,
    );
    try {
      await new Promise<void>((resolve) => setTimeout(resolve, 50));
      const boundaryAlert = viewerHost.querySelector('[role="alert"]');
      check(
        !boundaryAlert,
        `PierreDiffViewer triggered PaneErrorBoundary: ${boundaryAlert?.textContent ?? ""}`,
      );
      check(
        (viewerHost.textContent ?? "").includes("task.ts"),
        `PierreDiffViewer should list modified file task.ts, got ${JSON.stringify(viewerHost.textContent)}`,
      );
      results.push("PierreDiffViewer mounts cleanly inside PaneErrorBoundary without TDZ errors");

      // Deferred file inside a nested Git repository must load using the session-bound root directory.
      const nestedPatch = [
        "diff --git a/admin/src/InquiryDetailDrawer.vue b/admin/src/InquiryDetailDrawer.vue",
        "--- a/admin/src/InquiryDetailDrawer.vue",
        "+++ b/admin/src/InquiryDetailDrawer.vue",
        "@@ -1,1 +1,2 @@",
        " <template>old</template>",
        "+<template>loaded-nested-drawer</template>",
      ].join("\n");
      const diffRequests: string[] = [];
      let failNext = false;
      window.fetch = async (input) => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
        if (url.includes("/api/hoxi/worktree/diff") && url.includes("file=")) {
          diffRequests.push(url);
          if (failNext) {
            return new Response(JSON.stringify({ error: "mock diff load error" }), {
              status: 500,
              headers: { "Content-Type": "application/json" },
            });
          }
          return new Response(
            JSON.stringify({
              file: "admin/src/InquiryDetailDrawer.vue",
              patch: nestedPatch,
              additions: 1,
              deletions: 0,
              status: "modified",
              repo: "admin",
              repoDir: "/tmp/hoxi-diff-smoke/admin",
              branch: "main",
              large: false,
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        return new Response("{}", { headers: { "Content-Type": "application/json" } });
      };

      setWorkspace({
        worktreeDiffsBySession: {
          [sid]: [
            {
              file: "admin/src/InquiryDetailDrawer.vue",
              additions: 331,
              deletions: 306,
              status: "modified",
              repo: "admin",
              repoDir: "/tmp/hoxi-diff-smoke/admin",
              branch: "main",
              large: true,
            },
          ],
        },
        inspectedDiffFile: "admin/src/InquiryDetailDrawer.vue",
      });

      const loadedNested = await waitForDiff(viewerHost);
      check(
        diffRequests.length >= 1,
        `expected deferred nested repo file to trigger single-file diff fetch, got ${diffRequests.length}`,
      );
      const parsedReq = new URL(diffRequests[0], "http://127.0.0.1");
      check(
        parsedReq.searchParams.get("sessionID") === sid,
        `nested diff request sessionID=${parsedReq.searchParams.get("sessionID")}, want ${sid}`,
      );
      check(
        parsedReq.searchParams.get("directory") === "/tmp/hoxi-diff-smoke",
        `nested diff request directory=${parsedReq.searchParams.get("directory")}, want /tmp/hoxi-diff-smoke`,
      );
      check(
        parsedReq.searchParams.get("file") === "admin/src/InquiryDetailDrawer.vue",
        `nested diff request file=${parsedReq.searchParams.get("file")}, want admin/src/InquiryDetailDrawer.vue`,
      );
      check(
        (loadedNested.host.shadowRoot?.textContent ?? "").includes("loaded-nested-drawer"),
        "loaded nested repo diff content did not render in shadow DOM",
      );
      results.push("deferred nested-repo diff auto-loads via session root directory and renders");

      // Error feedback: failed single-file load renders an inline alert rather than failing silently.
      failNext = true;
      setWorkspace({
        worktreeDiffsBySession: {
          [sid]: [
            {
              file: "admin/src/FailedDrawer.vue",
              additions: 10,
              deletions: 5,
              status: "modified",
              repo: "admin",
              repoDir: "/tmp/hoxi-diff-smoke/admin",
              branch: "main",
              large: true,
            },
          ],
        },
        inspectedDiffFile: "admin/src/FailedDrawer.vue",
      });
      const errDeadline = performance.now() + 3_000;
      let errAlert: Element | null = null;
      do {
        errAlert = viewerHost.querySelector('[role="alert"]');
        if (errAlert?.textContent?.includes("mock diff load error")) break;
        await new Promise<void>((resolve) => setTimeout(resolve, 25));
      } while (performance.now() < errDeadline);
      check(
        Boolean(errAlert?.textContent?.includes("mock diff load error")),
        `expected inline diff error alert, got ${JSON.stringify(errAlert?.textContent ?? null)}`,
      );
      results.push("deferred diff fetch failure surfaces inline error alert");
    } finally {
      disposeViewer();
      viewerHost.remove();
    }
  } finally {
    dispose();
    stop();
    root.remove();
  }

  // Deferred diff caching with zero previously mounted FileDiffBlocks:
  // SelectedDiffDetail fetches before <FileDiffBlock> mounts, so cache writes
  // must succeed while the component/request is live and clear once unmounted.
  releaseDiffCaches();
  const stopDeferred = watchRendererMemory();
  const deferredHost = document.createElement("div");
  deferredHost.style.width = "480px";
  deferredHost.style.height = "600px";
  document.body.append(deferredHost);
  const deferredSid = "ses_deferred_cache";
  const deferredPatchA = [
    "--- a/src/deferred-a.ts",
    "+++ b/src/deferred-a.ts",
    "@@ -1 +1 @@",
    "-const a = 1;",
    "+const a = 'deferred-cached-a';",
  ].join("\n");
  const deferredPatchB = [
    "--- a/src/deferred-b.ts",
    "+++ b/src/deferred-b.ts",
    "@@ -1 +1 @@",
    "-const b = 1;",
    "+const b = 'deferred-cached-b';",
  ].join("\n");
  const fetchCounts: Record<string, number> = {};
  window.fetch = async (input) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    if (url.includes("/api/hoxi/worktree/diff") && url.includes("file=")) {
      const reqUrl = new URL(url, "http://127.0.0.1");
      const file = reqUrl.searchParams.get("file") || "";
      fetchCounts[file] = (fetchCounts[file] ?? 0) + 1;
      const body =
        file === "src/deferred-a.ts"
          ? { file, patch: deferredPatchA, additions: 1, deletions: 1, status: "modified", large: false }
          : { file, patch: deferredPatchB, additions: 1, deletions: 1, status: "modified", large: false };
      return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
    }
    return new Response("{}", { headers: { "Content-Type": "application/json" } });
  };
  setWorkspace({
    rootDir: "/tmp/hoxi-diff-cache",
    activeSessionID: deferredSid,
    inspectorOpen: true,
    inspectorTab: "diffs",
    diffScope: "worktree",
    inspectedDiffFile: "src/deferred-a.ts",
    worktreeBySession: {
      [deferredSid]: {
        sessionID: deferredSid,
        directory: "/tmp/hoxi-diff-cache",
        branch: "main",
        baseBranch: "main",
        isolated: false,
        dirty: true,
        createdAt: "2026-12-29T00:00:00Z",
      },
    },
    worktreeDiffsBySession: {
      [deferredSid]: [
        { file: "src/deferred-a.ts", additions: 1, deletions: 1, status: "modified", stamp: "st-a", large: true },
        { file: "src/deferred-b.ts", additions: 1, deletions: 1, status: "modified", stamp: "st-b", large: true },
      ],
    },
  });
  const disposeDeferred = render(() => <PierreDiffViewer />, deferredHost);
  try {
    const renderedA = await waitForDiff(deferredHost);
    check(
      (renderedA.host.shadowRoot?.textContent ?? "").includes("deferred-cached-a"),
      "initial deferred file A should render"
    );
    check(fetchCounts["src/deferred-a.ts"] === 1, `expected 1 fetch for A, got ${fetchCounts["src/deferred-a.ts"]}`);
    const cacheKeyA = `${deferredSid}\0/tmp/hoxi-diff-cache\0src/deferred-a.ts\0st-a`;
    check(
      Boolean(getCachedFullDiffDetail(cacheKeyA)),
      "deferred file A must be written to fullDiffDetailCache even when no FileDiffBlock was mounted during fetch"
    );

    // Switch to deferred file B and back to A: A must hit fullDiffDetailCache without re-fetching.
    setWorkspace("inspectedDiffFile", "src/deferred-b.ts");
    const deadlineB = performance.now() + 5_000;
    while (performance.now() < deadlineB) {
      const host = deferredHost.querySelector<HTMLElement>("diffs-container");
      if (host?.shadowRoot?.textContent?.includes("deferred-cached-b")) break;
      await new Promise<void>((resolve) => setTimeout(resolve, 25));
    }
    check(fetchCounts["src/deferred-b.ts"] === 1, `expected 1 fetch for B, got ${fetchCounts["src/deferred-b.ts"]}`);

    setWorkspace("inspectedDiffFile", "src/deferred-a.ts");
    const deadlineA2 = performance.now() + 5_000;
    while (performance.now() < deadlineA2) {
      const host = deferredHost.querySelector<HTMLElement>("diffs-container");
      if (host?.shadowRoot?.textContent?.includes("deferred-cached-a")) break;
      await new Promise<void>((resolve) => setTimeout(resolve, 25));
    }
    check(
      fetchCounts["src/deferred-a.ts"] === 1,
      `switching back to deferred file A should reuse fullDiffDetailCache (fetches=${fetchCounts["src/deferred-a.ts"]})`
    );
    results.push("deferred full diffs populate fullDiffDetailCache before FileDiffBlock mounts and hit cache on revisit");
  } finally {
    disposeDeferred();
    stopDeferred();
    deferredHost.remove();
  }
  // Microtask cleanup after all diff views unmount must release fullDiffDetailCache cleanly.
  await Promise.resolve();
  check(
    !getCachedFullDiffDetail(`${deferredSid}\0/tmp/hoxi-diff-cache\0src/deferred-a.ts\0st-a`),
    "fullDiffDetailCache must be cleared once all diff views unmount"
  );
  results.push("fullDiffDetailCache clears after diff views unmount");

  return results;
}
