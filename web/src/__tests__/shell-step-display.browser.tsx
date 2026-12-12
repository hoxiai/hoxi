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
    return results;
  } finally {
    dispose();
    host.remove();
    setWorkspace("statusBySession", produce((statuses) => { delete statuses[sid]; }));
    setLocaleState(before);
  }
}
