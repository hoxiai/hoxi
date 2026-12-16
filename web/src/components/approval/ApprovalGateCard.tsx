// web/src/components/approval/ApprovalGateCard.tsx
import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import {
  Check,
  ChevronDown,
  ChevronUp,
  Clock,
  ExternalLink,
  Info,
  LoaderCircle,
  ShieldAlert,
  SlidersHorizontal,
  Terminal,
  X,
  Zap,
} from "lucide-solid";
import type { PermissionRequest } from "../../services/sse-types";
import {
  approvalRequestDirectory,
  approvalReasonLabel,
  approveComputerContinuousInput,
  approveDevelopmentGrant,
  developmentGrantOffer,
  errorMessageOf,
  findWorkspaceProfileById,
  explainPermissionRequest,
  indexedSession,
  isDestructivePermissionRequest,
  grantableClasses,
  grantClassLabel,
  isFileGrantClass,
  isSSHGrantClass,
  isWorkspaceDirGrantClass,
  isPermissionGoneError,
  isRunnerPermissionID,
  markPermissionResolved,
  openChangedFileInInspector,
  openEditWorkspaceModal,
  replyPermissionRequest,
  sessionGrantRefusal,
  workspace,
  workspaceDirGrantName,
  workspaceDirGrantPath,
  type PermissionReplyMode,
} from "../../store/workspace";
import { DiffChanges, FileIcon } from "../icons";
import FileDiffBlock from "../inspector/LazyFileDiffBlock";
import { t } from "../../i18n";
import { confirmAction } from "../settings/confirm-dialog";
import {
  deriveHierarchicalRules,
  extractPermissionDiffs,
  isPersistableRule,
  mcpDoomLoopPreview,
  rulesForReply,
} from "./approval-helpers";

/**
 * Ported from kilocode PermissionDock.tsx & PermissionDiff.tsx:
 * Supports command preview, multi-file PermissionDiff cards, hierarchical rule toggles,
 * and Reject-with-Feedback steering.
 */
export default function ApprovalGateCard(props: {
  request: PermissionRequest;
  embedded?: boolean;
}) {
  const [busy, setBusy] = createSignal<null | "once" | "always" | "reject" | "class" | "computer_auto">(null);
  const [rejecting, setRejecting] = createSignal(false);
  const [feedback, setFeedback] = createSignal("");
  const [rulesExpanded, setRulesExpanded] = createSignal(false);
  const [selectedRules, setSelectedRules] = createSignal<Record<string, "allow" | "deny">>({});
  const [error, setError] = createSignal<string | null>(null);
  const [nowMs, setNowMs] = createSignal(Date.now());

  createEffect(() => {
    const exp = Number(props.request.expiresAt ?? 0);
    if (!exp) return;
    setNowMs(Date.now());
    const timer = window.setInterval(() => setNowMs(Date.now()), 1000);
    onCleanup(() => window.clearInterval(timer));
  });

  const remainingSeconds = createMemo(() => {
    const exp = Number(props.request.expiresAt ?? 0);
    if (!exp) return null;
    return Math.max(0, Math.ceil((exp - nowMs()) / 1000));
  });

  const command = createMemo(() => {
    const meta = props.request.metadata ?? {};
    if (typeof meta.command === "string" && meta.command.trim()) return meta.command.trim();
    if (props.request.permission === "bash" && props.request.patterns?.length) {
      return props.request.patterns.join("\n");
    }
    return "";
  });

  const toolArgsText = createMemo(() => {
    const args = props.request.metadata?.args;
    if (args === undefined || args === null) return "";
    if (typeof args === "string") return args.trim();
    try {
      return JSON.stringify(args, null, 2);
    } catch {
      return String(args);
    }
  });

  const diffs = createMemo(() => extractPermissionDiffs(props.request));
  const patchReason = () => isRunnerPermissionID(props.request.id) && props.request.metadata?.tool === "apply_patch"
    ? props.request.metadata.nativePatchReason : undefined;
  const patchBody = (): string => {
    const text = props.request.metadata?.args?.patch;
    return typeof text === "string" && text.trim() ? text : "";
  };
  const missingPatch = () => Boolean(patchReason()) && (!patchBody() || !props.request.patterns?.length);
  const externalEditScope = () =>
    typeof props.request.metadata?.externalEditScope === "string"
      ? props.request.metadata.externalEditScope.trim()
      : "";
  const patchWorkspace = createMemo(() => {
    const isLocalPatch = patchReason() === "patch_external" && props.request.metadata.patchWorkspace === "local";
    const isLocalEdit = !patchReason() && externalEditScope() === "local";
    if (!isLocalPatch && !isLocalEdit) return undefined;
    const session =
      workspace.sessions.find((s) => s.id === props.request.sessionID) ??
      indexedSession(props.request.sessionID);
    const dir = session?.directory || approvalRequestDirectory(props.request);
    return (session?.projectID && findWorkspaceProfileById(session.projectID)?.id) || dir || undefined;
  });
  const rules = createMemo(() => patchReason() ? [] : deriveHierarchicalRules(props.request, command()));
  const isDestructive = createMemo(() => isDestructivePermissionRequest(props.request));
  const isRunner = createMemo(() => isRunnerPermissionID(props.request.id));
  const isDoomLoop = () => props.request.permission === "doom_loop";
  // Presentation only: this request is still high-risk for approval policy.
  const showHighRisk = () => isDestructive() && !isDoomLoop();
  const mcpLoop = createMemo(() => mcpDoomLoopPreview(props.request));
  const sessionWorktree = createMemo(() => {
    const metaWt =
      typeof props.request.metadata?.worktree === "string"
        ? props.request.metadata.worktree.trim()
        : "";
    if (metaWt) return metaWt;
    return approvalRequestDirectory(props.request) || workspace.rootDir || "";
  });
  const approvalReason = createMemo(() =>
    explainPermissionRequest(props.request, { worktree: sessionWorktree() })
  );
  const oneTimePathScope = createMemo(() => props.request.metadata?.hoxiApprovalOnceReason === "path_scope");
  const sessionClasses = createMemo(() => grantableClasses(props.request));
  const dev = createMemo(() => developmentGrantOffer(props.request));
  const approvalReasonText = createMemo(() => {
    if (props.request.permission === "hoxi_music" || props.request.permission === "hoxi_sound") {
      return t("approval.audioGenerationOnce");
    }
    if (props.request.permission === "video_read") return t("timeline.videoReadApproval");
    if (oneTimePathScope()) return t("approval.reasonPathScope");
    switch (patchReason()) {
      case "patch_external":
        if (externalEditScope() === "isolated_workspace_folder") {
          return sessionClasses().some(isWorkspaceDirGrantClass)
            ? t("approval.patchOutsideWorktreeWorkspaceFolder")
            : t("approval.reasonExternalWorkspaceFolderEdit");
        }
        return props.request.metadata.patchWorkspace === "isolated"
          ? t("approval.patchOutsideWorktree") : t("approval.patchOutsideWorkspace");
      case "patch_secret": return t("approval.reasonSecretRead");
      case "patch_protected": return t("approval.reasonProtectedPath");
      case "patch_remove": return t("approval.patchRemovesFile");
      case "patch_policy": return t("approval.reasonModePolicy");
    }
    const info = approvalReason();
    const reason = isRunner() && approvalReasonLabel(props.request.metadata?.hoxiApprovalReason);
    const base = approvalReasonLabel(info.code) || t("approval.reasonModePolicy");
    const detail = info.detail ? t("approval.reasonWithDetail", { reason: base, detail: info.detail }) : base;
    if (!reason || reason === base) return detail;
    return info.severity === "danger" ? `${detail} · ${reason}` : reason;
  });
  const sessionClassLabel = createMemo(() => {
    const classes = sessionClasses();
    if (classes.length === 0) return t("approval.allowSessionClass");
    if (classes.every(isFileGrantClass)) return classes.length > 1
      ? t("approval.allowSessionFiles", { count: classes.length }) : t("approval.allowSessionFile");
    if (classes.every(isWorkspaceDirGrantClass)) return classes.length > 1
      ? t("approval.allowSessionWorkspaceDirs", { count: classes.length })
      : t("approval.allowSessionWorkspaceDir", { name: workspaceDirGrantName(classes[0]) });
    if (classes.every(isSSHGrantClass)) return t("approval.allowSessionSSH");
    if (classes.length === 1 && classes[0] === "inline-script") return t("approval.allowSessionInlineScript");
    return t("approval.allowSessionClass");
  });
  // The gate keeps no session grant for an opaque command or an ungrantable
  // external edit, so the card does not offer one.
  const externalEditOnceOnly = createMemo(
    () => !patchReason() && Boolean(externalEditScope()) && sessionClasses().length === 0
  );
  const grantUnavailable = createMemo(
    () =>
      oneTimePathScope() ||
      externalEditOnceOnly() ||
      (sessionClasses().length === 0 && sessionGrantRefusal(props.request) === "opaque")
  );
  const grantUnavailableHint = createMemo(() => {
    if (oneTimePathScope()) return t("approval.sessionGrantUnavailablePathScope");
    const perm = props.request.permission;
    if (sessionClasses().length > 0 || perm === "doom_loop" || perm === "hoxi_computer") return "";
    if (externalEditOnceOnly()) return t("approval.sessionGrantUnavailableExternalEdit");
    if (isDestructive() || patchReason() || perm === "hoxi_schedule") return t("approval.sessionGrantUnavailableRisk");
    return grantUnavailable() ? t("approval.sessionGrantUnavailableOpaque") : "";
  });

  const isComputerRequest = createMemo(() => props.request.permission === "hoxi_computer");
  const computerAppName = createMemo(() =>
    typeof props.request.metadata?.app === "string" ? props.request.metadata.app.trim() : ""
  );

  const enableComputerContinuous = async () => {
    if (busy()) return;
    setBusy("computer_auto");
    setError(null);
    try {
      await approveComputerContinuousInput(props.request);
    } catch (err) {
      if (isPermissionGoneError(err)) {
        markPermissionResolved(props.request.id);
        return;
      }
      console.error("computer continuous approval failed:", err);
      setError(errorMessageOf(err, t("common.error")));
    } finally {
      setBusy(null);
    }
  };

  const grantSessionClass = async (scope?: "session" | "project") => {
    if (busy()) return;
    const req = props.request, id = req.id, offer = dev();
    setBusy("class");
    setError(null);
    try {
      if (scope && offer) {
        if (scope === "project" && !(await confirmAction(t("approval.developmentConfirm", {
          directory: offer.directory, tool: offer.executable, action: offer.action,
          scope: t("approval.developmentScope"), risk: t("approval.developmentRisk"),
        })))) return;
        if (props.request.id !== id || offer.id !== dev()?.id) return;
        await approveDevelopmentGrant(req, scope);
      } else if (!scope) await replyPermissionRequest(req, "once", { grantClass: true });
    } catch (err) {
      if (props.request.id !== id) return;
      if (isPermissionGoneError(err)) {
        markPermissionResolved(id);
        return;
      }
      setError(scope ? t("approval.grantSaveFailed") : errorMessageOf(err, t("common.error")));
    } finally {
      setBusy(null);
    }
  };

  const alwaysButtonLabel = createMemo(() => {
    if (isRunner()) {
      if (isDoomLoop()) return t("approval.doomLoopSkipSession");
      if (props.request.permission === "tool") return t("approval.allowSessionToolCall");
      if (props.request.permission === "bash") return t("approval.allowSessionCommand");
    }
    return t("approval.allowAlways");
  });

  const runnerScopeHint = createMemo(() => {
    if (!isRunner()) return "";
    if (isDoomLoop()) return t("approval.doomLoopSkipScope");
    if (isDestructive()) return "";
    if (props.request.permission === "tool") return t("approval.sessionGrantScopeTool");
    if (props.request.permission === "bash") return t("approval.sessionGrantScopeCommand");
    return "";
  });

  const toggleRuleDecision = (rule: string, decision: "allow" | "deny") => {
    setSelectedRules((prev) => {
      const next = { ...prev };
      if (next[rule] === decision) {
        delete next[rule];
      } else {
        next[rule] = decision;
      }
      return next;
    });
  };

  /**
   * The rule list is the write path: picking a rule settles the pending request
   * in one go, so a selection never dead-ends when the outer Always button is
   * hidden. Deny rules are persisted as picked (fail closed, except the bare
   * `*` catch-all). Allow rules are only persisted when exact: a saved glob
   * like `git *` would let a destructive variant (`git push --force`) skip the
   * gate, so a wildcard prefix only settles this request through the
   * session-scoped "always" reply. Destructive requests can only pick a deny
   * rule (AGENTS 2.2.6).
   */
  const applyRuleDecision = (rule: string, decision: "allow" | "deny") => {
    if (busy()) return;
    if (decision === "allow" && (isDestructive() || grantUnavailable())) return;
    toggleRuleDecision(rule, decision);
    void reply(
      decision === "allow" ? "always" : "reject",
      isPersistableRule(rule, decision) ? { [rule]: decision } : {}
    );
  };

  const reply = async (
    mode: PermissionReplyMode,
    rulesOverride?: Record<string, "allow" | "deny">
  ) => {
    if (busy()) return;
    setBusy(mode);
    setError(null);
    try {
      await replyPermissionRequest(props.request, mode, {
        rules:
          rulesOverride ??
          rulesForReply(props.request, mode, isDestructive(), selectedRules()),
        note: feedback(),
      });
    } catch (err) {
      if (isPermissionGoneError(err)) {
        markPermissionResolved(props.request.id);
        return;
      }
      console.error("permission reply failed:", err);
      setError(errorMessageOf(err, t("common.error")));
    } finally {
      setBusy(null);
    }
  };

  const description = createMemo(() => {
    const raw = props.request.metadata?.description;
    return typeof raw === "string" ? raw.trim() : "";
  });

  const isTimeoutUrgent = createMemo(() => {
    const secs = remainingSeconds();
    return secs !== null && secs <= 60;
  });

  return (
    <div
      class={
        props.embedded
          ? "flex flex-1 flex-col min-h-0"
          : `hoxi-item-pop rounded-xl border overflow-hidden shadow-sm ${
              showHighRisk()
                ? "border-[var(--danger-border)]/80 bg-[var(--bg-elevated)]"
                : "border-[var(--warn-border)] bg-[var(--warn-surface)]"
            }`
      }
    >
      <div
        class={`flex items-center gap-2 px-3.5 py-2 border-b shrink-0 ${
          props.embedded
            ? "border-[var(--border-subtle)] bg-[var(--bg-elevated)]"
            : showHighRisk()
              ? "border-[var(--danger-border)]/50 bg-[var(--danger-surface)]/45"
              : "border-[var(--warn-border)]"
        }`}
      >
        <ShieldAlert
          size={14}
          class={`shrink-0 ${
            showHighRisk() ? "text-[var(--danger-text)]" : "text-[var(--warn-text)]"
          }`}
        />
        <span
          class={`whitespace-nowrap shrink-0 text-[12px] font-semibold ${
            showHighRisk() ? "text-[var(--danger-text)]" : "text-[var(--warn-text)]"
          }`}
        >
          {isDoomLoop() ? t("approval.doomLoopBadge") : showHighRisk() ? t("approval.highRiskBadge") : t("approval.title")}
        </span>
        <span
          class={`whitespace-nowrap shrink-0 rounded-md px-1.5 py-0.5 font-mono text-[10.5px] ${
            props.embedded
              ? "bg-[var(--bg-inset)] text-[var(--text-secondary)]"
              : "bg-[var(--bg-panel)]/75 text-[var(--text-secondary)]"
          }`}
        >
          {props.request.permission || "tool"}
        </span>
        <div class="ml-auto flex items-center gap-1.5 shrink-0">
          <Show when={remainingSeconds() !== null}>
            <span
              class={
                isTimeoutUrgent()
                  ? "inline-flex items-center gap-1 whitespace-nowrap rounded-md border border-[var(--danger-border)] bg-[var(--danger-surface)]/80 px-1.5 py-0.5 font-mono text-[10.5px] tabular-nums text-[var(--danger-text)]"
                  : "inline-flex items-center gap-1 whitespace-nowrap font-mono text-[10.5px] tabular-nums text-[var(--text-muted)]"
              }
              title={t("approval.timeoutHint")}
            >
              <Clock size={10} class="shrink-0" />
              {t("approval.expiresIn", { seconds: remainingSeconds() ?? 0 })}
            </span>
          </Show>
        </div>
      </div>

      <div
        class={`px-3.5 py-2.5 space-y-2 ${
          props.embedded ? "flex-1 min-h-0 overflow-y-auto" : "max-h-[300px] overflow-y-auto"
        }`}
      >
        <Show when={!isDoomLoop()}>
          <div
            class={`flex items-start gap-1.5 rounded-md px-2.5 py-1.5 text-[11.5px] leading-snug ${
              approvalReason().severity === "danger"
                ? "bg-[var(--danger-surface)]/55 text-[var(--danger-text)]"
                : approvalReason().severity === "warn"
                  ? "bg-[var(--warn-surface)]/80 text-[var(--warn-text)]"
                  : "bg-[var(--bg-inset)]/70 text-[var(--text-secondary)]"
            }`}
          >
            <Info size={12} class="mt-0.5 shrink-0 opacity-80" />
            <span class="min-w-0">
              <span class="font-medium">{t("approval.reasonPrefix")}</span>
              {approvalReasonText()}
              <Show when={patchReason() && patchReason() !== "patch_remove" && props.request.metadata.patchRemoves === true}>
                {" · "}{t("approval.patchRemovesFile")}
              </Show>
              <Show when={patchReason() && props.request.metadata.filepath}>
                <code class="ml-1 break-all">{String(props.request.metadata.filepath)}</code>
              </Show>
            </span>
          </div>
          <Show when={patchWorkspace()}>{(project) => (
            <button type="button" class="text-xs underline text-[var(--accent-primary)] cursor-pointer"
              onClick={() => openEditWorkspaceModal(project())}>{t("approval.managePatchFolders")}</button>
          )}</Show>
        </Show>
        <Show when={description()}>
          <p
            class="text-[12px] leading-snug text-[var(--text-secondary)] line-clamp-2"
            title={description()}
          >
            {description()}
          </p>
        </Show>
        <Show when={isDoomLoop()}>
          <div class="text-[12px] leading-relaxed text-[var(--warn-text)]">
            {t("approval.doomLoopNotice", {
              tool: String(props.request.metadata?.tool ?? props.request.patterns?.[0] ?? ""),
            })}
          </div>
        </Show>
        <Show
          when={command()}
          fallback={
            <Show
              when={
                props.request.patterns?.length &&
                diffs().length === 0 &&
                !(props.request.permission === "hoxi_computer" && toolArgsText())
              }
            >
              <div class="space-y-1">
                <For each={props.request.patterns}>
                  {(pattern) => (
                    <pre class="overflow-auto rounded-lg bg-[var(--bg-code)] px-2.5 py-1.5 font-mono leading-relaxed text-[var(--text-primary)] selectable-text whitespace-pre-wrap break-all" style={{ "font-size": "var(--app-code-text-size)" }}>
                      {pattern}
                    </pre>
                  )}
                </For>
              </div>
            </Show>
          }
        >
          <div class="flex items-start gap-2 rounded-lg bg-[var(--bg-code)] px-3 py-2 font-mono text-[var(--text-primary)]" style={{ "font-size": "var(--app-code-text-size)" }}>
            <Terminal size={13} class="mt-0.5 text-[var(--accent-primary)] shrink-0" />
            <pre class="max-h-[240px] flex-1 min-w-0 overflow-auto whitespace-pre-wrap break-all selectable-text">{command()}</pre>
          </div>
        </Show>

        <Show when={patchReason()}>
          <Show when={!missingPatch()} fallback={<p role="alert">{t("approval.patchPreviewUnavailable")}</p>}>
            <details><summary class="cursor-pointer text-xs">{t("approval.patchPreview")}</summary>
              <pre class="overflow-auto whitespace-pre-wrap break-all selectable-text">{patchBody()}</pre>
            </details>
          </Show>
        </Show>
        <Show when={mcpLoop()} keyed>
          {({ targeted, hasCursor }) => (
            <div class="text-[11.5px] text-[var(--text-secondary)] break-words">
              {targeted ? t("approval.doomLoopMcpTargeted") : t("approval.doomLoopMcpAllServers")}
              <Show when={hasCursor}><div>{t("approval.doomLoopMcpHasCursor")}</div></Show>
            </div>
          )}
        </Show>
        <Show when={!isDoomLoop() && !patchReason() && toolArgsText()}>
          <div class="space-y-1">
            <div class="text-[10.5px] font-medium text-[var(--text-muted)]">
              {t("approval.toolArgsLabel")}
            </div>
            <pre
              class="max-h-[120px] overflow-auto rounded-lg bg-[var(--bg-code)] px-2.5 py-1.5 font-mono leading-relaxed text-[var(--text-primary)] selectable-text whitespace-pre-wrap break-all"
              style={{ "font-size": "var(--app-code-text-size)" }}
            >
              {toolArgsText()}
            </pre>
          </div>
        </Show>

        {/* Kilo PermissionDiff: Structured File Diff Preview Cards */}
        <Show when={diffs().length > 0}>
          <div class="space-y-2">
            <For each={diffs()}>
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

        {/* Kilo Hierarchical Rule Toggles (OpenCode config only; agy uses session "always") */}
        <Show when={rules().length > 0 && !isRunnerPermissionID(props.request.id)}>
          <div class="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)]/70 px-2.5 py-1.5">
            <button
              type="button"
              onClick={() => setRulesExpanded((v) => !v)}
              class="flex w-full items-center justify-between text-[12px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
            >
              <span class="inline-flex items-center gap-1.5 font-medium">
                <SlidersHorizontal size={11} class="text-[var(--accent-primary)]" />
                <span>
                  {t("approval.autoApproveRules", { count: rules().length })}
                </span>
              </span>
              {rulesExpanded() ? <ChevronUp size={12} /> : <ChevronDown size={12} />}
            </button>

            <Show when={rulesExpanded()}>
              <div class="mt-1.5 space-y-1 border-t border-[var(--border-subtle)] pt-1.5">
                <p class="pb-1 text-[11px] leading-relaxed text-[var(--text-muted)]">
                  {t("approval.ruleScopeHint")}
                </p>
                <For each={rules()}>
                  {(rule) => {
                    const dec = () => selectedRules()[rule];
                    return (
                      <div class="flex flex-wrap items-center justify-between gap-2 text-[12px]">
                        <code class="truncate font-mono text-[var(--text-primary)] bg-[var(--bg-inset)] px-1.5 py-0.5 rounded">
                          {rule}
                        </code>
                        <div class="flex items-center gap-1 shrink-0">
                          <Show when={!isDestructive() && !grantUnavailable()}>
                            <button
                              type="button"
                              disabled={!!busy()}
                              onClick={() => applyRuleDecision(rule, "allow")}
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
                            disabled={!!busy()}
                            onClick={() => applyRuleDecision(rule, "deny")}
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
        </Show>

        <Show when={rejecting()}>
          <div class="space-y-1">
            <textarea
              ref={(el) => {
                queueMicrotask(() => el.focus());
              }}
              rows={2}
              value={feedback()}
              onInput={(ev) => setFeedback(ev.currentTarget.value)}
              onKeyDown={(ev) => {
                if (ev.key === "Escape") {
                  ev.preventDefault();
                  setRejecting(false);
                } else if (ev.key === "Enter" && !ev.shiftKey && !ev.isComposing) {
                  ev.preventDefault();
                  void reply("reject");
                }
              }}
              placeholder={t("approval.rejectFeedbackPlaceholder")}
              class="w-full rounded-lg border border-[var(--border-strong)] bg-[var(--bg-panel)] px-2.5 py-1.5 text-[12px] text-[var(--text-primary)] placeholder:text-[var(--text-faint)] outline-none"
            />
          </div>
        </Show>

        <Show when={dev()}>{(offer) => (
          <div class="space-y-1 break-all rounded-lg bg-[var(--bg-inset)] px-3 py-2 text-[11.5px] text-[var(--text-secondary)]">
            <code>{offer().directory}/{offer().executable} · {offer().action}</code>
            <p>{t("approval.developmentScope")}</p>
            <p class="text-[var(--warn-text)]">{t("approval.developmentRisk")}</p>
          </div>
        )}</Show>
        <Show when={!dev() && grantUnavailableHint()}>
          <div class="text-[11px] leading-relaxed text-[var(--text-muted)]">
            {grantUnavailableHint()}
          </div>
        </Show>

        <Show when={error()}>
          <div class="text-[11px] text-[var(--danger-text)] font-mono">{error()}</div>
        </Show>
      </div>

      <div
        class={`flex flex-wrap items-center gap-2 px-3.5 py-2 border-t shrink-0 ${
          props.embedded
            ? "border-[var(--border-subtle)] bg-[var(--bg-inset)]/40"
            : showHighRisk()
              ? "border-[var(--danger-border)]/45 bg-[var(--bg-panel)]/50"
              : "border-[var(--warn-border)] bg-[var(--bg-panel)]/40"
        }`}
      >
        <Show when={sessionClasses().length > 1 && sessionClasses().every(isFileGrantClass)}>
          <div class="w-full break-all text-xs text-[var(--text-secondary)]">
            {t("approval.sessionFileScope")}<ul><For each={sessionClasses()}>{(cls) => <li>{grantClassLabel(cls)}</li>}</For></ul>
          </div>
        </Show>
        <Show when={sessionClasses().length > 0 && sessionClasses().every(isWorkspaceDirGrantClass)}>
          <div class="w-full break-all text-xs text-[var(--text-secondary)]">
            {t("approval.sessionWorkspaceDirScope")}
            <ul class="mt-0.5 font-mono text-[11px] text-[var(--text-primary)]">
              <For each={sessionClasses()}>{(cls) => <li>{workspaceDirGrantPath(cls)}</li>}</For>
            </ul>
          </div>
        </Show>
        <Show
          when={rejecting()}
          fallback={
            <>
              <button
                type="button"
                class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--ok-border)] bg-[var(--ok-surface)] hover:opacity-90 px-3 py-1 text-[12px] font-medium text-[var(--ok-text)] disabled:opacity-50 transition-opacity cursor-pointer"
                disabled={!!busy() || missingPatch()}
                onClick={() => void reply("once")}
              >
                <Show when={busy() !== "once"} fallback={<LoaderCircle size={12} class="animate-spin" />}>
                  <Check size={12} />
                </Show>
                {t("approval.allowOnce")}
              </button>
              <Show when={dev()}>
                <For each={["session", "project"] as const}>{(scope) => (
                  <button type="button" disabled={!!busy() || remainingSeconds() === 0} onClick={() => void grantSessionClass(scope)}
                    class="rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)] px-3 py-1 text-xs font-medium text-[var(--accent-primary)] hover:opacity-90 disabled:opacity-50 cursor-pointer">
                    {t(scope === "session" ? "approval.developmentSession" : "approval.developmentProject")}
                  </button>
                )}</For>
              </Show>
              <Show when={isComputerRequest()}>
                <button
                  type="button"
                  class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)] hover:opacity-90 px-3 py-1 text-[12px] font-medium text-[var(--accent-primary)] disabled:opacity-50 transition-opacity cursor-pointer"
                  disabled={!!busy()}
                  title={t("approval.allowComputerContinuousScope")}
                  onClick={() => void enableComputerContinuous()}
                >
                  <Show
                    when={busy() !== "computer_auto"}
                    fallback={<LoaderCircle size={12} class="animate-spin" />}
                  >
                    <Zap size={12} />
                  </Show>
                  {computerAppName()
                    ? t("approval.allowComputerContinuousApp", { app: computerAppName() })
                    : t("approval.allowComputerContinuous")}
                </button>
              </Show>
              <Show
                when={
                  props.request.permission !== "hoxi_computer" &&
                  props.request.permission !== "hoxi_schedule" &&
                  props.request.permission !== "video_read" &&
                  !props.request.metadata?.desktopOnly &&
                  !grantUnavailable() && !dev() &&
                  !missingPatch() &&
                  (!patchReason() || sessionClasses().length > 0) &&
                  (isDoomLoop() ? isRunner() : sessionClasses().length > 0 || !isDestructive())
                }
              >
                <button
                  type="button"
                  class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)] hover:opacity-90 px-3 py-1 text-[12px] font-medium text-[var(--accent-primary)] disabled:opacity-50 transition-opacity cursor-pointer"
                  disabled={!!busy()}
                  title={
                    sessionClasses().length > 0
                      ? t("approval.sessionClassScope", {
                          classes: sessionClasses().map(grantClassLabel).join(t("approval.grantClassSeparator")),
                        })
                      : runnerScopeHint() || undefined
                  }
                  onClick={() =>
                    sessionClasses().length > 0 ? void grantSessionClass() : void reply("always")
                  }
                >
                  <Show
                    when={busy() !== "class" && busy() !== "always"}
                    fallback={<LoaderCircle size={12} class="animate-spin" />}
                  >
                    <Zap size={12} />
                  </Show>
                  {sessionClasses().length > 0 ? sessionClassLabel() : alwaysButtonLabel()}
                </button>
              </Show>
              <button
                type="button"
                class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--danger-border)] bg-[var(--danger-surface)] hover:opacity-90 px-3 py-1 text-[12px] font-medium text-[var(--danger-text)] disabled:opacity-50 transition-opacity cursor-pointer"
                disabled={!!busy()}
                onClick={() => setRejecting(true)}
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
            disabled={!!busy()}
            onClick={() => void reply("reject")}
          >
            <Show when={busy() !== "reject"} fallback={<LoaderCircle size={12} class="animate-spin" />}>
              <X size={12} />
            </Show>
            <span>{feedback().trim() ? t("approval.rejectWithFeedback") : t("approval.reject")}</span>
            <kbd class="hoxi-kbd">↵</kbd>
          </button>
          <button
            type="button"
            class="inline-flex items-center gap-1.5 rounded-lg px-2.5 py-1 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
            disabled={!!busy()}
            onClick={() => setRejecting(false)}
          >
            <span>{t("common.cancel")}</span>
            <kbd class="hoxi-kbd">Esc</kbd>
          </button>
        </Show>
      </div>
    </div>
  );
}
