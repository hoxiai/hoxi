// web/src/__tests__/convoy-unified-autostart.browser.tsx
// Browser regression tests covering all 5 unified autoStart / restore review findings:
// 1. [P1] Background session with unconfirmed directory pauses creation instead of falling back to foreground rootDir.
// 2. [P1] Plans inside `<think>` never auto-start, and visible plans after `<think>` emit exactly 1 create request.
// 3. [P1] Per-card autoMerge/autoFinalize toggle, task prompt edits, and open edit mode survive card unmount.
// 4. [P2] Bound plan returning HTTP 404 clears stale binding (when unchanged) so Start button works; 503 keeps retry.
// 5. [P3] Uppercase `HOXI-SUBTASKS` fence blocks auto-start in background when card is unmounted.
import { render } from "solid-js/web";
import MarkdownBlocks from "../components/timeline/MarkdownBlocks";
import { parseMarkdownBlocks } from "../components/timeline/markdown-parser";
import { PartView } from "../components/timeline/message-stream-parts";
import { t } from "../i18n";
import type { MessagePart } from "../services/sse-types";
import {
  autoStartLiveTurnConvoyPlans,
  bindInlineConvoyPlan,
  clearBoundInlineConvoyPlan,
  clearInlineSubtaskCardDraft,
  clearSessionInterrupted,
  clearSessionLiveStreamedMessages,
  computeSubtaskPlanCardKey,
  getBoundInlineConvoyPlanID,
  indexSession,
  markLiveStreamedAssistantMessage,
  parseSubtaskPlanBlock,
  setWorkspace,
} from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";

async function flush(ticks = 5): Promise<void> {
  for (let i = 0; i < ticks; i++) {
    await new Promise<void>((resolve) => setTimeout(resolve, 12));
  }
}

function setTextareaValue(el: HTMLTextAreaElement, value: string): void {
  el.value = value;
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

export async function runBrowserTest(): Promise<string[]> {
  const sessionA = "ses_unified_proj_a";
  const sessionB = "ses_unified_proj_b";
  const dirA = "/tmp/unified-project-a";
  const dirB = "/tmp/unified-project-b";
  const originalFetch = window.fetch;

  const createdRequests: Array<Record<string, unknown>> = [];
  const planStubs = new Map<string, Record<string, unknown>>();
  const planLookupHooks = new Map<string, () => Promise<Response>>();
  let planCounter = 0;

  window.fetch = async (input, init) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    const method = (init?.method || "GET").toUpperCase();

    if (url.includes("/api/hoxi/orchestration/plans") && method === "POST") {
      const body = JSON.parse(String(init?.body || "{}")) as Record<string, unknown>;
      createdRequests.push(body);
      planCounter++;
      const plan = {
        id: `plan_unified_${planCounter}`,
        parentSessionID: String(body.parentSessionID || sessionA),
        title: String(body.title || "Convoy"),
        directory: String(body.directory || dirA),
        concurrency: Number(body.concurrency || 1),
        isolated: true,
        status: "running",
        createdAt: 1000,
        updatedAt: 2000,
        tasks: Array.isArray(body.tasks)
          ? body.tasks.map((item: Record<string, unknown>) => ({ ...item, status: "running" }))
          : [],
      };
      planStubs.set(plan.id, plan);
      return Response.json(plan);
    }

    if (url.includes("/api/hoxi/orchestration/plans/") && method === "GET") {
      const id = url.split("/api/hoxi/orchestration/plans/")[1].split("?")[0];
      const hook = planLookupHooks.get(id);
      if (hook) return hook();
      const stub = planStubs.get(id);
      if (stub) return Response.json(stub);
      return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
    }

    return Response.json([]);
  };

  setWorkspace({
    activeSessionID: sessionA,
    activeProjectID: "proj_a",
    rootDir: dirA,
    sessions: [
      { id: sessionA, title: "Project A", directory: dirA, projectID: "proj_a", time: { created: 1, updated: 1 } },
    ],
  });

  const host = document.createElement("div");
  document.body.append(host);
  const cleanupKeys: string[] = [];

  try {
    // 1. [P1] Background session belonging to Project B with unconfirmed directory pauses autoStart
    //         instead of falling back to foreground Project A's rootDir.
    const bgProjBBlock = JSON.stringify({
      title: "Project B Plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "b-1", prompt: "Work inside Project B" }],
    });
    const bgProjBKey = computeSubtaskPlanCardKey(
      parseSubtaskPlanBlock(bgProjBBlock)!,
      sessionB,
      "msg_projb:prt_projb:b0"
    );
    cleanupKeys.push(bgProjBKey);
    clearBoundInlineConvoyPlan(bgProjBKey);
    clearSessionInterrupted(sessionB);
    clearSessionLiveStreamedMessages(sessionB);
    setWorkspace("sessionIndex", sessionB, { projectID: "proj_b", managed: true, updated: 1 });
    setWorkspace("messagesBySession", sessionB, [
      {
        info: { id: "msg_projb", sessionID: sessionB, role: "assistant", finish: "stop", time: { created: 10, completed: 20 } },
        parts: [
          {
            id: "prt_projb",
            sessionID: sessionB,
            messageID: "msg_projb",
            type: "text",
            text: "```hoxi-subtasks\n" + bgProjBBlock + "\n```",
          },
        ],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionB, "msg_projb");
    setWorkspace("statusBySession", sessionB, { type: "idle" });

    const beforeProjB = createdRequests.length;
    autoStartLiveTurnConvoyPlans(sessionB);
    await flush(4);
    assertEqual(
      createdRequests.length,
      beforeProjB,
      "background session B with unconfirmed directory must emit 0 create requests (never use Project A dir)"
    );

    indexSession({
      id: sessionB,
      title: "Project B",
      directory: dirB,
      projectID: "proj_b",
      time: { created: 1, updated: 2 },
    });
    autoStartLiveTurnConvoyPlans(sessionB);
    await flush(5);
    assertEqual(createdRequests.length, beforeProjB + 1, "once Project B directory is confirmed, autoStart launches");
    assertEqual(createdRequests[createdRequests.length - 1].directory, dirB, "launch uses Project B directory");
    assertEqual(createdRequests[createdRequests.length - 1].parentSessionID, sessionB, "launch targets session B");
    clearSessionLiveStreamedMessages(sessionB);

    // 2a. [P1] Plan only inside `<think>` renders 0 cards and emits 0 create requests.
    const thinkOnlyBlock = JSON.stringify({
      title: "Think-only Plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "th-1", prompt: "Never execute from think block" }],
    });
    const thinkOnlyText = `<think>\nConsider running:\n\`\`\`hoxi-subtasks\n${thinkOnlyBlock}\n\`\`\`\nActually skip it.\n</think>\nNo subtasks needed.`;
    const thinkOnlyPart: MessagePart = {
      id: "prt_think_only",
      sessionID: sessionA,
      messageID: "msg_think_only",
      type: "text",
      text: thinkOnlyText,
    };
    clearSessionInterrupted(sessionA);
    clearSessionLiveStreamedMessages(sessionA);
    setWorkspace("messagesBySession", sessionA, [
      {
        info: { id: "msg_think_only", sessionID: sessionA, role: "assistant", time: { created: 100 } },
        parts: [thinkOnlyPart],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionA, "msg_think_only");
    setWorkspace("statusBySession", sessionA, { type: "busy" });

    const beforeThinkOnly = createdRequests.length;
    const disposeThinkOnly = render(() => <PartView part={thinkOnlyPart} />, host);
    try {
      await flush(3);
      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      assertEqual(
        Array.from(host.querySelectorAll("button")).some((btn) => btn.textContent?.includes(startLabel)),
        false,
        "think-only plan renders 0 executable subtask cards"
      );
      setWorkspace("messagesBySession", sessionA, [
        {
          info: { id: "msg_think_only", sessionID: sessionA, role: "assistant", finish: "stop", time: { created: 100, completed: 150 } },
          parts: [thinkOnlyPart],
        },
      ]);
      setWorkspace("statusBySession", sessionA, { type: "idle" });
      autoStartLiveTurnConvoyPlans(sessionA);
      await flush(5);
      assertEqual(createdRequests.length, beforeThinkOnly, "think-only plan emits 0 create requests");
    } finally {
      disposeThinkOnly();
      clearSessionLiveStreamedMessages(sessionA);
      host.innerHTML = "";
    }

    // 2b. [P1] Plan in visible body AFTER `<think>` with mounted card emits exactly 1 create request
    //          (card and background share identical visible text and blockScopeKey `:b0`).
    const afterThinkBlock = JSON.stringify({
      title: "After-think Plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "vis-1", prompt: "Execute visible plan once" }],
    });
    const afterThinkText = `<think>\nDrafting the plan in thinking first.\n</think>\n\n\`\`\`hoxi-subtasks\n${afterThinkBlock}\n\`\`\``;
    const afterThinkKey = computeSubtaskPlanCardKey(
      parseSubtaskPlanBlock(afterThinkBlock)!,
      sessionA,
      "msg_after_think:prt_after_think:b0"
    );
    cleanupKeys.push(afterThinkKey);
    clearBoundInlineConvoyPlan(afterThinkKey);
    const afterThinkPart: MessagePart = {
      id: "prt_after_think",
      sessionID: sessionA,
      messageID: "msg_after_think",
      type: "text",
      text: afterThinkText,
    };
    setWorkspace("messagesBySession", sessionA, [
      {
        info: { id: "msg_after_think", sessionID: sessionA, role: "assistant", time: { created: 200 } },
        parts: [afterThinkPart],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionA, "msg_after_think");
    setWorkspace("statusBySession", sessionA, { type: "busy" });

    const beforeAfterThink = createdRequests.length;
    const disposeAfterThink = render(() => <PartView part={afterThinkPart} />, host);
    try {
      await flush(3);
      setWorkspace("messagesBySession", sessionA, [
        {
          info: { id: "msg_after_think", sessionID: sessionA, role: "assistant", finish: "stop", time: { created: 200, completed: 250 } },
          parts: [afterThinkPart],
        },
      ]);
      setWorkspace("statusBySession", sessionA, { type: "idle" });
      autoStartLiveTurnConvoyPlans(sessionA);
      await flush(5);
      assertEqual(
        createdRequests.length,
        beforeAfterThink + 1,
        "visible plan after <think> with mounted card emits exactly 1 create request (no duplicate)"
      );
      assertTrue(
        Boolean(getBoundInlineConvoyPlanID(afterThinkKey)),
        "visible plan binds under unified visible-body key (:b0)"
      );
      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      assertEqual(
        Array.from(host.querySelectorAll("button")).some((btn) => btn.textContent?.includes(startLabel)),
        false,
        "mounted card immediately transitions to live plan view"
      );
    } finally {
      disposeAfterThink();
      clearSessionLiveStreamedMessages(sessionA);
      host.innerHTML = "";
    }

    // 3a. [P1] Unchecking auto-merge/report and switching away before turn end sends autoMerge=false, autoFinalize=false.
    const autoReportBlock = JSON.stringify({
      title: "AutoReport Toggle Plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "ar-1", prompt: "Run without auto merge" }],
    });
    const autoReportKey = computeSubtaskPlanCardKey(
      parseSubtaskPlanBlock(autoReportBlock)!,
      sessionA,
      "msg_autoreport:prt_autoreport:b0"
    );
    cleanupKeys.push(autoReportKey);
    clearBoundInlineConvoyPlan(autoReportKey);
    clearInlineSubtaskCardDraft(autoReportKey);
    setWorkspace("messagesBySession", sessionA, [
      {
        info: { id: "msg_autoreport", sessionID: sessionA, role: "assistant", time: { created: 300 } },
        parts: [
          {
            id: "prt_autoreport",
            sessionID: sessionA,
            messageID: "msg_autoreport",
            type: "text",
            text: "```hoxi-subtasks\n" + autoReportBlock + "\n```",
          },
        ],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionA, "msg_autoreport");
    setWorkspace("statusBySession", sessionA, { type: "busy" });

    const beforeAutoReport = createdRequests.length;
    const disposeAutoReport = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + autoReportBlock + "\n```")}
          blockScopeKey="msg_autoreport:prt_autoreport"
        />
      ),
      host
    );
    await flush(3);
    const checkbox = host.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
    assertTrue(Boolean(checkbox) && checkbox.checked, "autoReport checkbox initially checked");
    checkbox.click();
    await flush(2);
    assertEqual(checkbox.checked, false, "autoReport checkbox unchecked");
    // Switch away (unmount card) BEFORE turn settles
    disposeAutoReport();
    host.innerHTML = "";

    setWorkspace("messagesBySession", sessionA, [
      {
        info: { id: "msg_autoreport", sessionID: sessionA, role: "assistant", finish: "stop", time: { created: 300, completed: 350 } },
        parts: [
          {
            id: "prt_autoreport",
            sessionID: sessionA,
            messageID: "msg_autoreport",
            type: "text",
            text: "```hoxi-subtasks\n" + autoReportBlock + "\n```",
          },
        ],
      },
    ]);
    setWorkspace("statusBySession", sessionA, { type: "idle" });
    autoStartLiveTurnConvoyPlans(sessionA);
    await flush(5);
    assertEqual(createdRequests.length, beforeAutoReport + 1, "background launch executes after unchecking autoReport");
    assertEqual(createdRequests[createdRequests.length - 1].autoMerge, false, "autoMerge=false preserved after switch away");
    assertEqual(createdRequests[createdRequests.length - 1].autoFinalize, false, "autoFinalize=false preserved after switch away");
    clearSessionLiveStreamedMessages(sessionA);

    // 3b. [P1] Editing task prompt, clicking Done, and switching away uses the edited prompt in background start.
    const editedDoneBlock = JSON.stringify({
      title: "Edited Prompt Plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "ed-1", prompt: "Original AI prompt" }],
    });
    const editedDoneKey = computeSubtaskPlanCardKey(
      parseSubtaskPlanBlock(editedDoneBlock)!,
      sessionA,
      "msg_editdone:prt_editdone:b0"
    );
    cleanupKeys.push(editedDoneKey);
    clearBoundInlineConvoyPlan(editedDoneKey);
    clearInlineSubtaskCardDraft(editedDoneKey);
    setWorkspace("messagesBySession", sessionA, [
      {
        info: { id: "msg_editdone", sessionID: sessionA, role: "assistant", time: { created: 400 } },
        parts: [
          {
            id: "prt_editdone",
            sessionID: sessionA,
            messageID: "msg_editdone",
            type: "text",
            text: "```hoxi-subtasks\n" + editedDoneBlock + "\n```",
          },
        ],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionA, "msg_editdone");
    setWorkspace("statusBySession", sessionA, { type: "busy" });

    const beforeEditedDone = createdRequests.length;
    const disposeEditedDone = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + editedDoneBlock + "\n```")}
          blockScopeKey="msg_editdone:prt_editdone"
        />
      ),
      host
    );
    await flush(3);
    const editBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
      btn.textContent?.includes(t("timeline.inlineSubtasksEditBtn"))
    )!;
    editBtn.click();
    await flush(2);
    const promptTextarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
    setTextareaValue(promptTextarea, "User edited prompt before leaving");
    await flush(2);
    const doneBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
      btn.textContent?.includes(t("timeline.inlineSubtasksDoneEditBtn"))
    )!;
    doneBtn.click();
    await flush(2);
    // Switch away BEFORE turn ends
    disposeEditedDone();
    host.innerHTML = "";

    setWorkspace("messagesBySession", sessionA, [
      {
        info: { id: "msg_editdone", sessionID: sessionA, role: "assistant", finish: "stop", time: { created: 400, completed: 450 } },
        parts: [
          {
            id: "prt_editdone",
            sessionID: sessionA,
            messageID: "msg_editdone",
            type: "text",
            text: "```hoxi-subtasks\n" + editedDoneBlock + "\n```",
          },
        ],
      },
    ]);
    setWorkspace("statusBySession", sessionA, { type: "idle" });
    autoStartLiveTurnConvoyPlans(sessionA);
    await flush(5);
    assertEqual(createdRequests.length, beforeEditedDone + 1, "completed edit launches at turn end");
    const editedTasks = createdRequests[createdRequests.length - 1].tasks as Array<Record<string, unknown>>;
    assertEqual(editedTasks[0].prompt, "User edited prompt before leaving", "background launch uses user's edited prompt");
    clearSessionLiveStreamedMessages(sessionA);

    // 3c. [P1] Switching away while still in edit mode pauses autoStart (waits for user confirmation)
    //          and preserves edit mode + edits when returning.
    const stillEditingBlock = JSON.stringify({
      title: "Still Editing Plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "wip-1", prompt: "Original WIP prompt" }],
    });
    const stillEditingKey = computeSubtaskPlanCardKey(
      parseSubtaskPlanBlock(stillEditingBlock)!,
      sessionA,
      "msg_wip:prt_wip:b0"
    );
    cleanupKeys.push(stillEditingKey);
    clearBoundInlineConvoyPlan(stillEditingKey);
    clearInlineSubtaskCardDraft(stillEditingKey);
    setWorkspace("messagesBySession", sessionA, [
      {
        info: { id: "msg_wip", sessionID: sessionA, role: "assistant", time: { created: 500 } },
        parts: [
          {
            id: "prt_wip",
            sessionID: sessionA,
            messageID: "msg_wip",
            type: "text",
            text: "```hoxi-subtasks\n" + stillEditingBlock + "\n```",
          },
        ],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionA, "msg_wip");
    setWorkspace("statusBySession", sessionA, { type: "busy" });

    const beforeWip = createdRequests.length;
    const disposeWip1 = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + stillEditingBlock + "\n```")}
          blockScopeKey="msg_wip:prt_wip"
        />
      ),
      host
    );
    await flush(3);
    Array.from(host.querySelectorAll("button"))
      .find((btn) => btn.textContent?.includes(t("timeline.inlineSubtasksEditBtn")))!
      .click();
    await flush(2);
    setTextareaValue(host.querySelector<HTMLTextAreaElement>("textarea")!, "Unconfirmed WIP prompt");
    await flush(2);
    // Switch away WITHOUT clicking Done
    disposeWip1();
    host.innerHTML = "";

    setWorkspace("messagesBySession", sessionA, [
      {
        info: { id: "msg_wip", sessionID: sessionA, role: "assistant", finish: "stop", time: { created: 500, completed: 550 } },
        parts: [
          {
            id: "prt_wip",
            sessionID: sessionA,
            messageID: "msg_wip",
            type: "text",
            text: "```hoxi-subtasks\n" + stillEditingBlock + "\n```",
          },
        ],
      },
    ]);
    setWorkspace("statusBySession", sessionA, { type: "idle" });
    autoStartLiveTurnConvoyPlans(sessionA);
    await flush(5);
    assertEqual(createdRequests.length, beforeWip, "draft still in edit mode must wait for user confirmation (0 autoStarts)");

    // Return to the card: edit mode and edited prompt are preserved; manual Start submits the edited prompt.
    const disposeWip2 = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + stillEditingBlock + "\n```")}
          blockScopeKey="msg_wip:prt_wip"
        />
      ),
      host
    );
    try {
      await flush(3);
      const restoredTextarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
      assertTrue(Boolean(restoredTextarea), "edit mode preserved on return");
      assertEqual(restoredTextarea.value, "Unconfirmed WIP prompt", "edited prompt preserved on return");
      const startBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(t("timeline.inlineSubtasksStartBtn", { count: 1 }))
      )!;
      startBtn.click();
      await flush(5);
      assertEqual(createdRequests.length, beforeWip + 1, "manual Start confirms and launches edited draft");
      const wipTasks = createdRequests[createdRequests.length - 1].tasks as Array<Record<string, unknown>>;
      assertEqual(wipTasks[0].prompt, "Unconfirmed WIP prompt", "manual Start submits user's edited prompt");
    } finally {
      disposeWip2();
      clearSessionLiveStreamedMessages(sessionA);
      host.innerHTML = "";
    }

    // 4. [P2] Bound plan returning HTTP 404 clears stale binding so clicking Start creates a new plan.
    const gone404Block = JSON.stringify({
      title: "Cleaned-up 404 Plan",
      concurrency: 1,
      tasks: [{ id: "g-1", prompt: "Re-run after server cleaned up old plan" }],
    });
    const gone404Key = computeSubtaskPlanCardKey(
      parseSubtaskPlanBlock(gone404Block)!,
      sessionA,
      "msg_404:prt_404:b0"
    );
    cleanupKeys.push(gone404Key);
    bindInlineConvoyPlan(gone404Key, "plan_server_deleted_404");

    const before404 = createdRequests.length;
    const dispose404 = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + gone404Block + "\n```")}
          blockScopeKey="msg_404:prt_404"
        />
      ),
      host
    );
    try {
      await flush(6);
      assertEqual(getBoundInlineConvoyPlanID(gone404Key), undefined, "HTTP 404 clears stale unchanged binding");
      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      const startBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(startLabel)
      )!;
      assertTrue(Boolean(startBtn) && !startBtn.disabled, "Start button is enabled after 404 clears stale binding");
      startBtn.click();
      await flush(5);
      assertEqual(createdRequests.length, before404 + 1, "clicking Start after 404 submits 1 create request");
      assertTrue(Boolean(getBoundInlineConvoyPlanID(gone404Key)), "new plan binds to the card cleanly");
    } finally {
      dispose404();
      host.innerHTML = "";
    }

    // 5. [P3] Uppercase `HOXI-SUBTASKS` code block auto-starts in background when card is unmounted.
    const upperBlock = JSON.stringify({
      title: "Uppercase Tag Plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "up-1", prompt: "Launch uppercase HOXI-SUBTASKS in background" }],
    });
    const upperKey = computeSubtaskPlanCardKey(
      parseSubtaskPlanBlock(upperBlock)!,
      sessionA,
      "msg_upper:prt_upper:b0"
    );
    cleanupKeys.push(upperKey);
    clearBoundInlineConvoyPlan(upperKey);
    clearSessionInterrupted(sessionA);
    clearSessionLiveStreamedMessages(sessionA);
    setWorkspace("messagesBySession", sessionA, [
      {
        info: { id: "msg_upper", sessionID: sessionA, role: "assistant", finish: "stop", time: { created: 600, completed: 650 } },
        parts: [
          {
            id: "prt_upper",
            sessionID: sessionA,
            messageID: "msg_upper",
            type: "text",
            text: "```HOXI-SUBTASKS\n" + upperBlock + "\n```",
          },
        ],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionA, "msg_upper");
    setWorkspace("statusBySession", sessionA, { type: "idle" });

    const beforeUpper = createdRequests.length;
    autoStartLiveTurnConvoyPlans(sessionA);
    await flush(5);
    assertEqual(createdRequests.length, beforeUpper + 1, "unmounted uppercase HOXI-SUBTASKS plan auto-starts");
    assertTrue(Boolean(getBoundInlineConvoyPlanID(upperKey)), "uppercase block binds under exact key");

    return [
      "Unconfirmed background directory pause, <think> exclusion & single visible launch, per-card autoReport/edit/WIP-confirm persistence across unmount, HTTP 404 stale-binding cleanup + working Start, and uppercase HOXI-SUBTASKS background autoStart verified",
    ];
  } finally {
    for (const key of cleanupKeys) {
      clearBoundInlineConvoyPlan(key);
      clearInlineSubtaskCardDraft(key);
    }
    clearSessionLiveStreamedMessages(sessionA);
    clearSessionLiveStreamedMessages(sessionB);
    host.remove();
    window.fetch = originalFetch;
  }
}
