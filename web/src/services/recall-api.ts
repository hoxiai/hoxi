// web/src/services/recall-api.ts
import { requestJSON } from "./http";

export interface RecallResult {
  sessionID: string;
  title: string;
  directory?: string;
  runtime?: string;
  role?: string;
  snippet: string;
  score: number;
  updatedAt: number;
  createdAt?: number;
}

export interface RecallSearchResponse {
  directory: string;
  query: string;
  results: RecallResult[];
  sessions: number;
  indexedAt: number;
}

export async function searchSessionRecall(
  directories: string | string[],
  query: string,
  limit = 8,
  signal?: AbortSignal
): Promise<RecallSearchResponse> {
  const list = (Array.isArray(directories) ? directories : [directories])
    .map((d) => d.trim())
    .filter(Boolean);
  const params = new URLSearchParams();
  for (const dir of list) {
    params.append("directory", dir);
  }
  params.set("q", query);
  params.set("limit", String(limit));
  return requestJSON<RecallSearchResponse>(`/api/hoxi/recall/search?${params.toString()}`, { signal });
}
