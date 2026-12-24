import { createSignal } from "solid-js";
import { produce } from "solid-js/store";
import { render } from "solid-js/web";
import ToolCard from "../components/timeline/ToolCard";
import { locale, setLocaleState, t } from "../i18n";
import type { ToolPart } from "../services/sse-types";
import { setWorkspace } from "../store/workspace-state";
import { assertEqual, assertTrue } from "./test-harness";
import "../styles.css";

const wait = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));

export async function runBrowserTest(): Promise<string[]> {
  const sid = "ses_shell_title";
  const before = locale();
  setLocaleState("zh-CN");
  setWorkspace("statusBySession", sid, { type: "busy" });
  const host = document.createElement("div");
  host.style.cssText = "width: 720px; padding: 12px";
  document.body.append(host);
  const input = {
    command: `node -e 'const routes = ${JSON.stringify(Array.from({ length: 30 }, (_, i) => `/page/${i}`))}; check(routes)'`,
    description: "Verify checkout routes in Chromium",
  };
  const start = Date.now() - 18000;
  const base = { type: "tool" as const, sessionID: sid, messageID: "msg_test", callID: "call_test", id: "prt_test", tool: "bash" };
  const [part, setPart] = createSignal<ToolPart>({ ...base, state: { status: "running", input, time: { start } } });
  const dispose = render(() => <ToolCard part={part()} />, host);
  const byTitle = (title: string) => host.querySelector<HTMLElement>(`[title="${title}"]`);
  const results: string[] = [];
  try {
    await wait(180);
    const title = byTitle(input.description)!;
    const stem = byTitle("node")!;
    const stop = byTitle(t("toolCard.stopCommandTooltip"))!;
    assertTrue(!!title && !!stem && !!stop && !host.querySelector("code"));
    assertTrue(host.textContent!.includes(t("toolCard.waitingForOutput")));
    assertTrue(!host.textContent!.includes("check(routes)"));
    host.style.width = "340px";
    assertTrue(title.clientWidth > 55 && stem.clientWidth >= stem.scrollWidth);
    assertTrue(stem.getBoundingClientRect().right < stop.getBoundingClientRect().left);
    assertTrue(stop.getBoundingClientRect().right <= host.getBoundingClientRect().right);
    results.push("Narrow shell row keeps purpose, technical stem and stop control separate");

    title.click();
    await wait(270);
    const code = host.querySelector("code")!;
    assertEqual(code.textContent, input.command);
    assertTrue(code.scrollWidth <= code.clientWidth + 1 && code.scrollHeight > code.clientHeight);
    assertTrue(!!host.querySelector("[data-terminal-surface] button"));
    title.click();
    await wait(270);
    results.push("Expanded terminal preserves the complete command in a bounded scrolling area");

    host.style.width = "720px";
    setPart({ ...base, state: { status: "error", input: { command: "npx vue-tsc --noEmit" },
      error: "src/cart.vue(128,6): error TS2322: details", metadata: { exitCode: 2 }, time: { start, end: Date.now() } } });
    const diagnostic = byTitle("cart.vue:128 · TS2322")!;
    assertTrue(!!byTitle(t("toolCard.shellTypeCheck", { language: "Vue" })) && diagnostic.clientWidth > 0);
    assertEqual(host.querySelector("[data-tool-error-badge]")?.textContent, "exit 2");
    assertTrue(!host.textContent!.includes(t("toolCard.waitingForOutput")) && !byTitle(t("toolCard.stopCommandTooltip")));
    host.style.width = "340px";
    assertEqual(diagnostic.clientWidth, 0);
    setLocaleState("en-US");
    assertTrue(!!byTitle("Check Vue types"));
    results.push("Failure keeps exit status and localizes the action, hiding only the extra location on narrow rows");
    setPart({ ...base, state: { status: "running", input: { action: "output", procId: "bg_2" }, time: { start } } });
    const poll = byTitle(t("toolCard.shellBackgroundOutput"))!;
    assertTrue(!!poll && !!byTitle("bg_2") && !byTitle(t("toolCard.stopCommandTooltip")));
    poll.click();
    await wait(270);
    const terminal = host.querySelector<HTMLElement>("[data-terminal-surface]")!;
    assertTrue(!terminal.querySelector("code") && !terminal.textContent!.includes("$") && !byTitle(t("toolCard.stopCommandTooltip")));
    setPart({ ...base, state: { status: "pending", input: {}, raw: "" } });
    assertTrue(terminal.textContent!.includes(t("toolCard.statePending")));
    results.push("Log polling has no empty command or stop control, and pending calls don't claim completion");

    // Streaming running terminal: no container-type ancestor above the scroller,
    // prefix DOM nodes stay mounted across chunks, and scrollTop pins in the same frame.
    const makeLines = (from: number, count: number) =>
      Array.from({ length: count }, (_, i) => `=== RUN TestCase_${from + i}\n--- PASS: TestCase_${from + i} (0.01s)`).join("\n");
    setPart({
      ...base,
      state: {
        status: "running",
        input: { command: "go test -v ./...", description: "Run streaming test suite" },
        metadata: { output: makeLines(0, 28) },
        time: { start },
      },
    });
    await wait(60);
    const pre = host.querySelector<HTMLPreElement>("[data-shell-output-scroller]")!;
    assertTrue(Boolean(pre) && pre.scrollHeight > pre.clientHeight, "streaming shell output must overflow its bounded scroller");
    for (let ancestor: HTMLElement | null = pre.parentElement; ancestor && ancestor !== host; ancestor = ancestor.parentElement) {
      assertEqual(getComputedStyle(ancestor).containerType, "normal", "expanded terminal scroller must not sit inside a CSS size container");
    }
    const maxBefore = pre.scrollHeight - pre.clientHeight;
    assertTrue(Math.abs(pre.scrollTop - maxBefore) <= 2, `initial expanded running terminal should pin to bottom (${pre.scrollTop}/${maxBefore})`);

    const preservedPrefixNode = pre.childNodes[0];
    let removedNodes = 0;
    const observer = new MutationObserver((records) => {
      for (const r of records) removedNodes += r.removedNodes.length;
    });
    observer.observe(pre, { childList: true });
    setPart({
      ...base,
      state: {
        status: "running",
        input: { command: "go test -v ./...", description: "Run streaming test suite" },
        metadata: { output: makeLines(0, 34) },
        time: { start },
      },
    });
    // Synchronous same-frame check: scrollTop must already be at the new bottom without waiting for next rAF.
    const maxAfterAppend = pre.scrollHeight - pre.clientHeight;
    assertTrue(Math.abs(pre.scrollTop - maxAfterAppend) <= 2, `append must pin scrollTop in the same frame (${pre.scrollTop}/${maxAfterAppend})`);
    assertTrue(pre.childNodes[0] === preservedPrefixNode, "unchanged prefix DOM node must not be replaced on append");
    await Promise.resolve();
    assertEqual(removedNodes, 0, "append-only shell output must remove 0 existing DOM nodes");

    // Rolling-window shift preserves overlapping middle DOM nodes and stays pinned.
    const middleBefore = Array.from(pre.childNodes).find((n) => n.textContent?.includes("TestCase_15"));
    assertTrue(Boolean(middleBefore), "expected middle line node before rolling shift");
    setPart({
      ...base,
      state: {
        status: "running",
        input: { command: "go test -v ./...", description: "Run streaming test suite" },
        metadata: { output: `cut_head\n${makeLines(4, 34)}` },
        time: { start },
      },
    });
    const middleAfter = Array.from(pre.childNodes).find((n) => n.textContent?.includes("TestCase_15"));
    assertTrue(middleAfter === middleBefore, "rolling-window shift must preserve overlapping middle DOM node");
    const maxAfterRoll = pre.scrollHeight - pre.clientHeight;
    assertTrue(Math.abs(pre.scrollTop - maxAfterRoll) <= 2, `rolling shift must stay pinned in the same frame (${pre.scrollTop}/${maxAfterRoll})`);

    // Manual scroll-up pauses auto-follow; subsequent streaming output must not yank scrollTop back to bottom.
    pre.scrollTop = 40;
    pre.dispatchEvent(new Event("scroll"));
    setPart({
      ...base,
      state: {
        status: "running",
        input: { command: "go test -v ./...", description: "Run streaming test suite" },
        metadata: { output: `cut_head\n${makeLines(4, 38)}` },
        time: { start },
      },
    });
    assertEqual(pre.scrollTop, 40, "streaming output must not yank a reader who scrolled up");
    observer.disconnect();
    results.push("Expanded running terminal preserves DOM nodes, pins scrollTop in the same frame, avoids size containers, and respects scroll-up");

    // Categorized agent_report rows rendered in a fresh collapsed ToolCard.
    setLocaleState("zh-CN");
    const reportHost = document.createElement("div");
    reportHost.style.cssText = "width: 720px; padding: 12px";
    document.body.append(reportHost);
    const [reportPart, setReportPart] = createSignal<ToolPart>({
      ...base,
      id: "prt_agent_report_bg",
      tool: "agent_report",
      state: {
        status: "completed",
        input: { sender: "conv-1/task-38" },
        output:
          'Task id "conv-1/task-38" finished with result:\nDuration: 4.5s\nCommand exited with code 1.\n\nCommand output:\nFAIL src/models.test.ts\n\nLog: file:///Users/test/.gemini/antigravity-cli/brain/conv-1/.system_generated/tasks/task-38.log',
        title: "",
        metadata: {},
        time: { start, end: start + 4500 },
      },
    });
    const disposeReport = render(() => <ToolCard part={reportPart()} />, reportHost);
    try {
      await wait(60);
      assertTrue(reportHost.textContent!.includes(t("toolCard.actionBackgroundTaskFailed")));
      assertTrue(reportHost.textContent!.includes("FAIL src/models.test.ts"));
      assertEqual(reportHost.querySelector("[data-tool-error-badge]")?.textContent, "exit 1");
      assertTrue(!reportHost.querySelector("[data-agent-report-body]"), "agent_report starts collapsed");

      const trigger = reportHost.querySelector<HTMLElement>(".group\\/tool > div")!;
      trigger.click();
      await wait(240);
      const reportBody = reportHost.querySelector<HTMLElement>('[data-agent-report-body="background_task"]')!;
      assertTrue(Boolean(reportBody), "agent_report must render dedicated AgentReportBody");
      assertTrue(reportBody.textContent!.includes("task-38"));
      assertTrue(!reportBody.textContent!.includes(t("toolCard.arguments")), "agent_report body must not dump raw sender JSON arguments");
      assertTrue(!reportBody.textContent!.includes(".system_generated/tasks"), "agent_report body must strip internal brain log URI");

      // Cross-turn subagent reply surfaces subagent title, preview, and clickable Open Subagent action.
      setReportPart({
        ...base,
        id: "prt_agent_report_sub",
        tool: "agent_report",
        state: {
          status: "completed",
          input: { sender: "77777777-7777-7777-7777-777777777777" },
          output: "Audit finished with 0 regressions.",
          title: "Billing Auditor",
          metadata: {
            eventKind: "subagent_report",
            sessionId: "ses_child_billing",
            subagentTitle: "Billing Auditor",
          },
          time: { start, end: start + 1 },
        },
      });
      await wait(60);
      assertTrue(reportHost.textContent!.includes(t("toolCard.actionSubagentReport")));
      assertTrue(reportHost.textContent!.includes("Billing Auditor"));
      const jumpBtn = reportHost.querySelector<HTMLButtonElement>(`button[aria-label="${t("timeline.openSubagent")}"]`);
      assertTrue(Boolean(jumpBtn), "linked subagent agent_report must show Open Subagent button");
    } finally {
      disposeReport();
      reportHost.remove();
    }
    results.push("Agent report rows classify legacy background failures and cross-turn subagent replies without raw protocol dumps");

    // Internal Antigravity step-output read card, long-path filename preservation,
    // and generic tool card pre wrapping (no scrollbar clipping next section label).
    setLocaleState("zh-CN");
    const readHost = document.createElement("div");
    readHost.style.cssText = "width: 680px; padding: 12px";
    document.body.append(readHost);
    const brainOutputPath =
      "/Users/hugh/.gemini/antigravity-cli/brain/d65d5ddd-10ff-4e70-994e-853e49b58d9b/.system_generated/steps/41/output.txt";
    const [readPart, setReadPart] = createSignal<ToolPart>({
      ...base,
      id: "prt_read_internal",
      tool: "read",
      state: {
        status: "completed",
        input: { Path: brainOutputPath, filePath: brainOutputPath },
        output: "127 lines, 25721 bytes",
        title: "",
        metadata: {},
        time: { start, end: start + 500 },
      },
    });
    const disposeRead = render(() => <ToolCard part={readPart()} />, readHost);
    try {
      await wait(60);
      const expectedStepLabel = t("toolCard.stepOutputLabel", { step: "41" });
      const expectedStats = `${t("toolCard.readLinesCount", { count: 127 })} · 25.1 KB`;
      assertTrue(Boolean(readHost.querySelector('[data-internal-artifact-header="step_output"]')));
      assertTrue(readHost.textContent!.includes(t("toolCard.actionReadStepOutput")));
      assertTrue(readHost.textContent!.includes(expectedStepLabel));
      assertTrue(readHost.textContent!.includes(expectedStats));
      assertTrue(!readHost.textContent!.includes(".system_generated"), "header must not leak internal brain path");

      const trigger = readHost.querySelector<HTMLElement>(".group\\/tool > div")!;
      trigger.click();
      await wait(240);
      const readBody = readHost.querySelector<HTMLElement>('[data-read-tool-body="step_output"]')!;
      assertTrue(Boolean(readBody), "internal read must render dedicated ReadToolBody");
      assertTrue(!readBody.textContent!.includes(t("toolCard.arguments")), "single-path read must not dump raw JSON arguments");
      assertTrue(!readBody.textContent!.includes(t("toolCard.output")), "stats-only read must not render empty output block");
      assertTrue(!readBody.textContent!.includes(".system_generated"), "expanded read body must not leak internal brain path");
      assertTrue(readBody.textContent!.includes(expectedStats));
      assertTrue(readBody.textContent!.includes(t("toolCard.readSummaryOnlyHint")));

      // Regular file read with a very long directory keeps the short filename intact.
      const deepFile =
        "/Users/hugh/code/hoxi/hoxi/packages/very/deeply/nested/workspace/directory/structure/for/testing/output.txt";
      setReadPart({
        ...base,
        id: "prt_read_deep",
        tool: "read",
        state: {
          status: "completed",
          input: { Path: deepFile, filePath: deepFile, StartLine: 1, EndLine: 20 },
          output: "const ok = true;\nexport default ok;",
          title: "",
          metadata: {},
          time: { start, end: start + 120 },
        },
      });
      await wait(60);
      const fileBtn = readHost.querySelector<HTMLButtonElement>(`button[title="${deepFile}"]`)!;
      assertTrue(Boolean(fileBtn) && fileBtn.textContent === "output.txt");
      assertTrue(
        fileBtn.scrollWidth <= fileBtn.clientWidth + 1,
        `short filename must not be crushed by long dir (${fileBtn.scrollWidth} > ${fileBtn.clientWidth})`
      );
      assertTrue(readHost.textContent!.includes("const ok = true;"));

      // Generic tool card deduplicates Path/filePath and wraps long args cleanly above output label.
      const longTarget =
        "/Users/hugh/code/hoxi/hoxi/packages/very/deeply/nested/workspace/directory/structure/for/testing/long-arg-file.json";
      setReadPart({
        ...base,
        id: "prt_generic_wrap",
        tool: "mcp_inspect",
        state: {
          status: "completed",
          input: { Path: longTarget, filePath: longTarget },
          output: "inspection ok",
          title: "",
          metadata: {},
          time: { start, end: start + 100 },
        },
      });
      await wait(60);
      const preBlocks = Array.from(readHost.querySelectorAll<HTMLPreElement>("pre"));
      assertTrue(preBlocks.length >= 2, "generic tool must render arguments and output blocks");
      const argsPre = preBlocks[0];
      assertTrue(!argsPre.textContent!.includes('"Path"'), "generic tool args must deduplicate identical Path alias");
      assertTrue(argsPre.textContent!.includes('"filePath"'));
      assertTrue(
        argsPre.scrollWidth <= argsPre.clientWidth + 2,
        `wrapped args pre must not overflow horizontally (${argsPre.scrollWidth} > ${argsPre.clientWidth})`
      );
      const outputLabel = Array.from(readHost.querySelectorAll<HTMLElement>("div")).find(
        (el) => el.textContent === t("toolCard.output")
      )!;
      assertTrue(Boolean(outputLabel), "generic tool must show output section label");
      assertTrue(
        argsPre.getBoundingClientRect().bottom <= outputLabel.getBoundingClientRect().top + 0.5,
        "arguments pre must never overlap or clip the output label below"
      );
    } finally {
      disposeRead();
      readHost.remove();
    }
    results.push("Read cards hide internal brain paths, protect short filenames, deduplicate alias args, and never clip labels");
    return results;
  } finally {
    dispose();
    host.remove();
    setWorkspace("statusBySession", produce((statuses) => { delete statuses[sid]; }));
    setLocaleState(before);
  }
}
