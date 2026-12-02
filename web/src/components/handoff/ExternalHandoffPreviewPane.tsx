// web/src/components/handoff/ExternalHandoffPreviewPane.tsx
import { For, Show } from "solid-js";
import { ArrowRightLeft, GitBranch, LoaderCircle, Wrench } from "lucide-solid";
import type {
  ExternalSessionDetail,
  ExternalSessionSummary,
  ExternalToolID,
} from "../../services/api";
import { shortenPath } from "../../store/workspace";
import { t } from "../../i18n";

export function handoffSourceBadgeClass(source: ExternalToolID): string {
  if (source === "grok-cli") return "bg-purple-500/15 text-purple-400 border-purple-500/30";
  if (source === "claude-code") return "bg-amber-500/15 text-amber-400 border-amber-500/30";
  if (source === "gemini-antigravity") return "bg-sky-500/15 text-sky-400 border-sky-500/30";
  if (source === "codebuddy") return "bg-cyan-500/15 text-cyan-400 border-cyan-500/30";
  if (source === "trae") return "bg-rose-500/15 text-rose-400 border-rose-500/30";
  if (source === "qoder") return "bg-indigo-500/15 text-indigo-400 border-indigo-500/30";
  if (source === "opencode-cli") return "bg-teal-500/15 text-teal-400 border-teal-500/30";
  return "bg-emerald-500/15 text-emerald-400 border-emerald-500/30";
}

export function resolveOriginalModel(
  item: ExternalSessionSummary | null,
  detail: ExternalSessionDetail | null,
  cliDefaultModel?: string
): string {
  if (!item) return "";
  return (
    detail?.summary?.model ||
    item.model ||
    detail?.turns?.find((t) => t.modelID)?.modelID ||
    cliDefaultModel ||
    item.sourceLabel
  );
}

export default function ExternalHandoffPreviewPane(props: {
  selectedItem: ExternalSessionSummary | null;
  detail: ExternalSessionDetail | null;
  loadingDetail: boolean;
  importingSession: boolean;
  modelMode: "original" | "local";
  onChangeModelMode: (mode: "original" | "local") => void;
  originalModelLabel: string;
  localModelLabel: string;
  onTakeOver: () => void;
}) {
  return (
    <div class="flex-1 flex flex-col min-w-0 overflow-hidden bg-[var(--bg-canvas)]/30">
      <Show
        when={props.selectedItem}
        fallback={
          <div class="flex flex-1 items-center justify-center p-8 text-center text-[12px] text-[var(--text-muted)]">
            {t("leftNav.handoffSelectHint")}
          </div>
        }
      >
        {(cur) => (
          <>
            {/* Compact Session Header */}
            <div class="border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-5 py-3 space-y-1.5">
              <div class="text-[15px] font-semibold text-[var(--text-primary)] truncate">
                {cur().title}
              </div>

              <div class="flex flex-wrap items-center gap-2 text-[11px] font-mono text-[var(--text-muted)]">
                <span
                  class={`rounded border px-1.5 py-0.2 text-[11px] font-sans font-medium ${handoffSourceBadgeClass(
                    cur().source
                  )}`}
                >
                  {cur().sourceLabel}
                </span>
                <span class="truncate max-w-[260px]" title={cur().cwd}>
                  {shortenPath(cur().cwd)}
                </span>
                <Show when={cur().gitBranch}>
                  <span class="inline-flex items-center gap-1 rounded bg-[var(--bg-inset)] px-1.5 py-0.2 text-[var(--text-secondary)]">
                    <GitBranch size={10} />
                    {cur().gitBranch}
                  </span>
                </Show>
                <Show when={props.detail?.turns}>
                  <span class="font-sans">
                    · {t("leftNav.handoffTurnsCount", { count: props.detail?.turns.length || 0 })}
                  </span>
                </Show>
                <Show when={(props.detail?.changedFiles?.length || 0) > 0}>
                  <span class="font-sans">
                    · {t("leftNav.handoffChangedFilesTitle")} {props.detail?.changedFiles?.length}
                  </span>
                </Show>
                <Show when={cur().source === "codex-cli" && props.modelMode === "original"
                  ? t("timeline.runtimeCodexLocal")
                  : props.detail?.fidelity?.targetRuntime}>
                  {(engine) => (
                    <span class="font-mono">
                      · {t("leftNav.handoffTargetEngine", { engine: engine() })}
                    </span>
                  )}
                </Show>
              </div>
            </div>

            {/* Handoff Plan & Fidelity Caveats (only shown when target dir differs or caveats exist) */}
            <Show
              when={
                props.detail?.fidelity &&
                ((props.detail.fidelity.unsupportedFeatures?.length || 0) > 0 ||
                  (Boolean(props.detail.fidelity.targetDirectory) &&
                    props.detail.fidelity.targetDirectory !== cur().cwd))
                  ? props.detail.fidelity
                  : null
              }
            >
              {(fid) => (
                <div class="border-b border-[var(--border-subtle)] bg-[var(--bg-inset)]/60 px-5 py-2.5 space-y-2 text-[12px]">
                  <Show
                    when={
                      Boolean(fid().targetDirectory) && fid().targetDirectory !== cur().cwd
                    }
                  >
                    <div class="flex flex-wrap items-center gap-3 text-[11px] text-[var(--text-muted)]">
                      <span class="truncate max-w-[360px]" title={fid().targetDirectory}>
                        {t("leftNav.handoffTargetDir", { dir: shortenPath(fid().targetDirectory) })}
                      </span>
                    </div>
                  </Show>

                  <Show when={(fid().unsupportedFeatures?.length || 0) > 0}>
                    <div class="rounded-md border border-amber-500/20 bg-amber-500/5 px-2.5 py-1.5 space-y-1">
                      <div class="text-[11px] font-medium text-amber-500/90">
                        {t("leftNav.handoffCaveatsTitle")}
                      </div>
                      <ul class="list-disc list-inside space-y-0.5 text-[11px] text-[var(--text-muted)]">
                        <For each={fid().unsupportedFeatures}>
                          {(item) => <li>{item}</li>}
                        </For>
                      </ul>
                    </div>
                  </Show>
                </div>
              )}
            </Show>

            {/* Streamlined Conversation Preview */}
            <div class="flex-1 overflow-y-auto px-5 py-3.5">
              <Show
                when={!props.loadingDetail}
                fallback={
                  <div class="flex items-center justify-center py-12 text-[var(--text-muted)]">
                    <LoaderCircle size={16} class="animate-spin" />
                  </div>
                }
              >
                <div class="space-y-2.5">
                  <For each={props.detail?.turns || []}>
                    {(turn) => (
                      <div
                        class={`rounded-xl px-3.5 py-2.5 text-[12px] ${
                          turn.role === "user"
                            ? "bg-[var(--accent-surface)]/25 border border-[var(--accent-border)]/30"
                            : "bg-[var(--bg-elevated)] border border-[var(--border-subtle)]"
                        }`}
                      >
                        <div class="mb-1 flex items-center justify-between text-[11px] font-medium text-[var(--text-muted)]">
                          <span>{turn.role === "user" ? "User" : cur().sourceLabel}</span>
                          <Show when={(turn.tools?.length || 0) > 0}>
                            <span class="inline-flex items-center gap-1 font-mono text-[11px] text-[var(--text-muted)]">
                              <Wrench size={10} />
                              {turn.tools?.length}
                            </span>
                          </Show>
                        </div>
                        <Show when={turn.text}>
                          <div class="whitespace-pre-wrap break-words text-[var(--text-primary)] line-clamp-5 leading-relaxed">
                            {turn.text}
                          </div>
                        </Show>
                      </div>
                    )}
                  </For>
                </div>
              </Show>
            </div>

            {/* Footer Action Bar */}
            <div class="flex items-center justify-between gap-2 border-t border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-5 py-2.5">
              <div class="inline-flex rounded-lg bg-[var(--bg-inset)] p-0.5 text-[11px]">
                <button
                  type="button"
                  onClick={() => props.onChangeModelMode("original")}
                  class={`rounded-md px-2.5 py-1 font-medium transition-colors cursor-pointer ${
                    props.modelMode === "original"
                      ? "bg-[var(--bg-elevated)] text-[var(--text-primary)] shadow-2xs"
                      : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                  }`}
                >
                  {t("leftNav.handoffModelModeOriginal", {
                    model: props.originalModelLabel,
                  })}
                </button>
                <button
                  type="button"
                  onClick={() => props.onChangeModelMode("local")}
                  class={`rounded-md px-2.5 py-1 font-medium transition-colors cursor-pointer ${
                    props.modelMode === "local"
                      ? "bg-[var(--bg-elevated)] text-[var(--text-primary)] shadow-2xs"
                      : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                  }`}
                >
                  {t("leftNav.handoffModelModeLocal", {
                    model: props.localModelLabel,
                  })}
                </button>
              </div>
              <button
                type="button"
                disabled={props.importingSession}
                onClick={props.onTakeOver}
                class="inline-flex items-center gap-1.5 rounded-lg bg-[var(--accent-primary)] px-3.5 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] hover:opacity-90 disabled:opacity-50 transition-opacity cursor-pointer"
              >
                <Show
                  when={!props.importingSession}
                  fallback={<LoaderCircle size={13} class="animate-spin" />}
                >
                  <ArrowRightLeft size={13} />
                </Show>
                {props.importingSession
                  ? t("leftNav.handoffTakingOver")
                  : t("leftNav.handoffTakeOverBtn")}
              </button>
            </div>
          </>
        )}
      </Show>
    </div>
  );
}
