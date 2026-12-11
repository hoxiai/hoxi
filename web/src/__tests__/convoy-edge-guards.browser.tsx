// web/src/__tests__/convoy-edge-guards.browser.tsx
// Browser regression tests covering the 5 follow-up orchestration edge cases:
// 1. In-flight create preserved across A -> B -> A card switches (no duplicate create or stale overwrite).
// 2. normalize-scope HTTP 503 enters restore-failed state with Retry check and preserves legacy binding.
// 3. Truncated (length) and content_filter assistant turns never trigger autoStart.
// 4. Re-opening a historical card after leaving mid-turn & completing a later turn never retroactively starts;
//    turn-end autoStart runs when the owning turn finishes and later card mount only restores state.
// 5. Malformed dependsOn (single string) and duplicate task IDs ("check") block autoStart & unedited Start,
//    preserving the draft without dropping or redirecting dependencies.
import { createSignal } from "solid-js";
import { render } from "solid-js/web";
import MarkdownBlocks from "../components/timeline/MarkdownBlocks";
import { parseMarkdownBlocks } from "../components/timeline/markdown-parser";
import { t } from "../i18n";
import {
  autoStartLiveTurnConvoyPlans,
  bindInlineConvoyPlan,
  clearBoundInlineConvoyPlan,
  clearSessionInterrupted,
  clearSessionLiveStreamedMessages,
  computeLegacySubtaskPlanCardKey,
  computeSubtaskPlanCardKey,
  getBoundInlineConvoyPlanID,
  markLiveStreamedAssistantMessage,
  parseSubtaskPlanBlock,
  setWorkspace,
} from "../store/workspace";
import { assertDeepEqual, assertEqual, assertTrue } from "./test-harness";

async function flush(ticks = 5): Promise<void> {
  for (let i = 0; i < ticks; i++) {
    await new Promise<void>((resolve) => setTimeout(resolve, 12));
  }
}

export async function runBrowserTest(): Promise<string[]> {
  const sessionID = "ses_convoy_edge_guards";
  const realDir = "/tmp/real-edge-project";
  const aliasDir = "/tmp/alias-edge-project";
  const originalFetch = window.fetch;

  const createdRequests: Array<Record<string, unknown>> = [];
  const planStubs = new Map<string, Record<string, unknown>>();
  let normalizeHook: ((body: { directory: string; tasks: Array<{ directory?: string; targetPaths?: string[] }> }) => Promise<Response>) | null = null;
  let createHook: ((body: Record<string, unknown>) => Promise<Response>) | null = null;
  let planCounter = 0;

  const makePlan = (id: string, body: Record<string, unknown>, status = "running") => ({
    id,
    parentSessionID: sessionID,
    title: String(body.title || "Convoy"),
    directory: realDir,
    concurrency: Number(body.concurrency || 1),
    isolated: true,
    status,
    finalizeStatus: status === "succeeded" ? "skipped" : "",
    createdAt: 1000,
    updatedAt: 2000,
    tasks: Array.isArray(body.tasks)
      ? body.tasks.map((task: Record<string, unknown>) => ({ ...task, status }))
      : [],
  });

  window.fetch = async (input, init) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    const method = (init?.method || "GET").toUpperCase();

    if (url.includes("/api/hoxi/orchestration/normalize-scope") && method === "POST") {
      const body = JSON.parse(String(init?.body || "{}")) as {
        directory: string;
        tasks: Array<{ directory?: string; targetPaths?: string[] }>;
      };
      if (normalizeHook) return normalizeHook(body);
      const normalize = (p: string): string => {
        const clean = p.replace(/\\/g, "/").replace(/\/+$/, "");
        if (clean.startsWith(`${aliasDir}/`)) return clean.slice(aliasDir.length + 1);
        if (clean.startsWith(`${realDir}/`)) return clean.slice(realDir.length + 1);
        return clean.replace(/^\.\//, "");
      };
      return Response.json({
        directory: realDir,
        tasks: (body.tasks || []).map((item) => ({
          ...(item.directory ? { directory: normalize(item.directory) } : {}),
          ...(item.targetPaths?.length ? { targetPaths: item.targetPaths.map(normalize) } : {}),
          valid: true,
        })),
      });
    }

    if (url.includes("/api/hoxi/orchestration/plans") && method === "POST") {
      const body = JSON.parse(String(init?.body || "{}")) as Record<string, unknown>;
      createdRequests.push(body);
      if (createHook) return createHook(body);
      planCounter++;
      const plan = makePlan(`plan_edge_${planCounter}`, body);
      planStubs.set(plan.id, plan);
      return Response.json(plan);
    }

    if (url.includes("/api/hoxi/orchestration/plans/") && method === "GET") {
      const id = url.split("/api/hoxi/orchestration/plans/")[1].split("?")[0];
      const stub = planStubs.get(id);
      if (stub) return Response.json(stub);
      return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
    }

    return Response.json([]);
  };

  setWorkspace({
    activeSessionID: sessionID,
    rootDir: realDir,
    sessions: [{ id: sessionID, title: "Main", directory: realDir, time: { created: 1, updated: 1 } }],
  });

  const host = document.createElement("div");
  document.body.append(host);
  const cleanupKeys: string[] = [];

  try {
    // 1. [P1] Switching A -> B -> A while A's create POST is pending keeps Start disabled and issues only 1 POST.
    const blockA = JSON.stringify({
      title: "In-flight Plan A",
      concurrency: 1,
      tasks: [{ id: "alpha", prompt: "Run Alpha" }],
    });
    const blockB = JSON.stringify({
      title: "Other Plan B",
      concurrency: 1,
      tasks: [{ id: "beta", prompt: "Run Beta" }],
    });
    const keyA = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(blockA)!, sessionID, "msg_switch:prt_sw:b0");
    const keyB = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(blockB)!, sessionID, "msg_switch:prt_sw:b0");
    cleanupKeys.push(keyA, keyB);
    clearBoundInlineConvoyPlan(keyA);
    clearBoundInlineConvoyPlan(keyB);

    let resolveCreateA!: (res: Response) => void;
    createHook = (body) =>
      new Promise<Response>((resolve) => {
        resolveCreateA = (res) => resolve(res);
        void body;
      });

    const [activeCode, setActiveCode] = createSignal(blockA);
    const beforeSwitchCreates = createdRequests.length;
    const disposeSwitch = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + activeCode() + "\n```")}
          blockScopeKey="msg_switch:prt_sw"
        />
      ),
      host
    );
    try {
      await flush(3);
      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      const findStartBtn = () =>
        Array.from(host.querySelectorAll("button")).find((btn) =>
          btn.textContent?.includes(startLabel)
        );

      const startBtnA1 = findStartBtn()!;
      assertTrue(Boolean(startBtnA1) && !startBtnA1.disabled, "Plan A Start button initially enabled");
      startBtnA1.click();
      await flush(2);
      assertEqual(createdRequests.length, beforeSwitchCreates + 1, "clicking Start on A sends 1 create request");
      assertTrue(findStartBtn()!.disabled, "Plan A Start button is disabled while create is in flight");

      // Switch to B and back to A while A's POST is still pending
      setActiveCode(blockB);
      await flush(3);
      assertTrue(Boolean(host.textContent?.includes("Other Plan B")), "switched to Plan B");
      assertEqual(findStartBtn()!.disabled, false, "Plan B Start button remains usable while A is in flight");

      setActiveCode(blockA);
      await flush(3);
      assertTrue(Boolean(host.textContent?.includes("In-flight Plan A")), "switched back to Plan A");
      const startBtnA2 = findStartBtn()!;
      assertTrue(startBtnA2.disabled, "Plan A Start button stays disabled after switching B -> A");
      startBtnA2.click();
      await flush(2);
      assertEqual(createdRequests.length, beforeSwitchCreates + 1, "re-clicking on A while in flight sends 0 extra POSTs");

      // Resolve A's single create request and verify A binds cleanly
      const createdPlanA = makePlan("plan_inflight_a", {
        title: "In-flight Plan A",
        concurrency: 1,
        tasks: [{ id: "alpha", prompt: "Run Alpha" }],
      });
      planStubs.set(createdPlanA.id, createdPlanA);
      resolveCreateA(Response.json(createdPlanA));
      await flush(5);
      assertEqual(getBoundInlineConvoyPlanID(keyA), "plan_inflight_a", "Plan A binds to its single created plan");
      assertEqual(Boolean(findStartBtn()), false, "Plan A transitions to live plan view");
    } finally {
      createHook = null;
      disposeSwitch();
      host.innerHTML = "";
    }

    // 2. [P1] normalize-scope returning 503 keeps restore-failed state, offers Retry, preserves legacy binding,
    //         and recovers cleanly once normalize-scope succeeds (0 duplicate creates).
    const sym503Block = JSON.stringify({
      title: "Symlink 503 recovery plan",
      concurrency: 1,
      tasks: [
        {
          id: "task-1",
          prompt: "Update symlinked package",
          directory: `${aliasDir}/client`,
          targetPaths: [`${aliasDir}/client/app.ts`],
        },
      ],
    });
    const parsedSym503 = parseSubtaskPlanBlock(sym503Block)!;
    const sym503LegacyKey = computeLegacySubtaskPlanCardKey(parsedSym503, sessionID);
    const sym503NewKey = computeSubtaskPlanCardKey(parsedSym503, sessionID, "msg_sym503:prt_sym503:b0");
    cleanupKeys.push(sym503LegacyKey, sym503NewKey);
    clearBoundInlineConvoyPlan(sym503NewKey);
    bindInlineConvoyPlan(sym503LegacyKey, "plan_sym_503");
    planStubs.set("plan_sym_503", {
      id: "plan_sym_503",
      parentSessionID: sessionID,
      title: "Symlink 503 recovery plan",
      directory: realDir,
      concurrency: 1,
      isolated: true,
      status: "succeeded",
      finalizeStatus: "skipped",
      createdAt: 1000,
      updatedAt: 2000,
      tasks: [
        {
          id: "task-1",
          prompt: "Update symlinked package",
          directory: "client",
          targetPaths: ["client/app.ts"],
          status: "succeeded",
        },
      ],
    });
    let normAttempts = 0;
    normalizeHook = async (body) => {
      normAttempts++;
      if (normAttempts === 1) {
        return new Response(JSON.stringify({ error: "normalize temporarily unavailable" }), { status: 503 });
      }
      const normalize = (p: string): string => {
        const clean = p.replace(/\\/g, "/").replace(/\/+$/, "");
        if (clean.startsWith(`${aliasDir}/`)) return clean.slice(aliasDir.length + 1);
        if (clean.startsWith(`${realDir}/`)) return clean.slice(realDir.length + 1);
        return clean.replace(/^\.\//, "");
      };
      return Response.json({
        directory: realDir,
        tasks: (body.tasks || []).map((item) => ({
          ...(item.directory ? { directory: normalize(item.directory) } : {}),
          ...(item.targetPaths?.length ? { targetPaths: item.targetPaths.map(normalize) } : {}),
          valid: true,
        })),
      });
    };

    const beforeSym503Creates = createdRequests.length;
    setWorkspace("messagesBySession", sessionID, []);
    const disposeSym503 = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + sym503Block + "\n```")}
          blockScopeKey="msg_sym503:prt_sym503"
        />
      ),
      host
    );
    try {
      await flush(6);
      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      assertEqual(
        Array.from(host.querySelectorAll("button")).some((btn) => btn.textContent?.includes(startLabel)),
        false,
        "normalize-scope 503 must NOT show Start button"
      );
      assertEqual(
        getBoundInlineConvoyPlanID(sym503LegacyKey),
        "plan_sym_503",
        "legacy binding is preserved after normalize-scope 503"
      );
      const retryBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(t("timeline.inlineSubtasksRestoreRetryBtn"))
      )!;
      assertTrue(Boolean(retryBtn), "Retry check button shown after normalize-scope 503");
      retryBtn.click();
      await flush(6);
      assertEqual(normAttempts, 2, "Retry check re-invokes normalize-scope");
      assertEqual(createdRequests.length, beforeSym503Creates, "503 + Retry creates 0 duplicate plans");
      assertEqual(
        getBoundInlineConvoyPlanID(sym503NewKey),
        "plan_sym_503",
        "symlinked legacy plan restores cleanly once normalize-scope recovers"
      );
    } finally {
      normalizeHook = null;
      disposeSym503();
      host.innerHTML = "";
    }

    // 3. [P2] Truncated (finish="length") and content-filtered (finish="content_filter") turns never autoStart.
    for (const badFinish of ["length", "content_filter"] as const) {
      const msgID = `msg_${badFinish}`;
      const block = JSON.stringify({
        title: `Abnormal ${badFinish} plan`,
        autoStart: true,
        concurrency: 1,
        tasks: [{ id: "step-1", prompt: `Should not auto-start on ${badFinish}` }],
      });
      const key = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(block)!, sessionID, `${msgID}:prt_${badFinish}:b0`);
      cleanupKeys.push(key);
      clearBoundInlineConvoyPlan(key);
      clearSessionInterrupted(sessionID);
      clearSessionLiveStreamedMessages(sessionID);
      setWorkspace("messagesBySession", sessionID, [
        {
          info: { id: msgID, sessionID, role: "assistant", time: { created: 1000 } },
          parts: [
            {
              id: `prt_${badFinish}`,
              sessionID,
              messageID: msgID,
              type: "text",
              text: "```hoxi-subtasks\n" + block + "\n```",
            },
          ],
        },
      ]);
      markLiveStreamedAssistantMessage(sessionID, msgID);
      setWorkspace("statusBySession", sessionID, { type: "busy" });

      const beforeBadFinishCreates = createdRequests.length;
      const disposeBadFinish = render(
        () => (
          <MarkdownBlocks
            blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + block + "\n```")}
            blockScopeKey={`${msgID}:prt_${badFinish}`}
          />
        ),
        host
      );
      try {
        await flush(3);
        setWorkspace("messagesBySession", sessionID, [
          {
            info: {
              id: msgID,
              sessionID,
              role: "assistant",
              finish: badFinish,
              time: { created: 1000, completed: 1500 },
            },
            parts: [
              {
                id: `prt_${badFinish}`,
                sessionID,
                messageID: msgID,
                type: "text",
                text: "```hoxi-subtasks\n" + block + "\n```",
              },
            ],
          },
        ]);
        setWorkspace("statusBySession", sessionID, { type: "idle" });
        autoStartLiveTurnConvoyPlans(sessionID);
        await flush(5);
        assertEqual(
          createdRequests.length,
          beforeBadFinishCreates,
          `finish="${badFinish}" must emit 0 create requests`
        );
      } finally {
        disposeBadFinish();
        clearSessionLiveStreamedMessages(sessionID);
        host.innerHTML = "";
      }
    }

    // 4a. [P2] Leaving mid-turn, completing a later turn, and revisiting Turn 1's historical card creates 0 plans.
    const pastTurnBlock = JSON.stringify({
      title: "Past turn plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "step-1", prompt: "Should not retroactively launch from history" }],
    });
    const pastTurnKey = computeSubtaskPlanCardKey(
      parseSubtaskPlanBlock(pastTurnBlock)!,
      sessionID,
      "msg_past_a1:prt_past_a1:b0"
    );
    cleanupKeys.push(pastTurnKey);
    clearBoundInlineConvoyPlan(pastTurnKey);
    clearSessionInterrupted(sessionID);
    clearSessionLiveStreamedMessages(sessionID);
    setWorkspace("messagesBySession", sessionID, [
      {
        info: { id: "msg_past_u1", sessionID, role: "user", time: { created: 900 } },
        parts: [],
      },
      {
        info: { id: "msg_past_a1", sessionID, role: "assistant", time: { created: 1000 } },
        parts: [
          {
            id: "prt_past_a1",
            sessionID,
            messageID: "msg_past_a1",
            type: "text",
            text: "```hoxi-subtasks\n" + pastTurnBlock + "\n```",
          },
        ],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionID, "msg_past_a1");
    setWorkspace("statusBySession", sessionID, { type: "busy" });

    // Mount Turn 1 while streaming, then unmount (leave session) BEFORE Turn 1 ends
    const beforePastCreates = createdRequests.length;
    const disposeTurn1Streaming = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + pastTurnBlock + "\n```")}
          blockScopeKey="msg_past_a1:prt_past_a1"
        />
      ),
      host
    );
    await flush(3);
    disposeTurn1Streaming();
    host.innerHTML = "";

    // Turn 1 ends and Turn 2 also completes without revisiting Turn 1
    setWorkspace("messagesBySession", sessionID, [
      {
        info: { id: "msg_past_u1", sessionID, role: "user", time: { created: 900 } },
        parts: [],
      },
      {
        info: {
          id: "msg_past_a1",
          sessionID,
          role: "assistant",
          finish: "stop",
          time: { created: 1000, completed: 1500 },
        },
        parts: [
          {
            id: "prt_past_a1",
            sessionID,
            messageID: "msg_past_a1",
            type: "text",
            text: "```hoxi-subtasks\n" + pastTurnBlock + "\n```",
          },
        ],
      },
      {
        info: { id: "msg_past_u2", sessionID, role: "user", time: { created: 2000 } },
        parts: [],
      },
      {
        info: {
          id: "msg_past_a2",
          sessionID,
          role: "assistant",
          finish: "stop",
          time: { created: 2100, completed: 2500 },
        },
        parts: [
          {
            id: "prt_past_a2",
            sessionID,
            messageID: "msg_past_a2",
            type: "text",
            text: "All done in turn 2.",
          },
        ],
      },
    ]);
    setWorkspace("statusBySession", sessionID, { type: "idle" });
    await flush(3);
    assertEqual(createdRequests.length, beforePastCreates, "still 0 creates before revisiting Turn 1");

    // Revisit Turn 1 card — mounting a historical card must only display/restore, NEVER launch
    const disposeTurn1History = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + pastTurnBlock + "\n```")}
          blockScopeKey="msg_past_a1:prt_past_a1"
        />
      ),
      host
    );
    try {
      await flush(5);
      assertEqual(
        createdRequests.length,
        beforePastCreates,
        "re-mounting past Turn 1 card after Turn 2 must emit 0 create requests"
      );
    } finally {
      disposeTurn1History();
      clearSessionLiveStreamedMessages(sessionID);
      host.innerHTML = "";
    }

    // 4b. [P2] Turn-end autoStart launches at turn completion even while unmounted, and later mount only restores.
    const bgTurnBlock = JSON.stringify({
      title: "Background turn-end plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "bg-1", prompt: "Run at turn completion" }],
    });
    const bgTurnMarkdown = "Intro paragraph before plan.\n\n```hoxi-subtasks\n" + bgTurnBlock + "\n```";
    const bgTurnKey = computeSubtaskPlanCardKey(
      parseSubtaskPlanBlock(bgTurnBlock)!,
      sessionID,
      "msg_bg_a1:prt_bg_a1:b1"
    );
    cleanupKeys.push(bgTurnKey);
    clearBoundInlineConvoyPlan(bgTurnKey);
    clearSessionInterrupted(sessionID);
    clearSessionLiveStreamedMessages(sessionID);
    setWorkspace("messagesBySession", sessionID, [
      {
        info: {
          id: "msg_bg_a1",
          sessionID,
          role: "assistant",
          finish: "stop",
          time: { created: 3000, completed: 3500 },
        },
        parts: [
          {
            id: "prt_bg_a1",
            sessionID,
            messageID: "msg_bg_a1",
            type: "text",
            text: bgTurnMarkdown,
          },
        ],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionID, "msg_bg_a1");
    setWorkspace("statusBySession", sessionID, { type: "idle" });

    const beforeBgCreates = createdRequests.length;
    autoStartLiveTurnConvoyPlans(sessionID);
    await flush(5);
    assertEqual(
      createdRequests.length,
      beforeBgCreates + 1,
      "turn-end handler launches autoStart plan even when card is unmounted"
    );
    assertTrue(Boolean(getBoundInlineConvoyPlanID(bgTurnKey)), "turn-end launch binds exact scoped cardKey (b1)");

    const disposeBgMount = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks(bgTurnMarkdown)}
          blockScopeKey="msg_bg_a1:prt_bg_a1"
        />
      ),
      host
    );
    try {
      await flush(5);
      assertEqual(
        createdRequests.length,
        beforeBgCreates + 1,
        "later mounting the card only restores and displays the bound plan without creating a second one"
      );
      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      assertEqual(
        Array.from(host.querySelectorAll("button")).some((btn) => btn.textContent?.includes(startLabel)),
        false,
        "restored card displays live plan instead of draft Start button"
      );
    } finally {
      disposeBgMount();
      clearSessionLiveStreamedMessages(sessionID);
      host.innerHTML = "";
    }

    // 5a. [P2] Single-string dependsOn blocks autoStart and unedited Start while preserving draft dependency.
    const strDepBlock = JSON.stringify({
      title: "String dependsOn plan",
      autoStart: true,
      concurrency: 1,
      tasks: [
        { id: "build", prompt: "Build app" },
        { id: "deploy", prompt: "Deploy app", dependsOn: "build" },
      ],
    });
    const parsedStrDep = parseSubtaskPlanBlock(strDepBlock)!;
    assertDeepEqual(parsedStrDep.tasks[1].dependsOn, ["build"], "draft preserves string dependsOn");
    const strDepKey = computeSubtaskPlanCardKey(parsedStrDep, sessionID, "msg_strdep:prt_strdep:b0");
    cleanupKeys.push(strDepKey);
    clearBoundInlineConvoyPlan(strDepKey);
    clearSessionInterrupted(sessionID);
    clearSessionLiveStreamedMessages(sessionID);
    setWorkspace("messagesBySession", sessionID, [
      {
        info: { id: "msg_strdep", sessionID, role: "assistant", time: { created: 4000 } },
        parts: [
          {
            id: "prt_strdep",
            sessionID,
            messageID: "msg_strdep",
            type: "text",
            text: "```hoxi-subtasks\n" + strDepBlock + "\n```",
          },
        ],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionID, "msg_strdep");
    setWorkspace("statusBySession", sessionID, { type: "busy" });

    const beforeStrDepCreates = createdRequests.length;
    const disposeStrDep = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + strDepBlock + "\n```")}
          blockScopeKey="msg_strdep:prt_strdep"
        />
      ),
      host
    );
    try {
      await flush(2);
      setWorkspace("messagesBySession", sessionID, [
        {
          info: {
            id: "msg_strdep",
            sessionID,
            role: "assistant",
            finish: "stop",
            time: { created: 4000, completed: 4500 },
          },
          parts: [
            {
              id: "prt_strdep",
              sessionID,
              messageID: "msg_strdep",
              type: "text",
              text: "```hoxi-subtasks\n" + strDepBlock + "\n```",
            },
          ],
        },
      ]);
      setWorkspace("statusBySession", sessionID, { type: "idle" });
      autoStartLiveTurnConvoyPlans(sessionID);
      await flush(5);
      assertEqual(createdRequests.length, beforeStrDepCreates, "single-string dependsOn blocks autoStart");
      assertTrue(
        Boolean(host.textContent?.includes(t("timeline.convoyInvalidDependencies", { id: "deploy" }))),
        "card shows invalid dependency format error"
      );
      const startBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(t("timeline.inlineSubtasksStartBtn", { count: 2 }))
      )!;
      startBtn.click();
      await flush(3);
      assertEqual(createdRequests.length, beforeStrDepCreates, "unedited Start still blocks malformed dependsOn");
    } finally {
      disposeStrDep();
      clearSessionLiveStreamedMessages(sessionID);
      host.innerHTML = "";
    }

    // 5b. [P2] Duplicate task IDs ("check") block autoStart & Start without renaming to "check-2".
    const dupTaskBlock = JSON.stringify({
      title: "Duplicate check plan",
      autoStart: true,
      concurrency: 1,
      tasks: [
        { id: "check", prompt: "Run lint" },
        { id: "check", prompt: "Run tests" },
        { id: "deploy", prompt: "Deploy", dependsOn: ["check"] },
      ],
    });
    const parsedDupTask = parseSubtaskPlanBlock(dupTaskBlock)!;
    const dupTaskKey = computeSubtaskPlanCardKey(parsedDupTask, sessionID, "msg_duptask:prt_duptask:b0");
    cleanupKeys.push(dupTaskKey);
    clearBoundInlineConvoyPlan(dupTaskKey);
    clearSessionInterrupted(sessionID);
    clearSessionLiveStreamedMessages(sessionID);
    setWorkspace("messagesBySession", sessionID, [
      {
        info: { id: "msg_duptask", sessionID, role: "assistant", time: { created: 5000 } },
        parts: [
          {
            id: "prt_duptask",
            sessionID,
            messageID: "msg_duptask",
            type: "text",
            text: "```hoxi-subtasks\n" + dupTaskBlock + "\n```",
          },
        ],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionID, "msg_duptask");
    setWorkspace("statusBySession", sessionID, { type: "busy" });

    const beforeDupTaskCreates = createdRequests.length;
    const disposeDupTask = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + dupTaskBlock + "\n```")}
          blockScopeKey="msg_duptask:prt_duptask"
        />
      ),
      host
    );
    try {
      await flush(2);
      setWorkspace("messagesBySession", sessionID, [
        {
          info: {
            id: "msg_duptask",
            sessionID,
            role: "assistant",
            finish: "stop",
            time: { created: 5000, completed: 5500 },
          },
          parts: [
            {
              id: "prt_duptask",
              sessionID,
              messageID: "msg_duptask",
              type: "text",
              text: "```hoxi-subtasks\n" + dupTaskBlock + "\n```",
            },
          ],
        },
      ]);
      setWorkspace("statusBySession", sessionID, { type: "idle" });
      autoStartLiveTurnConvoyPlans(sessionID);
      await flush(5);
      assertEqual(createdRequests.length, beforeDupTaskCreates, "duplicate task IDs block autoStart");
      assertTrue(
        Boolean(host.textContent?.includes(t("timeline.convoyDuplicateTaskID", { id: "check" }))),
        "card displays explicit duplicate task ID error"
      );
      assertEqual(
        Boolean(host.textContent?.includes("check-2")),
        false,
        "draft must NOT silently rename duplicate task ID to check-2"
      );
      const startBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(t("timeline.inlineSubtasksStartBtn", { count: 3 }))
      )!;
      startBtn.click();
      await flush(3);
      assertEqual(createdRequests.length, beforeDupTaskCreates, "clicking Start still rejects duplicate task IDs");
    } finally {
      disposeDupTask();
      clearSessionLiveStreamedMessages(sessionID);
      host.innerHTML = "";
    }

    return [
      "In-flight A->B->A create deduplication, normalize-scope 503 restore-failed+Retry, length/content_filter autoStart blocking, historical past-turn mount blocking + turn-end autoStart, and malformed dependsOn/duplicate ID draft preservation verified",
    ];
  } finally {
    for (const key of cleanupKeys) clearBoundInlineConvoyPlan(key);
    host.remove();
    window.fetch = originalFetch;
  }
}
