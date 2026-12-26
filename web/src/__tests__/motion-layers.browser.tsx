import { render } from "solid-js/web";
import { createSignal } from "solid-js";
import "../styles.css";
import "../themes-acg.css";
import "../motion-icons.css";
import "../transitions.css";
import { CompanionAvatar } from "../components/companion/companion-art";
import { AssistantTurnFooter } from "../components/timeline/AssistantTurnFooter";
import MarkdownView from "../components/timeline/MarkdownView";
import MermaidBlockCard from "../components/timeline/MermaidBlockCard";
import ThoughtBox from "../components/timeline/ThoughtBox";
import ToolCard from "../components/timeline/ToolCard";
import { UserTurnItem } from "../components/timeline/UserTurnItem";
import { locale, setLocaleState, t } from "../i18n";
import type { MessageInfo, MessagePart, ToolPart, ToolState } from "../services/sse-types";
import { setWorkspace, watchRendererMemory, workspace, type MessageTurn } from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";

const wait = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));
const nextFrames = () =>
  new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve())));

async function testGraphicsPressure(): Promise<string> {
  const root = document.documentElement;
  const prevWallpaperActive = root.dataset.wallpaperActive;
  const prevWallpaperBlur = root.dataset.wallpaperBlur;
  root.dataset.wallpaperActive = "true";
  root.dataset.wallpaperBlur = "true";

  const pane = document.createElement("section");
  pane.className = "pane-island";
  const drawer = document.createElement("aside");
  drawer.className = "hoxi-side-drawer bg-[var(--bg-panel)]";
  const host = document.createElement("div");
  host.className = "chat-composer-glass";
  pane.append(host, drawer);
  document.body.append(pane);
  const stop = watchRendererMemory();
  const notify = (detail: number) => window.dispatchEvent(new CustomEvent("hoxi:renderer-memory", { detail }));
  const [text, setText] = createSignal("starting");
  const dispose = render(() => <MarkdownView content={text()} streaming />, host);
  try {
    const normal = getComputedStyle(host).backdropFilter;
    const normalPaneBlur = getComputedStyle(pane).backdropFilter;
    const normalDrawerBlur = getComputedStyle(drawer).backdropFilter;
    assertTrue(normal.includes("blur"), "baseline composer blur missing");
    assertTrue(normalPaneBlur.includes("blur"), "baseline wallpaper pane blur missing");
    assertTrue(normalDrawerBlur.includes("blur"), "baseline wallpaper side drawer blur missing");
    assertTrue(
      getComputedStyle(pane).backgroundImage.includes("linear-gradient"),
      "wallpaper pane must start with translucent gradient"
    );
    notify(2);
    setText("starting the live stream under pressure");
    await nextFrames();
    assertEqual(getComputedStyle(host).backdropFilter, "none");
    assertEqual(getComputedStyle(pane).backdropFilter, "none");
    assertEqual(getComputedStyle(drawer).backdropFilter, "none");
    assertEqual(getComputedStyle(pane).contain, "layout paint", "high-memory pane must restore paint containment");
    assertTrue(
      getComputedStyle(pane).backgroundImage.includes("linear-gradient"),
      "high-memory wallpaper pane must keep translucent gradient instead of solid white"
    );
    assertEqual(
      getComputedStyle(pane).backgroundColor,
      "rgba(0, 0, 0, 0)",
      "high-memory wallpaper pane must not fall back to opaque background-color"
    );
    assertEqual(host.textContent, text(), "switching modes must not drop pending text");
    assertEqual(host.querySelector(".hoxi-stream-chunk"), null);
    const cursor = host.querySelector<HTMLElement>(".hoxi-stream-cursor")!;
    assertEqual(getComputedStyle(cursor).animationName, "none");
    notify(1);
    assertEqual(getComputedStyle(host).backdropFilter, normal);
    assertEqual(getComputedStyle(pane).backdropFilter, normalPaneBlur);
    assertEqual(getComputedStyle(drawer).backdropFilter, normalDrawerBlur);
    assertTrue(getComputedStyle(cursor).animationName !== "none");
    notify(2);
    stop();
    assertEqual(getComputedStyle(host).backdropFilter, normal, "cleanup must restore normal styles");
    assertEqual(getComputedStyle(pane).backdropFilter, normalPaneBlur, "cleanup must restore pane blur");
    return "high renderer memory suspends blur and stream animations while preserving wallpaper translucency and live text";
  } finally {
    dispose();
    stop();
    pane.remove();
    if (prevWallpaperActive === undefined) delete root.dataset.wallpaperActive;
    else root.dataset.wallpaperActive = prevWallpaperActive;
    if (prevWallpaperBlur === undefined) delete root.dataset.wallpaperBlur;
    else root.dataset.wallpaperBlur = prevWallpaperBlur;
  }
}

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

async function testTimelineStepScannability(): Promise<string> {
  const host = document.createElement("div");
  host.style.cssText = "width:420px";
  document.body.append(host);
  const previousLocale = locale();
  setLocaleState("zh-CN");
  const sid = "ses_scannability";
  const previousStatus = workspace.statusBySession[sid];
  setWorkspace("statusBySession", sid, { type: "idle" });

  const settledThoughtWithHeading: Extract<MessagePart, { type: "reasoning" }> = {
    type: "reasoning",
    id: "prt_thought_headed",
    sessionID: sid,
    messageID: "msg_scan",
    text: "**Refining state-based fallback**\n\nCheck state transitions.",
    time: { start: 1, end: 2 },
  };
  const liveSid = "ses_scannability_live";
  const previousLiveStatus = workspace.statusBySession[liveSid];
  setWorkspace("statusBySession", liveSid, { type: "busy" });
  const streamingThought: Extract<MessagePart, { type: "reasoning" }> = {
    type: "reasoning",
    id: "prt_thought_live",
    sessionID: liveSid,
    messageID: "msg_scan_live",
    text: "**Preparing build and PostgreSQL**\n\nStarting local database.",
    time: { start: 1 },
  };
  const multiPatch: ToolPart = {
    type: "tool",
    id: "prt_multi_patch",
    sessionID: sid,
    messageID: "msg_scan",
    callID: "call_patch",
    tool: "apply_patch",
    state: {
      status: "completed",
      input: {
        patch: [
          "*** Begin Patch",
          "*** Update File: ops/activate-release.sh",
          "@@",
          "-a",
          "+b",
          "*** Update File: ops/check-gate.sh",
          "@@",
          "-c",
          "+d",
          "*** Update File: docs/release.md",
          "@@",
          "-e",
          "+f",
          "*** End Patch",
        ].join("\n"),
      },
      output: "ok",
      title: "patched",
      metadata: {},
      time: { start: 1, end: 2 },
    },
  };
  const nonZeroShell: ToolPart = {
    type: "tool",
    id: "prt_nonzero_shell",
    sessionID: sid,
    messageID: "msg_scan",
    callID: "call_merge",
    tool: "bash",
    state: {
      status: "completed",
      input: { command: "set -euo pipefail\ngit merge --no-edit main || { git status; exit 1; }" },
      output: "CONFLICT",
      title: "bash",
      metadata: { exitCode: 1 },
      time: { start: 1, end: 2 },
    },
  };
  const readShell: ToolPart = {
    type: "tool",
    id: "prt_read_shell",
    sessionID: sid,
    messageID: "msg_scan",
    callID: "call_read",
    tool: "bash",
    state: {
      status: "completed",
      input: { command: "set -euo pipefail\nnl -ba ops/activate-release.sh | sed -n '1,195p'" },
      output: "1\t#!/usr/bin/env bash",
      title: "bash",
      metadata: {},
      time: { start: 1, end: 2 },
    },
  };

  const dispose = render(
    () => (
      <div>
        <div data-test="headed-thought"><ThoughtBox part={settledThoughtWithHeading} /></div>
        <div data-test="live-thought"><ThoughtBox part={streamingThought} /></div>
        <div data-test="multi-patch"><ToolCard part={multiPatch} /></div>
        <div data-test="nonzero-shell"><ToolCard part={nonZeroShell} /></div>
        <div data-test="read-shell"><ToolCard part={readShell} /></div>
      </div>
    ),
    host
  );

  try {
    await nextFrames();
    const headedText = host.querySelector('[data-test="headed-thought"]')?.textContent?.trim() ?? "";
    assertEqual(headedText, "Refining state-based fallback", "settled ThoughtBox with heading omits redundant prefix");
    const liveText = host.querySelector('[data-test="live-thought"]')?.textContent?.trim() ?? "";
    assertTrue(
      liveText.includes(t("timeline.thinking")),
      `streaming ThoughtBox must keep active thinking prefix, got: ${liveText}`
    );

    const patchEl = host.querySelector<HTMLElement>('[data-test="multi-patch"]')!;
    const zhMoreFiles = t("toolCard.moreFilesBadge", { count: 2 });
    assertTrue(patchEl.textContent?.includes(zhMoreFiles) ?? false, `multi-file patch must show explicit '${zhMoreFiles}', got: ${patchEl.textContent}`);
    const badgeWithTitle = patchEl.querySelector<HTMLElement>('[title*="check-gate.sh"]');
    assertTrue(Boolean(badgeWithTitle), "multi-file badge must list extra files in title tooltip");

    const shellEl = host.querySelector<HTMLElement>('[data-test="nonzero-shell"]')!;
    assertTrue(shellEl.textContent?.includes("git merge · git status") ?? false, `shell summary must drop set/exit, got: ${shellEl.textContent}`);
    const errBadge = shellEl.querySelector<HTMLElement>('[data-tool-error-badge="true"]');
    assertEqual(errBadge?.textContent?.trim(), "exit 1", "non-zero completed shell must show exit code badge");
    assertTrue(Boolean(errBadge && getComputedStyle(errBadge).display !== "none"), "exit badge must remain visible in narrow panes");

    const readEl = host.querySelector<HTMLElement>('[data-test="read-shell"]')!;
    assertTrue(readEl.textContent?.includes("activate-release.sh") ?? false, "set+nl|sed shell must render as file read");
    assertTrue(readEl.textContent?.includes(":1-195") ?? false, "set+nl|sed shell must preserve line range");
    assertTrue(readEl.textContent?.includes("ops/") ?? false, "file read header must include parent directory");

    setLocaleState("en-US");
    await nextFrames();
    assertTrue(patchEl.textContent?.includes("+2 files") ?? false, `en-US multi-file badge must show '+2 files', got: ${patchEl.textContent}`);

    return "settled thoughts omit duplicate prefixes, shell summaries skip set/exit, and narrow error + multi-file badges render cleanly";
  } finally {
    dispose();
    host.remove();
    setLocaleState(previousLocale);
    setWorkspace("statusBySession", sid, previousStatus);
    setWorkspace("statusBySession", liveSid, previousLiveStatus);
  }
}

async function testTurnFooterHoverVisibilityAndWallpaperIsolation(): Promise<string> {
  const root = document.documentElement;
  const prevWallpaperActive = root.dataset.wallpaperActive;
  const prevWallpaperBlur = root.dataset.wallpaperBlur;
  root.dataset.wallpaperActive = "true";
  root.dataset.wallpaperBlur = "true";

  const sid = "ses_footer_visibility_test";
  const prevStatus = workspace.statusBySession[sid];
  setWorkspace("statusBySession", sid, { type: "idle" });

  const now = Date.now();
  const assistantInfo: MessageInfo = {
    id: "msg_asst_footer_vis",
    sessionID: sid,
    role: "assistant",
    providerID: "openai",
    modelID: "gpt-5",
    tokens: { input: 240, output: 80, reasoning: 0, cache: { read: 0, write: 0 } },
    time: { created: now - 3_200, completed: now },
  };
  const assistantParts: MessagePart[] = [
    {
      type: "text",
      id: "prt_asst_footer_vis",
      sessionID: sid,
      messageID: assistantInfo.id,
      text: "Completed summary.",
    },
  ];
  const idleUserTurn: MessageTurn = {
    info: {
      id: "msg_user_idle_vis",
      sessionID: sid,
      role: "user",
      time: { created: now - 4_000 },
    },
    parts: [
      {
        type: "text",
        id: "prt_user_idle_vis",
        sessionID: sid,
        messageID: "msg_user_idle_vis",
        text: "Run checks",
      },
    ],
  };
  const undeliveredUserTurn: MessageTurn = {
    info: {
      id: "msg_user_undelivered_vis",
      sessionID: sid,
      role: "user",
      steerDelivery: "not_delivered",
      time: { created: now - 1_000 },
    },
    parts: [
      {
        type: "text",
        id: "prt_user_undelivered_vis",
        sessionID: sid,
        messageID: "msg_user_undelivered_vis",
        text: "Steer note",
      },
    ],
  };
  const allTurns: MessageTurn[] = [
    idleUserTurn,
    { info: assistantInfo, parts: assistantParts },
    undeliveredUserTurn,
  ];

  const host = document.createElement("div");
  host.className = "pane-island";
  host.style.cssText = "width:760px;padding:16px";
  document.body.append(host);

  const dispose = render(
    () => (
      <div>
        <div data-test="assistant-turn" class="group/turn">
          <AssistantTurnFooter
            info={assistantInfo}
            parts={assistantParts}
            turns={allTurns.slice(0, 2)}
            turnIndex={1}
            isSessionBusy={false}
          />
        </div>
        <div data-test="user-idle">
          <UserTurnItem
            turn={idleUserTurn}
            index={0}
            globalIndex={0}
            allTurns={allTurns}
            enterClass=""
            isSessionBusy={false}
            isTaskActive={false}
            isHighlighted={false}
          />
        </div>
        <div data-test="user-undelivered">
          <UserTurnItem
            turn={undeliveredUserTurn}
            index={2}
            globalIndex={2}
            allTurns={allTurns}
            enterClass=""
            isSessionBusy={false}
            isTaskActive={false}
            isHighlighted={false}
          />
        </div>
      </div>
    ),
    host
  );

  try {
    await nextFrames();
    const asstBar = host.querySelector<HTMLElement>(
      '[data-test="assistant-turn"] [data-turn-hover-actions="true"]'
    )!;
    assertTrue(Boolean(asstBar), "assistant footer hover bar must mount");
    const idleStyle = getComputedStyle(asstBar);
    assertEqual(idleStyle.visibility, "hidden", "unhovered assistant footer must be visibility:hidden so timestamps cannot leak");
    assertEqual(idleStyle.opacity, "0", "unhovered assistant footer must stay opacity:0");
    assertEqual(idleStyle.pointerEvents, "none", "unhovered assistant footer must ignore pointer events");
    assertEqual(idleStyle.textShadow, "none", "assistant footer must drop inherited wallpaper text-shadow");
    assertEqual(idleStyle.isolation, "isolate", "assistant footer must keep a constant isolated stacking context");
    assertEqual(idleStyle.zIndex, "auto", "idle assistant footer must stay below sticky z-10 scroll fades/headers");
    assertEqual(idleStyle.transform, "none", "assistant footer must not hold a persistent 3D transform layer");

    const telemetryBtn = asstBar.querySelector<HTMLButtonElement>("[data-turn-telemetry-trigger]")!;
    telemetryBtn.click();
    await nextFrames();
    const expandedStyle = getComputedStyle(asstBar);
    assertEqual(telemetryBtn.getAttribute("aria-expanded"), "true");
    assertEqual(expandedStyle.visibility, "visible", "expanded telemetry popover must keep footer atomically visible");
    assertEqual(expandedStyle.pointerEvents, "auto");
    assertEqual(expandedStyle.zIndex, "30", "expanded telemetry popover must elevate above sibling footers");

    telemetryBtn.click();
    await wait(220);
    assertEqual(getComputedStyle(asstBar).visibility, "hidden", "closing telemetry popover must restore visibility:hidden");

    const idleUserBar = host.querySelector<HTMLElement>(
      '[data-test="user-idle"] [data-turn-hover-actions="true"]'
    )!;
    assertEqual(getComputedStyle(idleUserBar).visibility, "hidden", "unhovered idle user footer must stay visibility:hidden");
    assertEqual(getComputedStyle(idleUserBar).textShadow, "none");

    const undeliveredBar = host.querySelector<HTMLElement>(
      '[data-test="user-undelivered"] [data-turn-hover-actions="true"]'
    )!;
    assertEqual(undeliveredBar.getAttribute("data-visible"), "true");
    assertEqual(getComputedStyle(undeliveredBar).visibility, "visible", "undelivered steer footer must remain visible");
    assertEqual(getComputedStyle(undeliveredBar).opacity, "1");

    return "turn hover footers stay visibility:hidden with isolated wallpaper text-shadow when idle and reveal atomically on open/pinned state";
  } finally {
    dispose();
    host.remove();
    setWorkspace("statusBySession", sid, prevStatus);
    if (prevWallpaperActive === undefined) delete root.dataset.wallpaperActive;
    else root.dataset.wallpaperActive = prevWallpaperActive;
    if (prevWallpaperBlur === undefined) delete root.dataset.wallpaperBlur;
    else root.dataset.wallpaperBlur = prevWallpaperBlur;
  }
}

export async function runBrowserTest(): Promise<string[]> {
  return [
    await testGraphicsPressure(),
    await testEntranceLayers(),
    await testCollapsedThoughtAndToolReleaseDom(),
    await testSkillReadIsNotExpandable(),
    await testMermaidErrorCleansBody(),
    await testTimelineStepScannability(),
    await testTurnFooterHoverVisibilityAndWallpaperIsolation(),
  ];
}
