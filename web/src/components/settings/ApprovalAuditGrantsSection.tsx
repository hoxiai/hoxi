// web/src/components/settings/ApprovalAuditGrantsSection.tsx
import { createMemo, createSignal, For, onMount, Show } from "solid-js";
import { RefreshCw, ShieldAlert, Trash2, X } from "lucide-solid";
import {
  approvalAuditEntries,
  approvalGrants,
  approvalRecordsLoading,
  approvalReasonLabel,
  approvalStats,
  clearApprovalAudit,
  grantClassLabel,
  loadApprovalAudit,
  loadApprovalGrants,
  revokeAllApprovalGrants,
  revokeApprovalGrant,
  type ApprovalAuditEntry,
  type ApprovalGrant,
} from "../../store/workspace";
import { t } from "../../i18n";
import { SettingGroup } from "./setting-controls";

function formatTime(ms: number): string {
  if (!ms) return "";
  try {
    return new Date(ms).toLocaleString(undefined, {
      month: "2-digit",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
    });
  } catch {
    return "";
  }
}

function decisionLabel(decision: string): string {
  switch (decision) {
    case "once":
      return t("approval.decisionOnce");
    case "always":
      return t("approval.decisionAlways");
    case "project":
      return t("approval.decisionProject");
    case "reject":
      return t("approval.decisionReject");
    case "timeout":
      return t("approval.decisionTimeout");
    case "interrupted":
      return t("approval.decisionInterrupted");
    default:
      return decision;
  }
}

function decisionBadgeClass(decision: string): string {
  switch (decision) {
    case "once":
      return "border-[var(--ok-border)] bg-[var(--ok-surface)] text-[var(--ok-text)]";
    case "always":
    case "project":
      return "border-[var(--accent-border)] bg-[var(--accent-surface)] text-[var(--accent-primary)]";
    case "reject":
    case "timeout":
    case "interrupted":
      return "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]";
    default:
      return "border-[var(--border-subtle)] bg-[var(--bg-inset)] text-[var(--text-secondary)]";
  }
}

function sourceLabel(source: string): string {
  switch (source) {
    case "tunnel":
    case "lan":
    case "relay":
      return t("approval.sourceTunnel");
    case "system":
      return t("approval.sourceSystem");
    case "unattended":
      return t("approval.sourceUnattended");
    case "timeout":
      return t("approval.sourceTimeout");
    case "path_scope":
      return t("approval.sourcePathScope");
    case "policy":
    case "ai_review":
      return t("approval.sourcePolicy");
    case "exemption":
      return t("approval.sourceExemption");
    case "own_process":
      return t("approval.sourceOwnProcess");
    case "sandbox":
      return t("approval.sourceSandbox");
    case "checkpoint":
      return t("approval.sourceCheckpoint");
    case "grant":
      return t("approval.sourceGrant");
    case "project_grant":
      return t("approval.sourceProject");
    default:
      return t("approval.sourceDesktop");
  }
}

function sourceBadgeClass(source: string): string {
  if (source === "exemption" || source === "unattended") {
    return "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]";
  }
  if (
    source === "tunnel" ||
    source === "lan" ||
    source === "relay" ||
    source === "timeout" ||
    source === "path_scope"
  ) {
    return "border-[var(--warn-border)] bg-[var(--warn-surface)] text-[var(--warn-text)]";
  }
  return "border-[var(--border-subtle)] bg-[var(--bg-inset)] text-[var(--text-muted)]";
}

function grantKindLabel(grant: ApprovalGrant): string {
  switch (grant.kind) {
    case "class":
      return t("approval.grantKindClass");
    case "workspace_dir":
      return t("approval.grantKindWorkspaceDir");
    case "file":
      return t("approval.grantKindFile");
    case "ssh":
      return t("approval.grantKindSSH");
    case "development":
      return t("approval.grantKindDevelopment");
    case "opencode":
      return t("approval.grantKindOpenCode");
    case "doom_loop":
      return t("approval.grantKindDoomLoop");
    default:
      return grant.tool || grant.kind;
  }
}

function formatGrantExpiry(expiresAt?: number): string {
  if (!expiresAt) return "";
  const secs = Math.max(0, Math.ceil((expiresAt - Date.now()) / 1000));
  if (secs <= 0) return "";
  const time = secs < 60 ? `${secs}s` : `${Math.ceil(secs / 60)}m`;
  return t("approval.grantExpiresIn", { time });
}

export function ApprovalAuditGrantsSection() {
  const [busyID, setBusyID] = createSignal<string | null>(null);
  const stats = createMemo(() => approvalStats(approvalAuditEntries()));

  const refreshAll = async () => {
    await Promise.all([loadApprovalGrants(), loadApprovalAudit()]);
  };

  onMount(() => {
    void refreshAll();
  });

  const handleRevokeOne = async (grant: ApprovalGrant) => {
    if (busyID()) return;
    setBusyID(grant.id);
    try {
      await revokeApprovalGrant(grant.id);
    } finally {
      setBusyID(null);
    }
  };

  const handleRevokeAll = async () => {
    if (busyID()) return;
    setBusyID("all");
    try {
      await revokeAllApprovalGrants();
    } finally {
      setBusyID(null);
    }
  };

  const handleClearAudit = async () => {
    if (busyID()) return;
    setBusyID("clear-audit");
    try {
      await clearApprovalAudit();
    } finally {
      setBusyID(null);
    }
  };

  return (
    <div class="space-y-6">
      <Show when={approvalGrants().length > 0}>
        <SettingGroup
          title={t("approval.grantsSectionTitle")}
          tip={t("approval.grantsSectionDesc")}
          action={
            <button
              type="button"
              disabled={busyID() !== null}
              onClick={() => void handleRevokeAll()}
              class="inline-flex items-center gap-1 rounded-xl border border-[var(--danger-border)] bg-[var(--danger-surface)] px-2.5 py-1 text-[12px] font-medium text-[var(--danger-text)] hover:opacity-90 transition-opacity cursor-pointer disabled:opacity-50"
            >
              <Trash2 size={12} />
              {t("approval.revokeAllGrants", { count: approvalGrants().length })}
            </button>
          }
        >
          <div class="divide-y divide-[var(--border-subtle)] max-h-[240px] overflow-y-auto">
            <For each={approvalGrants()}>
              {(grant) => (
                <div class="flex items-start justify-between gap-3 px-4 py-2.5 text-[12px]">
                  <div class="min-w-0 flex-1 space-y-1">
                    <div class="flex flex-wrap items-center gap-1.5">
                      <span class="rounded border border-[var(--accent-border)] bg-[var(--accent-surface)] px-1.5 py-0.5 font-mono text-[10.5px] text-[var(--accent-primary)]">
                        {grantKindLabel(grant)}
                      </span>
                      <span class="truncate font-medium text-[var(--text-primary)]">
                        {grant.sessionTitle || grant.sessionID}
                      </span>
                      <span class="text-[11px] text-[var(--text-muted)]">
                        {formatTime(grant.createdAt)}
                      </span>
                      <Show when={formatGrantExpiry(grant.expiresAt)}>
                        {(expText) => (
                          <span class="rounded border border-[var(--warn-border)] bg-[var(--warn-surface)] px-1.5 py-0.5 text-[10.5px] text-[var(--warn-text)]">
                            {expText()}
                          </span>
                        )}
                      </Show>
                    </div>
                    <pre class="overflow-x-auto rounded bg-[var(--bg-inset)] px-2 py-1 font-mono text-[11px] text-[var(--text-secondary)] whitespace-pre-wrap break-all">
                      {grant.kind === "class"
                        ? grantClassLabel(grant.pattern)
                        : grant.kind === "workspace_dir"
                          ? grantClassLabel(`workspace-dir:${grant.pattern}`)
                          : grant.pattern}
                    </pre>
                  </div>
                  <button
                    type="button"
                    disabled={busyID() !== null}
                    onClick={() => void handleRevokeOne(grant)}
                    class="shrink-0 inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] hover:bg-[var(--danger-surface)] hover:text-[var(--danger-text)] hover:border-[var(--danger-border)] px-2.5 py-1 text-[11.5px] font-medium text-[var(--text-secondary)] transition-colors cursor-pointer disabled:opacity-50"
                  >
                    <X size={12} />
                    {t("approval.revokeGrant")}
                  </button>
                </div>
              )}
            </For>
          </div>
        </SettingGroup>
      </Show>

      <SettingGroup
        title={t("approval.auditSectionTitle")}
        tip={t("approval.auditSectionDesc")}
        action={
          <div class="flex items-center gap-1.5">
            <Show when={approvalAuditEntries().length > 0}>
              <button
                type="button"
                disabled={busyID() !== null}
                onClick={() => void handleClearAudit()}
                class="inline-flex items-center gap-1 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] hover:bg-[var(--bg-hover)] px-2.5 py-1 text-[12px] font-medium text-[var(--text-secondary)] transition-colors cursor-pointer disabled:opacity-50"
              >
                <Trash2 size={12} />
                {t("approval.auditClear")}
              </button>
            </Show>
            <button
              type="button"
              disabled={approvalRecordsLoading()}
              onClick={() => void refreshAll()}
              class="rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer disabled:opacity-50"
              title={t("approval.auditRefresh")}
            >
              <RefreshCw size={14} class={approvalRecordsLoading() ? "animate-spin" : ""} />
            </button>
          </div>
        }
      >
        <Show
          when={approvalAuditEntries().length > 0}
          fallback={
            <div class="px-4 py-3 text-[12.5px] text-[var(--text-muted)]">
              {t("approval.auditEmpty")}
            </div>
          }
        >
          <div class="space-y-1.5 px-4 py-3 text-xs text-[var(--text-secondary)]">
            <p>{t("approval.auditStats", { count: approvalAuditEntries().length, manual: stats().manual, reused: stats().reused, exempt: stats().exempt })}</p>
            <Show when={stats().top.length}>
              <div class="flex flex-wrap gap-1.5 items-center">
                <span>{t("approval.auditFrequent")}</span>
                <For each={stats().top}>{([reason, count]) => (
                  <span class="rounded bg-[var(--bg-inset)] px-2 py-1">{approvalReasonLabel(reason)} · {count}</span>
                )}</For>
              </div>
            </Show>
          </div>
          <div class="divide-y divide-[var(--border-subtle)] max-h-[300px] overflow-y-auto">
            <For each={approvalAuditEntries()}>
              {(entry: ApprovalAuditEntry) => (
                <div class="px-4 py-2.5 space-y-1 text-[12px]">
                  <div class="flex flex-wrap items-center gap-1.5">
                    <span
                      class={`rounded border px-1.5 py-0.5 text-[10.5px] font-medium ${decisionBadgeClass(entry.decision)}`}
                    >
                      {decisionLabel(entry.decision)}
                    </span>
                    <Show when={entry.source && entry.source !== "desktop"}>
                      <span
                        class={`rounded border px-1.5 py-0.5 text-[10.5px] ${sourceBadgeClass(entry.source)}`}
                      >
                        {sourceLabel(entry.source)}
                      </span>
                    </Show>
                    <Show when={entry.destructive}>
                      <span class="inline-flex items-center gap-1 rounded border border-[var(--danger-border)] bg-[var(--danger-surface)] px-1.5 py-0.5 text-[10.5px] font-semibold text-[var(--danger-text)]">
                        <ShieldAlert size={10} />
                        {t("approval.highRiskBadge")}
                      </span>
                    </Show>
                    <span class="rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[10.5px] text-[var(--text-secondary)]">
                      {entry.tool || entry.permission}
                    </span>
                    <span class="truncate font-medium text-[var(--text-primary)]">
                      {entry.sessionTitle || entry.sessionID}
                    </span>
                    <span class="ml-auto text-[11px] text-[var(--text-muted)]">
                      {formatTime(entry.timestamp)}
                    </span>
                  </div>
                  <Show when={approvalReasonLabel(entry.category)}>{(reason) => (
                    <p class="text-[11.5px] text-[var(--text-secondary)]">{t("approval.reasonPrefix")}{reason()}</p>
                  )}</Show>
                  <Show when={entry.summary}>
                    <pre class="overflow-x-auto rounded bg-[var(--bg-inset)] px-2 py-1 font-mono text-[11px] text-[var(--text-secondary)] whitespace-pre-wrap break-all">
                      {entry.summary}
                    </pre>
                  </Show>
                  <Show when={entry.message}>
                    <div class="text-[11px] text-[var(--text-muted)]">
                      “{entry.message}”
                    </div>
                  </Show>
                </div>
              )}
            </For>
          </div>
        </Show>
      </SettingGroup>
    </div>
  );
}
