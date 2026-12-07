// web/src/components/layout/CrossProjectNavView.tsx
// Cross-project session views (Recent / Attention / Running) for the left sidebar.
// Grouping and windowing live in ./cross-project-nav so they stay testable without a DOM.
import { createMemo, createSelector, createSignal, For, Show } from "solid-js";
import { Inbox, Layers, Plus } from "lucide-solid";
import {
  normalizeFolderPath,
  openHandoffModal,
  sessionActivityTime,
  setSidebarProjectMode,
  switchSidebarNavTab,
  workspace,
} from "../../store/workspace";
import type { SessionInfo } from "../../services/sse-types";
import { t } from "../../i18n";
import { Spinner } from "../icons";
import { SessionNavItem } from "./SessionNavItem";
import { COLLAPSED_SECTION_PAGE_SIZE } from "./session-history";
import {
  basename,
  dayLabel,
  FolderIcon,
  resolveActiveRootSessionID,
  shortenPath,
  type ProjectNavEntry,
} from "./left-nav-helpers";
import { collectPendingCollabProjects } from "./collab-badge-helpers";
import {
  collectCrossProjectSessions,
  filterCrossProjectSessions,
  groupRunningByProject,
  partitionAttentionSessions,
  selectRecentCrossProjectSessions,
  type AttentionSectionID,
  type CrossProjectSession,
} from "./cross-project-nav";
import { useNowTicker } from "./session-time-helpers";

export interface CrossProjectNavProps {
  allProjects: ProjectNavEntry[];
  projectSessions: Record<string, SessionInfo[]>;
  isLoading?: boolean;
  filterQuery: string;
  pendingSessions: Set<string>;
  onOpenCollabTasks?: (path: string) => void;
  onSelectSession: (path: string, sessionID: string) => void;
  onArchiveSession: (path: string, ev: MouseEvent, sessionID: string) => void;
  onDiscardSession: (path: string, ev: MouseEvent, sessionID: string) => Promise<void> | void;
}

function ImportSessionFooter() {
  return (
    <div class="pt-1">
      <button
        type="button"
        onClick={() => openHandoffModal()}
        class="w-full flex items-center gap-2 rounded-lg px-2 py-1.5 text-[12px] text-[var(--text-faint)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]/60 transition-colors cursor-pointer"
        title={t("leftNav.handoffTooltip")}
      >
        <Plus size={13.5} class="shrink-0 text-[var(--accent-primary)]" />
        <span>{t("leftNav.handoffBtn")}</span>
      </button>
    </div>
  );
}

function SectionHeader(props: { label: string; count: number; title?: string; color?: string }) {
  return (
    <div
      class="flex items-center gap-1.5 px-2.5 py-1 text-[11px] font-medium text-[var(--text-faint)]"
      title={props.title}
    >
      <Show when={props.color}>
        <FolderIcon open={true} color={props.color} class="w-3 h-3 shrink-0" />
      </Show>
      <span class="truncate">{props.label}</span>
      <span class="shrink-0 rounded bg-[var(--bg-inset)] px-1.5 py-0.2 font-mono">{props.count}</span>
    </div>
  );
}

const sameStringArray = (a: readonly string[], b: readonly string[]) =>
  a.length === b.length && a.every((v, i) => v === b[i]);

function SessionRow(props: {
  item: CrossProjectSession;
  filterQuery: string;
  showProjectBadge?: boolean;
  isSelected: (id: string) => boolean;
  pendingSessions: Set<string>;
  onSelectSession: (path: string, sessionID: string) => void;
  onArchiveSession: (path: string, ev: MouseEvent, sessionID: string) => void;
  onDiscardSession: (path: string, ev: MouseEvent, sessionID: string) => Promise<void> | void;
}) {
  const isActiveProject = () =>
    normalizeFolderPath(props.item.proj.path) === normalizeFolderPath(workspace.rootDir);
  return (
    <SessionNavItem
      session={props.item.session}
      active={isActiveProject() && props.isSelected(props.item.session.id)}
      canDelete={true}
      isArchived={false}
      showBranchIcon={true}
      projectName={props.showProjectBadge ? props.item.proj.name : undefined}
      projectTitle={props.showProjectBadge ? shortenPath(props.item.proj.path) : undefined}
      pendingSessions={props.pendingSessions}
      subagents={props.item.subagents}
      filterQuery={props.filterQuery}
      onSelect={() => props.onSelectSession(props.item.proj.path, props.item.session.id)}
      onSelectSubagent={(subID) => props.onSelectSession(props.item.proj.path, subID)}
      onArchive={(ev, id) => props.onArchiveSession(props.item.proj.path, ev, id)}
      onDiscard={(ev, id) => props.onDiscardSession(props.item.proj.path, ev, id)}
    />
  );
}

export function RecentTasksNavView(props: CrossProjectNavProps) {
  const now = useNowTicker();
  const activeRootID = createMemo(() => resolveActiveRootSessionID());
  const isSelectedSession = createSelector<string | null, string>(activeRootID);

  const allItems = createMemo(() =>
    collectCrossProjectSessions({
      allProjects: props.allProjects,
      projectSessions: props.projectSessions,
      filterQuery: "",
    }),
  );

  const filteredItems = createMemo(() =>
    filterCrossProjectSessions(allItems(), props.filterQuery),
  );

  const recentSelection = createMemo(() =>
    selectRecentCrossProjectSessions(filteredItems(), {
      now: now(),
      query: props.filterQuery,
      pendingSessions: props.pendingSessions,
      activeRootSessionID: activeRootID(),
    }),
  );

  const recentByID = createMemo(
    () => new Map(recentSelection().items.map((item) => [item.session.id, item])),
  );

  // Key `<For>` by stable session ID strings so inserting, reordering, or filtering
  // never unmounts surviving SessionNavItem subtrees.
  const recentIDs = createMemo(
    () => recentSelection().items.map((item) => item.session.id),
    [],
    { equals: sameStringArray },
  );

  return (
    <div class="sidebar-scroll hoxi-view-enter flex-1 min-h-0 overflow-y-auto pl-1 pr-2 py-1 space-y-0.5">
      <Show
        when={recentIDs().length > 0}
        fallback={
          <div class="px-3 py-6 flex items-center justify-center gap-1.5 text-center text-[12px] text-[var(--text-faint)]">
            <Show when={props.isLoading} fallback={<span>{t("leftNav.noThreads")}</span>}>
              <Spinner class="w-3.5 h-3.5" />
              <span>{t("common.loading")}</span>
            </Show>
          </div>
        }
      >
        <For each={recentIDs()}>
          {(sessionID, index) => {
            const item = createMemo(() => recentByID().get(sessionID));
            const label = createMemo(() => {
              const cur = item();
              if (!cur) return "";
              const current = dayLabel(sessionActivityTime(cur.session));
              const prevID = recentIDs()[index() - 1];
              const previous = prevID ? recentByID().get(prevID) : undefined;
              const prevLabel = previous ? dayLabel(sessionActivityTime(previous.session)) : "";
              return prevLabel === current ? "" : current;
            });
            return (
              <Show when={item()}>
                {(current) => (
                  <div class={label() && index() > 0 ? "pt-1.5 space-y-0.5" : "space-y-0.5"}>
                    <Show when={label()}>
                      <div class="px-2.5 py-0.5 text-[11px] font-medium text-[var(--text-faint)]">
                        {label()}
                      </div>
                    </Show>
                    <SessionRow
                      item={current()}
                      filterQuery={props.filterQuery}
                      showProjectBadge={true}
                      isSelected={isSelectedSession}
                      pendingSessions={props.pendingSessions}
                      onSelectSession={props.onSelectSession}
                      onArchiveSession={props.onArchiveSession}
                      onDiscardSession={props.onDiscardSession}
                    />
                  </div>
                )}
              </Show>
            );
          }}
        </For>
      </Show>

      <Show when={recentSelection().hiddenCount > 0}>
        <Show
          when={recentSelection().isSearchTruncated}
          fallback={
            <button
              type="button"
              onClick={() => switchSidebarNavTab("projects")}
              class="w-full flex items-center justify-center gap-1 rounded-lg px-2 py-1.5 text-[11.5px] font-medium text-[var(--text-muted)] hover:text-[var(--accent-primary)] hover:bg-[var(--bg-hover)]/60 transition-colors cursor-pointer"
            >
              <span>
                {t("leftNav.viewOlderInProjects", { count: recentSelection().hiddenCount })}
              </span>
              <span>→</span>
            </button>
          }
        >
          <div class="px-2.5 py-1 text-[11px] text-[var(--text-faint)]">
            {t("leftNav.searchTruncatedHint", {
              shown: recentIDs().length,
              total: recentSelection().totalMatches,
            })}
          </div>
        </Show>
      </Show>

      <Show when={!props.isLoading && allItems().length === 0}>
        <ImportSessionFooter />
      </Show>
    </div>
  );
}

export function RunningNavView(props: CrossProjectNavProps) {
  const isSelectedSession = createSelector<string | null, string>(() => resolveActiveRootSessionID());
  const allItems = createMemo(() =>
    collectCrossProjectSessions({
      allProjects: props.allProjects,
      projectSessions: props.projectSessions,
      filterQuery: "",
    }),
  );
  const filteredItems = createMemo(() =>
    filterCrossProjectSessions(allItems(), props.filterQuery),
  );
  const groups = createMemo(() => groupRunningByProject(filteredItems()));

  return (
    <div class="sidebar-scroll hoxi-view-enter flex-1 min-h-0 overflow-y-auto pl-1 pr-2 py-1 space-y-2">
      <div class="flex items-center justify-between gap-2 rounded-lg bg-[var(--bg-inset)]/70 px-2.5 py-1.5 text-[11.5px]">
        <span class="font-medium text-[var(--text-secondary)] truncate">{t("leftNav.runningTasks")}</span>
        <button
          type="button"
          onClick={() => setSidebarProjectMode("multi")}
          class="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] font-medium text-[var(--accent-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer shrink-0"
        >
          <Layers size={11.5} />
          <span>{t("leftNav.multiProject")}</span>
        </button>
      </div>
      <Show
        when={groups().length > 0}
        fallback={
          <div class="px-3 py-6 text-center text-[12px] text-[var(--text-faint)]">
            {t("leftNav.noRunningTasks")}
          </div>
        }
      >
        <For each={groups()}>
          {(group) => (
            <div class="space-y-0.5">
              <SectionHeader
                label={group.proj.name}
                count={group.sessions.length}
                title={shortenPath(group.proj.path)}
                color={group.proj.color}
              />
              <For each={group.sessions}>
                {(session) => (
                  <SessionRow
                    item={{
                      session,
                      proj: group.proj,
                      subagents: group.subagentsByRoot?.get(session.id),
                    }}
                    filterQuery={props.filterQuery}
                    isSelected={isSelectedSession}
                    pendingSessions={props.pendingSessions}
                    onSelectSession={props.onSelectSession}
                    onArchiveSession={props.onArchiveSession}
                    onDiscardSession={props.onDiscardSession}
                  />
                )}
              </For>
            </div>
          )}
        </For>
      </Show>
    </div>
  );
}

const ATTENTION_LABELS: Record<AttentionSectionID, () => string> = {
  approvals: () => t("leftNav.attentionApprovals"),
  awaiting: () => t("leftNav.attentionAwaitingReply"),
  completed: () => t("leftNav.attentionCompleted"),
  paused: () => t("leftNav.attentionPaused"),
};

export function AttentionNavView(props: CrossProjectNavProps) {
  const isSelectedSession = createSelector<string | null, string>(() => resolveActiveRootSessionID());
  const [sectionLimits, setSectionLimits] = createSignal<Partial<Record<AttentionSectionID, number>>>({});
  const allItems = createMemo(() =>
    collectCrossProjectSessions({
      allProjects: props.allProjects,
      projectSessions: props.projectSessions,
      filterQuery: "",
    }),
  );
  const filteredItems = createMemo(() =>
    filterCrossProjectSessions(allItems(), props.filterQuery),
  );
  const sections = createMemo(() =>
    partitionAttentionSessions(filteredItems(), props.pendingSessions),
  );
  const sectionsByID = createMemo(() => new Map(sections().map((s) => [s.id, s])));
  const sectionIDs = createMemo(
    () => sections().map((s) => s.id),
    [] as AttentionSectionID[],
    { equals: sameStringArray },
  );
  const projectByNormPath = createMemo(() => {
    const map = new Map<string, ProjectNavEntry>();
    for (const proj of props.allProjects) {
      map.set(normalizeFolderPath(proj.path), proj);
      for (const f of proj.folders) {
        const fp = normalizeFolderPath(f.path);
        if (fp && !map.has(fp)) map.set(fp, proj);
      }
    }
    return map;
  });
  const pendingCollabEntries = createMemo(() => {
    const q = props.filterQuery.trim().toLowerCase();
    const byPath = projectByNormPath();
    const grouped = new Map<string, { directory: string; name: string; color?: string; count: number }>();
    for (const entry of collectPendingCollabProjects()) {
      const proj = byPath.get(entry.directory);
      const directory = proj?.path || entry.directory;
      const key = normalizeFolderPath(directory);
      const existing = grouped.get(key);
      if (existing) {
        existing.count += entry.count;
      } else {
        grouped.set(key, {
          directory,
          name: proj?.name || entry.projectName || basename(entry.directory),
          color: proj?.color,
          count: entry.count,
        });
      }
    }
    const list = Array.from(grouped.values());
    if (!q) return list;
    return list.filter(
      (entry) => entry.name.toLowerCase().includes(q) || entry.directory.toLowerCase().includes(q),
    );
  });
  const totalPendingCollab = createMemo(() =>
    pendingCollabEntries().reduce((sum, entry) => sum + entry.count, 0),
  );

  return (
    <div class="sidebar-scroll hoxi-view-enter flex-1 min-h-0 overflow-y-auto pl-1 pr-2 py-1 space-y-2">
      <div class="flex items-center justify-between gap-2 rounded-lg bg-[var(--bg-inset)]/70 px-2.5 py-1.5 text-[11.5px]">
        <span class="font-medium text-[var(--text-secondary)] truncate">{t("leftNav.attentionTasks")}</span>
        <button
          type="button"
          onClick={() => setSidebarProjectMode("multi")}
          class="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] font-medium text-[var(--accent-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer shrink-0"
        >
          <Layers size={11.5} />
          <span>{t("leftNav.multiProject")}</span>
        </button>
      </div>
      <Show
        when={sectionIDs().length > 0 || pendingCollabEntries().length > 0}
        fallback={
          <div class="px-3 py-6 text-center text-[12px] text-[var(--text-faint)]">
            {t("leftNav.noAttentionTasks")}
          </div>
        }
      >
        <Show when={pendingCollabEntries().length > 0}>
          <div class="space-y-0.5" data-attention-collab-section>
            <SectionHeader label={t("leftNav.attentionCollabTasks")} count={totalPendingCollab()} />
            <For each={pendingCollabEntries()}>
              {(entry) => (
                <button
                  type="button"
                  data-attention-collab-project={entry.directory}
                  onClick={() => props.onOpenCollabTasks?.(entry.directory)}
                  title={`${shortenPath(entry.directory)} · ${t("leftNav.pendingCollabInProject", { count: entry.count })}`}
                  class="w-full flex items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]/75 hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                >
                  <span class="flex items-center gap-1.5 min-w-0 flex-1">
                    <FolderIcon open={false} color={entry.color} class="w-3.5 h-3.5 shrink-0" />
                    <span class="truncate font-medium">{entry.name}</span>
                  </span>
                  <span class="shrink-0 inline-flex items-center gap-1 rounded border border-[var(--warn-border)]/75 bg-[var(--warn-surface)] px-1.5 py-0.2 text-[11px] font-mono font-medium tabular-nums text-[var(--warn-text)]">
                    <Inbox size={10.5} class="shrink-0" />
                    <span>{entry.count}</span>
                  </span>
                </button>
              )}
            </For>
          </div>
        </Show>
        <For each={sectionIDs()}>
          {(sectionID) => {
            const section = createMemo(() => sectionsByID().get(sectionID));
            const visibleItems = createMemo(() => {
              const items = section()?.items ?? [];
              if (sectionID === "approvals") return items;
              const limit = sectionLimits()[sectionID] || COLLAPSED_SECTION_PAGE_SIZE;
              return items.slice(0, limit);
            });
            const itemByID = createMemo(
              () => new Map(visibleItems().map((item) => [item.session.id, item])),
            );
            const visibleIDs = createMemo(
              () => visibleItems().map((item) => item.session.id),
              [],
              { equals: sameStringArray },
            );
            const totalCount = () => section()?.items.length ?? 0;
            const remainingCount = () => Math.max(0, totalCount() - visibleIDs().length);
            return (
              <div class="space-y-0.5">
                <SectionHeader label={ATTENTION_LABELS[sectionID]()} count={totalCount()} />
                <For each={visibleIDs()}>
                  {(sessionID) => {
                    const item = createMemo(() => itemByID().get(sessionID));
                    return (
                      <Show when={item()}>
                        {(current) => (
                          <SessionRow
                            item={current()}
                            filterQuery={props.filterQuery}
                            showProjectBadge={true}
                            isSelected={isSelectedSession}
                            pendingSessions={props.pendingSessions}
                            onSelectSession={props.onSelectSession}
                            onArchiveSession={props.onArchiveSession}
                            onDiscardSession={props.onDiscardSession}
                          />
                        )}
                      </Show>
                    );
                  }}
                </For>
                <Show when={remainingCount() > 0}>
                  <button
                    type="button"
                    onClick={() =>
                      setSectionLimits((prev) => ({
                        ...prev,
                        [sectionID]:
                          (prev[sectionID] || COLLAPSED_SECTION_PAGE_SIZE) +
                          COLLAPSED_SECTION_PAGE_SIZE,
                      }))
                    }
                    class="w-full flex items-center justify-center rounded-lg px-2 py-1 text-[11.5px] font-medium text-[var(--accent-primary)] hover:bg-[var(--bg-hover)]/60 transition-colors cursor-pointer"
                  >
                    {t("leftNav.loadMoreSessions", { count: remainingCount() })}
                  </button>
                </Show>
              </div>
            );
          }}
        </For>
      </Show>
    </div>
  );
}
