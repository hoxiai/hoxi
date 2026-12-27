import { batch, Show } from "solid-js";
import { render } from "solid-js/web";
import { AssistantTurnFooter } from "../components/timeline/AssistantTurnFooter";
import Composer from "../components/timeline/Composer";
import MessageStream from "../components/timeline/MessageStream";
import { configureFileNavigation } from "../components/inspector/file-navigation";
import { surfaceExtension } from "../components/layout/surface-extension";
import PierreDiffViewer from "../components/inspector/PierreDiffViewer";
import { t } from "../i18n";
import { hoxiAPI } from "../services/api";
import { appSettings, setAppSettings } from "../store/settings";
import {
  dispatchSessionPrompt, forgetSessionDiffReview, runIndependentDiffReview,
  setSurfaceMode, setWorkspace, setWorktreeVerifyState, startNewThreadDraft, toggleDiffFilesBatch, workspace, type MessageTurn,
} from "../store/workspace";
import { assertDeepEqual, assertEqual, assertTrue } from "./test-harness";
import "../styles.css";

const frame = () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));

async function checkDraftIsolation(results: string[]) {
  const dir = "/overlap";
  const isolated = `${dir}/.hoxi/worktrees/ses_one_off`;
  const peer = { id: "ses_peer", directory: dir, title: "Peer", time: { created: 1, updated: 2 } };
  const model = { providerID: "stub", modelID: "gpt-5" };
  setAppSettings("defaultSandboxMode", "local");
  setWorkspace({ activeSessionID: null, rootDir: dir, sessions: [peer], inspectorOpen: false,
    defaultAI: { agent: "build", model, effort: "" } });
  setWorkspace("statusBySession", peer.id, { type: "busy" });
  const creates: (string | undefined)[] = [];
  const sends: (string | undefined)[] = [];
  let release!: () => void;
  const delayed = new Promise<void>((resolve) => { release = resolve; });
  hoxiAPI.createSession = async (_, directory, options) => {
    creates.push(options?.sandboxMode);
    if (creates.length === 1) return { ...peer, id: "ses_local_fallback", directory: `${dir}/other`,
      managed: true, runtime: "native", sandboxMode: "local" };
    if (creates.length === 4) await delayed;
    const id = creates.length === 2 ? "ses_rejected" : creates.length === 4 ? "ses_delayed" : "ses_one_off";
    return { ...peer, id, directory: options?.sandboxMode === "worktree" ? isolated : directory,
      managed: true, runtime: "native", sandboxMode: options?.sandboxMode };
  };
  hoxiAPI.getWorktreeStatus = async (id) => ({ sessionID: id, directory: isolated, isolated: true,
    dirty: false, changedFiles: 0, uncommittedLines: 0, additions: 0, deletions: 0 });
  hoxiAPI.getSessionDiff = async () => [];
  const deleted: string[] = [];
  hoxiAPI.deleteSession = async (id) => { deleted.push(id); };
  hoxiAPI.sendPromptAsync = async (id, _text, options) => {
    sends.push(options?.directory);
    if (id === "ses_rejected") throw new Error("HTTP 400: rejected");
  };
  hoxiAPI.summarizeSessionTitle = async () => ({ ok: false, title: "" });
  const host = document.createElement("div");
  document.body.append(host);
  const dispose = render(() => <Composer />, host);
  const byText = (label: string) => Array.from(host.querySelectorAll("button")).find((el) => el.textContent?.trim() === label);
  const sandboxTrigger = () => host.querySelector<HTMLButtonElement>('[data-testid="sandbox-pill-trigger"]');
  const sandboxPopover = () => host.querySelector<HTMLElement>('[data-testid="sandbox-popover"]');
  const isSandboxMenuOpen = () => {
    const el = sandboxPopover();
    return Boolean(el && el.dataset.state !== "exit" && el.dataset.state !== "closed");
  };
  const peersDot = () => host.querySelector('[data-testid="sandbox-concurrent-peers-dot"]');
  const peersNotice = () => host.querySelector('[data-testid="sandbox-concurrent-peers-notice"]');
  const shelfHasSharedBranchText = () =>
    Array.from(host.querySelectorAll("*")).some(
      (el) =>
        el.children.length === 0 &&
        !el.closest('[data-testid="sandbox-popover"]') &&
        (el.textContent || "").includes(t("timeline.sharedBranchActivePill", { count: 1 }))
    );
  const openSandboxMenu = () => {
    if (!isSandboxMenuOpen()) sandboxTrigger()!.click();
  };
  const clickDraftIsolate = () => {
    openSandboxMenu();
    byText(t("tasks.draftIsolate"))!.click();
  };
  const send = () => Array.from(host.querySelectorAll("button")).find((el) => el.title.startsWith(`${t("timeline.send")} (`))!.click();
  try {
    await frame();
    assertTrue(!shelfHasSharedBranchText() && !isSandboxMenuOpen(), "concurrent peer notice must stay folded out of ComposerShelf");
    assertTrue(!!peersDot(), "sandbox pill should show a compact dot for concurrent local peers");
    assertTrue(sandboxTrigger()!.title.includes(t("timeline.sharedBranchActiveTooltip", { titles: peer.title })));
    clickDraftIsolate();
    assertEqual(appSettings.defaultSandboxMode, "local");
    assertEqual(creates.length, 0);
    assertTrue(!peersDot());
    byText(t("tasks.draftUseShared"))!.click();
    assertTrue(!!peersDot());
    clickDraftIsolate();
    startNewThreadDraft();
    assertTrue(!byText(t("tasks.draftUseShared")) && !!peersDot(), "new drafts must not inherit an earlier choice");
    clickDraftIsolate();
    setWorkspace("rootDir", "/different");
    assertTrue(!byText(t("tasks.draftUseShared")) && !peersDot() && !byText(t("tasks.draftIsolate")));
    setWorkspace("rootDir", dir);
    clickDraftIsolate();
    setWorkspace("statusBySession", peer.id, { type: "idle" });
    assertTrue(!!byText(t("tasks.draftUseShared")));
    assertEqual(sends.length, 0);
    results.push("one-off isolation is folded into the sandbox pill, reversible, draft-scoped and never changes settings or creates a session on click");
    const field = host.querySelector("textarea")!;
    field.value = "Update tests";
    field.dispatchEvent(new Event("input", { bubbles: true }));
    send(); await frame();
    assertDeepEqual(creates, ["worktree"]);
    assertDeepEqual(deleted, ["ses_local_fallback"]);
    assertEqual(sends.length, 0);
    assertEqual(field.value, "Update tests");
    assertTrue(!!byText(t("tasks.draftUseShared")));
    send(); await frame();
    assertDeepEqual(creates, ["worktree", "worktree"]);
    assertDeepEqual(deleted, ["ses_local_fallback", "ses_rejected"]);
    assertDeepEqual(sends, [isolated]);
    assertEqual(workspace.activeSessionID, null);
    assertTrue(!!byText(t("tasks.draftUseShared")), "transport rejection silently reverted to local mode");
    assertEqual(field.value, "Update tests");
    send(); await frame();
    assertDeepEqual(sends, [isolated, isolated]);
    assertEqual(workspace.activeSessionID, "ses_one_off");
    assertEqual(appSettings.defaultSandboxMode, "local");
    results.push("setup and transport failures preserve the draft without a local fallback, and retry sends only to the worktree");
    startNewThreadDraft();
    setWorkspace("statusBySession", peer.id, { type: "busy" });
    clickDraftIsolate();
    field.value = "Isolate this one";
    field.dispatchEvent(new Event("input", { bubbles: true }));
    send(); await frame();
    assertEqual(creates.length, 4);
    startNewThreadDraft();
    field.value = "Keep the new draft";
    field.dispatchEvent(new Event("input", { bubbles: true }));
    release(); await frame();
    assertEqual(workspace.activeSessionID, null);
    assertEqual(field.value, "Keep the new draft");
    assertDeepEqual(sends, [isolated, isolated, isolated]);
    assertTrue(!byText(t("tasks.draftUseShared")));
    results.push("late worktree provisioning cannot activate over or erase a newer draft in the same directory");
    const busyLocal = { id: "ses_busy_local", directory: dir, title: "Current", sandboxMode: "local" as const, time: { created: 2, updated: 3 } };
    setWorkspace("sessions", [peer, busyLocal]);
    setWorkspace("activeSessionID", busyLocal.id);
    setWorkspace("statusBySession", busyLocal.id, { type: "busy" });
    await frame();
    assertTrue(!shelfHasSharedBranchText() && !isSandboxMenuOpen());
    assertTrue(!!peersDot());
    openSandboxMenu();
    assertTrue(!!peersNotice() && !byText(t("timeline.sharedBranchIsolateBtn")), "busy sessions keep concurrent peer details inside the sandbox menu without an unavailable switch button");
    sandboxTrigger()!.click();
    setWorkspace("statusBySession", busyLocal.id, { type: "idle" });
    setWorkspace("activeSessionID", null);
    setWorkspace("sessions", [peer]);
    const originalFetch = window.fetch;
    const originalStage = hoxiAPI.stageWorkspaceFile;
    const url = `/api/hoxi/file/content?path=inputs%2Fclip.wav&directory=${encodeURIComponent(dir)}&raw=1`;
    const attachments = [{ type: "file" as const, filename: "clip.wav", mime: "audio/wav", url }];
    const nextURL = url.replace(encodeURIComponent(dir), encodeURIComponent(isolated));
    try {
      window.fetch = async (input) => String(input).includes("/api/hoxi/file/content?")
        ? new Response("clip", { headers: { "Content-Type": "audio/wav" } }) : new Response("{}");
      let sentURL = "";
      hoxiAPI.createSession = async () => ({ ...peer, id: "ses_media", directory: isolated, managed: true, runtime: "native", sandboxMode: "worktree" });
      hoxiAPI.sendPromptAsync = async (_, __, opts) => { sentURL = opts?.attachments?.[0].url ?? ""; };
      hoxiAPI.stageWorkspaceFile = async (target, file) => {
        assertEqual(target, isolated); assertEqual(await file.text(), "clip");
        return { ok: true, path: "inputs/clip.wav", url: nextURL };
      };
      await dispatchSessionPrompt("Transcribe", null, { directory: dir, attachments, draftOrigin: { isolated: true, ownsDraft: () => !workspace.activeSessionID } });
      assertEqual(sentURL, nextURL); assertEqual(attachments[0].url, url);
      startNewThreadDraft(); sentURL = "";
      hoxiAPI.createSession = async () => ({ ...peer, id: "ses_bad_media", directory: isolated, managed: true, runtime: "native", sandboxMode: "worktree" });
      hoxiAPI.stageWorkspaceFile = async () => ({ ok: false, error: "cannot stage" });
      let rejected = false;
      try { await dispatchSessionPrompt("Transcribe", null, { directory: dir, attachments, draftOrigin: { isolated: true, ownsDraft: () => true } }); }
      catch (e) { rejected = e instanceof Error && e.message === "cannot stage"; }
      assertTrue(rejected && !sentURL && deleted.includes("ses_bad_media"));
      assertEqual(workspace.activeSessionID, null);
      results.push("isolated inputs are re-staged before send; failure preserves the source and prevents dispatch");
    } finally { window.fetch = originalFetch; hoxiAPI.stageWorkspaceFile = originalStage; }
  } finally { dispose(); host.remove(); }
}

async function checkLiveGuidance(results: string[]) {
  const sid = "ses_wait";
  const child = "ses_wait_child";
  const time = { created: 1, updated: 1 };
  const session = { id: sid, directory: "/probe", title: "Wait", time };
  setWorkspace({ activeSessionID: sid, rootDir: session.directory, sessions: [session, { ...session, id: child, parentID: sid }],
    inspectorOpen: false, bootstrappingSessions: false });
  setWorkspace("messagesBySession", sid, [{ info: { id: "msg_wait", sessionID: sid, role: "user", time: { created: Date.now() } },
    parts: [{ id: "prt_wait", messageID: "msg_wait", sessionID: sid, type: "text", text: "Check" }] }]);
  setWorkspace("statusBySession", sid, { type: "busy" });
  setWorkspace("stalledSinceBySession", sid, Date.now() - 120000);
  const host = document.createElement("div");
  host.style.cssText = "display:flex; flex-direction:column; height:600px";
  document.body.append(host);
  const dispose = render(() => <MessageStream />, host);
  const stalled = () => host.querySelector('[data-component="execution-stalled"]');
  const issue = () => host.querySelector<HTMLButtonElement>('[data-component="repeated-tool-failure"]');
  try {
    await frame();
    assertTrue(!!stalled());
    setWorkspace("pendingQuestions", [{ id: "que_wait", sessionID: child, questions: [] }]);
    assertTrue(!stalled() && host.textContent!.includes(t("tasks.waitQuestion")));
    setWorkspace("pendingPermissions", [{ id: "per_wait", sessionID: child, metadata: {}, permission: "edit", patterns: [], always: [] }]);
    assertTrue(!stalled() && host.textContent!.includes(t("tasks.waitBoth")));
    setWorkspace("pendingQuestions", []);
    assertTrue(!stalled() && host.textContent!.includes(t("timeline.waitingApprovalBadge")));
    setWorkspace("pendingPermissions", []);
    assertTrue(!!stalled());
    results.push("child questions and approvals replace thinking and suppress the watchdog warning only while pending");
    setWorkspace("stalledSinceBySession", sid, 0);
    const parts = [1, 2, 3].map((n) => ({ type: "tool" as const, tool: "bash", id: `prt_step${n}`, callID: `call${n}`,
      sessionID: sid, messageID: "msg_steps", state: { status: "completed" as const, input: { command: "run checks" },
        output: "error", title: "run checks", metadata: { exit: 2 }, time: { start: 2 * n, end: 2 * n + 1 } } }));
    setWorkspace("messagesBySession", sid, 1, { info: { role: "assistant", id: "msg_steps", sessionID: sid, time: { created: 2 } }, parts });
    await frame();
    assertTrue(!!issue(), "repeated shell result missing");
    setWorkspace("pendingQuestions", [{ id: "que_wait", sessionID: child, questions: [] }]);
    assertTrue(!issue() && host.textContent!.includes(t("tasks.waitQuestion")));
    setWorkspace("pendingQuestions", []);
    issue()!.click(); await frame();
    assertTrue(!!host.querySelector('[data-activity-group] button[aria-expanded="true"]'));
    setWorkspace("messagesBySession", sid, 1, "parts", [...parts, { ...parts[0], id: "prt_success", callID: "next",
      state: { ...parts[0].state, metadata: { exit: 0 }, time: { start: 8, end: 9 } } }]);
    assertTrue(!issue());
    results.push("repeated nonzero exits link to the current step and clear on progress");
  } finally { dispose(); host.remove(); }
}

async function checkWorkResults(results: string[]) {
  const sid = "ses_result";
  const directory = "/workspace/reports";
  const path = "out/weekly.md";
  configureFileNavigation({ ...surfaceExtension, enabled: true, preferFilePreview: true });
  setSurfaceMode("work", { persist: false });
  setWorkspace({ rootDir: directory, activeSessionID: sid, activeMode: "build", inspectorOpen: false,
    sessions: [{ id: sid, title: "Report", surface: "work", directory, time: { created: 1, updated: 2 } }] });
  const turns: MessageTurn[] = [
    { info: { id: "msg_work_user", role: "user", sessionID: sid, time: { created: 1 } }, parts: [] },
    { info: { id: "msg_work", role: "assistant", sessionID: sid, time: { created: 2, completed: 3 }, finish: "stop" },
      parts: [path, "out/missing.md", "../outside.md"].map((filePath, i) => ({
        type: "tool", tool: "write", id: `prt_written${i}`, messageID: "msg_work", sessionID: sid, callID: `write${i}`,
        state: { status: "completed", input: { filePath, content: "private report" }, title: "", output: "", metadata: {}, time: { start: 2, end: 3 } },
      })) },
  ];
  setWorkspace("messagesBySession", sid, turns);
  const reads: string[] = [];
  const revealed: Parameters<typeof hoxiAPI.openExternalFile>[] = [];
  const fills: unknown[] = [];
  const onFill = (e: Event) => { fills.push((e as CustomEvent).detail); };
  window.addEventListener("hoxi:composer-fill", onFill);
  hoxiAPI.readFileContent = async (file, dir, id) => {
    reads.push(file);
    if (file !== path || dir !== directory || id !== sid) throw new Error("unavailable");
    return { type: "text", content: "", size: 123 };
  };
  hoxiAPI.openExternalFile = async (...args) => {
    revealed.push(args);
    return { ok: true, path: args[0], action: args[1]?.action ?? "open" };
  };
  const host = document.createElement("div");
  document.body.append(host);
  const dispose = render(() => <AssistantTurnFooter info={turns[1].info} parts={turns[1].parts} turns={turns}
    turnIndex={1} latestUserIndex={0} />, host);
  const references = () => Array.from(host.querySelectorAll("button")).filter((el) => el.textContent === t("tasks.referenceResult"));
  try {
    for (let i = 0; i < 30 && !references().length; i++) await frame();
    assertEqual(references().length, 1, "only the confirmed session file should be available");
    assertTrue(!reads.includes("../outside.md"));
    assertEqual(revealed.length, 0);
    const before = reads.length;
    references()[0].click();
    assertDeepEqual(fills, [{ contexts: [{ version: 1, items: [{ kind: "quote", title: "weekly.md", content: path }] }], appendContexts: true }]);
    host.querySelector<HTMLButtonElement>(`button[title="${t("inspector.files.revealInFinder")}"]`)!.click();
    assertEqual(revealed[0][0], `${directory}/${path}`);
    assertEqual(revealed[0][1]?.sessionID, sid);
    assertEqual(revealed[0][1]?.directory, directory);
    assertEqual(revealed[0][1]?.action, "reveal");
    assertEqual(reads.length, before);
    assertTrue(!host.querySelector("[data-turn-guide]"));
    setWorkspace("activeSessionID", "ses_other");
    assertEqual(references().length, 0);
    results.push("verified Work results reveal the exact file or append only its relative path, never its content or a send request");
  } finally {
    dispose(); host.remove(); window.removeEventListener("hoxi:composer-fill", onFill);
    setSurfaceMode("code", { persist: false }); configureFileNavigation(surfaceExtension);
  }
}

export async function runBrowserTest(): Promise<string[]> {
  const results: string[] = [];
  const sid = "ses_guide_browser";
  const directory = "/probe";
  const file = { file: "src/task.ts", before: "old", after: "new", additions: 1, deletions: 1 };
  const other = { ...file, file: "src/other.ts" };
  const turns: MessageTurn[] = [
    { info: { id: "msg_user", role: "user", sessionID: sid, time: { created: 1 } }, parts: [] },
    {
      info: { id: "msg_done", role: "assistant", sessionID: sid, time: { created: 2, completed: 3 }, finish: "stop" },
      parts: [{
        id: "prt_edit", messageID: "msg_done", sessionID: sid, type: "tool", tool: "edit", callID: "edit",
        state: { status: "completed", input: { filePath: `${directory}/${file.file}`, oldString: "old", newString: "new" },
          output: "Updated", title: "Edit task", metadata: { filediff: file }, time: { start: 2, end: 3 } },
      }],
    },
  ];
  const session = { id: sid, title: "Fixture", directory, time: { created: 1, updated: 3 } };
  const meta = { sessionID: sid, directory, isolated: false, dirty: true, createdAt: "now",
    changedFiles: 1, uncommittedLines: 2, additions: 1, deletions: 1 };
  const commits: Parameters<typeof hoxiAPI.commitWorktree>[] = [];
  const dismissedAwaiting: Array<[string, string | undefined]> = [];
  let forbidden = 0;
  const unexpected = async (): Promise<never> => { forbidden++; throw new Error("Unexpected execution"); };
  window.fetch = async () => new Response("{}", { headers: { "Content-Type": "application/json" } });
  hoxiAPI.generateCommitMessage = unexpected;
  hoxiAPI.reviewWorktreeDiff = unexpected;
  hoxiAPI.runWorktreeVerify = unexpected;
  hoxiAPI.sendPromptAsync = unexpected;
  hoxiAPI.pushWorktree = unexpected;
  const idle = { sessionID: sid, directory, setupStatus: "none", runStatus: "idle" };
  hoxiAPI.getWorktreeVerifyStatus = async () => idle;
  hoxiAPI.getWorktreeStatus = async () => meta;
  hoxiAPI.getSessionDiff = async () => [file];
  hoxiAPI.getWorktreeDiff = async () => [file, other];
  hoxiAPI.dismissSessionAwaitingReply = async (id, dir) => {
    dismissedAwaiting.push([id, dir]);
    return { ...session, awaitingReply: false };
  };
  hoxiAPI.commitWorktree = async (...args) => {
    commits.push(args);
    throw new Error("Fixture rejected commit");
  };
  batch(() => {
    setWorkspace({ rootDir: directory, activeSessionID: sid, activeMode: "build", connected: true,
      sessions: [session], inspectorOpen: false, inspectorTab: "files", diffScope: "worktree",
      connectedProviders: ["stub"], providers: [{ id: "stub", name: "Stub", models: { "gpt-5": { id: "gpt-5", name: "Test" } } }],
    });
    setWorkspace("statusBySession", sid, { type: "idle" });
    setWorkspace("worktreeBySession", sid, meta);
    setWorkspace("diffsBySession", sid, [file]);
    setWorkspace("worktreeDiffsBySession", sid, [file]);
    setWorkspace("messagesBySession", sid, turns);
  });
  const host = document.createElement("div");
  host.style.cssText = "width:440px;height:720px";
  document.body.append(host);
  const dispose = render(() => <>
    <AssistantTurnFooter info={turns[1].info} parts={turns[1].parts} turns={turns} turnIndex={1} latestUserIndex={0} />
    <Show when={workspace.inspectorOpen}><PierreDiffViewer /></Show>
  </>, host);
  const click = (selector: string) => {
    const el = host.querySelector<HTMLButtonElement>(selector);
    if (!el || el.disabled) throw new Error(`Missing or disabled: ${selector}`);
    el.click();
  };
  const field = () => host.querySelector<HTMLInputElement>("#diff-commit-editor input")!;
  const submit = () => field().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
  try {
    await frame();
    const edit = turns[1].parts[0];
    const todos = [{ content: "Draft", status: "completed" }, { content: "Check links", status: "pending" }];
    setWorkspace("messagesBySession", sid, 1, "parts", [edit, {
      id: "prt_list", messageID: "msg_done", sessionID: sid, type: "tool", tool: "todowrite", callID: "list",
      state: { status: "completed", input: { todos }, output: "", title: "", metadata: {}, time: { start: 2, end: 3 } },
    }]);
    const checklist = '[data-turn-guide="checklist"]';
    click(`${checklist} button[aria-expanded="false"]`);
    assertDeepEqual(Array.from(host.querySelectorAll(`${checklist} li`), (el) => el.textContent), ["Check links"]);
    click(`${checklist} button[aria-expanded="true"]`);
    assertEqual(host.querySelector(`${checklist} ul`), null);
    assertEqual(workspace.inspectorOpen, false);
    assertEqual(forbidden, 0);
    results.push("unfinished checklist items take priority and expand locally without opening Git");

    setWorkspace("messagesBySession", sid, 1, "parts", [edit]);
    const failed = { ...idle, testCommand: "npm test", lastTestStatus: "failed", lastTestCommand: "npm run old" };
    hoxiAPI.getWorktreeVerifyStatus = async () => failed;
    setWorktreeVerifyState(sid, failed);
    click('[data-turn-guide="staleTests"] [data-guide-action="files"]');
    await frame();
    assertTrue(host.textContent!.includes(t("inspector.diffs.verifyGatePassedStale")));
    assertTrue(!host.textContent!.includes(t("inspector.diffs.verifyGateFixBtn")));
    const current = { ...failed, lastTestCommand: failed.testCommand };
    setWorktreeVerifyState(sid, current);
    assertTrue(host.textContent!.includes(t("inspector.diffs.verifyGateFixBtn")));
    setWorktreeVerifyState(sid, { ...current, testStale: true });
    assertTrue(!host.textContent!.includes(t("inspector.diffs.verifyGateFixBtn")));
    assertEqual(forbidden, 0);
    results.push("stale failures cannot offer AI repair after changes to files or the test command");

    hoxiAPI.getWorktreeVerifyStatus = async () => idle;
    setWorktreeVerifyState(sid, idle);
    setWorkspace({ inspectorOpen: false, diffScope: "worktree" });
    assertTrue(!!host.querySelector('[data-turn-guide="prepare"]'));
    click('[data-guide-action="review"]');
    await frame();
    assertEqual(workspace.diffScope, "session");
    assertTrue(host.textContent!.includes(t("inspector.diffs.reviewRunBtn")));
    assertEqual(forbidden, 0);
    results.push("opening independent review does not send a prompt, start a review or run a command");

    hoxiAPI.reviewWorktreeDiff = async () => ({ ok: true, findings: [
      { id: "old", file: file.file, severity: "critical", title: "Check input", detail: "Example" },
    ] });
    await runIndependentDiffReview({ sessionID: sid, scope: "session", diffs: [file], model: { providerID: "stub", modelID: "gpt-5" } });
    hoxiAPI.reviewWorktreeDiff = unexpected;
    const buttonByLabel = (label: string) => Array.from(host.querySelectorAll<HTMLButtonElement>("button"))
      .find((button) => button.textContent?.trim() === label)!;
    const repair = () => buttonByLabel(t("inspector.diffs.reviewSendFixBtn", { count: 1 }));
    assertEqual(repair().disabled, false);
    toggleDiffFilesBatch(sid, [file.file], false);
    assertEqual(repair().disabled, true);
    assertEqual(buttonByLabel(t("inspector.diffs.reviewRerunBtn")).disabled, true);
    toggleDiffFilesBatch(sid, [file.file], true);
    setWorkspace("diffsBySession", sid, [{ ...file, stamp: "updated" }]);
    assertEqual(repair().disabled, true);
    assertEqual(forbidden, 0);
    forgetSessionDiffReview(sid);
    setWorkspace("diffsBySession", sid, [file]);
    results.push("empty selections and stale review findings cannot trigger AI fixes");

    setWorkspace({ inspectorOpen: false, diffScope: "worktree" });
    click('[data-guide-action="draft"]');
    await frame();
    assertEqual(workspace.diffScope, "session");
    assertTrue(field().value.includes("task"), "local draft missing");
    assertEqual(field().tabIndex, 0);
    assertTrue(host.textContent!.includes(t("inspector.diffs.sessionCommitNotice")));
    assertEqual(commits.length, 0);
    assertEqual(forbidden, 0);
    results.push("prepare opens a scoped local draft without any AI or Git mutation");

    field().value = "fix: my draft";
    field().dispatchEvent(new InputEvent("input", { bubbles: true }));
    click('[data-guide-action="draft"]');
    setWorkspace("sessions", [{ ...session, id: "unrelated" }, session]);
    assertEqual(field().value, "fix: my draft", "reordering unrelated sessions must preserve input");
    setWorkspace("messagesBySession", sid, [...turns, { info: { ...turns[0].info, id: "msg_followup" }, parts: [] }]);
    submit();
    assertEqual(commits.length, 0, "a new turn must invalidate the old draft even for the same paths");
    assertTrue(!!host.querySelector("#diff-commit-editor > button.underline"));
    setWorkspace("messagesBySession", sid, turns);
    setWorkspace("worktreeDiffsBySession", sid, [file, other]);
    submit();
    await frame();
    assertEqual(commits[0][0], sid);
    assertEqual(commits[0][1], "fix: my draft");
    assertEqual(commits[0][2]?.directory, directory);
    assertDeepEqual(commits[0][2]?.files, [file.file]);
    assertEqual(commits[0][2]?.push, false);
    assertTrue(host.querySelector('[role="alert"]')?.textContent?.includes("Fixture rejected") === true);
    results.push("a single session file never widens to the dirty tree; rejected commits preserve the draft");

    setWorkspace("diffsBySession", sid, [file, other]);
    submit();
    await frame();
    assertEqual(commits.length, 1, "live refresh silently widened the draft");
    click("#diff-commit-editor > button.underline");
    submit();
    await frame();
    assertDeepEqual(commits[1][2]?.files, [file.file, other.file]);
    toggleDiffFilesBatch(sid, [other.file], false);
    click("#diff-commit-editor > button.underline");
    submit();
    await frame();
    assertDeepEqual(commits[2][2]?.files, [file.file]);
    toggleDiffFilesBatch(sid, [file.file], false);
    submit();
    await frame();
    assertEqual(commits.length, 3);
    assertEqual(forbidden, 0);
    results.push("session select-all, subset and empty selections keep their explicit scope");

    setWorkspace("activeSessionID", "ses_other");
    await frame();
    assertEqual(host.querySelector("[data-turn-guide]"), null);
    assertEqual(field().value, "");
    assertEqual(field().tabIndex, -1);
    setWorkspace("activeSessionID", sid);
    setWorkspace("statusBySession", sid, { type: "busy" });
    assertEqual(host.querySelector("[data-turn-guide]"), null);
    setWorkspace("statusBySession", sid, { type: "idle" });
    setWorkspace("awaitingReplyBySession", sid, true);
    assertEqual(host.querySelector("[data-turn-guide]"), null);
    assertTrue(!!host.querySelector('[data-testid="turn-dismiss-awaiting"]'), "latest turn footer should offer a quiet mark-handled button while awaiting reply");
    setWorkspace("pendingQuestions", [{ id: "que_await", sessionID: sid, questions: [] }]);
    assertEqual(host.querySelector('[data-testid="turn-dismiss-awaiting"]'), null);
    setWorkspace("pendingQuestions", []);
    click('[data-testid="turn-dismiss-awaiting"]');
    await frame();
    assertDeepEqual(dismissedAwaiting, [[sid, directory]]);
    assertEqual(workspace.awaitingReplyBySession[sid], false);
    assertEqual(host.querySelector('[data-testid="turn-dismiss-awaiting"]'), null);
    assertTrue(!!host.querySelector("[data-turn-guide]"), "clearing awaitingReply restores next-step guidance");
    click('[data-turn-guide] button[aria-label]');
    assertEqual(host.querySelector("[data-turn-guide]"), null);
    assertEqual(forbidden, 0);
    results.push("session changes, new execution and dismissals remove obsolete actions");

    toggleDiffFilesBatch(sid, [file.file, other.file], true);
    const child = { ...file, repo: "app", repoDir: directory + "/app", file: "app/main.ts" };
    const external = { ...file, repo: "ext", repoDir: "/elsewhere/ext", file: "ext/main.ts" };
    setWorkspace("diffsBySession", sid, [child, external]);
    await frame();
    const buttons = Array.from(host.querySelectorAll<HTMLButtonElement>("button")).filter((b) =>
      b.textContent?.trim() === t("inspector.diffs.repoCommitAction"));
    assertEqual(buttons.length, 2);
    for (const button of buttons) {
      button.click();
      const input = button.closest(".rounded-xl")!.querySelector<HTMLInputElement>("input[type=text]")!;
      input.value = "fix: child";
      input.dispatchEvent(new InputEvent("input", { bubbles: true }));
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
      await frame();
    }
    assertEqual(commits.length, 4);
    assertDeepEqual(commits[3][2]?.files, ["app/main.ts"]);
    assertEqual(commits[3][2]?.directory, directory);
    assertTrue(host.textContent!.includes(t("inspector.diffs.commitScopeInvalid")));
    results.push("nested repositories retain their session binding and external paths cannot alias local files");

    setWorkspace("diffsBySession", sid, [external, { ...child, stamp: "changed" }]);
    await frame();
    const card = buttons[0].closest(".rounded-xl")!;
    const draft = card.querySelector<HTMLInputElement>("input[type=text]")!;
    assertTrue(draft.isConnected, "a status refresh remounted the repository card");
    assertEqual(draft.value, "fix: child");
    assertTrue(!!card.querySelector("button.underline"));
    draft.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    assertEqual(commits.length, 4);
    assertEqual(forbidden, 0);
    results.push("reordering repositories keeps manual text and changed snapshots require reconfirmation");
  } finally {
    dispose();
    host.remove();
  }
  await checkLiveGuidance(results);
  await checkWorkResults(results);
  assertEqual(forbidden, 0);
  await checkDraftIsolation(results);
  assertEqual(forbidden, 0);
  return results;
}
