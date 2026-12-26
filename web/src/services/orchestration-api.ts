// web/src/services/orchestration-api.ts
import { requestJSON } from "./http";

export type ConvoyTaskStatus =
  | "queued"
  | "running"
  | "succeeded"
  | "failed"
  | "blocked"
  | "cancelled";

export type ConvoyFinalizeStatus = "" | "pending" | "dispatched" | "skipped" | "failed";

export type ConvoyFinalizeTurnStatus = "" | "running" | "completed" | "failed";

export interface ConvoyTaskSpec {
  id: string;
  title?: string;
  prompt: string;
  /** Optional delegated subagent/agent ID (e.g. `review`, `explore`, `general`, or custom). */
  agent?: string;
  /** Optional resolved additional workspace folder root assigned by the backend. */
  workspaceDir?: string;
  /** Optional target directory (relative to plan directory or an additional workspace folder). */
  directory?: string;
  /** Optional target file/directory paths this task modifies. */
  targetPaths?: string[];
  dependsOn?: string[];
}

export interface ConvoyTaskState extends ConvoyTaskSpec {
  status: ConvoyTaskStatus;
  sessionID?: string;
  summary?: string;
  error?: string;
  startedAt?: number;
  endedAt?: number;
}

export interface ConvoyPlan {
  id: string;
  parentSessionID?: string;
  title: string;
  directory: string;
  baseCommits?: Record<string, string>;
  mode?: string;
  provider?: string;
  model?: string;
  concurrency: number;
  /** True when every task runs in its own git worktree (false: shared folder, serial). */
  isolated?: boolean;
  autoFinalize?: boolean;
  autoMerge?: boolean;
  epoch?: number;
  status: ConvoyTaskStatus;
  finalizeStatus?: ConvoyFinalizeStatus;
  finalizeMessageID?: string;
  finalizeTurnStatus?: ConvoyFinalizeTurnStatus;
  finalizeTurnError?: string;
  finalizeCompletedAt?: number;
  finalizedEpoch?: number;
  finalizedAt?: number;
  finalizeError?: string;
  mergeError?: string;
  tasks: ConvoyTaskState[];
  createdAt: number;
  updatedAt: number;
  mergedAt?: number;
  error?: string;
}

export interface ConvoyPlanRequest {
  directory: string;
  parentSessionID?: string;
  title?: string;
  mode?: string;
  model?: string;
  providerID?: string;
  provider?: string;
  concurrency: number;
  autoFinalize?: boolean;
  autoMerge?: boolean;
  tasks: ConvoyTaskSpec[];
}

export interface ConvoyAppendTasksRequest {
  tasks: Array<Omit<ConvoyTaskSpec, "id"> & { id?: string }>;
  concurrency?: number;
}

export interface ConvoyDraftRequest {
  directory: string;
  parentSessionID?: string;
  goal: string;
  locale?: string;
  providerID?: string;
  modelID?: string;
  maxTasks?: number;
}

export async function draftConvoyPlan(request: ConvoyDraftRequest): Promise<ConvoyPlanRequest> {
  return requestJSON<ConvoyPlanRequest>("/api/hoxi/orchestration/draft", {
    method: "POST",
    body: JSON.stringify(request),
  });
}

export async function createConvoyPlan(request: ConvoyPlanRequest): Promise<ConvoyPlan> {
  return requestJSON<ConvoyPlan>("/api/hoxi/orchestration/plans", {
    method: "POST",
    body: JSON.stringify(request),
  });
}

export async function appendConvoyPlanTasks(
  planID: string,
  request: ConvoyAppendTasksRequest
): Promise<ConvoyPlan> {
  return requestJSON<ConvoyPlan>(
    `/api/hoxi/orchestration/plans/${encodeURIComponent(planID)}/tasks`,
    {
      method: "POST",
      body: JSON.stringify(request),
    }
  );
}

export async function fetchConvoyPlans(directory: string): Promise<ConvoyPlan[]> {
  const query = directory ? `?directory=${encodeURIComponent(directory)}` : "";
  return requestJSON<ConvoyPlan[]>(`/api/hoxi/orchestration/plans${query}`);
}

export async function fetchConvoyPlansForSession(sessionID: string): Promise<ConvoyPlan[]> {
  return requestJSON<ConvoyPlan[]>(
    `/api/hoxi/orchestration/plans?session=${encodeURIComponent(sessionID)}`
  );
}

export async function fetchConvoyPlan(planID: string): Promise<ConvoyPlan> {
  return requestJSON<ConvoyPlan>(`/api/hoxi/orchestration/plans/${encodeURIComponent(planID)}`);
}

export async function cancelConvoyPlan(planID: string): Promise<ConvoyPlan> {
  return requestJSON<ConvoyPlan>(
    `/api/hoxi/orchestration/plans/${encodeURIComponent(planID)}/cancel`,
    { method: "POST" }
  );
}

export async function retryConvoyPlan(planID: string): Promise<ConvoyPlan> {
  return requestJSON<ConvoyPlan>(
    `/api/hoxi/orchestration/plans/${encodeURIComponent(planID)}/retry`,
    { method: "POST" }
  );
}

export async function mergeConvoyPlan(planID: string, sessionID?: string): Promise<ConvoyPlan> {
  return requestJSON<ConvoyPlan>(
    `/api/hoxi/orchestration/plans/${encodeURIComponent(planID)}/merge`,
    {
      method: "POST",
      body: JSON.stringify(sessionID ? { sessionID } : {}),
    }
  );
}

export type ConvoyScopeErrorCode =
  | "outside_workspace"
  | "unattended_cross_root"
  | "restricted_session"
  | "path_not_found"
  | "forbidden_path"
  | "invalid_path";

export interface ConvoyScopeIssue {
  code: ConvoyScopeErrorCode;
  taskID?: string;
  path?: string;
  suggestedRoot?: string;
  message?: string;
}

export interface ConvoyScopeErrorPayload {
  error: string;
  code: ConvoyScopeErrorCode;
  taskID?: string;
  path?: string;
  suggestedRoot?: string;
  issues: ConvoyScopeIssue[];
}

export interface ConvoyScopeNormalizeTaskInput {
  id?: string;
  directory?: string;
  targetPaths?: string[];
}

export interface ConvoyScopeNormalizeRequest {
  directory: string;
  parentSessionID?: string;
  tasks: ConvoyScopeNormalizeTaskInput[];
}

export interface ConvoyScopeNormalizeTaskOutput {
  workspaceDir?: string;
  directory?: string;
  targetPaths?: string[];
  valid: boolean;
  errorCode?: ConvoyScopeErrorCode;
  errorPath?: string;
  suggestedRoot?: string;
}

export interface ConvoyScopeNormalizeResponse {
  directory: string;
  tasks: ConvoyScopeNormalizeTaskOutput[];
}

export async function normalizeConvoyScope(
  request: ConvoyScopeNormalizeRequest
): Promise<ConvoyScopeNormalizeResponse> {
  return requestJSON<ConvoyScopeNormalizeResponse>("/api/hoxi/orchestration/normalize-scope", {
    method: "POST",
    body: JSON.stringify(request),
  });
}
