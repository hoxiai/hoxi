// web/src/store/approval-records.ts
import { createSignal } from "solid-js";
import { t } from "../i18n";
import {
  hoxiAPI,
  runnerAPI,
  type ApprovalAuditEntry,
  type ApprovalGrant,
} from "../services/api";
import type { AgyHookStatus } from "../services/runner-api";
import type { PermissionRequest } from "../services/sse-types";

const [approvalGrants, setApprovalGrants] = createSignal<ApprovalGrant[]>([]);
const [approvalAuditEntries, setApprovalAuditEntries] = createSignal<ApprovalAuditEntry[]>([]);
const [approvalRecordsLoading, setApprovalRecordsLoading] = createSignal(false);

export { approvalAuditEntries, approvalGrants, approvalRecordsLoading };

/**
 * Classes of recoverable work Go offers for a session grant on this request
 * ("本会话内此类都允许"); empty when the request can only be allowed once.
 */
export function grantableClasses(req: Partial<PermissionRequest> & Record<string, any>): string[] {
  const raw = req?.metadata?.hoxiGrantClasses;
  return Array.isArray(raw) ? raw.filter((c): c is string => typeof c === "string") : [];
}

const FILE_GRANT_PREFIX = "file:";
const WORKSPACE_DIR_GRANT_PREFIX = "workspace-dir:";
const SSH_HOST_GRANT_PREFIX = "ssh:";
const SSH_PROFILE_GRANT_PREFIX = "ssh-profile:";

/** A grant for one exact protected file (internal/runner/shellpolicy/file_grants.go). */
export function isFileGrantClass(cls: string): boolean {
  return cls.startsWith(FILE_GRANT_PREFIX) && cls.length > FILE_GRANT_PREFIX.length;
}

/** A session grant allowing routine edits inside one configured sibling workspace folder. */
export function isWorkspaceDirGrantClass(cls: string): boolean {
  return cls.startsWith(WORKSPACE_DIR_GRANT_PREFIX) && cls.length > WORKSPACE_DIR_GRANT_PREFIX.length;
}

export function workspaceDirGrantPath(cls: string): string {
  return isWorkspaceDirGrantClass(cls) ? cls.slice(WORKSPACE_DIR_GRANT_PREFIX.length) : "";
}

export function workspaceDirGrantName(cls: string): string {
  const dir = workspaceDirGrantPath(cls).replace(/[\\/]+$/, "");
  if (!dir) return "";
  const parts = dir.split(/[\\/]/).filter(Boolean);
  return parts[parts.length - 1] || dir;
}

/** A session grant for one remote SSH host or named hoxi_data SSH profile. */
export function isSSHGrantClass(cls: string): boolean {
  return (
    (cls.startsWith(SSH_HOST_GRANT_PREFIX) && cls.length > SSH_HOST_GRANT_PREFIX.length) ||
    (cls.startsWith(SSH_PROFILE_GRANT_PREFIX) && cls.length > SSH_PROFILE_GRANT_PREFIX.length)
  );
}

export function grantClassLabel(cls: string): string {
  if (isFileGrantClass(cls)) {
    return t("approval.grantClassFileEdit", { path: cls.slice(FILE_GRANT_PREFIX.length) });
  }
  if (isWorkspaceDirGrantClass(cls)) {
    return t("approval.grantClassWorkspaceDir", { path: workspaceDirGrantPath(cls) });
  }
  if (cls.startsWith(SSH_HOST_GRANT_PREFIX) && cls.length > SSH_HOST_GRANT_PREFIX.length) {
    return t("approval.grantClassSSHHost", { host: cls.slice(SSH_HOST_GRANT_PREFIX.length) });
  }
  if (cls.startsWith(SSH_PROFILE_GRANT_PREFIX) && cls.length > SSH_PROFILE_GRANT_PREFIX.length) {
    return t("approval.grantClassSSHProfile", { profile: cls.slice(SSH_PROFILE_GRANT_PREFIX.length) });
  }
  switch (cls) {
    case "temp-delete":
      return t("approval.grantClassTempDelete");
    case "dir-delete":
      return t("approval.grantClassDirDelete");
    case "git-discard":
      return t("approval.grantClassGitDiscard");
    case "inline-script":
      return t("approval.grantClassInlineScript");
    default:
      return cls;
  }
}

export async function loadApprovalGrants(sessionID?: string): Promise<ApprovalGrant[]> {
  try {
    const list = await hoxiAPI.listApprovalGrants(sessionID ? { sessionID } : undefined);
    setApprovalGrants(list);
    return list;
  } catch {
    return approvalGrants();
  }
}

export async function revokeApprovalGrant(id: string): Promise<void> {
  if (!id) return;
  const res = await hoxiAPI.revokeApprovalGrants({ id });
  setApprovalGrants(res.grants);
}

export async function revokeAllApprovalGrants(sessionID?: string): Promise<void> {
  const res = await hoxiAPI.revokeApprovalGrants(sessionID ? { sessionID } : { all: true });
  setApprovalGrants(res.grants);
}

export async function loadApprovalAudit(limit = 200): Promise<ApprovalAuditEntry[]> {
  setApprovalRecordsLoading(true);
  try {
    const list = await hoxiAPI.listApprovalAudit({ limit });
    setApprovalAuditEntries(list);
    return list;
  } catch {
    return approvalAuditEntries();
  } finally {
    setApprovalRecordsLoading(false);
  }
}

export interface DeferredEntry {
  id: string;
  sessionID: string;
  category?: string;
  command: string;
  reason?: string;
  createdAt: number;
  resolved?: boolean;
}

const [deferredEntries, setDeferredEntries] = createSignal<DeferredEntry[]>([]);
export { deferredEntries };

export async function loadDeferred(): Promise<void> {
  try {
    setDeferredEntries(await hoxiAPI.listDeferred());
  } catch {
    /* desktop-only */
  }
}

export async function resolveDeferred(id: string): Promise<void> {
  await hoxiAPI.resolveDeferred(id);
  await loadDeferred();
}

export async function clearApprovalAudit(): Promise<void> {
  await hoxiAPI.clearApprovalAudit();
  setApprovalAuditEntries([]);
}

export function fetchAgyHookStatus(): Promise<AgyHookStatus> {
  return runnerAPI.getAgyHookStatus();
}

export function installAgyHook(): Promise<AgyHookStatus> {
  return runnerAPI.installAgyHook();
}

export function uninstallAgyHook(): Promise<AgyHookStatus> {
  return runnerAPI.uninstallAgyHook();
}
