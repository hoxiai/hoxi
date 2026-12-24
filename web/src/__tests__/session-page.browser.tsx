import { batch } from "solid-js";
import { render } from "solid-js/web";
import { produce, unwrap } from "solid-js/store";
import CommandPalette from "../components/layout/CommandPalette";
import Composer from "../components/timeline/Composer";
import { AssistantTurnFooter } from "../components/timeline/AssistantTurnFooter";
import MessageStream from "../components/timeline/MessageStream";
import MarkdownView from "../components/timeline/MarkdownView";
import { createSignal } from "solid-js";
import SandboxMergePromptCard from "../components/timeline/SandboxMergePromptCard";
import { downloadSessionExport } from "../components/timeline/session-export";
import { t } from "../i18n";
import { hoxiAPI } from "../services/api";
import { clearPendingDeepLink, openSessionDeepLink, pendingDeepLink, startDeepLinkNavigation } from "../store/deep-link";
import { setSurfaceMode, surfaceMode } from "../store/layout";
import { watchRendererMemory } from "../store/renderer-memory";
import { noteSessionHistoryTail } from "../store/session-history";
import { indexSessionFromEvent } from "../store/workspace-sessions";
import { hydratedSessionIDs } from "../store/session-transcripts";
import { setWorkspace, workspace, type MessageTurn } from "../store/workspace-state";
import { assertEqual, assertTrue } from "./test-harness";
import "../styles.css";

const wait = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));
const frame = () => new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve())));
function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (error: Error) => void;
  const promise = new Promise<T>((yes, no) => { resolve = yes; reject = no; });
  return { promise, resolve, reject };
}
function button(root: ParentNode, label: string): HTMLButtonElement {
  const found = Array.from(root.querySelectorAll("button")).find((element) =>
    element.textContent?.trim() === label || element.title === label || element.getAttribute("aria-label") === label);
  assertTrue(Boolean(found), `Missing button: ${label}`);
  return found!;
}
function input(element: HTMLInputElement | HTMLTextAreaElement, value: string) {
  element.value = value;
  element.dispatchEvent(new Event("input", { bubbles: true }));
}
function host() {
  const element = document.createElement("div");
  element.style.cssText = "height:650px;width:900px;display:flex;flex-direction:column";
  document.body.append(element);
  return element;
}
function turn(id: string, sessionID: string, text: string): MessageTurn {
  return { info: { id, sessionID, role: "assistant", time: { created: 2, completed: 3 } },
    parts: [{ type: "text", id: `prt_${id}`, sessionID, messageID: id, text }] };
}

let nextFixture = 0;
function fixture() {
  const sid = `ses_page_a_${++nextFixture}`, other = `ses_page_b_${nextFixture}`;
  const directory = `/probe/.hoxi/worktrees/${sid}`;
  const model = { providerID: "probe", modelID: "mini" };
  const diff = { file: "src/task.ts", before: "old", after: "new", additions: 1, deletions: 1 };
  const meta = { sessionID: sid, directory, isolated: true, branch: "hoxi/probe", baseBranch: "main",
    dirty: true, changedFiles: 1, uncommittedLines: 2, additions: 1, deletions: 1 };
  batch(() => {
    setWorkspace({ rootDir: "/probe", activeSessionID: sid, connected: true, bootstrappingSessions: false,
      sessions: [
        { id: sid, title: "Session A", directory, time: { created: 1, updated: 1 } },
        { id: other, title: "Session B", directory: "/other", time: { created: 1, updated: 1 } },
      ], providers: [{ id: "probe", name: "Probe", models: { mini: { id: "mini", name: "Mini" } } }],
      globalConfig: { model: "probe/mini", small_model: "probe/mini" } });
    for (const id of [sid, other]) {
      setWorkspace("aiBySession", id, { model, agent: "build", effort: "" });
      setWorkspace("statusBySession", id, { type: "idle" });
      setWorkspace("messagesBySession", id, [turn(`msg_${id}`, id, "Completed the change\n\n".repeat(40))]);
      hydratedSessionIDs.add(id);
    }
    setWorkspace("worktreeBySession", sid, meta);
    setWorkspace("diffsBySession", sid, [diff]);
  });
  hoxiAPI.getWorktreeStatus = async () => meta;
  hoxiAPI.getWorktreeDiff = async () => [diff];
  hoxiAPI.getSessionDiff = async () => [diff];
  hoxiAPI.listPermissions = async () => [];
  hoxiAPI.listQuestions = async () => [];
  hoxiAPI.getMessages = async (id) => structuredClone(unwrap(workspace.messagesBySession[id] ?? []));
  return { sid, other, directory, diff };
}

async function testPaletteCancellation() {
  fixture();
  const root = host();
  const previousFetch = window.fetch;
  const [open, setOpen] = createSignal(true);
  const signals: AbortSignal[] = [];
  window.fetch = (url, init) => {
    if (!String(url).includes("/recall/search")) return previousFetch(url, init);
    const signal = init?.signal!;
    signals.push(signal);
    return new Promise((_, reject) => signal.addEventListener("abort", () => reject(signal.reason), { once: true }));
  };
  const dispose = render(() => <CommandPalette mode={open() ? "actions" : null} onClose={() => setOpen(false)} />, root);
  try {
    const field = root.querySelector("input")!;
    input(field, "first");
    await wait(260);
    assertEqual(signals.length, 1);
    input(field, "second");
    assertTrue(signals[0].aborted, "typing must abort the old recall immediately");
    await wait(260);
    assertEqual(signals.length, 2);
    assertEqual(signals[1].aborted, false);
    setOpen(false);
    assertTrue(signals[1].aborted, "closing must abort the in-flight recall");
  } finally { dispose(); root.remove(); window.fetch = previousFetch; }
}

async function testHistoricalDiffSubscriptions() {
  const { sid, diff } = fixture();
  const root = host();
  const old = turn("msg_old", sid, "done");
  const later = turn("msg_later", sid, "continue");
  later.info.role = "user";
  let reads = 0;
  const dispose = render(() => <AssistantTurnFooter info={old.info} parts={old.parts}
    turns={[old, later]} turnIndex={0} latestUserIndex={1} />, root);
  try {
    assertTrue(!!root.querySelector("[data-turn-hover-actions]"), "historical footer must remain mounted");
    setWorkspace("worktreeDiffsBySession", sid, [{ ...diff, get stamp() { reads++; return "updated"; } }]);
    await frame();
    assertEqual(reads, 0, "historical footer must not fingerprint live worktree diffs");
  } finally { dispose(); root.remove(); }
}

async function testCommitInput() {
  const { sid, diff } = fixture();
  const requests: ReturnType<typeof deferred<Awaited<ReturnType<typeof hoxiAPI.generateCommitMessage>>>>[] = [];
  hoxiAPI.generateCommitMessage = () => { const request = deferred<Awaited<ReturnType<typeof hoxiAPI.generateCommitMessage>>>(); requests.push(request); return request.promise; };
  const root = host();
  const dispose = render(() => <SandboxMergePromptCard sessionID={sid} messageID="msg_done" changedFiles={[diff]} />, root);
  try {
    await frame();
    button(root, t("timeline.sandboxMergeCommitExitBtn", { branch: "main" })).click();
    await frame();
    const field = root.querySelector("input")!;
    assertEqual(requests.length, 1);
    input(field, "fix: manually reviewed message");
    requests[0].resolve({ ok: true, message: "chore: late AI message" });
    await frame();
    assertEqual(field.value, "fix: manually reviewed message", "AI must not overwrite manual edits");
    const regenerate = () => button(root, t("timeline.gitCommitModelLabel")).click();
    regenerate(); regenerate();
    assertEqual(requests.length, 2, "regeneration must not dispatch twice while pending");
    requests[1].resolve({ ok: true, message: "fix: latest generated message" });
    await frame();
    assertEqual(field.value, "fix: latest generated message", "explicit regeneration still works");
    regenerate();
    const beforeEdit = field.value;
    input(field, "temporary edit");
    input(field, beforeEdit);
    requests[2].resolve({ ok: true, message: "late result after edits" });
    await frame();
    assertEqual(field.value, beforeEdit, "typing back to the previous value still counts as editing");
  } finally { dispose(); root.remove(); }
}

async function testEnhancement() {
  const { sid, other } = fixture();
  const requests: ReturnType<typeof deferred<Awaited<ReturnType<typeof hoxiAPI.enhancePrompt>>>>[] = [];
  hoxiAPI.enhancePrompt = () => { const request = deferred<Awaited<ReturnType<typeof hoxiAPI.enhancePrompt>>>(); requests.push(request); return request.promise; };
  const root = host();
  const dispose = render(() => <Composer />, root);
  const field = () => root.querySelector("textarea")!;
  const enhance = async () => {
    button(root, t("timeline.composerToolsTooltip")).click();
    await frame();
    button(root, t("timeline.enhancePrompt")).click();
    await frame();
  };
  const hasPreview = () => root.textContent?.includes(t("timeline.enhancedPromptTitle"));
  try {
    await frame();
    input(field(), "A original"); await enhance();
    setWorkspace("activeSessionID", other); await frame();
    input(field(), "B draft"); await enhance();
    assertEqual(requests.length, 2, "B can start while A's stale request is pending");
    requests[0].resolve({ ok: true, prompt: "A enhanced" }); await frame();
    assertTrue(!hasPreview(), "A's suggestion must not appear in B");
    assertEqual(field().value, "B draft");
    // A's finally block must not clear B's pending state.
    button(root, t("timeline.composerToolsTooltip")).click(); await frame();
    assertTrue(button(root, t("timeline.enhancingPrompt")).disabled, "B remains pending after A completes");
    button(root, t("timeline.composerToolsTooltip")).click();
    requests[1].resolve({ ok: true, prompt: "B enhanced" }); await frame();
    assertTrue(hasPreview(), "the current suggestion should appear");
    button(root, t("timeline.enhanceAccept")).click();
    assertEqual(field().value, "B enhanced");

    input(field(), "B second draft"); await enhance();
    input(field(), "B edited while waiting");
    requests[2].resolve({ ok: true, prompt: "stale B enhancement" }); await frame();
    assertTrue(!hasPreview(), "editing the draft must invalidate a pending enhancement");
    assertEqual(field().value, "B edited while waiting");
    await enhance();
    setWorkspace("activeSessionID", sid); await frame();
    setWorkspace("activeSessionID", other); await frame();
    requests[3].reject(new Error("Stale failure")); await frame();
    assertTrue(!root.textContent?.includes("Stale failure"), "stale failures must not leak after switching away and back");
    await enhance();
    requests[4].reject(new Error("Current failure")); await frame();
    assertTrue(root.textContent?.includes("Current failure"), "current failures must remain visible");
  } finally { dispose(); root.remove(); }
}

async function testExport() {
  const { sid } = fixture();
  noteSessionHistoryTail(sid, 200, 200, 0);
  const originalCreate = URL.createObjectURL;
  const originalClick = HTMLAnchorElement.prototype.click;
  const blobs: Blob[] = [];
  let downloads = 0;
  URL.createObjectURL = (blob) => { blobs.push(blob as Blob); return "blob:session-page-test"; };
  HTMLAnchorElement.prototype.click = function () { downloads++; };
  try {
    for (const format of ["markdown", "json"] as const) {
      hoxiAPI.getMessages = async () => { throw new Error("Full history unavailable"); };
      const failed = downloadSessionExport(sid, format);
      await frame();
      const dialog = document.querySelector('[role="dialog"][aria-modal="true"]')!;
      assertTrue(dialog?.textContent?.includes("Full history unavailable"), "export failure must be shown");
      assertEqual(dialog.querySelectorAll("button").length, 1, "error only needs a close button");
      if (format === "markdown") {
        let propagated = false;
        const keyListener = () => { propagated = true; };
        window.addEventListener("keydown", keyListener);
        try {
          button(dialog, t("common.close")).dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
          assertTrue(!propagated, "closing an error must not trigger the timeline's Escape-to-stop handler");
        } finally { window.removeEventListener("keydown", keyListener); }
      } else button(dialog, t("common.close")).click();
      assertEqual(await failed, false);
      assertEqual(downloads, 0, "a failed full read must not download a partial file");
    }
    const full = [turn("msg_old", sid, "Older content"), turn("msg_tail", sid, "Newest content")];
    hoxiAPI.getMessages = async (id, _directory, limit) => {
      assertEqual(id, sid); assertEqual(limit, "all"); return full;
    };
    assertEqual(await downloadSessionExport(sid, "json"), true);
    assertEqual(JSON.parse(await blobs[0].text()).turns.length, 2);
    assertEqual(await downloadSessionExport(sid, "markdown"), true);
    const markdown = await blobs[1].text();
    assertTrue(markdown.includes("Older content") && markdown.includes("Newest content"));
    assertEqual(downloads, 2);
  } finally { URL.createObjectURL = originalCreate; HTMLAnchorElement.prototype.click = originalClick; }
}

async function testNavigation() {
  const { sid, other } = fixture();
  setWorkspace("statusBySession", other, { type: "busy" });
  const originalScrollIntoView = HTMLElement.prototype.scrollIntoView;
  const focused: Array<string | undefined> = [];
  HTMLElement.prototype.scrollIntoView = function () { focused.push(this.dataset.turnId); };
  const root = host();
  let dispose = render(() => <MessageStream />, root);
  const focus = (sessionID: string, messageID: string) => window.dispatchEvent(new CustomEvent("hoxi:focus-message", { detail: { sessionID, messageID } }));
  const growAndCheckFollowing = async () => {
    setWorkspace(produce((state) => {
      const part = state.messagesBySession[other][0].parts[0];
      if (part.type === "text") part.text = "More live output\n\n".repeat(100);
    }));
    await frame();
    const scroller = root.querySelector<HTMLElement>(".timeline-result-scroll")!;
    assertTrue(scroller.scrollHeight - scroller.clientHeight - scroller.scrollTop < 2, "stale focus must not stop B's live following");
  };
  try {
    await wait(240);
    focus(sid, `msg_${sid}`);
    await frame();
    setWorkspace("activeSessionID", other);
    await wait(550);
    assertEqual(focused.length, 1, "A's delayed retry must be canceled on a session switch");
    focus(sid, `msg_${sid}`);
    focus(other, "msg_missing");
    await growAndCheckFollowing();
    focus(other, `msg_${other}`); await wait(550);
    assertEqual(focused.length, 3, "valid focus keeps its layout retry");
    focus(other, `msg_${other}`); await frame();
    const beforeUnmount = focused.length;
    dispose(); dispose = () => {};
    await wait(500);
    assertEqual(focused.length, beforeUnmount, "unmount must cancel the pending retry");

    // Also cover the store's earlier, 350ms focus dispatch after selectSession.
    let events = 0;
    const onFocus = () => { events++; };
    window.addEventListener("hoxi:focus-message", onFocus);
    hoxiAPI.consumeDesktopIntent = async () => null;
    const stopDeepLinks = startDeepLinkNavigation();
    try {
      openSessionDeepLink({ sessionID: sid, messageID: `msg_${sid}` });
      await frame();
      setWorkspace("activeSessionID", other);
      await wait(400);
      assertEqual(events, 0, "deep-link store must not dispatch focus into a different session");
      openSessionDeepLink({ sessionID: sid, messageID: `msg_${sid}` });
      await frame();
      setWorkspace("activeSessionID", other); await frame();
      setWorkspace("activeSessionID", sid); await wait(400);
      assertEqual(events, 0, "switching away and back must invalidate the old focus request");
      openSessionDeepLink({ sessionID: other, messageID: `msg_${other}` });
      await wait(400);
      assertEqual(events, 1, "a valid deep link must still dispatch focus");
    } finally { stopDeepLinks(); window.removeEventListener("hoxi:focus-message", onFocus); clearPendingDeepLink(); }
  } finally { dispose(); root.remove(); HTMLElement.prototype.scrollIntoView = originalScrollIntoView; }
}

async function testDeepLinkWithLateSessionIndex() {
  fixture();
  const target = {
    id: "ses_late_deep_link", title: "Background session", surface: "work" as const,
    directory: "/deep-link-workspace", time: { created: 1, updated: 1 },
  };
  const originalAPI = { ...hoxiAPI };
  const previousSurface = surfaceMode();
  setSurfaceMode("code");
  hoxiAPI.consumeDesktopIntent = async () => ({ sessionID: target.id });
  hoxiAPI.listSessions = async (dir) => dir === target.directory ? [target] : [];
  hoxiAPI.resolveProject = async (dir) => ({ projectID: dir, directory: dir, roots: [dir] });
  hoxiAPI.getSessionStatuses = async () => ({});
  hoxiAPI.listAgents = async () => [];
  hoxiAPI.listProjects = async () => [];
  hoxiAPI.listWorkspaces = async () => ({ workspaces: [] });
  const stop = startDeepLinkNavigation();
  try {
    await frame();
    assertEqual(pendingDeepLink()?.sessionID, target.id);
    assertEqual(workspace.rootDir, "/probe");
    // A foreign-project session becomes known, without entering the active list.
    indexSessionFromEvent(target, target.directory);
    for (let i = 0; i < 50 && pendingDeepLink(); i++) await frame();
    assertEqual(pendingDeepLink(), null);
    assertEqual(surfaceMode(), "work");
    assertEqual(workspace.rootDir, target.directory);
    assertEqual(workspace.activeSessionID, target.id);
  } finally {
    stop();
    setSurfaceMode(previousSurface);
    Object.assign(hoxiAPI, originalAPI);
  }
}

async function testStreamedTableRowsAppearWhole() {
  const rows = ["| `ToolCard.tsx` | renders tool steps |", "| `ThoughtBox.tsx` | shows reasoning |", "| `tail-hold.ts` | keeps height |"];
  const doc = `Files:\n\n| File | Role |\n|---|---|\n${rows.join("\n")}\n\nDone.\n`;
  const cells = (line: string) => line.split("|").slice(1, -1).map((cell) => cell.trim().replace(/`/g, ""));
  const fullRows = new Set(rows.map((line) => cells(line).join("|")));
  const [content, setContent] = createSignal("");
  const [streaming, setStreaming] = createSignal(true);
  const element = host();
  const dispose = render(() => <MarkdownView content={content()} streaming={streaming()} />, element);
  const problems: string[] = [];
  let checking = true;
  const check = () => {
    if (!checking) return;
    for (const p of element.querySelectorAll("p")) {
      if (p.textContent?.trim().startsWith("|")) problems.push(`table text shown as a paragraph: ${p.textContent}`);
    }
    for (const tr of element.querySelectorAll("tbody tr")) {
      const text = Array.from(tr.querySelectorAll("td")).map((td) => td.textContent?.trim() ?? "").join("|");
      if (!fullRows.has(text)) problems.push(`partial row rendered: ${text}`);
    }
    requestAnimationFrame(check);
  };
  requestAnimationFrame(check);
  try {
    for (let i = 0; i < doc.length; i += 4) { setContent(doc.slice(0, i + 4)); await wait(40); }
    await wait(600);
    setStreaming(false);
    await wait(300);
    checking = false;
    assertEqual(element.querySelectorAll("tbody tr").length, rows.length, "every row is shown once the stream ends");
    assertEqual(problems.length, 0, `rows must appear whole while streaming: ${problems.slice(0, 3).join("; ")}`);
  } finally { checking = false; dispose(); element.remove(); }
}

async function testBackgroundMemory() {
  const { sid } = fixture();
  setWorkspace("statusBySession", sid, { type: "busy" });
  const page = Object.assign(new EventTarget(), { hidden: false });
  const stop = watchRendererMemory(window, page);
  const hide = (hidden: boolean) => {
    page.hidden = hidden;
    page.dispatchEvent(new Event("visibilitychange"));
  };
  const notify = (detail: number) => window.dispatchEvent(new CustomEvent("hoxi:renderer-memory", { detail }));
  const root = host();
  const dispose = render(() => <MessageStream />, root);
  const row = () => root.querySelector<HTMLElement>("[data-turn-id]");
  try {
    await wait(240);
    const scroller = root.querySelector<HTMLElement>(".timeline-result-scroll")!;
    hide(true);
    assertTrue(Boolean(row()), "normal background work keeps its rows");
    notify(1);
    assertEqual(row(), null, "hidden timeline releases message DOM");
    setWorkspace(produce((state) => {
      const part = state.messagesBySession[sid][0].parts[0];
      if (part.type === "text") part.text = "New live output\n\n".repeat(80);
    }));
    notify(0);
    await frame();
    assertEqual(row(), null, "pressure recovery cannot rebuild a hidden page");
    hide(false);
    await frame();
    assertTrue(!!row()?.textContent?.includes("New live output"), "shows output received while hidden");
    assertEqual(workspace.statusBySession[sid].type, "busy");
    assertTrue(scroller.scrollHeight - scroller.clientHeight - scroller.scrollTop < 2, "continues following live work");

    notify(2);
    assertTrue(Boolean(row()), "visible timeline stays mounted");
    const input = document.createElement("input");
    input.value = "unfinished edit";
    row()!.append(input);
    hide(true);
    assertTrue(input.isConnected && input.value === "unfinished edit", "keep inline edits");
    hide(false);
    input.remove();
    scroller.scrollTop = 350;
    scroller.dispatchEvent(new Event("scroll"));
    await frame();
    const reading = scroller.scrollTop;
    assertTrue(reading > 0 && reading < scroller.scrollHeight - scroller.clientHeight - 64, "reading history");
    hide(true);
    await frame();
    assertEqual(row(), null, "visibility changes also release rows under pressure");
    hide(false);
    await frame();
    await frame();
    assertTrue(Math.abs(scroller.scrollTop - reading) < 2, "restore the historical reading position");
  } finally {
    dispose();
    stop();
    root.remove();
  }
}

async function testScrollUpRevealsEarlierTurnsWithoutBlankTop() {
  const { sid } = fixture();
  const turns: MessageTurn[] = [];
  for (let i = 0; i < 6; i++) {
    turns.push({
      info: { id: `u_${i}`, sessionID: sid, role: "user", time: { created: i * 100 + 1, completed: i * 100 + 1 } },
      parts: [{ type: "text", id: `p_u_${i}`, sessionID: sid, messageID: `u_${i}`, text: `Prompt ${i}\n\n` + "User line\n".repeat(4) }],
    });
    for (let s = 0; s < 15; s++) {
      turns.push({
        info: { id: `a_${i}_s_${s}`, sessionID: sid, role: "assistant", time: { created: i * 100 + s + 2, completed: i * 100 + s + 3 } },
        parts: [{
          type: "tool", id: `t_${i}_${s}`, callID: `c_${i}_${s}`, sessionID: sid, messageID: `a_${i}_s_${s}`, tool: "read",
          state: { status: "completed", input: { filePath: `src/file_${s}.ts` }, output: "ok", title: "read", metadata: {}, time: { start: 1, end: 2 } },
        }],
      });
    }
    turns.push(turn(`a_${i}_final`, sid, `Answer ${i}\n\n` + "Detailed paragraph content.\n\n".repeat(8)));
  }
  setWorkspace("messagesBySession", sid, turns);
  const root = host();
  const dispose = render(() => <MessageStream />, root);
  try {
    await wait(240);
    await frame();
    const scroller = root.querySelector<HTMLElement>(".timeline-result-scroll")!;
    assertTrue(scroller.scrollHeight > scroller.clientHeight, "initial window must have scrollable height");
    assertTrue(!root.querySelector('[data-turn-id="u_0"]'), "oldest prompt starts unmounted");
    // Simulate scrolling up into the top threshold zone: earlier turns must mount
    // immediately without getting stuck on the 15 folded 0-height tool turns per cycle.
    scroller.scrollTop = 280;
    scroller.dispatchEvent(new Event("scroll"));
    await frame();
    await frame();
    assertTrue(Boolean(root.querySelector('[data-turn-id="u_1"]')), "first top-scroll batch reveals 4 earlier user prompts across 60+ folded tool turns");
    assertTrue(scroller.scrollTop > 800, "scrollTop is compensated when earlier turns prepend above the viewport");
    scroller.scrollTop = 280;
    scroller.dispatchEvent(new Event("scroll"));
    await frame();
    await frame();
    assertTrue(Boolean(root.querySelector('[data-turn-id="u_0"]')), "scrolling up again reveals the oldest user prompt");
  } finally {
    dispose();
    root.remove();
  }
}

async function testKeyboardScrollWithoutMouse() {
  const { sid } = fixture();
  const root = host();
  const dispose = render(() => (
    <div class="flex h-full min-h-0 flex-col">
      <MessageStream />
      <Composer />
    </div>
  ), root);
  const leftNav = document.createElement("div");
  leftNav.id = "workspace-left-nav";
  const leftBtn = document.createElement("button");
  leftNav.append(leftBtn);
  const inspector = document.createElement("div");
  inspector.id = "workspace-inspector-pane";
  const inspectorBtn = document.createElement("button");
  inspector.append(inspectorBtn);
  document.body.append(leftNav, inspector);

  const press = (target: EventTarget, key: string, init: KeyboardEventInit = {}) => {
    const ev = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init });
    target.dispatchEvent(ev);
    return ev;
  };

  try {
    await wait(240);
    await frame();
    const scroller = root.querySelector<HTMLElement>(".timeline-result-scroll")!;
    const textarea = root.querySelector<HTMLTextAreaElement>("textarea")!;
    assertTrue(scroller.scrollHeight > scroller.clientHeight + 200, "transcript must be scrollable");
    assertEqual(scroller.tabIndex, -1, "scroller must be programmatically and click focusable");

    // 1. Focus on document.body (typical state without mouse): ArrowUp scrolls up and pauses follow.
    (document.activeElement as HTMLElement | null)?.blur?.();
    const bottomTop = scroller.scrollTop;
    const upFromBody = press(document.body, "ArrowUp");
    await frame();
    assertEqual(upFromBody.defaultPrevented, true, "ArrowUp on body must be handled by MessageStream");
    assertEqual(scroller.scrollTop, Math.max(0, bottomTop - 40), "ArrowUp scrolls up by one step without mouse");

    // Live streaming growth after ArrowUp must NOT yank reader back to bottom.
    setWorkspace(produce((state) => {
      const part = state.messagesBySession[sid][0].parts[0];
      if (part.type === "text") part.text += "\n\nAppended streamed line\n".repeat(12);
    }));
    await frame();
    assertEqual(scroller.scrollTop, Math.max(0, bottomTop - 40), "keyboard scroll-up keeps auto-follow paused");

    // 2. Focusing scroller itself scrolls once per ArrowUp (no double scroll).
    scroller.focus();
    const beforeFocusedUp = scroller.scrollTop;
    press(scroller, "ArrowUp");
    await frame();
    assertEqual(scroller.scrollTop, Math.max(0, beforeFocusedUp - 40), "focused scroller moves by one step only");

    // 3. PageUp / Home / End / ArrowDown / Space work reliably.
    const beforePageUp = scroller.scrollTop;
    press(document.body, "PageUp");
    await frame();
    assertTrue(scroller.scrollTop < beforePageUp - 100, "PageUp scrolls upward by a page");
    press(document.body, "Home");
    await frame();
    assertEqual(scroller.scrollTop, 0, "Home jumps to top");
    press(document.body, "ArrowDown");
    await frame();
    assertEqual(scroller.scrollTop, 40, "ArrowDown scrolls down by one step");
    press(document.body, "End");
    await frame();
    assertTrue(scroller.scrollHeight - scroller.clientHeight - scroller.scrollTop < 2, "End jumps to bottom");

    // 4. Focus in Composer textarea: ArrowUp must NOT scroll transcript; idle Escape blurs so ArrowUp works.
    textarea.focus();
    const lockedTop = scroller.scrollTop;
    let layoutReads = 0;
    const height = scroller.clientHeight;
    Object.defineProperty(scroller, "clientHeight", { configurable: true, get: () => { layoutReads++; return height; } });
    try {
      for (const key of ["a", " ", "ArrowUp", "PageDown"]) press(textarea, key);
      assertEqual(layoutReads, 0, "composer keys must not force transcript layout");
    } finally {
      Reflect.deleteProperty(scroller, "clientHeight");
    }
    await frame();
    assertEqual(scroller.scrollTop, lockedTop, "ArrowUp inside Composer textarea must not hijack scroll");
    press(textarea, "Escape");
    await frame();
    assertTrue(document.activeElement !== textarea, "idle Escape blurs Composer textarea");
    press(document.body, "ArrowUp");
    await frame();
    assertEqual(scroller.scrollTop, Math.max(0, lockedTop - 40), "ArrowUp scrolls transcript right after Escape");

    // 5. Space on a button must NOT be hijacked to scroll; external panes and visible dialogs must block scroll.
    const btnInStream = root.querySelector<HTMLButtonElement>(".timeline-result-scroll button");
    if (btnInStream) {
      btnInStream.focus();
      const topBeforeSpace = scroller.scrollTop;
      const spaceOnBtn = press(btnInStream, " ");
      assertEqual(spaceOnBtn.defaultPrevented, false, "Space on button must remain activatable");
      assertEqual(scroller.scrollTop, topBeforeSpace, "Space on button must not scroll transcript");
    }

    leftBtn.focus();
    const topBeforeLeft = scroller.scrollTop;
    assertEqual(press(leftBtn, "ArrowUp").defaultPrevented, false, "Left sidebar owns its arrow keys");
    assertEqual(scroller.scrollTop, topBeforeLeft);

    inspectorBtn.focus();
    assertEqual(press(inspectorBtn, "ArrowUp").defaultPrevented, false, "Inspector pane owns its arrow keys");
    assertEqual(scroller.scrollTop, topBeforeLeft);

    // Nested scrollable element inside scroller that can scroll up must not be hijacked.
    const nested = document.createElement("div");
    nested.style.cssText = "height:80px;overflow-y:auto";
    nested.innerHTML = `<div style="height:120px"></div><button type="button">inner</button><div style="height:280px"></div>`;
    scroller.lastElementChild?.append(nested);
    nested.scrollTop = 100;
    const nestedBtn = nested.querySelector("button")!;
    nestedBtn.focus({ preventScroll: true });
    assertTrue(nested.scrollTop > 0, "nested scrollable child starts scrolled down");
    assertEqual(press(nestedBtn, "ArrowUp").defaultPrevented, false, "nested scrollable child owns ArrowUp while scrollable");
    assertEqual(scroller.scrollTop, topBeforeLeft);
    nested.remove();

    // Visible dialog blocks scroll; aria-hidden dialog does not.
    const hiddenDialogWrap = document.createElement("div");
    hiddenDialogWrap.setAttribute("aria-hidden", "true");
    hiddenDialogWrap.innerHTML = `<div role="dialog" style="width:100px;height:100px">hidden</div>`;
    document.body.append(hiddenDialogWrap);
    (document.activeElement as HTMLElement | null)?.blur?.();
    const topBeforeHidden = scroller.scrollTop;
    assertEqual(press(document.body, "ArrowUp").defaultPrevented, true, "aria-hidden dialog must not block scroll");
    assertEqual(scroller.scrollTop, Math.max(0, topBeforeHidden - 40));
    hiddenDialogWrap.remove();

    const visibleDialog = document.createElement("div");
    visibleDialog.setAttribute("role", "dialog");
    visibleDialog.style.cssText = "position:fixed;inset:0;width:200px;height:200px";
    document.body.append(visibleDialog);
    const topBeforeVisible = scroller.scrollTop;
    assertEqual(press(document.body, "ArrowUp").defaultPrevented, false, "visible dialog must block transcript scroll");
    assertEqual(scroller.scrollTop, topBeforeVisible);
    visibleDialog.remove();
  } finally {
    leftNav.remove();
    inspector.remove();
    dispose();
    root.remove();
  }
}

export async function runBrowserTest(): Promise<string[]> {
  window.fetch = async () => new Response("{}", { headers: { "Content-Type": "application/json" } });
  hoxiAPI.commitWorktree = async () => { throw new Error("Unexpected real commit"); };
  hoxiAPI.pushWorktree = async () => { throw new Error("Unexpected real push"); };
  const results: string[] = [];
  for (const [name, run] of [
    ["changing or closing Cmd+K cancels pending recall", testPaletteCancellation],
    ["historical footers ignore worktree changes", testHistoricalDiffSubscriptions],
    ["commit input survives late and superseded AI results", testCommitInput],
    ["enhancement stays bound to the session and unchanged draft", testEnhancement],
    ["export errors never save partial files; retry saves full JSON and Markdown", testExport],
    ["message focus cancels stale work and preserves valid navigation", testNavigation],
    ["background memory relief preserves streamed updates, edits and reading position", testBackgroundMemory],
    ["cross-surface deep link resolves after the target is indexed", testDeepLinkWithLateSessionIndex],
    ["a streamed table shows only whole rows", testStreamedTableRowsAppearWhole],
    ["scrolling up reveals earlier turns across folded tool runs and compensates scrollTop", testScrollUpRevealsEarlierTurnsWithoutBlankTop],
    ["keyboard arrow and page keys scroll the transcript without mouse while preserving inputs and panes", testKeyboardScrollWithoutMouse],
  ] as const) { await run(); results.push(name); }
  return results;
}
