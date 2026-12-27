// web/src/components/timeline/ComposerSandboxPill.tsx
import { createEffect, createMemo, createSignal, on, onCleanup, Show } from "solid-js";
import { Presence } from "../motion/Presence";
import {
  Check,
  ChevronDown,
  FileDiff,
  Folder,
  GitBranch,
  GitFork,
  LoaderCircle,
  ShieldCheck,
} from "lucide-solid";
import {
  canForkSession,
  concurrentLocalPeerSessions,
  fetchSandboxSession,
  isSessionTaskActive,
  openDiffInInspector,
  refreshWorktreeStatus,
  sessionDockRequests,
  workspace,
} from "../../store/workspace";
import { isWorkSurface } from "../layout/surface-extension";
import { t } from "../../i18n";
import { collectCycleChangedFiles } from "./tool-card-state";
import { WorktreeVerifySection } from "./worktree-verify-section";
import CommandSandboxToggle from "./CommandSandboxToggle";
import SandboxLifecycleSection from "./SandboxLifecycleSection";

export function ComposerSandboxPill(props: {
  mode: "local" | "worktree";
  switching: boolean;
  sending?: boolean;
  busy: boolean;
  onToggle: (target: "local" | "worktree", onlyHere?: boolean) => void;
  sessionID?: string | null;
  directory?: string | null;
  forking?: boolean;
  onFork?: () => void;
}) {
  const [open, setOpen] = createSignal(false);
  const [errorMsg, setErrorMsg] = createSignal<string | null>(null);
  const [commandSandboxOn, setCommandSandboxOn] = createSignal(false);

  let buttonRef: HTMLButtonElement | undefined;
  let menuRef: HTMLDivElement | undefined;

  // The toggle lives inside the menu, so fetch the persisted state here as well
  // to keep the collapsed shield indicator accurate before the menu is opened.
  createEffect(() => {
    const id = props.sessionID;
    if (!id) {
      setCommandSandboxOn(false);
      return;
    }
    let stale = false;
    fetchSandboxSession(id)
      .then((state) => {
        if (!stale) setCommandSandboxOn(Boolean(state.enabled));
      })
      .catch(() => {
        if (!stale) setCommandSandboxOn(false);
      });
    onCleanup(() => {
      stale = true;
    });
  });

  createEffect(
    on(
      [() => props.sessionID, () => props.directory],
      () => setOpen(false),
      { defer: true }
    )
  );

  createEffect(() => {
    if (!open()) return;
    void refreshWorktreeStatus(props.sessionID);
    const handleClick = (e: MouseEvent) => {
      const target = e.target as Node;
      if (
        menuRef &&
        !menuRef.contains(target) &&
        buttonRef &&
        !buttonRef.contains(target)
      ) {
        setOpen(false);
      }
    };
    window.addEventListener("pointerdown", handleClick);
    onCleanup(() => window.removeEventListener("pointerdown", handleClick));
  });

  const activeWorktree = createMemo(() => {
    const id = props.sessionID;
    return workspace.worktreeBySession[id || "__root__"];
  });

  const canFork = createMemo(() => canForkSession(props.sessionID));
  const gitBranch = createMemo(() => activeWorktree()?.branch || "");
  const changedFilesCount = createMemo(() => {
    const id = props.sessionID;
    if (activeWorktree()?.dirty === false && !props.busy) return 0;
    if (id) {
      const sDiffs = workspace.diffsBySession[id] ?? [];
      if (sDiffs.length > 0) return sDiffs.length;
      const turns = workspace.messagesBySession[id] ?? [];
      if (turns.length > 0) return collectCycleChangedFiles(turns, id).length;
      return 0;
    }
    const rootDiffs = workspace.diffsBySession["__root__"];
    return rootDiffs ? rootDiffs.length : (activeWorktree()?.changedFiles ?? 0);
  });

  const isDefaultLocal = () => props.mode === "local";
  const concurrentLocalPeers = createMemo(() => {
    if (isWorkSurface() || props.mode !== "local") return [];
    return concurrentLocalPeerSessions(props.sessionID ?? null, props.directory);
  });
  const concurrentPeerTitles = createMemo(() =>
    concurrentLocalPeers()
      .map((p) => p.title?.trim() || p.id)
      .slice(0, 4)
      .join(", ")
  );
  const hasConcurrentLocalPeers = () => concurrentLocalPeers().length > 0;
  const dockWaiting = createMemo(() => sessionDockRequests(props.sessionID ?? null).waiting);
  const canIsolateFromNotice = () => !props.busy && !dockWaiting();
  const isolateDisabled = () =>
    props.switching || Boolean(props.sending) || isSessionTaskActive(props.sessionID ?? null);
  const hasCompactBadges = () =>
    changedFilesCount() > 0 ||
    commandSandboxOn() ||
    hasConcurrentLocalPeers() ||
    activeWorktree()?.setupStatus === "failed" ||
    activeWorktree()?.runStatus === "running";
  const pillTooltip = () => {
    if (props.mode === "worktree") {
      return `${t("timeline.sandboxWorktreeMode")} · ${t("timeline.sandboxWorktreeTooltip")}`;
    }
    const base = `${t("timeline.sandboxLocalMode")} · ${t("timeline.sandboxLocalTooltip")}`;
    if (!hasConcurrentLocalPeers()) return base;
    return `${base} · ${t("timeline.sharedBranchActiveTooltip", { titles: concurrentPeerTitles() })}`;
  };

  return (
    <div class="relative inline-block shrink-0 select-none">
      <button
        ref={buttonRef}
        type="button"
        data-testid="sandbox-pill-trigger"
        onClick={() => {
          setErrorMsg(null);
          setOpen((v) => !v);
        }}
        class={`inline-flex h-7 shrink-0 items-center justify-center whitespace-nowrap rounded-lg transition-colors cursor-pointer ${
          isDefaultLocal()
            ? hasCompactBadges()
              ? "gap-1 px-1.5"
              : "w-7"
            : "gap-1.5 px-2 text-[12px] font-medium"
        } ${
          open()
            ? "bg-[var(--bg-hover)] text-[var(--text-primary)]"
            : props.mode === "worktree"
              ? "text-[var(--accent-primary)] hover:bg-[var(--accent-surface)]"
              : "text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
        }`}
        title={pillTooltip()}
        aria-label={pillTooltip()}
      >
        <Show
          when={!props.switching}
          fallback={<LoaderCircle size={isDefaultLocal() ? 13.5 : 12} class="animate-spin shrink-0" />}
        >
          <GitBranch
            size={isDefaultLocal() ? 14 : 12.5}
            class={`shrink-0 ${
              props.mode === "worktree" ? "text-[var(--accent-primary)]" : ""
            }`}
          />
        </Show>

        <Show when={!isDefaultLocal()}>
          <span data-composer-wide-left="">{t("timeline.sandboxWorktreeMode")}</span>
        </Show>

        <Show when={changedFilesCount() > 0}>
          <span class="rounded-full bg-[var(--accent-surface)] px-1.5 py-0.2 font-mono text-[11px] text-[var(--accent-primary)]">
            {changedFilesCount()}
          </span>
        </Show>

        <Show when={hasConcurrentLocalPeers()}>
          <span
            data-testid="sandbox-concurrent-peers-dot"
            class="h-1.5 w-1.5 rounded-full bg-[var(--warn)] shrink-0"
            aria-hidden="true"
          />
        </Show>

        <Show when={activeWorktree()?.setupStatus === "failed"}>
          <span
            class="h-1.5 w-1.5 rounded-full bg-rose-500 shrink-0"
            title={t("timeline.worktreeSetupFailed")}
          />
        </Show>
        <Show when={activeWorktree()?.runStatus === "running"}>
          <span
            class="h-1.5 w-1.5 rounded-full bg-emerald-500 animate-pulse shrink-0"
            title={t("timeline.verifyRunBtn")}
          />
        </Show>

        <Show when={commandSandboxOn()}>
          <span
            class="shrink-0 text-[var(--accent-primary)]"
            title={t("timeline.commandSandboxOn")}
          >
            <ShieldCheck size={11.5} />
          </span>
        </Show>

        <Show when={!isDefaultLocal()}>
          <ChevronDown
            size={11}
            class={`shrink-0 text-[var(--text-muted)] transition-transform duration-200 ${
              open() ? "rotate-180" : ""
            }`}
          />
        </Show>
      </button>

      <Presence when={open()}>
        {(state) => (
        <div
          ref={menuRef}
          data-testid="sandbox-popover"
          data-state={state()}
          style={{ "--hoxi-origin": "bottom left" }}
          class="hoxi-popover absolute bottom-full left-0 mb-2 w-[304px] max-h-[min(70vh,640px)] overflow-y-auto rounded-2xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] p-1.5 z-50"
        >
          {/* Mode Options */}
          <div class="space-y-0.5">
            <button
              type="button"
              disabled={props.switching || props.busy}
              onClick={() => {
                if (props.mode === "worktree" && activeWorktree()?.dirty) {
                  setErrorMsg(t("timeline.sandboxDirtySwitchHint"));
                  return;
                }
                setErrorMsg(null);
                props.onToggle("local");
                setOpen(false);
              }}
              class={`w-full flex items-start gap-2.5 rounded-xl px-2.5 py-2 text-left transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed ${
                props.mode === "local"
                  ? "bg-[var(--accent-surface)] text-[var(--text-primary)]"
                  : "text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
              }`}
            >
              <div
                class={`mt-0.5 p-1 rounded-lg shrink-0 ${
                  props.mode === "local"
                    ? "bg-[var(--accent-primary)] text-[var(--accent-foreground)]"
                    : "bg-[var(--bg-inset)] text-[var(--text-muted)]"
                }`}
              >
                <Folder size={12} />
              </div>
              <div class="flex-1 min-w-0">
                <div class="text-[12px] font-medium">
                  {t("timeline.sandboxLocalMode")}
                </div>
                <p class="mt-0.5 text-[11px] leading-snug text-[var(--text-muted)]">
                  {t("timeline.sandboxLocalTooltip")}
                </p>
              </div>
              <Show when={props.mode === "local"}>
                <Check size={14} class="shrink-0 text-[var(--accent-primary)] mt-1" />
              </Show>
            </button>

            <button
              type="button"
              disabled={props.switching || props.busy}
              onClick={() => {
                props.onToggle("worktree");
                setOpen(false);
              }}
              class={`w-full flex items-start gap-2.5 rounded-xl px-2.5 py-2 text-left transition-colors cursor-pointer disabled:opacity-50 ${
                props.mode === "worktree"
                  ? "bg-[var(--accent-surface)] text-[var(--text-primary)]"
                  : "text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
              }`}
            >
              <div
                class={`mt-0.5 p-1 rounded-lg shrink-0 ${
                  props.mode === "worktree"
                    ? "bg-[var(--accent-primary)] text-[var(--accent-foreground)]"
                    : "bg-[var(--bg-inset)] text-[var(--text-muted)]"
                }`}
              >
                <GitBranch size={12} />
              </div>
              <div class="flex-1 min-w-0">
                <div class="text-[12px] font-medium">
                  {t("timeline.sandboxWorktreeMode")}
                </div>
                <p class="mt-0.5 text-[11px] leading-snug text-[var(--text-muted)]">
                  {t("timeline.sandboxWorktreeTooltip")}
                </p>
              </div>
              <Show when={props.mode === "worktree"}>
                <Check size={14} class="shrink-0 text-[var(--accent-primary)] mt-1" />
              </Show>
            </button>
          </div>

          <Show when={hasConcurrentLocalPeers()}>
            <div
              data-testid="sandbox-concurrent-peers-notice"
              class="mt-1.5 rounded-xl border border-[var(--warn-border)]/70 bg-[var(--warn-surface)] px-2.5 py-2 text-[11.5px]"
            >
              <div class="flex items-start gap-2">
                <GitBranch size={12.5} class="mt-0.5 shrink-0 text-[var(--warn)]" />
                <div class="min-w-0 flex-1 space-y-1">
                  <div class="font-medium text-[var(--warn-text)] leading-snug">
                    {t("timeline.sharedBranchActivePill", { count: concurrentLocalPeers().length })}
                  </div>
                  <Show when={concurrentPeerTitles()}>
                    <div
                      class="text-[11px] leading-snug text-[var(--text-secondary)] truncate"
                      title={concurrentPeerTitles()}
                    >
                      {concurrentPeerTitles()}
                    </div>
                  </Show>
                  <Show when={canIsolateFromNotice()}>
                    <button
                      type="button"
                      disabled={isolateDisabled()}
                      title={t("tasks.isolationHint")}
                      onClick={() => {
                        props.onToggle("worktree", true);
                        setOpen(false);
                      }}
                      class="mt-1 inline-flex items-center gap-1 rounded-lg bg-[var(--accent-surface)] px-2 py-1 text-[11px] font-medium text-[var(--accent-text)] hover:opacity-90 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
                    >
                      {props.sessionID ? t("timeline.sharedBranchIsolateBtn") : t("tasks.draftIsolate")}
                    </button>
                  </Show>
                </div>
              </div>
            </div>
          </Show>

          {/* OS-level Command Confinement */}
          <CommandSandboxToggle
            sessionID={props.sessionID}
            directory={props.directory}
            busy={props.busy || props.switching}
            onStateChange={(next) => setCommandSandboxOn(next.enabled)}
          />

          <Show when={errorMsg()}>
            <div class="mt-1.5 mx-1 rounded-lg border border-[var(--danger-border)] bg-[var(--danger-surface)] px-2 py-1 text-[11px] text-[var(--danger-text)] break-words">
              {errorMsg()}
            </div>
          </Show>

          {/* Worktree Setup Status/Retry & One-Click Run/Test/Preview */}
          <WorktreeVerifySection
            sessionID={props.sessionID}
            directory={activeWorktree()?.directory || workspace.rootDir || undefined}
            onCloseMenu={() => setOpen(false)}
          />

          <SandboxLifecycleSection
            sessionID={props.sessionID}
            busy={props.busy || props.switching}
            onClose={() => setOpen(false)}
          />

          {/* Git Branch, Diff Review & Session Fork */}
          <Show when={gitBranch() || props.sessionID}>
            <div class="mt-1.5 pt-1.5 border-t border-[var(--border-subtle)] space-y-0.5">
              <Show when={gitBranch()}>
                <button
                  type="button"
                  onClick={() => {
                    openDiffInInspector(
                      undefined,
                      props.sessionID ? "session" : "worktree"
                    );
                    setOpen(false);
                  }}
                  class="w-full flex items-center justify-between gap-2 rounded-xl px-2.5 py-1.5 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                >
                  <div class="flex items-center gap-2 min-w-0">
                    <FileDiff size={13} class="text-[var(--accent-primary)] shrink-0" />
                    <span class="truncate">{t("timeline.reviewDiffs")}</span>
                  </div>
                </button>
              </Show>

              <Show when={props.sessionID && props.onFork}>
                <button
                  type="button"
                  disabled={props.forking || !canFork()}
                  title={!canFork() ? t("timeline.runnerFeatureUnsupported") : undefined}
                  onClick={() => {
                    props.onFork?.();
                    setOpen(false);
                  }}
                  class="w-full flex items-center justify-between gap-2 rounded-xl px-2.5 py-1.5 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
                >
                  <div class="flex items-center gap-2 min-w-0">
                    <Show
                      when={!props.forking}
                      fallback={<LoaderCircle size={13} class="animate-spin shrink-0" />}
                    >
                      <GitFork size={13} class="text-[var(--text-muted)] shrink-0" />
                    </Show>
                    <span class="truncate">{t("timeline.forkHere")}</span>
                  </div>
                </button>
              </Show>
            </div>
          </Show>
        </div>
        )}
      </Presence>
    </div>
  );
}
