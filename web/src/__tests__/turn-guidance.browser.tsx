import { batch, Show } from "solid-js";
import { render } from "solid-js/web";
import { AssistantTurnFooter } from "../components/timeline/AssistantTurnFooter";
import PierreDiffViewer from "../components/inspector/PierreDiffViewer";
import { t } from "../i18n";
import { hoxiAPI } from "../services/api";
import {
  forgetSessionDiffReview, runIndependentDiffReview,
  setWorkspace, setWorktreeVerifyState, toggleDiffFilesBatch, workspace, type MessageTurn,
} from "../store/workspace";
import { assertDeepEqual, assertEqual, assertTrue } from "./test-harness";
import "../styles.css";

const frame = () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));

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
  return results;
}
