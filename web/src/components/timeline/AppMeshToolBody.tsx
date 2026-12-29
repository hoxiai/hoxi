// web/src/components/timeline/AppMeshToolBody.tsx
// Structured result body for cross-app MCP tools (hoxi_apps_discover,
// hoxi_app_invoke, hoxi_app_ask) with one-click session jump and app-tab navigation.
import { createMemo, For, Show } from "solid-js";
import type { MessagePart, ToolState } from "../../services/sse-types";
import {
  canOpenAppDeepLink,
  getFullToolOutput,
  openAppDeepLink,
  openSessionDeepLink,
} from "../../store/workspace";
import { t } from "../../i18n";
import { Icon } from "../icons";
import { resolveMcpToolDisplay } from "./mcp-tool-display";
import { ToolErrorBlock } from "./ToolOutputView";

type ToolPart = Extract<MessagePart, { type: "tool" }>;
export type AppMeshToolKind = "hoxi_apps_discover" | "hoxi_app_invoke" | "hoxi_app_ask";

const APP_DEEP_LINK_RE = /^hoxi:\/\/app\/([a-z0-9][a-z0-9._-]{0,63})\/([a-z0-9][a-z0-9._-]{0,63})$/i;

export interface AppMeshDiscoveredPeerSummary {
  appId: string;
  name: string;
  accountCount: number;
  capabilityCount: number;
  delegateEnabled: boolean;
}

export interface AppMeshParsedPayload {
  kind: AppMeshToolKind;
  ok: boolean;
  code?: string;
  error?: string;
  targetAppId?: string;
  targetApp?: string;
  accountLabel?: string;
  capability?: string;
  access?: string;
  targetSessionId?: string;
  summary?: string;
  durationMs?: number;
  pendingApprovalsCount?: number;
  uiTarget?: { appId: string; tabId: string };
  entityUris?: string[];
  result?: unknown;
  apps?: AppMeshDiscoveredPeerSummary[];
}

function asStr(v: unknown): string {
  return typeof v === "string" ? v.trim() : "";
}

function asNum(v: unknown): number | undefined {
  return typeof v === "number" && Number.isFinite(v) ? v : undefined;
}

function parseJsonRecord(raw: string | undefined): Record<string, unknown> | null {
  if (!raw) return null;
  const trimmed = raw.trim();
  if (!trimmed.startsWith("{") || !trimmed.endsWith("}")) return null;
  try {
    const parsed = JSON.parse(trimmed);
    return parsed && typeof parsed === "object" && !Array.isArray(parsed)
      ? (parsed as Record<string, unknown>)
      : null;
  } catch {
    return null;
  }
}

export function resolveAppMeshToolKind(part: ToolPart): AppMeshToolKind | null {
  const disp = resolveMcpToolDisplay(part);
  if (
    disp?.builtinTool === "hoxi_apps_discover" ||
    disp?.builtinTool === "hoxi_app_invoke" ||
    disp?.builtinTool === "hoxi_app_ask"
  ) {
    return disp.builtinTool;
  }
  return null;
}

export function isAppMeshTool(part: ToolPart): boolean {
  return resolveAppMeshToolKind(part) !== null;
}

export function parseAppMeshToolPayload(part: ToolPart): AppMeshParsedPayload | null {
  const kind = resolveAppMeshToolKind(part);
  if (!kind) return null;

  let rawText = "";
  if (part.state.status === "completed") {
    rawText = getFullToolOutput(part.id) ?? part.state.output ?? "";
  } else if (part.state.status === "error") {
    rawText = part.state.error ?? "";
  }
  const doc = parseJsonRecord(rawText);
  if (!doc) return null;

  let uiTarget: { appId: string; tabId: string } | undefined;
  const rawUI = doc.uiTarget;
  if (rawUI && typeof rawUI === "object" && !Array.isArray(rawUI)) {
    const link = asStr((rawUI as Record<string, unknown>).deepLink);
    const m = APP_DEEP_LINK_RE.exec(link);
    if (m) {
      uiTarget = { appId: m[1], tabId: m[2] };
    }
  }

  let apps: AppMeshDiscoveredPeerSummary[] | undefined;
  if (kind === "hoxi_apps_discover" && Array.isArray(doc.apps)) {
    apps = doc.apps
      .filter((item): item is Record<string, unknown> => Boolean(item) && typeof item === "object")
      .map((item) => {
        const delegate = item.agentDelegate as Record<string, unknown> | undefined;
        return {
          appId: asStr(item.appId),
          name: asStr(item.name) || asStr(item.appId),
          accountCount: Array.isArray(item.accounts) ? item.accounts.length : 0,
          capabilityCount: Array.isArray(item.capabilities) ? item.capabilities.length : 0,
          delegateEnabled: Boolean(delegate?.enabled),
        };
      })
      .filter((a) => a.appId !== "");
  }

  const entityUris = Array.isArray(doc.entityUris)
    ? doc.entityUris.filter((u): u is string => typeof u === "string" && u.startsWith("hoxi://workspace/"))
    : undefined;

  return {
    kind,
    ok: doc.ok !== false && part.state.status !== "error",
    code: asStr(doc.code) || undefined,
    error: asStr(doc.error) || asStr(doc.message) || undefined,
    targetAppId: asStr(doc.targetAppId) || undefined,
    targetApp: asStr(doc.targetApp) || asStr(doc.targetAppId) || undefined,
    accountLabel: asStr(doc.accountLabel) || undefined,
    capability: asStr(doc.capability) || undefined,
    access: asStr(doc.accessMode) || asStr(doc.access) || undefined,
    targetSessionId: asStr(doc.targetSessionId) || undefined,
    summary: asStr(doc.summary) || undefined,
    durationMs: asNum(doc.durationMs),
    pendingApprovalsCount: asNum(doc.pendingApprovalsCount),
    uiTarget,
    entityUris: entityUris && entityUris.length > 0 ? entityUris : undefined,
    result: doc.result,
    apps,
  };
}

function formatDurationMs(ms: number | undefined): string {
  if (ms === undefined || ms < 0) return "";
  if (ms < 1000) return `${Math.round(ms)}ms`;
  return `${(ms / 1000).toFixed(1)}s`;
}

export default function AppMeshToolBody(props: { part: ToolPart }) {
  const parsed = createMemo(() => parseAppMeshToolPayload(props.part));
  const rawError = () =>
    props.part.state.status === "error"
      ? (props.part.state as Extract<ToolState, { status: "error" }>).error
      : "";
  const rawOutput = () =>
    props.part.state.status === "completed"
      ? (getFullToolOutput(props.part.id) ?? (props.part.state as Extract<ToolState, { status: "completed" }>).output)
      : "";

  const openTargetSession = (sid: string) => {
    openSessionDeepLink({ sessionID: sid, surface: "work" });
  };

  const openTargetAppTab = (target: { appId: string; tabId: string }) => {
    openAppDeepLink(target.appId, target.tabId);
  };

  return (
    <div class="p-3 flex flex-col gap-2.5 text-[12px]">
      <Show
        when={parsed()}
        fallback={
          <>
            <Show when={props.part.state.status === "error"}>
              <ToolErrorBlock error={rawError()} />
            </Show>
            <Show when={props.part.state.status === "completed" && rawOutput()}>
              <pre class="text-[12px] font-mono bg-[var(--bg-code)] border border-[var(--border-subtle)] p-2.5 rounded-lg overflow-auto max-h-48 text-[var(--text-secondary)] whitespace-pre-wrap break-all selectable-text">
                {rawOutput()}
              </pre>
            </Show>
          </>
        }
      >
        {(data) => (
          <>
            <Show when={data().targetApp || data().targetSessionId || data().uiTarget}>
              <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-2.5 py-2">
                <div class="flex flex-wrap items-center gap-1.5 min-w-0">
                  <Show when={data().targetApp}>
                    <span class="font-medium text-[var(--text-primary)]">{data().targetApp}</span>
                  </Show>
                  <Show when={data().accountLabel}>
                    <span class="rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)] px-1.5 py-0.5 text-[11px] text-[var(--text-secondary)]">
                      {data().accountLabel}
                    </span>
                  </Show>
                  <Show when={data().capability}>
                    <span class="font-mono text-[11px] text-[var(--text-muted)]">{data().capability}</span>
                  </Show>
                  <Show when={data().access}>
                    <span class="rounded bg-[var(--accent-surface)] px-1.5 py-0.5 font-mono text-[10px] uppercase text-[var(--accent-primary)]">
                      {data().access}
                    </span>
                  </Show>
                  <Show when={formatDurationMs(data().durationMs)}>
                    <span class="font-mono text-[10.5px] text-[var(--text-faint)]">
                      {formatDurationMs(data().durationMs)}
                    </span>
                  </Show>
                  <Show when={(data().pendingApprovalsCount ?? 0) > 0}>
                    <span class="rounded bg-[var(--warn-surface)] px-1.5 py-0.5 text-[11px] font-medium text-[var(--warn-text)]">
                      {t("toolCard.appMeshPendingApprovals", { count: data().pendingApprovalsCount! })}
                    </span>
                  </Show>
                </div>

                <div class="flex items-center gap-1.5 shrink-0">
                  <Show when={data().targetSessionId}>
                    <button
                      type="button"
                      onClick={() => openTargetSession(data().targetSessionId!)}
                      class="inline-flex items-center gap-1 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-2 py-1 text-[11px] font-medium text-[var(--accent-primary)] hover:bg-[var(--accent-surface)] transition-colors cursor-pointer"
                    >
                      <span>{t("toolCard.appMeshOpenSession")}</span>
                      <Icon name="arrow-right" size="small" />
                    </button>
                  </Show>
                  <Show when={data().uiTarget && canOpenAppDeepLink()}>
                    <button
                      type="button"
                      onClick={() => openTargetAppTab(data().uiTarget!)}
                      class="inline-flex items-center gap-1 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-2 py-1 text-[11px] font-medium text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
                    >
                      <span>{t("toolCard.appMeshOpenTarget")}</span>
                      <Icon name="arrow-right" size="small" />
                    </button>
                  </Show>
                </div>
              </div>
            </Show>

            <Show when={!data().ok}>
              <ToolErrorBlock
                error={
                  data().code && data().error
                    ? `[${data().code}] ${data().error}`
                    : (data().error || rawError() || t("toolCard.stateError"))
                }
              />
            </Show>

            <Show when={data().summary}>
              <div class="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-code)] px-3 py-2 text-[12.5px] leading-relaxed text-[var(--text-primary)] whitespace-pre-wrap break-words selectable-text">
                {data().summary}
              </div>
            </Show>

            <Show when={data().kind === "hoxi_apps_discover" && data().apps}>
              <Show
                when={(data().apps?.length ?? 0) > 0}
                fallback={<div class="text-[12px] text-[var(--text-muted)]">{t("toolCard.appMeshNoPeers")}</div>}
              >
                <div class="space-y-1.5">
                  <For each={data().apps}>
                    {(peer) => (
                      <div class="flex flex-wrap items-center justify-between gap-2 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-2.5 py-1.5">
                        <div class="flex items-center gap-1.5 min-w-0">
                          <span class="font-medium text-[var(--text-primary)]">{peer.name}</span>
                          <span class="font-mono text-[11px] text-[var(--text-faint)]">{peer.appId}</span>
                        </div>
                        <div class="flex items-center gap-1.5 text-[11px] text-[var(--text-muted)]">
                          <Show when={peer.capabilityCount > 0}>
                            <span>{t("toolCard.appMeshCapabilityCount", { count: peer.capabilityCount })}</span>
                          </Show>
                          <Show when={peer.delegateEnabled}>
                            <span class="rounded bg-[var(--ok-surface)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--ok-text)]">
                              {t("toolCard.appMeshDelegateReady")}
                            </span>
                          </Show>
                        </div>
                      </div>
                    )}
                  </For>
                </div>
              </Show>
            </Show>

            <Show when={data().kind === "hoxi_app_invoke" && data().ok && data().result !== undefined}>
              <pre class="text-[12px] font-mono bg-[var(--bg-code)] border border-[var(--border-subtle)] p-2.5 rounded-lg overflow-auto max-h-48 text-[var(--text-secondary)] whitespace-pre-wrap break-all selectable-text">
                {JSON.stringify(data().result, null, 2)}
              </pre>
            </Show>

            <Show when={data().entityUris && data().entityUris!.length > 0}>
              <div class="flex flex-wrap gap-1.5">
                <For each={data().entityUris}>
                  {(uri) => (
                    <span class="rounded bg-[var(--bg-inset)] border border-[var(--border-subtle)] px-1.5 py-0.5 font-mono text-[10.5px] text-[var(--text-muted)]">
                      {uri}
                    </span>
                  )}
                </For>
              </div>
            </Show>
          </>
        )}
      </Show>
    </div>
  );
}
