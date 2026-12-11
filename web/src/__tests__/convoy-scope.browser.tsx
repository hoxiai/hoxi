import { render } from "solid-js/web";
import ConvoyModal from "../components/orchestration/ConvoyModal";
import MarkdownBlocks from "../components/timeline/MarkdownBlocks";
import { parseMarkdownBlocks } from "../components/timeline/markdown-parser";
import { t } from "../i18n";
import {
  bindInlineConvoyPlan,
  clearBoundInlineConvoyPlan,
  clearSessionLiveStreamedMessages,
  computeLegacySubtaskPlanCardKey,
  computeSubtaskPlanCardKey,
  getBoundInlineConvoyPlanID,
  markLiveStreamedAssistantMessage,
  MAX_CONVOY_TARGET_PATHS,
  parseSubtaskPlanBlock,
  setWorkspace,
} from "../store/workspace";
import { assertDeepEqual, assertEqual, assertTrue } from "./test-harness";

function setInputValue(el: HTMLInputElement | HTMLTextAreaElement, value: string): void {
  el.value = value;
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

async function flush(ticks = 4): Promise<void> {
  for (let i = 0; i < ticks; i++) {
    await new Promise<void>((resolve) => setTimeout(resolve, 10));
  }
}

export async function runBrowserTest(): Promise<string[]> {
  const sessionID = "ses_convoy_scope_browser";
  const directory = "/repo-convoy-browser";
  const originalFetch = window.fetch;
  const createdRequests: Array<Record<string, unknown>> = [];
  let planCounter = 0;
  let draftResponse: Record<string, unknown> = {
    title: "Editor update",
    concurrency: 2,
    model: "test-model",
    tasks: [
      {
        id: "task-1",
        title: "Edit nested repo",
        prompt: "Edit modules/team/apps/editor/entry.txt",
        directory: "modules/team/apps/editor",
        targetPaths: ["modules/team/apps/editor/entry.txt"],
      },
    ],
  };

  window.fetch = async (input, init) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    if (url.includes("/api/hoxi/orchestration/draft")) {
      return Response.json(draftResponse);
    }
    if (url.includes("/api/hoxi/orchestration/plans") && init?.method === "POST") {
      const body = JSON.parse(String(init.body || "{}")) as Record<string, unknown>;
      createdRequests.push(body);
      planCounter++;
      const reqTasks = Array.isArray(body.tasks) ? body.tasks : [];
      return Response.json({
        id: `plan_browser_${planCounter}`,
        parentSessionID: body.parentSessionID || sessionID,
        title: String(body.title || "Convoy"),
        directory,
        concurrency: Number(body.concurrency || 1),
        isolated: true,
        status: "succeeded",
        finalizeStatus: "skipped",
        createdAt: 1000,
        updatedAt: 2000,
        tasks: reqTasks.map((item: Record<string, unknown>) => ({
          ...item,
          status: "succeeded",
        })),
      });
    }
    if (url.includes("/api/hoxi/orchestration/plans/")) {
      const id = url.split("/api/hoxi/orchestration/plans/")[1].split("?")[0];
      return Response.json({
        id,
        parentSessionID: sessionID,
        title: "Bound Plan",
        directory,
        concurrency: 1,
        isolated: true,
        status: "succeeded",
        finalizeStatus: "skipped",
        createdAt: 1000,
        updatedAt: 2000,
        tasks: [{ id: "task-1", prompt: "done", status: "succeeded" }],
      });
    }
    return Response.json([]);
  };

  setWorkspace({
    activeSessionID: sessionID,
    rootDir: directory,
    sessions: [{ id: sessionID, title: "Main", directory, time: { created: 1, updated: 1 } }],
  });

  const host = document.createElement("div");
  document.body.append(host);
  const cleanupKeys: string[] = [];

  try {
    // 1. ConvoyModal: draft exposes directory/targetPaths and editing them submits only updated scope.
    let disposeModal = render(
      () => <ConvoyModal open={true} directory={directory} onClose={() => {}} />,
      host
    );
    try {
      await flush();
      const goalInput = host.querySelector<HTMLTextAreaElement>(
        `textarea[placeholder="${t("timeline.convoyDraftPlaceholder")}"]`
      )!;
      assertTrue(Boolean(goalInput), "ConvoyModal renders goal textarea");
      setInputValue(goalInput, "Update editor entry");
      const draftBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(t("timeline.convoyDraftGenerate"))
      )!;
      draftBtn.click();
      await flush();

      const dirInput = host.querySelector<HTMLInputElement>('input[data-convoy-field="directory"]')!;
      const targetInput = host.querySelector<HTMLInputElement>('input[data-convoy-field="targetPaths"]')!;
      const promptInput = host.querySelector<HTMLTextAreaElement>(
        `textarea[placeholder="${t("timeline.convoyTaskPlaceholder")}"]`
      )!;
      assertEqual(dirInput.value, "modules/team/apps/editor", "draft directory is visible in editor");
      assertEqual(
        targetInput.value,
        "modules/team/apps/editor/entry.txt",
        "draft targetPaths are visible in editor"
      );

      // Change task from nested repo to root README.md by clearing directory and updating targetPaths.
      setInputValue(dirInput, "");
      setInputValue(targetInput, "README.md");
      setInputValue(promptInput, "Update root README.md");

      const startBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(t("timeline.convoyStart"))
      )!;
      startBtn.click();
      await flush();

      assertEqual(createdRequests.length, 1, "ConvoyModal submits one plan");
      const submittedTasks = createdRequests[0].tasks as Array<Record<string, unknown>>;
      assertEqual(submittedTasks[0].directory, undefined, "cleared draft directory must not be submitted");
      assertDeepEqual(
        submittedTasks[0].targetPaths,
        ["README.md"],
        "updated targetPaths replace stale nested paths"
      );
    } finally {
      disposeModal();
      host.innerHTML = "";
    }

    // 2. Two inline subtask cards in the same session with different targetPaths stay isolated.
    const clientBlock = JSON.stringify({
      title: "Docs update",
      concurrency: 1,
      tasks: [{ id: "task-1", prompt: "Update README", targetPaths: ["client/README.md"] }],
    });
    const serverBlock = JSON.stringify({
      title: "Docs update",
      concurrency: 1,
      tasks: [{ id: "task-1", prompt: "Update README", targetPaths: ["server/README.md"] }],
    });
    const parsedClient = parseSubtaskPlanBlock(clientBlock)!;
    const parsedServer = parseSubtaskPlanBlock(serverBlock)!;
    cleanupKeys.push(
      computeSubtaskPlanCardKey(parsedClient, sessionID, "msg_1:prt_1:b0"),
      computeSubtaskPlanCardKey(parsedServer, sessionID, "msg_2:prt_2:b0"),
      computeSubtaskPlanCardKey(parsedClient, sessionID, "msg_3:prt_3:b0")
    );
    for (const key of cleanupKeys) clearBoundInlineConvoyPlan(key);

    const disposeCards = render(
      () => (
        <div>
          <div data-card="client">
            <MarkdownBlocks
              blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + clientBlock + "\n```")}
              blockScopeKey="msg_1:prt_1"
            />
          </div>
          <div data-card="server">
            <MarkdownBlocks
              blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + serverBlock + "\n```")}
              blockScopeKey="msg_2:prt_2"
            />
          </div>
          <div data-card="client-dup">
            <MarkdownBlocks
              blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + clientBlock + "\n```")}
              blockScopeKey="msg_3:prt_3"
            />
          </div>
        </div>
      ),
      host
    );
    try {
      await flush();
      const clientCard = host.querySelector('[data-card="client"]')!;
      const serverCard = host.querySelector('[data-card="server"]')!;
      const dupCard = host.querySelector('[data-card="client-dup"]')!;
      assertTrue(
        clientCard.textContent?.includes("client/README.md"),
        "client card surfaces targetPaths"
      );
      assertTrue(
        serverCard.textContent?.includes("server/README.md"),
        "server card surfaces targetPaths"
      );

      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      const startClientBtn = Array.from(clientCard.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(startLabel)
      )!;
      startClientBtn.click();
      await flush();

      // Client card transitioned to live/completed view; server card and duplicate message card stay unstarted.
      assertEqual(
        Array.from(clientCard.querySelectorAll("button")).some((btn) =>
          btn.textContent?.includes(startLabel)
        ),
        false,
        "started client card transitions out of draft mode"
      );
      assertTrue(
        Array.from(serverCard.querySelectorAll("button")).some((btn) =>
          btn.textContent?.includes(startLabel)
        ),
        "server card remains unstarted and does not bind client card's plan"
      );
      assertTrue(
        Array.from(dupCard.querySelectorAll("button")).some((btn) =>
          btn.textContent?.includes(startLabel)
        ),
        "duplicate card in another message remains unstarted and does not bind first card's plan"
      );
    } finally {
      disposeCards();
      host.innerHTML = "";
    }

    // 3. Starting an unedited draft preserves comma-containing targetPaths and rejects >64 targets.
    const commaTarget = "apps/report,archive/src/index.ts";
    draftResponse = {
      title: "Comma path draft",
      concurrency: 1,
      model: "test-model",
      tasks: [{ id: "task-1", title: "Comma file", prompt: "Edit comma file", targetPaths: [commaTarget] }],
    };
    const disposeCommaModal = render(
      () => <ConvoyModal open={true} directory={directory} onClose={() => {}} />,
      host
    );
    try {
      await flush();
      const goalInput = host.querySelector<HTMLTextAreaElement>(
        `textarea[placeholder="${t("timeline.convoyDraftPlaceholder")}"]`
      )!;
      setInputValue(goalInput, "Edit comma path");
      Array.from(host.querySelectorAll("button"))
        .find((btn) => btn.textContent?.includes(t("timeline.convoyDraftGenerate")))!
        .click();
      await flush();
      const beforeCount = createdRequests.length;
      Array.from(host.querySelectorAll("button"))
        .find((btn) => btn.textContent?.includes(t("timeline.convoyStart")))!
        .click();
      await flush();
      assertEqual(createdRequests.length, beforeCount + 1, "unedited comma-path draft submits");
      const commaTasks = createdRequests[createdRequests.length - 1].tasks as Array<Record<string, unknown>>;
      assertDeepEqual(
        commaTasks[0].targetPaths,
        [commaTarget],
        "unedited ConvoyModal draft must not split comma-containing targetPaths"
      );
    } finally {
      disposeCommaModal();
      host.innerHTML = "";
    }

    const overLimitTargets = Array.from({ length: MAX_CONVOY_TARGET_PATHS + 1 }, (_, i) => `pkg/file-${i}.ts`);
    const overLimitBlock = JSON.stringify({
      title: "Too many targets",
      concurrency: 1,
      tasks: [{ id: "task-1", prompt: "Check", targetPaths: overLimitTargets }],
    });
    const disposeOverCard = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + overLimitBlock + "\n```")}
          blockScopeKey="msg_over:prt_over"
        />
      ),
      host
    );
    try {
      await flush();
      const beforeCount = createdRequests.length;
      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      Array.from(host.querySelectorAll("button"))
        .find((btn) => btn.textContent?.includes(startLabel))!
        .click();
      await flush();
      assertEqual(createdRequests.length, beforeCount, ">64 targets must not submit silently");
      assertTrue(
        Boolean(host.textContent?.includes(t("timeline.convoyTooManyTargetPaths", { max: MAX_CONVOY_TARGET_PATHS }))),
        ">64 targets surfaces explicit limit error"
      );
    } finally {
      disposeOverCard();
      host.innerHTML = "";
    }

    // 4. Opening a pre-upgrade session with a legacy-bound autoStart card restores it without re-creating.
    const legacyAutoBlock = JSON.stringify({
      title: "Legacy auto plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "task-1", prompt: "Run pre-upgrade background task" }],
    });
    const parsedLegacyAuto = parseSubtaskPlanBlock(legacyAutoBlock)!;
    const legacyAutoKey = computeLegacySubtaskPlanCardKey(parsedLegacyAuto, sessionID);
    const migratedAutoKey = computeSubtaskPlanCardKey(parsedLegacyAuto, sessionID, "msg_old:prt_old:b0");
    cleanupKeys.push(legacyAutoKey, migratedAutoKey);
    clearBoundInlineConvoyPlan(migratedAutoKey);
    bindInlineConvoyPlan(legacyAutoKey, "plan_legacy_done");

    const beforeLegacyCreates = createdRequests.length;
    const disposeLegacyCard = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + legacyAutoBlock + "\n```")}
          blockScopeKey="msg_old:prt_old"
        />
      ),
      host
    );
    try {
      await flush(6);
      assertEqual(
        createdRequests.length,
        beforeLegacyCreates,
        "opening a pre-upgrade bound autoStart card must never create a duplicate plan"
      );
      assertEqual(
        getBoundInlineConvoyPlanID(migratedAutoKey),
        "plan_legacy_done",
        "legacy binding migrates to the scoped card key"
      );
      assertEqual(
        getBoundInlineConvoyPlanID(legacyAutoKey),
        undefined,
        "migrated legacy key is cleaned up after migration"
      );
      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      assertEqual(
        Array.from(host.querySelectorAll("button")).some((btn) => btn.textContent?.includes(startLabel)),
        false,
        "restored legacy card displays completed plan instead of draft"
      );
    } finally {
      disposeLegacyCard();
      host.innerHTML = "";
    }

    // 5. Historical unconfirmed autoStart card requires manual start, even if a later turn runs.
    const historicalUnboundBlock = JSON.stringify({
      title: "Historical unconfirmed plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "task-1", prompt: "Older unconfirmed task" }],
    });
    const parsedHist = parseSubtaskPlanBlock(historicalUnboundBlock)!;
    const histKey = computeSubtaskPlanCardKey(parsedHist, sessionID, "msg_hist:prt_hist:b0");
    cleanupKeys.push(histKey);
    clearBoundInlineConvoyPlan(histKey);
    const beforeHistCreates = createdRequests.length;
    const disposeHistCard = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + historicalUnboundBlock + "\n```")}
          blockScopeKey="msg_hist:prt_hist"
        />
      ),
      host
    );
    try {
      await flush(4);
      setWorkspace("statusBySession", sessionID, { type: "busy" });
      await flush(2);
      setWorkspace("statusBySession", sessionID, { type: "idle" });
      await flush(4);
      assertEqual(
        createdRequests.length,
        beforeHistCreates,
        "historical unconfirmed autoStart card must require manual start"
      );
      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      assertTrue(
        Array.from(host.querySelectorAll("button")).some((btn) => btn.textContent?.includes(startLabel)),
        "historical unconfirmed autoStart card keeps manual Start button"
      );
    } finally {
      disposeHistCard();
      host.innerHTML = "";
    }

    // 5b. Ambiguous duplicate legacy-bound autoStart cards stay manual and do not steal each other's binding.
    const dupLegacyBlock = JSON.stringify({
      title: "Ambiguous legacy plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "task-1", prompt: "Duplicate legacy task" }],
    });
    const parsedDupLegacy = parseSubtaskPlanBlock(dupLegacyBlock)!;
    const dupLegacyKey = computeLegacySubtaskPlanCardKey(parsedDupLegacy, sessionID);
    const dupKey1 = computeSubtaskPlanCardKey(parsedDupLegacy, sessionID, "msg_dup1:prt_dup1:b0");
    const dupKey2 = computeSubtaskPlanCardKey(parsedDupLegacy, sessionID, "msg_dup2:prt_dup2:b0");
    cleanupKeys.push(dupLegacyKey, dupKey1, dupKey2);
    clearBoundInlineConvoyPlan(dupKey1);
    clearBoundInlineConvoyPlan(dupKey2);
    bindInlineConvoyPlan(dupLegacyKey, "plan_dup_legacy");
    const beforeDupLegacyCreates = createdRequests.length;
    const disposeDupLegacy = render(
      () => (
        <div>
          <MarkdownBlocks
            blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + dupLegacyBlock + "\n```")}
            blockScopeKey="msg_dup1:prt_dup1"
          />
          <MarkdownBlocks
            blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + dupLegacyBlock + "\n```")}
            blockScopeKey="msg_dup2:prt_dup2"
          />
        </div>
      ),
      host
    );
    try {
      await flush(6);
      assertEqual(
        createdRequests.length,
        beforeDupLegacyCreates,
        "ambiguous duplicate legacy autoStart cards must not auto-create"
      );
      assertEqual(getBoundInlineConvoyPlanID(dupKey1), undefined, "ambiguous duplicate card 1 stays unbound");
      assertEqual(getBoundInlineConvoyPlanID(dupKey2), undefined, "ambiguous duplicate card 2 stays unbound");
      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      const manualButtons = Array.from(host.querySelectorAll("button")).filter((btn) =>
        btn.textContent?.includes(startLabel)
      );
      assertEqual(manualButtons.length, 2, "both ambiguous duplicate legacy cards require manual start");
    } finally {
      disposeDupLegacy();
      host.innerHTML = "";
    }

    // 6. Live-streamed autoStart card auto-starts once when the turn finishes.
    const liveAutoBlock = JSON.stringify({
      title: "Live auto plan",
      autoStart: true,
      concurrency: 1,
      tasks: [
        {
          id: "task-1",
          prompt: "Edit modules/team/apps/editor/entry.txt",
          directory: "modules/team/apps/editor",
          targetPaths: ["modules/team/apps/editor/entry.txt"],
        },
      ],
    });
    const parsedLive = parseSubtaskPlanBlock(liveAutoBlock)!;
    const liveKey = computeSubtaskPlanCardKey(parsedLive, sessionID, "msg_live:prt_live:b0");
    cleanupKeys.push(liveKey);
    clearBoundInlineConvoyPlan(liveKey);
    clearSessionLiveStreamedMessages(sessionID);
    setWorkspace("messagesBySession", sessionID, [
      {
        info: { id: "msg_live", sessionID, role: "assistant", time: { created: 1000 } },
        parts: [
          {
            id: "prt_live",
            sessionID,
            messageID: "msg_live",
            type: "text",
            text: "```hoxi-subtasks\n" + liveAutoBlock + "\n```",
          },
        ],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionID, "msg_live");
    setWorkspace("statusBySession", sessionID, { type: "busy" });

    const beforeLiveCreates = createdRequests.length;
    const disposeLiveCard = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + liveAutoBlock + "\n```")}
          blockScopeKey="msg_live:prt_live"
        />
      ),
      host
    );
    try {
      await flush(3);
      assertEqual(createdRequests.length, beforeLiveCreates, "live autoStart waits while session is busy");
      setWorkspace("messagesBySession", sessionID, [
        {
          info: {
            id: "msg_live",
            sessionID,
            role: "assistant",
            finish: "stop",
            time: { created: 1000, completed: 1500 },
          },
          parts: [
            {
              id: "prt_live",
              sessionID,
              messageID: "msg_live",
              type: "text",
              text: "```hoxi-subtasks\n" + liveAutoBlock + "\n```",
            },
          ],
        },
      ]);
      setWorkspace("statusBySession", sessionID, { type: "idle" });
      await flush(5);
      assertEqual(createdRequests.length, beforeLiveCreates + 1, "live autoStart fires once turn finishes");
      const liveSubmitted = createdRequests[createdRequests.length - 1].tasks as Array<Record<string, unknown>>;
      assertEqual(liveSubmitted[0].directory, "modules/team/apps/editor", "live autoStart preserves directory");
      assertDeepEqual(
        liveSubmitted[0].targetPaths,
        ["modules/team/apps/editor/entry.txt"],
        "live autoStart preserves targetPaths"
      );
    } finally {
      disposeLiveCard();
      clearSessionLiveStreamedMessages(sessionID);
      host.innerHTML = "";
    }

    return [
      "ConvoyModal and inline subtask cards preserve structured targetPaths, reject >64 targets, migrate legacy autoStart bindings without duplicate creation, and gate autoStart to live turns",
    ];
  } finally {
    for (const key of cleanupKeys) clearBoundInlineConvoyPlan(key);
    host.remove();
    window.fetch = originalFetch;
  }
}
