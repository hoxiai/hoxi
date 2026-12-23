// web/src/services/side-chat-api.ts
// REST client for read-only Side Chat answers beside an active session.
import { requestJSON } from "./http";

export interface SideChatHistoryItem {
  question: string;
  answer: string;
}

export interface SideChatRequestPayload {
  question: string;
  quote?: string;
  history?: SideChatHistoryItem[];
  providerID?: string;
  modelID?: string;
  runtime?: string;
  maxBytes?: number;
}

export interface SideChatSnapshotMeta {
  tier: number;
  turnsIncluded: number;
  totalTurns: number;
  bytes: number;
}

export interface SideChatResponse {
  answer: string;
  providerID: string;
  modelID: string;
  durationMs: number;
  snapshot: SideChatSnapshotMeta;
}

export function askSideChat(
  sessionID: string,
  directory: string | undefined,
  payload: SideChatRequestPayload,
  signal?: AbortSignal
): Promise<SideChatResponse> {
  const qs = directory ? `?directory=${encodeURIComponent(directory)}` : "";
  return requestJSON<SideChatResponse>(
    `/api/hoxi/sessions/${encodeURIComponent(sessionID)}/side-chat${qs}`,
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload),
      signal,
    }
  );
}
