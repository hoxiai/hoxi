import { createEffect, createMemo, createSignal, onCleanup, untrack } from "solid-js";
import {
  computerAPI,
  type ComputerApp,
  type ComputerDispatchTier,
  type ComputerElement,
  type ComputerExecutionMode,
  type ComputerGrant,
  type ComputerPermissionAction,
  type ComputerPermissions,
  type ComputerRect,
  type ComputerScope,
  type ComputerSnapshot,
  type ComputerWindow,
} from "../services/computer";
export type { ComputerDispatchTier, ComputerExecutionMode, ComputerGrant, ComputerScope };
import { errorMessageOf } from "../services/http";
import type { PermissionRequest } from "../services/sse-types";
import { replyPermissionRequest, resolvePermissionDirectory } from "./approval-mode";
import { workspace } from "./workspace-state";
import { findWorkspaceProfileByDir, normalizeFolderPath, stripWorktreePath, workspaceDisplayName } from "./workspace-folders";
import { sessionDirectory } from "./session-query";
import { cleanupUnusedNewSession, newIsolatedSession } from "./session-sandbox";
import { locale, t } from "../i18n";

const [computerGrantRevision, setComputerGrantRevision] = createSignal(0);
const computerActivityListeners = new Set<() => void>();
// The shell owns one monitor. Navigation badges read the same snapshot and
// never create a timer, subscription or request per project/session row.
const [activeComputerGrants, setActiveComputerGrants] = createSignal<ComputerGrant[]>([]);

export function computerProjectName(grant: ComputerGrant): string {
  return grant.projectName || workspaceDisplayName(stripWorktreePath(grant.scope.directory)) || t("computer.unknownProject");
}

export function computerSessionTitle(grant: ComputerGrant): string {
  return grant.sessionTitle || grant.scope.sessionID;
}

export function primaryComputerGrant(grants: ComputerGrant[]) {
  return grants.find((g) => g.primary) ?? grants.find((g) => !g.paused && (g.inFlight || g.yieldingToUser)) ??
    grants.find((g) => !g.paused && g.blockedAction) ?? grants.find((g) => !g.paused) ?? grants[0];
}

export function computerActivityFor(target: { sessionID?: string; directory?: string; projectID?: string }) {
  return activeComputerGrants().find((g) => {
    if (g.paused || !(g.inFlight || g.yieldingToUser)) return false;
    if (target.sessionID) return g.scope.sessionID === target.sessionID;
    if (!target.directory) return false;
    const projectID = target.projectID || findWorkspaceProfileByDir(target.directory)?.id;
    if (projectID && g.projectID) return projectID === g.projectID;
    return stripWorktreePath(g.scope.directory) === normalizeFolderPath(target.directory);
  });
}

export function notifyComputerActivity(): void {
  for (const fn of computerActivityListeners) fn();
}

export function getComputerGrantRevision(): number {
  return computerGrantRevision();
}

export function bumpComputerGrantRevision(): void {
  setComputerGrantRevision((v) => v + 1);
  notifyComputerActivity();
}

function areComputerGrantsEqual(a: ComputerGrant[], b: ComputerGrant[]): boolean {
  if (a === b) return true;
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    const x = a[i];
    const y = b[i];
    if (
      x.scope.sessionID !== y.scope.sessionID ||
      x.scope.directory !== y.scope.directory ||
      x.controlID !== y.controlID ||
      x.primary !== y.primary ||
      x.projectID !== y.projectID ||
      x.projectName !== y.projectName ||
      x.sessionTitle !== y.sessionTitle ||
      x.app.id !== y.app.id ||
      x.app.name !== y.app.name ||
      x.app.badge !== y.app.badge ||
      x.paused !== y.paused ||
      x.active !== y.active ||
      x.virtualDesktop !== y.virtualDesktop ||
      x.autoApprove !== y.autoApprove ||
      x.executionMode !== y.executionMode ||
      x.yieldToUser !== y.yieldToUser ||
      x.inFlight !== y.inFlight ||
      x.inFlightAction !== y.inFlightAction ||
      x.yieldingToUser !== y.yieldingToUser ||
      x.killSwitchArmed !== y.killSwitchArmed ||
      x.blockedAction !== y.blockedAction ||
      x.lastAction !== y.lastAction ||
      x.lastActionAt !== y.lastActionAt ||
      x.lastDispatchTier !== y.lastDispatchTier
    ) {
      return false;
    }
  }
  return true;
}

export async function stopAllComputerControl(): Promise<void> {
  await computerAPI.stop(AbortSignal.timeout(5000));
  setComputerGrantRevision((v) => v + 1);
}

export async function pauseComputerGrant(grant: ComputerGrant): Promise<ComputerGrant | null> {
  const res = await computerAPI.pause(grant.scope, !grant.paused, AbortSignal.timeout(5000), grant.app.id, grant.controlID);
  setComputerGrantRevision((v) => v + 1);
  return res.grant;
}

/**
 * Monitors active computer grants across all sessions so the floating desktop
 * status pill stays visible while background or foreground control is active.
 */
export function createActiveComputerGrantsMonitor() {
  const grants = activeComputerGrants;
  const setGrants = setActiveComputerGrants;
  onCleanup(() => setGrants([]));
  const [disabled, setDisabled] = createSignal(false);
  const hasAnyBusySession = createMemo(() =>
    Object.values(workspace.statusBySession).some(
      (st) => st?.type === "busy" || st?.type === "retry"
    )
  );

  createEffect(() => {
    computerGrantRevision();
    const anyBusy = hasAnyBusySession();
    if (disabled()) return;
    const abort = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    let active = true;
    let inFlight = false;
    let lastPollAt = 0;
    let pendingActivity = false;

    const schedule = (delayMs: number) => {
      if (!active || abort.signal.aborted) return;
      clearTimeout(timer);
      timer = setTimeout(() => void poll(), delayMs);
    };

    async function poll() {
      if (!active || abort.signal.aborted || inFlight) return;
      if (typeof document !== "undefined" && document.hidden) {
        return;
      }
      inFlight = true;
      pendingActivity = false;
      lastPollAt = Date.now();
      try {
        const res = await computerAPI.active(abort.signal);
        if (!active || abort.signal.aborted) return;
        const list = Array.isArray(res.grants) ? res.grants : [];
        if (!areComputerGrantsEqual(untrack(grants), list)) {
          setGrants(list);
        }
        if (list.length > 0) {
          schedule(900);
        } else if (anyBusy) {
          schedule(4000);
        }
      } catch (err) {
        if (!active || abort.signal.aborted) return;
        const msg = err instanceof Error ? err.message : String(err);
        if (msg.includes("403") || msg.includes("computer_use_is_desktop_only") || msg.includes("computer_ui_origin_required")) {
          if (untrack(grants).length > 0) setGrants([]);
          setDisabled(true);
          return;
        }
        if (untrack(grants).length > 0 || anyBusy) {
          schedule(4000);
        }
      } finally {
        inFlight = false;
        if (
          pendingActivity &&
          active &&
          !abort.signal.aborted &&
          !untrack(disabled) &&
          (typeof document === "undefined" || !document.hidden)
        ) {
          pendingActivity = false;
          schedule(Math.max(0, 300 - (Date.now() - lastPollAt)));
        }
      }
    }

    const onVisibility = () => {
      if (typeof document !== "undefined" && !document.hidden) {
        clearTimeout(timer);
        void poll();
      }
    };
    const onActivity = () => {
      if (!active || abort.signal.aborted) return;
      if (typeof document !== "undefined" && document.hidden) return;
      if (inFlight) {
        pendingActivity = true;
        return;
      }
      const wait = 300 - (Date.now() - lastPollAt);
      if (wait > 0) {
        schedule(wait);
        return;
      }
      clearTimeout(timer);
      void poll();
    };
    computerActivityListeners.add(onActivity);
    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", onVisibility);
    }
    void poll();
    onCleanup(() => {
      active = false;
      clearTimeout(timer);
      abort.abort();
      computerActivityListeners.delete(onActivity);
      if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", onVisibility);
      }
    });
  });

  return grants;
}

export async function enableComputerAutoApproveForScope(
  scope: ComputerScope,
  appID?: string
): Promise<ComputerGrant> {
  const res = await computerAPI.setAutoApprove(
    scope,
    true,
    AbortSignal.timeout(5000),
    appID
  );
  if (!res.grant?.autoApprove) {
    throw new Error("app_grant_changed_or_paused");
  }
  setComputerGrantRevision((v) => v + 1);
  return res.grant;
}

/**
 * Enables continuous input (`autoApprove`) for the currently authorized desktop
 * app in this session and approves the pending `hoxi_computer` request once.
 * Desktop-only: `/api/hoxi/computer/pause` rejects remote origins, blocks
 * unattended mode, and verifies `metadata.appID` matches the live grant.
 */
export async function approveComputerContinuousInput(
  req: PermissionRequest
): Promise<void> {
  const dir = resolvePermissionDirectory(req);
  if (!req.sessionID || !dir) {
    throw new Error("computer_session_scope_unavailable");
  }
  const appID =
    typeof req.metadata?.appID === "string" && req.metadata.appID.trim()
      ? req.metadata.appID.trim()
      : undefined;
  await enableComputerAutoApproveForScope({ sessionID: req.sessionID, directory: dir }, appID);
  await replyPermissionRequest(req, "once");
}

export function resolveElementWindowBounds(
  element: ComputerElement,
  windowBounds?: ComputerRect
): ComputerRect | null {
  if (element.windowBounds && element.windowBounds.width > 0 && element.windowBounds.height > 0) {
    return element.windowBounds;
  }
  if (!windowBounds || element.bounds.width <= 0 || element.bounds.height <= 0) return null;
  return {
    x: element.bounds.x - windowBounds.x,
    y: element.bounds.y - windowBounds.y,
    width: element.bounds.width,
    height: element.bounds.height,
  };
}

export function createComputerController() {
  const [permissions, setPermissions] = createSignal<ComputerPermissions | null>(null);
  const [apps, setApps] = createSignal<ComputerApp[]>([]);
  const [grant, writeGrant] = createSignal<ComputerGrant | null>(null);
  const [snapshot, setSnapshot] = createSignal<ComputerSnapshot | null>(null);
  const [selected, setSelected] = createSignal("");
  const [windowID, setWindowID] = createSignal("");
  const [appFilter, setAppFilter] = createSignal("");
  const [elementFilter, setElementFilter] = createSignal("");
  const [hoveredElementID, setHoveredElementID] = createSignal<number | null>(null);
  const [cursorPoint, setCursorPoint] = createSignal<{ x: number; y: number } | null>(null);
  const [copiedValue, setCopiedValue] = createSignal("");
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal("");
  const scope = createMemo<ComputerScope | null>(() => {
    const sessionID = workspace.activeSessionID,
      directory = sessionID ? sessionDirectory(sessionID) : undefined;
    return sessionID && directory ? { sessionID, directory } : null;
  }, null, { equals: (a, b) => a?.sessionID === b?.sessionID && a?.directory === b?.directory });
  const canAuthorize = createMemo(() => Boolean(scope() || workspace.rootDir));
  let current: { abort: AbortController; scope: ComputerScope | null; revision: number } | null = null;
  let copiedTimer: ReturnType<typeof setTimeout> | undefined;
  function setGrant(next: ComputerGrant | null) {
    const prev = untrack(grant);
    if (!next || next.paused || prev?.app.id !== next.app.id || prev.controlID !== next.controlID) {
      setSnapshot(null);
      setWindowID("");
      setElementFilter("");
      setHoveredElementID(null);
      setCursorPoint(null);
    }
    writeGrant(next);
  }
  const valid = (connection: typeof current) =>
    Boolean(
      connection &&
        current === connection &&
        !connection.abort.signal.aborted &&
        scope()?.sessionID === connection.scope?.sessionID &&
        scope()?.directory === connection.scope?.directory
    );
  function report(err: unknown) {
    setError(errorMessageOf(err, t("common.error")));
  }

  createEffect(() => {
    const active = scope(),
      enabled = workspace.inspectorOpen && workspace.inspectorTab === "computer";
    setGrant(null);
    setBusy(false);
    setError("");
    if (!enabled) return;
    const connection = { scope: active, abort: new AbortController(), revision: 0 };
    current = connection;
    let timer: ReturnType<typeof setTimeout> | undefined;
    async function poll() {
      const revision = connection.revision;
      try {
        const [permission, state] = await Promise.all([
          computerAPI.permissions(connection.abort.signal),
          active ? computerAPI.state(active, connection.abort.signal) : Promise.resolve({ grant: null }),
        ]);
        if (valid(connection) && connection.revision === revision) {
          const prev = grant();
          const next = state.grant;
          setPermissions(permission);
          setGrant(next);
          if (
            Boolean(prev?.virtualDesktop) !== Boolean(next?.virtualDesktop) ||
            (prev?.app?.id ?? "") !== (next?.app?.id ?? "")
          ) {
            bumpComputerGrantRevision();
          }
        }
      } catch (err) {
        if (valid(connection)) report(err);
      } finally {
        if (valid(connection)) timer = setTimeout(poll, 2000);
      }
    }
    untrack(() => {
      void poll();
      void refreshApps();
    });
    onCleanup(() => {
      clearTimeout(timer);
      clearTimeout(copiedTimer);
      connection.abort.abort();
      if (current === connection) current = null;
    });
  });

  createEffect(() => {
    const rev = computerGrantRevision();
    if (rev === 0) return;
    const connection = current;
    if (!connection?.scope || !valid(connection)) return;
    const snapRev = connection.revision;
    void computerAPI
      .state(connection.scope, connection.abort.signal)
      .then((state) => {
        if (valid(connection) && connection.revision === snapRev) {
          setGrant(state.grant);
        }
      })
      .catch(() => {});
  });

  const filteredApps = createMemo(() => {
    const q = appFilter().trim().toLowerCase();
    if (!q) return apps();
    return apps().filter(
      (app) =>
        app.name.toLowerCase().includes(q) ||
        app.bundleID.toLowerCase().includes(q) ||
        app.path.toLowerCase().includes(q) ||
        String(app.pid).includes(q)
    );
  });

  const activeWindow = createMemo<ComputerWindow | null>(() => {
    const snap = snapshot();
    if (!snap || !snap.windows.length) return null;
    const id = windowID() || snap.windowID;
    return snap.windows.find((w) => w.id === id) ?? snap.windows[0] ?? null;
  });

  const filteredElements = createMemo<ComputerElement[]>(() => {
    const list = snapshot()?.elements ?? [];
    const q = elementFilter().trim().toLowerCase();
    if (!q) return list;
    return list.filter(
      (el) =>
        `#${el.id}` === q ||
        String(el.id) === q ||
        el.role.toLowerCase().includes(q) ||
        (el.name && el.name.toLowerCase().includes(q)) ||
        (el.value && el.value.toLowerCase().includes(q))
    );
  });

  const hoveredElement = createMemo<ComputerElement | null>(() => {
    const id = hoveredElementID();
    if (id === null) return null;
    return snapshot()?.elements.find((el) => el.id === id) ?? null;
  });

  function copyToClipboard(text: string) {
    if (!text) return;
    setCopiedValue(text);
    clearTimeout(copiedTimer);
    copiedTimer = setTimeout(() => setCopiedValue(""), 1800);
    try {
      void navigator.clipboard?.writeText(text);
    } catch {
      /* ignore */
    }
  }

  async function refreshApps() {
    const connection = current;
    if (!connection || !valid(connection)) return;
    try {
      const result = await computerAPI.apps(connection.abort.signal);
      if (valid(connection)) setApps(result.apps);
    } catch (err) {
      if (valid(connection)) report(err);
    }
  }
  async function permission(kind: ComputerPermissionAction) {
    const connection = current;
    if (!connection || !valid(connection) || busy()) return;
    setBusy(true);
    setError("");
    try {
      const next = await computerAPI.requestPermission(kind, connection.abort.signal);
      if (valid(connection)) setPermissions(next);
    } catch (err) {
      if (valid(connection)) report(err);
    } finally {
      if (valid(connection)) setBusy(false);
    }
  }
  async function authorize() {
    const appID = selected();
    if (!appID || busy()) return;
    let connection = current;
    if (!connection || !valid(connection)) return;
    let createdSessionID: string | null = null;
    const root = workspace.rootDir;
    if (!connection.scope) {
      if (!root) return;
      const origin = connection;
      setBusy(true);
      setError("");
      try {
        createdSessionID = await newIsolatedSession(undefined, { directory: root, shouldActivate: () => valid(origin) });
      } catch (err) {
        if (valid(origin)) {
          setBusy(false);
          report(err);
        }
        return;
      }
      connection = current;
      if (!connection?.scope || !valid(connection) || connection.scope.sessionID !== createdSessionID || workspace.rootDir !== root) {
        if (valid(origin)) setBusy(false);
        void cleanupUnusedNewSession(createdSessionID, root, null);
        return;
      }
    }
    setBusy(true);
    setError("");
    const revision = ++connection.revision;
    try {
      const [next, perm] = await Promise.all([
        computerAPI.grant(connection.scope, appID, locale(), connection.abort.signal),
        computerAPI.permissions(connection.abort.signal).catch(() => null),
      ]);
      if (valid(connection) && connection.revision === revision) {
        if (perm) setPermissions(perm);
        setGrant(next.grant);
        setComputerGrantRevision((v) => v + 1);
      }
    } catch (err) {
      if (createdSessionID) {
        void cleanupUnusedNewSession(createdSessionID, root, null);
      }
      if (valid(connection) && connection.revision === revision) report(err);
    } finally {
      if (valid(connection) && connection.revision === revision) setBusy(false);
    }
  }
  async function updateAccess(action: "pause" | "revoke" | "stop") {
    const connection = current;
    if (!connection || !valid(connection)) return;
    const revision = ++connection.revision;
    setError("");
    setSnapshot(null);
    setBusy(false);
    try {
      if (action === "stop") {
        await stopAllComputerControl();
        if (valid(connection) && connection.revision === revision) setGrant(null);
      } else if (connection.scope) {
        const target = grant();
        if (!target) return;
        const next =
          action === "revoke"
            ? await computerAPI.revoke(connection.scope, connection.abort.signal, target.app.id, target.controlID)
            : await computerAPI.pause(connection.scope, !target.paused, connection.abort.signal, target.app.id, target.controlID);
        if (valid(connection) && connection.revision === revision) setGrant(next.grant);
        setComputerGrantRevision((v) => v + 1);
      }
    } catch (err) {
      if (valid(connection) && connection.revision === revision) report(err);
    }
  }
  async function toggleAutoApprove() {
    const connection = current,
      activeGrant = grant();
    if (!connection?.scope || !valid(connection) || !activeGrant || activeGrant.paused || busy()) return;
    const revision = ++connection.revision;
    setError("");
    try {
      const next = await computerAPI.setAutoApprove(
        connection.scope,
        !activeGrant.autoApprove,
        connection.abort.signal,
        activeGrant.app.id,
        activeGrant.controlID
      );
      if (valid(connection) && connection.revision === revision) setGrant(next.grant);
      setComputerGrantRevision((v) => v + 1);
    } catch (err) {
      if (valid(connection) && connection.revision === revision) report(err);
    }
  }
  async function setBackgroundOnly(enabled: boolean) {
    const connection = current;
    if (!connection || !valid(connection) || busy()) return;
    const revision = ++connection.revision;
    setBusy(true);
    setError("");
    try {
      const next = await computerAPI.setBackgroundOnly(enabled, connection.abort.signal);
      if (!valid(connection) || connection.revision !== revision) return;
      setPermissions(prev => prev && { ...prev, backgroundOnly: next.backgroundOnly });
    } catch (err) {
      if (valid(connection) && connection.revision === revision) report(err);
    } finally {
      if (valid(connection) && connection.revision === revision) {
        connection.revision++;
        setBusy(false);
        setComputerGrantRevision((v) => v + 1);
      }
    }
  }
  async function setExecutionMode(mode: ComputerExecutionMode) {
    const connection = current,
      activeGrant = grant();
    if (!connection?.scope || !valid(connection) || !activeGrant || busy()) return;
    if ((activeGrant.executionMode ?? "auto") === mode) return;
    const revision = ++connection.revision;
    setError("");
    try {
      const next = await computerAPI.setExecutionMode(
        connection.scope,
        mode,
        connection.abort.signal,
        activeGrant.app.id,
        activeGrant.controlID
      );
      if (valid(connection) && connection.revision === revision) setGrant(next.grant);
      setComputerGrantRevision((v) => v + 1);
    } catch (err) {
      if (valid(connection) && connection.revision === revision) report(err);
    }
  }
  async function toggleYieldToUser() {
    const connection = current,
      activeGrant = grant();
    if (!connection?.scope || !valid(connection) || !activeGrant || busy()) return;
    const revision = ++connection.revision;
    setError("");
    try {
      const next = await computerAPI.setYieldToUser(
        connection.scope,
        !(activeGrant.yieldToUser ?? true),
        connection.abort.signal,
        activeGrant.app.id,
        activeGrant.controlID
      );
      if (valid(connection) && connection.revision === revision) setGrant(next.grant);
      setComputerGrantRevision((v) => v + 1);
    } catch (err) {
      if (valid(connection) && connection.revision === revision) report(err);
    }
  }
  async function inspect(withImage = true) {
    const connection = current,
      target = grant();
    if (!connection?.scope || !valid(connection) || !target || target.paused || busy()) return;
    const appID = target.app.id,
      requestedWindow = windowID(),
      revision = connection.revision;
    setBusy(true);
    setError("");
    try {
      const next = await computerAPI.observe(
        connection.scope,
        requestedWindow,
        connection.abort.signal,
        withImage
      );
      if (
        valid(connection) &&
        connection.revision === revision &&
        grant()?.app.id === appID &&
        grant()?.controlID === target.controlID &&
        next.app.id === appID &&
        !grant()?.paused &&
        windowID() === requestedWindow
      ) {
        const prev = snapshot();
        const merged: ComputerSnapshot =
          !withImage && prev?.app.id === next.app.id && prev.windowID === next.windowID && prev.image
            ? { ...next, image: prev.image, width: prev.width, height: prev.height }
            : next;
        setSnapshot(merged);
        if (!requestedWindow) setWindowID(next.windowID);
      }
    } catch (err) {
      if (valid(connection) && connection.revision === revision) {
        report(err);
        const msg = err instanceof Error ? err.message : String(err);
        if (permissions()?.platform === "darwin") {
          if (msg.includes("accessibility_permission_required")) {
            void computerAPI
              .requestPermission("accessibility", connection.abort.signal)
              .then((p) => {
                if (valid(connection)) setPermissions(p);
              })
              .catch(() => {});
          } else if (msg.includes("screen_recording_permission_required")) {
            void computerAPI
              .requestPermission("screen", connection.abort.signal)
              .then((p) => {
                if (valid(connection)) setPermissions(p);
              })
              .catch(() => {});
          }
        }
      }
    } finally {
      if (valid(connection) && connection.revision === revision) setBusy(false);
    }
  }
  function errorMessage() {
    const raw = error();
    if (!raw) return "";
    const known = {
      system_permissions_required: "computer.errorSystemPermissionsRequired",
      target_app_not_allowed: "computer.errorTargetAppNotAllowed",
      app_owned_by_another_session: "computer.errorAppOwnedByAnotherSession",
      app_grant_changed_or_paused: "computer.controlFailed",
      app_permission_not_granted: "computer.errorAppPermissionNotGranted",
      native_desktop_appConfirmation_required: "computer.errorNativeDesktopAppConfirmationRequired",
      native_desktop_app_confirmation_required: "computer.errorNativeDesktopAppConfirmationRequired",
      screen_recording_permission_required: "computer.errorScreenRecordingPermissionRequired",
      accessibility_permission_required: "computer.errorAccessibilityPermissionRequired",
      no_visible_target_window: "computer.errorNoVisibleTargetWindow",
      window_not_capturable: "computer.errorWindowNotCapturable",
      screen_capture_unavailable: "computer.errorScreenCaptureUnavailable",
      accessibility_inspection_unavailable: "computer.errorAccessibilityInspectionUnavailable",
      computer_ui_origin_required: "computer.errorUiOriginRequired",
      computer_use_requires_registered_session: "computer.errorRegisteredSessionRequired",
      user_active_foreground_deferred: "computer.errorUserActiveDeferred",
      action_not_supported_in_background_mode: "computer.errorBackgroundUnsupported",
      background_mode_requires_foreground: "computer.errorBackgroundUnsupported",
      computer_background_only_enabled: "computer.backgroundOnlyHint",
      computer_settings_unavailable: "computer.settingsUnavailable",
      target_window_occluded: "computer.errorWindowOccluded",
      secure_field_requires_manual_input: "computer.errorSecureField",
      grounding_model_not_configured: "computer.errorGroundingNotConfigured",
      grounding_model_unavailable: "computer.errorGroundingUnavailable",
    } as const;
    const code = (Object.keys(known) as Array<keyof typeof known>).find((value) => raw.includes(value));
    return code ? t(known[code]) : raw;
  }
  return {
    scope,
    canAuthorize,
    permissions,
    apps,
    filteredApps,
    appFilter,
    setAppFilter,
    grant,
    snapshot,
    activeWindow,
    filteredElements,
    elementFilter,
    setElementFilter,
    hoveredElementID,
    setHoveredElementID,
    hoveredElement,
    cursorPoint,
    setCursorPoint,
    copiedValue,
    copyToClipboard,
    selected,
    setSelected,
    windowID,
    setWindowID: (value: string) => {
      setWindowID(value);
      setSnapshot(null);
      void inspect(true);
    },
    busy,
    error: errorMessage,
    refreshApps,
    permission,
    authorize,
    updateAccess,
    toggleAutoApprove,
    setBackgroundOnly,
    setExecutionMode,
    toggleYieldToUser,
    inspect,
  };
}
