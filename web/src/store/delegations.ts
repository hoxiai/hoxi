// web/src/store/delegations.ts
// Store module for cross-workspace task delegation: manages per-session
// incoming/outgoing links, live SSE updates, modal state, target workspace
// filtering, and one-click result return across workspaces.
import { createSignal, untrack } from "solid-js";
import type { WorkspaceProfile } from "../services/api";
import {
  createDelegation,
  deleteDelegation,
  fetchSessionDelegations,
  type CreateDelegationRequest,
  type DelegationItem,
  type DelegationStatus,
  type SessionDelegationsResponse,
} from "../services/delegations-api";
import { t } from "../i18n";
import type { ContextEnvelope } from "./context-protocol";
import { appSettings } from "./settings";
import { isSessionArchived, isSessionBusy } from "./session-query";
import { resolveParentSessionID } from "./subagent-sessions";
import {
  findWorkspaceProfileByDir,
  findWorkspaceProfileById,
  isWorkSurfacePath,
  normalizeFolderPath,
  stripWorktreePath,
  visibleSavedWorkspaces,
  workspacePrimaryFolder,
} from "./workspace-folders";
import { workspace } from "./workspace-state";

export type {
  CreateDelegationRequest,
  DelegationItem,
  DelegationStatus,
  SessionDelegationsResponse,
};

export type EffectiveDelegationStatus =
  | "approval"
  | "running"
  | "awaiting"
  | "completed"
  | "error";

export interface DelegationModalDraft {
  sourceSessionID: string;
  sourceMessageID?: string;
  initialTitle?: string;
  initialPrompt?: string;
  initialContextNote?: string;
  targetProjectID?: string;
}

interface PendingComposerFill {
  sessionID: string;
  text: string;
  attachment?: { context: ContextEnvelope; canDeliver: () => boolean };
  expiresAt: number;
  finish: (delivered: boolean) => void;
}

const MAX_CACHED_SESSIONS = 64;
const PENDING_FILL_TTL_MS = 15_000;

const [delegationsBySession, setDelegationsBySession] = createSignal<
  Record<string, SessionDelegationsResponse>
>({});
const [loadingBySession, setLoadingBySession] = createSignal<Record<string, boolean>>({});
const [delegationModalDraft, setDelegationModalDraft] = createSignal<DelegationModalDraft | null>(
  null
);
const [pendingReturnFill, setPendingReturnFill] = createSignal<PendingComposerFill | null>(null);

const fetchGenerationBySession = new Map<string, number>();
const lruOrder: string[] = [];
let pendingFillTimer: ReturnType<typeof setTimeout> | undefined;

function touchLRU(sessionID: string): void {
  const idx = lruOrder.indexOf(sessionID);
  if (idx >= 0) lruOrder.splice(idx, 1);
  lruOrder.push(sessionID);
}

function writeSessionDelegations(sessionID: string, payload: SessionDelegationsResponse): void {
  const sid = sessionID.trim();
  if (!sid) return;
  touchLRU(sid);
  setDelegationsBySession((prev) => {
    const next: Record<string, SessionDelegationsResponse> = { ...prev, [sid]: payload };
    while (lruOrder.length > MAX_CACHED_SESSIONS) {
      const oldest = lruOrder.shift();
      if (oldest && oldest !== sid && oldest !== workspace.activeSessionID) {
        delete next[oldest];
        fetchGenerationBySession.delete(oldest);
      }
    }
    return next;
  });
}

function clearPendingReturnFill(delivered = false): void {
  const entry = untrack(pendingReturnFill);
  if (pendingFillTimer !== undefined) {
    clearTimeout(pendingFillTimer);
    pendingFillTimer = undefined;
  }
  setPendingReturnFill(null);
  entry?.finish(delivered);
}

export function delegationModalOpen(): boolean {
  return delegationModalDraft() !== null;
}

export function currentDelegationModalDraft(): DelegationModalDraft | null {
  return delegationModalDraft();
}

export function openDelegationModal(
  draft: Partial<DelegationModalDraft> = {}
): boolean {
  const sourceSessionID = (draft.sourceSessionID ?? workspace.activeSessionID ?? "").trim();
  if (!sourceSessionID) return false;
  setDelegationModalDraft({
    sourceSessionID,
    sourceMessageID: draft.sourceMessageID?.trim() || undefined,
    initialTitle: draft.initialTitle ?? "",
    initialPrompt: draft.initialPrompt ?? "",
    initialContextNote: draft.initialContextNote ?? "",
    targetProjectID: draft.targetProjectID?.trim() || undefined,
  });
  return true;
}

export function closeDelegationModal(): void {
  setDelegationModalDraft(null);
}

export function getSessionDelegations(
  sessionID?: string | null
): SessionDelegationsResponse | undefined {
  const sid = sessionID?.trim();
  if (!sid) return undefined;
  return delegationsBySession()[sid];
}

export function isSessionDelegationsLoading(sessionID?: string | null): boolean {
  const sid = sessionID?.trim();
  if (!sid) return false;
  return Boolean(loadingBySession()[sid]);
}

function currentSourceWorkspaceIdentity(sessionID?: string | null): {
  projectID: string;
  primaryDir: string;
} {
  const sid = sessionID?.trim();
  const sess = sid ? workspace.sessions.find((s) => s.id === sid) : undefined;
  const projectID = (sess?.projectID || workspace.activeProjectID || "").trim();
  const rawDir = stripWorktreePath(sess?.directory || workspace.rootDir || "");
  const profile =
    (projectID ? findWorkspaceProfileById(projectID) : undefined) ??
    (rawDir ? findWorkspaceProfileByDir(rawDir) : undefined);
  return {
    projectID: profile?.id || projectID,
    primaryDir: normalizeFolderPath(profile ? workspacePrimaryFolder(profile) : rawDir),
  };
}

/**
 * Returns visible, non-archived code workspaces distinct from the workspace
 * owning `sourceSessionID`.
 */
export function availableDelegationTargets(
  sourceSessionID?: string | null
): WorkspaceProfile[] {
  const { projectID, primaryDir } = currentSourceWorkspaceIdentity(sourceSessionID);
  return visibleSavedWorkspaces().filter((profile) => {
    if (profile.hidden || profile.archived) return false;
    if (profile.surface === "work") return false;
    const targetPrimary = normalizeFolderPath(workspacePrimaryFolder(profile));
    if (!targetPrimary || isWorkSurfacePath(targetPrimary)) return false;
    if (projectID && profile.id === projectID) return false;
    if (primaryDir && targetPrimary === primaryDir) return false;
    return true;
  });
}

export type DelegationBlockReason =
  | null
  | "no-session"
  | "unattended"
  | "restricted"
  | "nested"
  | "no-targets";

export function delegationBlockReason(
  sessionID?: string | null
): DelegationBlockReason {
  const sid = (sessionID ?? workspace.activeSessionID ?? "").trim();
  if (!sid) return "no-session";
  const sess = workspace.sessions.find((s) => s.id === sid);
  if (sess && isSessionArchived(sess)) return "no-session";
  if (appSettings.approvalMode === "unattended") return "unattended";
  if (
    resolveParentSessionID(sid) ||
    sess?.parentID ||
    sess?.commandSandbox ||
    Boolean(sess?.deniedTools && sess.deniedTools.length > 0) ||
    (sess?.readOnlyPaths && sess.readOnlyPaths.length > 0) ||
    (sess?.writablePaths && sess.writablePaths.length > 0)
  ) {
    return "restricted";
  }
  if (getSessionDelegations(sid)?.incoming) return "nested";
  if (availableDelegationTargets(sid).length === 0) return "no-targets";
  return null;
}

export function canDelegateFromSession(sessionID?: string | null): boolean {
  return delegationBlockReason(sessionID) === null;
}

export async function loadSessionDelegations(
  sessionID: string,
  options: { force?: boolean } = {}
): Promise<SessionDelegationsResponse | null> {
  const sid = sessionID.trim();
  if (!sid) return null;
  if (!options.force && delegationsBySession()[sid] && loadingBySession()[sid]) {
    return delegationsBySession()[sid];
  }
  const gen = (fetchGenerationBySession.get(sid) ?? 0) + 1;
  fetchGenerationBySession.set(sid, gen);
  setLoadingBySession((prev) => ({ ...prev, [sid]: true }));
  try {
    const res = await fetchSessionDelegations(sid);
    if (fetchGenerationBySession.get(sid) !== gen || res?.sessionID !== sid) return null;
    const normalized: SessionDelegationsResponse = {
      sessionID: sid,
      incoming: res?.incoming ?? null,
      outgoing: Array.isArray(res?.outgoing) ? res.outgoing : [],
    };
    writeSessionDelegations(sid, normalized);
    return normalized;
  } catch (err) {
    if (fetchGenerationBySession.get(sid) === gen) {
      console.error("Failed to load session delegations:", err);
    }
    return null;
  } finally {
    if (fetchGenerationBySession.get(sid) === gen) {
      setLoadingBySession((prev) => {
        if (!prev[sid]) return prev;
        const next = { ...prev };
        delete next[sid];
        return next;
      });
    }
  }
}

export async function refreshActiveSessionDelegations(): Promise<void> {
  const sid = workspace.activeSessionID?.trim();
  if (!sid) return;
  await loadSessionDelegations(sid, { force: true });
}

export async function submitCrossWorkspaceDelegation(
  request: CreateDelegationRequest
): Promise<DelegationItem> {
  const created = await createDelegation(request);
  const srcID = created.sourceSessionID.trim();
  if (srcID) {
    const prev = delegationsBySession()[srcID] ?? {
      sessionID: srcID,
      incoming: null,
      outgoing: [],
    };
    const outgoing = [
      created,
      ...prev.outgoing.filter((item) => item.id !== created.id),
    ];
    writeSessionDelegations(srcID, { ...prev, outgoing });
  }
  const tgtID = created.targetSessionID.trim();
  if (tgtID) {
    const prev = delegationsBySession()[tgtID] ?? {
      sessionID: tgtID,
      incoming: null,
      outgoing: [],
    };
    writeSessionDelegations(tgtID, { ...prev, incoming: created });
  }
  return created;
}

export async function unlinkDelegation(item: DelegationItem): Promise<void> {
  await deleteDelegation(item.id);
  setDelegationsBySession((prev) => {
    const next = { ...prev };
    const src = next[item.sourceSessionID];
    if (src) {
      next[item.sourceSessionID] = {
        ...src,
        outgoing: src.outgoing.filter((entry) => entry.id !== item.id),
      };
    }
    const tgt = next[item.targetSessionID];
    if (tgt && tgt.incoming?.id === item.id) {
      next[item.targetSessionID] = { ...tgt, incoming: null };
    }
    return next;
  });
}

export function handleDelegationUpdatedEvent(props?: {
  delegationID?: string;
  sourceSessionID?: string;
  targetSessionID?: string;
  status?: string;
  deleted?: boolean;
}): void {
  const src = props?.sourceSessionID?.trim();
  const tgt = props?.targetSessionID?.trim();
  const activeID = workspace.activeSessionID?.trim();
  const cached = delegationsBySession();

  const touched = new Set<string>();
  if (src) touched.add(src);
  if (tgt) touched.add(tgt);

  if (activeID && (touched.size === 0 || touched.has(activeID))) {
    void loadSessionDelegations(activeID, { force: true });
  }
  // Drop stale non-active entries so navigating to them re-fetches fresh state.
  const staleNonActive = [...touched].filter((id) => id !== activeID && Boolean(cached[id]));
  if (staleNonActive.length > 0) {
    setDelegationsBySession((prev) => {
      const next = { ...prev };
      for (const id of staleNonActive) delete next[id];
      return next;
    });
  }
}

export function forgetSessionDelegations(sessionID?: string | null): void {
  const sid = sessionID?.trim();
  if (!sid) return;
  fetchGenerationBySession.delete(sid);
  const idx = lruOrder.indexOf(sid);
  if (idx >= 0) lruOrder.splice(idx, 1);
  setDelegationsBySession((prev) => {
    if (!prev[sid]) return prev;
    const next = { ...prev };
    delete next[sid];
    return next;
  });
  setLoadingBySession((prev) => {
    if (!prev[sid]) return prev;
    const next = { ...prev };
    delete next[sid];
    return next;
  });
  if (pendingReturnFill()?.sessionID === sid) {
    clearPendingReturnFill();
  }
}

export function effectiveDelegationStatus(
  item: DelegationItem,
  pendingAttention?: ReadonlySet<string>
): EffectiveDelegationStatus {
  if (pendingAttention?.has(item.targetSessionID)) {
    return "approval";
  }
  if (isSessionBusy(item.targetSessionID)) {
    return "running";
  }
  if (item.status === "awaiting" || item.status === "error" || item.status === "completed") {
    return item.status;
  }
  return item.status === "running" ? "running" : "completed";
}

export function applyUpdatedDelegationInCache(updated: DelegationItem): void {
  setDelegationsBySession((prev) => {
    const next = { ...prev };
    const src = next[updated.sourceSessionID];
    if (src) {
      next[updated.sourceSessionID] = {
        ...src,
        outgoing: src.outgoing.map((entry) => (entry.id === updated.id ? updated : entry)),
      };
    }
    const tgt = next[updated.targetSessionID];
    if (tgt && tgt.incoming?.id === updated.id) {
      next[updated.targetSessionID] = { ...tgt, incoming: updated };
    }
    return next;
  });
}

export function formatDelegationResultForComposer(
  item: DelegationItem,
  preferredSummary?: string
): string {
  const workspaceLabel = item.targetWorkspaceName || item.targetDirectory;
  const titleLabel = item.targetSessionTitle || item.title;
  const header = t("delegation.resultBannerHeader", {
    workspace: workspaceLabel,
    title: titleLabel,
  });
  const body = (preferredSummary?.trim() || item.resultSummary?.trim() || "");
  if (!body) {
    return `${header}\n${t("delegation.resultNoSummaryFallback", { workspace: workspaceLabel })}`;
  }
  return `${header}\n${body}`;
}

export function schedulePendingDelegationComposerFill(
  sessionID: string,
  text: string,
  attachment?: PendingComposerFill["attachment"]
): Promise<boolean> {
  clearPendingReturnFill();
  return new Promise((finish) => {
    const entry = { sessionID, text, attachment, expiresAt: Date.now() + PENDING_FILL_TTL_MS, finish };
    pendingFillTimer = setTimeout(() => {
      if (pendingReturnFill() === entry) clearPendingReturnFill();
    }, PENDING_FILL_TTL_MS);
    setPendingReturnFill(entry);
  });
}

/**
 * Cancels a queued cross-workspace result fill when navigation is aborted or
 * redirected to a different session (pass `keepSessionID` to keep a fill
 * targeting that session).
 */
export function cancelPendingDelegationComposerFill(keepSessionID?: string | null): void {
  const entry = untrack(pendingReturnFill);
  if (!entry) return;
  const keep = keepSessionID?.trim();
  if (keep && entry.sessionID === keep) return;
  clearPendingReturnFill(false);
}

/**
 * Delivers any queued cross-workspace result text into the composer once the
 * source session becomes active. Safe to call from a reactive effect.
 */
export function flushPendingDelegationComposerFill(append: (text: string, context?: ContextEnvelope) => void): void {
  const entry = pendingReturnFill();
  if (!entry) return;
  if (Date.now() > entry.expiresAt) {
    clearPendingReturnFill();
    return;
  }
  if (workspace.bootstrappingSessions || workspace.activeSessionID !== entry.sessionID ||
      !workspace.sessions.some((session) => session.id === entry.sessionID)) {
    return;
  }
  if (entry.attachment && !untrack(entry.attachment.canDeliver)) {
    clearPendingReturnFill();
    return;
  }
  untrack(() => append(entry.text, entry.attachment?.context));
  clearPendingReturnFill(true);
}

/** Test-only reset helper. */
export function resetDelegationStoreForTests(): void {
  clearPendingReturnFill();
  fetchGenerationBySession.clear();
  lruOrder.length = 0;
  setDelegationsBySession({});
  setLoadingBySession({});
  setDelegationModalDraft(null);
}
