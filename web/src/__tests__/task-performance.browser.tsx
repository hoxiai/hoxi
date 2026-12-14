import { createSignal, For } from "solid-js";
import "../styles.css";
import { render } from "solid-js/web";
import { produce } from "solid-js/store";
import ContextActivityGroupView from "../components/timeline/ContextActivityGroupView";
import ContextProgressPill from "../components/timeline/ContextProgressPill";
import MarkdownView from "../components/timeline/MarkdownView";
import MarkdownImage from "../components/timeline/MarkdownImage";
import { createTurnWindow, INITIAL_VISIBLE_TURNS, MAX_AUTO_EXPANDED_TURNS } from "../components/timeline/turn-window";
import { watchRendererMemory } from "../store/renderer-memory";
import type { MessageTurn } from "../store/workspace-state";
import { forgetSessionMarkdownImages } from "../store/markdown-images";
import { parseInline } from "../components/timeline/markdown/inline";
import { advanceStreamingSlice } from "../components/timeline/markdown/stream";
import { hoxiAPI } from "../services/api";
import type { MessagePart } from "../services/sse-types";
import { upsertTurnPart } from "../store/message-lookup";
import { trimSessionTranscripts } from "../store/session-transcripts";
import { cancelScheduledSessionDiff, cancelScheduledWorktreeStatus } from "../store/session-diffs";
import { setAppSettings } from "../store/settings";
import { ensureChildSubagentSessionLoaded } from "../store/workspace-sessions";
import { setWorkspace, workspace } from "../store/workspace-state";
import { assertEqual, assertTrue } from "./test-harness";

const wait = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));

async function testClosedContextStats() {
  const sid = "ses_context_perf";
  let serializations = 0;
  const payload = "x".repeat(16384);
  const parts: MessagePart[] = Array.from({ length: 200 }, (_, i) => ({
    id: `prt_${i}`, sessionID: sid, messageID: "msg_context_perf", type: "tool", tool: "write", callID: `call_${i}`,
    state: { status: "completed", output: "ok", title: "Write", metadata: {}, time: { start: 1, end: 2 },
      input: { toJSON() { serializations++; return { auditPayload: payload }; } } },
  }));
  parts.push({ id: "prt_tail", sessionID: sid, messageID: "msg_context_perf", type: "text", text: "initial" });
  setWorkspace({ activeSessionID: sid, rootDir: "/probe", sessions: [
    { id: sid, title: "Performance fixture", directory: "/probe", time: { created: 1, updated: 1 } },
  ] });
  setWorkspace("messagesBySession", sid, [{
    info: { id: "msg_context_perf", sessionID: sid, role: "assistant", time: { created: 1 } }, parts,
  }]);
  const host = document.createElement("div");
  document.body.append(host);
  const dispose = render(() => <ContextProgressPill />, host);
  const append = () => setWorkspace(produce((state) => {
    const tail = state.messagesBySession[sid][0].parts[200];
    if (tail.type === "text") tail.text += " delta";
  }));
  try {
    const trigger = host.querySelector<HTMLButtonElement>('button[aria-haspopup="dialog"]')!;
    assertEqual(trigger.getAttribute("aria-expanded"), "false");
    for (let i = 0; i < 10; i++) append();
    assertEqual(serializations, 0, "closed stats must not serialize historical inputs");
    trigger.click();
    assertEqual(serializations, 200, "opening stats must calculate the current contributors");
    append();
    assertEqual(serializations, 200, "open stats must reuse unchanged historical inputs during live text");
    trigger.click();
    for (let i = 0; i < 10; i++) append();
    assertEqual(serializations, 200, "closing must unsubscribe from transcript content");
    trigger.click();
    assertEqual(serializations, 400, "reopening must calculate the latest transcript");
  } finally { dispose(); host.remove(); }
}

async function testLongCodeStream(): Promise<string> {
  const host = document.createElement("div");
  document.body.append(host);
  const [content, setContent] = createSignal("```text\n");
  const dispose = render(() => <MarkdownView content={content()} streaming />, host);
  const tasks: PerformanceEntry[] = [];
  const observer = new PerformanceObserver((list) => tasks.push(...list.getEntries()));
  observer.observe({ entryTypes: ["longtask"] });
  try {
    await wait(60);
    const start = performance.now();
    const line = "ABCDEFGHIJKLMNOPQRSTUVWXYZ".repeat(1231);
    setContent(`\`\`\`text\n${line}\n\`\`\``);
    await wait(800);
    tasks.push(...observer.takeRecords());
    const longest = Math.max(0, ...tasks.filter((entry) => entry.startTime >= start).map((entry) => entry.duration));
    assertTrue(host.querySelector("code")?.textContent?.includes(line) ?? false, "stream must render the full 32K code line");
    assertTrue(longest < 150, `long code streaming blocked the main thread for ${longest.toFixed(1)}ms`);
    return `32K code stream renders in full; longest main-thread task ${longest.toFixed(1)}ms`;
  } finally { observer.disconnect(); dispose(); host.remove(); }
}

function testUnclosedLinkLabels(): string {
  const text = "[label ".repeat(Math.ceil(32000 / 7)).slice(0, 32000);
  let t = performance.now();
  parseInline(text);
  const parseMs = performance.now() - t;
  t = performance.now();
  advanceStreamingSlice(text, 0, 10);
  const revealMs = performance.now() - t;
  assertTrue(parseMs < 25, `32K unclosed link labels parseInline took ${parseMs.toFixed(1)}ms`);
  assertTrue(revealMs < 25, `32K unclosed link labels advanceStreamingSlice took ${revealMs.toFixed(1)}ms`);
  return `32K unclosed link labels parse in ${parseMs.toFixed(1)}ms and slice in ${revealMs.toFixed(1)}ms`;
}

function testPartAppendAndTrimBudget(): string {
  const sid = "ses_deeper_audit";
  const parts: MessagePart[] = Array.from({ length: 3000 }, (_, i) => ({
    type: "tool",
    id: `prt_probe_${i}`,
    sessionID: sid,
    messageID: "msg_probe",
    tool: "write",
    callID: `call_${i}`,
    state: {
      status: "completed",
      input: { filePath: `src/file${i}.ts`, content: "x".repeat(4096) },
      output: "ok",
      title: "Write",
      time: { start: 1, end: 2 },
      metadata: {
        filediff: { before: "a".repeat(4096), after: "b".repeat(4096), additions: 1, deletions: 1 },
        diagnostics: {},
      },
    },
  }));
  setWorkspace({
    activeSessionID: sid,
    rootDir: "/probe",
    sessions: [{ id: sid, title: "Audit", directory: "/probe", time: { created: 1, updated: 1 } }],
  });
  setWorkspace("statusBySession", sid, { type: "busy" });
  setWorkspace("messagesBySession", sid, [
    { info: { id: "msg_probe", sessionID: sid, role: "assistant", time: { created: 1 } }, parts },
  ]);
  let t = performance.now();
  trimSessionTranscripts();
  const trimColdMs = performance.now() - t;
  t = performance.now();
  trimSessionTranscripts();
  const trimWarmMs = performance.now() - t;
  const appendBatches: number[] = [];
  for (let i = 0; i < 3; i++) {
    t = performance.now();
    setWorkspace(
      produce((s) => {
        for (let j = 0; j < 50; j++) {
          upsertTurnPart(s.messagesBySession[sid], {
            type: "text",
            id: `prt_new_${i}_${j}`,
            sessionID: sid,
            messageID: "msg_probe",
            text: "hello",
          });
        }
      })
    );
    appendBatches.push(performance.now() - t);
  }
  assertTrue(trimColdMs < 15 && trimWarmMs < 10, `trimSessionTranscripts took ${trimColdMs.toFixed(1)}ms / ${trimWarmMs.toFixed(1)}ms`);
  assertTrue(Math.max(...appendBatches) < 15, `appending 50 parts at 3000 parts took ${appendBatches.map((x) => x.toFixed(1)).join("/")}ms`);
  return `3000-part turn housekeeping: trim ${trimColdMs.toFixed(1)}ms/${trimWarmMs.toFixed(1)}ms, +50 parts [${appendBatches.map((x) => x.toFixed(1)).join(", ")}]ms`;
}

function testCollapsedActivityGroupAppend(): string {
  const sid = "ses_collapsed_steps_perf";
  setAppSettings("reasoningDisplay", "collapsed");
  const parts: MessagePart[] = Array.from({ length: 3000 }, (_, i) => ({
    type: "tool",
    id: `prt_read_3000_${i}`,
    sessionID: sid,
    messageID: "msg_probe",
    tool: "read",
    callID: `call_${i}`,
    state: {
      status: "completed",
      input: { filePath: `src/module/file${i}.ts` },
      output: "ok",
      title: "Read",
      time: { start: 1, end: 2 },
      metadata: {},
    },
  }));
  setWorkspace("messagesBySession", sid, [
    { info: { id: "msg_probe", sessionID: sid, role: "assistant", time: { created: 1 } }, parts },
  ]);
  const host = document.createElement("div");
  document.body.append(host);
  const dispose = render(
    () => (
      <ContextActivityGroupView
        parts={workspace.messagesBySession[sid][0].parts}
        renderFallbackPart={() => null}
        isLiveTail
      />
    ),
    host
  );
  const times: number[] = [];
  try {
    for (let i = 0; i < 5; i++) {
      const start = performance.now();
      setWorkspace(
        produce((s) => {
          const base = s.messagesBySession[sid][0].parts[0];
          if (base.type === "tool") {
            s.messagesBySession[sid][0].parts.push({
              ...base,
              id: `prt_added_${i}`,
              state: { ...base.state, input: { filePath: `src/other/file${i}.ts` } },
            });
          }
        })
      );
      times.push(performance.now() - start);
    }
    assertTrue(Math.max(...times) < 10, `collapsed activity group step append took ${times.map((x) => x.toFixed(1)).join("/")}ms`);
    return `3000-step collapsed activity group appends steps in [${times.map((x) => x.toFixed(1)).join(", ")}]ms`;
  } finally {
    dispose();
    host.remove();
  }
}

async function testChildSessionLookupCoalescing(): Promise<string> {
  const origGetSession = hoxiAPI.getSession;
  const origGetMessages = hoxiAPI.getMessages;
  let calls = 0;
  let resolveLookup: (() => void) | undefined;
  hoxiAPI.getSession = async () => {
    calls++;
    await new Promise<void>((r) => {
      resolveLookup = r;
    });
    return { id: "ses_missing_child", title: "Child", directory: "/probe", time: { created: 1, updated: 1 } };
  };
  hoxiAPI.getMessages = async () => [];
  try {
    for (let i = 0; i < 20; i++) {
      ensureChildSubagentSessionLoaded("ses_missing_child", "ses_context_perf");
    }
    assertEqual(calls, 1, "concurrent ensureChildSubagentSessionLoaded calls must coalesce in-flight getSession");
    resolveLookup?.();
    await wait(10);
    return "coalesces 20 concurrent unknown child session lookups into 1 request";
  } finally {
    resolveLookup?.();
    cancelScheduledSessionDiff("ses_context_perf");
    cancelScheduledWorktreeStatus("ses_context_perf");
    hoxiAPI.getSession = origGetSession;
    hoxiAPI.getMessages = origGetMessages;
  }
}

function testFollowedWindowRecycling(): string {
  const host = document.createElement("div");
  host.style.cssText = "height:120px;overflow:auto";
  document.body.append(host);
  const makeTurn = (i: number): MessageTurn => ({ info: {
    id: `window_${i}`, sessionID: "window", role: i % 2 ? "assistant" : "user", time: { created: i },
  }, parts: [] });
  const [turns, setTurns] = createSignal([makeTurn(0)]);
  const [following, setFollowing] = createSignal(true);
  const stop = watchRendererMemory();
  let window!: ReturnType<typeof createTurnWindow>;
  const dispose = render(() => {
    window = createTurnWindow(() => "window", turns, {
      isFollowing: following, hasOlder: () => false,
      loadOlder: async () => 0, loadAll: async () => {},
    });
    return <For each={window.visibleTurns()}>{(turn) => <div data-window-turn data-turn-id={turn.info.id} style={{ height: "20px" }}>{turn.info.id}</div>}</For>;
  }, host);
  try {
    for (let i = 1; i <= 1000; i++) setTurns((list) => [...list, makeTurn(i)]);
    const mounted = host.querySelectorAll("[data-window-turn]").length;
    assertTrue(mounted <= MAX_AUTO_EXPANDED_TURNS + 1, `followed window mounted ${mounted} turns`);
    setFollowing(false);
    window.ensureTurnVisible("window_0");
    host.scrollTop = 0;
    assertEqual(window.recycleTail(host), false, "reading older history must not recycle DOM");
    assertTrue(host.querySelectorAll("[data-window-turn]").length > 900);
    for (const row of host.querySelectorAll<HTMLElement>("[data-window-turn]")) row.style.height = "1px";
    host.scrollTop = host.scrollHeight;
    assertEqual(window.recycleTail(host), false, "folded tail must keep enough visual runway to fill the viewport");
    for (const row of host.querySelectorAll<HTMLElement>("[data-window-turn]")) row.style.height = "20px";
    host.scrollTop = host.scrollHeight;
    setFollowing(true);
    assertEqual(window.recycleTail(host), true);
    assertTrue(host.querySelectorAll("[data-window-turn]").length <= MAX_AUTO_EXPANDED_TURNS + 1);
    globalThis.window.dispatchEvent(new CustomEvent("hoxi:renderer-memory", { detail: 2 }));
    host.scrollTop = 0;
    assertEqual(window.recycleTail(host), false, "memory pressure must preserve the reader's anchor");
    for (const row of host.querySelectorAll<HTMLElement>("[data-window-turn]")) row.style.height = "48px";
    host.scrollTop = host.scrollHeight;
    assertEqual(window.recycleTail(host), true);
    assertTrue(host.querySelectorAll("[data-window-turn]").length <= INITIAL_VISIBLE_TURNS + 1);
    assertEqual(turns().length, 1001);
    return `1000 streamed turns retain only ${mounted} mounted rows; reading history stays intact and returning to tail recycles it`;
  } finally { stop(); dispose(); host.remove(); }
}

async function testOffscreenImageLoading(): Promise<string> {
  const original = hoxiAPI.readFileContent;
  const sid = "ses_lazy_image_perf";
  let calls = 0;
  setWorkspace({ rootDir: "/probe", activeSessionID: sid });
  hoxiAPI.readFileContent = async (_path, directory, sessionID) => {
    calls++;
    assertEqual(directory, "/probe");
    assertEqual(sessionID, sid);
    return { type: "binary", encoding: "base64", mimeType: "image/png", content: "iVBORw0KGgo=", size: 8 };
  };
  const host = document.createElement("div");
  host.style.marginTop = "4000px";
  document.body.append(host);
  const dispose = render(() => <MarkdownImage src="lazy.png" alt="fixture" />, host);
  try {
    await wait(100);
    assertEqual(calls, 0, "offscreen local image must not fetch the full file");
    host.scrollIntoView();
    for (let i = 0; i < 50 && calls === 0; i++) await wait(10);
    assertEqual(calls, 1, "visible local image must load once");
    return "offscreen local images issue zero file reads until near the viewport";
  } finally {
    dispose(); host.remove(); hoxiAPI.readFileContent = original;
    forgetSessionMarkdownImages([sid]);
    window.scrollTo(0, 0);
  }
}

async function testOffscreenImageRelease(): Promise<string> {
  const host = document.createElement("div");
  host.style.cssText = "display:block;margin-bottom:4000px";
  document.body.append(host);
  window.scrollTo(0, 0);
  const stop = watchRendererMemory();
  const svg = encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="100" height="160"/>');
  const dispose = render(() => <MarkdownImage src={`data:image/svg+xml,${svg}`} alt="image" />, host);
  try {
    for (let i = 0; i < 50 && !host.querySelector("img")?.naturalHeight; i++) await wait(10);
    const height = host.offsetHeight;
    assertTrue(height >= 160);
    window.dispatchEvent(new CustomEvent("hoxi:renderer-memory", { detail: 1 }));
    await wait(80);
    assertTrue(!!host.querySelector("img"), "visible image should stay mounted");
    window.scrollTo(0, 2000);
    for (let i = 0; i < 50 && host.querySelector("img"); i++) await wait(10);
    assertTrue(!host.querySelector("img"), "offscreen image should be released");
    assertEqual(host.offsetHeight, height, "offscreen placeholder must preserve layout");
    window.scrollTo(0, 0);
    for (let i = 0; i < 50 && !host.querySelector("img")?.naturalHeight; i++) await wait(10);
    assertEqual(host.querySelector("img")?.naturalHeight, 160);
    return "pressure releases offscreen images, preserves height and remounts images on return";
  } finally {
    dispose(); stop(); host.remove(); window.scrollTo(0, 0);
  }
}

export async function runBrowserTest(): Promise<string[]> {
  await testClosedContextStats();
  return [
    "closed context stats skip all historical input serialization, including after reopening",
    await testLongCodeStream(),
    testUnclosedLinkLabels(),
    testPartAppendAndTrimBudget(),
    testCollapsedActivityGroupAppend(),
    await testChildSessionLookupCoalescing(),
    testFollowedWindowRecycling(),
    await testOffscreenImageLoading(),
    await testOffscreenImageRelease(),
  ];
}
