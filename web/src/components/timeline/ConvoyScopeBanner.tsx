// web/src/components/timeline/ConvoyScopeBanner.tsx
// Shared preflight hook and actionable notice banner for convoy subtasks
// targeting directories outside the active workspace or blocked by scope policy.
import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import { AlertTriangle, FolderPlus, LoaderCircle, Pencil } from "lucide-solid";
import { t } from "../../i18n";
import {
  addFolderPathsToWorkspace,
  appSettings,
  errorMessageOf,
  inspectTasksLocalWorkspaceScope,
  normalizeFolderPath,
  preflightConvoyTaskScopes,
  resolveEditableTargetPaths,
  shortenPath,
  summarizeConvoyScopeIssues,
  workspaceFoldersForDir,
  type ConvoyScopeErrorPayload,
  type ConvoyScopeIssue,
  type ConvoyScopeIssueSummary,
  type EditableConvoyTaskInput,
  type ScopeCheckTaskLike,
} from "../../store/workspace";

export interface ConvoyScopeGuard {
  summary: () => ConvoyScopeIssueSummary | null;
  externalTaskIndices: () => ReadonlySet<number>;
  adding: () => boolean;
  hasActiveScopeError: () => boolean;
  addAndRun: (afterAdd?: () => void) => Promise<void>;
}

export function useConvoyScopeGuard(params: {
  enabled: () => boolean;
  editing?: () => boolean;
  resetKey?: () => string;
  directory: () => string;
  parentSessionID: () => string | null | undefined;
  tasks: () => readonly EditableConvoyTaskInput[];
  submitScopeError: () => ConvoyScopeErrorPayload | null;
  onWorkspaceResolved?: () => void;
  onAddError?: (message: string) => void;
}): ConvoyScopeGuard {
  const [preflightIssues, setPreflightIssues] = createSignal<ConvoyScopeIssue[]>([]);
  const [adding, setAdding] = createSignal(false);
  let scopeGen = 0;
  let preflightGen = 0;
  let disposed = false;

  onCleanup(() => {
    disposed = true;
    scopeGen++;
    preflightGen++;
  });

  // Invalidate in-flight add-and-start or preflight calls if the host card/modal
  // switches identity, directory, or leaves draft mode while async work runs.
  createEffect(() => {
    void params.enabled();
    void params.directory().trim();
    void (params.resetKey?.() ?? "");
    scopeGen++;
    setAdding(false);
  });

  const checkTasks = createMemo<ScopeCheckTaskLike[]>(() => {
    if (!params.enabled()) return [];
    return params.tasks().map((task) => ({
      id: task.id.trim(),
      directory: task.directory.trim(),
      targetPaths: resolveEditableTargetPaths(task).paths,
    }));
  });

  const allowAdditionalFolders = createMemo(() => appSettings.approvalMode !== "unattended");

  const localInspection = createMemo(() => {
    const dir = params.directory().trim();
    if (!params.enabled() || !dir) {
      return {
        needsServerPreflight: false,
        externalTaskIndices: new Set<number>(),
        externalPaths: [],
      };
    }
    return inspectTasksLocalWorkspaceScope(checkTasks(), dir, {
      allowAdditionalFolders: allowAdditionalFolders(),
    });
  });

  const foldersKey = createMemo(() => {
    const dir = params.directory().trim();
    if (!dir) return "";
    return workspaceFoldersForDir(dir)
      .map((f) => normalizeFolderPath(f.path))
      .filter(Boolean)
      .join("\0");
  });

  const tasksScopeKey = createMemo(() =>
    checkTasks()
      .map((task) => `${task.id || ""}\x1f${task.directory || ""}\x1f${(task.targetPaths ?? []).join("\x1e")}`)
      .join("\n")
  );

  // Clear stale "outside_workspace" submit errors automatically if the user
  // added the missing folder via another UI (e.g. sidebar workspace settings).
  createEffect(() => {
    void foldersKey();
    const submitErr = params.submitScopeError();
    if (
      submitErr &&
      submitErr.code === "outside_workspace" &&
      !localInspection().needsServerPreflight
    ) {
      params.onWorkspaceResolved?.();
    }
  });

  // Run lightweight backend preflight ONLY when at least one task references a
  // path outside the configured workspace folders (zero overhead on normal plans).
  createEffect(() => {
    const active = params.enabled();
    const dir = params.directory().trim();
    const parentSid = (params.parentSessionID() || "").trim();
    const local = localInspection();
    const isEditing = Boolean(params.editing?.());
    void foldersKey();
    void tasksScopeKey();
    void allowAdditionalFolders();

    if (!active || !dir || !local.needsServerPreflight) {
      preflightGen++;
      setPreflightIssues([]);
      return;
    }

    const gen = ++preflightGen;
    const tasksSnapshot = checkTasks();
    const run = () => {
      void preflightConvoyTaskScopes({
        directory: dir,
        parentSessionID: parentSid || undefined,
        tasks: tasksSnapshot,
      })
        .then((issues) => {
          if (disposed || gen !== preflightGen) return;
          setPreflightIssues(issues);
        })
        .catch(() => {
          if (disposed || gen !== preflightGen) return;
          setPreflightIssues([]);
        });
    };

    if (isEditing) {
      const timer = setTimeout(run, 180);
      onCleanup(() => clearTimeout(timer));
      return;
    }
    run();
  });

  const activeSubmitScopeError = createMemo(() => {
    if (!params.enabled()) return null;
    const err = params.submitScopeError();
    if (!err) return null;
    if (err.code === "outside_workspace" && !localInspection().needsServerPreflight) {
      return null;
    }
    return err;
  });

  const summary = createMemo(() => {
    if (!params.enabled()) return null;
    const submitErr = activeSubmitScopeError();
    if (submitErr) return summarizeConvoyScopeIssues(submitErr.issues);
    const issues = preflightIssues();
    if (issues.length > 0) return summarizeConvoyScopeIssues(issues);
    return null;
  });

  const externalTaskIndices = createMemo(() => {
    const out = new Set<number>(localInspection().externalTaskIndices);
    const sum = summary();
    if (!sum) return out;
    const issueTaskIDs = new Set(
      sum.issues.map((i) => (i.taskID || "").trim()).filter(Boolean)
    );
    if (issueTaskIDs.size > 0) {
      const list = params.tasks();
      for (let i = 0; i < list.length; i++) {
        if (issueTaskIDs.has(list[i].id.trim())) out.add(i);
      }
    }
    return out;
  });

  const addAndRun = async (afterAdd?: () => void) => {
    const dir = params.directory().trim();
    const sum = summary();
    const roots = sum?.addableRoots ?? [];
    if (!dir || roots.length === 0 || adding()) return;
    const gen = scopeGen;
    setAdding(true);
    try {
      const ok = await addFolderPathsToWorkspace(dir, roots);
      if (disposed || gen !== scopeGen) return;
      if (!ok) {
        params.onAddError?.(t("timeline.convoyScopeForbiddenHint"));
        return;
      }
      preflightGen++;
      setPreflightIssues([]);
      params.onWorkspaceResolved?.();
      afterAdd?.();
    } catch (err) {
      if (!disposed && gen === scopeGen) {
        params.onAddError?.(errorMessageOf(err, t("common.error")));
      }
    } finally {
      if (!disposed && gen === scopeGen) setAdding(false);
    }
  };

  return {
    summary,
    externalTaskIndices,
    adding,
    hasActiveScopeError: () => Boolean(activeSubmitScopeError()),
    addAndRun,
  };
}

function isRepoRootSuggested(summary: ConvoyScopeIssueSummary): boolean {
  return summary.issues.some((issue) => {
    if (issue.code !== "outside_workspace") return false;
    const p = normalizeFolderPath(issue.path);
    const r = normalizeFolderPath(issue.suggestedRoot);
    return Boolean(p && r && p !== r);
  });
}

export function ConvoyScopeBanner(props: {
  summary: ConvoyScopeIssueSummary | null;
  adding?: boolean;
  disabled?: boolean;
  onAddAndStart?: () => void;
  onAddOnly?: () => void;
  onEditDirectory?: (taskID: string) => void;
}) {
  const isOutsideOnly = createMemo(() => {
    const s = props.summary;
    return Boolean(s && s.primaryCode === "outside_workspace");
  });

  const headline = createMemo(() => {
    const s = props.summary;
    if (!s) return "";
    switch (s.primaryCode) {
      case "outside_workspace":
        return s.affectedPaths.length > 1
          ? t("timeline.convoyScopeOutsideTitleMulti", { count: s.affectedPaths.length })
          : t("timeline.convoyScopeOutsideTitle");
      case "unattended_cross_root":
        return t("timeline.convoyScopeUnattendedTitle");
      case "restricted_session":
        return t("timeline.convoyScopeRestrictedTitle");
      case "path_not_found":
        return t("timeline.convoyScopeNotFoundTitle");
      case "forbidden_path":
        return t("timeline.convoyScopeForbiddenTitle");
      default:
        return t("timeline.convoyScopeInvalidTitle");
    }
  });

  const hint = createMemo(() => {
    const s = props.summary;
    if (!s) return "";
    switch (s.primaryCode) {
      case "outside_workspace":
        return isRepoRootSuggested(s)
          ? t("timeline.convoyScopeOutsideHintRepoRoot")
          : t("timeline.convoyScopeOutsideHint");
      case "unattended_cross_root":
        return t("timeline.convoyScopeUnattendedHint");
      case "restricted_session":
        return t("timeline.convoyScopeRestrictedHint");
      case "path_not_found":
        return t("timeline.convoyScopeNotFoundHint");
      case "forbidden_path":
        return t("timeline.convoyScopeForbiddenHint");
      default:
        return t("timeline.convoyScopeInvalidHint");
    }
  });

  const displayPaths = createMemo(() => (props.summary?.affectedPaths ?? []).slice(0, 3));
  const extraPathCount = createMemo(() => Math.max(0, (props.summary?.affectedPaths.length ?? 0) - 3));

  return (
    <Show when={props.summary}>
      {(sum) => (
        <div
          data-convoy-scope-banner={sum().primaryCode}
          class={`flex flex-wrap items-center justify-between gap-2.5 border-b px-3.5 py-2 text-[12px] ${
            isOutsideOnly()
              ? "border-amber-500/30 bg-amber-500/8 text-[var(--text-primary)]"
              : "border-[var(--danger-border)] bg-[var(--danger-surface)]/55 text-[var(--danger-text)]"
          }`}
        >
          <div class="min-w-0 flex-1 space-y-1">
            <div class="flex flex-wrap items-center gap-1.5 leading-snug">
              <AlertTriangle
                size={13}
                class={`shrink-0 ${
                  isOutsideOnly() ? "text-amber-500" : "text-[var(--danger-text)]"
                }`}
              />
              <span class="font-medium">{headline()}</span>
              <For each={displayPaths()}>
                {(fullPath) => (
                  <span
                    title={fullPath}
                    class={`max-w-[260px] truncate rounded px-1.5 py-0.5 font-mono text-[10.5px] ${
                      isOutsideOnly()
                        ? "border border-amber-500/30 bg-amber-500/10 text-amber-700 dark:text-amber-300"
                        : "bg-[var(--bg-panel)]/80 text-[var(--text-primary)]"
                    }`}
                  >
                    {shortenPath(fullPath)}
                  </span>
                )}
              </For>
              <Show when={extraPathCount() > 0}>
                <span class="font-mono text-[10.5px] text-[var(--text-muted)]">
                  +{extraPathCount()}
                </span>
              </Show>
            </div>
            <p
              class={`pl-[19px] text-[11px] leading-snug ${
                isOutsideOnly() ? "text-[var(--text-muted)]" : "text-[var(--danger-text)]/85"
              }`}
            >
              {hint()}
            </p>
          </div>

          <div class="flex shrink-0 items-center gap-1.5">
            <Show when={sum().canAddAndStart && props.onAddAndStart}>
              <button
                type="button"
                data-convoy-scope-add-start=""
                disabled={props.adding || props.disabled}
                onClick={() => props.onAddAndStart?.()}
                class="inline-flex items-center gap-1.5 rounded-lg bg-[var(--accent-primary)] px-2.5 py-1 text-[11.5px] font-medium text-[var(--accent-foreground)] hover:opacity-90 disabled:opacity-45 cursor-pointer"
              >
                <Show
                  when={!props.adding}
                  fallback={<LoaderCircle size={11.5} class="animate-spin" />}
                >
                  <FolderPlus size={12} />
                </Show>
                <span>
                  {props.adding
                    ? t("timeline.convoyScopeAddingAndStartingBtn")
                    : t("timeline.convoyScopeAddAndStartBtn")}
                </span>
              </button>
            </Show>

            <Show when={sum().canAddOnly && props.onAddOnly}>
              <button
                type="button"
                data-convoy-scope-add-only=""
                disabled={props.adding || props.disabled}
                onClick={() => props.onAddOnly?.()}
                class="inline-flex items-center gap-1 rounded-lg border border-amber-500/40 bg-[var(--bg-panel)] px-2 py-1 text-[11px] font-medium text-[var(--text-primary)] hover:bg-[var(--bg-hover)] disabled:opacity-45 cursor-pointer"
              >
                <Show
                  when={!props.adding}
                  fallback={<LoaderCircle size={11} class="animate-spin" />}
                >
                  <FolderPlus size={11.5} class="text-amber-500" />
                </Show>
                <span>{t("timeline.convoyScopeAddOnlyBtn")}</span>
              </button>
            </Show>

            <Show when={props.onEditDirectory}>
              <button
                type="button"
                data-convoy-scope-edit-dir=""
                disabled={props.adding}
                onClick={() => props.onEditDirectory?.(sum().firstTaskID)}
                class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-panel)] px-2 py-1 text-[11px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] disabled:opacity-45 cursor-pointer"
              >
                <Pencil size={10.5} />
                <span>{t("timeline.convoyScopeEditDirBtn")}</span>
              </button>
            </Show>
          </div>
        </div>
      )}
    </Show>
  );
}
