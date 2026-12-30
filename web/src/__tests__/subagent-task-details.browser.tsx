import { createSignal } from "solid-js";
import { render } from "solid-js/web";
import SubagentTaskDetails from "../components/timeline/SubagentTaskDetails";
import { t } from "../i18n";
import type { ToolPart } from "../services/sse-types";
import { setWorkspace } from "../store/workspace-state";
import { assertEqual, assertTrue } from "./test-harness";
import "../styles.css";

export async function runBrowserTest(): Promise<string[]> {
  const host = document.createElement("div");
  host.style.width = "300px";
  document.body.append(host);
  const child = "ses_report_child";
  const input = { prompt: "Review the sales filters" };
  const metadata = { sessionID: child };
  const time = { start: 1, end: 2 };
  const task: ToolPart = {
    type: "tool", tool: "task", id: "prt_report", messageID: "msg_report", sessionID: "ses_report", callID: "call_report",
    state: { status: "running", input, metadata, time },
  };
  const complete = (output: string): ToolPart => ({
    ...task, state: { status: "completed", title: "Review", input, metadata, time, output },
  });
  const [part, setPart] = createSignal(task);
  const mount = () => render(() => <SubagentTaskDetails part={part()} running={part().state.status === "running"} />, host);
  const button = (label: string) => {
    const found = Array.from(host.querySelectorAll("button")).find(b => b.textContent!.trim().startsWith(label));
    if (!found) throw new Error(`Missing ${label} in ${host.textContent}`);
    return found;
  };
  const report = () => button(t("toolCard.subagentReport"));
  const prompt = () => button(t("toolCard.subagentPrompt"));
  const contains = (text: string) => host.textContent!.includes(text);
  const clipboard = navigator.clipboard.writeText;
  let copied = "";
  navigator.clipboard.writeText = async text => { copied = text; };
  let dispose = mount();
  try {
    assertTrue(contains(t("toolCard.subagentAwaitingReport")));
    setWorkspace("sessions", [{ id: child, title: "Review", directory: "/probe", time: { created: 1, updated: 2 } }]);
    setWorkspace("pendingQuestions", [{ id: "que_child", sessionID: child, questions: [] }]);
    assertTrue(contains(t("tasks.waitQuestion")) && !contains(t("toolCard.subagentAwaitingReport")));
    setWorkspace("pendingQuestions", []);
    prompt().click();
    const body = "1. **Read only**: checked `sales_overview.go`\n\n" + "- Review filters\n".repeat(40) + "\nEnd of report";
    const receipt = "<subtask_receipt>\nsteps: 4\nstatus: step_limit_reached\nmodified_files: none\n</subtask_receipt>";
    const finished = complete(`${body}\n\n${receipt}\n\n[subagent_id: sub_f425b52f]`);
    setPart(finished);
    assertTrue(contains(input.prompt) && contains(t("toolCard.subagentStepLimit")));
    assertEqual(report().getAttribute("aria-expanded"), "false");
    assertTrue(contains("Read only: checked sales_overview.go") && !contains("**") && !contains("End of report"));
    assertTrue(!host.querySelector("ol") && !contains("subagent_id") && !contains("modified_files"));
    assertTrue(report().offsetHeight < 36 && host.scrollWidth <= host.clientWidth, "preview must fit one narrow row");
    report().click();
    assertTrue(contains("End of report") && !contains("sub_f425b52f") && !contains("<subtask_receipt>"));
    assertTrue(host.offsetHeight > 500 && host.scrollWidth <= host.clientWidth, "expanded report must grow with the timeline");
    button(t("toolCard.subagentCopyID")).click();
    assertEqual(copied, "sub_f425b52f");
    Array.from(host.querySelectorAll("button")).find(b => b.textContent!.trim() === t("common.copy"))!.click();
    assertEqual(copied, body);
    button(t("toolCard.subagentReceipt")).click();
    assertTrue(contains("modified_files: none"));
    dispose();
    dispose = mount();
    assertTrue(contains(input.prompt) && contains("End of report") && contains("modified_files: none"));
    button(t("toolCard.subagentCollapseReport")).click();
    assertTrue(!contains("End of report") && contains(input.prompt));
    assertTrue(document.activeElement === report());
    setPart({ ...complete("session_id: ses_other\n<task_result>Other result</task_result>"), id: "prt_other" });
    assertTrue(contains("Other result") && !contains("session_id:") && !contains(input.prompt));
    setPart({ ...task, state: { status: "error", input, error: "Check failed\n".repeat(5), time } });
    const error = () => button(t("toolCard.error"));
    assertEqual(error().getAttribute("aria-expanded"), "true");
    error().click();
    assertEqual(error().getAttribute("aria-expanded"), "false");
    setPart({ ...task, id: "prt_long_error", state: { status: "error", input, error: "Check failed\n".repeat(50), time } });
    assertTrue(error().getAttribute("aria-expanded") === "false" && contains("Check failed"));
    setPart(complete("[subagent_id: sub_only]"));
    assertTrue(!contains(t("toolCard.subagentReport")) && !contains("sub_only"));
    return ["Subagent waiting state, compact preview, receipt, copy, remount, error and wrapper handling"];
  } finally {
    navigator.clipboard.writeText = clipboard;
    dispose();
    host.remove();
  }
}
