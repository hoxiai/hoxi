// web/src/components/approval/ApprovalCardPreviews.tsx
import { For, Show } from "solid-js";
import { ChevronDown, ChevronUp, ExternalLink, SlidersHorizontal } from "lucide-solid";
import { openChangedFileInInspector } from "../../store/workspace";
import { DiffChanges, FileIcon } from "../icons";
import FileDiffBlock from "../inspector/LazyFileDiffBlock";
import { t } from "../../i18n";
import type { ExtractedPermissionDiff } from "./approval-helpers";

/** Formats remaining approval seconds in a compact human-readable form. */
export function formatApprovalCountdown(totalSeconds: number): string {
  const clamped = Math.max(0, Math.floor(totalSeconds));
  if (clamped < 60) {
    return t("approval.expiresIn", { seconds: clamped });
  }
  const minutes = Math.floor(clamped / 60);
  const seconds = clamped % 60;
  if (seconds === 0) {
    return t("approval.expiresInMin", { minutes });
  }
  return t("approval.expiresInMinSec", { minutes, seconds });
}

export function ApprovalDiffList(props: { diffs: ExtractedPermissionDiff[] }) {
  return (
    <Show when={props.diffs.length > 0}>
      <div class="space-y-2">
        <For each={props.diffs}>
          {(item) => (
            <div class="overflow-hidden rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)]">
              <div class="flex items-center justify-between gap-2 border-b border-[var(--border-subtle)] bg-[var(--bg-inset)] px-2.5 py-1.5 text-[11px]">
                <div class="flex items-center gap-1.5 min-w-0">
                  <FileIcon
                    node={{ path: item.file, type: "file" }}
                    class="w-3.5 h-3.5 shrink-0"
                  />
                  <span class="truncate font-mono text-[var(--text-primary)]">
                    {item.file}
                  </span>
                </div>
                <div class="flex items-center gap-2 shrink-0">
                  <Show when={item.additions > 0 || item.deletions > 0}>
                    <DiffChanges
                      changes={{ additions: item.additions, deletions: item.deletions }}
                    />
                  </Show>
                  <button
                    type="button"
                    onClick={() => openChangedFileInInspector(item)}
                    class="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                    title={t("approval.openDiffInInspector")}
                  >
                    <ExternalLink size={11} />
                  </button>
                </div>
              </div>
              <FileDiffBlock
                patch={item.patch}
                diff={item.diff}
                diffStyle="unified"
                maxHeight={160}
              />
            </div>
          )}
        </For>
      </div>
    </Show>
  );
}

export function ApprovalRuleAccordion(props: {
  rules: string[];
  expanded: boolean;
  onToggleExpand: () => void;
  selectedRules: Record<string, "allow" | "deny">;
  allowRuleEnabled: boolean;
  disabled: boolean;
  onPickRule: (rule: string, decision: "allow" | "deny") => void;
}) {
  return (
    <div class="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)]/70 px-2.5 py-1.5">
      <button
        type="button"
        onClick={() => props.onToggleExpand()}
        class="flex w-full items-center justify-between text-[12px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
      >
        <span class="inline-flex items-center gap-1.5 font-medium">
          <SlidersHorizontal size={11} class="text-[var(--accent-primary)]" />
          <span>{t("approval.autoApproveRules", { count: props.rules.length })}</span>
        </span>
        {props.expanded ? <ChevronUp size={12} /> : <ChevronDown size={12} />}
      </button>

      <Show when={props.expanded}>
        <div class="mt-1.5 space-y-1 border-t border-[var(--border-subtle)] pt-1.5">
          <p class="pb-1 text-[11px] leading-relaxed text-[var(--text-muted)]">
            {t("approval.ruleScopeHint")}
          </p>
          <For each={props.rules}>
            {(rule) => {
              const dec = () => props.selectedRules[rule];
              return (
                <div class="flex flex-wrap items-center justify-between gap-2 text-[12px]">
                  <code class="truncate font-mono text-[var(--text-primary)] bg-[var(--bg-inset)] px-1.5 py-0.5 rounded">
                    {rule}
                  </code>
                  <div class="flex items-center gap-1 shrink-0">
                    <Show when={props.allowRuleEnabled}>
                      <button
                        type="button"
                        disabled={props.disabled}
                        onClick={() => props.onPickRule(rule, "allow")}
                        class={`rounded px-2 py-0.5 text-[12px] font-medium transition-colors cursor-pointer disabled:opacity-50 ${
                          dec() === "allow"
                            ? "bg-[var(--ok-surface)] text-[var(--ok-text)] border border-[var(--ok-border)]"
                            : "text-[var(--text-muted)] hover:bg-[var(--bg-hover)]"
                        }`}
                      >
                        {t("approval.ruleAlwaysAllow")}
                      </button>
                    </Show>
                    <button
                      type="button"
                      disabled={props.disabled}
                      onClick={() => props.onPickRule(rule, "deny")}
                      class={`rounded px-2 py-0.5 text-[12px] font-medium transition-colors cursor-pointer disabled:opacity-50 ${
                        dec() === "deny"
                          ? "bg-[var(--danger-surface)] text-[var(--danger-text)] border border-[var(--danger-border)]"
                          : "text-[var(--text-muted)] hover:bg-[var(--bg-hover)]"
                      }`}
                    >
                      {t("approval.ruleAlwaysDeny")}
                    </button>
                  </div>
                </div>
              );
            }}
          </For>
        </div>
      </Show>
    </div>
  );
}
