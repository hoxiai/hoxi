// web/src/store/session-stream.ts
// Applies /api/hoxi/event message frames (info / part / delta batches) to the store.
import { produce } from "solid-js/store";
import type { StreamFrameBatch } from "../services/sse";
import type { MessageInfo, MessagePart } from "../services/sse-types";
import { setWorkspace, workspace } from "./workspace-state";
import { ensureChildSubagentSessionLoaded } from "./workspace-sessions";
import { extractChildSubagentSessionId, resolveRootSessionID } from "./subagent-sessions";
import {
  recordAssistantTurnUpdated,
  recordFirstToken,
  recordToolPartUpdate,
} from "./provider-telemetry";
import { clearSessionRetrying } from "./auto-failover";
import { markSessionDiffStale, scheduleRefreshWorktreeStatus } from "./session-diffs";
import { findMessageIndex, findPartIndex, upsertTurnInfo, upsertTurnPart } from "./message-lookup";
import { touchSessionTranscript } from "./session-transcripts";
import { notifyComputerActivity } from "./computer";
import { markLiveStreamedAssistantMessage } from "./session-query";

function isMutatingTool(toolName?: string): boolean {
  const t = (toolName || "").toLowerCase();
  if (!t || t === "todowrite" || t === "todoread" || t === "read" || t.endsWith("_read")) {
    return false;
  }
  return (
    t === "edit" ||
    t === "write" ||
    t === "patch" ||
    t === "multiedit" ||
    t === "apply_patch" ||
    t === "bash" ||
    t === "shell" ||
    t === "create_file" ||
    t.includes("edit") ||
    t.includes("write") ||
    t.includes("patch") ||
    t.includes("replace") ||
    t.includes("bash") ||
    t.includes("shell")
  );
}

function isTaskLikeTool(toolName?: string): boolean {
  const t = (toolName || "").toLowerCase();
  return t === "task" || t === "agent" || t.includes("subagent");
}

function belongsToActiveSession(sessionID: string): boolean {
  const activeID = workspace.activeSessionID;
  if (!activeID || !sessionID) return false;
  if (sessionID === activeID) return true;
  let cur: string | undefined = sessionID;
  const seen = new Set<string>();
  while (cur && !seen.has(cur)) {
    seen.add(cur);
    const s = workspace.sessions.find((item) => item.id === cur);
    if (!s?.parentID) break;
    if (s.parentID === activeID) return true;
    cur = s.parentID;
  }
  for (const turn of workspace.messagesBySession[activeID] ?? []) {
    for (const p of turn.parts) {
      if (
        p.type === "tool" &&
        isTaskLikeTool(p.tool) &&
        extractChildSubagentSessionId(p) === sessionID
      ) {
        return true;
      }
    }
  }
  return false;
}

function isSettledMutatingToolPart(part: MessagePart): boolean {
  if (part.type !== "tool" ||
      (part.state.status !== "completed" && part.state.status !== "error") ||
      !isMutatingTool(part.tool)) {
    return false;
  }
  const turns = workspace.messagesBySession[part.sessionID];
  const parts = turns?.[findMessageIndex(turns, part.messageID)]?.parts;
  const previous = parts?.[findPartIndex(parts, part.id)];
  return previous?.type !== "tool" || previous.state.status !== part.state.status;
}

function markBackgroundSessionDiffStale(sessionID: string): void {
  if (!sessionID) return;
  markSessionDiffStale(sessionID);
  const rootID = resolveRootSessionID(sessionID);
  if (rootID && rootID !== sessionID) markSessionDiffStale(rootID);
}

function classifyPartDiffRefresh(part: MessagePart): "active" | "background" | "none" {
  if (isSettledMutatingToolPart(part)) {
    return belongsToActiveSession(part.sessionID) ? "active" : "background";
  }
  if (part.type === "patch" && !belongsToActiveSession(part.sessionID)) {
    return "background";
  }
  return "none";
}

function mutateUpsertInfo(state: typeof workspace, info: MessageInfo) {
  touchSessionTranscript(info.sessionID);
  const list = (state.messagesBySession[info.sessionID] ||= []);
  upsertTurnInfo(list, info);
  if (
    info.role === "assistant" &&
    (info.mode === "build" || info.agent === "build") &&
    state.aiBySession[info.sessionID]?.agent === "plan"
  ) {
    state.aiBySession[info.sessionID].agent = "build";
  }
}

function mutateUpsertPart(state: typeof workspace, part: MessagePart) {
  touchSessionTranscript(part.sessionID);
  const list = (state.messagesBySession[part.sessionID] ||= []);
  upsertTurnPart(list, part);
}

function isUserTurnMessage(
  sessionID: string,
  messageID: string,
  batchInfos?: readonly MessageInfo[]
): boolean {
  if (!messageID) return false;
  if (batchInfos) {
    for (let i = batchInfos.length - 1; i >= 0; i--) {
      const info = batchInfos[i];
      if (info.sessionID === sessionID && info.id === messageID) {
        return info.role === "user";
      }
    }
  }
  const turns = workspace.messagesBySession[sessionID];
  if (turns) {
    const idx = findMessageIndex(turns, messageID);
    if (idx >= 0) return turns[idx].info.role === "user";
  }
  return messageID.startsWith("msg_u_") || messageID.startsWith("optimistic_");
}

function isAssistantOutputPart(
  part: MessagePart,
  batchInfos?: readonly MessageInfo[]
): boolean {
  if (part.type === "reasoning" && part.metadata?.discarded === true) return false;
  if ((part as { type: string }).type === "compaction") return false;
  return !isUserTurnMessage(part.sessionID, part.messageID, batchInfos);
}

function isAssistantTextPartTarget(
  sessionID: string,
  messageID: string,
  partID: string,
  batchParts?: readonly MessagePart[]
): boolean {
  if (batchParts) {
    for (let i = batchParts.length - 1; i >= 0; i--) {
      const p = batchParts[i];
      if (p.sessionID === sessionID && p.messageID === messageID && p.id === partID) {
        return p.type === "text";
      }
    }
  }
  const list = workspace.messagesBySession[sessionID];
  if (!list) return false;
  const turn = list[findMessageIndex(list, messageID)];
  const part = turn?.parts[findPartIndex(turn.parts, partID)];
  return part?.type === "text";
}

export function upsertMessageInfo(info: MessageInfo) {
  recordAssistantTurnUpdated(info);
  setWorkspace(produce((state) => mutateUpsertInfo(state, info)));
}

export function upsertMessagePart(part: MessagePart) {
  if (isAssistantOutputPart(part)) {
    if (part.type === "text") {
      markLiveStreamedAssistantMessage(part.sessionID, part.messageID);
    }
    recordFirstToken(part.sessionID);
    clearSessionRetrying(part.sessionID);
  }
  recordToolPartUpdate(part);
  if (part.type === "tool" && part.tool === "hoxi_browser" &&
      part.state.status === "running" && part.sessionID === workspace.activeSessionID) {
    setWorkspace({ inspectorOpen: true, inspectorTab: "browser" });
  }
  if (part.type === "tool" && part.tool === "hoxi_computer") {
    notifyComputerActivity();
    if (part.state.status === "running" && part.sessionID === workspace.activeSessionID) {
      setWorkspace({ inspectorOpen: true, inspectorTab: "computer" });
    }
  }
  if (part.type === "tool" && isTaskLikeTool(part.tool)) {
    ensureChildSubagentSessionLoaded(
      extractChildSubagentSessionId(part),
      part.sessionID,
      part.state.status === "completed" || part.state.status === "error"
    );
  }
  const diffImpact = classifyPartDiffRefresh(part);
  if (diffImpact === "active" && workspace.activeSessionID) {
    scheduleRefreshWorktreeStatus(workspace.activeSessionID, 250);
  } else if (diffImpact === "background") {
    markBackgroundSessionDiffStale(part.sessionID);
  }
  setWorkspace(produce((state) => mutateUpsertPart(state, part)));
}

export function applyPartDeltaBatch(
  batches: Array<{
    sessionID: string;
    messageID: string;
    partID: string;
    field: string;
    delta: string;
  }>
) {
  for (const b of batches) {
    if (!isUserTurnMessage(b.sessionID, b.messageID)) {
      if (b.field === "text" && isAssistantTextPartTarget(b.sessionID, b.messageID, b.partID)) {
        markLiveStreamedAssistantMessage(b.sessionID, b.messageID);
      }
      recordFirstToken(b.sessionID);
      clearSessionRetrying(b.sessionID);
    }
  }
  setWorkspace(
    produce((state) => {
      for (const b of batches) {
        const list = state.messagesBySession[b.sessionID];
        if (!list) continue;
        const turn = list[findMessageIndex(list, b.messageID)];
        if (!turn) continue;
        appendPartDelta(turn.parts[findPartIndex(turn.parts, b.partID)], b.field, b.delta);
      }
    })
  );
}

function appendPartDelta(part: MessagePart | undefined, field: string, delta: string) {
  if (!part) return;
  // Older Runner snapshots can omit empty text, including snapshots loaded by REST.
  if (field === "text" && (part.type === "text" || part.type === "reasoning") && part.text == null) {
    part.text = "";
  }
  const fields = part as unknown as Record<string, unknown>;
  if (typeof fields[field] === "string") fields[field] += delta;
}

export function applyStreamFrameBatch(batch: StreamFrameBatch) {
  for (const info of batch.infos) {
    recordAssistantTurnUpdated(info);
  }

  let shouldRefreshActiveWorktree = false;
  for (const part of batch.parts) {
    if (isAssistantOutputPart(part, batch.infos)) {
      if (part.type === "text") {
        markLiveStreamedAssistantMessage(part.sessionID, part.messageID);
      }
      recordFirstToken(part.sessionID);
      clearSessionRetrying(part.sessionID);
    }
    recordToolPartUpdate(part);
    if (
      part.type === "tool" &&
      part.tool === "hoxi_browser" &&
      part.state.status === "running" &&
      part.sessionID === workspace.activeSessionID
    ) {
      setWorkspace({ inspectorOpen: true, inspectorTab: "browser" });
    }
    if (part.type === "tool" && part.tool === "hoxi_computer") {
      notifyComputerActivity();
      if (
        part.state.status === "running" &&
        part.sessionID === workspace.activeSessionID
      ) {
        setWorkspace({ inspectorOpen: true, inspectorTab: "computer" });
      }
    }
    if (part.type === "tool" && isTaskLikeTool(part.tool)) {
      ensureChildSubagentSessionLoaded(
        extractChildSubagentSessionId(part),
        part.sessionID,
        part.state.status === "completed" || part.state.status === "error"
      );
    }
    const diffImpact = classifyPartDiffRefresh(part);
    if (diffImpact === "active") {
      shouldRefreshActiveWorktree = true;
    } else if (diffImpact === "background") {
      markBackgroundSessionDiffStale(part.sessionID);
    }
  }
  if (shouldRefreshActiveWorktree && workspace.activeSessionID) {
    scheduleRefreshWorktreeStatus(workspace.activeSessionID, 250);
  }

  for (const d of batch.deltas) {
    if (!isUserTurnMessage(d.sessionID, d.messageID, batch.infos)) {
      if (d.field === "text" && isAssistantTextPartTarget(d.sessionID, d.messageID, d.partID, batch.parts)) {
        markLiveStreamedAssistantMessage(d.sessionID, d.messageID);
      }
      recordFirstToken(d.sessionID);
      clearSessionRetrying(d.sessionID);
    }
  }

  setWorkspace(
    produce((state) => {
      for (const info of batch.infos) {
        mutateUpsertInfo(state, info);
      }
      for (const part of batch.parts) {
        mutateUpsertPart(state, part);
      }
      for (const b of batch.deltas) {
        const list = state.messagesBySession[b.sessionID];
        if (!list) continue;
        const turn = list[findMessageIndex(list, b.messageID)];
        if (!turn) continue;
        appendPartDelta(turn.parts[findPartIndex(turn.parts, b.partID)], b.field, b.delta);
      }
    })
  );
}
