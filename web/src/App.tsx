import { Show, Suspense, createEffect, createSignal, onCleanup, onMount } from "solid-js";
import { reconcile } from "solid-js/store";
import PaneErrorBoundary from "./components/layout/PaneErrorBoundary";
import ThreePaneShell from "./components/layout/ThreePaneShell";
import WindowControls from "./components/layout/WindowControls";
import { releaseHighlightCaches } from "./components/timeline/syntax-highlight";
import { hoxiAPI } from "./services/api";
import { connectEventStream } from "./services/sse";
import { watchNetworkStatus } from "./services/network";
import {
  applyBootstrapLaunchSurface,
  applySessionDiffEvent,
  applyPartDeltaBatch,
  applyManagedStatusSnapshot,
  applyStreamFrameBatch,
  bootstrapProjectSessions,
  desktopAuth,
  ensureOfficialProviderConnected,
  hasDesktopAccount,
  getActiveWorkWorkspaceDir,
  handleIncomingPermissionRequest,
  hasStoredSurfaceMode,
  hasWindowsWindowControls,
  markPermissionResolved,
  clearAutoFailoverPending,
  handleSessionErrorEvent,
  handleSessionRetryStatus,
  handleSessionUpsertedEvent,
  isActionableApprovalSession,
  isAutoFailoverPending,
  isRerouteAbortInFlight,
  isDismissedProjectPath,
  isFocusedSessionRetained,
  isInvalidProjectPath,
  isManagedSession,
  isScheduledTurnSession,
  isSessionBusy,
  isStaleCLIEvent,
  isStaleSessionTurnEvent,
  isTesterPortalMode,
  lastPromptDispatchedAt,
  loadAgents,
  loadApprovalPolicy,
  loadGitAttribution,
  loadMCPGuardStatus,
  loadProjects,
  isQuestionResolved,
  isRendererMemoryHigh,
  isReducedRendering,
  loadProviders,
  loadProviderTelemetry,
  refreshActiveConvoyPlans,
  refreshActiveSessionDelegations,
  refreshAuthStatus,
  syncProviderBreakers,
  loadSavedWorkspaces,
  normalizeFolderPath,
  recordSessionRetry,
  rememberQuestionReject,
  rememberQuestionReply,
  rememberQuestionRequest,
  removeSessionFromStore,
  removeSessionTurnByID,
  resolveDefaultProjectDir,
  resolveParentSessionID,
  resyncResidentTranscripts,
  scheduleRefreshWorktreeStatus,
  selectSession,
  setDefaultWorkspaceDir,
  setRememberedCodeSurface,
  setSessionPendingSteer,
  settleIdleSessionTurn,
  setWorkspace,
  surfaceOnboardingOpen,
  syncActiveProjectID,
  syncAutoArchiveDaysFromBackend,
  syncBrowserBackgroundScopeFromBackend,
  syncBrowserDefaultModeFromBackend,
  syncBrowserIdleMinutesFromBackend,
  syncKeepAwakeFromBackend,
  syncPendingPermissions,
  syncPendingQuestions,
  syncSessionStatuses,
  triggerDesktopNotification,
  trimSessionTranscripts,
  upsertMessageInfo,
  upsertMessagePart,
  watchRendererMemory,
  waitForSurfaceOnboarding,
  workspace,
  handleOrchestrationUpdatedEvent,
  handleDelegationUpdatedEvent,
  handleScheduleUpdatedEvent,
  loadSchedules,
  accountBenefits,
} from "./store/workspace";
import { isWorkSurface, surfaceExtension } from "./components/layout/surface-extension";
import { configureFileNavigation } from "./components/inspector/file-navigation";
import { t } from "./i18n";

export default function App() {
  if (
    surfaceExtension.enabled &&
    surfaceExtension.isExternalPortalActive?.() &&
    surfaceExtension.renderExternalPortal
  ) {
    return (
      <PaneErrorBoundary fullPage>
        <Suspense>{surfaceExtension.renderExternalPortal()}</Suspense>
      </PaneErrorBoundary>
    );
  }
  // An old link or a development SPA fallback must not enter desktop bootstrap.
  if (isTesterPortalMode()) {
    return <main>{t("tasks.portalInvalidTitle")}</main>;
  }
  return (
    <PaneErrorBoundary fullPage>
      <DesktopApp />
    </PaneErrorBoundary>
  );
}

function DesktopApp() {
  configureFileNavigation(surfaceExtension);
  const [memoryNoticeDismissed, setMemoryNoticeDismissed] = createSignal(false);
  createEffect(() => {
    if (isReducedRendering()) releaseHighlightCaches();
    if (!isRendererMemoryHigh()) setMemoryNoticeDismissed(false);
  });
  const [online, setOnline] = createSignal(typeof navigator === "undefined" || navigator.onLine);
  const [eventStreamStarted, setEventStreamStarted] = createSignal(false);
  const [bootSurfacePending, setBootSurfacePending] = createSignal(
    surfaceExtension.enabled && !hasStoredSurfaceMode()
  );
  let retryEventStream: (() => void) | undefined;

  // Auto-provision the official Hoxi channel once the account is signed in so
  // its models are always selectable in the model picker.
  createEffect(() => {
    if (hasDesktopAccount() && desktopAuth.isLoggedIn) {
      void ensureOfficialProviderConnected();
    }
  });

  onMount(() => {
    onCleanup(watchRendererMemory());
    let disconnectStream: (() => void) | undefined;
    // Track sessions whose most recent turn was dispatched locally right before
    // `session.status: idle` clears `lastPromptDispatchedAt`, so the subsequent
    // `session.idle` event still notifies manual follow-ups in `[Schedule]` sessions.
    const recentLocalTurnEnded = new Map<string, number>();
    const stopWatchingNetwork = watchNetworkStatus((isOnline) => {
      setOnline(isOnline);
      if (isOnline) retryEventStream?.();
    });
    const stopBenefits = accountBenefits?.start();
    const COLD_TRIM_INTERVAL_MS = 5 * 60_000;
    let lastColdTrimAt = Date.now();
    const startupColdTrimTimer = setTimeout(() => {
      lastColdTrimAt = Date.now();
      trimSessionTranscripts();
    }, 30_000);
    const watchdogTimer = setInterval(() => {
      // Managed sessions converge through the stream's global status snapshot,
      // so status polling is only needed for unadopted OpenCode sessions.
      const hasUnmanagedBusy = Object.entries(workspace.statusBySession).some(
        ([sid, s]) =>
          (s?.type === "busy" || s?.type === "retry") && !isManagedSession(sid)
      );
      const hasBusySession = Object.values(workspace.statusBySession).some(
        (s) => s?.type === "busy" || s?.type === "retry"
      );
      const now = Date.now();
      const coldTrimDue = now - lastColdTrimAt >= COLD_TRIM_INTERVAL_MS;
      if (hasBusySession || Object.keys(workspace.messagesBySession).length > 12 || coldTrimDue) {
        if (coldTrimDue) lastColdTrimAt = now;
        trimSessionTranscripts();
      }
      if (hasUnmanagedBusy) {
        void syncSessionStatuses();
      }
      // Approvals still need the REST fallback: an approval raised before the
      // stream connected (or while the user was elsewhere) is only visible there.
      if (hasBusySession || workspace.pendingPermissions.length > 0) {
        void syncPendingPermissions();
      }
      if (hasBusySession || workspace.pendingQuestions.length > 0) {
        void syncPendingQuestions();
      }
    }, 4000);

    onCleanup(() => {
      clearTimeout(startupColdTrimTimer);
      clearInterval(watchdogTimer);
      disconnectStream?.();
      stopWatchingNetwork();
      stopBenefits?.();
      recentLocalTurnEnded.clear();
    });

    void (async () => {
      try {
        const boot = await hoxiAPI.getBootstrap();
        if (typeof boot?.status?.keepAwakeEnabled === "boolean") {
          syncKeepAwakeFromBackend(boot.status.keepAwakeEnabled);
        }
        if (typeof boot?.browserIdleMinutes === "number") {
          syncBrowserIdleMinutesFromBackend(boot.browserIdleMinutes);
        }
        if (typeof boot?.browserDefaultMode === "string") {
          syncBrowserDefaultModeFromBackend(boot.browserDefaultMode);
        }
        if (typeof boot?.browserBackgroundScope === "string") {
          syncBrowserBackgroundScopeFromBackend(boot.browserBackgroundScope);
        }
        if (typeof boot?.autoArchiveDays === "number") {
          syncAutoArchiveDaysFromBackend(boot.autoArchiveDays);
        }
        const launchProfile = boot?.launchProfile;
        if (surfaceExtension.enabled && launchProfile) {
          surfaceExtension.applyBootstrapLaunchProfile?.(launchProfile);
        }
        const bootSurfaceOutcome = applyBootstrapLaunchSurface(launchProfile, {
          extensionEnabled: surfaceExtension.enabled,
          hasOnboarding: Boolean(surfaceExtension.renderOnboarding),
          defaultMode: surfaceExtension.defaultMode,
        });
        if (bootSurfaceOutcome === "needs-onboarding") {
          setBootSurfacePending(false);
          await waitForSurfaceOnboarding();
        }
        setBootSurfacePending(false);
        const fallbackWorkDir = boot.defaultWorkspaceDir
          ? normalizeFolderPath(boot.defaultWorkspaceDir)
          : "";
        setDefaultWorkspaceDir(fallbackWorkDir);
        const bootRoot = isInvalidProjectPath(boot.rootDir)
          ? ""
          : normalizeFolderPath(boot.rootDir);
        const startInWork = isWorkSurface() && Boolean(fallbackWorkDir);
        const initialWorkRoot = getActiveWorkWorkspaceDir() || fallbackWorkDir;
        const initialRoot = startInWork ? initialWorkRoot : bootRoot;
        setWorkspace({
          appVersion: boot.appVersion,
          rootDir: initialRoot,
          activeProjectID: null,
          wsBaseURL: boot.wsBaseURL,
        });

        const eagerBootRoot =
          initialRoot && !isDismissedProjectPath(initialRoot) ? initialRoot : "";
        const eagerSessionsPromise = eagerBootRoot
          ? bootstrapProjectSessions(eagerBootRoot, !startInWork).catch((err) => {
              console.warn("Initial session load retry pending:", err);
              return null;
            })
          : null;

        // Kick off non-blocking background loads while awaiting saved workspaces & projects
        const approvalReady = loadApprovalPolicy().catch((e) => {
          console.warn("Failed to load approval policy:", e);
        });
        void Promise.all([loadProviders(), hasDesktopAccount() ? refreshAuthStatus() : null, approvalReady])
          .then(() => hasDesktopAccount() ? ensureOfficialProviderConnected() : undefined)
          .catch(() => {});
        void loadProviderTelemetry();
        void syncProviderBreakers();
        void loadAgents();
        void loadGitAttribution();
        void loadSchedules().catch(() => {});
        void loadMCPGuardStatus().catch(() => {});
        if (surfaceExtension.enabled) {
          surfaceExtension.syncCollabTasks?.();
        }
        void syncPendingPermissions(eagerBootRoot || undefined);
        void syncPendingQuestions(eagerBootRoot || undefined);

        await Promise.all([loadSavedWorkspaces(), loadProjects()]);

        const resolvedCodeRoot = resolveDefaultProjectDir(bootRoot);
        if (resolvedCodeRoot) {
          setRememberedCodeSurface(resolvedCodeRoot, null);
        }
        const activeRoot = startInWork
          ? (getActiveWorkWorkspaceDir() || fallbackWorkDir)
          : resolvedCodeRoot;
        if (activeRoot && activeRoot !== workspace.rootDir) {
          setWorkspace("rootDir", activeRoot);
        }

        if (activeRoot) {
          const selectInitial = !startInWork;
          const projectID = await syncActiveProjectID(activeRoot);
          if (eagerSessionsPromise && activeRoot === eagerBootRoot) {
            await eagerSessionsPromise;
            if (workspace.sessions.length === 0) {
              await bootstrapProjectSessions(activeRoot, selectInitial, projectID);
            }
          } else {
            await bootstrapProjectSessions(activeRoot, selectInitial, projectID);
          }
        } else {
          setWorkspace("bootstrappingSessions", false);
        }
      } catch (err) {
        setBootSurfacePending(false);
        setWorkspace("bootstrappingSessions", false);
        console.error("Bootstrap error:", err);
      }

      // Events may have been missed while disconnected; pull authoritative state.
      let resyncing = false;
      let resyncRequested = false;
      const resyncFromServer = async () => {
        resyncRequested = true;
        if (resyncing) return;
        resyncing = true;
        try {
          while (resyncRequested) {
            resyncRequested = false;
            await Promise.allSettled([
              syncSessionStatuses(), syncPendingPermissions(), syncPendingQuestions(), resyncResidentTranscripts(),
              refreshActiveConvoyPlans(),
              refreshActiveSessionDelegations(),
              loadSchedules(),
              loadMCPGuardStatus(),
              surfaceExtension.enabled ? Promise.resolve(surfaceExtension.syncCollabTasks?.()) : Promise.resolve(),
              workspace.rootDir
                ? bootstrapProjectSessions(workspace.rootDir, false, workspace.activeProjectID)
                : Promise.resolve(),
            ]);
          }
        } finally { resyncing = false; }
      };
      const handlers: Parameters<typeof connectEventStream>[0] = {
        onConnectionChange: (connected) => {
          setWorkspace("connected", connected);
          if (connected) {
            if (hasDesktopAccount()) void refreshAuthStatus();
            void loadProviders();
            void loadProviderTelemetry();
            void syncProviderBreakers();
            resyncFromServer();
            if (
              workspace.rootDir &&
              workspace.sessions.length === 0 &&
              !workspace.bootstrappingSessions
            ) {
              void bootstrapProjectSessions(workspace.rootDir).catch(() => {});
            }
          }
        },
        onResync: resyncFromServer,
        onDeltaBatch: applyPartDeltaBatch,
        onFrameBatch: applyStreamFrameBatch,
        isFocusedSession: (sid) => {
          if (!workspace.activeSessionID || sid === workspace.activeSessionID) return true;
          const parentID = resolveParentSessionID(sid);
          if (parentID && parentID === workspace.activeSessionID) return true;
          return isFocusedSessionRetained(sid) || (Boolean(parentID) && isFocusedSessionRetained(parentID));
        },
        onEvent: (evt, directory) => {
          switch (evt.type) {
            case "message.updated":
              upsertMessageInfo(evt.properties.info);
              break;
            case "message.part.updated":
              upsertMessagePart(evt.properties.part);
              break;
            case "message.removed":
              removeSessionTurnByID(evt.properties.sessionID, evt.properties.messageID);
              break;
            case "session.steer.updated":
              setSessionPendingSteer(evt.properties.sessionID, evt.properties.messageIDs);
              break;
            case "session.updated":
            case "session.created":
              handleSessionUpsertedEvent(evt.properties.info, directory);
              break;
            case "session.deleted": {
              const delID = evt.properties.sessionID || evt.properties.info?.id;
              if (delID) {
                recentLocalTurnEnded.delete(delID);
                const wasActive = workspace.activeSessionID === delID;
                const nextCandidate = removeSessionFromStore(delID);
                if (wasActive) {
                  if (nextCandidate) {
                    void selectSession(nextCandidate.id);
                  } else {
                    setWorkspace("activeSessionID", null);
                  }
                }
              }
              break;
            }
            case "session.status": {
              const sid = evt.properties.sessionID;
              if (
                isStaleCLIEvent(sid, evt.properties.cliRequestId) ||
                isStaleSessionTurnEvent(sid, evt.properties.turnStartedAt) ||
                (evt.properties.status.type === "idle" && isAutoFailoverPending(sid)) ||
                (evt.properties.status.type === "retry" && isRerouteAbortInFlight(sid))
              ) {
                break;
              }
              if (
                evt.properties.status.type === "retry" &&
                handleSessionRetryStatus(sid, evt.properties.status)
              ) {
                break;
              }
              if (evt.properties.status.type === "busy" && !isRerouteAbortInFlight(sid)) {
                clearAutoFailoverPending(sid);
              }
              const previousStatus = workspace.statusBySession[sid]?.type;
              const wasBusy = previousStatus === "busy" || previousStatus === "retry";
              // Busy → busy can end compaction. Replace omitted fields, don't merge them.
              setWorkspace("statusBySession", sid, reconcile(evt.properties.status));
              setWorkspace("stalledSinceBySession", sid, 0);
              if (evt.properties.status.type === "busy") {
                if (lastPromptDispatchedAt(sid) === 0) {
                  recentLocalTurnEnded.delete(sid);
                }
                setWorkspace("unreadCompletedBySession", sid, false);
                setWorkspace("awaitingReplyBySession", sid, false);
              } else if (evt.properties.status.type === "idle") {
                if (lastPromptDispatchedAt(sid) > 0) {
                  recentLocalTurnEnded.set(sid, Date.now());
                  if (recentLocalTurnEnded.size > 256) {
                    const oldest = recentLocalTurnEnded.keys().next().value;
                    if (oldest !== undefined) recentLocalTurnEnded.delete(oldest);
                  }
                }
                setWorkspace("sessionFinishedAt", sid, Date.now());
                settleIdleSessionTurn(sid, {
                  wasBusy,
                  onSettled: () => accountBenefits?.afterTurn(sid),
                });
                trimSessionTranscripts();
                if (wasBusy) accountBenefits?.afterTurn(sid);
              } else if (evt.properties.status.type === "retry") {
                recordSessionRetry(
                  sid,
                  evt.properties.status.attempt,
                  evt.properties.status.message
                );
              }
              break;
            }
            case "session.idle": {
              const sid = evt.properties.sessionID;
              if (isStaleCLIEvent(sid, evt.properties.cliRequestId) || isAutoFailoverPending(sid) || isRerouteAbortInFlight(sid)) {
                break;
              }
              // Native runtimes send `session.status` idle right before this
              // event; that one may already have cleared `lastPromptDispatchedAt`
              // or dispatched the next queued prompt, whose busy state must not
              // be flipped back to idle.
              const localEndedAt = recentLocalTurnEnded.get(sid) ?? 0;
              recentLocalTurnEnded.delete(sid);
              const wasLocalDispatch =
                lastPromptDispatchedAt(sid) > 0 ||
                (localEndedAt > 0 && Date.now() - localEndedAt <= 15_000);
              const nextPromptRunning =
                isSessionBusy(sid) && Date.now() - lastPromptDispatchedAt(sid) <= 3500;
              if (!nextPromptRunning) {
                setWorkspace("statusBySession", sid, { type: "idle" });
                setWorkspace("stalledSinceBySession", sid, 0);
              }
              setWorkspace("sessionFinishedAt", sid, Date.now());
              accountBenefits?.afterTurn(sid);
              settleIdleSessionTurn(sid, {
                wasBusy: true,
                skipStateCleanup: nextPromptRunning,
                notifyCompletion: true,
                isScheduled: !wasLocalDispatch && isScheduledTurnSession(sid),
                onSettled: () => accountBenefits?.afterTurn(sid),
                onCompleteNotify: () =>
                  triggerDesktopNotification("Hoxi", t("timeline.turnCompleted"), {
                    sessionID: sid,
                    kind: "complete",
                  }),
              });
              break;
            }
            case "session.stall":
              setWorkspace(
                "stalledSinceBySession",
                evt.properties.sessionID,
                evt.properties.stalledSince || 0
              );
              if (evt.properties.stalledSince) {
                triggerDesktopNotification("Hoxi", t("timeline.stalledNotification"), { sessionID: evt.properties.sessionID, kind: "stall" });
              }
              break;
            case "session.diff":
              applySessionDiffEvent(evt.properties.sessionID, evt.properties.diff);
              if (evt.properties.sessionID === workspace.activeSessionID) {
                scheduleRefreshWorktreeStatus(evt.properties.sessionID, 600);
              }
              break;
            case "hoxi.schedule.updated":
              handleScheduleUpdatedEvent(evt.properties.scheduleID);
              break;
            case "hoxi.mcp.guard.updated":
              void loadMCPGuardStatus().catch(() => {});
              break;
            case "hoxi.intake.updated":
            case "hoxi.collab.updated":
              if (surfaceExtension.enabled) {
                surfaceExtension.onCollabUpdatedEvent?.(evt.properties.directory, evt.type);
              }
              break;
            case "hoxi.orchestration.updated":
              handleOrchestrationUpdatedEvent(evt.properties);
              if (
                evt.properties.mergedAt &&
                evt.properties.parentSessionID &&
                evt.properties.parentSessionID === workspace.activeSessionID
              ) {
                scheduleRefreshWorktreeStatus(evt.properties.parentSessionID, 200);
              }
              break;
            case "hoxi.delegation.updated":
              handleDelegationUpdatedEvent(evt.properties);
              break;
            case "permission.asked":
              handleIncomingPermissionRequest(evt.properties);
              break;
            case "permission.replied":
              markPermissionResolved(evt.properties.requestID);
              break;
            case "question.asked":
            case "question.v2.asked":
              if (
                !isActionableApprovalSession(evt.properties?.sessionID) ||
                isQuestionResolved(evt.properties?.id)
              ) {
                break;
              }
              rememberQuestionRequest(evt.properties);
              setWorkspace("pendingQuestions", (prev) =>
                prev.some((q) => q.id === evt.properties.id) ? prev : [...prev, evt.properties]
              );
              triggerDesktopNotification("Hoxi", t("approval.questionTitle"), { sessionID: evt.properties.sessionID, kind: "attention" });
              break;
            case "question.replied":
            case "question.v2.replied":
              rememberQuestionReply(
                evt.properties.requestID,
                evt.properties.sessionID,
                evt.properties.answers
              );
              setWorkspace("pendingQuestions", (prev) =>
                prev.filter((q) => q.id !== evt.properties.requestID)
              );
              break;
            case "question.rejected":
            case "question.v2.rejected":
              rememberQuestionReject(evt.properties.requestID, evt.properties.sessionID);
              setWorkspace("pendingQuestions", (prev) =>
                prev.filter((q) => q.id !== evt.properties.requestID)
              );
              break;
            case "hoxi.status.snapshot":
              if (Array.isArray(evt.properties.busy)) {
                applyManagedStatusSnapshot(
                  evt.properties.busy,
                  evt.properties.stalled ?? {},
                  evt.properties.pendingSteer,
                  evt.properties.compacting,
                  evt.properties.meta
                );
              }
              break;
            case "session.error":
              if (evt.properties.sessionID) {
                void handleSessionErrorEvent(evt.properties.sessionID, evt.properties.error, evt.properties.turnStartedAt);
              }
              console.error("session error:", evt.properties);
              break;
          }
        },
      };
      retryEventStream = () => {
        disconnectStream?.();
        disconnectStream = connectEventStream(handlers, undefined, workspace.wsBaseURL);
        setEventStreamStarted(true);
      };
      retryEventStream();
    })();
  });

  return (
    <>
      <Show when={!bootSurfacePending()}>
        <ThreePaneShell
          network={{
            online,
            connected: () => workspace.connected,
            streamStarted: eventStreamStarted,
            onRetry: () => retryEventStream?.(),
          }}
        />
      </Show>
      <Show when={isRendererMemoryHigh() && !memoryNoticeDismissed()}>
        <div role="status" class="pointer-events-none fixed top-12 inset-x-0 z-[150] flex justify-center px-4">
          <div class="flex max-w-xl items-center gap-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-4 py-2 text-sm text-[var(--text-primary)] shadow-md">
            {t("common.rendererMemoryHigh")}
            <button type="button" class="pointer-events-auto shrink-0 cursor-pointer text-[var(--accent-primary)]"
              onClick={() => setMemoryNoticeDismissed(true)}>{t("common.close")}</button>
          </div>
        </div>
      </Show>
      <Show when={surfaceOnboardingOpen()}>
        {surfaceExtension.renderOnboarding?.()}
        <Show when={hasWindowsWindowControls()}>
          <div class="fixed top-0 right-0 z-[160] h-[42px] flex items-stretch">
            <WindowControls showDivider={false} />
          </div>
        </Show>
      </Show>
    </>
  );
}
