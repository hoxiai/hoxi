// web/src/store/approval-mode.ts
import { createSignal } from "solid-js";
import { t } from "../i18n";
import {
  hoxiAPI,
  isRunnerPermissionID,
  type ApprovalAuditEntry,
  type ApprovalGrant,
  type ApprovalPolicy,
  type ApprovalPolicyState,
  type HighRiskExemption,
} from "../services/api";
import type { AgyHookStatus } from "../services/runner-api";
import type { PermissionRequest, QuestionRequest } from "../services/sse-types";
export type {
  AgyHookStatus,
  ApprovalAuditEntry,
  ApprovalGrant,
  ApprovalPolicy,
  ApprovalPolicyState,
  HighRiskExemption,
};
import {
  appSettings,
  triggerDesktopNotification,
  updateAppSetting,
  type ApprovalMode,
} from "./settings";
import { setWorkspace, workspace } from "./workspace-state";
import { indexedSession, resolveSessionSurface } from "./session-index";
import { isSessionArchived, isSessionIDArchived, isSessionDeleted, sessionDirectory } from "./session-query";
import { resolveParentSessionID, resolveRootSessionID } from "./subagent-sessions";
import { isWorkSurfacePath, normalizeFolderPath } from "./workspace-folders";
import { fetchGlobalConfig, updateGlobalPermissions } from "./global-config";
import {
  approvalAuditEntries,
  approvalGrants,
  approvalRecordsLoading,
  clearApprovalAudit,
  deferredEntries,
  fetchAgyHookStatus,
  grantClassLabel,
  grantableClasses,
  installAgyHook,
  isFileGrantClass,
  isSSHGrantClass,
  isWorkspaceDirGrantClass,
  loadApprovalAudit,
  loadApprovalGrants,
  loadDeferred,
  resolveDeferred,
  revokeAllApprovalGrants,
  revokeApprovalGrant,
  uninstallAgyHook,
  workspaceDirGrantName,
  workspaceDirGrantPath,
  type DeferredEntry,
} from "./approval-records";
import { isDestructivePermissionRequest } from "../policy/permission-policy.js";
import { sessionGrantRefusal } from "../policy/opaque-command.js";
import { explainPermissionRequest } from "../policy/approval-reason.js";
import {
  HIGH_RISK_EXEMPTIONS,
  classifyHighRiskRequest,
  isHighRiskExempted,
} from "../policy/high-risk-exemptions.js";

export {
  HIGH_RISK_EXEMPTIONS,
  approvalAuditEntries,
  approvalGrants,
  approvalRecordsLoading,
  classifyHighRiskRequest,
  clearApprovalAudit,
  deferredEntries,
  explainPermissionRequest,
  fetchAgyHookStatus,
  grantClassLabel,
  grantableClasses,
  installAgyHook,
  isDestructivePermissionRequest,
  isFileGrantClass,
  isHighRiskExempted,
  isSSHGrantClass,
  isWorkspaceDirGrantClass,
  isRunnerPermissionID,
  sessionGrantRefusal,
  loadApprovalAudit,
  loadApprovalGrants,
  loadDeferred,
  resolveDeferred,
  revokeAllApprovalGrants,
  revokeApprovalGrant,
  uninstallAgyHook,
  workspaceDirGrantName,
  workspaceDirGrantPath,
  type DeferredEntry,
};

const [approvalPolicy, setApprovalPolicySignal] = createSignal<ApprovalPolicy>({
  mode: appSettings.approvalMode || "auto",
});

export { approvalPolicy };

// Runtimes whose whole process is OS-sandboxed, mirroring runtimeSandboxConfirmed
// in internal/runner/approval_unattended.go. OpenCode only sandboxes its bash
// tool, so it keeps the full-trust rules even in unattended mode.
const UNATTENDED_RUNTIMES = new Set(["claude-code", "antigravity", "gemini-cli", "qoder", "codebuddy", "native"]);

export type UnattendedGap = "runtime" | "isolation";

/** Why unattended mode would not take effect for a session, or null when it does or is off. */
export function unattendedGapFor(
  runtime: string | null | undefined,
  sandboxMode: "local" | "worktree"
): UnattendedGap | null {
  if (appSettings.approvalMode !== "unattended") return null;
  if (!UNATTENDED_RUNTIMES.has(String(runtime || ""))) return "runtime";
  if (sandboxMode !== "worktree") return "isolation";
  return null;
}

function isRuleObject(val: unknown): val is Record<string, any> {
  return Boolean(
    val &&
      typeof val === "object" &&
      !Array.isArray(val) &&
      Object.keys(val as Record<string, unknown>).length > 0
  );
}

function presetRule(
  mode: ApprovalMode,
  tool: "edit" | "webfetch" | "bash"
): "allow" | "smart" | "ask" {
  if (mode === "manual") return "ask";
  if (mode === "smart" && tool === "bash") return "smart";
  return "allow";
}

function applyApprovalPolicy(p: ApprovalPolicy) {
  setApprovalPolicySignal(p);
  updateAppSetting("approvalMode", p.mode); // appSettings.approvalMode serves as the UI cache
  if (appSettings.bashApprovalRule) updateAppSetting("bashApprovalRule", "");
}

// One-time migration: when ~/.hoxi/approval-policy.json does not exist yet,
// build the policy from legacy localStorage settings and OpenCode config strings.
function legacyApprovalPolicy(): ApprovalPolicy {
  const mode = appSettings.approvalMode || "auto";
  const perm = workspace.globalConfig?.permission ?? {};
  const preset = mode === "manual" ? "ask" : "allow";
  const pick = (v: unknown) => ((v === "allow" || v === "ask") && v !== preset ? v : "");
  const presetBash = mode === "manual" ? "ask" : mode === "smart" ? "smart" : "allow";
  const bash =
    appSettings.bashApprovalRule && appSettings.bashApprovalRule !== presetBash
      ? appSettings.bashApprovalRule
      : "";
  return { mode, edit: pick(perm.edit), webfetch: pick(perm.webfetch), bash };
}

let approvalLoadGen = 0;
let approvalMutationSeq = 0;
let pendingApprovalMutations = 0;
let approvalMutationChain: Promise<void> = Promise.resolve();

function enqueueApprovalPolicyUpdate(
  buildNext: (cur: ApprovalPolicy) => ApprovalPolicy
): Promise<void> {
  approvalMutationSeq++;
  pendingApprovalMutations++;
  const run = approvalMutationChain.catch(() => {}).then(async () => {
    try {
      const state = await hoxiAPI.updateApprovalPolicy(buildNext(approvalPolicy()));
      applyApprovalPolicy(state.policy);
    } finally {
      pendingApprovalMutations = Math.max(0, pendingApprovalMutations - 1);
    }
  });
  approvalMutationChain = run.catch(() => {});
  return run;
}

export async function loadApprovalPolicy(): Promise<void> {
  if (pendingApprovalMutations > 0) return;
  const startMutation = approvalMutationSeq;
  const gen = ++approvalLoadGen;
  let state = await hoxiAPI.fetchApprovalPolicy();
  if (gen !== approvalLoadGen || startMutation !== approvalMutationSeq || pendingApprovalMutations > 0) return;
  if (!state.exists) {
    try {
      await fetchGlobalConfig();
    } catch {
      /* use what is cached */
    }
    if (gen !== approvalLoadGen || startMutation !== approvalMutationSeq || pendingApprovalMutations > 0) return;
    state = await hoxiAPI.updateApprovalPolicy(legacyApprovalPolicy());
    if (gen !== approvalLoadGen || startMutation !== approvalMutationSeq || pendingApprovalMutations > 0) return;
  }
  applyApprovalPolicy(state.policy);
}

export async function setApprovalTimeout(seconds: number): Promise<void> {
  return enqueueApprovalPolicyUpdate((cur) => ({ ...cur, approvalTimeoutSeconds: seconds }));
}

export async function setApprovalMode(mode: ApprovalMode): Promise<void> {
  // Switching approval modes clears per-tool overrides while keeping timeout
  // and explicit high-risk exemption selections.
  return enqueueApprovalPolicyUpdate((cur) => ({
    mode,
    ...(cur.approvalTimeoutSeconds ? { approvalTimeoutSeconds: cur.approvalTimeoutSeconds } : {}),
    ...(cur.highRiskExemptions && cur.highRiskExemptions.length > 0
      ? { highRiskExemptions: cur.highRiskExemptions }
      : {}),
  }));
}

export function configuredHighRiskExemptions(
  policy: ApprovalPolicy = approvalPolicy()
): HighRiskExemption[] {
  const list = Array.isArray(policy.highRiskExemptions) ? policy.highRiskExemptions : [];
  return (HIGH_RISK_EXEMPTIONS as HighRiskExemption[]).filter((id) => list.includes(id));
}

export function activeHighRiskExemptions(
  policy: ApprovalPolicy = approvalPolicy()
): HighRiskExemption[] {
  if (policy.mode !== "auto" && policy.mode !== "trusted") return [];
  return configuredHighRiskExemptions(policy);
}

export async function setHighRiskExemptions(exemptions: HighRiskExemption[]): Promise<void> {
  const next = (HIGH_RISK_EXEMPTIONS as HighRiskExemption[]).filter((id) =>
    exemptions.includes(id)
  );
  return enqueueApprovalPolicyUpdate((cur) => {
    const payload: ApprovalPolicy = { ...cur };
    if (next.length > 0) {
      payload.highRiskExemptions = next;
    } else {
      delete payload.highRiskExemptions;
    }
    return payload;
  });
}

export async function toggleHighRiskExemption(
  id: HighRiskExemption,
  enabled: boolean
): Promise<void> {
  return enqueueApprovalPolicyUpdate((cur) => {
    const existing = configuredHighRiskExemptions(cur);
    const next = enabled
      ? Array.from(new Set([...existing, id]))
      : existing.filter((item) => item !== id);
    const ordered = (HIGH_RISK_EXEMPTIONS as HighRiskExemption[]).filter((item) =>
      next.includes(item)
    );
    const payload: ApprovalPolicy = { ...cur };
    if (ordered.length > 0) {
      payload.highRiskExemptions = ordered;
    } else {
      delete payload.highRiskExemptions;
    }
    return payload;
  });
}

export async function clearHighRiskExemptions(): Promise<void> {
  await setHighRiskExemptions([]);
}

export async function updateToolPermissionRule(
  tool: "edit" | "webfetch" | "bash",
  value: "allow" | "smart" | "ask"
): Promise<void> {
  return enqueueApprovalPolicyUpdate((cur) => {
    const v = tool === "bash" ? value : value === "ask" ? "ask" : "allow";
    const preset = presetRule(cur.mode, tool);
    return { ...cur, [tool]: v === preset ? "" : v };
  });
}

export interface EffectivePermissionSummary {
  mode: ApprovalMode;
  edit: "allow" | "ask";
  bash: "allow" | "smart" | "ask";
  webfetch: "allow" | "ask";
  hasCustomToolOverrides: boolean;
}

export function resolveEffectivePermissionSummary(
  mode: ApprovalMode = appSettings.approvalMode || "auto",
  permissionConfig: Record<string, any> | undefined = workspace.globalConfig?.permission,
  policy: ApprovalPolicy = approvalPolicy()
): EffectivePermissionSummary {
  const presetEdit: "allow" | "ask" = mode === "manual" ? "ask" : "allow";
  const presetWebfetch: "allow" | "ask" = mode === "manual" ? "ask" : "allow";
  const presetBash: "allow" | "smart" | "ask" =
    mode === "manual" ? "ask" : mode === "smart" ? "smart" : "allow";

  const activePolicy = policy.mode === mode ? policy : undefined;
  const editCfg = permissionConfig?.edit;
  const webCfg = permissionConfig?.webfetch;
  const bashCfg = permissionConfig?.bash;

  const edit: "allow" | "ask" =
    editCfg === "deny"
      ? "ask"
      : activePolicy?.edit === "allow" || activePolicy?.edit === "ask"
        ? activePolicy.edit
        : presetEdit;

  const webfetch: "allow" | "ask" =
    webCfg === "deny"
      ? "ask"
      : activePolicy?.webfetch === "allow" || activePolicy?.webfetch === "ask"
        ? activePolicy.webfetch
        : presetWebfetch;

  const bash: "allow" | "smart" | "ask" =
    bashCfg === "deny"
      ? "ask"
      : activePolicy?.bash === "allow" ||
          activePolicy?.bash === "smart" ||
          activePolicy?.bash === "ask"
        ? activePolicy.bash
        : presetBash;

  const hasCustomToolOverrides =
    edit !== presetEdit ||
    webfetch !== presetWebfetch ||
    bash !== presetBash ||
    Boolean(activePolicy?.edit || activePolicy?.webfetch || activePolicy?.bash) ||
    isRuleObject(editCfg) ||
    isRuleObject(webCfg) ||
    editCfg === "deny" ||
    webCfg === "deny";

  return {
    mode,
    edit,
    bash,
    webfetch,
    hasCustomToolOverrides,
  };
}

// Requests already answered (here, by another client, or gone upstream). The
// 4s watchdog `listPermissions` snapshot can predate the reply; re-docking it
// flashed the approval card in and out and fired a stray Attention.
const RESOLVED_PERMISSION_LIMIT = 256;
const resolvedPermissionIDs = new Set<string>();

export function markPermissionResolved(id: string): void {
  if (!id) return;
  resolvedPermissionIDs.delete(id);
  resolvedPermissionIDs.add(id);
  if (resolvedPermissionIDs.size > RESOLVED_PERMISSION_LIMIT) {
    const oldest = resolvedPermissionIDs.values().next().value;
    if (oldest) resolvedPermissionIDs.delete(oldest);
  }
  setWorkspace("pendingPermissions", (prev) =>
    prev.some((p) => p.id === id) ? prev.filter((p) => p.id !== id) : prev
  );
}

/** Upstream no longer holds the request: it was already answered elsewhere. */
export function isPermissionGoneError(err: unknown): boolean {
  const msg = String(err);
  return /\bHTTP 404\b/.test(msg) || msg.includes("PermissionNotFound");
}

function addPendingPermissionToStore(req: PermissionRequest) {
  if (resolvedPermissionIDs.has(req.id)) return;
  let added = false;
  setWorkspace("pendingPermissions", (prev) => {
    if (prev.some((p) => p.id === req.id)) return prev;
    added = true;
    return [...prev, req];
  });
  if (added) {
    triggerDesktopNotification("Hoxi", t("approval.title"), {
      sessionID: req.sessionID,
      kind: "attention",
    });
  }
}

export function clearSessionPendingApprovals(sessionID: string): void {
  const clean = sessionID?.trim();
  if (!clean) return;
  const rootID = resolveRootSessionID(clean) || clean;
  const isRoot = clean === rootID;
  const matches = (sid?: string | null) => {
    const target = sid?.trim();
    if (!target) return false;
    return isRoot
      ? target === clean || resolveRootSessionID(target) === clean
      : target === clean || resolveParentSessionID(target) === clean;
  };
  const matchesPerm = (p: PermissionRequest) => {
    const subID =
      typeof p.subagentSessionID === "string" && p.subagentSessionID.trim()
        ? p.subagentSessionID
        : typeof p.metadata?.subagentSessionID === "string"
          ? p.metadata.subagentSessionID
          : undefined;
    if (!isRoot && subID) {
      return matches(subID);
    }
    return matches(p.sessionID) || matches(subID);
  };
  const matchesQuestion = (q: { sessionID: string; subagentSessionID?: string }) => {
    const subID =
      typeof q.subagentSessionID === "string" && q.subagentSessionID.trim()
        ? q.subagentSessionID
        : undefined;
    if (!isRoot && subID) {
      return matches(subID);
    }
    return matches(q.sessionID) || matches(subID);
  };
  if (workspace.pendingPermissions.some(matchesPerm)) {
    setWorkspace("pendingPermissions", (prev) => prev.filter((p) => !matchesPerm(p)));
  }
  if (workspace.pendingQuestions.some(matchesQuestion)) {
    setWorkspace("pendingQuestions", (prev) => prev.filter((q) => !matchesQuestion(q)));
  }
}

export function isActionableApprovalSession(sessionID?: string | null): boolean {
  const clean = sessionID?.trim();
  if (!clean) return false;
  if (isSessionDeleted(clean) || isSessionIDArchived(clean)) return false;
  const rootID = resolveRootSessionID(clean) || clean;
  if (isSessionDeleted(rootID) || isSessionIDArchived(rootID)) return false;
  const found = workspace.sessions.find((s) => s.id === rootID || s.id === clean);
  if (found && isSessionArchived(found)) return false;
  return true;
}

export function handleIncomingPermissionRequest(req: PermissionRequest): void {
  if (!req?.id || resolvedPermissionIDs.has(req.id) || !isActionableApprovalSession(req.sessionID)) {
    return;
  }
  addPendingPermissionToStore(req); // Dock only; auto-approval happens in the Go gate
}

// Approvals waiting on a session in another project are invisible to a query
// scoped to the active project, so the refresh also covers the directories of
// sessions that are still running.
export function permissionSyncScopes(primary?: string): string[] {
  const scopes = new Set<string>();
  const add = (value?: string | null) => {
    const clean = normalizeFolderPath(value);
    if (!clean) return;
    scopes.add(clean);
    const wtIdx = clean.indexOf("/.hoxi/worktrees/");
    if (wtIdx > 0) scopes.add(clean.slice(0, wtIdx));
  };
  add(primary);
  add(workspace.rootDir);
  for (const [sid, status] of Object.entries(workspace.statusBySession)) {
    if (status?.type === "busy" || status?.type === "retry") add(sessionDirectory(sid));
  }
  return Array.from(scopes);
}

export function explicitSessionDirectory(sessionID?: string | null): string | undefined {
  if (!sessionID) return undefined;
  const direct =
    workspace.worktreeBySession[sessionID]?.directory ||
    workspace.sessions.find((s) => s.id === sessionID)?.directory ||
    workspace.sessionIndex[sessionID]?.directory;
  return normalizeFolderPath(direct) || undefined;
}

export interface ApprovalRequestScope {
  sessionID?: string;
  subagentSessionID?: string;
  directory?: string;
  surface?: "code" | "work";
  metadata?: Record<string, any>;
}

/** Explicit directory carried by an approval/question or its indexed session (never falls back to active rootDir). */
export function approvalRequestDirectory(
  req: ApprovalRequestScope | null | undefined
): string | undefined {
  if (!req) return undefined;
  const directDir = normalizeFolderPath(
    typeof req.directory === "string" ? req.directory : undefined
  );
  if (directDir) return directDir;
  const cleanMetaDir = normalizeFolderPath(
    typeof req.metadata?.directory === "string" ? req.metadata.directory : undefined
  );
  if (cleanMetaDir) return cleanMetaDir;
  const sid = req.sessionID?.trim();
  const subID =
    (typeof req.subagentSessionID === "string" && req.subagentSessionID.trim()) ||
    (typeof req.metadata?.subagentSessionID === "string" && req.metadata.subagentSessionID.trim()) ||
    undefined;
  const rootID = sid ? resolveRootSessionID(sid) || sid : undefined;
  const knownSessionDir =
    explicitSessionDirectory(sid) ||
    explicitSessionDirectory(subID) ||
    explicitSessionDirectory(rootID);
  if (knownSessionDir) return knownSessionDir;
  const cleanMetaCwd = normalizeFolderPath(
    typeof req.metadata?.cwd === "string" ? req.metadata.cwd : undefined
  );
  return cleanMetaCwd || undefined;
}

/** Resolves whether a pending permission or question belongs to the "code" or "work" surface. */
export function resolveApprovalRequestSurface(
  req: ApprovalRequestScope | null | undefined
): "code" | "work" {
  if (!req) return "code";
  const explicit =
    req.surface === "work" || req.surface === "code"
      ? req.surface
      : req.metadata?.surface === "work" || req.metadata?.surface === "code"
        ? (req.metadata.surface as "code" | "work")
        : undefined;
  if (explicit) return explicit;
  const sid = req.sessionID?.trim();
  const subID =
    (typeof req.subagentSessionID === "string" && req.subagentSessionID.trim()) ||
    (typeof req.metadata?.subagentSessionID === "string" && req.metadata.subagentSessionID.trim()) ||
    undefined;
  const rootID = sid ? resolveRootSessionID(sid) || sid : undefined;
  for (const candidateID of [sid, rootID, subID]) {
    if (!candidateID) continue;
    const live = workspace.sessions.find((s) => s.id === candidateID);
    if (live?.surface === "work" || live?.surface === "code") return live.surface;
    const idx = indexedSession(candidateID);
    if (idx?.surface === "work" || idx?.surface === "code") return idx.surface;
  }
  const dir = approvalRequestDirectory(req);
  if (dir) return isWorkSurfacePath(dir) ? "work" : "code";
  return resolveSessionSurface({ id: rootID || sid });
}

export type PendingAttentionItem =
  | {
      kind: "permission";
      key: string;
      id: string;
      sessionID: string;
      subagentSessionID?: string;
      rootSessionID: string;
      directory?: string;
      surface: "code" | "work";
      request: PermissionRequest;
    }
  | {
      kind: "question";
      key: string;
      id: string;
      sessionID: string;
      subagentSessionID?: string;
      rootSessionID: string;
      directory?: string;
      surface: "code" | "work";
      request: QuestionRequest;
    };

export interface PendingAttentionQuery {
  surface?: "code" | "work";
  sessionID?: string;
  excludeRootSessionID?: string | null;
}

/** Collects actionable pending permissions and questions matching the requested scope. */
export function collectActionableAttentionItems(
  options: PendingAttentionQuery = {}
): PendingAttentionItem[] {
  if (workspace.pendingPermissions.length === 0 && workspace.pendingQuestions.length === 0) {
    return [];
  }
  const targetSession = options.sessionID?.trim() || "";
  const targetRoot = targetSession ? resolveRootSessionID(targetSession) || targetSession : "";
  const targetIsRoot = Boolean(targetSession && targetSession === targetRoot);
  const excludedRoot = options.excludeRootSessionID?.trim() || "";

  const matchesScope = (
    reqSurface: "code" | "work",
    sid: string,
    rootID: string,
    subID?: string
  ): boolean => {
    if (options.surface && reqSurface !== options.surface) return false;
    if (excludedRoot && rootID === excludedRoot) return false;
    if (!targetSession) return true;
    if (targetIsRoot) {
      return rootID === targetSession || sid === targetSession || subID === targetSession;
    }
    return subID === targetSession || sid === targetSession;
  };

  const items: PendingAttentionItem[] = [];
  for (const p of workspace.pendingPermissions) {
    if (!p?.id || !isActionableApprovalSession(p.sessionID)) continue;
    const reqSurface = resolveApprovalRequestSurface(p);
    const rootID = resolveRootSessionID(p.sessionID) || p.sessionID;
    const explicitSub =
      (typeof p.subagentSessionID === "string" && p.subagentSessionID.trim()) ||
      (typeof p.metadata?.subagentSessionID === "string" && p.metadata.subagentSessionID.trim()) ||
      undefined;
    const subID = explicitSub || (p.sessionID !== rootID ? p.sessionID : undefined);
    if (!matchesScope(reqSurface, p.sessionID, rootID, subID)) continue;
    items.push({
      kind: "permission",
      key: `perm:${p.id}`,
      id: p.id,
      sessionID: p.sessionID,
      subagentSessionID: subID,
      rootSessionID: rootID,
      directory: approvalRequestDirectory(p),
      surface: reqSurface,
      request: p,
    });
  }
  for (const q of workspace.pendingQuestions) {
    if (!q?.id || !isActionableApprovalSession(q.sessionID)) continue;
    const reqSurface = resolveApprovalRequestSurface(q);
    const rootID = resolveRootSessionID(q.sessionID) || q.sessionID;
    const explicitSub =
      typeof q.subagentSessionID === "string" && q.subagentSessionID.trim()
        ? q.subagentSessionID.trim()
        : undefined;
    const subID = explicitSub || (q.sessionID !== rootID ? q.sessionID : undefined);
    if (!matchesScope(reqSurface, q.sessionID, rootID, subID)) continue;
    items.push({
      kind: "question",
      key: `q:${q.id}`,
      id: q.id,
      sessionID: q.sessionID,
      subagentSessionID: subID,
      rootSessionID: rootID,
      directory: approvalRequestDirectory(q),
      surface: reqSurface,
      request: q,
    });
  }
  return items;
}

export function resolvePermissionDirectory(req: PermissionRequest): string | undefined {
  const explicit = approvalRequestDirectory(req);
  if (explicit) return explicit;
  const rootID = resolveRootSessionID(req.sessionID) || req.sessionID;
  const sessionDir = normalizeFolderPath(sessionDirectory(req.sessionID));
  if (sessionDir) return sessionDir;
  const indexed = workspace.sessionIndex[req.sessionID] || workspace.sessionIndex[rootID];
  if (indexed) {
    if (indexed.projectID && workspace.activeProjectID && indexed.projectID !== workspace.activeProjectID) {
      return undefined;
    }
    if (!indexed.projectID && !workspace.sessions.some((s) => s.id === req.sessionID || s.id === rootID)) {
      return undefined;
    }
  }
  return normalizeFolderPath(workspace.rootDir) || undefined;
}

export function isDirectoryInScopes(dir: string | undefined, scopes: Set<string>): boolean {
  if (!dir) return false;
  if (scopes.has(dir)) return true;
  const wtIdx = dir.indexOf("/.hoxi/worktrees/");
  if (wtIdx > 0 && scopes.has(dir.slice(0, wtIdx))) return true;
  for (const scope of scopes) {
    if (scope && dir.startsWith(scope + "/")) return true;
  }
  return false;
}

const inFlightPermissionsByScope = new Map<string, Promise<PermissionRequest[]>>();

function fetchPermissionsSingleflight(scope: string): Promise<PermissionRequest[]> {
  const existing = inFlightPermissionsByScope.get(scope);
  if (existing) return existing;
  const req = hoxiAPI.listPermissions(scope).finally(() => {
    if (inFlightPermissionsByScope.get(scope) === req) {
      inFlightPermissionsByScope.delete(scope);
    }
  });
  inFlightPermissionsByScope.set(scope, req);
  return req;
}

export async function syncPendingPermissions(directory?: string): Promise<void> {
  const scopes = permissionSyncScopes(directory);
  try {
    const results = await Promise.allSettled(
      scopes.map((scope) => fetchPermissionsSingleflight(scope))
    );
    const merged = new Map<string, PermissionRequest>();
    const answeredScopes = new Set<string>();
    results.forEach((res, index) => {
      if (res.status !== "fulfilled" || !Array.isArray(res.value)) return;
      answeredScopes.add(scopes[index]);
      for (const req of res.value) if (req?.id) merged.set(req.id, req);
    });
    if (answeredScopes.size === 0) return;
    const remoteIDs = new Set(merged.keys());
    if (workspace.pendingPermissions.length > 0) {
      // A snapshot only speaks for the directories it was taken in. Requests
      // from projects we did not query must survive; otherwise switching
      // projects would drop approvals that are still waiting on the user.
      setWorkspace("pendingPermissions", (prev) =>
        prev.filter(
          (p) =>
            isActionableApprovalSession(p?.sessionID) &&
            (remoteIDs.has(p.id) ||
              !isDirectoryInScopes(resolvePermissionDirectory(p), answeredScopes))
        )
      );
    }
    for (const req of merged.values()) {
      handleIncomingPermissionRequest(req);
    }
  } catch {
    /* ignore if endpoint not ready */
  }
}

export type PermissionReplyMode = "once" | "always" | "reject";

/**
 * Answers a docked permission request from the approval card. Selected rule
 * patterns are merged into `permission.<tool>` first (OpenCode only; runner
 * rules live in the Go gate). A reject note travels with the reply as the
 * rejection reason across both Runner and OpenCode without triggering a new turn.
 */
export async function replyPermissionRequest(
  req: PermissionRequest,
  mode: PermissionReplyMode,
  options: { rules?: Record<string, "allow" | "deny">; note?: string; grantClass?: boolean } = {}
): Promise<void> {
  const dir = resolvePermissionDirectory(req);
  const runner = isRunnerPermissionID(req.id);
  const rules = Object.entries(options.rules ?? {});
  if (!runner && rules.length > 0) {
    try {
      await updateGlobalPermissions({ [req.permission || "bash"]: Object.fromEntries(rules) });
    } catch (err) {
      console.warn("failed to persist custom permission rules:", err);
    }
  }
  const note = (options.note ?? "").trim();
  try {
    await hoxiAPI.replyPermission(
      req.id,
      mode,
      dir,
      mode === "reject" && note ? note : undefined,
      options.grantClass && mode === "once"
    );
  } catch (err) {
    if (isPermissionGoneError(err)) {
      markPermissionResolved(req.id);
      return;
    }
    throw err;
  }
  markPermissionResolved(req.id);
  if (mode === "always" || options.grantClass) {
    void loadApprovalGrants();
  }
  void loadApprovalAudit();
}
