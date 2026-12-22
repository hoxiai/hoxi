// web/src/services/delegations-api.ts
import { requestJSON } from "./http";

export type DelegationStatus = "running" | "awaiting" | "completed" | "error";

export interface DelegationItem {
  id: string;
  sourceSessionID: string;
  sourceProjectID?: string;
  sourceWorkspaceName?: string;
  sourceWorkspaceColor?: string;
  sourceDirectory: string;
  sourceSessionTitle?: string;
  sourceMessageID?: string;
  sourceMissing?: boolean;
  targetSessionID: string;
  targetProjectID?: string;
  targetWorkspaceName?: string;
  targetWorkspaceColor?: string;
  targetDirectory: string;
  targetSessionTitle?: string;
  targetMissing?: boolean;
  title: string;
  prompt: string;
  contextNote?: string;
  sandboxMode?: "worktree" | "local" | string;
  runtime?: string;
  providerID?: string;
  modelID?: string;
  status: DelegationStatus;
  resultSummary?: string;
  error?: string;
  sentBackAt?: number;
  createdAt: number;
  updatedAt: number;
  completedAt?: number;
}

export interface CreateDelegationRequest {
  sourceSessionID: string;
  sourceMessageID?: string;
  targetProjectID?: string;
  targetDirectory?: string;
  title?: string;
  prompt: string;
  contextNote?: string;
  sandboxMode?: "worktree" | "local";
  runtime?: string;
  providerID?: string;
  modelID?: string;
}

export interface SessionDelegationsResponse {
  sessionID: string;
  incoming?: DelegationItem | null;
  outgoing: DelegationItem[];
}

export async function fetchSessionDelegations(
  sessionID: string
): Promise<SessionDelegationsResponse> {
  return requestJSON<SessionDelegationsResponse>(
    `/api/hoxi/delegations?session=${encodeURIComponent(sessionID)}`
  );
}

export async function fetchDelegation(id: string): Promise<DelegationItem> {
  return requestJSON<DelegationItem>(
    `/api/hoxi/delegations/${encodeURIComponent(id)}`
  );
}

export async function createDelegation(
  request: CreateDelegationRequest
): Promise<DelegationItem> {
  return requestJSON<DelegationItem>("/api/hoxi/delegations", {
    method: "POST",
    body: JSON.stringify(request),
  });
}

export async function markDelegationSentBack(id: string): Promise<DelegationItem> {
  return requestJSON<DelegationItem>(
    `/api/hoxi/delegations/${encodeURIComponent(id)}/mark-sent-back`,
    { method: "POST" }
  );
}

export async function deleteDelegation(
  id: string
): Promise<{ deleted: boolean; id: string }> {
  return requestJSON<{ deleted: boolean; id: string }>(
    `/api/hoxi/delegations/${encodeURIComponent(id)}`,
    { method: "DELETE" }
  );
}
