// web/src/components/approval/ApprovalCardPreviews.tsx
import { createMemo, For, Show } from "solid-js";
import {
  AlertTriangle,
  ChevronDown,
  ChevronRight,
  ChevronUp,
  ExternalLink,
  FileCode2,
  Folder,
  SlidersHorizontal,
} from "lucide-solid";
import { openChangedFileInInspector, openSettingsModal } from "../../store/workspace";
import type { PermissionRequest } from "../../services/sse-types";
import { DiffChanges, FileIcon } from "../icons";
import FileDiffBlock from "../inspector/LazyFileDiffBlock";
import { t } from "../../i18n";
import {
  classifyPatchLine,
  countPatchDiffStats,
  groupApprovalFilePaths,
  type ExtractedPermissionDiff,
  type PatchLineKind,
} from "./approval-helpers";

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

/** Inserts zero-width break opportunities after path separators so long paths wrap cleanly without splitting filenames. */
export function PathWithSlashBreaks(props: { path: string }) {
  const segments = createMemo(() => props.path.split(/([/\\])/));
  return (
    <For each={segments()}>
      {(part) =>
        part === "/" || part === "\\" ? (
          <>
            {part}
            <wbr />
          </>
        ) : (
          part
        )
      }
    </For>
  );
}

/**
 * Compact, scannable target-file list for apply_patch and file-edit approvals.
 * Factors out the shared parent directory into a single header row so repeated
 * prefixes never drown out the actual filenames.
 */
export function ApprovalTargetFileList(props: {
  paths: readonly string[];
  highlightedPath?: string;
  highlightTone?: "danger" | "warn";
}) {
  const grouped = createMemo(() => groupApprovalFilePaths(props.paths));
  const countLabel = createMemo(() => {
    const count = grouped().items.length;
    return count === 1
      ? t("approval.patchFileCountSingle")
      : t("approval.patchFileCountPlural", { count });
  });

  return (
    <Show when={grouped().items.length > 0}>
      <div
        data-approval-file-list="true"
        class="overflow-hidden rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)]"
      >
        <div class="flex items-center justify-between gap-2 border-b border-[var(--border-subtle)] bg-[var(--bg-inset)]/70 px-2.5 py-1.5 text-[11px] text-[var(--text-muted)]">
          <div class="flex items-start gap-1.5 min-w-0 flex-1">
            <Folder size={12} class="mt-[2px] shrink-0 opacity-75" />
            <Show
              when={grouped().commonDir}
              fallback={<span class="font-medium text-[var(--text-secondary)]">{t("approval.patchTargetFilesTitle")}</span>}
            >
              {(dir) => (
                <span
                  class="font-mono leading-snug text-[var(--text-secondary)] selectable-text min-w-0"
                  title={dir()}
                >
                  <PathWithSlashBreaks path={dir()} />
                </span>
              )}
            </Show>
          </div>
          <span class="shrink-0 whitespace-nowrap rounded-md bg-[var(--bg-panel)]/90 px-1.5 py-0.5 font-mono text-[10.5px] leading-none tabular-nums text-[var(--text-muted)] border border-[var(--border-subtle)]">
            {countLabel()}
          </span>
        </div>

        <ul class="divide-y divide-[var(--border-subtle)]/70 max-h-[180px] overflow-y-auto">
          <For each={grouped().items}>
            {(item) => {
              const isHighlighted = () =>
                Boolean(props.highlightedPath) &&
                grouped().items.length > 1 &&
                item.fullPath === props.highlightedPath;
              const isDanger = () => props.highlightTone === "danger";
              return (
                <li
                  title={item.fullPath}
                  class={`flex items-center gap-2 px-2.5 py-1.5 min-w-0 transition-colors ${
                    isHighlighted()
                      ? isDanger()
                        ? "bg-[var(--danger-surface)]/45"
                        : "bg-[var(--warn-surface)]/45"
                      : "hover:bg-[var(--bg-hover)]/60"
                  }`}
                >
                  <FileIcon
                    node={{ path: item.fullPath, type: "file" }}
                    class="h-3.5 w-3.5 shrink-0"
                  />
                  <div class="flex items-baseline gap-1.5 min-w-0 flex-1 selectable-text">
                    <span
                      class={`font-mono text-[11.5px] font-medium text-[var(--text-primary)] truncate ${
                        item.subDir ? "shrink-0 max-w-[70%]" : "min-w-0"
                      }`}
                    >
                      {item.fileName}
                    </span>
                    <Show when={item.subDir}>
                      <span class="font-mono text-[11px] text-[var(--text-muted)] truncate min-w-0">
                        {item.subDir}
                      </span>
                    </Show>
                  </div>
                  <Show when={isHighlighted()}>
                    <span
                      class={`shrink-0 whitespace-nowrap rounded px-1.5 py-0.5 text-[10px] font-medium border ${
                        isDanger()
                          ? "border-[var(--danger-border)]/70 bg-[var(--danger-surface)] text-[var(--danger-text)]"
                          : "border-[var(--warn-border)]/70 bg-[var(--warn-surface)] text-[var(--warn-text)]"
                      }`}
                    >
                      {t("approval.patchTriggerBadge")}
                    </span>
                  </Show>
                </li>
              );
            }}
          </For>
        </ul>
      </div>
    </Show>
  );
}

const MAX_COLORIZED_PATCH_LINES = 500;

function patchLineClass(kind: PatchLineKind): string {
  switch (kind) {
    case "file":
      return "font-semibold text-[var(--accent-text)]";
    case "meta":
      return "text-[var(--text-faint)]";
    case "hunk":
      return "text-[var(--violet-text)]";
    case "add":
      return "text-[var(--ok-text)]";
    case "del":
      return "text-[var(--danger-text)]";
    default:
      return "text-[var(--text-secondary)]";
  }
}

/**
 * Styled native `<details>` disclosure for apply_patch payloads. Preserves the
 * exact `<details><pre>` DOM structure and character-for-character `textContent`
 * contract while providing diff stats, smooth styling, and line coloring.
 */
export function ApprovalPatchPreview(props: { patchBody: string; missingPatch: boolean }) {
  const stats = createMemo(() => countPatchDiffStats(props.patchBody));
  const lines = createMemo(() => props.patchBody.split("\n"));

  return (
    <Show
      when={!props.missingPatch}
      fallback={
        <div
          role="alert"
          class="flex items-start gap-1.5 rounded-lg border border-[var(--danger-border)]/70 bg-[var(--danger-surface)]/65 px-2.5 py-2 text-[11.5px] leading-snug text-[var(--danger-text)]"
        >
          <AlertTriangle size={12.5} class="mt-0.5 shrink-0" />
          <span>{t("approval.patchPreviewUnavailable")}</span>
        </div>
      }
    >
      <details class="group overflow-hidden rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)]">
        <summary class="flex cursor-pointer list-none items-center justify-between gap-2 px-2.5 py-1.5 text-[11.5px] font-medium text-[var(--text-secondary)] transition-colors hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] select-none [&::-webkit-details-marker]:hidden">
          <span class="inline-flex items-center gap-1.5 min-w-0">
            <FileCode2 size={12} class="shrink-0 text-[var(--text-muted)]" />
            <span>{t("approval.patchPreview")}</span>
          </span>
          <span class="inline-flex items-center gap-1.5 shrink-0">
            <Show when={stats().additions > 0 || stats().deletions > 0}>
              <DiffChanges changes={stats()} />
            </Show>
            <ChevronRight
              size={12}
              class="text-[var(--text-muted)] transition-transform duration-150 group-open:rotate-90"
            />
          </span>
        </summary>
        <div class="border-t border-[var(--border-subtle)] bg-[var(--bg-code)]">
          <pre class="max-h-[220px] overflow-auto px-2.5 py-2 font-mono text-[11px] leading-[1.55] text-[var(--text-primary)] selectable-text whitespace-pre">
            <Show when={lines().length <= MAX_COLORIZED_PATCH_LINES} fallback={props.patchBody}>
              <For each={lines()}>
                {(line, index) => (
                  <>
                    <Show when={line.length > 0}>
                      <span class={patchLineClass(classifyPatchLine(line))}>{line}</span>
                    </Show>
                    {index() < lines().length - 1 ? "\n" : ""}
                  </>
                )}
              </For>
            </Show>
          </pre>
        </div>
      </details>
    </Show>
  );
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

interface MCPGuardChangeItem {
  toolName: string;
  kind: string;
  schemaChanged?: boolean;
  oldDescription?: string;
  newDescription?: string;
}

/**
 * Compact diff preview for desktop-only `hoxi_mcp_guard` approvals so the user
 * can inspect changed/added MCP tools directly inside the chat or Work dock.
 */
export function ApprovalMCPGuardPreview(props: { request: PermissionRequest }) {
  const targetTool = createMemo(() => {
    const raw = props.request.metadata?.mcpGuardTool;
    return typeof raw === "string" ? raw.trim() : "";
  });
  const changes = createMemo<MCPGuardChangeItem[]>(() => {
    const raw = props.request.metadata?.mcpGuardChanges;
    if (!Array.isArray(raw)) return [];
    return raw.filter(
      (item): item is MCPGuardChangeItem =>
        Boolean(item) &&
        typeof item === "object" &&
        typeof (item as MCPGuardChangeItem).toolName === "string" &&
        typeof (item as MCPGuardChangeItem).kind === "string"
    );
  });
  const totalCount = createMemo(() => {
    const m = props.request.metadata ?? {};
    const sum =
      (Number(m.mcpGuardChangedCount) || 0) +
      (Number(m.mcpGuardAddedCount) || 0) +
      (Number(m.mcpGuardRemovedCount) || 0);
    return Math.max(sum, changes().length);
  });
  const visibleChanges = createMemo(() => changes().slice(0, 6));
  const hiddenCount = createMemo(() => Math.max(0, totalCount() - visibleChanges().length));

  return (
    <div class="space-y-1.5 rounded-lg border border-[var(--danger-border)]/50 bg-[var(--bg-panel)]/85 p-2.5 text-[11.5px]">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <Show when={targetTool()}>
          <span class="font-mono text-[11px] text-[var(--text-secondary)]">
            {t("approval.mcpGuardTargetTool", { tool: targetTool() })}
          </span>
        </Show>
        <button
          type="button"
          onClick={() => openSettingsModal("extensions")}
          class="ml-auto inline-flex items-center gap-1 text-[11px] font-medium text-[var(--accent-primary)] hover:underline cursor-pointer"
        >
          <span>{t("approval.mcpGuardOpenExtensions")}</span>
          <ExternalLink size={10} />
        </button>
      </div>
      <Show when={visibleChanges().length > 0}>
        <div class="max-h-[160px] overflow-y-auto space-y-1">
          <For each={visibleChanges()}>
            {(ch) => (
              <div class="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-inset)]/60 px-2 py-1 space-y-0.5">
                <div class="flex flex-wrap items-center gap-1.5">
                  <span class="font-mono font-semibold text-[var(--text-primary)]">{ch.toolName}</span>
                  <span class="rounded bg-[var(--bg-panel)] px-1.5 py-0.5 text-[10px] uppercase text-[var(--text-secondary)]">
                    {ch.kind}
                  </span>
                  <Show when={ch.schemaChanged}>
                    <span class="rounded bg-[var(--danger-surface)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--danger-text)]">
                      {t("settings.mcpGuardSchemaChangedBadge")}
                    </span>
                  </Show>
                </div>
                <Show when={ch.oldDescription && ch.oldDescription !== ch.newDescription}>
                  <div class="font-mono text-[10.5px] text-[var(--danger-text)] line-through opacity-85 break-words">
                    {ch.oldDescription}
                  </div>
                </Show>
                <Show when={ch.newDescription && ch.oldDescription !== ch.newDescription}>
                  <div class="font-mono text-[10.5px] text-[var(--ok-text)] break-words">
                    {ch.newDescription}
                  </div>
                </Show>
              </div>
            )}
          </For>
        </div>
      </Show>
      <Show when={hiddenCount() > 0}>
        <div class="text-[11px] text-[var(--text-muted)]">
          {t("approval.mcpGuardMoreChanges", { count: hiddenCount() })}
        </div>
      </Show>
    </div>
  );
}
