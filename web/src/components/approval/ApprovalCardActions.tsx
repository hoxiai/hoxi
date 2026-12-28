// web/src/components/approval/ApprovalCardActions.tsx
import { For, Show } from "solid-js";
import { Check, LoaderCircle, X, Zap } from "lucide-solid";
import type { DevelopmentGrant } from "../../services/sse-types";
import {
  grantClassLabel,
  isFileGrantClass,
  isWorkspaceDirGrantClass,
  workspaceDirGrantPath,
  type PermissionReplyMode,
} from "../../store/workspace";
import { t } from "../../i18n";

export type ApprovalBusyState =
  | null
  | "once"
  | "always"
  | "reject"
  | "class"
  | "computer_auto";

export function ApprovalCardActions(props: {
  embedded?: boolean;
  showHighRisk: boolean;
  busy: ApprovalBusyState;
  rejecting: boolean;
  feedback: string;
  missingPatch: boolean;
  remainingSeconds: number | null;
  devOffer?: DevelopmentGrant;
  isComputerRequest: boolean;
  computerAppName: string;
  showSessionGrantButton: boolean;
  sessionClasses: string[];
  sessionClassLabel: string;
  alwaysButtonLabel: string;
  onceButtonLabel?: string;
  alwaysTitle?: string;
  onReply: (mode: PermissionReplyMode) => void;
  onGrantClass: (scope?: "session" | "project") => void;
  onEnableComputerContinuous: () => void;
  onStartReject: () => void;
  onCancelReject: () => void;
}) {
  return (
    <div
      class={`flex flex-wrap items-center gap-2 px-3.5 py-2 border-t shrink-0 ${
        props.embedded
          ? "border-[var(--border-subtle)] bg-[var(--bg-inset)]/40"
          : props.showHighRisk
            ? "border-[var(--danger-border)]/45 bg-[var(--bg-panel)]/50"
            : "border-[var(--warn-border)] bg-[var(--bg-panel)]/40"
      }`}
    >
      <Show when={props.sessionClasses.length > 1 && props.sessionClasses.every(isFileGrantClass)}>
        <div class="w-full rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)]/80 px-2.5 py-1.5 text-[11px] leading-snug text-[var(--text-secondary)]">
          <div>{t("approval.sessionFileScope")}</div>
          <ul class="mt-1 space-y-0.5 font-mono text-[10.5px] text-[var(--text-primary)]">
            <For each={props.sessionClasses}>
              {(cls) => <li class="truncate" title={grantClassLabel(cls)}>{grantClassLabel(cls)}</li>}
            </For>
          </ul>
        </div>
      </Show>
      <Show
        when={props.sessionClasses.length > 0 && props.sessionClasses.every(isWorkspaceDirGrantClass)}
      >
        <div class="w-full rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)]/80 px-2.5 py-1.5 text-[11px] leading-snug text-[var(--text-secondary)]">
          <div>{t("approval.sessionWorkspaceDirScope")}</div>
          <ul class="mt-1 space-y-0.5 font-mono text-[10.5px] text-[var(--text-primary)]">
            <For each={props.sessionClasses}>
              {(cls) => (
                <li class="truncate" title={workspaceDirGrantPath(cls)}>
                  {workspaceDirGrantPath(cls)}
                </li>
              )}
            </For>
          </ul>
        </div>
      </Show>
      <Show
        when={props.rejecting}
        fallback={
          <>
            <button
              type="button"
              class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--ok-border)] bg-[var(--ok-surface)] hover:opacity-90 px-3 py-1 text-[12px] font-medium text-[var(--ok-text)] disabled:opacity-50 transition-opacity cursor-pointer"
              disabled={!!props.busy || props.missingPatch}
              onClick={() => props.onReply("once")}
            >
              <Show
                when={props.busy !== "once"}
                fallback={<LoaderCircle size={12} class="animate-spin" />}
              >
                <Check size={12} />
              </Show>
              {props.onceButtonLabel || t("approval.allowOnce")}
            </button>
            <Show when={props.devOffer}>
              <For each={["session", "project"] as const}>
                {(scope) => (
                  <button
                    type="button"
                    disabled={!!props.busy || props.remainingSeconds === 0}
                    onClick={() => props.onGrantClass(scope)}
                    class="rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)] px-3 py-1 text-xs font-medium text-[var(--accent-primary)] hover:opacity-90 disabled:opacity-50 cursor-pointer"
                  >
                    {t(
                      scope === "session"
                        ? "approval.developmentSession"
                        : "approval.developmentProject"
                    )}
                  </button>
                )}
              </For>
            </Show>
            <Show when={props.isComputerRequest}>
              <button
                type="button"
                class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)] hover:opacity-90 px-3 py-1 text-[12px] font-medium text-[var(--accent-primary)] disabled:opacity-50 transition-opacity cursor-pointer"
                disabled={!!props.busy}
                title={t("approval.allowComputerContinuousScope")}
                onClick={() => props.onEnableComputerContinuous()}
              >
                <Show
                  when={props.busy !== "computer_auto"}
                  fallback={<LoaderCircle size={12} class="animate-spin" />}
                >
                  <Zap size={12} />
                </Show>
                {props.computerAppName
                  ? t("approval.allowComputerContinuousApp", { app: props.computerAppName })
                  : t("approval.allowComputerContinuous")}
              </button>
            </Show>
            <Show when={props.showSessionGrantButton}>
              <button
                type="button"
                class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)] hover:opacity-90 px-3 py-1 text-[12px] font-medium text-[var(--accent-primary)] disabled:opacity-50 transition-opacity cursor-pointer"
                disabled={!!props.busy}
                title={props.alwaysTitle}
                onClick={() =>
                  props.sessionClasses.length > 0
                    ? props.onGrantClass()
                    : props.onReply("always")
                }
              >
                <Show
                  when={props.busy !== "class" && props.busy !== "always"}
                  fallback={<LoaderCircle size={12} class="animate-spin" />}
                >
                  <Zap size={12} />
                </Show>
                {props.sessionClasses.length > 0
                  ? props.sessionClassLabel
                  : props.alwaysButtonLabel}
              </button>
            </Show>
            <button
              type="button"
              class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--danger-border)] bg-[var(--danger-surface)] hover:opacity-90 px-3 py-1 text-[12px] font-medium text-[var(--danger-text)] disabled:opacity-50 transition-opacity cursor-pointer"
              disabled={!!props.busy}
              onClick={() => props.onStartReject()}
            >
              <X size={12} />
              {t("approval.reject")}…
            </button>
          </>
        }
      >
        <button
          type="button"
          class="inline-flex items-center gap-1.5 rounded-lg bg-[var(--status-danger)] text-white hover:opacity-90 px-3 py-1 text-[12px] font-medium disabled:opacity-50 transition-opacity cursor-pointer"
          disabled={!!props.busy}
          onClick={() => props.onReply("reject")}
        >
          <Show
            when={props.busy !== "reject"}
            fallback={<LoaderCircle size={12} class="animate-spin" />}
          >
            <X size={12} />
          </Show>
          <span>
            {props.feedback.trim() ? t("approval.rejectWithFeedback") : t("approval.reject")}
          </span>
          <kbd class="hoxi-kbd">↵</kbd>
        </button>
        <button
          type="button"
          class="inline-flex items-center gap-1.5 rounded-lg px-2.5 py-1 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
          disabled={!!props.busy}
          onClick={() => props.onCancelReject()}
        >
          <span>{t("common.cancel")}</span>
          <kbd class="hoxi-kbd">Esc</kbd>
        </button>
      </Show>
    </div>
  );
}
