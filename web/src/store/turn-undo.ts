// web/src/store/turn-undo.ts
import { createSignal } from "solid-js";
import {
  turnUndoAPI,
  type TurnUndoApplyResponse,
  type TurnUndoPreviewResponse,
} from "../services/turn-undo-api";
import { errorMessageOf } from "../services/http";
import { refreshSessionDiff } from "./session-diffs";
import { sessionDirectory } from "./session-query";

export interface TurnUndoModalState {
  sessionID: string;
  messageID: string;
  loading: boolean;
  applying: boolean;
  preview: TurnUndoPreviewResponse | null;
  error: string | null;
  appliedCount: number | null;
}

const [turnUndoModal, setTurnUndoModal] = createSignal<TurnUndoModalState | null>(null);
let previewSeq = 0;

export { turnUndoModal };

export function closeTurnUndoModal(): void {
  previewSeq++;
  setTurnUndoModal(null);
}

export async function openTurnUndoPreview(
  sessionID: string,
  messageID: string,
): Promise<TurnUndoPreviewResponse | null> {
  const sid = sessionID.trim();
  const mid = messageID.trim();
  if (!sid || !mid) return null;
  const seq = ++previewSeq;
  setTurnUndoModal({
    sessionID: sid,
    messageID: mid,
    loading: true,
    applying: false,
    preview: null,
    error: null,
    appliedCount: null,
  });
  try {
    const preview = await turnUndoAPI.preview(sid, mid, sessionDirectory(sid));
    if (seq !== previewSeq) return null;
    setTurnUndoModal({
      sessionID: sid,
      messageID: mid,
      loading: false,
      applying: false,
      preview,
      error: null,
      appliedCount: null,
    });
    return preview;
  } catch (err: unknown) {
    if (seq !== previewSeq) return null;
    setTurnUndoModal({
      sessionID: sid,
      messageID: mid,
      loading: false,
      applying: false,
      preview: null,
      error: errorMessageOf(err, "Failed to preview turn undo"),
      appliedCount: null,
    });
    return null;
  }
}

export async function confirmTurnUndo(): Promise<TurnUndoApplyResponse | null> {
  const current = turnUndoModal();
  if (!current || current.loading || current.applying || !current.preview?.canApply) {
    return null;
  }
  const seq = previewSeq;
  setTurnUndoModal({ ...current, applying: true, error: null });
  try {
    const res = await turnUndoAPI.apply(
      current.sessionID,
      current.messageID,
      current.preview.expectedDigests,
      sessionDirectory(current.sessionID),
    );
    // Refresh session diffs even if the user closed the modal while apply was in flight.
    void refreshSessionDiff(current.sessionID).catch(() => {});
    if (seq !== previewSeq) return null;
    setTurnUndoModal({
      ...current,
      applying: false,
      appliedCount: res.files?.length ?? current.preview.files.length,
    });
    return res;
  } catch (err: unknown) {
    if (seq !== previewSeq) return null;
    setTurnUndoModal({
      ...current,
      applying: false,
      error: errorMessageOf(err, "Failed to apply turn undo"),
    });
    return null;
  }
}
