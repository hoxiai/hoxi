// web/src/store/session-steer.ts
// Tracks unconsumed steering user messages for busy native sessions and handles
// race-free recall back into the composer.
import { createSignal } from "solid-js";
import { produce } from "solid-js/store";
import { hoxiAPI } from "../services/api";
import type { MessagePart } from "../services/sse-types";
import { removeTurnByID } from "./message-lookup";
import { getEditingQueuedPrompt } from "./prompt-queue";
import { isSessionDeleted, sessionDirectory } from "./session-query";
import { extractUserTurnSkillSelection } from "./skills";
import { extractUserTurnSubagent } from "./subagent-config";
import { setWorkspace, workspace, type MessageTurn } from "./workspace-state";

const [recallingSteerIDs, setRecallingSteerIDs] = createSignal<ReadonlySet<string>>(new Set());

export function normalizePendingSteerIDs(ids?: string[] | null): string[] {
  if (!Array.isArray(ids) || ids.length === 0) return [];
  const out: string[] = [];
  const seen = new Set<string>();
  for (const raw of ids) {
    if (typeof raw !== "string") continue;
    const id = raw.trim();
    if (!id || seen.has(id)) continue;
    seen.add(id);
    out.push(id);
  }
  return out;
}

export function isMessagePendingSteer(
  sessionID?: string | null,
  messageID?: string | null
): boolean {
  if (!sessionID || !messageID) return false;
  const list = workspace.pendingSteerBySession[sessionID];
  return Boolean(list && list.includes(messageID));
}

export function isRecallingSteerMessage(messageID?: string | null): boolean {
  if (!messageID) return false;
  return recallingSteerIDs().has(messageID);
}

export function setSessionPendingSteer(sessionID?: string | null, messageIDs?: string[] | null): void {
  if (!sessionID) return;
  if (isSessionDeleted(sessionID)) {
    clearSessionPendingSteer(sessionID);
    return;
  }
  const next = normalizePendingSteerIDs(messageIDs);
  setWorkspace(
    produce((state) => {
      if (next.length === 0) {
        delete state.pendingSteerBySession[sessionID];
      } else {
        state.pendingSteerBySession[sessionID] = next;
      }
    })
  );
}

export function removePendingSteerID(sessionID?: string | null, messageID?: string | null): void {
  if (!sessionID || !messageID) return;
  const current = workspace.pendingSteerBySession[sessionID];
  if (!current || !current.includes(messageID)) return;
  setWorkspace(
    produce((state) => {
      const list = state.pendingSteerBySession[sessionID];
      if (!list) return;
      const next = list.filter((id) => id !== messageID);
      if (next.length === 0) {
        delete state.pendingSteerBySession[sessionID];
      } else {
        state.pendingSteerBySession[sessionID] = next;
      }
    })
  );
}

export function clearSessionPendingSteer(sessionID?: string | null): void {
  if (!sessionID) return;
  if (!workspace.pendingSteerBySession[sessionID]) return;
  setWorkspace(
    produce((state) => {
      delete state.pendingSteerBySession[sessionID];
    })
  );
}

export function removeSessionTurnByID(sessionID?: string | null, messageID?: string | null): void {
  if (!sessionID || !messageID) return;
  const existing = workspace.messagesBySession[sessionID];
  if (!existing || existing.length === 0) return;
  setWorkspace(
    produce((state) => {
      const list = state.messagesBySession[sessionID];
      if (list) removeTurnByID(list, messageID);
    })
  );
}

export interface RecallPendingSteerOutcome {
  recalled: boolean;
  alreadyConsumed?: boolean;
}

function snapshotSteerDraft(targetTurn?: MessageTurn) {
  if (!targetTurn) return undefined;
  const text = targetTurn.parts
    .filter((p): p is Extract<MessagePart, { type: "text" }> => p.type === "text")
    .map((p) => p.text)
    .join("\n")
    .trim();
  const attachments = targetTurn.parts
    .filter((p): p is Extract<MessagePart, { type: "file" }> => p.type === "file")
    .map((p) => ({ type: "file" as const, mime: p.mime, filename: p.filename, url: p.url }));
  const skillSelection = extractUserTurnSkillSelection(targetTurn.parts) ?? undefined;
  const subagent = extractUserTurnSubagent(targetTurn.parts)?.id;
  return text || attachments.length || skillSelection
    ? { text, attachments, skillSelection, ...(subagent ? { subagent } : {}) }
    : undefined;
}

function putSteerDraft(sessionID: string, id: string, draft: NonNullable<ReturnType<typeof snapshotSteerDraft>>) {
  setWorkspace("composerDraftEditBySession", sessionID, (previous) => {
    if (!previous || previous.queuedEdit) return { id, ...draft };
    const mergedSubagent = draft.subagent ?? previous.subagent;
    return {
      id,
      text: previous.text.trim() && draft.text ? `${previous.text}\n${draft.text}` : draft.text || previous.text,
      attachments: [...(previous.attachments ?? []), ...draft.attachments],
      skillSelection: draft.skillSelection ?? previous.skillSelection,
      ...(mergedSubagent ? { subagent: mergedSubagent } : {}),
    };
  });
}

export function restoreUndeliveredSteerDraft(sessionID: string, messageID: string): void {
  if (!sessionID || isSessionDeleted(sessionID) || getEditingQueuedPrompt(sessionID)) return;
  const failed = workspace.messagesBySession[sessionID]?.find(({ info }) =>
    info.id === messageID && info.role === "user" && info.steerDelivery === "not_delivered");
  const draft = snapshotSteerDraft(failed);
  if (draft) putSteerDraft(sessionID, `undelivered_${messageID}`, draft);
}

export async function recallPendingSteer(
  sessionID: string,
  messageID: string
): Promise<RecallPendingSteerOutcome> {
  if (!sessionID || !messageID) return { recalled: false };
  if (recallingSteerIDs().has(messageID)) return { recalled: false };

  // Snapshot the user turn BEFORE the network round-trip because the server's
  // `message.removed` SSE event can arrive before the HTTP 200 response resolves.
  const targetTurn = (workspace.messagesBySession[sessionID] ?? []).find(
    (m) => m.info.id === messageID && m.info.role === "user"
  );
  const draft = snapshotSteerDraft(targetTurn);

  setRecallingSteerIDs((prev) => {
    const next = new Set(prev);
    next.add(messageID);
    return next;
  });

  try {
    const res = await hoxiAPI.recallSteer(sessionID, messageID, sessionDirectory(sessionID));
    if (isSessionDeleted(sessionID)) {
      return { recalled: false };
    }
    // Only remove this messageID locally instead of overwriting the whole list
    // with `res.pendingMessageIDs`: an HTTP 200/409 response can arrive out of
    // order relative to `session.steer.updated` SSE events (serialized under
    // q.emitMu on the server), so replacing the full list from HTTP could
    // resurrect an already-drained steer or wipe out a newly-pushed steer.
    if (res.recalled || res.alreadyConsumed) {
      removePendingSteerID(sessionID, messageID);
    }

    if (res.alreadyConsumed || !res.recalled) {
      return { recalled: false, alreadyConsumed: Boolean(res.alreadyConsumed) };
    }

    removeSessionTurnByID(sessionID, messageID);
    if (draft) putSteerDraft(sessionID, `recall_${messageID}`, draft);
    return { recalled: true };
  } finally {
    setRecallingSteerIDs((prev) => {
      if (!prev.has(messageID)) return prev;
      const next = new Set(prev);
      next.delete(messageID);
      return next;
    });
  }
}
