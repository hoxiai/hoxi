import { createRoot, createSignal } from "solid-js";
import { render } from "solid-js/web";
import { unwrap } from "solid-js/store";
import Composer from "../components/timeline/Composer";
import MessageStream from "../components/timeline/MessageStream";
import { createImageAttachments, createPasteCollapse, createSessionDraftSync } from "../components/timeline/composer-hooks";
import { hoxiAPI } from "../services/api";
import type { SideChatResponse } from "../services/side-chat-api";
import { t } from "../i18n";
import { setWorkspace, workspace, type MessageTurn } from "../store/workspace-state";
import {
  clearLocalPromptHistory,
  clearSessionGoal,
  clearSessionSideChat,
  closeSideChat,
  dispatchSessionPrompt,
  drainNextQueuedPrompt,
  enqueueSessionPrompt,
  sessionGoal,
  setActiveAgent,
  setSessionPendingSteer,
  sideChatEntriesFor,
  sideChatOpen,
  startNewThreadDraft,
  submitSessionPrompt,
  submitSideChatQuestion,
  syncPendingQuestions,
} from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";
import "../styles.css";

const frame = () => new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve())));
function deferred<T>() {
  let resolve!: (value: T) => void, reject!: (error: Error) => void;
  const promise = new Promise<T>((yes, no) => { resolve = yes; reject = no; });
  return { promise, resolve, reject };
}
let nextFixture = 0;
function fixture() {
  const sid = `ses_send_${++nextFixture}`, other = `${sid}_other`, ref = `${sid}_reference`;
  const model = { providerID: "probe", modelID: "mini" };
  setWorkspace({ rootDir: "/probe", activeSessionID: sid, connected: true,
    providers: [{ id: "probe", name: "Probe", models: { mini: { id: "mini" } } }],
    sessions: [sid, other, ref].map((id) => ({ id, title: "Send fixture", directory: `/probe/${id}`, time: { created: 1, updated: 1 } })),
  });
  for (const id of [sid, other]) {
    setWorkspace("aiBySession", id, { model, agent: "build", effort: "" });
    setWorkspace("statusBySession", id, { type: "idle" });
    setWorkspace("messagesBySession", id, [{
      info: { id: `msg_prior_${id}`, sessionID: id, role: "user", time: { created: 1 } },
      parts: [{ id: `prt_prior_${id}`, messageID: `msg_prior_${id}`, sessionID: id, type: "text", text: "Previous request" }],
    }]);
  }
  hoxiAPI.getMessages = async (id) => structuredClone(unwrap(workspace.messagesBySession[id] ?? []));
  hoxiAPI.getSessionDiff = async () => [];
  hoxiAPI.getWorktreeDiff = async () => [];
  const reference: MessageTurn[] = [{
    info: { id: `msg_${ref}`, sessionID: ref, role: "assistant", time: { created: 2, completed: 3 } },
    parts: [{ id: `prt_${ref}`, messageID: `msg_${ref}`, sessionID: ref, type: "text", text: "Referenced design details" }],
  }];
  return { sid, other, ref, reference };
}
function composer() {
  const host = document.createElement("div"); host.style.width = "900px"; document.body.append(host);
  const dispose = render(() => <Composer />, host);
  const field = () => host.querySelector("textarea")!;
  return { host, field,
    type: (text: string) => { field().value = text; field().dispatchEvent(new Event("input", { bubbles: true })); },
    send: () => {
      const button = Array.from(host.querySelectorAll("button")).find((item) => item.title.startsWith(`${t("timeline.send")} (`));
      assertTrue(Boolean(button && !button.disabled), "fixture should allow sending"); button!.click();
    }, cleanup: () => { dispose(); host.remove(); },
  };
}

async function testSideChatDraft() {
  const { sid } = fixture();
  const listCommands = hoxiAPI.listCommands;
  hoxiAPI.listCommands = async () => [];
  const pending = deferred<SideChatResponse>();
  const first = submitSideChatQuestion(sid, "first", { askFn: () => pending.promise });
  closeSideChat();
  const c = composer();
  try {
    c.type("/btw second"); c.send(); await frame();
    assertEqual(c.field().value, "/btw second", "a busy side chat must keep the unsent question");
    assertTrue(c.host.textContent?.includes(t("timeline.sideChatBusy")));
    assertEqual(sideChatEntriesFor(sid).length, 1);
    c.type("/btw"); c.send(); await frame();
    assertTrue(sideChatOpen(), "opening the drawer without submitting is still allowed");
    assertEqual(c.field().value, "");
    closeSideChat();
    pending.resolve({ answer: "Done", providerID: "probe", modelID: "mini", durationMs: 1,
      snapshot: { tier: 1, turnsIncluded: 1, totalTurns: 1, bytes: 1 } });
    assertTrue(await first, "the original answer should finish before retry");
    c.type("/btw second"); await frame(); c.send(); await frame();
    assertEqual(sideChatEntriesFor(sid)[1]?.question, "second");
    assertEqual(c.field().value, "", "accepted side chat should clear its draft");
    assertTrue(!c.host.textContent?.includes(t("timeline.sideChatBusy")));
    closeSideChat();
    setWorkspace("activeSessionID", null); await frame();
    c.type("/btw before session"); c.send(); await frame();
    assertEqual(c.field().value, "/btw before session");
    assertTrue(c.host.textContent?.includes(t("timeline.sideChatNeedsSession")));
  } finally {
    hoxiAPI.listCommands = listCommands;
    closeSideChat();
    clearSessionSideChat(sid);
    c.cleanup();
  }
}

async function testQuestionDraftDuringPoll() {
  const { sid } = fixture();
  const original = hoxiAPI.listQuestions;
  const c = composer();
  try {
    const gate = deferred<void>();
    hoxiAPI.listQuestions = async () => { await gate.promise; return []; };
    const poll = syncPendingQuestions();
    const question = { id: "que_draft", sessionID: sid, directory: "/probe",
      questions: [{ header: "Test", question: "Choose", options: [{ label: "A", description: "" }] }] };
    setWorkspace("pendingQuestions", [question]); await frame();
    const custom = Array.from(c.host.querySelectorAll("button"))
      .find((b) => b.textContent?.includes(t("approval.customAnswerLabel")));
    assertTrue(Boolean(custom));
    custom!.click();
    const input = c.host.querySelector<HTMLInputElement>(`input[placeholder="${t("approval.customAnswerPlaceholder")}"]`)!;
    input.value = "unfinished answer";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    gate.resolve(); await poll;
    hoxiAPI.listQuestions = async () => [question];
    await syncPendingQuestions(); await frame();
    assertTrue(input.isConnected, "the original answer field should stay mounted");
    assertEqual(input.value, "unfinished answer");
  } finally {
    hoxiAPI.listQuestions = original;
    setWorkspace("pendingQuestions", []);
    c.cleanup();
  }
}

async function testInactiveFailure() {
  const { sid, other } = fixture();
  const request = deferred<void>(); let calls = 0;
  hoxiAPI.sendPromptAsync = async () => { calls++; return request.promise; };
  const c = composer();
  try {
    c.type("A failed draft"); c.send(); await frame();
    c.type("A newer unsent text");
    setWorkspace("activeSessionID", other); await frame(); c.type("B unrelated draft");
    request.reject(new Error("A send failed")); await frame();
    assertEqual(c.field().value, "B unrelated draft");
    assertTrue(!c.host.textContent?.includes("A send failed"), "A's failure must not appear in B");
    setWorkspace("activeSessionID", sid); await frame();
    assertEqual(c.field().value, "A failed draft\n\nA newer unsent text", "both failed and newer text must survive");
    assertTrue(c.host.textContent?.includes("A send failed"));
    hoxiAPI.sendPromptAsync = async () => { calls++; };
    c.send(); await frame();
    assertEqual(calls, 2); assertEqual(c.field().value, "");
    assertTrue(!c.host.textContent?.includes("A send failed"), "successful retry clears the old error");
  } finally { c.cleanup(); }
}

async function testUnmountFailure() {
  fixture(); const request = deferred<void>();
  hoxiAPI.sendPromptAsync = () => request.promise;
  const c = composer(); c.type("Draft sent before unmount"); c.send(); await frame(); c.cleanup();
  request.reject(new Error("Unmounted send failed")); await frame();
  const restored = composer();
  try {
    assertEqual(restored.field().value, "Draft sent before unmount");
    assertTrue(restored.host.textContent?.includes("Unmounted send failed"));
  } finally { restored.cleanup(); }
}

async function testReferencedSend() {
  const { sid, other, ref, reference } = fixture();
  const request = deferred<MessageTurn[]>(); let reads = 0;
  hoxiAPI.getMessages = async (id) => { if (id === ref) { reads++; return request.promise; } return []; };
  setWorkspace("reviewCommentsBySession", sid, [{ id: "review_a", file: "a.ts", line: 1, body: "ONLY_A_REVIEW", snippet: "" }]);
  setWorkspace("reviewCommentsBySession", other, [{ id: "review_b", file: "b.ts", line: 1, body: "ONLY_B_REVIEW", snippet: "" }]);
  const sent: Array<{ id: string; text: string }> = [];
  hoxiAPI.sendPromptAsync = async (id, text) => { sent.push({ id, text }); };
  const c = composer();
  try {
    c.type(`Use @session:${ref}`); c.send(); await frame();
    assertEqual(sent.length, 0, "sending must wait for an already-running preview"); assertEqual(reads, 1);
    setWorkspace("reviewCommentsBySession", sid, (comments) => [...comments, {
      id: "review_a_later", file: "later.ts", line: 1, body: "A review added while loading", snippet: "",
    }]);
    setWorkspace("activeSessionID", other); await frame(); c.type("B draft while A is loading");
    request.resolve(reference); await frame(); await frame();
    assertEqual(sent.length, 1); assertEqual(sent[0].id, sid);
    assertTrue(sent[0].text.includes("Referenced design details") && sent[0].text.includes("ONLY_A_REVIEW"));
    assertTrue(!sent[0].text.includes("ONLY_B_REVIEW"), "reviews must be captured from the originating session");
    assertEqual(c.field().value, "B draft while A is loading");
    assertEqual(workspace.reviewCommentsBySession[other].length, 1);
    assertEqual(workspace.reviewCommentsBySession[sid].length, 1);
    assertEqual(workspace.reviewCommentsBySession[sid][0].id, "review_a_later", "only comments actually sent should be cleared");
  } finally { c.cleanup(); }
}

async function testDraftOwnership() {
  const { sid, ref, reference } = fixture();
  const request = deferred<MessageTurn[]>();
  startNewThreadDraft();
  setWorkspace("defaultAI", { model: { providerID: "probe", modelID: "mini" }, agent: "build", effort: "" });
  hoxiAPI.getMessages = async (id) => id === ref ? request.promise : [];
  let sends = 0;
  hoxiAPI.sendPromptAsync = async () => { sends++; };
  const c = composer();
  try {
    c.type(`Draft with @session:${ref}`); c.send(); await frame();
    setWorkspace("activeSessionID", sid); await frame(); c.type("unrelated text");
    request.resolve(reference); await frame(); await frame();
    assertEqual(sends, 0);
    assertEqual(workspace.queuedPromptsBySession[sid]?.length ?? 0, 0);
    assertEqual(c.field().value, "unrelated text");
  } finally { c.cleanup(); }
}

async function testCommandAttachmentDelivery() {
  const { sid } = fixture();
  const attachments = [{ type: "file" as const, filename: "note.txt", mime: "text/plain", url: "data:text/plain;base64,YQ==" }];
  let received: string | undefined;
  let refused = false;
  try { await submitSessionPrompt("/subtask review", sid, { attachments }); }
  catch (e) { refused = e instanceof Error && e.message === t("timeline.commandAttachmentsUnsupported"); }
  assertTrue(refused, "cannot drop the attachment to spawn a task");
  try {
    hoxiAPI.sendPromptAsync = async () => { throw new Error("file rejected"); };
    let rejected = false;
    try { await submitSessionPrompt("/goal unsent", sid, { attachments }); }
    catch (e) { rejected = e instanceof Error && e.message === "file rejected"; }
    assertTrue(rejected && !sessionGoal(sid), "a rejected goal must not continue on the next idle event");
    hoxiAPI.sendPromptAsync = async (_, __, opts) => { received = opts?.attachments?.[0].url; };
    await submitSessionPrompt("/goal review", sid, { attachments });
    assertEqual(received, attachments[0].url);
    assertEqual(sessionGoal(sid)?.objective, "review");
  } finally { clearSessionGoal(sid); }
}

async function testReferenceFailure() {
  const { ref, reference } = fixture();
  const request = deferred<MessageTurn[]>();
  hoxiAPI.getMessages = () => request.promise;
  let sends = 0; hoxiAPI.sendPromptAsync = async () => { sends++; };
  const c = composer(); const text = `Use @session:${ref}`;
  try {
    c.type(text); c.send(); await frame();
    request.reject(new Error("Reference read failed")); await frame();
    assertEqual(sends, 0, "incomplete context must not be sent to the model");
    assertEqual(c.field().value, text); assertTrue(c.host.textContent?.includes("Reference read failed"));
    hoxiAPI.getMessages = async () => reference;
    c.send(); await frame(); await frame();
    assertEqual(sends, 1, "the user can retry immediately after context recovers");
    assertEqual(c.field().value, "");
  } finally { c.cleanup(); }
}

async function testDraftAttachments() {
  const { sid, other } = fixture();
  await createRoot(async (dispose) => {
    const [text, setText] = createSignal("A draft");
    const images = createImageAttachments(() => workspace.activeSessionID, () => workspace.rootDir);
    const pastes = createPasteCollapse();
    images.replaceImages([{ id: "image_a", filename: "a.png", mime: "image/png", dataUrl: "a.png" }]);
    pastes.replacePastes([{ id: "paste_a", lines: 20, chars: 100, preview: "A paste", content: "Full A paste" }]);
    const sync = createSessionDraftSync({ sessionID: () => workspace.activeSessionID, directory: () => workspace.rootDir,
      text, setText, imgAttach: images, pasteCollapse: pastes, onAfterRestore: () => {} });
    try {
      const draft = { text: text(), images: images.images(), pastes: pastes.pastes() };
      setText(""); images.clearImages(); pastes.clearPastes();
      setWorkspace("activeSessionID", other);
      setText("B draft"); images.replaceImages([{ id: "image_b", filename: "b.png", mime: "image/png", dataUrl: "b.png" }]);
      sync.restoreFailedDraft(draft, sid, "/probe", "A failed");
      assertEqual(text(), "B draft"); assertEqual(images.images()[0].id, "image_b"); assertEqual(images.notice(), null);
      setWorkspace("activeSessionID", sid);
      assertEqual(text(), "A draft"); assertEqual(images.images()[0].id, "image_a"); assertEqual(pastes.pastes()[0].content, "Full A paste");
      assertEqual(images.notice(), "A failed");
      sync.restoreFailedDraft(draft, sid, "/probe", "A failed");
      assertEqual(images.images().length, 1); assertEqual(pastes.pastes().length, 1);
    } finally { dispose(); }
  });
}

async function testQueuedDispatchStaysVisible() {
  const { sid } = fixture();
  hoxiAPI.sendPromptAsync = async () => {};
  const host = document.createElement("div");
  host.style.cssText = "width:900px;height:650px;display:flex;flex-direction:column";
  document.body.append(host);
  const dispose = render(() => <MessageStream />, host);
  const userTurn = (text: string) => Array.from(host.querySelectorAll<HTMLElement>("[data-turn-id]"))
    .find((el) => el.textContent?.includes(text));
  try {
    await frame();
    enqueueSessionPrompt(sid, "Queued follow-up text");
    await frame();
    assertTrue(Boolean(host.querySelector("[data-queued-id]")), "fixture should show the queued bubble");
    await drainNextQueuedPrompt(sid);
    const queued = userTurn("Queued follow-up text");
    assertTrue(Boolean(queued) && !host.querySelector("[data-queued-id]"), "the queued bubble becomes a user turn");
    assertTrue(!queued!.classList.contains("hoxi-item-enter"), "a dispatched queued prompt must not replay the fade-in");
    assertEqual(getComputedStyle(queued!).opacity, "1", "text already on screen must not blink out");

    setWorkspace("statusBySession", sid, { type: "idle" });
    await dispatchSessionPrompt("Typed and sent directly", sid);
    assertTrue(Boolean(userTurn("Typed and sent directly")?.classList.contains("hoxi-item-enter")),
      "a freshly sent prompt keeps its entrance");
  } finally { dispose(); host.remove(); }
}

async function testBusyQueueSendKeepsComposerFocus() {
  const { sid } = fixture();
  setWorkspace("statusBySession", sid, { type: "busy" });
  const c = composer();
  try {
    c.type("A short follow-up");
    const glass = c.host.querySelector<HTMLElement>(".chat-composer-glass")!;
    const button = c.host.querySelector<HTMLButtonElement>("[data-queue-send]")!;
    assertTrue(Boolean(button), "busy composer should offer queue send");
    button.focus();
    assertTrue(glass.matches(":focus-within"), "send button starts inside the focused composer");
    button.click();
    await frame();
    assertEqual(workspace.queuedPromptsBySession[sid]?.length, 1);
    assertTrue(document.activeElement === c.field(), "sending must return focus to the input before removing its button");
    assertTrue(glass.matches(":focus-within"), "queue send must retain the composer's focus border and shadow");
    const outside = document.createElement("button");
    document.body.append(outside);
    try {
      outside.focus();
      c.type("Follow-up from an external action");
      c.host.querySelector<HTMLButtonElement>("[data-queue-send]")!.click();
      await frame();
      assertEqual(workspace.queuedPromptsBySession[sid]?.length, 2);
      assertTrue(document.activeElement === outside, "external actions must not steal focus into the composer");
    } finally { outside.remove(); }
  } finally { c.cleanup(); }
}

async function testPastedChipEditPopover() {
  fixture();
  const sentPrompts: string[] = [];
  hoxiAPI.sendPromptAsync = async (_id, promptText) => {
    sentPrompts.push(promptText);
  };
  const waitExit = () => new Promise<void>((resolve) => setTimeout(resolve, 200));
  const pasteLarge = (field: HTMLTextAreaElement, text: string) => {
    const dt = new DataTransfer();
    dt.setData("text/plain", text);
    field.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true, cancelable: true }));
  };
  const setEditorValue = (value: string) => {
    const area = document.querySelector<HTMLTextAreaElement>("[data-paste-editor-textarea]")!;
    assertTrue(Boolean(area), "paste edit popover should render textarea");
    area.value = value;
    area.dispatchEvent(new Event("input", { bubbles: true }));
    return area;
  };
  const c = composer();
  try {
    const original = Array.from({ length: 12 }, (_, i) => `log line ${i + 1}`).join("\n");
    pasteLarge(c.field(), original);
    await frame();

    const chip = c.host.querySelector<HTMLElement>("[data-composer-paste-chip]")!;
    assertTrue(Boolean(chip), "large paste should collapse into a paste chip");
    const editBtn = chip.querySelector<HTMLButtonElement>("[data-paste-edit-btn]")!;
    const removeBtn = chip.querySelector<HTMLButtonElement>("[data-paste-remove-btn]")!;
    assertTrue(Boolean(editBtn && removeBtn), "paste chip should render edit and remove buttons");
    assertEqual(editBtn.nextElementSibling, removeBtn, "edit button should sit immediately left of delete button");
    assertTrue(
      editBtn.getBoundingClientRect().right <= removeBtn.getBoundingClientRect().left + 1,
      "edit button should be positioned to the left of delete button"
    );

    // Open popover and cancel with Escape -> preserves original content
    editBtn.click();
    await frame();
    const area1 = setEditorValue("discarded edit");
    area1.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    await waitExit();
    assertTrue(!document.querySelector("[data-composer-paste-popover]"), "Escape should close paste popover");
    assertTrue(chip.textContent?.includes(t("timeline.pastedLinesChip", { count: 12 })), "Escape must keep original 12 lines");

    // Reopen popover, edit, and save via Save button
    c.host.querySelector<HTMLButtonElement>("[data-paste-edit-btn]")!.click();
    await frame();
    setEditorValue("alpha\nbeta\ngamma");
    document.querySelector<HTMLButtonElement>("[data-paste-editor-save]")!.click();
    await waitExit();
    assertTrue(!document.querySelector("[data-composer-paste-popover]"), "Save should close paste popover");
    assertTrue(
      c.host.querySelector("[data-composer-paste-chip]")!.textContent?.includes(t("timeline.pastedLinesChip", { count: 3 })),
      "saving edited text should update chip line count"
    );

    // Reopen a second time (verifies chip ref survives update), edit, and save with Cmd+Enter
    c.host.querySelector<HTMLButtonElement>("[data-paste-edit-btn]")!.click();
    await frame();
    const popoverRect = document.querySelector<HTMLElement>("[data-composer-paste-popover]")!.getBoundingClientRect();
    assertTrue(popoverRect.width > 200 && popoverRect.left >= 0 && popoverRect.top >= 0, "reopened popover stays anchored in viewport");
    const area3 = setEditorValue("final line 1\nfinal line 2");
    area3.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true, cancelable: true }));
    await waitExit();
    assertTrue(
      c.host.querySelector("[data-composer-paste-chip]")!.textContent?.includes(t("timeline.pastedLinesChip", { count: 2 })),
      "Cmd+Enter should save edited text and update chip"
    );

    // Send prompt and verify edited paste content is dispatched
    c.type("check this");
    c.send();
    await frame();
    assertEqual(sentPrompts.length, 1);
    assertEqual(sentPrompts[0], "final line 1\nfinal line 2\n\ncheck this");

    // Clearing content: outside click does not delete, explicit delete button does
    pasteLarge(c.field(), original);
    await frame();
    c.host.querySelector<HTMLButtonElement>("[data-paste-edit-btn]")!.click();
    await frame();
    setEditorValue("   ");
    document.body.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true }));
    await waitExit();
    assertTrue(Boolean(c.host.querySelector("[data-composer-paste-chip]")), "clicking outside with blank text must not delete chip");

    c.host.querySelector<HTMLButtonElement>("[data-paste-edit-btn]")!.click();
    await frame();
    setEditorValue("   ");
    document.querySelector<HTMLButtonElement>("[data-paste-editor-save]")!.click();
    await waitExit();
    assertTrue(!c.host.querySelector("[data-composer-paste-chip]"), "explicitly saving blank text should remove paste chip");
  } finally { c.cleanup(); }
}

async function testCompactDefaultsAndGhostCompletion() {
  clearLocalPromptHistory();
  const { sid } = fixture();
  setWorkspace("worktreeBySession", sid, {
    sessionID: sid, directory: "/probe", isolated: false, dirty: false,
    changedFiles: 0, uncommittedLines: 0, additions: 0, deletions: 0,
  });
  hoxiAPI.sendPromptAsync = async () => {};
  const c = composer();
  try {
    await frame();
    const toolbar = c.host.querySelector<HTMLElement>(".composer-toolbar")!;
    // Default build mode and local sandbox mode render as icon-only controls without text labels
    assertTrue(!toolbar.textContent?.includes(t("timeline.buildMode")), "default build mode should omit visible text");
    assertTrue(!toolbar.textContent?.includes(t("timeline.sandboxLocalMode")), "default local sandbox mode should omit visible text");

    // Non-default plan mode and worktree mode retain visible labels
    setActiveAgent("plan");
    setWorkspace("worktreeBySession", sid, {
      sessionID: sid, directory: "/probe/.hoxi/worktrees/w1", isolated: true, dirty: false,
      changedFiles: 0, uncommittedLines: 0, additions: 0, deletions: 0,
    });
    await frame();
    assertTrue(toolbar.textContent?.includes(t("timeline.planMode")), "non-default plan mode should display its label");
    assertTrue(toolbar.textContent?.includes(t("timeline.sandboxWorktreeMode")), "worktree sandbox mode should display its label");

    // After sending the same short prompt 3 times, typing a prefix shows inline ghost suffix accepted by Tab
    for (let i = 0; i < 3; i++) {
      setWorkspace("statusBySession", sid, { type: "idle" });
      await frame();
      c.type("run full verification");
      c.send();
      await frame();
    }
    setWorkspace("statusBySession", sid, { type: "idle" });
    await frame();
    const area = c.field();
    area.focus();
    area.value = "run full";
    area.setSelectionRange(8, 8);
    area.dispatchEvent(new Event("input", { bubbles: true }));
    await frame();
    const ghost = c.host.querySelector<HTMLElement>("[data-composer-ghost]");
    assertTrue(Boolean(ghost && ghost.textContent?.includes(" verification")), "inline ghost completion should show remaining suffix");

    area.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true, cancelable: true }));
    await frame();
    assertEqual(area.value, "run full verification", "Tab should accept the inline ghost suggestion");
    assertTrue(!c.host.querySelector("[data-composer-ghost]"), "ghost overlay should clear once accepted");
  } finally {
    setActiveAgent("build");
    clearLocalPromptHistory();
    c.cleanup();
  }
}

async function testBusyQueueDefaultAndAltEnterSteer() {
  const { sid } = fixture();
  const dispatched: Array<{ text: string; continueTask?: boolean }> = [];
  hoxiAPI.sendPromptAsync = async (_id, promptText, opts) => {
    dispatched.push({ text: promptText, continueTask: opts?.continueTask });
  };
  setWorkspace("statusBySession", sid, { type: "busy" });
  const c = composer();
  try {
    c.type("Wait until finished via Enter");
    await frame();
    const steerBtn = c.host.querySelector<HTMLButtonElement>("[data-steer-send]");
    const queueBtn = c.host.querySelector<HTMLButtonElement>("[data-queue-send]");
    assertTrue(Boolean(steerBtn && queueBtn), "busy steer-capable composer should expose both queue and steer buttons");

    // Pressing Enter while busy queues by default without interrupting the active step.
    c.field().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    await frame();
    assertEqual(dispatched.length, 0, "Enter while busy should queue without immediate dispatch");
    assertEqual(workspace.queuedPromptsBySession[sid]?.length, 1);
    assertEqual(workspace.queuedPromptsBySession[sid]?.[0]?.text, "Wait until finished via Enter");

    // Pressing Alt+Enter steers immediately without queueing.
    c.type("Pivot immediately via Alt+Enter");
    await frame();
    c.field().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", altKey: true, bubbles: true, cancelable: true }));
    await frame();
    assertEqual(dispatched.length, 1, "Alt+Enter while busy should dispatch immediate steer");
    assertEqual(dispatched[0].text, "Pivot immediately via Alt+Enter");
    assertTrue(Boolean(dispatched[0].continueTask), "busy steer should set continueTask=true");
    assertEqual(workspace.queuedPromptsBySession[sid]?.length, 1, "immediate steer must not enqueue");

    // Clicking the Steer button directly dispatches immediately.
    c.type("Click steer button directly");
    await frame();
    c.host.querySelector<HTMLButtonElement>("[data-steer-send]")!.click();
    await frame();
    assertEqual(dispatched.length, 2, "clicking steer button should dispatch immediately");
    assertEqual(dispatched[1].text, "Click steer button directly");

    // Clicking the primary Queue button appends another queued follow-up.
    c.type("Click queue button directly");
    await frame();
    c.host.querySelector<HTMLButtonElement>("[data-queue-send]")!.click();
    await frame();
    assertEqual(dispatched.length, 2, "clicking queue button must not dispatch immediately");
    assertEqual(workspace.queuedPromptsBySession[sid]?.length, 2);
    assertEqual(workspace.queuedPromptsBySession[sid]?.[1]?.text, "Click queue button directly");
  } finally { c.cleanup(); }
}

async function testPendingSteerBadgeRecallToComposerAndAlreadyRunningRace() {
  const { sid } = fixture();
  const msg1 = "msg_u_pending_1";
  const msg2 = "msg_u_pending_2";
  setWorkspace("statusBySession", sid, { type: "busy" });
  setWorkspace("messagesBySession", sid, [
    {
      info: { id: `msg_prior_${sid}`, sessionID: sid, role: "user", time: { created: 1 } },
      parts: [{ id: `prt_prior_${sid}`, messageID: `msg_prior_${sid}`, sessionID: sid, type: "text", text: "Initial task" }],
    },
    {
      info: { id: msg1, sessionID: sid, role: "user", time: { created: 2 } },
      parts: [
        { id: "prt_s1_txt", messageID: msg1, sessionID: sid, type: "text", text: "Recalled steer text" },
        {
          id: "prt_s1_img",
          messageID: msg1,
          sessionID: sid,
          type: "file",
          mime: "image/png",
          filename: "recalled.png",
          url: "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=",
        },
      ],
    },
    {
      info: { id: msg2, sessionID: sid, role: "user", time: { created: 3 } },
      parts: [{ id: "prt_s2_txt", messageID: msg2, sessionID: sid, type: "text", text: "Already started steer" }],
    },
  ]);
  setSessionPendingSteer(sid, [msg1, msg2]);

  const savedRecall = hoxiAPI.recallSteer;
  hoxiAPI.recallSteer = async (_sessionID, messageID) => {
    if (messageID === msg1) {
      return { ok: true, recalled: true, messageID, pendingMessageIDs: [msg2] };
    }
    return { ok: false, recalled: false, messageID, pendingMessageIDs: [], alreadyConsumed: true };
  };

  const host = document.createElement("div");
  host.style.width = "900px";
  host.style.height = "700px";
  host.style.display = "flex";
  host.style.flexDirection = "column";
  document.body.append(host);
  const dispose = render(() => (
    <div style="display:flex;flex-direction:column;height:700px;">
      <MessageStream />
      <Composer />
    </div>
  ), host);

  try {
    await frame();
    await frame();

    const field = () => host.querySelector<HTMLTextAreaElement>("textarea")!;
    // Type an unsent draft in the composer BEFORE clicking Recall to ensure it is preserved.
    field().value = "Keep my draft";
    field().dispatchEvent(new Event("input", { bubbles: true }));
    await frame();

    const turn1 = host.querySelector<HTMLElement>(`[data-turn-id="${msg1}"]`);
    assertTrue(Boolean(turn1), "pending steer turn 1 must render");
    assertEqual(turn1!.getAttribute("data-pending-steer"), "true");
    assertTrue(Boolean(turn1!.querySelector('[data-testid="pending-steer-badge"]')), "pending badge must be visible");
    const recallBtn1 = turn1!.querySelector<HTMLButtonElement>('[data-action="recall-steer"]');
    assertTrue(Boolean(recallBtn1), "recall button must be visible on pending steer turn");

    // Click Recall on turn 1 -> bubble disappears and merges text + attachment into composer.
    recallBtn1!.click();
    await frame();
    await frame();

    assertEqual(host.querySelector(`[data-turn-id="${msg1}"]`), null, "recalled steer bubble must be removed from DOM");
    assertEqual(field().value, "Keep my draft\nRecalled steer text", "recall must preserve unsent draft and restore steer text");
    const previewLabel = t("timeline.previewAttachment", { name: "recalled.png" });
    assertTrue(Boolean(host.querySelector(`button[aria-label="${CSS.escape(previewLabel)}"] img`)), "recalled attachment must be restored in composer");

    // Click Recall on turn 2 -> 409 alreadyConsumed clears badge, keeps bubble, shows feedback, does not alter composer.
    const turn2 = host.querySelector<HTMLElement>(`[data-turn-id="${msg2}"]`);
    assertTrue(Boolean(turn2), "pending steer turn 2 must still exist");
    const recallBtn2 = turn2!.querySelector<HTMLButtonElement>('[data-action="recall-steer"]');
    assertTrue(Boolean(recallBtn2));
    recallBtn2!.click();
    await frame();
    await frame();

    const turn2After = host.querySelector<HTMLElement>(`[data-turn-id="${msg2}"]`);
    assertTrue(Boolean(turn2After), "already-consumed steer bubble must stay in DOM");
    assertEqual(turn2After!.getAttribute("data-pending-steer"), null, "pending attribute must clear on 409");
    assertEqual(turn2After!.querySelector('[data-action="recall-steer"]'), null, "recall button must hide after 409");
    const feedback = turn2After!.querySelector('[data-testid="recall-steer-feedback"]');
    assertTrue(Boolean(feedback && feedback.textContent?.includes(t("timeline.recallSteerAlreadyRunning"))), "409 must show muted already-running hint");
    assertEqual(field().value, "Keep my draft\nRecalled steer text", "409 must not overwrite composer");
  } finally {
    hoxiAPI.recallSteer = savedRecall;
    dispose();
    host.remove();
  }
}

export async function runBrowserTest(): Promise<string[]> {
  window.fetch = async () => new Response("{}", { headers: { "Content-Type": "application/json" } });
  const results: string[] = [];
  for (const [name, run] of [
    ["failed sends restore the originating draft and error without touching another session", testInactiveFailure],
    ["a send that fails after unmount is restored on remount", testUnmountFailure],
    ["sending awaits context and keeps reviews bound to the originating session", testReferencedSend],
    ["ordinary new drafts do not follow the active session during mention loading", testDraftOwnership],
    ["goal carries the attachment and subtask refuses unsupported files", testCommandAttachmentDelivery],
    ["context failure prevents dispatch and immediate retry succeeds", testReferenceFailure],
    ["failed draft restoration preserves attachments and pasted blocks without duplicates", testDraftAttachments],
    ["a dispatched queued prompt replaces its bubble without blinking", testQueuedDispatchStaysVisible],
    ["queue send retains composer focus and its focus styling", testBusyQueueSendKeepsComposerFocus],
    ["busy steer-capable sessions queue on Enter and steer on Alt+Enter", testBusyQueueDefaultAndAltEnterSteer],
    ["pending steer shows badge, recalls back to composer preserving draft, and handles 409 race", testPendingSteerBadgeRecallToComposerAndAlreadyRunningRace],
    ["pasted line chip opens an anchored edit popover and dispatches updated text", testPastedChipEditPopover],
    ["default toolbar controls are icon-only and Tab accepts frecency ghost completions", testCompactDefaultsAndGhostCompletion],
    ["a stale poll leaves the new question's answer field and draft intact", testQuestionDraftDuringPoll],
    ["/btw keeps rejected drafts and clears only accepted questions", testSideChatDraft],
  ] as const) { await run(); results.push(name); }
  return results;
}
