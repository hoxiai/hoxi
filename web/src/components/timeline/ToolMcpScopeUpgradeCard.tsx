// web/src/components/timeline/ToolMcpScopeUpgradeCard.tsx
// Protocol-neutral action card surfaced on failed MCP ToolCards when a remote
// MCP server returns standard -32003 / SCOPE_MISSING with requiredScope.
// Never auto-retries any tool or mutating action after authorization succeeds.
import { createEffect, createMemo, onCleanup, Show } from "solid-js";
import { Check, KeyRound, LoaderCircle, ShieldAlert } from "lucide-solid";
import { t } from "../../i18n";
import type { MessagePart } from "../../services/sse-types";
import {
  ensureMcpAuthStatusLoaded,
  extractMcpScopeMissing,
  getMcpScopeUpgradeCardState,
  resolveMcpScopeUpgrade,
  setMcpScopeUpgradeCardState,
  workspace,
} from "../../store/workspace";

type ToolPart = Extract<MessagePart, { type: "tool" }>;

export default function ToolMcpScopeUpgradeCard(props: { part: ToolPart }) {
  const scopeInfo = createMemo(() => extractMcpScopeMissing(props.part));
  const cardState = createMemo(() => getMcpScopeUpgradeCardState(props.part.id));

  let activeAbort: AbortController | null = null;
  onCleanup(() => {
    activeAbort?.abort();
    activeAbort = null;
  });

  createEffect(() => {
    if (scopeInfo()?.reauthSupported) {
      ensureMcpAuthStatusLoaded();
    }
  });

  const resolution = createMemo(() => {
    const info = scopeInfo();
    if (!info) return null;
    return resolveMcpScopeUpgrade(info, props.part);
  });

  const superseded = createMemo(() => {
    if (cardState().status === "upgraded") return false;
    const turns = workspace.messagesBySession[props.part.sessionID] ?? [];
    const idx = turns.findIndex((m) => m.info.id === props.part.messageID);
    if (idx < 0) return false;
    return turns.slice(idx + 1).some((m) => m.info.role === "user");
  });

  const handleUpgrade = async (e: MouseEvent) => {
    e.stopPropagation();
    const res = resolution();
    if (!res?.canUpgrade || !res.upgrade) return;
    if (cardState().status === "upgrading") return;
    const partID = props.part.id;
    activeAbort?.abort();
    const ctrl = new AbortController();
    activeAbort = ctrl;
    setMcpScopeUpgradeCardState(partID, { status: "upgrading" });
    try {
      const outcome = await res.upgrade(ctrl.signal);
      if (ctrl.signal.aborted) return;
      if (outcome.ok && outcome.authorized) {
        setMcpScopeUpgradeCardState(partID, { status: "upgraded" });
      } else if (outcome.canceled) {
        setMcpScopeUpgradeCardState(partID, { status: "canceled" });
      } else {
        setMcpScopeUpgradeCardState(partID, {
          status: "error",
          error: outcome.error || undefined,
        });
      }
    } catch (err) {
      if (ctrl.signal.aborted) return;
      setMcpScopeUpgradeCardState(partID, {
        status: "error",
        error: err instanceof Error ? err.message : String(err || ""),
      });
    } finally {
      if (activeAbort === ctrl) activeAbort = null;
    }
  };

  return (
    <Show when={!superseded() && scopeInfo() ? scopeInfo() : null}>
      {(info) => {
        const res = () => resolution();
        const st = () => cardState();
        const hintText = () => {
          const target = res()?.targetLabel;
          return target
            ? t("toolCard.mcpScopeMissingHint", {
                target,
                scope: info().requiredScope,
              })
            : t("toolCard.mcpScopeMissingHintGeneric", {
                scope: info().requiredScope,
              });
        };
        const manualText = () =>
          info().upgradePath
            ? t("toolCard.mcpScopeManualGuidanceWithPath", {
                scope: info().requiredScope,
                path: info().upgradePath!,
              })
            : t("toolCard.mcpScopeManualGuidance", {
                scope: info().requiredScope,
              });

        return (
          <div
            data-mcp-scope-upgrade-card="true"
            data-required-scope={info().requiredScope}
            class="ml-3 mt-1.5 flex flex-col gap-1.5 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/70 px-3 py-2 text-[12px]"
            onClick={(e) => e.stopPropagation()}
          >
            <Show
              when={st().status === "upgraded"}
              fallback={
                <Show
                  when={res()?.canUpgrade && res()?.upgrade}
                  fallback={
                    <div class="flex items-start gap-2 text-[var(--text-secondary)]">
                      <ShieldAlert size={13} class="mt-0.5 shrink-0 text-[var(--text-muted)]" />
                      <span>{manualText()}</span>
                    </div>
                  }
                >
                  <div class="flex flex-wrap items-center justify-between gap-2">
                    <span class="text-[var(--text-secondary)]">{hintText()}</span>
                    <button
                      type="button"
                      disabled={st().status === "upgrading"}
                      onClick={(e) => void handleUpgrade(e)}
                      class="inline-flex items-center gap-1 rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)] px-2.5 py-1 text-[11px] font-medium text-[var(--accent-primary)] hover:opacity-90 disabled:opacity-60 transition-opacity cursor-pointer"
                    >
                      <Show
                        when={st().status === "upgrading"}
                        fallback={<KeyRound size={11} />}
                      >
                        <LoaderCircle size={11} class="animate-spin" />
                      </Show>
                      <span>
                        {st().status === "upgrading"
                          ? t("toolCard.mcpScopeUpgradingBtn")
                          : t("toolCard.mcpScopeUpgradeBtn", {
                              scope: info().requiredScope,
                            })}
                      </span>
                    </button>
                  </div>
                  <Show when={st().status === "canceled"}>
                    <p class="text-[11px] text-[var(--text-muted)]">
                      {t("toolCard.mcpScopeUpgradeCanceled")}
                    </p>
                  </Show>
                  <Show when={st().status === "error" && st().error}>
                    <p class="text-[11px] text-[var(--danger-text)]">
                      {st().error}
                    </p>
                  </Show>
                </Show>
              }
            >
              <div class="flex items-center gap-1.5 text-[var(--ok-text)]">
                <Check size={13} class="shrink-0" />
                <span>
                  {t("toolCard.mcpScopeUpgradedNotice", {
                    scope: info().requiredScope,
                  })}
                </span>
              </div>
            </Show>
          </div>
        );
      }}
    </Show>
  );
}
