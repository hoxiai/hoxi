// web/src/components/inspector/DiffReviewPanel.tsx
import { createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import {
  AlertOctagon,
  AlertTriangle,
  Check,
  CheckCircle2,
  Info,
  LoaderCircle,
  MessageSquarePlus,
  Send,
  ShieldCheck,
  Sparkles,
  X,
} from "lucide-solid";
import type { SnapshotFileDiff } from "../../services/sse-types";
import {
  applySelectedReviewFindingsAsComments,
  buildDiffReviewFixPrompt,
  diffReviewState,
  formatModelChoiceKey,
  getSelectedDiffReviewFindings,
  isDiffReviewStale,
  isSessionBusy,
  parseModelChoiceKey,
  resolveDiffReviewModel,
  runIndependentDiffReview,
  setAllDiffReviewFindings,
  setSelectedDiffReviewModel,
  submitSessionPrompt,
  toggleDiffReviewFinding,
  workspace,
  type DiffReviewSeverity,
  type WorktreeDiffReviewFinding,
} from "../../store/workspace";
import { t } from "../../i18n";

function formatReviewDuration(ms?: number): string {
  if (!ms || ms < 1000) return `${Math.max(1, Math.round(ms || 0))}ms`;
  return `${(ms / 1000).toFixed(1)}s`;
}

function severityMeta(severity: DiffReviewSeverity) {
  switch (severity) {
    case "critical":
      return {
        label: () => t("inspector.diffs.reviewSeverityCritical"),
        badgeClass:
          "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]",
        icon: AlertOctagon,
      };
    case "warning":
      return {
        label: () => t("inspector.diffs.reviewSeverityWarning"),
        badgeClass:
          "border-[var(--warn-border)] bg-[var(--warn-surface)] text-[var(--warn-text)]",
        icon: AlertTriangle,
      };
    default:
      return {
        label: () => t("inspector.diffs.reviewSeveritySuggestion"),
        badgeClass:
          "border-[var(--border-subtle)] bg-[var(--bg-inset)] text-[var(--text-secondary)]",
        icon: Info,
      };
  }
}

export default function DiffReviewPanel(props: {
  sessionKey: string;
  sessionID?: string | null;
  scope: "worktree" | "session";
  diffs: SnapshotFileDiff[];
  selectedFiles?: string[];
  hasReviewableChanges?: boolean;
  onSelectFile: (file: string) => void;
  onClose: () => void;
}) {
  const [notice, setNotice] = createSignal<string | null>(null);
  const [sendingFix, setSendingFix] = createSignal(false);
  let noticeTimer: ReturnType<typeof setTimeout> | undefined;

  onCleanup(() => {
    if (noticeTimer !== undefined) clearTimeout(noticeTimer);
  });

  const showNotice = (msg: string) => {
    if (noticeTimer !== undefined) clearTimeout(noticeTimer);
    setNotice(msg);
    noticeTimer = setTimeout(() => {
      noticeTimer = undefined;
      setNotice(null);
    }, 3500);
  };

  const reviewState = createMemo(() => diffReviewState(props.sessionKey));
  const modelResolution = createMemo(() => resolveDiffReviewModel(props.sessionID));
  const selectedModelKey = createMemo(() => {
    const m = modelResolution().model;
    return m ? formatModelChoiceKey(m) : "";
  });

  const stale = createMemo(() => isDiffReviewStale(props.sessionKey, props.diffs));
  const result = createMemo(() => reviewState()?.result);
  const findings = createMemo(() => (result()?.ok ? (result()?.findings ?? []) : []));
  const selectedSet = createMemo(() => new Set(reviewState()?.selectedIDs ?? []));
  const selectedFindings = createMemo(() => getSelectedDiffReviewFindings(props.sessionKey));
  const activeSessionBusy = createMemo(() => Boolean(props.sessionID && isSessionBusy(props.sessionID)));
  const canRun = () => !reviewState()?.loading && Boolean(selectedModelKey()) &&
    (props.diffs.length > 0 || Boolean(props.hasReviewableChanges));
  const canSendFix = () => selectedFindings().length > 0 && !sendingFix() && !activeSessionBusy() &&
    !stale() && !reviewState()?.loading && !reviewState()?.error && reviewState()?.scope === props.scope &&
    (props.diffs.length > 0 || Boolean(props.hasReviewableChanges));

  const onRunReview = async () => {
    if (!canRun()) return;
    setNotice(null);
    const chosen = parseModelChoiceKey(selectedModelKey()) ?? modelResolution().model;
    await runIndependentDiffReview({
      sessionID: props.sessionID,
      scope: props.scope,
      diffs: props.diffs,
      selectedFiles: props.selectedFiles,
      model: chosen,
    });
  };

  const onAddComments = () => {
    const sid = props.sessionID || workspace.activeSessionID;
    if (!sid) return;
    const added = applySelectedReviewFindingsAsComments(sid);
    if (added > 0) {
      showNotice(t("inspector.diffs.reviewCommentsAddedNotice", { count: added }));
    }
  };

  const onSendFix = async () => {
    const sid = props.sessionID || workspace.activeSessionID;
    const picked = selectedFindings();
    if (!sid || !canSendFix()) return;
    const prompt = buildDiffReviewFixPrompt(picked, reviewState()?.reviewModelKey);
    if (!prompt) return;
    setSendingFix(true);
    try {
      await submitSessionPrompt(prompt, sid);
      showNotice(t("inspector.diffs.reviewFixSentNotice", { count: picked.length }));
    } catch (err) {
      console.error("send diff review fix failed:", err);
    } finally {
      setSendingFix(false);
    }
  };

  const verdictBadge = createMemo(() => {
    const v = result()?.verdict;
    if (v === "approve") {
      return {
        label: t("inspector.diffs.reviewVerdictApprove"),
        cls: "border-[var(--ok-border)] bg-[var(--ok-surface)] text-[var(--ok-text)]",
      };
    }
    if (v === "request_changes") {
      return {
        label: t("inspector.diffs.reviewVerdictRequestChanges"),
        cls: "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]",
      };
    }
    return {
      label: t("inspector.diffs.reviewVerdictComment"),
      cls: "border-[var(--warn-border)] bg-[var(--warn-surface)] text-[var(--warn-text)]",
    };
  });

  const renderFindingRow = (finding: WorktreeDiffReviewFinding) => {
    const meta = severityMeta(finding.severity);
    const SevIcon = meta.icon;
    const checked = () => selectedSet().has(finding.id);
    const loc = () => (finding.line && finding.line > 0 ? `${finding.file}:${finding.line}` : finding.file);

    return (
      <div class="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-2 space-y-1">
        <div class="flex items-start gap-2">
          <input
            type="checkbox"
            checked={checked()}
            onChange={() => toggleDiffReviewFinding(props.sessionKey, finding.id)}
            aria-label={finding.title}
            class="mt-0.5 h-3.5 w-3.5 shrink-0 accent-[var(--accent-primary)] cursor-pointer"
          />
          <div class="min-w-0 flex-1 space-y-1">
            <div class="flex items-center gap-1.5 flex-wrap">
              <span
                class={`inline-flex items-center gap-1 rounded border px-1.5 py-0.2 text-[10px] font-semibold shrink-0 ${meta.badgeClass}`}
              >
                <SevIcon size={10} />
                <span>{meta.label()}</span>
              </span>
              <button
                type="button"
                onClick={() => props.onSelectFile(finding.file)}
                title={t("inspector.diffs.reviewOpenFileTooltip", { file: finding.file })}
                class="min-w-0 truncate rounded bg-[var(--bg-inset)] px-1.5 py-0.2 font-mono text-[10.5px] text-[var(--accent-primary)] hover:underline cursor-pointer"
              >
                {loc()}
              </button>
            </div>
            <div class="text-[12px] font-medium text-[var(--text-primary)] leading-snug break-words">
              {finding.title}
            </div>
            <Show when={finding.detail && finding.detail !== finding.title}>
              <p class="text-[11px] leading-relaxed text-[var(--text-secondary)] break-words">
                {finding.detail}
              </p>
            </Show>
            <Show when={finding.suggestion}>
              <p class="text-[11px] leading-relaxed text-[var(--text-muted)] break-words">
                <span class="font-medium text-[var(--text-secondary)]">
                  {t("inspector.diffs.reviewSuggestionPrefix")}{" "}
                </span>
                {finding.suggestion}
              </p>
            </Show>
          </div>
        </div>
      </div>
    );
  };

  return (
    <div
      data-diff-review-panel
      class="mx-2.5 my-1 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)] p-2.5 space-y-2"
    >
      <div class="flex items-center justify-between gap-2">
        <div class="flex items-center gap-1.5 min-w-0">
          <ShieldCheck size={13} class="shrink-0 text-[var(--accent-primary)]" />
          <span class="text-[12px] font-semibold text-[var(--text-primary)] truncate">
            {t("inspector.diffs.reviewPanelTitle")}
          </span>
          <Show when={props.selectedFiles && props.selectedFiles.length > 0}>
            <span class="shrink-0 rounded-md bg-[var(--bg-panel)] px-1.5 py-0.2 text-[10px] font-mono text-[var(--text-secondary)]">
              {t("inspector.diffs.reviewSelectedCount", {
                count: props.selectedFiles?.length ?? 0,
              })}
            </span>
          </Show>
          <Show when={modelResolution().isCrossModel}>
            <span
              title={t("inspector.diffs.reviewCrossModelHint")}
              class="shrink-0 inline-flex items-center gap-0.5 rounded-md border border-[var(--accent-border)] bg-[var(--accent-surface)] px-1.5 py-0.2 text-[10px] font-medium text-[var(--accent-primary)]"
            >
              <Sparkles size={9.5} />
              <span>{t("inspector.diffs.reviewCrossModelBadge")}</span>
            </span>
          </Show>
        </div>
        <button
          type="button"
          onClick={() => props.onClose()}
          title={t("common.close")}
          aria-label={t("common.close")}
          class="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
        >
          <X size={12} />
        </button>
      </div>

      <div class="flex items-center gap-1.5 flex-wrap">
        <select
          aria-label={t("inspector.diffs.reviewModelLabel")}
          value={selectedModelKey()}
          disabled={Boolean(reviewState()?.loading) || modelResolution().groups.length === 0}
          onChange={(ev) => setSelectedDiffReviewModel(props.sessionKey, ev.currentTarget.value)}
          class="min-w-[160px] flex-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-1 text-[11px] font-mono text-[var(--text-primary)] outline-none focus:border-[var(--accent-border)] disabled:opacity-50"
        >
          <Show
            when={modelResolution().groups.length > 0}
            fallback={<option value="">{t("inspector.diffs.reviewNoModelError")}</option>}
          >
            <For each={modelResolution().groups}>
              {(group) => (
                <optgroup label={group.providerName || group.providerID}>
                  <For each={group.models}>
                    {(model) => (
                      <option
                        value={`${group.providerID}/${model.id}`}
                        selected={`${group.providerID}/${model.id}` === selectedModelKey()}
                      >
                        {`${group.providerID} / ${model.name || model.id}`}
                      </option>
                    )}
                  </For>
                </optgroup>
              )}
            </For>
          </Show>
        </select>

        <button
          type="button"
          disabled={!canRun()}
          onClick={() => void onRunReview()}
          class="hoxi-press shrink-0 inline-flex items-center gap-1 rounded-lg bg-[var(--accent-primary)] px-2.5 py-1 text-[11px] font-semibold text-[var(--accent-foreground)] hover:opacity-90 disabled:opacity-40 cursor-pointer"
        >
          <Show
            when={!reviewState()?.loading}
            fallback={<LoaderCircle size={11} class="animate-spin" />}
          >
            <ShieldCheck size={11} />
          </Show>
          <span>
            {reviewState()?.loading
              ? t("inspector.diffs.reviewRunningBtn")
              : result()?.ok
                ? t("inspector.diffs.reviewRerunBtn")
                : t("inspector.diffs.reviewRunBtn")}
          </span>
        </button>
      </div>

      <Show when={reviewState()?.error}>
        <div class="rounded-lg border border-[var(--danger-border)] bg-[var(--danger-surface)] px-2.5 py-1.5 text-[11px] text-[var(--danger-text)] break-words">
          {reviewState()?.error}
        </div>
      </Show>

      <Show when={result()?.ok}>
        <div class="space-y-2">
          <div class="flex items-center justify-between gap-2 flex-wrap">
            <span
              class={`inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-[11px] font-semibold ${verdictBadge().cls}`}
            >
              <Show when={result()?.verdict === "approve"} fallback={<AlertTriangle size={11} />}>
                <CheckCircle2 size={11} />
              </Show>
              <span>{verdictBadge().label}</span>
            </span>
            <span class="text-[10.5px] font-mono text-[var(--text-muted)] truncate">
              {t("inspector.diffs.reviewMetaSummary", {
                files: result()?.reviewedFiles?.length ?? 0,
                model: `${result()?.providerID || ""}/${result()?.modelID || ""}`,
                duration: formatReviewDuration(result()?.durationMs),
              })}
            </span>
          </div>

          <Show when={stale()}>
            <div class="rounded-lg border border-[var(--warn-border)] bg-[var(--warn-surface)] px-2.5 py-1 text-[11px] text-[var(--warn-text)]">
              {t("inspector.diffs.reviewStaleNotice")}
            </div>
          </Show>

          <Show when={result()?.summary}>
            <p class="text-[11.5px] leading-relaxed text-[var(--text-primary)] break-words">
              {result()?.summary}
            </p>
          </Show>

          <Show
            when={
              (result()?.skippedSensitiveFiles?.length ?? 0) > 0 ||
              (result()?.skippedFiles?.length ?? 0) > 0 ||
              (result()?.truncatedFiles?.length ?? 0) > 0
            }
          >
            <div class="flex flex-wrap gap-x-3 gap-y-0.5 text-[10.5px] text-[var(--text-muted)]">
              <Show when={(result()?.skippedSensitiveFiles?.length ?? 0) > 0}>
                <span>
                  {t("inspector.diffs.reviewSensitiveSkipped", {
                    count: result()?.skippedSensitiveFiles?.length ?? 0,
                  })}
                </span>
              </Show>
              <Show when={(result()?.skippedFiles?.length ?? 0) > 0}>
                <span>
                  {t("inspector.diffs.reviewGeneratedSkipped", {
                    count: result()?.skippedFiles?.length ?? 0,
                  })}
                </span>
              </Show>
              <Show when={(result()?.truncatedFiles?.length ?? 0) > 0}>
                <span>
                  {t("inspector.diffs.reviewTruncatedNotice", {
                    count: result()?.truncatedFiles?.length ?? 0,
                  })}
                </span>
              </Show>
            </div>
          </Show>

          <Show
            when={findings().length > 0}
            fallback={
              <div class="flex items-center gap-1.5 rounded-lg border border-[var(--ok-border)]/50 bg-[var(--ok-surface)]/60 px-2.5 py-1.5 text-[11px] text-[var(--ok-text)]">
                <Check size={12} class="shrink-0" />
                <span>{t("inspector.diffs.reviewNoFindings")}</span>
              </div>
            }
          >
            <div class="flex items-center justify-between gap-2 text-[10.5px] text-[var(--text-muted)]">
              <span>{`${selectedFindings().length} / ${findings().length}`}</span>
              <div class="flex items-center gap-2">
                <button
                  type="button"
                  onClick={() => setAllDiffReviewFindings(props.sessionKey, true)}
                  class="hover:text-[var(--text-primary)] cursor-pointer"
                >
                  {t("inspector.diffs.reviewSelectAll")}
                </button>
                <button
                  type="button"
                  onClick={() => setAllDiffReviewFindings(props.sessionKey, false)}
                  class="hover:text-[var(--text-primary)] cursor-pointer"
                >
                  {t("inspector.diffs.reviewSelectNone")}
                </button>
              </div>
            </div>

            <div class="max-h-64 overflow-y-auto space-y-1.5 pr-0.5">
              <For each={findings()}>{(finding) => renderFindingRow(finding)}</For>
            </div>

            <Show when={props.sessionID || workspace.activeSessionID}>
              <div class="flex items-center justify-end gap-1.5 flex-wrap pt-0.5">
                <button
                  type="button"
                  disabled={selectedFindings().length === 0}
                  onClick={onAddComments}
                  class="hoxi-press inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1 text-[11px] font-medium text-[var(--text-primary)] hover:bg-[var(--bg-hover)] disabled:opacity-40 cursor-pointer"
                >
                  <MessageSquarePlus size={11} />
                  <span>
                    {t("inspector.diffs.reviewAddCommentsBtn", {
                      count: selectedFindings().length,
                    })}
                  </span>
                </button>
                <button
                  type="button"
                  disabled={!canSendFix()}
                  onClick={() => void onSendFix()}
                  class="hoxi-press inline-flex items-center gap-1 rounded-lg bg-[var(--accent-primary)] px-2.5 py-1 text-[11px] font-semibold text-[var(--accent-foreground)] hover:opacity-90 disabled:opacity-40 cursor-pointer"
                >
                  <Show
                    when={!sendingFix()}
                    fallback={<LoaderCircle size={11} class="animate-spin" />}
                  >
                    <Send size={11} />
                  </Show>
                  <span>
                    {t("inspector.diffs.reviewSendFixBtn", {
                      count: selectedFindings().length,
                    })}
                  </span>
                </button>
              </div>
            </Show>
          </Show>
        </div>
      </Show>

      <Show when={notice()}>
        <div class="flex items-center gap-1.5 rounded-lg bg-[var(--ok-surface)] px-2.5 py-1 text-[11px] text-[var(--ok-text)]">
          <Check size={11} class="shrink-0" />
          <span>{notice()}</span>
        </div>
      </Show>
    </div>
  );
}
