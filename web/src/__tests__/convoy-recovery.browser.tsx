import { render } from "solid-js/web";
import ConvoyModal from "../components/orchestration/ConvoyModal";
import MarkdownBlocks from "../components/timeline/MarkdownBlocks";
import ThoughtBox from "../components/timeline/ThoughtBox";
import { parseMarkdownBlocks } from "../components/timeline/markdown-parser";
import { t } from "../i18n";
import {
  bindInlineConvoyPlan,
  clearBoundInlineConvoyPlan,
  computeLegacySubtaskPlanCardKey,
  computeSubtaskPlanCardKey,
  forgetSessionHistory,
  getBoundInlineConvoyPlanID,
  noteSessionHistoryTail,
  parseSubtaskPlanBlock,
  setWorkspace,
} from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";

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
  const sessionID = "ses_convoy_recovery_browser";
  const directory = "/repo-convoy-recovery";
  const originalFetch = window.fetch;
  const createdRequests: Array<Record<string, unknown>> = [];
  const planLookupHooks = new Map<string, () => Promise<Response>>();
  const planStubs = new Map<string, Record<string, unknown>>();
  let planCounter = 0;

  window.fetch = async (input, init) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    if (url.includes("/api/hoxi/orchestration/normalize-scope") && init?.method === "POST") {
      const body = JSON.parse(String(init.body || "{}")) as {
        directory: string;
        tasks: Array<{ directory?: string; targetPaths?: string[] }>;
      };
      const normalize = (p: string): string => {
        const clean = p.replace(/\\/g, "/").replace(/\/+$/, "").replace(/^\.\//, "");
        if (clean.startsWith(`${directory}/`)) return clean.slice(directory.length + 1);
        return clean;
      };
      return Response.json({
        directory,
        tasks: (body.tasks || []).map((item) => ({
          ...(item.directory ? { directory: normalize(item.directory) } : {}),
          ...(item.targetPaths?.length ? { targetPaths: item.targetPaths.map(normalize) } : {}),
          valid: true,
        })),
      });
    }
    if (url.includes("/api/hoxi/orchestration/plans") && init?.method === "POST") {
      const body = JSON.parse(String(init.body || "{}")) as Record<string, unknown>;
      createdRequests.push(body);
      planCounter++;
      const reqTasks = Array.isArray(body.tasks) ? body.tasks : [];
      return Response.json({
        id: `plan_rec_${planCounter}`,
        parentSessionID: body.parentSessionID || sessionID,
        title: String(body.title || "Convoy"),
        directory,
        concurrency: Number(body.concurrency || 1),
        isolated: true,
        status: "succeeded",
        finalizeStatus: "skipped",
        createdAt: 1000,
        updatedAt: 2000,
        tasks: reqTasks.map((item: Record<string, unknown>) => ({ ...item, status: "succeeded" })),
      });
    }
    if (url.includes("/api/hoxi/orchestration/plans/")) {
      const id = url.split("/api/hoxi/orchestration/plans/")[1].split("?")[0];
      const hook = planLookupHooks.get(id);
      if (hook) return hook();
      const stub = planStubs.get(id);
      if (stub) return Response.json(stub);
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
    // 1. Expanding a streaming ThoughtBox with a hoxi-subtasks autoStart block stays read-only and never creates a plan.
    const thoughtPlanBlock = JSON.stringify({
      title: "Thought-only plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "task-1", prompt: "Should never run from thinking" }],
    });
    setWorkspace("statusBySession", sessionID, { type: "busy" });
    const beforeThoughtCreates = createdRequests.length;
    const disposeThought = render(
      () => (
        <ThoughtBox
          part={{
            id: "prt_thought_plan",
            sessionID,
            messageID: "msg_thought_plan",
            type: "reasoning",
            text: "Planning\n```hoxi-subtasks\n" + thoughtPlanBlock + "\n```",
            time: { start: 1000 },
          }}
        />
      ),
      host
    );
    try {
      await flush(3);
      host.querySelector<HTMLButtonElement>("button")!.click();
      await flush(3);
      setWorkspace("statusBySession", sessionID, { type: "idle" });
      await flush(5);
      assertEqual(createdRequests.length, beforeThoughtCreates, "expanding ThoughtBox must never auto-start a plan");
      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      assertEqual(
        Array.from(host.querySelectorAll("button")).some((btn) => btn.textContent?.includes(startLabel)),
        false,
        "ThoughtBox renders hoxi-subtasks as read-only code without a Start button"
      );
    } finally {
      disposeThought();
      host.innerHTML = "";
    }

    // 2. Delayed plan restore disables Start until resolved so user cannot create a duplicate plan or be overwritten.
    const delayedBlock = JSON.stringify({
      title: "Delayed restore plan",
      concurrency: 1,
      tasks: [{ id: "task-1", prompt: "Wait for delayed restore" }],
    });
    const parsedDelayed = parseSubtaskPlanBlock(delayedBlock)!;
    const delayedKey = computeSubtaskPlanCardKey(parsedDelayed, sessionID, "msg_delay:prt_delay:b0");
    cleanupKeys.push(delayedKey);
    bindInlineConvoyPlan(delayedKey, "plan_delayed_restore");
    let resolveDelayed!: (res: Response) => void;
    planLookupHooks.set(
      "plan_delayed_restore",
      () =>
        new Promise<Response>((resolve) => {
          resolveDelayed = resolve;
        })
    );
    const beforeDelayedCreates = createdRequests.length;
    const disposeDelayed = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + delayedBlock + "\n```")}
          blockScopeKey="msg_delay:prt_delay"
        />
      ),
      host
    );
    try {
      await flush(3);
      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      const startBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(startLabel)
      )!;
      assertTrue(startBtn.disabled, "Start button must be disabled while restoring bound plan");
      startBtn.click();
      await flush(3);
      assertEqual(createdRequests.length, beforeDelayedCreates, "disabled Start during restore creates 0 duplicates");
      resolveDelayed(
        Response.json({
          id: "plan_delayed_restore",
          parentSessionID: sessionID,
          title: "Delayed restore plan",
          directory,
          concurrency: 1,
          isolated: true,
          status: "succeeded",
          finalizeStatus: "skipped",
          createdAt: 1000,
          updatedAt: 2000,
          tasks: [{ id: "task-1", prompt: "Wait for delayed restore", status: "succeeded" }],
        })
      );
      await flush(5);
      assertEqual(
        Array.from(host.querySelectorAll("button")).some((btn) => btn.textContent?.includes(startLabel)),
        false,
        "card transitions to restored plan once delayed query resolves"
      );
    } finally {
      planLookupHooks.delete("plan_delayed_restore");
      disposeDelayed();
      host.innerHTML = "";
    }

    // 3. Paged long session defers legacy migration until full history loads so newer card cannot steal older card's plan.
    const sharedPrefix = "Shared 48-char prefix for two distinct subtasks!!";
    const olderPagedBlock = JSON.stringify({
      title: "Paged legacy plan",
      concurrency: 1,
      tasks: [{ id: "task-1", prompt: `${sharedPrefix} target older module A` }],
    });
    const newerPagedBlock = JSON.stringify({
      title: "Paged legacy plan",
      concurrency: 1,
      tasks: [{ id: "task-1", prompt: `${sharedPrefix} target newer module B` }],
    });
    const parsedOlderPaged = parseSubtaskPlanBlock(olderPagedBlock)!;
    const parsedNewerPaged = parseSubtaskPlanBlock(newerPagedBlock)!;
    const pagedLegacyKey = computeLegacySubtaskPlanCardKey(parsedOlderPaged, sessionID);
    const olderPagedKey = computeSubtaskPlanCardKey(parsedOlderPaged, sessionID, "msg_p1:prt_p1:b0");
    const newerPagedKey = computeSubtaskPlanCardKey(parsedNewerPaged, sessionID, "msg_p2:prt_p2:b0");
    cleanupKeys.push(pagedLegacyKey, olderPagedKey, newerPagedKey);
    clearBoundInlineConvoyPlan(olderPagedKey);
    clearBoundInlineConvoyPlan(newerPagedKey);
    bindInlineConvoyPlan(pagedLegacyKey, "plan_paged_older");
    planStubs.set("plan_paged_older", {
      id: "plan_paged_older",
      parentSessionID: sessionID,
      title: "Paged legacy plan",
      directory,
      concurrency: 1,
      isolated: true,
      status: "succeeded",
      finalizeStatus: "skipped",
      createdAt: 1000,
      updatedAt: 2000,
      tasks: [{ id: "task-1", prompt: `${sharedPrefix} target older module A`, status: "succeeded" }],
    });
    setWorkspace("messagesBySession", sessionID, [
      {
        info: { id: "msg_p2", sessionID, role: "assistant", time: { created: 200, completed: 201 } },
        parts: [
          {
            id: "prt_p2",
            sessionID,
            messageID: "msg_p2",
            type: "text",
            text: "```hoxi-subtasks\n" + newerPagedBlock + "\n```",
          },
        ],
      },
    ]);
    noteSessionHistoryTail(sessionID, 200, 200, 0);
    const disposePaged = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + newerPagedBlock + "\n```")}
          blockScopeKey="msg_p2:prt_p2"
        />
      ),
      host
    );
    try {
      await flush(5);
      assertEqual(
        getBoundInlineConvoyPlanID(newerPagedKey),
        undefined,
        "newer card must not steal legacy binding while older history is unloaded"
      );
      assertEqual(
        getBoundInlineConvoyPlanID(pagedLegacyKey),
        "plan_paged_older",
        "legacy binding stays intact while older history is unloaded"
      );
    } finally {
      disposePaged();
      host.innerHTML = "";
    }

    setWorkspace("messagesBySession", sessionID, [
      {
        info: { id: "msg_p1", sessionID, role: "assistant", time: { created: 100, completed: 101 } },
        parts: [
          {
            id: "prt_p1",
            sessionID,
            messageID: "msg_p1",
            type: "text",
            text: "```hoxi-subtasks\n" + olderPagedBlock + "\n```",
          },
        ],
      },
      {
        info: { id: "msg_p2", sessionID, role: "assistant", time: { created: 200, completed: 201 } },
        parts: [
          {
            id: "prt_p2",
            sessionID,
            messageID: "msg_p2",
            type: "text",
            text: "```hoxi-subtasks\n" + newerPagedBlock + "\n```",
          },
        ],
      },
    ]);
    forgetSessionHistory(sessionID);
    const disposePagedFull = render(
      () => (
        <div>
          <MarkdownBlocks
            blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + olderPagedBlock + "\n```")}
            blockScopeKey="msg_p1:prt_p1"
          />
          <MarkdownBlocks
            blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + newerPagedBlock + "\n```")}
            blockScopeKey="msg_p2:prt_p2"
          />
        </div>
      ),
      host
    );
    try {
      await flush(6);
      assertEqual(
        getBoundInlineConvoyPlanID(olderPagedKey),
        "plan_paged_older",
        "older card recovers legacy binding once full history is loaded"
      );
      assertEqual(getBoundInlineConvoyPlanID(newerPagedKey), undefined, "newer card stays unbound");
    } finally {
      planStubs.delete("plan_paged_older");
      setWorkspace("messagesBySession", sessionID, []);
      disposePagedFull();
      host.innerHTML = "";
    }

    // 4. Equivalent path spelling (./client/ vs client) restores legacy binding cleanly.
    const relSpellBlock = JSON.stringify({
      title: "Equivalent scope path",
      concurrency: 1,
      tasks: [{ id: "task-1", prompt: "Update client", directory: "./client/", targetPaths: ["./client/README.md"] }],
    });
    const parsedRelSpell = parseSubtaskPlanBlock(relSpellBlock)!;
    const relSpellLegacyKey = computeLegacySubtaskPlanCardKey(parsedRelSpell, sessionID);
    const relSpellNewKey = computeSubtaskPlanCardKey(parsedRelSpell, sessionID, "msg_rel:prt_rel:b0");
    cleanupKeys.push(relSpellLegacyKey, relSpellNewKey);
    clearBoundInlineConvoyPlan(relSpellNewKey);
    bindInlineConvoyPlan(relSpellLegacyKey, "plan_rel_spell");
    planStubs.set("plan_rel_spell", {
      id: "plan_rel_spell",
      parentSessionID: sessionID,
      title: "Equivalent scope path",
      directory,
      concurrency: 1,
      isolated: true,
      status: "succeeded",
      finalizeStatus: "skipped",
      createdAt: 1000,
      updatedAt: 2000,
      tasks: [{ id: "task-1", prompt: "Update client", directory: "client", targetPaths: ["client/README.md"], status: "succeeded" }],
    });
    const disposeRelSpell = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + relSpellBlock + "\n```")}
          blockScopeKey="msg_rel:prt_rel"
        />
      ),
      host
    );
    try {
      await flush(6);
      assertEqual(
        getBoundInlineConvoyPlanID(relSpellNewKey),
        "plan_rel_spell",
        "./client/ legacy card restores cleanly against server-normalized client directory"
      );
    } finally {
      planStubs.delete("plan_rel_spell");
      disposeRelSpell();
      host.innerHTML = "";
    }

    // 5. ConvoyModal rejects self-dependency explicitly and keeps draft intact for correction.
    const disposeSelfDepModal = render(
      () => <ConvoyModal open={true} directory={directory} onClose={() => {}} />,
      host
    );
    try {
      await flush();
      const idInput = host.querySelector<HTMLInputElement>(`input[placeholder="${t("timeline.convoyTaskID")}"]`)!;
      const depInput = host.querySelector<HTMLInputElement>(`input[placeholder="${t("timeline.convoyDependsPlaceholder")}"]`)!;
      const promptInput = host.querySelector<HTMLTextAreaElement>(`textarea[placeholder="${t("timeline.convoyTaskPlaceholder")}"]`)!;
      setInputValue(idInput, "abc");
      setInputValue(depInput, "abc");
      setInputValue(promptInput, "Run self-dependent task");
      const beforeSelfDepCreates = createdRequests.length;
      Array.from(host.querySelectorAll("button"))
        .find((btn) => btn.textContent?.includes(t("timeline.convoyStart")))!
        .click();
      await flush();
      assertEqual(createdRequests.length, beforeSelfDepCreates, "self-dependency must not submit");
      assertTrue(
        Boolean(host.textContent?.includes(t("timeline.convoySelfDependency", { id: "abc" }))),
        "ConvoyModal surfaces explicit self-dependency error"
      );
      assertEqual(depInput.value, "abc", "draft remains intact for user correction");
    } finally {
      disposeSelfDepModal();
      host.innerHTML = "";
    }

    return [
      "ThoughtBox read-only isolation, delayed-restore locking, paged-history migration deferral, equivalent path normalization, and self-dependency rejection verified",
    ];
  } finally {
    for (const key of cleanupKeys) clearBoundInlineConvoyPlan(key);
    host.remove();
    window.fetch = originalFetch;
  }
}
