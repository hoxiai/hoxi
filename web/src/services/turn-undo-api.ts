// web/src/services/turn-undo-api.ts
import { requestJSON } from "./http";

export type TurnUndoAction = "modify" | "delete" | "restore";

export interface TurnUndoFilePreview {
  path: string;
  action: TurnUndoAction;
  additions: number;
  deletions: number;
  digest: string;
}

export interface TurnUndoConflict {
  path?: string;
  code: string;
  reason: string;
}

export interface TurnUndoPreviewResponse {
  sessionID: string;
  messageID: string;
  turnIndex: number;
  canApply: boolean;
  files: TurnUndoFilePreview[];
  conflicts: TurnUndoConflict[];
  expectedDigests: Record<string, string>;
}

export interface TurnUndoApplyResponse {
  applied: boolean;
  sessionID: string;
  messageID: string;
  turnIndex: number;
  files: TurnUndoFilePreview[];
}

export const turnUndoAPI = {
  preview(
    sessionID: string,
    messageID: string,
    directory?: string,
  ): Promise<TurnUndoPreviewResponse> {
    const qs = directory ? `?directory=${encodeURIComponent(directory)}` : "";
    return requestJSON<TurnUndoPreviewResponse>(
      `/api/hoxi/sessions/${encodeURIComponent(sessionID)}/turn-undo-preview${qs}`,
      {
        method: "POST",
        body: JSON.stringify({ messageID }),
      },
    );
  },

  apply(
    sessionID: string,
    messageID: string,
    expectedDigests: Record<string, string>,
    directory?: string,
  ): Promise<TurnUndoApplyResponse> {
    const qs = directory ? `?directory=${encodeURIComponent(directory)}` : "";
    return requestJSON<TurnUndoApplyResponse>(
      `/api/hoxi/sessions/${encodeURIComponent(sessionID)}/turn-undo${qs}`,
      {
        method: "POST",
        body: JSON.stringify({ messageID, expectedDigests }),
      },
    );
  },
};
