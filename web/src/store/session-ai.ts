import { produce } from "solid-js/store";
import { findCachedSessionByID } from "./session-index";
import {
  DEFAULT_AGENT_KEY,
  OFFICIAL_PROVIDER_ID,
  SESSION_AI_KEY,
  SESSION_AI_ORIGIN_KEY,
  initialSessionAIOrigins,
  removeStorageItem,
  setWorkspace,
  workspace,
  writeStorageItem,
  writeStorageJSON,
  type MessageTurn,
  type SelectedModel,
  type SessionAIConfig,
  type SessionModelOriginRecord,
} from "./workspace-state";


const pendingHistoryPatches = new Map<string, Partial<SessionAIConfig>>();
const MAX_TRACKED_MODEL_ORIGINS = 512;
const sessionModelOrigins = new Map<string, SessionModelOriginRecord>();

function hydrateSessionModelOrigins(): void {
  sessionModelOrigins.clear();
  const stored = initialSessionAIOrigins();
  for (const [sid, rec] of Object.entries(stored)) {
    if (workspace.aiBySession[sid]) {
      sessionModelOrigins.set(sid, rec);
    }
  }
}

hydrateSessionModelOrigins();

export function reloadSessionAIOriginsFromStorage(): void {
  hydrateSessionModelOrigins();
}

function setSessionModelOrigin(sessionID: string, origin: SessionModelOriginRecord): void {
  sessionModelOrigins.delete(sessionID);
  sessionModelOrigins.set(sessionID, origin);
  while (sessionModelOrigins.size > MAX_TRACKED_MODEL_ORIGINS) {
    // Only evict purely inferred (non-customized, non-active) sessions and drop
    // their synthetic aiBySession entry at the same time so an evicted fallback
    // or history model can never masquerade as a user-selected model.
    let victim: string | undefined;
    for (const [candidate, meta] of sessionModelOrigins.entries()) {
      if (candidate === sessionID || candidate === workspace.activeSessionID) continue;
      if (meta.hasUserCustomization) continue;
      victim = candidate;
      break;
    }
    if (victim === undefined) break;
    sessionModelOrigins.delete(victim);
    if (workspace.aiBySession[victim]) {
      setWorkspace(
        produce((state) => {
          delete state.aiBySession[victim!];
        })
      );
    }
  }
}

export function getSessionModelOrigin(
  sessionID?: string | null
): SessionModelOriginRecord | undefined {
  const sid = (sessionID || "").trim();
  if (!sid || !workspace.aiBySession[sid]) return undefined;
  return sessionModelOrigins.get(sid);
}

export function isSessionModelInheritedFromDefault(sessionID?: string | null): boolean {
  return getSessionModelOrigin(sessionID)?.source === "default";
}

export function persistSessionAI(): void {
  const toPersist: Record<string, SessionAIConfig> = {};
  const originsToPersist: Record<string, SessionModelOriginRecord> = {};
  for (const [sid, cfg] of Object.entries(workspace.aiBySession)) {
    if (!cfg) continue;
    const origin = sessionModelOrigins.get(sid);
    // Pure default-inherited fallbacks carry no user choice and must never be
    // written to localStorage when another session triggers persistSessionAI().
    if (origin?.source === "default" && !origin.hasUserCustomization) {
      continue;
    }
    toPersist[sid] = cfg;
    if (origin) {
      originsToPersist[sid] = origin;
    }
  }
  writeStorageJSON(SESSION_AI_KEY, toPersist);
  if (Object.keys(originsToPersist).length > 0) {
    writeStorageJSON(SESSION_AI_ORIGIN_KEY, originsToPersist);
  } else {
    removeStorageItem(SESSION_AI_ORIGIN_KEY);
  }
}

export function sessionAIConfig(sessionID: string | null = workspace.activeSessionID): SessionAIConfig {
  return (sessionID && workspace.aiBySession[sessionID]) || workspace.defaultAI;
}

function initializeSessionAIEntry(
  sessionID: string,
  config: SessionAIConfig,
  origin?: SessionModelOriginRecord
): void {
  if (workspace.aiBySession[sessionID]) return;
  setWorkspace("aiBySession", sessionID, {
    ...config,
    model: config.model ? { ...config.model } : null,
    ...(config.orchestratorOverride ? { orchestratorOverride: { ...config.orchestratorOverride } } : {}),
  });
  if (origin) {
    setSessionModelOrigin(sessionID, origin);
  } else {
    sessionModelOrigins.delete(sessionID);
  }
  persistSessionAI();
}

export function initializeSessionAI(sessionID: string, config = workspace.defaultAI): void {
  initializeSessionAIEntry(sessionID, config);
}

interface ExtractedHistoryModel {
  model: SelectedModel;
  fromTurn: boolean;
  messageID?: string;
  timestamp: number;
}

function extractExplicitHistoryModel(
  sessionID: string,
  latestTurns: readonly MessageTurn[]
): ExtractedHistoryModel | null {
  const turnInfo = latestTurns.find(
    (turn) => turn.info.providerID?.trim() && turn.info.modelID?.trim()
  )?.info;
  if (turnInfo) {
    const messageID = (turnInfo.id || "").trim() || undefined;
    const timestamp = Math.max(turnInfo.time?.completed || 0, turnInfo.time?.created || 0);
    return {
      model: { providerID: turnInfo.providerID!.trim(), modelID: turnInfo.modelID!.trim() },
      fromTurn: true,
      ...(messageID ? { messageID } : {}),
      timestamp,
    };
  }
  const session = findCachedSessionByID(sessionID);
  if (session?.providerID?.trim() && session?.modelID?.trim()) {
    return {
      model: { providerID: session.providerID.trim(), modelID: session.modelID.trim() },
      fromTurn: false,
      timestamp: session.time?.updated || session.time?.created || 0,
    };
  }
  return null;
}

function sameModel(a: SelectedModel | null | undefined, b: SelectedModel | null | undefined): boolean {
  return Boolean(a && b && a.providerID === b.providerID && a.modelID === b.modelID);
}

function isNewerHistoryModel(
  prev: SessionModelOriginRecord,
  incoming: ExtractedHistoryModel
): boolean {
  const prevTs = prev.timestamp || 0;
  if (incoming.fromTurn) {
    if (!prev.fromTurn) {
      return prevTs === 0 || incoming.timestamp >= prevTs;
    }
    if (incoming.timestamp > prevTs) return true;
    if (incoming.timestamp < prevTs) return false;
    return Boolean(incoming.messageID && incoming.messageID !== prev.messageID);
  }
  if (prev.fromTurn) {
    return incoming.timestamp > prevTs;
  }
  return prevTs === 0 || incoming.timestamp >= prevTs;
}

function historyOriginRecord(
  extracted: ExtractedHistoryModel,
  hasUserCustomization: boolean
): SessionModelOriginRecord {
  return {
    source: "history",
    ...(hasUserCustomization ? { hasUserCustomization: true } : {}),
    ...(extracted.fromTurn ? { fromTurn: true } : {}),
    ...(extracted.messageID ? { messageID: extracted.messageID } : {}),
    ...(extracted.timestamp > 0 ? { timestamp: extracted.timestamp } : {}),
  };
}

export function restoreSessionAI(sessionID: string, turns: MessageTurn[]): void {
  const pending = pendingHistoryPatches.get(sessionID);
  const existing = workspace.aiBySession[sessionID];
  const latest = [...turns].reverse();
  const explicit = extractExplicitHistoryModel(sessionID, latest);
  if (existing && !pending) {
    const origin = sessionModelOrigins.get(sessionID);
    if (origin && explicit) {
      const hasCustom = Boolean(origin.hasUserCustomization);
      if (origin.source === "default") {
        setSessionModelOrigin(sessionID, historyOriginRecord(explicit, hasCustom));
        setWorkspace("aiBySession", sessionID, "model", explicit.model);
        persistSessionAI();
      } else if (origin.source === "history" && isNewerHistoryModel(origin, explicit)) {
        const changed = !sameModel(existing.model, explicit.model);
        setSessionModelOrigin(sessionID, historyOriginRecord(explicit, hasCustom));
        if (changed) {
          setWorkspace("aiBySession", sessionID, "model", explicit.model);
        }
        persistSessionAI();
      }
    }
    return;
  }
  const agent = latest.find((turn) => turn.info.agent)?.info.agent;
  const userSelectedModel = Boolean(pending && "model" in pending);
  const inheritedDefault = !userSelectedModel && !explicit;
  const config: SessionAIConfig = {
    ...workspace.defaultAI,
    model: explicit?.model ?? workspace.defaultAI.model,
    agent: agent || workspace.defaultAI.agent,
    ...pending,
  };
  if (pending) {
    pendingHistoryPatches.delete(sessionID);
    setWorkspace("aiBySession", sessionID, config);
    if (userSelectedModel) {
      sessionModelOrigins.delete(sessionID);
    } else if (inheritedDefault) {
      setSessionModelOrigin(sessionID, { source: "default", hasUserCustomization: true });
    } else {
      setSessionModelOrigin(sessionID, historyOriginRecord(explicit!, true));
    }
    persistSessionAI();
  } else {
    setWorkspace("aiBySession", sessionID, {
      ...config,
      model: config.model ? { ...config.model } : null,
      ...(config.orchestratorOverride ? { orchestratorOverride: { ...config.orchestratorOverride } } : {}),
    });
    if (inheritedDefault) {
      setSessionModelOrigin(sessionID, { source: "default" });
    } else {
      setSessionModelOrigin(sessionID, historyOriginRecord(explicit!, false));
      persistSessionAI();
    }
  }
}

export function updateSessionAI(patch: Partial<SessionAIConfig>, sessionID = workspace.activeSessionID): void {
  if (sessionID) {
    if ((!workspace.aiBySession[sessionID] || pendingHistoryPatches.has(sessionID)) &&
      workspace.loadingMessagesBySession[sessionID]) {
      pendingHistoryPatches.set(sessionID, { ...pendingHistoryPatches.get(sessionID), ...patch });
    }
    const hadEntry = Boolean(workspace.aiBySession[sessionID]);
    const setsModel = "model" in patch;
    if (!hadEntry) {
      initializeSessionAIEntry(
        sessionID,
        workspace.defaultAI,
        setsModel ? undefined : { source: "default", hasUserCustomization: true }
      );
    } else if (setsModel) {
      sessionModelOrigins.delete(sessionID);
    } else {
      const origin = sessionModelOrigins.get(sessionID);
      if (origin && !origin.hasUserCustomization) {
        setSessionModelOrigin(sessionID, { ...origin, hasUserCustomization: true });
      }
    }
    setWorkspace("aiBySession", sessionID, patch);
    persistSessionAI();
  } else {
    setWorkspace("defaultAI", patch);
  }
}

export function parseModelString(val?: string | null): SelectedModel | null {
  if (!val || typeof val !== "string") return null;
  const slashIdx = val.indexOf("/");
  if (slashIdx <= 0 || slashIdx >= val.length - 1) return null;
  return {
    providerID: val.slice(0, slashIdx),
    modelID: val.slice(slashIdx + 1),
  };
}

export function setActiveAgent(agent: string, sessionID = workspace.activeSessionID): void {
  const currentConfig = sessionAIConfig(sessionID);
  const oldAgent = currentConfig.agent;
  const oldAgentDedicated = workspace.globalConfig?.agent?.[oldAgent]?.model;

  const patch: Partial<SessionAIConfig> = { agent };

  const targetAgentDedicated = workspace.globalConfig?.agent?.[agent]?.model;
  if (typeof targetAgentDedicated === "string" && targetAgentDedicated) {
    const parsed = parseModelString(targetAgentDedicated);
    if (parsed) patch.model = parsed;
  } else if (oldAgentDedicated && currentConfig.model) {
    const oldParsed = parseModelString(oldAgentDedicated);
    if (oldParsed && oldParsed.providerID === currentConfig.model.providerID && oldParsed.modelID === currentConfig.model.modelID) {
      patch.model = workspace.defaultAI.model;
    }
  }

  updateSessionAI(patch, sessionID);
  if (!sessionID) {
    writeStorageItem(DEFAULT_AGENT_KEY, agent);
  }
}

export function forgetPendingSessionAI(sessionID: string): void {
  if (!sessionID) return;
  pendingHistoryPatches.delete(sessionID);
  sessionModelOrigins.delete(sessionID);
}

const OPENAI_FAST_MODEL_RE = /(?:^|[/-])(?:gpt-(?:4o|5|6|7)|o[34](?:$|[.-])|codex)/i;

function isOfficialFastHost(rawURL?: string | null): boolean {
  const trimmed = (rawURL || "").trim();
  if (!trimmed) return true;
  try {
    const u = new URL(trimmed);
    const host = u.hostname.toLowerCase();
    const path = u.pathname.toLowerCase().replace(/\/+$/, "");
    if (
      host === "api.anthropic.com" ||
      host.endsWith(".anthropic.com") ||
      host === "api.openai.com" ||
      host.endsWith(".openai.com")
    ) {
      return true;
    }
    return path === "/backend-api/codex" || path === "/backend-api/codex/responses";
  } catch {
    return false;
  }
}

export function inferModelFastModeCapability(
  providerID?: string | null,
  modelID?: string | null,
  mInfo?: Record<string, any> | null,
  cfgModel?: Record<string, any> | null,
  customBaseURL?: string | null
): boolean {
  const explicit = mInfo?.fastMode ?? cfgModel?.fastMode;
  if (typeof explicit === "boolean") return explicit;

  const p = (providerID || "").trim().toLowerCase();
  const m = (modelID || "").trim().toLowerCase();
  if (!p || !m) return false;
  if (p === "hoxi-auto") return true;

  if (
    m.includes("haiku") ||
    m.includes("sonnet") ||
    m.includes("flash") ||
    m.includes("mini") ||
    m.includes("nano") ||
    m.includes("lite") ||
    m.includes("oss-") ||
    m.includes("image") ||
    m.includes("video") ||
    m.includes("audio") ||
    m.includes("realtime") ||
    m.includes("tts") ||
    m.includes("whisper") ||
    m.includes("embed")
  ) {
    return false;
  }

  if (p !== OFFICIAL_PROVIDER_ID && p !== "claude-code" && p !== "codex" && !isOfficialFastHost(customBaseURL)) {
    return false;
  }

  if (p === "anthropic" || p === "claude-code" || (p === OFFICIAL_PROVIDER_ID && m.includes("claude"))) {
    return m.includes("opus") || m.includes("fable") || m.includes("mythos");
  }

  if (p === "openai" || p === "codex" || p === OFFICIAL_PROVIDER_ID) {
    return OPENAI_FAST_MODEL_RE.test(m);
  }

  return false;
}

export function resolveEffectiveFastMode(
  model: SelectedModel | null | undefined,
  requested?: boolean
): boolean {
  if (!requested || !model?.providerID || !model?.modelID) return false;
  const prov = workspace.providers.find((p) => p.id === model.providerID);
  const mInfo = prov?.models?.[model.modelID] as Record<string, any> | undefined;
  const hoxiProv = workspace.hoxiProviders?.[model.providerID];
  const globalProv = workspace.globalConfig?.provider?.[model.providerID];
  const cfgModel = (hoxiProv?.models?.[model.modelID] ?? globalProv?.models?.[model.modelID]) as
    | Record<string, any>
    | undefined;
  const customBaseURL = hoxiProv?.options?.baseURL ?? globalProv?.options?.baseURL ?? null;
  return inferModelFastModeCapability(model.providerID, model.modelID, mInfo, cfgModel, customBaseURL);
}

export function setFastMode(enabled: boolean, sessionID = workspace.activeSessionID): void {
  const nextVal = enabled ? true : undefined;
  if (sessionID) {
    if (
      (!workspace.aiBySession[sessionID] || pendingHistoryPatches.has(sessionID)) &&
      workspace.loadingMessagesBySession[sessionID]
    ) {
      const prev = { ...pendingHistoryPatches.get(sessionID) };
      if (enabled) prev.fastMode = true;
      else delete prev.fastMode;
      pendingHistoryPatches.set(sessionID, prev);
    }
    if (!workspace.aiBySession[sessionID]) {
      initializeSessionAIEntry(sessionID, workspace.defaultAI, {
        source: "default",
        hasUserCustomization: true,
      });
    } else {
      const origin = sessionModelOrigins.get(sessionID);
      if (origin && !origin.hasUserCustomization) {
        setSessionModelOrigin(sessionID, { ...origin, hasUserCustomization: true });
      }
    }
    setWorkspace(
      produce((state) => {
        const entry = state.aiBySession[sessionID];
        if (!entry) return;
        if (nextVal) entry.fastMode = true;
        else delete entry.fastMode;
      })
    );
    persistSessionAI();
  } else {
    setWorkspace(
      produce((state) => {
        if (nextVal) state.defaultAI.fastMode = true;
        else delete state.defaultAI.fastMode;
      })
    );
  }
}

export function toggleFastMode(sessionID = workspace.activeSessionID): boolean {
  const next = !Boolean(sessionAIConfig(sessionID).fastMode);
  setFastMode(next, sessionID);
  return next;
}
