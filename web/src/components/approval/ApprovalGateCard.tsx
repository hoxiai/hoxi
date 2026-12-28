// web/src/components/approval/ApprovalGateCard.tsx
import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import {
  AlertTriangle,
  Bot,
  Clock,
  Folder,
  FolderPlus,
  Info,
  Lock,
  ShieldAlert,
  Terminal,
} from "lucide-solid";
import type { PermissionRequest } from "../../services/sse-types";
import {
  approvalRequestDirectory,
  approvalReasonLabel,
  approveComputerContinuousInput,
  approveDevelopmentGrant,
  developmentGrantOffer,
  errorMessageOf,
  findCachedSessionByID,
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
  openEditWorkspaceModal,
  replyPermissionRequest,
  resolveRootSessionID,
  resolveSubagentTitle,
  sessionGrantRefusal,
  workspace,
  workspaceDirGrantName,
  type PermissionReplyMode,
} from "../../store/workspace";
import { t } from "../../i18n";
import { confirmAction } from "../settings/confirm-dialog";
import { ApprovalCardActions, type ApprovalBusyState } from "./ApprovalCardActions";
import {
  ApprovalDiffList,
  ApprovalMCPGuardPreview,
  ApprovalPatchPreview,
  ApprovalRuleAccordion,
  ApprovalTargetFileList,
  PathWithSlashBreaks,
  formatApprovalCountdown,
} from "./ApprovalCardPreviews";
import {
  approvalToolBadgeLabel,
  deriveHierarchicalRules,
  extraBackendApprovalCategories,
  extractPermissionDiffs,
  isPersistableRule,
  mcpDoomLoopPreview,
  rulesForReply,
} from "./approval-helpers";

/**
 * Supports command preview, multi-file PermissionDiff cards, hierarchical rule
 * toggles, contextual cwd/subagent display, and Reject-with-Feedback steering.
 */
export default function ApprovalGateCard(props: {
  request: PermissionRequest;
  embedded?: boolean;
}) {
  const [busy, setBusy] = createSignal<ApprovalBusyState>(null);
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
  const patchReason = () =>
    isRunnerPermissionID(props.request.id) && props.request.metadata?.tool === "apply_patch"
      ? props.request.metadata.nativePatchReason
      : undefined;
  const patchBody = (): string => {
    const text = props.request.metadata?.args?.patch;
    return typeof text === "string" && text.trim() ? text : "";
  };
  const missingPatch = () => Boolean(patchReason()) && (!patchBody() || !props.request.patterns?.length);
  const patchFilepath = () =>
    typeof props.request.metadata?.filepath === "string"
      ? props.request.metadata.filepath.trim()
      : "";
  const isFilePatternList = () =>
    Boolean(patchReason()) ||
    props.request.permission === "edit" ||
    props.request.permission === "write";
  const patchFilepathInPatterns = () => {
    const fp = patchFilepath();
    return Boolean(fp) && (props.request.patterns ?? []).includes(fp);
  };
  const highlightedPatchFile = () => {
    const reason = patchReason();
    if (!reason || reason === "patch_external" || reason === "patch_remove") return undefined;
    return patchFilepath() || undefined;
  };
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
  const rules = createMemo(() => (patchReason() ? [] : deriveHierarchicalRules(props.request, command())));
  const isDestructive = createMemo(() => isDestructivePermissionRequest(props.request));
  const isRunner = createMemo(() => isRunnerPermissionID(props.request.id));
  const isDoomLoop = () => props.request.permission === "doom_loop";
  const isMCPGuard = () => props.request.permission === "hoxi_mcp_guard";
  const isProductionSSH = () => props.request.metadata?.productionSSH === true;
  const isExplicitAskOnceOnly = () =>
    props.request.metadata?.explicitAskOnceOnly === true ||
    (props.request.metadata?.explicitAsk === true && props.request.permission === "bash");
  const isDesktopOnly = () => props.request.metadata?.desktopOnly === true;
  // Presentation only: this request is still high-risk for approval policy.
  const showHighRisk = () => (isDestructive() || isProductionSSH()) && !isDoomLoop();
  const mcpLoop = createMemo(() => mcpDoomLoopPreview(props.request));
  const sessionWorktree = createMemo(() => {
    const metaWt =
      typeof props.request.metadata?.worktree === "string"
        ? props.request.metadata.worktree.trim()
        : "";
    if (metaWt) return metaWt;
    return approvalRequestDirectory(props.request) || workspace.rootDir || "";
  });
  const contextCwd = createMemo(() => {
    const rawCwd =
      typeof props.request.metadata?.cwd === "string" ? props.request.metadata.cwd.trim() : "";
    return rawCwd || approvalRequestDirectory(props.request) || "";
  });
  const subagentLabel = createMemo(() => {
    const subID =
      (typeof props.request.subagentSessionID === "string" && props.request.subagentSessionID.trim()) ||
      (typeof props.request.metadata?.subagentSessionID === "string" &&
        props.request.metadata.subagentSessionID.trim()) ||
      "";
    if (!subID) return "";
    const rootID = resolveRootSessionID(props.request.sessionID) || props.request.sessionID;
    const rootSession = findCachedSessionByID(rootID);
    const subSession = findCachedSessionByID(subID);
    return resolveSubagentTitle(rootID, subID, subSession?.title, rootSession?.title).label || "";
  });
  const approvalReason = createMemo(() =>
    explainPermissionRequest(props.request, { worktree: sessionWorktree() })
  );
  const reasonBannerSeverity = createMemo<"danger" | "warn" | "info">(() => {
    const reason = patchReason();
    if (reason === "patch_secret" || reason === "patch_protected" || reason === "patch_remove") {
      return "danger";
    }
    if (reason === "patch_external") return "warn";
    return approvalReason().severity;
  });
  const oneTimePathScope = createMemo(() => props.request.metadata?.hoxiApprovalOnceReason === "path_scope");
  const sessionClasses = createMemo(() => grantableClasses(props.request));
  const dev = createMemo(() => developmentGrantOffer(props.request));
  const approvalReasonText = createMemo(() => {
    if (props.request.permission === "hoxi_music" || props.request.permission === "hoxi_sound") {
      return t("approval.audioGenerationOnce");
    }
    if (props.request.permission === "video_read") return t("timeline.videoReadApproval");
    if (isMCPGuard()) {
      const m = props.request.metadata ?? {};
      const srv = typeof m.mcpGuardServer === "string" && m.mcpGuardServer.trim() ? m.mcpGuardServer.trim() : props.request.patterns?.[0] || "MCP";
      return t("approval.reasonMcpGuardSummary", { server: srv, changed: Number(m.mcpGuardChangedCount) || 0, added: Number(m.mcpGuardAddedCount) || 0 });
    }
    if (oneTimePathScope()) return t("approval.reasonPathScope");
    switch (patchReason()) {
      case "patch_external":
        if (externalEditScope() === "isolated_workspace_folder") {
          return sessionClasses().some(isWorkspaceDirGrantClass)
            ? t("approval.patchOutsideWorktreeWorkspaceFolder")
            : t("approval.reasonExternalWorkspaceFolderEdit");
        }
        return props.request.metadata.patchWorkspace === "isolated"
          ? t("approval.patchOutsideWorktree")
          : t("approval.patchOutsideWorkspace");
      case "patch_secret":
        return t("approval.reasonSecretRead");
      case "patch_protected":
        return t("approval.reasonProtectedPath");
      case "patch_remove":
        return t("approval.patchRemovesFile");
      case "patch_policy":
        return t("approval.reasonModePolicy");
    }
    const info = approvalReason();
    const extraBackend = isRunner()
      ? approvalReasonLabel(
          extraBackendApprovalCategories(info.code, props.request.metadata?.hoxiApprovalReason)
        )
      : "";
    const base = approvalReasonLabel(info.code) || t("approval.reasonModePolicy");
    const detail = info.detail
      ? t("approval.reasonWithDetail", { reason: base, detail: info.detail })
      : base;
    if (!extraBackend || extraBackend === base) return detail;
    return info.severity === "danger" ? `${detail} · ${extraBackend}` : extraBackend;
  });
  const sessionClassLabel = createMemo(() => {
    const classes = sessionClasses();
    if (classes.length === 0) return t("approval.allowSessionClass");
    if (classes.every(isFileGrantClass)) {
      return classes.length > 1
        ? t("approval.allowSessionFiles", { count: classes.length })
        : t("approval.allowSessionFile");
    }
    if (classes.every(isWorkspaceDirGrantClass)) {
      return classes.length > 1
        ? t("approval.allowSessionWorkspaceDirs", { count: classes.length })
        : t("approval.allowSessionWorkspaceDir", { name: workspaceDirGrantName(classes[0]) });
    }
    if (classes.every(isSSHGrantClass)) return t("approval.allowSessionSSH");
    if (classes.length === 1 && classes[0] === "inline-script") {
      return t("approval.allowSessionInlineScript");
    }
    return t("approval.allowSessionClass");
  });
  // The gate keeps no session grant for an opaque command, production SSH,
  // explicit once-only ask rules, or an ungrantable external edit.
  const externalEditOnceOnly = createMemo(
    () => !patchReason() && Boolean(externalEditScope()) && sessionClasses().length === 0
  );
  const grantUnavailable = createMemo(
    () =>
      oneTimePathScope() ||
      isProductionSSH() ||
      isExplicitAskOnceOnly() ||
      externalEditOnceOnly() ||
      (sessionClasses().length === 0 && sessionGrantRefusal(props.request) === "opaque")
  );
  const grantUnavailableHint = createMemo(() => {
    if (oneTimePathScope()) return t("approval.sessionGrantUnavailablePathScope");
    if (isProductionSSH()) return t("approval.sessionGrantUnavailableProductionSSH");
    if (isExplicitAskOnceOnly()) return t("approval.sessionGrantUnavailableExplicitRule");
    const perm = props.request.permission;
    if (sessionClasses().length > 0 || perm === "doom_loop" || perm === "hoxi_computer") return "";
    if (externalEditOnceOnly()) return t("approval.sessionGrantUnavailableExternalEdit");
    if (isDestructive() || patchReason() || perm === "hoxi_schedule") {
      return t("approval.sessionGrantUnavailableRisk");
    }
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
    const req = props.request;
    const id = req.id;
    const offer = dev();
    setBusy("class");
    setError(null);
    try {
      if (scope && offer) {
        if (
          scope === "project" &&
          !(await confirmAction(
            t("approval.developmentConfirm", {
              directory: offer.directory,
              tool: offer.executable,
              action: offer.action,
              scope: t("approval.developmentScope"),
              risk: t("approval.developmentRisk"),
            }),
            { danger: true }
          ))
        ) {
          return;
        }
        if (props.request.id !== id || offer.id !== dev()?.id) return;
        await approveDevelopmentGrant(req, scope);
      } else if (!scope) {
        await replyPermissionRequest(req, "once", { grantClass: true });
      }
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
   * Picking a rule settles the pending request immediately. Deny rules persist
   * globally (except bare `*`); allow rules only persist when exact, while
   * wildcard allow rules stay session-scoped through `reply: "always"`.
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

  const toolBadge = createMemo(() => approvalToolBadgeLabel(props.request));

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
        class={`flex items-center gap-1.5 px-3.5 py-2 border-b shrink-0 ${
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
          {isDoomLoop()
            ? t("approval.doomLoopBadge")
            : showHighRisk()
              ? t("approval.highRiskBadge")
              : t("approval.title")}
        </span>
        <span
          class={`whitespace-nowrap shrink-0 rounded-md px-1.5 py-0.5 font-mono text-[10.5px] ${
            props.embedded
              ? "bg-[var(--bg-inset)] text-[var(--text-secondary)]"
              : "bg-[var(--bg-panel)]/75 text-[var(--text-secondary)]"
          }`}
        >
          {toolBadge()}
        </span>
        <Show when={isProductionSSH()}>
          <span class="whitespace-nowrap shrink-0 rounded-md border border-[var(--danger-border)] bg-[var(--danger-surface)] px-1.5 py-0.5 text-[10.5px] font-medium text-[var(--danger-text)]">
            {t("approval.productionSSHBadge")}
          </span>
        </Show>
        <Show when={isDesktopOnly() && !isComputerRequest()}>
          <span class="whitespace-nowrap shrink-0 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-panel)]/75 px-1.5 py-0.5 text-[10.5px] text-[var(--text-muted)]">
            {t("approval.desktopOnlyBadge")}
          </span>
        </Show>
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
              {formatApprovalCountdown(remainingSeconds() ?? 0)}
            </span>
          </Show>
        </div>
      </div>

      <div
        class={`px-3.5 py-2.5 space-y-2 ${
          props.embedded ? "flex-1 min-h-0 overflow-y-auto" : "max-h-[300px] overflow-y-auto"
        }`}
      >
        <Show when={!props.embedded && (contextCwd() || subagentLabel())}>
          <div class="flex items-center gap-2 text-[11px] text-[var(--text-muted)] min-w-0">
            <Show when={contextCwd()}>
              <span
                class="inline-flex items-center gap-1 min-w-0 truncate font-mono"
                title={`${t("approval.cwdLabel")}: ${contextCwd()}`}
              >
                <Folder size={11} class="shrink-0 opacity-75" />
                <span class="truncate">{contextCwd()}</span>
              </span>
            </Show>
            <Show when={subagentLabel()}>
              <span
                class="inline-flex items-center gap-1 rounded-md bg-[var(--accent-surface)] px-1.5 py-0.5 text-[10.5px] font-medium text-[var(--accent-primary)] shrink-0 max-w-[140px]"
                title={subagentLabel()}
              >
                <Bot size={10.5} class="shrink-0" />
                <span class="truncate">{subagentLabel()}</span>
              </span>
            </Show>
          </div>
        </Show>

        <Show when={!isDoomLoop()}>
          <div
            class={`rounded-lg border px-2.5 py-2 text-[11.5px] leading-relaxed ${
              reasonBannerSeverity() === "danger"
                ? "border-[var(--danger-border)]/60 bg-[var(--danger-surface)]/55 text-[var(--danger-text)]"
                : reasonBannerSeverity() === "warn"
                  ? "border-[var(--warn-border)]/65 bg-[var(--warn-surface)]/75 text-[var(--warn-text)]"
                  : "border-[var(--border-subtle)] bg-[var(--bg-inset)]/70 text-[var(--text-secondary)]"
            }`}
          >
            <div class="flex items-start gap-1.5">
              <Info size={12.5} class="mt-0.5 shrink-0 opacity-80" />
              <div class="min-w-0 flex-1 space-y-1.5">
                <p class="min-w-0">
                  <span class="font-semibold">{t("approval.reasonPrefix")}</span>
                  {approvalReasonText()}
                </p>
                <Show
                  when={
                    patchReason() &&
                    patchReason() !== "patch_remove" &&
                    props.request.metadata.patchRemoves === true
                  }
                >
                  <div class="inline-flex items-center gap-1 rounded-md border border-[var(--danger-border)]/70 bg-[var(--danger-surface)]/80 px-1.5 py-0.5 text-[11px] font-medium text-[var(--danger-text)]">
                    <AlertTriangle size={11} class="shrink-0" />
                    <span>{t("approval.patchRemovesFile")}</span>
                  </div>
                </Show>
                <Show when={patchReason() && patchFilepath() && !patchFilepathInPatterns()}>
                  <div class="rounded-md bg-[var(--bg-panel)]/75 px-2 py-1 font-mono text-[11px] leading-snug text-[var(--text-primary)] selectable-text">
                    <PathWithSlashBreaks path={patchFilepath()} />
                  </div>
                </Show>
              </div>
            </div>
            <Show when={patchWorkspace()}>
              {(project) => (
                <div class="mt-1.5 flex items-center border-t border-current/10 pt-1.5">
                  <button
                    type="button"
                    class="inline-flex items-center gap-1.5 rounded-md border border-[var(--border-strong)] bg-[var(--bg-panel)] px-2 py-0.5 text-[11px] font-medium text-[var(--accent-primary)] shadow-[0_1px_1px_rgba(15,23,42,0.03)] hover:bg-[var(--accent-surface)] hover:border-[var(--accent-border)] transition-colors cursor-pointer"
                    onClick={() => openEditWorkspaceModal(project())}
                  >
                    <FolderPlus size={12} class="shrink-0" />
                    <span>{t("approval.managePatchFolders")}</span>
                  </button>
                </div>
              )}
            </Show>
          </div>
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
                !isMCPGuard() &&
                !(props.request.permission === "hoxi_computer" && toolArgsText())
              }
            >
              <Show
                when={isFilePatternList()}
                fallback={
                  <div class="space-y-1">
                    <For each={props.request.patterns}>
                      {(pattern) => (
                        <pre class="overflow-auto rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-code)] px-2.5 py-1.5 font-mono text-[11.5px] leading-relaxed text-[var(--text-primary)] selectable-text whitespace-pre-wrap break-all">
                          {pattern}
                        </pre>
                      )}
                    </For>
                  </div>
                }
              >
                <ApprovalTargetFileList
                  paths={props.request.patterns ?? []}
                  highlightedPath={highlightedPatchFile()}
                  highlightTone={reasonBannerSeverity() === "danger" ? "danger" : "warn"}
                />
              </Show>
            </Show>
          }
        >
          <div
            class="flex items-start gap-2 rounded-lg bg-[var(--bg-code)] px-3 py-2 font-mono text-[var(--text-primary)]"
            style={{ "font-size": "var(--app-code-text-size)" }}
          >
            <Terminal size={13} class="mt-0.5 text-[var(--accent-primary)] shrink-0" />
            <pre class="max-h-[240px] flex-1 min-w-0 overflow-auto whitespace-pre-wrap break-all selectable-text">
              {command()}
            </pre>
          </div>
        </Show>

        <Show when={patchReason()}>
          <ApprovalPatchPreview patchBody={patchBody()} missingPatch={missingPatch()} />
        </Show>
        <Show when={mcpLoop()} keyed>
          {({ targeted, hasCursor }) => (
            <div class="text-[11.5px] text-[var(--text-secondary)] break-words">
              {targeted ? t("approval.doomLoopMcpTargeted") : t("approval.doomLoopMcpAllServers")}
              <Show when={hasCursor}>
                <div>{t("approval.doomLoopMcpHasCursor")}</div>
              </Show>
            </div>
          )}
        </Show>
        <Show when={isMCPGuard()}>
          <ApprovalMCPGuardPreview request={props.request} />
        </Show>
        <Show when={!isDoomLoop() && !isMCPGuard() && !patchReason() && toolArgsText()}>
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

        <ApprovalDiffList diffs={diffs()} />

        <Show when={rules().length > 0 && !isRunnerPermissionID(props.request.id)}>
          <ApprovalRuleAccordion
            rules={rules()}
            expanded={rulesExpanded()}
            onToggleExpand={() => setRulesExpanded((v) => !v)}
            selectedRules={selectedRules()}
            allowRuleEnabled={!isDestructive() && !grantUnavailable()}
            disabled={!!busy()}
            onPickRule={applyRuleDecision}
          />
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

        <Show when={dev()}>
          {(offer) => (
            <div class="space-y-1 break-all rounded-lg bg-[var(--bg-inset)] px-3 py-2 text-[11.5px] text-[var(--text-secondary)]">
              <code>
                {offer().directory}/{offer().executable} · {offer().action}
              </code>
              <p>{t("approval.developmentScope")}</p>
              <p class="text-[var(--warn-text)]">{t("approval.developmentRisk")}</p>
            </div>
          )}
        </Show>
        <Show when={!dev() && grantUnavailableHint()}>
          <div class="flex items-start gap-1.5 pt-0.5 text-[11px] leading-relaxed text-[var(--text-muted)]">
            <Lock size={11} class="mt-0.5 shrink-0 opacity-70" />
            <span>{grantUnavailableHint()}</span>
          </div>
        </Show>

        <Show when={error()}>
          <div class="text-[11px] text-[var(--danger-text)] font-mono">{error()}</div>
        </Show>
      </div>

      <ApprovalCardActions
        embedded={props.embedded}
        showHighRisk={showHighRisk()}
        busy={busy()}
        rejecting={rejecting()}
        feedback={feedback()}
        missingPatch={missingPatch()}
        remainingSeconds={remainingSeconds()}
        devOffer={dev()}
        isComputerRequest={isComputerRequest()}
        computerAppName={computerAppName()}
        showSessionGrantButton={
          props.request.permission !== "hoxi_computer" &&
          props.request.permission !== "hoxi_schedule" &&
          props.request.permission !== "hoxi_mcp_guard" &&
          props.request.permission !== "video_read" &&
          !isDesktopOnly() &&
          !grantUnavailable() &&
          !dev() &&
          !missingPatch() &&
          (!patchReason() || sessionClasses().length > 0) &&
          (isDoomLoop() ? isRunner() : sessionClasses().length > 0 || !isDestructive())
        }
        sessionClasses={sessionClasses()}
        sessionClassLabel={sessionClassLabel()}
        alwaysButtonLabel={alwaysButtonLabel()}
        onceButtonLabel={isMCPGuard() ? t("approval.acceptMcpChangesAndContinue") : undefined}
        alwaysTitle={
          sessionClasses().length > 0
            ? t("approval.sessionClassScope", {
                classes: sessionClasses()
                  .map(grantClassLabel)
                  .join(t("approval.grantClassSeparator")),
              })
            : runnerScopeHint() || undefined
        }
        onReply={(mode) => void reply(mode)}
        onGrantClass={(scope) => void grantSessionClass(scope)}
        onEnableComputerContinuous={() => void enableComputerContinuous()}
        onStartReject={() => setRejecting(true)}
        onCancelReject={() => setRejecting(false)}
      />
    </div>
  );
}
