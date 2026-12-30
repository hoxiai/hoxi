// web/src/store/deep-link.ts
// Session deep links (hoxi:// URLs, CLI focus requests, location hash).
// Owns the pending-link lifecycle: immediate focus when the session is loaded,
// a workspace switch when the intent names another project, and expiry so an
// unresolved link can never fire later after an unrelated project change.
import { createEffect, createRoot, createSignal, onCleanup, untrack } from "solid-js";
import { hoxiAPI, type DesktopIntent } from "../services/api";
import { fillDesktopComposer, onDesktopIntent } from "../services/desktop-events";
import { saveLayoutPrefs, setLeftNavOpen, surfaceMode, type SurfaceMode } from "./layout";
import {
  approvalRequestDirectory,
  isActionableApprovalSession,
  resolveApprovalRequestSurface,
} from "./approval-mode";
import { cancelPendingDelegationComposerFill } from "./delegations";
import { indexedSession } from "./session-index";
import { ensureFullSessionHistory } from "./session-history";
import { isSessionArchived, isSessionBusy, sessionDirectory } from "./session-query";
import { startNewThreadDraft } from "./session-sandbox";
import {
  closeHandoffModal,
  closeSettingsModal,
  fetchSystemRuntimeInfo,
  openHandoffModal,
  openSettingsModal,
} from "./settings";
import { resolveRootSessionID } from "./subagent-sessions";
import {
  companionState,
  pokeCompanion,
  setCompanionCornerDock,
  setCompanionMinimized,
} from "./companion";
import { setWorkspace, workspace } from "./workspace-state";
import {
  findWorkspaceProfileByDir,
  findWorkspaceProfileById,
  getActiveWorkWorkspaceDir,
  getRememberedCodeSurface,
  isWorkSurfacePath,
  normalizeFolderPath,
  resolveDefaultProjectDir,
  workspacePrimaryFolder,
} from "./workspace-folders";
import {
  activateSurfaceMode,
  selectInitialProjectSession,
  setSidebarProjectMode,
  switchWorkspace,
} from "./workspace-projects";
import { closeWorkspaceModal } from "./workspace-profiles";
import { selectSession } from "./workspace-sessions";
import { openFileInInspector, openURLInInspector } from "./inspector";
import { t } from "../i18n";

const [appLinkConfirmation, setAppLinkConfirmation] = createSignal<{ message: string; root: string | null; expiresAt: number; accept: () => void }>();
export { appLinkConfirmation };
export function resolveAppLinkConfirmation(approve: boolean): void {
  const current = appLinkConfirmation();
  setAppLinkConfirmation(undefined);
  if (approve && current && current.root === workspace.rootDir && Date.now() < current.expiresAt) current.accept();
}
function confirmAppLink(message: string, accept: () => void) {
  setAppLinkConfirmation({ message, root: workspace.rootDir, expiresAt: Date.now() + DEEP_LINK_TTL_MS, accept });
}

export interface SessionDeepLink {
  sessionID: string;
  messageID?: string;
  directory?: string;
  surface?: SurfaceMode;
}

interface PendingDeepLink {
  link: SessionDeepLink;
  /** Project root the link is bound to; empty until the first root is known. */
  rootDir: string;
  /** In-flight destination; empty when the surface has to pick its default root. */
  switchingTo?: string;
  expiresAt: number;
}

export const DEEP_LINK_TTL_MS = 15_000;
const FOCUS_MESSAGE_DELAY_MS = 350;

const [pending, setPending] = createSignal<PendingDeepLink | null>(null);
const [pendingFocusDirectory, setPendingFocusDirectory] = createSignal<{
  directory: string;
  expiresAt: number;
} | null>(null);
let expiryTimer: ReturnType<typeof setTimeout> | undefined;
let focusTimer: ReturnType<typeof setTimeout> | undefined;
let focusGeneration = 0;
let focusTarget: { sessionID: string; rootDir: string } | undefined;

/** The link still waiting for its session; null once focused, dropped or expired. */
export function pendingDeepLink(): SessionDeepLink | null {
  return pending()?.link ?? null;
}

function clearExpiryTimer() {
  if (expiryTimer !== undefined) clearTimeout(expiryTimer);
  expiryTimer = undefined;
}

function clearFocusTimer() {
  focusGeneration++;
  focusTarget = undefined;
  if (focusTimer !== undefined) clearTimeout(focusTimer);
  focusTimer = undefined;
}

export function clearPendingDeepLink(): void {
  clearExpiryTimer();
  clearFocusTimer();
  setPending(null);
  setPendingFocusDirectory(null);
}

// Worktree sessions and secondary folders resolve to their owning project root.
function projectRootForDirectory(directory?: string): string {
  const cleaned = normalizeFolderPath(directory);
  if (!cleaned) return "";
  const worktreeIdx = cleaned.indexOf("/.hoxi/worktrees/");
  const base = worktreeIdx > 0 ? cleaned.slice(0, worktreeIdx) : cleaned;
  const profile = findWorkspaceProfileByDir(base);
  return normalizeFolderPath(profile ? workspacePrimaryFolder(profile) : base) || base;
}

function explicitDirForSession(sid?: string | null): string | undefined {
  if (!sid) return undefined;
  return (
    normalizeFolderPath(
      workspace.worktreeBySession[sid]?.directory ||
        workspace.sessions.find((s) => s.id === sid)?.directory ||
        workspace.sessionIndex[sid]?.directory
    ) || undefined
  );
}

function findPendingApprovalForSession(sessionID: string) {
  const rootID = resolveRootSessionID(sessionID) || sessionID;
  const matches = (sid?: string, subID?: string) => {
    const clean = sid?.trim();
    if (!clean) return false;
    if (clean === sessionID || clean === rootID) return true;
    if (subID && (subID === sessionID || subID === rootID)) return true;
    return (resolveRootSessionID(clean) || clean) === rootID;
  };
  const perm = workspace.pendingPermissions.find((p) =>
    matches(p?.sessionID, p?.subagentSessionID || p?.metadata?.subagentSessionID)
  );
  if (perm) return perm;
  return workspace.pendingQuestions.find((q) => matches(q?.sessionID, q?.subagentSessionID));
}

function resolveDeepLinkScope(link: SessionDeepLink): { targetRoot: string; targetSurface?: SurfaceMode } {
  const sid = link.sessionID.trim();
  const rootID = resolveRootSessionID(sid) || sid;
  const pendingReq = findPendingApprovalForSession(sid);
  const liveSession = workspace.sessions.find((s) => s.id === sid || s.id === rootID);
  const indexed = indexedSession(sid) || indexedSession(rootID);

  const projectDir = (() => {
    const pid = (liveSession?.projectID || indexed?.projectID || "").trim();
    if (!pid) return undefined;
    const profile = findWorkspaceProfileById(pid);
    return normalizeFolderPath(profile ? workspacePrimaryFolder(profile) : "") || undefined;
  })();

  const explicitDir =
    normalizeFolderPath(link.directory) ||
    explicitDirForSession(sid) ||
    explicitDirForSession(rootID) ||
    projectDir ||
    approvalRequestDirectory(pendingReq) ||
    undefined;

  let targetSurface: SurfaceMode | undefined =
    link.surface === "work" || link.surface === "code" ? link.surface : undefined;
  if (!targetSurface && (liveSession?.surface === "work" || liveSession?.surface === "code")) {
    targetSurface = liveSession.surface;
  }
  if (!targetSurface && (indexed?.surface === "work" || indexed?.surface === "code")) {
    targetSurface = indexed.surface;
  }
  if (!targetSurface && pendingReq) {
    const pendingExplicit =
      pendingReq.surface === "work" || pendingReq.surface === "code"
        ? pendingReq.surface
        : "metadata" in pendingReq &&
            (pendingReq.metadata?.surface === "work" || pendingReq.metadata?.surface === "code")
          ? (pendingReq.metadata.surface as SurfaceMode)
          : undefined;
    if (pendingExplicit) {
      targetSurface = pendingExplicit;
    } else if (approvalRequestDirectory(pendingReq)) {
      targetSurface = resolveApprovalRequestSurface(pendingReq);
    }
  }
  if (!targetSurface && explicitDir) {
    targetSurface = isWorkSurfacePath(explicitDir) ? "work" : "code";
  }

  let targetRoot = projectRootForDirectory(explicitDir);
  if (!targetRoot && targetSurface === "work") {
    targetRoot = normalizeFolderPath(getActiveWorkWorkspaceDir());
  } else if (!targetRoot && targetSurface === "code" && surfaceMode() === "work") {
    targetRoot = normalizeFolderPath(
      getRememberedCodeSurface().rootDir || resolveDefaultProjectDir("")
    );
  }
  return { targetRoot, targetSurface };
}

function focusSessionLink(link: SessionDeepLink) {
  clearFocusTimer();
  const generation = focusGeneration;
  const rootDir = normalizeFolderPath(workspace.rootDir);
  const directory = normalizeFolderPath(sessionDirectory(link.sessionID));
  focusTarget = { sessionID: link.sessionID, rootDir };
  const isCurrent = () => generation === focusGeneration && workspace.activeSessionID === link.sessionID &&
    normalizeFolderPath(workspace.rootDir) === rootDir && normalizeFolderPath(sessionDirectory(link.sessionID)) === directory;
  void selectSession(link.sessionID).then(async () => {
    if (!link.messageID || typeof window === "undefined" || !isCurrent()) return;
    // A forwarded message can predate the most recent page after a restart.
    if (!workspace.messagesBySession[link.sessionID]?.some(turn => turn.info.id === link.messageID)) {
      await ensureFullSessionHistory(link.sessionID).catch(() => {});
      if (!isCurrent()) return;
    }
    focusTimer = setTimeout(() => {
      focusTimer = undefined;
      if (!isCurrent()) return;
      focusTarget = undefined;
      window.dispatchEvent(new CustomEvent("hoxi:focus-message", { detail: { sessionID: link.sessionID, messageID: link.messageID } }));
    }, FOCUS_MESSAGE_DELAY_MS);
  });
}

/** Parses `#session=<id>&message=<id>` location hashes. */
export function parseSessionHashLink(hash: string): SessionDeepLink | null {
  const raw = hash.replace(/^#/, "");
  if (!raw) return null;
  const params = new URLSearchParams(raw);
  const sessionID = params.get("session");
  if (!sessionID) return null;
  return { sessionID, messageID: params.get("message") ?? undefined };
}

/**
 * Navigates to a session link. A loaded session is focused immediately; an
 * unknown one waits for bootstrap, switches to the intent's project when a
 * directory is known, and is dropped on project change or after `ttlMs`.
 */
export function openSessionDeepLink(
  link: SessionDeepLink | null | undefined,
  options: { ttlMs?: number } = {}
): void {
  const sessionID = link?.sessionID?.trim();
  if (!link || !sessionID) return;
  cancelPendingDelegationComposerFill(sessionID);
  clearPendingDeepLink();
  const ttlMs = options.ttlMs ?? DEEP_LINK_TTL_MS;
  const entry: PendingDeepLink = {
    link: { ...link, sessionID },
    rootDir: normalizeFolderPath(workspace.rootDir),
    expiresAt: Date.now() + ttlMs,
  };
  setPending(entry);
  expiryTimer = setTimeout(() => {
    expiryTimer = undefined;
    if (pending() === entry) {
      setPending(null);
      cancelPendingDelegationComposerFill();
    }
  }, Math.max(0, ttlMs));
  resolvePendingDeepLink();
}

/** Re-evaluates the pending link against the current store; reactive-safe. */
export function resolvePendingDeepLink(): void {
  const entry = pending();
  if (!entry) return;
  resolvePendingDeepLinkWithScope(entry, resolveDeepLinkScope(entry.link));
}

function resolvePendingDeepLinkWithScope(
  entry: PendingDeepLink,
  { targetRoot, targetSurface }: ReturnType<typeof resolveDeepLinkScope>
): void {
  if (Date.now() > entry.expiresAt) {
    clearPendingDeepLink();
    cancelPendingDelegationComposerFill();
    return;
  }
  const bootstrapping = workspace.bootstrappingSessions;
  const root = normalizeFolderPath(workspace.rootDir);
  const loaded = workspace.sessions.some((session) => session.id === entry.link.sessionID);
  const needsSurfaceSwitch = Boolean(targetSurface && targetSurface !== surfaceMode());
  if (bootstrapping) return;
  if (loaded && !needsSurfaceSwitch) {
    clearPendingDeepLink();
    focusSessionLink(entry.link);
    return;
  }
  // The startup restore picks the first root; the link adopts it once.
  if (!entry.rootDir) entry.rootDir = root;
  if (root !== entry.rootDir) {
    if (entry.switchingTo === undefined || (entry.switchingTo && root !== entry.switchingTo)) {
      clearPendingDeepLink();
      cancelPendingDelegationComposerFill();
      return;
    }
    entry.rootDir = root;
  }
  if (entry.switchingTo !== undefined) return;
  if (!needsSurfaceSwitch && (!targetRoot || targetRoot === root)) return;
  entry.switchingTo = targetRoot;
  const switchTask =
    needsSurfaceSwitch && targetSurface
      ? activateSurfaceMode(targetSurface, {
          targetDir: targetRoot || undefined,
          targetSessionID: entry.link.sessionID,
        })
      : switchWorkspace(targetRoot, { targetSessionID: entry.link.sessionID });
  void switchTask.finally(() => {
    if (pending() !== entry) return;
    entry.switchingTo = undefined;
    const landedRoot = normalizeFolderPath(workspace.rootDir);
    if (landedRoot) entry.rootDir = landedRoot;
    if (workspace.sessions.some((session) => session.id === entry.link.sessionID)) {
      resolvePendingDeepLink();
      return;
    }
    // The target project does not know this session: drop the link and fall
    // back to the normal initial selection instead of a dangling active ID.
    clearPendingDeepLink();
    cancelPendingDelegationComposerFill();
    if (
      (!targetRoot || landedRoot === targetRoot) &&
      workspace.activeSessionID === entry.link.sessionID
    ) {
      setWorkspace("activeSessionID", null);
      void selectInitialProjectSession(workspace.sessions, landedRoot || targetRoot);
    }
  });
}

// Pulls the pending navigation queued by a hoxi:// deep link, the CLI, or the
// macOS status bar menu. The gateway clears it on read, so polling is safe and idempotent.
export async function consumeDesktopIntent(): Promise<DesktopIntent | null> {
  try {
    const intent = await hoxiAPI.consumeDesktopIntent();
    if (!intent?.action && !intent?.sessionID) return null;
    return intent;
  } catch {
    return null;
  }
}

/**
 * Ensures the sidebar is open without changing the current sidebar view mode,
 * and focuses the next session awaiting approval, interactive question input,
 * or user attention.
 */
export function focusFirstAttentionSession(
  targetSessionID?: string,
  directory?: string,
  options?: { surface?: SurfaceMode }
): void {
  setLeftNavOpen(true);
  saveLayoutPrefs();

  const explicitID = targetSessionID?.trim();
  if (explicitID) {
    const rootID = resolveRootSessionID(explicitID) || explicitID;
    openSessionDeepLink({
      sessionID: rootID,
      directory:
        normalizeFolderPath(directory) ||
        explicitDirForSession(rootID) ||
        explicitDirForSession(explicitID) ||
        approvalRequestDirectory(findPendingApprovalForSession(explicitID)),
      surface: options?.surface,
    });
    return;
  }

  const filterSurface = options?.surface;
  const targets: SessionDeepLink[] = [];
  const seen = new Set<string>();
  const pushTarget = (
    rawSessionID?: string,
    fallbackDir?: string,
    targetSurface?: SurfaceMode
  ) => {
    const sid = rawSessionID?.trim();
    if (!sid || !isActionableApprovalSession(sid)) return;
    if (filterSurface && targetSurface && targetSurface !== filterSurface) return;
    const rootID = resolveRootSessionID(sid) || sid;
    if (seen.has(rootID)) return;
    seen.add(rootID);
    const metaDir = normalizeFolderPath(fallbackDir) || undefined;
    const fallbackSessionDir =
      normalizeFolderPath(sessionDirectory(rootID) || sessionDirectory(sid)) || undefined;
    const safeFallbackDir =
      fallbackSessionDir &&
      (!targetSurface ||
        (isWorkSurfacePath(fallbackSessionDir) ? "work" : "code") === targetSurface)
        ? fallbackSessionDir
        : undefined;
    targets.push({
      sessionID: rootID,
      directory:
        explicitDirForSession(rootID) ||
        explicitDirForSession(sid) ||
        metaDir ||
        safeFallbackDir,
      surface: targetSurface,
    });
  };

  for (const perm of workspace.pendingPermissions) {
    const permSurface = resolveApprovalRequestSurface(perm);
    pushTarget(perm?.sessionID, approvalRequestDirectory(perm), permSurface);
  }
  for (const question of workspace.pendingQuestions) {
    const questionSurface = resolveApprovalRequestSurface(question);
    pushTarget(question?.sessionID, approvalRequestDirectory(question), questionSurface);
  }

  if (targets.length > 0) {
    const activeID = workspace.activeSessionID?.trim();
    const activeRootID = activeID ? resolveRootSessionID(activeID) || activeID : "";
    const currentIdx = activeRootID
      ? targets.findIndex((t) => t.sessionID === activeRootID)
      : -1;
    const nextTarget =
      currentIdx >= 0 ? targets[(currentIdx + 1) % targets.length] : targets[0];
    openSessionDeepLink(nextTarget);
    return;
  }

  const matchesSurface = (s: (typeof workspace.sessions)[number]) =>
    !s.parentID &&
    !isSessionArchived(s) &&
    (!filterSurface || (s.surface || (isWorkSurfacePath(s.directory) ? "work" : "code")) === filterSurface);
  const candidate =
    workspace.sessions.find((s) => {
      if (!matchesSurface(s)) return false;
      const live = workspace.awaitingReplyBySession[s.id];
      return live !== undefined ? live : Boolean(s.awaitingReply);
    }) ??
    workspace.sessions.find(
      (s) => matchesSurface(s) && Boolean(workspace.unreadCompletedBySession[s.id])
    );
  if (candidate) {
    openSessionDeepLink({
      sessionID: candidate.id,
      directory: sessionDirectory(candidate.id),
      surface: filterSurface,
    });
  }
}

/**
 * Opens the sidebar in "Running" mode and focuses the target or first active running session.
 */
export function focusFirstRunningSession(targetSessionID?: string, directory?: string): void {
  setLeftNavOpen(true);
  saveLayoutPrefs();
  setSidebarProjectMode("running");

  const explicitID = targetSessionID?.trim();
  if (explicitID) {
    const rootID = resolveRootSessionID(explicitID) || explicitID;
    openSessionDeepLink({
      sessionID: rootID,
      directory: directory || sessionDirectory(rootID) || sessionDirectory(explicitID),
    });
    return;
  }

  const loadedRunning = workspace.sessions.find(
    (s) => !s.parentID && !isSessionArchived(s) && isSessionBusy(s.id)
  );
  if (loadedRunning) {
    openSessionDeepLink({
      sessionID: loadedRunning.id,
      directory: sessionDirectory(loadedRunning.id),
    });
    return;
  }

  for (const [id, st] of Object.entries(workspace.statusBySession)) {
    if (st?.type === "busy" || st?.type === "retry") {
      const rootID = resolveRootSessionID(id) || id;
      openSessionDeepLink({
        sessionID: rootID,
        directory: sessionDirectory(rootID) || sessionDirectory(id),
      });
      return;
    }
  }
}

type OpenAppIntent = (intent: DesktopIntent) => void;
const [activeOpenAppIntent, setActiveOpenAppIntent] = createSignal<OpenAppIntent | undefined>(undefined);

export function canOpenAppDeepLink(): boolean {
  return Boolean(activeOpenAppIntent());
}

export function openAppDeepLink(appID: string, tab?: string): boolean {
  const target = appID.trim();
  const handler = activeOpenAppIntent();
  if (!target || !handler) return false;
  handler({ action: "open-app", appID: target, ...(tab?.trim() ? { tab: tab.trim() } : {}) });
  return true;
}

export function applyDesktopIntent(intent: DesktopIntent | null | undefined, openApp?: OpenAppIntent): void {
  if (!intent) return;
  switch (intent.action) {
    case "sync-keep-awake":
      void fetchSystemRuntimeInfo().catch(() => {});
      return;
    case "companion-tap":
      pokeCompanion();
      return;
    case "companion-toggle-min":
      setCompanionMinimized(!companionState.minimized);
      return;
    case "companion-dismiss":
      setCompanionCornerDock(false);
      return;
    case "policy":
      closeHandoffModal();
      closeWorkspaceModal();
      openSettingsModal("policy");
      return;
    case "connect-app":
      closeHandoffModal();
      closeWorkspaceModal();
      openSettingsModal("app-grants");
      return;
    case "open-app":
      openApp?.(intent);
      return;
    case "run-draft": {
      if (surfaceMode() !== "code" || (intent.directory && normalizeFolderPath(intent.directory) !== normalizeFolderPath(workspace.rootDir))) return;
      const text = [intent.params?.skill, intent.params?.prompt].filter(Boolean).join("\n");
      if (!text) return;
      confirmAppLink(t("settings.appLinkRunConfirm"), () => {
        closeSettingsModal();
        startNewThreadDraft();
        queueMicrotask(() => fillDesktopComposer(text));
      });
      return;
    }
    case "open-browser": {
      const url = intent.params?.url;
      if (url) confirmAppLink(t("settings.appLinkBrowserConfirm", { url }), () => openURLInInspector(url));
      return;
    }
    case "focus-directory": {
      const rawDir = normalizeFolderPath(intent.directory);
      if (!rawDir) return;
      clearPendingDeepLink();
      cancelPendingDelegationComposerFill();
      closeSettingsModal();
      closeHandoffModal();
      closeWorkspaceModal();
      if (workspace.bootstrappingSessions) {
        setPendingFocusDirectory({ directory: rawDir, expiresAt: Date.now() + DEEP_LINK_TTL_MS });
        return;
      }
      applyFocusDirectory(rawDir);
      return;
    }
    case "open-computer": {
      closeSettingsModal();
      closeHandoffModal();
      closeWorkspaceModal();
      if (intent.sessionID) {
        openSessionDeepLink({
          sessionID: intent.sessionID,
          directory: intent.directory,
        });
      }
      setWorkspace({ inspectorOpen: true, inspectorTab: "computer" });
      return;
    }
    case "preview-doc": {
      const path = intent.params?.path;
      if (path && workspace.rootDir && normalizeFolderPath(path).startsWith(normalizeFolderPath(workspace.rootDir) + "/")) {
        confirmAppLink(t("settings.appLinkDocConfirm", { path }), () => openFileInInspector(path));
      }
      return;
    }
    case "settings":
      closeHandoffModal();
      closeWorkspaceModal();
      const section = intent.params?.section;
      openSettingsModal(section === "app-grants" ? "app-grants" : section === "approval" ? "policy" : section === "media-roles" ? "models" : section === "providers" ? "providers" : "general");
      return;
    case "handoff":
      closeSettingsModal();
      closeWorkspaceModal();
      openHandoffModal();
      return;
    case "new-thread":
      clearPendingDeepLink();
      cancelPendingDelegationComposerFill();
      closeSettingsModal();
      closeHandoffModal();
      closeWorkspaceModal();
      startNewThreadDraft();
      return;
    case "attention":
      closeSettingsModal();
      closeHandoffModal();
      closeWorkspaceModal();
      focusFirstAttentionSession(intent.sessionID, intent.directory);
      return;
    case "running":
      closeSettingsModal();
      closeHandoffModal();
      closeWorkspaceModal();
      focusFirstRunningSession(intent.sessionID, intent.directory);
      return;
    default:
      if (intent.sessionID) {
        openSessionDeepLink({
          sessionID: intent.sessionID,
          messageID: intent.messageID,
          directory: intent.directory,
        });
      }
  }
}

function applyFocusDirectory(rawDir: string): void {
  const targetDir = projectRootForDirectory(rawDir);
  if (!targetDir) return;
  const surface = isWorkSurfacePath(targetDir) ? "work" : "code";
  if (surface !== surfaceMode()) {
    void activateSurfaceMode(surface, { targetDir });
  } else if (targetDir !== normalizeFolderPath(workspace.rootDir)) {
    void switchWorkspace(targetDir);
  }
}

async function consumeAndOpenDesktopIntent(openApp?: OpenAppIntent): Promise<void> {
  const intent = await consumeDesktopIntent();
  if (intent) applyDesktopIntent(intent, openApp);
}

/**
 * Starts deep-link navigation for the desktop shell: subscribes to desktop
 * intent wake-ups, drains any intent queued before the UI mounted, and
 * re-resolves the pending link as sessions load. Returns a disposer.
 */
export function startDeepLinkNavigation(openApp?: OpenAppIntent): () => void {
  setActiveOpenAppIntent(() => openApp);
  const disposeRoot = createRoot((dispose) => {
    createEffect(() => {
      const queuedDir = pendingFocusDirectory();
      if (!queuedDir) return;
      if (Date.now() > queuedDir.expiresAt) {
        setPendingFocusDirectory(null);
        return;
      }
      if (workspace.bootstrappingSessions) return;
      setPendingFocusDirectory(null);
      untrack(() => applyFocusDirectory(queuedDir.directory));
    });
    createEffect(() => {
      const confirmation = appLinkConfirmation();
      if (!confirmation) return;
      if (confirmation.root !== workspace.rootDir) { setAppLinkConfirmation(undefined); return; }
      const expire = setTimeout(() => setAppLinkConfirmation(undefined), Math.max(0, confirmation.expiresAt - Date.now()));
      onCleanup(() => clearTimeout(expire));
    });
    createEffect(() => {
      const sessionID = workspace.activeSessionID;
      const rootDir = workspace.rootDir;
      if (focusTarget && (focusTarget.sessionID !== sessionID || focusTarget.rootDir !== rootDir)) clearFocusTimer();
    });
    // Track only the inputs the link depends on; navigation side effects
    // (selectSession / switchWorkspace) run untracked.
    createEffect(() => {
      const entry = pending();
      if (!entry) return;
      // Read the current session index and approval metadata here: a link
      // received before bootstrap may learn its owning project later.
      const scope = resolveDeepLinkScope(entry.link);
      void surfaceMode();
      void workspace.bootstrappingSessions;
      void workspace.rootDir;
      untrack(() => resolvePendingDeepLinkWithScope(entry, scope));
    });
    return dispose;
  });
  const unsubscribe = onDesktopIntent(() => void consumeAndOpenDesktopIntent(openApp));
  void consumeAndOpenDesktopIntent(openApp);
  return () => {
    setActiveOpenAppIntent((cur) => (cur === openApp ? undefined : cur));
    unsubscribe();
    setAppLinkConfirmation(undefined);
    disposeRoot();
    clearFocusTimer();
    clearPendingDeepLink();
  };
}
