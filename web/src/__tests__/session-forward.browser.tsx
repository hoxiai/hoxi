import { render } from "solid-js/web";
import { unwrap } from "solid-js/store";
import { AssistantTurnFooter } from "../components/timeline/AssistantTurnFooter";
import Composer from "../components/timeline/Composer";
import ForwardModal from "../components/timeline/ForwardModal";
import { UserContextBlocks } from "../components/timeline/UserContextBlocks";
import { t } from "../i18n";
import { hoxiAPI } from "../services/api";
import type { SessionInfo } from "../services/sse-types";
import {
  clearPendingDeepLink, drainNextQueuedPrompt, enqueueSessionPrompt, forwardReply,
  openForwardModal, parseHoxiContextPrompt, sendQueuedPromptNow, setSurfaceMode, setWorkspace, workspace,
} from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";
import "../styles.css";

const tick = (ms = 0) => new Promise<void>(resolve => setTimeout(resolve, ms));
async function waitFor(ready: () => boolean, label: string) {
  for (let i = 0; i < 150; i++) {
    if (ready()) return;
    await tick(10);
  }
  throw new Error(`${label}: ${document.querySelector("dialog")?.textContent?.slice(0, 170)}`);
}
function type(el: HTMLInputElement | HTMLTextAreaElement, value: string) {
  el.value = value;
  el.dispatchEvent(new Event("input", { bubbles: true }));
}
function key(el: HTMLElement, key: string, ctrlKey = false) {
  el.dispatchEvent(new KeyboardEvent("keydown", { key, ctrlKey, bubbles: true, cancelable: true }));
}

export async function runBrowserTest(): Promise<string[]> {
  const results: string[] = [];
  const root = document.createElement("div");
  document.body.append(root);
  const a = "ses_source", b = "ses_same", c = "ses_cross";
  const mid = "msg_earlier";
  const text = `@terminal @session:never_read\n${"long answer ".repeat(460)}END`;
  const makeSession = (id: string, projectID = "p1"): SessionInfo => ({
    id, title: id, projectID, directory: `/repo/${projectID}`, time: { created: 1, updated: 2 }, runtime: "native",
  });
  const cross = { ...makeSession(c, "p2"), directory: "/repo/p2/.hoxi/worktrees/feature", sandboxMode: "worktree" as const,
    providerID: "target", modelID: "chat" };
  const same = makeSession(b);
  const model = { providerID: "target", modelID: "chat" };
  const sessionList = [makeSession(a), same, { ...makeSession("ses_child"), parentID: b },
    { ...makeSession("ses_locked"), commandSandbox: true }, { ...makeSession("ses_old"), time: { created: 1, updated: 1, archived: 2 } }];
  setSurfaceMode("code");
  setWorkspace({ rootDir: "/repo/p1", activeProjectID: "p1", activeSessionID: a, connected: true,
    sessions: sessionList, bootstrappingSessions: false,
    providers: [{ id: "target", name: "Target", models: { chat: { id: "chat", attachment: false } } }],
    savedWorkspaces: ["p1", "p2", "hidden"].map(id => ({
      id, name: id, hidden: id === "hidden", createdAt: "", updatedAt: "", color: "#abcabc",
      folders: [{ id: `fld_${id}`, path: `/repo/${id}`, isPrimary: true, position: 0 }],
    })),
  });
  setWorkspace("aiBySession", b, { model, agent: "build", effort: "" });
  for (const id of [a, b, c]) {
    setWorkspace("messagesBySession", id, [{ info: { id: `msg_${id}`, sessionID: id, role: "user", time: { created: 1 } },
      parts: [{ type: "text", sessionID: id, messageID: `msg_${id}`, id: `prt_${id}`, text: "previous request" }] }]);
  }
  const info = { id: mid, sessionID: a, role: "assistant" as const, time: { created: 2, completed: 3 } };
  const reasoning = { type: "reasoning" as const, id: "prt_hidden", messageID: mid, sessionID: a, text: "never share", time: { start: 2 } };
  const visible = { type: "text" as const, id: "prt_visible", messageID: mid, sessionID: a, text };
  setWorkspace("messagesBySession", a, [...workspace.messagesBySession[a]!, { info, parts: [reasoning, visible] },
    { info: { id: "msg_later", sessionID: a, role: "user", time: { created: 4 } }, parts: [] }]);
  const original = { ...hoxiAPI };
  const originalFetch = window.fetch;
  const sent: Array<{ id: string; text: string; dir: string | null; model?: string; steer?: boolean; forwarded?: boolean }> = [];
  const reads: string[] = [];
  const projects: string[] = [];
  let conflict = false, incoming = false, runtimeSwitches = 0;
  window.fetch = async (input, init) => {
    const url = new URL(String(input), location.href);
    if (url.pathname.endsWith("/delegations")) return Response.json({ sessionID: a, incoming: incoming ? { id: "del" } : null, outgoing: [] });
    if (url.pathname.endsWith("/runtime")) { runtimeSwitches++; return Response.json(same); }
    if (!url.pathname.endsWith("/prompt_async")) return Response.json([]);
    const body = JSON.parse(String(init?.body));
    if (conflict) return Response.json({ code: "forward_target_busy" }, { status: 409 });
    sent.push({ id: url.pathname.split("/").at(-2)!, text: body.parts[0].text, dir: url.searchParams.get("directory"),
      model: body.model.providerID, steer: body.continueTask, forwarded: body.forwarded });
    return Response.json({ ok: true });
  };
  hoxiAPI.listSessions = async directory => { projects.push(directory!); return [cross]; };
  hoxiAPI.getSession = async id => id === c ? cross : same;
  hoxiAPI.getMessages = async id => { reads.push(id); return structuredClone(unwrap(workspace.messagesBySession[id] ?? [])); };
  hoxiAPI.getSessionDiff = async () => [];
  hoxiAPI.getWorktreeDiff = async () => [];
  hoxiAPI.getSessionStatuses = async () => ({});
  const dispose = render(() => <>
    <AssistantTurnFooter info={info} parts={[reasoning, visible]} />
    <AssistantTurnFooter info={info} parts={[reasoning]} />
    <div id="compose"><Composer /></div>
    <ForwardModal />
  </>, root);
  const button = (selector: string) => root.querySelector<HTMLButtonElement>(selector)!;
  const field = () => root.querySelector<HTMLTextAreaElement>("#compose textarea")!;
  const input = () => root.querySelector<HTMLInputElement>("dialog input[role=combobox]")!;
  const note = () => root.querySelector<HTMLTextAreaElement>("dialog textarea")!;
  const forward = () => button(`button[aria-label="${t("forward.title")}"]`);
  const choose = async (id: string) => { button(`[data-forward-target="${id}"]`).click(); await tick(); };
  const send = () => button("[data-forward-send]");
  try {
    assertEqual(root.querySelectorAll(`button[aria-label="${t("forward.title")}"]`).length, 1, "no reasoning-only forwards");
    forward().focus(); forward().click(); await tick();
    assertEqual(document.activeElement, input());
    await waitFor(() => Boolean(button(`[data-forward-target="${c}"]`)), "cross-project discovery");
    assertEqual(root.querySelectorAll("[data-forward-target]").length, 2, "no self, children, restricted or archived sessions");
    assertTrue(projects.every(path => path === "/repo/p2"));
    assertEqual(reads.length, 0, "listing must not read transcripts");
    key(input(), "Escape"); await tick();
    assertTrue(!forwardReply());
    assertEqual(document.activeElement, forward(), "cancel restores keyboard focus");
    results.push("Picker is keyboard accessible and only shows eligible chats");

    type(field(), "source draft");
    forward().click(); await tick();
    type(input(), "p2 cross"); key(input(), "Enter"); await tick();
    assertEqual(document.activeElement, note());
    assertTrue(root.querySelector("dialog")!.textContent!.includes(t("forward.otherDirectory")));
    type(note(), "review this"); key(note(), "Enter", true); key(note(), "Enter", true); await tick();
    await waitFor(() => !forwardReply(), "dispatch to cross-project destination");
    assertEqual(sent.length, 1, "double submit must not post twice");
    assertEqual(sent[0].id, c); assertEqual(sent[0].dir, cross.directory); assertEqual(sent[0].model, "target");
    assertEqual(sent[0].forwarded, true); assertEqual(runtimeSwitches, 0, "no separate runtime mutation before guarded admission");
    assertEqual(workspace.activeSessionID, a); assertEqual(field().value, "source draft");
    const parsed = parseHoxiContextPrompt(sent[0].text);
    assertEqual(parsed.envelopes[0].items[0].content, text); assertEqual(parsed.bodyText, "review this");
    assertTrue(!sent[0].text.includes(reasoning.text));
    assertTrue(reads.every(id => id === c));
    results.push("A full prior reply goes to the chosen worktree and model exactly once without switching");

    setWorkspace("statusBySession", b, { type: "busy" });
    enqueueSessionPrompt(b, "first");
    openForwardModal(a, mid, "finished", [{ file: "api.ts", additions: 2, deletions: 1, patch: "private diff" }]);
    await tick(); await choose(b);
    root.querySelector<HTMLInputElement>('dialog input[type="checkbox"]')!.click();
    assertEqual(send().textContent?.trim(), t("forward.queue"));
    send().click(); await tick();
    const queue = workspace.queuedPromptsBySession[b]!;
    assertEqual(queue.length, 2); assertEqual(queue[0].text, "first");
    assertTrue(queue[1].text.includes("api.ts") && !queue[1].text.includes("private diff"));
    assertEqual(sent.length, 1, "must not interrupt");
    setWorkspace("queuedPromptsBySession", b, [queue[1]]);
    setWorkspace("statusBySession", b, { type: "idle" });
    setWorkspace("sessions", row => row.id === b, "directory", "/changed");
    await drainNextQueuedPrompt(b); await sendQueuedPromptNow(b, queue[1].id);
    assertEqual(sent.length, 1, "a queued reply must not follow a directory move");
    setWorkspace("sessions", row => row.id === b, "directory", "/repo/p1");
    await drainNextQueuedPrompt(b);
    assertEqual(sent.length, 2); assertEqual(sent[1].id, b); assertTrue(sent[1].forwarded === true && !sent[1].steer);
    results.push("Busy target gets a FIFO entry with optional file names but no diff or Steer");

    setWorkspace("statusBySession", b, { type: "idle" });
    setWorkspace("activeSessionID", b); await tick(); type(field(), "existing");
    setWorkspace("activeSessionID", a); await tick();
    forward().click(); await tick(); await choose(b); type(note(), "next");
    button("[data-forward-draft]").click(); await tick();
    assertEqual(workspace.activeSessionID, b);
    assertEqual(field().value, "existing\n\nnext");
    assertEqual(root.querySelectorAll("[data-composer-context-chip]").length, 1);
    assertEqual(sent.length, 2);
    Array.from(root.querySelectorAll<HTMLButtonElement>("#compose button")).find(el => el.title.startsWith(`${t("timeline.send")} (`))!.click();
    await waitFor(() => sent.length === 3, "submit restored draft");
    await tick(10);
    assertEqual(sent.length, 3);
    assertEqual(parseHoxiContextPrompt(sent[2].text).envelopes[0].items[0].content, text);
    assertTrue(!sent[2].text.includes("<terminal_context") && !reads.includes("never_read"));
    results.push("Draft mode appends a removable quote without replacing text or resolving quoted @mentions");

    const card = document.createElement("div"); root.appendChild(card);
    const clean = render(() => <UserContextBlocks envelopes={parsed.envelopes} partId="prt_received" />, card);
    let focused = "";
    const onFocus = (ev: Event) => { focused = (ev as CustomEvent).detail.messageID; };
    window.addEventListener("hoxi:focus-message", onFocus);
    try {
      Array.from(card.querySelectorAll("button")).find(el => el.textContent?.trim() === t("forward.original"))!.click();
      await waitFor(() => focused === mid, "focus original");
      assertEqual(workspace.activeSessionID, a); assertEqual(focused, mid); assertEqual(field().value, "source draft");
    } finally { clean(); window.removeEventListener("hoxi:focus-message", onFocus); }
    results.push("View original navigates to the exact message and restores the source draft");

    setWorkspace("statusBySession", b, { type: "idle" });
    conflict = true;
    forward().click(); await tick(); await choose(b); send().click(); await tick();
    await waitFor(() => !forwardReply(), "requeue on busy conflict");
    assertTrue(!forwardReply()); assertEqual(workspace.queuedPromptsBySession[b]?.length, 1);
    assertEqual(sent.length, 3);
    conflict = false;
    setWorkspace("queuedPromptsBySession", b, []);
    results.push("A busy conflict from another window queues once instead of steering");

    forward().click(); await tick(); await choose(b); type(note(), "run a visual review"); send().click();
    await waitFor(() => Boolean(root.querySelector("dialog [role=alert]")), "prevent implicit provider change");
    assertEqual(root.querySelector("dialog [role=alert]")?.textContent, t("forward.draftOnly"));
    assertEqual(sent.length, 3);
    key(note(), "Escape"); await tick();
    results.push("A text-only model cannot silently reroute a forwarded reply for visual review");

    forward().click(); await tick(); await choose(c); incoming = true;
    button("[data-forward-draft]").click(); await tick();
    await waitFor(() => Boolean(root.querySelector("dialog [role=alert]")), "reject nested cross-project draft");
    assertTrue(Boolean(root.querySelector("dialog [role=alert]")));
    assertEqual(workspace.activeSessionID, a); assertEqual(sent.length, 3);
    key(note(), "Escape"); await tick();
    results.push("Newly delegated sources cannot forward into a third workspace");

    let release!: () => void;
    hoxiAPI.getSession = async () => { await new Promise<void>(resolve => { release = resolve; }); return same; };
    forward().click(); await tick(); await choose(b); type(note(), "keep on failure"); send().click();
    setWorkspace("sessions", row => row.id === b, "directory", "/other");
    release(); await tick();
    assertEqual(sent.length, 3); assertEqual(note().value, "keep on failure");
    assertTrue(Boolean(root.querySelector("dialog [role=alert]")));
    results.push("A destination move during admission rejects stale delivery without losing the note");
    return results;
  } finally {
    dispose(); root.remove(); clearPendingDeepLink();
    Object.assign(hoxiAPI, original); window.fetch = originalFetch;
  }
}
