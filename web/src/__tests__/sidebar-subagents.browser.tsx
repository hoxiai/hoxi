import { createSignal } from "solid-js";
import { render } from "solid-js/web";
import "../styles.css";
import "../transitions.css";
import { SessionNavItem } from "../components/layout/SessionNavItem";
import SessionSubagentsPopover from "../components/layout/SessionSubagentsPopover";
import { t } from "../i18n";
import type { SessionInfo } from "../services/sse-types";
import { clearSubagentDrawerOverride, setWorkspace, workspace } from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";

const wait = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));
const nextFrames = () =>
  new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve())));

function makeSession(id: string, title: string, parentID?: string, agent?: string): SessionInfo {
  return {
    id,
    title,
    parentID,
    agent,
    directory: "/repo-sidebar-subagents",
    time: { created: 1_750_000_000_000, updated: 1_750_000_000_000 },
  };
}

export async function runBrowserTest(): Promise<string[]> {
  const root = makeSession("ses_sidebar_root", "Refactor gateway auth");
  const doneChild = makeSession("ses_sidebar_done", "Inspect tokens (@explore subagent)", root.id, "explore");
  const liveChild = makeSession("ses_sidebar_live", "Audit session store (@review subagent)", root.id, "review");
  const secondChild = makeSession("ses_sidebar_next", "Verify error paths (@scout subagent)", root.id, "scout");
  const subagents = [doneChild, liveChild, secondChild];

  const [pending, setPending] = createSignal<Set<string>>(new Set());
  const [filterQuery, setFilterQuery] = createSignal("");

  clearSubagentDrawerOverride(root.id);
  setWorkspace({
    rootDir: "/repo-sidebar-subagents",
    activeSessionID: root.id,
    sessions: [root, ...subagents],
    statusBySession: {},
    pendingPermissions: [],
    pendingQuestions: [],
    unreadCompletedBySession: {},
  });

  const host = document.createElement("div");
  host.style.cssText = "width:268px";
  document.body.append(host);

  const dispose = render(
    () => (
      <SessionNavItem
        session={root}
        active={true}
        canDelete={true}
        pendingSessions={pending()}
        subagents={subagents}
        filterQuery={filterQuery()}
        onSelect={() => setWorkspace("activeSessionID", root.id)}
        onSelectSubagent={(id) => setWorkspace("activeSessionID", id)}
        onDiscard={() => {}}
      />
    ),
    host,
  );

  const results: string[] = [];
  try {
    await nextFrames();

    // 1. Idle completed subagents are completely hidden from the sidebar.
    assertEqual(host.querySelector("[data-subagent-badge]"), null, "idle session must not show subagent badge");
    assertEqual(host.querySelectorAll("[data-subagent-row]").length, 0, "idle session must not render completed subagents");
    results.push("idle historical subagents stay hidden with no badge or rows");

    // 2. Running subagent surfaces ONLY the live child, with single-glyph minimal row (no inline @agent badge pill).
    setWorkspace("statusBySession", liveChild.id, { type: "busy" });
    await nextFrames();
    const badge = host.querySelector<HTMLButtonElement>("[data-subagent-badge]");
    assertTrue(Boolean(badge), "running subagent shows parent badge");
    assertEqual(badge!.textContent?.trim(), "1", "parent badge counts only live subagents");
    const liveRows = host.querySelectorAll<HTMLElement>("[data-subagent-row]");
    assertEqual(liveRows.length, 1, "only running subagent renders in drawer");
    assertEqual(liveRows[0].dataset.subagentRow, liveChild.id);
    assertEqual(liveRows[0].textContent?.includes("@review"), false, "compact row omits redundant @agent pill");
    const titleSpan = liveRows[0].querySelector<HTMLElement>("span[title]");
    assertTrue(Boolean(titleSpan?.getAttribute("title")?.includes("@review")), "row tooltip retains @agent context");
    results.push("running subagent auto-expands only live row with single-glyph layout");

    // 3. Manual collapse suppresses the current live burst, then releases once the burst finishes.
    badge!.click();
    await wait(260);
    assertEqual(host.querySelectorAll("[data-subagent-row]").length, 0, "manual collapse unmounts drawer rows");
    assertTrue(Boolean(host.querySelector("[data-subagent-badge]")), "parent badge stays visible while child is still running");

    // Finish burst -> badge disappears cleanly.
    setWorkspace("statusBySession", liveChild.id, { type: "idle" });
    await nextFrames();
    assertEqual(host.querySelector("[data-subagent-badge]"), null, "badge disappears when live subagents finish");

    // Next burst starts -> drawer auto-expands again without staying permanently suppressed.
    setWorkspace("statusBySession", secondChild.id, { type: "busy" });
    await nextFrames();
    assertEqual(host.querySelectorAll("[data-subagent-row]").length, 1, "new live burst auto-expands after previous suppression ended");
    assertEqual(
      host.querySelector<HTMLElement>("[data-subagent-row]")?.dataset.subagentRow,
      secondChild.id,
    );
    setWorkspace("statusBySession", secondChild.id, { type: "idle" });
    await wait(260);
    assertEqual(host.querySelectorAll("[data-subagent-row]").length, 0, "finished burst auto-retracts and unmounts");
    results.push("manual collapse scopes to active burst and auto-retracts on completion");

    // 4. Pending approval, active selection, and sidebar search each surface only the relevant child.
    setPending(new Set([doneChild.id]));
    await nextFrames();
    assertEqual(host.querySelectorAll("[data-subagent-row]").length, 1, "pending approval surfaces only waiting child");
    assertEqual(
      host.querySelector<HTMLElement>("[data-subagent-row]")?.dataset.subagentRow,
      doneChild.id,
    );
    setPending(new Set<string>());
    await wait(260);

    setWorkspace("activeSessionID", doneChild.id);
    await nextFrames();
    assertEqual(host.querySelectorAll("[data-subagent-row]").length, 1, "viewing a child anchors only that child in sidebar");
    setWorkspace("activeSessionID", root.id);
    await wait(260);
    assertEqual(host.querySelectorAll("[data-subagent-row]").length, 0, "returning to parent hides completed child again");

    setFilterQuery("tokens");
    await nextFrames();
    assertEqual(host.querySelectorAll("[data-subagent-row]").length, 1, "search query surfaces matching historical child");
    assertEqual(
      host.querySelector<HTMLElement>("[data-subagent-row]")?.dataset.subagentRow,
      doneChild.id,
    );
    setFilterQuery("");
    await wait(260);
    assertEqual(host.querySelectorAll("[data-subagent-row]").length, 0, "clearing search hides historical child");
    results.push("pending approval, active selection, and search surface only relevant subagents");

    // 5. Header SessionSubagentsPopover: hidden with 0 subagents; shows quiet pill & sorted popover when subagents exist.
    const emptyRoot = makeSession("ses_hdr_empty", "Standalone thread");
    const hdrHost = document.createElement("div");
    hdrHost.style.cssText = "padding:16px";
    document.body.append(hdrHost);
    const disposeHeader = render(() => <SessionSubagentsPopover />, hdrHost);
    try {
      setWorkspace({
        activeSessionID: emptyRoot.id,
        sessions: [emptyRoot, root, ...subagents],
        statusBySession: {},
        pendingPermissions: [],
        pendingQuestions: [],
        inspectorOpen: false,
        inspectorTab: "diffs",
      });
      await nextFrames();
      assertEqual(
        hdrHost.querySelector("[data-header-subagents-trigger]"),
        null,
        "header trigger stays hidden when conversation has no subagents",
      );

      // Switch to conversation with 3 completed subagents -> quiet pill shows total count "3"
      setWorkspace("activeSessionID", root.id);
      await nextFrames();
      const trigger = hdrHost.querySelector<HTMLButtonElement>("[data-header-subagents-trigger]");
      assertTrue(Boolean(trigger), "header trigger appears when conversation has subagents");
      assertEqual(trigger!.textContent?.trim(), "3", "settled trigger shows total count");

      // While 1 of 3 is running -> shows "1/3" and pins running item first in popover
      setWorkspace("statusBySession", liveChild.id, { type: "busy" });
      await nextFrames();
      assertEqual(trigger!.textContent?.trim(), "1/3", "running trigger shows active/total ratio");

      trigger!.click();
      await nextFrames();
      const popover = document.querySelector<HTMLElement>("[data-header-subagents-popover]");
      assertTrue(Boolean(popover), "clicking trigger opens subagents popover");
      const popRows = Array.from(popover!.querySelectorAll<HTMLElement>("[data-header-subagent-row]"));
      assertEqual(popRows.length, 3, "popover lists all subagents of the conversation");
      assertEqual(popRows[0].dataset.headerSubagentRow, liveChild.id, "running subagent sorts to top");
      assertTrue(Boolean(popRows[0].textContent?.includes("@review")), "popover row shows subtle @agent label");

      // Clicking footer opens Inspector Tasks tab and closes popover
      const openTasksBtn = Array.from(popover!.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(t("header.subagentsOpenTasksPanel")),
      );
      assertTrue(Boolean(openTasksBtn), "footer provides shortcut to Tasks panel");
      openTasksBtn!.click();
      await nextFrames();
      assertEqual(workspace.inspectorOpen, true, "clicking footer opens Inspector");
      assertEqual(workspace.inspectorTab, "tasks", "clicking footer switches Inspector to tasks tab");

      // Re-open while viewing a child subagent -> shows Back to main session button & hides redundant footer
      setWorkspace("activeSessionID", doneChild.id);
      await nextFrames();
      trigger!.click();
      await nextFrames();
      const childPopover = document.querySelector<HTMLElement>("[data-header-subagents-popover]");
      assertTrue(Boolean(childPopover), "popover works while viewing child subagent");
      const backBtn = Array.from(childPopover!.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(t("timeline.backToMainSession")),
      );
      assertTrue(Boolean(backBtn), "popover shows return-to-main action when viewing a child");
      assertEqual(
        Array.from(childPopover!.querySelectorAll("button")).some((btn) =>
          btn.textContent?.includes(t("header.subagentsOpenTasksPanel")),
        ),
        false,
        "footer hides once Inspector Tasks tab is already open",
      );

      // Escape closes the popover cleanly
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      await wait(220);
      assertEqual(document.querySelector("[data-header-subagents-popover]"), null, "Escape dismisses popover");
      results.push("header subagents popover stays hidden when empty and surfaces all conversation subagents cleanly");
    } finally {
      disposeHeader();
      hdrHost.remove();
    }

    return results;
  } finally {
    dispose();
    clearSubagentDrawerOverride(root.id);
    host.remove();
  }
}
