import { reconcile, unwrap } from "solid-js/store";
import { setWorkspace, workspace, type MessageTurn } from "../store/workspace";
import {
  beginSessionTranscriptRead,
  COLD_TRANSCRIPT_IDLE_MS,
  estimateTranscriptBytes,
  evictCachedSessionTurns,
  evictSessionTranscriptsNow,
  hydratedSessionIDs,
  persistCachedSessionTurns,
  readCachedSessionTurns,
  touchSessionTranscript,
  trimSessionTranscripts,
} from "../store/session-transcripts";
import {
  getFullToolOutput,
  normalizeMessagePartInPlace,
} from "../store/message-lookup";
import { hoxiAPI } from "../services/api";
import { cancelScheduledWorktreeStatus } from "../store/session-diffs";
import { assertEqual, assertTrue, describe, it } from "./test-harness";
import { refreshSettledSessionMessages, resyncResidentTranscripts } from "../store/workspace-sessions";
import { isReducedRendering, isRendererMemoryHigh, watchRendererMemory } from "../store/renderer-memory";

function turn(id: string, chars = 20): MessageTurn {
  return { info: { id: `msg_${id}`, sessionID: id, role: "assistant", time: { created: 1 } },
    parts: [{ id: `prt_${id}`, sessionID: id, messageID: `msg_${id}`, type: "text", text: "x".repeat(chars) }] };
}

function fixture(run: () => void): void {
  const saved = structuredClone(unwrap(workspace));
  setWorkspace(reconcile({ ...saved, activeSessionID: null, sessions: [], messagesBySession: {}, statusBySession: {},
    loadingMessagesBySession: {}, queuedPromptsBySession: {}, pendingPermissions: [], pendingQuestions: [] }));
  try { run(); } finally {
    hydratedSessionIDs.clear();
    setWorkspace(reconcile(saved));
  }
}

describe("Resident session transcript budget", () => {
  it("trims idle data on renderer pressure without interrupting live work or discarding snapshots", () => fixture(() => {
    const events = new EventTarget();
    const notify = (detail: unknown) => events.dispatchEvent(new CustomEvent("hoxi:renderer-memory", { detail }));
    const stop = watchRendererMemory(events);
    const endRead = beginSessionTranscriptRead("reading");
    const protectedIDs = ["active", "child", "busy", "retry", "reading", "approval", "question", "unsent", "steering"];
    for (const id of [...protectedIDs, "idle"]) setWorkspace("messagesBySession", id, [turn(id)]);
    setWorkspace("messagesBySession", "unsent", 0, "info", "id", "optimistic_1");
    setWorkspace("activeSessionID", "active");
    setWorkspace("pendingSteerBySession", "steering", ["msg_steer"]);
    setWorkspace("sessions", [{ id: "child", parentID: "active", title: "child", time: { created: 1, updated: 1 } }]);
    setWorkspace("statusBySession", "busy", { type: "busy" });
    setWorkspace("statusBySession", "retry", { type: "retry", attempt: 1, message: "", next: 1 });
    setWorkspace("pendingPermissions", [{ id: "per_1", sessionID: "approval", permission: "edit", patterns: [], metadata: {}, always: [] }]);
    setWorkspace("pendingQuestions", [{ id: "q1", sessionID: "question", questions: [] }]);
    setWorkspace("diffsBySession", { orphan: [], busy: [] });
    setWorkspace("worktreeDiffsBySession", { orphan: [], __root__: [] });
    persistCachedSessionTurns("idle", [turn("idle")]);
    try {
      notify("1");
      assertTrue(!!workspace.messagesBySession.idle && !isReducedRendering());
      notify(1);
      assertTrue(isReducedRendering() && !isRendererMemoryHigh());
      assertEqual(workspace.messagesBySession.idle, undefined);
      assertEqual(workspace.diffsBySession.orphan, undefined);
      assertEqual(workspace.worktreeDiffsBySession.orphan, undefined);
      assertTrue(!!workspace.diffsBySession.busy && !!workspace.worktreeDiffsBySession.__root__);
      assertTrue(!!readCachedSessionTurns("idle")?.length);
      for (const id of protectedIDs) assertTrue(!!workspace.messagesBySession[id], id);
      notify(2);
      assertTrue(isRendererMemoryHigh());
      notify(0);
      assertTrue(!isReducedRendering());
      stop();
      notify(2);
      assertTrue(!isReducedRendering());
    } finally {
      stop();
      endRead();
      evictCachedSessionTurns(["idle"]);
    }
  }));

  it("shares the pending history read for both completion events of the same turn", async () => {
    const saved = structuredClone(unwrap(workspace));
    const originalAPI = { ...hoxiAPI };
    const sid = "ses_settled_refresh";
    const initial = turn(sid);
    initial.info.time.completed = 10;
    let calls = 0;
    let release!: (turns: MessageTurn[]) => void;
    hoxiAPI.getMessages = () => {
      calls++;
      return new Promise((resolve) => { release = resolve; });
    };
    hoxiAPI.getSessionDiff = async () => [];
    try {
      setWorkspace("messagesBySession", sid, [initial]);
      const first = refreshSettledSessionMessages(sid);
      const second = refreshSettledSessionMessages(sid);
      assertEqual(first, second);
      assertEqual(calls, 1);
      release([initial]);
      await first;
      const next = refreshSettledSessionMessages(sid);
      assertEqual(calls, 2);
      release([initial]);
      await next;
    } finally {
      release?.([initial]);
      cancelScheduledWorktreeStatus(sid);
      hydratedSessionIDs.delete(sid);
      evictCachedSessionTurns([sid]);
      Object.assign(hoxiAPI, originalAPI);
      setWorkspace(reconcile(saved));
    }
  });

  it("keeps usable recent snapshots when one session exceeds the storage budget", async () => {
    const storageDescriptor = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
    let raw = "";
    Object.defineProperty(globalThis, "localStorage", { configurable: true, value: {
      getItem: () => null,
      setItem: (_key: string, value: string) => { raw = value; },
    } });
    const recent = 'ses_cached_"recent';
    const huge = "ses_cached_huge";
    const oversized = turn(huge);
    oversized.parts = [{
      id: "prt_oversized", sessionID: huge, messageID: oversized.info.id, type: "tool",
      callID: "write", tool: "write", state: {
        status: "completed", input: { content: "x".repeat(600_000) }, output: "ok", metadata: {},
        time: { start: 1, end: 2 }, title: "Write",
      },
    }];
    try {
      persistCachedSessionTurns(recent, [turn(recent)]);
      persistCachedSessionTurns(huge, [oversized]);
      await new Promise((resolve) => setTimeout(resolve, 375));
      assertTrue(raw.length <= 600_000);
      const stored = JSON.parse(raw);
      assertTrue(stored.order.includes(recent));
      assertEqual(stored.entries[recent][0].info.sessionID, recent);
      assertEqual(stored.entries[huge], undefined);
    } finally {
      evictCachedSessionTurns([recent, huge]);
      if (storageDescriptor) Object.defineProperty(globalThis, "localStorage", storageDescriptor);
      else Reflect.deleteProperty(globalThis, "localStorage");
    }
  });

  it("recovers busy transcripts after overflow with bounded, directory-scoped snapshot reads", async () => {
    const saved = structuredClone(unwrap(workspace));
    const getMessages = hoxiAPI.getMessages;
    const ids = Array.from({ length: 8 }, (_, i) => `recover_${i}`);
    let active = 0;
    let peak = 0;
    let calls = 0;
    setWorkspace(reconcile({ ...saved, rootDir: "/repo", activeSessionID: ids[0],
      sessions: ids.map((id) => ({ id, title: id, directory: `/repo/${id}`, time: { created: 1, updated: 1 } })),
      worktreeBySession: {}, messagesBySession: Object.fromEntries(ids.map((id) => [id, [turn(id, 2)]])),
      statusBySession: Object.fromEntries(ids.map((id) => [id, { type: "busy" }])) }));
    hoxiAPI.getMessages = async (id, directory) => {
      assertEqual(directory, `/repo/${id}`);
      calls++;
      active++;
      peak = Math.max(peak, active);
      await Promise.resolve();
      active--;
      return [turn(id, 20)];
    };
    try {
      await resyncResidentTranscripts();
      assertEqual(calls, ids.length);
      assertTrue(peak <= 4, "snapshot recovery must not launch an unbounded request burst");
      for (const id of ids) assertEqual((workspace.messagesBySession[id][0].parts[0] as { text: string }).text.length, 20);
    } finally {
      hoxiAPI.getMessages = getMessages;
      for (const id of ids) hydratedSessionIDs.delete(id);
      setWorkspace(reconcile(saved));
    }
  });
  it("evicts the least recently used idle body without removing metadata or drafts", () => fixture(() => {
    setWorkspace("sessions", ["old", "recent", "active"].map((id) => ({ id, title: id, time: { created: 1, updated: 1 } })));
    for (const id of ["old", "recent", "active"]) {
      setWorkspace("messagesBySession", id, [turn(id)]);
      hydratedSessionIDs.add(id);
      touchSessionTranscript(id);
    }
    setWorkspace("activeSessionID", "active");
    assertEqual(trimSessionTranscripts(2).join(), "old");
    assertEqual(workspace.messagesBySession.old, undefined);
    assertTrue(!hydratedSessionIDs.has("old"));
    assertEqual(workspace.sessions.length, 3);
    assertEqual(workspace.messagesBySession.active.length, 1);
  }));

  it("protects busy sessions, active subagents and pending reads while enforcing the byte budget", () => fixture(() => {
    setWorkspace("messagesBySession", { idle: [turn("idle", 4096)], busy: [turn("busy")], child: [turn("child")], reading: [turn("reading")] });
    setWorkspace("sessions", [{ id: "child", parentID: "parent", title: "child", time: { created: 1, updated: 1 } }]);
    setWorkspace("activeSessionID", "parent");
    setWorkspace("statusBySession", "busy", { type: "busy" });
    const finish = beginSessionTranscriptRead("reading");
    try {
      assertEqual(trimSessionTranscripts(0, 0).join(), "idle");
      assertTrue(workspace.messagesBySession.busy !== undefined);
      assertTrue(workspace.messagesBySession.child !== undefined);
      assertTrue(workspace.messagesBySession.reading !== undefined);
    } finally { finish(); }
    assertEqual(trimSessionTranscripts(0, 0).join(), "reading");
  }));

  it("bounds cached full tool outputs by total bytes and evicts them with their session transcript", () => fixture(() => {
    for (let i = 0; i < 8; i++) {
      const part: any = {
        id: `prt_bounded_${i}`,
        sessionID: "ses_tool_burst",
        messageID: "msg_tool_burst",
        type: "tool",
        callID: `call_${i}`,
        tool: "bash",
        state: {
          status: "completed",
          input: { command: "cat big.log" },
          output: "X".repeat(512 * 1024),
          metadata: {},
          time: { start: 1, end: 2 },
          title: "cat big.log",
        },
      };
      normalizeMessagePartInPlace(part);
    }
    assertEqual(getFullToolOutput("prt_bounded_0"), undefined);
    assertTrue(!!getFullToolOutput("prt_bounded_7"));

    const toolTurn: MessageTurn = {
      info: { id: "msg_tool_burst", sessionID: "ses_tool_burst", role: "assistant", time: { created: 1 } },
      parts: [{ id: "prt_bounded_7", sessionID: "ses_tool_burst", messageID: "msg_tool_burst", type: "text", text: "done" }],
    };
    assertTrue(estimateTranscriptBytes([toolTurn], "ses_tool_burst") > 512 * 1024 * 2);

    setWorkspace("sessions", [
      { id: "ses_tool_burst", title: "burst", time: { created: 1, updated: 1 } },
      { id: "active", title: "active", time: { created: 1, updated: 2 } },
    ]);
    setWorkspace("messagesBySession", {
      ses_tool_burst: [toolTurn],
      active: [turn("active")],
    });
    setWorkspace("activeSessionID", "active");
    assertEqual(trimSessionTranscripts(1).join(), "ses_tool_burst");
    assertEqual(getFullToolOutput("prt_bounded_7"), undefined);
  }));

  it("cold-evicts idle resident transcripts and stale turn snapshots after 24 hours even below the LRU cap", () => fixture(() => {
    const now = 1_800_000_000_000;
    const oldTime = now - COLD_TRANSCRIPT_IDLE_MS - 60_000;
    const recentTime = now - 60_000;
    setWorkspace("sessions", [
      { id: "cold", title: "cold", time: { created: oldTime, updated: oldTime } },
      { id: "fresh", title: "fresh", time: { created: recentTime, updated: recentTime } },
      { id: "active", title: "active", time: { created: oldTime, updated: oldTime } },
    ]);
    setWorkspace("messagesBySession", {
      cold: [turn("cold")],
      fresh: [turn("fresh")],
      active: [turn("active")],
    });
    setWorkspace("activeSessionID", "active");
    touchSessionTranscript("cold", oldTime);
    touchSessionTranscript("fresh", recentTime);
    touchSessionTranscript("active", oldTime);
    persistCachedSessionTurns("cold", [turn("cold")], oldTime);
    persistCachedSessionTurns("cold_only_snap", [turn("cold_only_snap")], oldTime);
    persistCachedSessionTurns("fresh", [turn("fresh")], recentTime);
    try {
      const evicted = trimSessionTranscripts(12, 32 * 1024 * 1024, COLD_TRANSCRIPT_IDLE_MS, now);
      assertEqual(evicted.join(), "cold");
      assertEqual(workspace.messagesBySession.cold, undefined);
      assertTrue(workspace.messagesBySession.fresh !== undefined);
      assertTrue(workspace.messagesBySession.active !== undefined);
      assertEqual(readCachedSessionTurns("cold", COLD_TRANSCRIPT_IDLE_MS, now), undefined);
      assertEqual(readCachedSessionTurns("cold_only_snap", COLD_TRANSCRIPT_IDLE_MS, now), undefined);
      assertTrue(readCachedSessionTurns("fresh", COLD_TRANSCRIPT_IDLE_MS, now) !== undefined);
    } finally {
      evictCachedSessionTurns(["cold", "cold_only_snap", "fresh"]);
    }
  }));

  it("evictSessionTranscriptsNow drops unprotected resident bodies and snapshots while protecting active/busy sessions", () => fixture(() => {
    const now = Date.now();
    setWorkspace("sessions", [
      { id: "arch", title: "arch", time: { created: now, updated: now } },
      { id: "active", title: "active", time: { created: now, updated: now } },
      { id: "busy", title: "busy", time: { created: now, updated: now } },
    ]);
    setWorkspace("messagesBySession", {
      arch: [turn("arch")],
      active: [turn("active")],
      busy: [turn("busy")],
    });
    setWorkspace("activeSessionID", "active");
    setWorkspace("statusBySession", "busy", { type: "busy" });
    persistCachedSessionTurns("arch", [turn("arch")], now);
    persistCachedSessionTurns("active", [turn("active")], now);
    try {
      const evicted = evictSessionTranscriptsNow(["arch", "active", "busy"]);
      assertEqual(evicted.join(), "arch");
      assertEqual(workspace.messagesBySession.arch, undefined);
      assertTrue(workspace.messagesBySession.active !== undefined);
      assertTrue(workspace.messagesBySession.busy !== undefined);
      assertEqual(readCachedSessionTurns("arch", COLD_TRANSCRIPT_IDLE_MS, now), undefined);
      assertTrue(readCachedSessionTurns("active", COLD_TRANSCRIPT_IDLE_MS, now) !== undefined);
    } finally {
      evictCachedSessionTurns(["arch", "active", "busy"]);
    }
  }));

  it("protects child subagent transcripts referenced via subagentSessionID on pending permissions and questions", () => fixture(() => {
    const now = Date.now();
    setWorkspace("sessions", [
      { id: "root", title: "root", time: { created: now, updated: now } },
      { id: "sub_perm", parentID: "root", title: "sub_perm", time: { created: now, updated: now } },
      { id: "sub_q", parentID: "root", title: "sub_q", time: { created: now, updated: now } },
      { id: "idle_other", title: "idle_other", time: { created: now, updated: now } },
    ]);
    setWorkspace("messagesBySession", {
      root: [turn("root")],
      sub_perm: [turn("sub_perm")],
      sub_q: [turn("sub_q")],
      idle_other: [turn("idle_other")],
    });
    setWorkspace("pendingPermissions", [{
      id: "per_sub",
      sessionID: "root",
      subagentSessionID: "sub_perm",
      permission: "bash",
      patterns: ["rm -rf tmp"],
      metadata: { subagentSessionID: "sub_perm" },
      always: [],
    }]);
    setWorkspace("pendingQuestions", [{
      id: "que_sub",
      sessionID: "root",
      subagentSessionID: "sub_q",
      questions: [{ question: "Proceed?", header: "Confirm", options: [] }],
    }]);
    const evicted = evictSessionTranscriptsNow(["sub_perm", "sub_q", "idle_other"]);
    assertEqual(evicted.join(), "idle_other");
    assertTrue(workspace.messagesBySession.sub_perm !== undefined);
    assertTrue(workspace.messagesBySession.sub_q !== undefined);
  }));

  it("compacts settled older parts inside long protected sessions under renderer memory mode 1/2 while keeping live tail intact", () => fixture(() => {
    const events = new EventTarget();
    const notify = (detail: unknown) => events.dispatchEvent(new CustomEvent("hoxi:renderer-memory", { detail }));
    const stop = watchRendererMemory(events);

    const longParts = Array.from({ length: 30 }, (_, i) => ({
      id: `prt_long_${i}`,
      sessionID: "active",
      messageID: "msg_long",
      type: "tool" as const,
      callID: `call_${i}`,
      tool: "edit",
      state: {
        status: "completed" as const,
        input: { Content: "c".repeat(12_000), Path: `/repo/file_${i}.ts`, description: "d".repeat(12_000) },
        output: "o".repeat(12_000),
        metadata: { stdout: "s".repeat(12_000) },
        time: { start: 1, end: 2 },
        title: `Edit ${i}`,
      },
    }));
    const longTurn: MessageTurn = {
      info: { id: "msg_long", sessionID: "active", role: "assistant", time: { created: 1 } },
      parts: longParts,
    };
    setWorkspace("activeSessionID", "active");
    setWorkspace("messagesBySession", { active: [longTurn], busy: [turn("busy")] });
    setWorkspace("statusBySession", "busy", { type: "busy" });
    setWorkspace("diffsBySession", { active: [], busy: [] });
    try {
      notify(1);
      const oldPartMode1 = workspace.messagesBySession.active[0].parts[0] as unknown as { state: { output: string; input: { Content: string }; metadata?: Record<string, unknown> } };
      const tailPartMode1 = workspace.messagesBySession.active[0].parts[29] as unknown as { state: { output: string; input: { Content: string } } };
      assertTrue(oldPartMode1.state.output.length <= 4096, "mode 1 should shrink settled early tool output in giant active turn");
      assertEqual(oldPartMode1.state.input.Content.length, 12_000, "mode 1 should keep edit input intact");
      assertEqual(tailPartMode1.state.output.length, 12_000, "mode 1 must keep live tail parts intact");
      assertTrue(workspace.diffsBySession.busy !== undefined, "mode 1 preserves busy diffs");

      notify(2);
      const oldPartMode2 = workspace.messagesBySession.active[0].parts[0] as unknown as { state: { output: string; input: { Content: string; description: string } } };
      const tailPartMode2 = workspace.messagesBySession.active[0].parts[29] as unknown as { state: { output: string; input: { Content: string } } };
      assertTrue(oldPartMode2.state.output.length <= 1536, "mode 2 should aggressively shrink settled early tool output");
      assertEqual(oldPartMode2.state.input.Content.length, 12_000, "mode 2 must retain the source of the edit diff");
      assertTrue(oldPartMode2.state.input.description.length < 3000, "mode 2 still shrinks non-edit fields");
      assertEqual(tailPartMode2.state.input.Content.length, 12_000, "mode 2 must preserve live tail parts");
      assertEqual(workspace.diffsBySession.busy, undefined, "mode 2 drops background busy diffs");
      assertTrue(workspace.diffsBySession.active !== undefined, "mode 2 keeps active foreground diffs");
    } finally {
      stop();
    }
  }));
});
