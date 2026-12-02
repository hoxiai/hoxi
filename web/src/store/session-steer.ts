// web/src/store/session-steer.ts
// Tracks unconsumed steering user messages for busy native sessions and handles
// race-free recall back into the composer.
import { createSignal } from "solid-js";
import { produce } from "solid-js/store";
import { hoxiAPI } from "../services/api";
import type { MessagePart } from "../services/sse-types";
import { removeTurnByID } from "./message-lookup";
import { sessionDirectory } from "./session-query";
import { extractUserTurnSkillSelection } from "./skills";
import { setWorkspace, workspace } from "./workspace-state";

const [recallingSteerIDs, setRecallingSteerIDs] = createSignal<ReadonlySet<string>>(new Set());

function normalizePendingIDs(ids?: string[] | null): string[] {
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
  const next = normalizePendingIDs(messageIDs);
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
  const snapshotText = targetTurn
    ? targetTurn.parts
        .filter((p): p is Extract<MessagePart, { type: "text" }> => p.type === "text")
        .map((p) => p.text)
        .join("\n")
        .trim()
    : "";
  const snapshotAttachments = targetTurn
    ? targetTurn.parts
        .filter((p): p is Extract<MessagePart, { type: "file" }> => p.type === "file")
        .map((p) => ({
          type: "file" as const,
          mime: p.mime,
          filename: p.filename,
          url: p.url,
        }))
    : [];
  const snapshotSkill = targetTurn
    ? extractUserTurnSkillSelection(targetTurn.parts) ?? undefined
    : undefined;

  setRecallingSteerIDs((prev) => {
    const next = new Set(prev);
    next.add(messageID);
    return next;
  });

  try {
    const res = await hoxiAPI.recallSteer(sessionID, messageID, sessionDirectory(sessionID));
    setSessionPendingSteer(sessionID, res.pendingMessageIDs);

    if (res.alreadyConsumed || !res.recalled) {
      return { recalled: false, alreadyConsumed: Boolean(res.alreadyConsumed) };
    }

    removeSessionTurnByID(sessionID, messageID);
    if (snapshotText || snapshotAttachments.length > 0 || snapshotSkill) {
      setWorkspace("composerDraftEditBySession", sessionID, {
        id: `recall_${messageID}`,
        text: snapshotText,
        attachments: snapshotAttachments,
        skillSelection: snapshotSkill,
      });
    }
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
