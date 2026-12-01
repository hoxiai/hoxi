import { render } from "solid-js/web";
import { createSignal } from "solid-js";
import "../styles.css";
import "../themes-acg.css";
import "../motion-icons.css";
import "../transitions.css";
import { CompanionAvatar } from "../components/companion/companion-art";
import MermaidBlockCard from "../components/timeline/MermaidBlockCard";
import ThoughtBox from "../components/timeline/ThoughtBox";
import ToolCard from "../components/timeline/ToolCard";
import { locale, setLocaleState, t } from "../i18n";
import type { MessagePart, ToolPart, ToolState } from "../services/sse-types";
import { setWorkspace, workspace } from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";

const wait = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));
const nextFrames = () =>
  new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve())));

async function testEntranceLayers(): Promise<string> {
  const host = document.createElement("div");
  host.style.cssText = "--motion-enter:20ms;--motion-move:20ms;--ease-spring:linear;--ease-enter:linear;width:600px";
  document.body.append(host);
  const classes = [
    "animate-in", "hoxi-view-enter", "hoxi-view-enter-a", "hoxi-view-enter-b",
    "hoxi-drill-enter", "hoxi-drill-enter-a", "hoxi-drill-enter-b", "hoxi-fade-enter",
    "hoxi-item-enter", "hoxi-item-pop", "hoxi-step-enter",
  ];
  const rows = classes.map((name) => {
    const row = document.createElement("div");
    row.className = name;
    row.style.cssText = "height:100px;animation-duration:20ms;animation-delay:40ms";
    row.textContent = name;
    host.append(row);
    return row;
  });
  const hiddenTab = document.createElement("div");
  hiddenTab.className = "hoxi-tab-panel";
  hiddenTab.dataset.active = "false";
  host.append(hiddenTab);
  try {
    const animations = rows.flatMap((row) => row.getAnimations());
    assertEqual(animations.length, classes.length, "each entrance must actually animate");
    for (const row of rows) {
      assertTrue(Number(getComputedStyle(row).opacity) < 1, `${row.className} flashes before its delayed entrance`);
    }
    await Promise.all(animations.map((animation) => animation.finished));
    await nextFrames();
    const retained = rows.filter((row) => getComputedStyle(row).transform !== "none" || row.getAnimations().length > 0);
    assertEqual(retained.length, 0, `finished entrances retain animation/layer state: ${retained.map((row) => row.className).join(", ")}`);
    for (const row of rows) {
      assertEqual(getComputedStyle(row).opacity, "1");
      assertEqual(row.getBoundingClientRect().height, 100, "settling the entrance must preserve layout");
    }
    assertEqual(getComputedStyle(hiddenTab).transform, "none", "hidden inspector tab panel must not retain a 3D transform layer");
    return "11 delayed entrances release animation/transform state and hidden tab panels avoid persistent 3D layers";
  } finally { host.remove(); }
}

async function testCollapsedThoughtAndToolReleaseDom(): Promise<string> {
  const host = document.createElement("div");
  host.style.cssText = "width:760px";
  document.body.append(host);
  const thoughtPart: Extract<MessagePart, { type: "reasoning" }> = {
    type: "reasoning",
    id: "prt_thought_release_layer_test",
    sessionID: "ses_layer_test",
    messageID: "msg_layer_test",
    text: "**Check layers**\n\nVerify collapsed thought bodies unmount after closing.",
    time: { start: 1, end: 2 },
  };
  const toolPart: ToolPart = {
    type: "tool",
    id: "prt_tool_release_layer_test",
    sessionID: "ses_layer_test",
    messageID: "msg_layer_test",
    callID: "call_layer_test",
    tool: "bash",
    state: {
      status: "completed",
      input: { command: "echo ok" },
      output: "ok",
      title: "Run echo",
      metadata: {},
      time: { start: 1, end: 2 },
    },
  };
  const dispose = render(
    () => (
      <div>
        <div data-test="thought"><ThoughtBox part={thoughtPart} /></div>
        <div data-test="tool"><ToolCard part={toolPart} /></div>
        <div data-test="static-avatar"><CompanionAvatar persona="hoxi-chan" mood="idle" size="stage" static /></div>
      </div>
    ),
    host
  );
  try {
    await nextFrames();
    const thoughtRoot = host.querySelector<HTMLElement>('[data-test="thought"]')!;
    assertEqual(
      thoughtRoot.querySelector('[data-component="text-reveal"]'),
      null,
      "settled ThoughtBox header must not retain permanent TextReveal mask/transform layers"
    );
    thoughtRoot.querySelector<HTMLButtonElement>("button")!.click();
    await nextFrames();
    assertTrue(Boolean(thoughtRoot.querySelector("[data-thought-box-body]")), "ThoughtBox mounts body on expand");
    thoughtRoot.querySelector<HTMLButtonElement>("button")!.click();
    await wait(300);
    assertEqual(
      thoughtRoot.querySelector("[data-thought-box-body]"),
      null,
      "ThoughtBox must unmount its body DOM after collapsing"
    );

    const toolRoot = host.querySelector<HTMLElement>('[data-test="tool"]')!;
    toolRoot.querySelector<HTMLElement>(".group\\/tool > div")!.click();
    await nextFrames();
    assertTrue(Boolean(toolRoot.querySelector("[data-tool-card-body]")), "ToolCard mounts body on expand");
    toolRoot.querySelector<HTMLElement>(".group\\/tool > div")!.click();
    await wait(260);
    assertEqual(
      toolRoot.querySelector("[data-tool-card-body]"),
      null,
      "ToolCard must unmount its body DOM after collapsing"
    );

    const staticAvatar = host.querySelector<HTMLElement>('[data-test="static-avatar"] > div')!;
    assertEqual(
      staticAvatar.getAnimations().length,
      0,
      "offscreen static CompanionAvatar must not run infinite compositor animations"
    );
    return "settled ThoughtBox drops TextReveal, collapsed ThoughtBox/ToolCard unmount bodies, and static CompanionAvatar runs 0 animations";
  } finally {
    dispose();
    host.remove();
  }
}

async function testSkillReadIsNotExpandable(): Promise<string> {
  const host = document.createElement("div");
  document.body.append(host);
  const sid = "ses_skill_read_test";
  const input = { name: "sample-skill" };
  const output = '<skill name="sample-skill">Example skill instructions</skill>';
  const completed: ToolState = {
    status: "completed", input, output, title: "skill: sample-skill", metadata: {}, time: { start: 1, end: 2 },
  };
  const [state, setState] = createSignal<ToolState>({ status: "pending", input, raw: "" });
  const part: ToolPart = {
    type: "tool", id: "prt_skill_read_test", sessionID: sid, messageID: "msg_skill_read_test",
    callID: "call_skill_read_test", tool: "skill", get state() { return state(); },
  };
  const previousLocale = locale();
  const previousStatus = workspace.statusBySession[sid];
  setLocaleState("zh-CN");
  setWorkspace("statusBySession", sid, { type: "busy" });
  const dispose = render(() => <ToolCard part={part} defaultExpanded />, host);
  try {
    assertEqual(host.textContent?.trim(), `${t("toolCard.skillReadPending")} · sample-skill`);
    setState({ status: "running", input, time: { start: 1 } });
    assertEqual(host.textContent?.trim(), `${t("toolCard.skillReading")} · sample-skill`);
    setWorkspace("statusBySession", sid, { type: "idle" });
    assertEqual(host.textContent?.trim(), `${t("toolCard.skillReadInterrupted")} · sample-skill`);
    setState(completed);
    const readSummary = `${t("toolCard.skillRead")} · sample-skill`;
    assertEqual(host.textContent?.trim(), readSummary);
    host.firstElementChild?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    await nextFrames();
    assertEqual(host.querySelector("[data-tool-card-body], .hoxi-chevron, button, pre"), null);
    assertEqual(host.textContent?.trim(), readSummary, "instructions stay hidden after clicking");

    setState({ ...completed, input: {}, metadata: { name: "sample-skill" } });
    assertEqual(host.textContent?.trim(), readSummary);
    setState({ ...completed, input: {}, title: "skills", output: "Available skills" });
    assertEqual(host.textContent?.trim(), t("toolCard.skillListRead"));
    setState({ status: "error", input, error: "Skill unavailable", time: { start: 1, end: 2 } });
    assertEqual(host.textContent?.trim(), `${t("toolCard.skillReadFailed")} · sample-skill`);
    setLocaleState("en-US");
    setState(completed);
    assertEqual(host.textContent?.trim(), "Skill read · sample-skill");
    return "skill events show one non-expandable status row without arguments or instructions";
  } finally {
    dispose();
    host.remove();
    setLocaleState(previousLocale);
    setWorkspace("statusBySession", sid, previousStatus);
  }
}

async function testMermaidErrorCleansBody(): Promise<string> {
  const host = document.createElement("div");
  host.style.cssText = "width:600px";
  document.body.append(host);
  const dispose = render(() => <MermaidBlockCard code={"graph TD\n  A --> --> B"} />, host);
  try {
    const deadline = performance.now() + 8000;
    while (performance.now() < deadline && !host.querySelector("[data-mermaid-error]")) {
      await wait(40);
    }
    assertTrue(
      Boolean(host.querySelector("[data-mermaid-error]")),
      "MermaidBlockCard must reach the renderError state for invalid syntax"
    );
    await nextFrames();
    const leaked = Array.from(
      document.querySelectorAll('[id^="hoxi-mermaid-"], [id^="dhoxi-mermaid-"], [id^="ihoxi-mermaid-"]')
    );
    assertEqual(
      leaked.length,
      0,
      `failed Mermaid render leaked temp DOM nodes onto document.body: ${leaked.map((n) => n.id).join(", ")}`
    );
    return "failed MermaidBlockCard renders leave 0 temporary SVG containers in document.body";
  } finally {
    dispose();
    host.remove();
  }
}

export async function runBrowserTest(): Promise<string[]> {
  return [
    await testEntranceLayers(),
    await testCollapsedThoughtAndToolReleaseDom(),
    await testSkillReadIsNotExpandable(),
    await testMermaidErrorCleansBody(),
  ];
}
