// web/src/store/approval-records.ts
import { createSignal } from "solid-js";
import { t } from "../i18n";
import type { TxKey } from "../i18n/types";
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

const reasonLabels: Record<string, TxKey> = {
  doom_loop: "approval.reasonDoomLoop", computer_use: "approval.reasonComputerUse", hoxi_computer: "approval.reasonComputerUse",
  unsandboxed: "approval.reasonUnsandboxed", secret_read: "approval.reasonSecretRead", protected_path: "approval.reasonProtectedPath",
  privilege_or_process: "approval.reasonPrivilegeOrProcess", publish_or_force_push: "approval.reasonPublishOrForcePush",
  pipe_to_shell: "approval.reasonPipeToShell", destructive_delete: "approval.reasonDestructiveDelete",
  external_tool: "approval.reasonExternalTool", external_path: "approval.reasonExternalPath",
  external_workspace_folder_edit: "approval.reasonExternalWorkspaceFolderEdit", external_worktree_edit: "approval.reasonExternalWorktreeEdit",
  external_workspace_edit: "approval.reasonExternalWorkspaceEdit", high_risk: "approval.reasonHighRisk",
  inline_script: "approval.reasonInlineScript", opaque_shell: "approval.reasonOpaqueShell", remote_ssh: "approval.reasonRemoteSSH",
  production_ssh: "approval.reasonProductionSSH",
  mode_policy: "approval.reasonModePolicy", command_rule: "approval.reasonCommandRule", path_scope: "approval.reasonPathScope",
  project_sdk: "approval.reasonProjectSDK", project_script: "approval.reasonProjectScript", build_probe: "approval.reasonBuildProbe",
  dynamic_executable_path: "approval.reasonDynamicExecutable", unverified_target: "approval.reasonUnverifiedTarget",
  shell_parse_failed: "approval.reasonShellParse", protected_control: "approval.reasonProtectedControl",
  structural_floor: "approval.reasonStructural", explicit_project_rule: "approval.reasonExplicitRule",
  env_secrets: "approval.highRiskEnvSecretsLabel", system_credentials: "approval.highRiskSystemCredentialsLabel",
  credential_egress: "approval.highRiskCredentialEgressLabel", publish_deploy: "approval.highRiskPublishDeployLabel",
  git_force_push: "approval.highRiskGitForcePushLabel", privilege_system: "approval.highRiskPrivilegeSystemLabel",
  process_control: "approval.highRiskProcessControlLabel", dynamic_exec: "approval.highRiskDynamicExecLabel",
  patch_secret: "approval.reasonSecretRead", patch_protected: "approval.reasonProtectedPath", patch_remove: "approval.patchRemovesFile",
  patch_policy: "approval.reasonModePolicy", patch_external: "approval.reasonExternalPath", video_read: "timeline.videoReadApproval",
  hoxi_music: "approval.audioGenerationOnce", hoxi_sound: "approval.audioGenerationOnce", hoxi_schedule: "approval.reasonExternalTool",
  mcp_guard: "approval.reasonMcpGuard", hoxi_mcp_guard: "approval.reasonMcpGuard",
};

export function approvalReasonLabel(category?: string): string {
  if (typeof category !== "string") return "";
  return category.split(",").filter((code) => Object.hasOwn(reasonLabels, code))
    .map((code) => t(reasonLabels[code])).join(t("approval.grantClassSeparator"));
}

export function approvalStats(entries: ApprovalAuditEntry[]) {
  const reasons = new Map<string, number>();
  let manual = 0, reused = 0, exempt = 0;
  for (const row of entries) {
    if (["desktop", "tunnel", "lan", "relay"].includes(row.source)) {
      manual++;
      if (row.category && approvalReasonLabel(row.category)) reasons.set(row.category, (reasons.get(row.category) ?? 0) + 1);
    } else if (row.source === "project_grant" || row.source === "grant") reused++;
    else if (row.source === "exemption") exempt++;
  }
  return { manual, reused, exempt, top: [...reasons].sort((a,b) => b[1] - a[1]).slice(0, 3) };
}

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

let auditGeneration = 0;
export async function loadApprovalAudit(limit = 200): Promise<ApprovalAuditEntry[]> {
  const generation = ++auditGeneration;
  setApprovalRecordsLoading(true);
  try {
    const list = await hoxiAPI.listApprovalAudit({ limit });
    if (generation === auditGeneration) setApprovalAuditEntries(list);
    return list;
  } catch {
    return approvalAuditEntries();
  } finally {
    if (generation === auditGeneration) setApprovalRecordsLoading(false);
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
  ++auditGeneration;
  setApprovalRecordsLoading(false);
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
