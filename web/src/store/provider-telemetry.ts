// web/src/store/provider-telemetry.ts
import { produce } from "solid-js/store";
import {
  hoxiAPI,
  type ModelTelemetryStats,
  type ProviderIncident,
  type ProviderIncidentType,
  type ProviderTelemetryStats,
} from "../services/api";
import type { MessageInfo, MessagePart } from "../services/sse-types";
import { PROVIDER_TELEMETRY_KEY, setWorkspace, workspace, writeStorageJSON } from "./workspace-state";
import { reportAutoCandidateOutcome } from "./auto-breaker";
import { decideAutoFailover, isUpstreamRequestCanceled } from "./auto-failover";

const MAX_SAMPLES = 30;
const MAX_INCIDENTS = 10;
let syncDebounceTimer: ReturnType<typeof setTimeout> | null = null;

export function emptyStats(providerID: string): ProviderTelemetryStats {
  return {
    providerID,
    totalTurns: 0,
    successTurns: 0,
    errorTurns: 0,
    timeoutTurns: 0,
    retryCount: 0,
    toolCallsTotal: 0,
    toolCallsFailed: 0,
    hallucinationFlags: 0,
    revertCount: 0,
    cacheHitTurns: 0,
    reasoningTurns: 0,
    ttftSamplesMs: [],
    tpsSamples: [],
    models: {},
    recentIncidents: [],
    updatedAt: Date.now(),
  };
}

export function emptyModelStats(modelID: string): ModelTelemetryStats {
  return {
    modelID,
    totalTurns: 0,
    successTurns: 0,
    errorTurns: 0,
    timeoutTurns: 0,
    retryCount: 0,
    toolCallsTotal: 0,
    toolCallsFailed: 0,
    hallucinationFlags: 0,
    revertCount: 0,
    cacheHitTurns: 0,
    reasoningTurns: 0,
    ttftSamplesMs: [],
    tpsSamples: [],
    updatedAt: Date.now(),
  };
}

export function ensureModelStats(
  rec: ProviderTelemetryStats,
  modelID?: string
): ModelTelemetryStats | null {
  const mid = (modelID || "").trim();
  if (!mid) return null;
  if (!rec.models) {
    rec.models = {};
  }
  if (!rec.models[mid]) {
    rec.models[mid] = emptyModelStats(mid);
  }
  return rec.models[mid];
}

export function schedulePersistTelemetry() {
  if (syncDebounceTimer) clearTimeout(syncDebounceTimer);
  syncDebounceTimer = setTimeout(() => {
    syncDebounceTimer = null;
    persistLocalTelemetry();
    void hoxiAPI.saveProviderTelemetry(workspace.providerTelemetry).catch(() => {});
  }, 600);
}

function persistLocalTelemetry() {
  writeStorageJSON(PROVIDER_TELEMETRY_KEY, workspace.providerTelemetry);
}

if (typeof window !== "undefined") {
  window.addEventListener("pagehide", () => {
    if (syncDebounceTimer !== null) persistLocalTelemetry();
  });
}

export async function loadProviderTelemetry(): Promise<void> {
  try {
    const res = await hoxiAPI.getProviderTelemetry();
    const remote = res?.providers ?? {};
    setWorkspace(
      produce((state) => {
        for (const [pid, remoteRec] of Object.entries(remote)) {
          if (!remoteRec || typeof remoteRec !== "object") continue;
          const localRec = state.providerTelemetry[pid];
          if (!localRec || (remoteRec.updatedAt ?? 0) >= (localRec.updatedAt ?? 0)) {
            state.providerTelemetry[pid] = {
              ...emptyStats(pid),
              ...remoteRec,
              providerID: pid,
            };
          }
        }
      })
    );
  } catch {
    /* ignore when offline */
  }
}

export async function resetProviderTelemetry(providerID?: string): Promise<void> {
  setWorkspace(
    produce((state) => {
      if (providerID) {
        delete state.providerTelemetry[providerID];
      } else {
        state.providerTelemetry = {};
      }
    })
  );
  writeStorageJSON(PROVIDER_TELEMETRY_KEY, workspace.providerTelemetry);
  await hoxiAPI.clearProviderTelemetry(providerID).catch(() => {});
}

export function pushSample(list: number[] | undefined, value: number, allowZero = false): number[] {
  const arr = Array.isArray(list) ? list.slice() : [];
  if ((value > 0 || (allowZero && value === 0)) && Number.isFinite(value)) {
    arr.push(value);
  }
  return arr.length > MAX_SAMPLES ? arr.slice(arr.length - MAX_SAMPLES) : arr;
}

export function pushIncident(
  list: ProviderIncident[] | undefined,
  type: ProviderIncidentType,
  detail: string,
  modelID?: string
): ProviderIncident[] {
  const arr = Array.isArray(list) ? list.slice() : [];
  arr.unshift({
    timestamp: Date.now(),
    type,
    modelID,
    detail: detail.slice(0, 160),
  });
  return arr.slice(0, MAX_INCIDENTS);
}

export function isTimeoutErrorText(text: string, statusCode?: number): boolean {
  if (statusCode && [408, 502, 504, 522, 524].includes(statusCode)) return true;
  const lower = text.toLowerCase();
  return (
    lower.includes("timeout") ||
    lower.includes("timed out") ||
    lower.includes("etimedout") ||
    lower.includes("deadline") ||
    lower.includes("connection reset") ||
    lower.includes("econnreset") ||
    lower.includes("unexpected eof") ||
    lower.includes("504") ||
    lower.includes("502") ||
    lower.includes("stall") ||
    lower.includes("socket hang up") ||
    lower.includes("\u8d85\u65f6")
  );
}

const SLOW_TTFT_THRESHOLD_MS = 22_000;

interface ActiveTurnContext {
  dispatchedAt: number;
  providerID: string;
  modelID: string;
  firstTokenRecorded: boolean;
  ttftMs: number;
  consecutiveToolErrors: number;
  hallucinationFlagged: boolean;
}

const MAX_ACTIVE_TURN_TELEMETRY = 256;
const MAX_PROCESSED_MESSAGE_KEYS = 2048;
const MAX_PROCESSED_TOOL_KEYS = 4096;

const activeTurnsBySession = new Map<string, ActiveTurnContext>();
const processedMessageKeys = new Set<string>();
const processedToolPartKeys = new Set<string>();

function addBoundedKey(set: Set<string>, key: string, max: number): boolean {
  if (set.has(key)) return false;
  while (set.size >= max) {
    const oldest = set.values().next().value;
    if (oldest === undefined) break;
    set.delete(oldest);
  }
  set.add(key);
  return true;
}

export function clearActiveTurnTelemetry(sessionID: string): void {
  if (sessionID) activeTurnsBySession.delete(sessionID);
}

export function forgetSessionTelemetry(sessionIDs: string[]): void {
  for (const id of sessionIDs) {
    if (!id) continue;
    activeTurnsBySession.delete(id);
    const retryPrefix = `retry:${id}:`;
    for (const key of processedMessageKeys) {
      if (key.startsWith(retryPrefix)) processedMessageKeys.delete(key);
    }
    const toolPrefix = `${id}:`;
    for (const key of processedToolPartKeys) {
      if (key.startsWith(toolPrefix)) processedToolPartKeys.delete(key);
    }
  }
}

function resolveSessionProvider(sessionID: string): { providerID: string; modelID: string } | null {
  const ctx = activeTurnsBySession.get(sessionID);
  if (ctx?.providerID) {
    return { providerID: ctx.providerID, modelID: ctx.modelID };
  }
  const turns = workspace.messagesBySession[sessionID] ?? [];
  for (let i = turns.length - 1; i >= 0; i--) {
    const info = turns[i].info;
    if (info.providerID) {
      return { providerID: info.providerID, modelID: info.modelID || "" };
    }
  }
  if (workspace.selectedModel?.providerID) {
    return {
      providerID: workspace.selectedModel.providerID,
      modelID: workspace.selectedModel.modelID,
    };
  }
  return null;
}

export function recordPromptDispatched(
  sessionID: string,
  providerID?: string,
  modelID?: string
) {
  const pid = providerID || workspace.selectedModel?.providerID || "";
  const mid = modelID || workspace.selectedModel?.modelID || "";
  if (!pid || !sessionID) return;
  if (activeTurnsBySession.has(sessionID)) activeTurnsBySession.delete(sessionID);
  while (activeTurnsBySession.size >= MAX_ACTIVE_TURN_TELEMETRY) {
    const oldest = activeTurnsBySession.keys().next().value;
    if (oldest === undefined) break;
    activeTurnsBySession.delete(oldest);
  }
  activeTurnsBySession.set(sessionID, {
    dispatchedAt: Date.now(),
    providerID: pid,
    modelID: mid,
    firstTokenRecorded: false,
    ttftMs: 0,
    consecutiveToolErrors: 0,
    hallucinationFlagged: false,
  });
}

export function recordFirstToken(sessionID: string) {
  const ctx = activeTurnsBySession.get(sessionID);
  if (!ctx || ctx.firstTokenRecorded || !ctx.providerID) return;
  ctx.firstTokenRecorded = true;
  const ttftMs = Math.max(40, Date.now() - ctx.dispatchedAt);
  ctx.ttftMs = ttftMs;

  setWorkspace(
    produce((state) => {
      const rec = (state.providerTelemetry[ctx.providerID] ||= emptyStats(ctx.providerID));
      rec.ttftSamplesMs = pushSample(rec.ttftSamplesMs, ttftMs);
      const m = ensureModelStats(rec, ctx.modelID);
      if (m) {
        m.ttftSamplesMs = pushSample(m.ttftSamplesMs, ttftMs);
      }
      if (ttftMs >= SLOW_TTFT_THRESHOLD_MS) {
        rec.timeoutTurns += 1;
        if (m) m.timeoutTurns += 1;
        rec.recentIncidents = pushIncident(
          rec.recentIncidents,
          "timeout",
          `Slow TTFT (${(ttftMs / 1000).toFixed(1)}s)`,
          ctx.modelID
        );
      }
      rec.updatedAt = Date.now();
      if (m) m.updatedAt = rec.updatedAt;
    })
  );
  schedulePersistTelemetry();
}

export function recordSessionRetry(sessionID: string, attempt: number, message?: string) {
  const resolved = resolveSessionProvider(sessionID);
  if (!resolved) return;
  const dedupKey = `retry:${sessionID}:${attempt}:${message || ""}`;
  if (!addBoundedKey(processedMessageKeys, dedupKey, MAX_PROCESSED_MESSAGE_KEYS)) return;

  const isTimeout = isTimeoutErrorText(message || "");
  setWorkspace(
    produce((state) => {
      const rec = (state.providerTelemetry[resolved.providerID] ||= emptyStats(
        resolved.providerID
      ));
      rec.retryCount += 1;
      if (isTimeout) rec.timeoutTurns += 1;
      const m = ensureModelStats(rec, resolved.modelID);
      if (m) {
        m.retryCount += 1;
        if (isTimeout) m.timeoutTurns += 1;
        m.updatedAt = Date.now();
      }
      rec.recentIncidents = pushIncident(
        rec.recentIncidents,
        isTimeout ? "timeout" : "retry",
        message || `Retry #${attempt}`,
        resolved.modelID
      );
      rec.updatedAt = Date.now();
    })
  );
  schedulePersistTelemetry();
}

const SHELL_TOOL_NAMES = new Set(["bash", "shell", "run_command", "run_shell_command"]);
const SHELL_EXIT_CODE_RE = /(?:\bexit(?:ed with)? (?:code|status) \d+|\(exit code \d+\))/i;

function isNonModelToolFailure(part: Extract<MessagePart, { type: "tool" }>): boolean {
  if (part.state.status !== "error") return false;
  const outcome = String(part.state.metadata?.outcome ?? "").toLowerCase();
  if (outcome === "cancelled" || outcome === "interrupted" || outcome === "outcome_unknown") {
    return true;
  }
  const errText = part.state.error || "";
  if (!errText) return false;
  const lower = errText.toLowerCase();
  if (
    lower.includes("interrupted before completion") ||
    lower.includes("tool execution was canceled") ||
    lower.includes("tool execution was cancelled") ||
    lower.includes("tool call did not start") ||
    lower.includes("[outcome_unknown]") ||
    lower.includes("turn ended before the subagent reported") ||
    lower.includes("operation not permitted") ||
    lower.includes("task is not running") ||
    lower.includes("context canceled") ||
    lower.includes("context deadline exceeded") ||
    lower.includes("user rejected") ||
    lower.includes("approval declined") ||
    lower.includes("requires desktop confirmation") ||
    lower.includes("unavailable in unattended mode") ||
    lower.includes("question was dismissed") ||
    lower.includes("tool call denied by pre-tool hook") ||
    /^error:\s*allow\b/i.test(errText.trim())
  ) {
    return true;
  }
  const toolName = (part.tool || "").trim().toLowerCase();
  if (!SHELL_TOOL_NAMES.has(toolName)) return false;
  const exitCode = part.state.metadata?.exitCode;
  if (typeof exitCode === "number" && exitCode !== 0) return true;
  return SHELL_EXIT_CODE_RE.test(errText);
}

export function recordToolPartUpdate(part: MessagePart) {
  if (part.type !== "tool") return;
  const status = part.state.status;
  if (status !== "completed" && status !== "error") return;

  const dedupKey = `${part.sessionID}:${part.messageID}:${part.id}:${status}`;
  if (!addBoundedKey(processedToolPartKeys, dedupKey, MAX_PROCESSED_TOOL_KEYS)) return;

  if (status === "error" && isNonModelToolFailure(part)) {
    return;
  }

  const resolved = resolveSessionProvider(part.sessionID);
  if (!resolved) return;

  const ctx = activeTurnsBySession.get(part.sessionID);
  let isHallucinationLoop = false;
  if (status === "error") {
    if (ctx) {
      ctx.consecutiveToolErrors += 1;
      if (ctx.consecutiveToolErrors >= 3 && !ctx.hallucinationFlagged) {
        ctx.hallucinationFlagged = true;
        isHallucinationLoop = true;
      }
    }
  } else if (ctx) {
    ctx.consecutiveToolErrors = 0;
  }

  setWorkspace(
    produce((state) => {
      const rec = (state.providerTelemetry[resolved.providerID] ||= emptyStats(
        resolved.providerID
      ));
      rec.toolCallsTotal += 1;
      const m = ensureModelStats(rec, resolved.modelID);
      if (m) {
        m.toolCallsTotal += 1;
      }
      if (status === "error") {
        rec.toolCallsFailed += 1;
        if (m) m.toolCallsFailed += 1;
        const errDetail = `${part.tool}: ${part.state.error || "failed"}`;
        if (isHallucinationLoop) {
          rec.hallucinationFlags += 1;
          if (m) m.hallucinationFlags += 1;
          rec.recentIncidents = pushIncident(
            rec.recentIncidents,
            "hallucination_loop",
            errDetail,
            resolved.modelID
          );
        } else {
          rec.recentIncidents = pushIncident(
            rec.recentIncidents,
            "tool_error",
            errDetail,
            resolved.modelID
          );
        }
      }
      rec.updatedAt = Date.now();
      if (m) m.updatedAt = rec.updatedAt;
    })
  );
  schedulePersistTelemetry();
}

export function isUserAbortError(info?: MessageInfo | null): boolean {
  if (!info?.error || isUpstreamRequestCanceled(info.error)) return false;
  const kind = (info.error.data?.kind || "").trim();
  if (kind) return kind === "aborted";
  const name = (info.error.name || "").toLowerCase();
  const msg = (info.error.data?.message || "").toLowerCase();
  if (/connection aborted|econnaborted|software caused connection abort/.test(msg)) return false;
  return name.includes("abort") || msg.includes("aborted") || msg.includes("abort");
}

/** The runner watchdog stopped a silent turn; not a provider or model failure. */
export function isRunnerStallError(info?: MessageInfo | null): boolean {
  return info?.error?.name === "RunnerStalledError";
}

/**
 * The running engine does not know this provider/model (usually a stale model
 * catalog after models.json changed). Switching model or refreshing the catalog
 * is the only way forward; retrying the same request cannot help.
 */
export function isModelUnavailableError(info?: MessageInfo | null): boolean {
  if (!info?.error) return false;
  const name = (info.error.name || "").toLowerCase();
  const msg = (info.error.data?.message || "").toLowerCase();
  return (
    name === "providermodelnotfounderror" ||
    msg.includes("model not found") ||
    msg.includes("is not loaded in the running engine")
  );
}

// Out of balance, credits or prepaid quota (余额不足, 积分不足, 欠费). Chinese is
// \u-escaped for the i18n lint. Rate limits ("429", "均已限额") are not billing.
const BALANCE_RE =
  /insufficient.?(quota|balance|credits?|funds)|exceeded your current quota|credit balance|out of credits|payment required|plan limit reached|daily usage limit|usage limit reached|freeusagelimiterror|\u4f59\u989d\u4e0d\u8db3|\u989d\u5ea6\u5df2\u7528\u5b8c|\u914d\u989d\u5df2\u7528\u5c3d|\u8c03\u7528\u6b21\u6570\u5df2\u8fbe\u4e0a\u9650|\u79ef\u5206\u4e0d\u8db3|\u6b20\u8d39/;

/**
 * The provider refused the request because the account has no balance left.
 * Retrying the same model cannot help until the user tops up, and the endpoint
 * itself is fine, so this is not counted against its stability.
 */
export function isBalanceError(info?: MessageInfo | null): boolean {
  if (!info?.error) return false;
  if (info.error.data?.statusCode === 402) return true;
  return BALANCE_RE.test((info.error.data?.message || "").toLowerCase());
}

/**
 * The model rejected the request because the conversation no longer fits its
 * window. Retrying the same prompt cannot help: the session has to be compacted
 * (or branched) first, so the error card offers compaction instead of a retry.
 */
export function isContextOverflowError(info?: MessageInfo | null): boolean {
  const name = (info?.error?.name || "").toLowerCase();
  const msg = (info?.error?.data?.message || "").toLowerCase();
  return (
    name === "contextoverflowerror" ||
    name === "messageoutputlengtherror" ||
    msg.includes("context limit") ||
    msg.includes("context length") ||
    msg.includes("context window") ||
    msg.includes("maximum context") ||
    msg.includes("too many tokens") ||
    msg.includes("prompt is too long") ||
    msg.includes("reduce the length")
  );
}

export function isNonEndpointTurnError(info?: MessageInfo | null): boolean {
  if (!info?.error) return false;
  if (
    isUserAbortError(info) ||
    isRunnerStallError(info) ||
    isBalanceError(info) ||
    isContextOverflowError(info)
  ) {
    return true;
  }
  return !decideAutoFailover(info.error, 60_000).penalize;
}

export function recordAssistantTurnUpdated(info: MessageInfo) {
  if (info.role !== "assistant") return;
  const pid = info.providerID || resolveSessionProvider(info.sessionID)?.providerID;
  const mid = info.modelID || resolveSessionProvider(info.sessionID)?.modelID || "";
  if (!pid) return;

  const existingCtx = activeTurnsBySession.get(info.sessionID);
  if (existingCtx) {
    existingCtx.providerID = pid;
    if (mid) existingCtx.modelID = mid;
  }

  if (info.error) {
    if (isUserAbortError(info) || isRunnerStallError(info)) {
      activeTurnsBySession.delete(info.sessionID);
      return;
    }
    const errKey = `${info.id}:error`;
    if (!addBoundedKey(processedMessageKeys, errKey, MAX_PROCESSED_MESSAGE_KEYS)) return;
    activeTurnsBySession.delete(info.sessionID);

    const errMsg = info.error.data?.message || info.error.name || "API Error";
    const statusCode = info.error.data?.statusCode;
    if (isBalanceError(info)) {
      // The account is out of money; the endpoint is healthy. The auto pool
      // still rests this candidate so other turns do not hit the same wall.
      reportAutoCandidateOutcome({
        providerID: pid,
        modelID: mid,
        ok: false,
        statusCode,
        message: errMsg,
        class: "quota",
      });
      return;
    }
    if (isNonEndpointTurnError(info)) {
      // Request-payload (400/413/422), context-window, content-policy, or
      // interrupted mutating-tool errors are not endpoint instability; mirror
      // backend breaker.go and do not penalize provider stability scores.
      return;
    }
    const isTimeout = isTimeoutErrorText(errMsg, statusCode);

    setWorkspace(
      produce((state) => {
        const rec = (state.providerTelemetry[pid] ||= emptyStats(pid));
        rec.totalTurns += 1;
        rec.errorTurns += 1;
        if (isTimeout) rec.timeoutTurns += 1;
        const m = ensureModelStats(rec, mid);
        if (m) {
          m.totalTurns += 1;
          m.errorTurns += 1;
          if (isTimeout) m.timeoutTurns += 1;
          m.updatedAt = Date.now();
        }
        rec.recentIncidents = pushIncident(
          rec.recentIncidents,
          isTimeout ? "timeout" : "api_error",
          statusCode ? `HTTP ${statusCode}: ${errMsg}` : errMsg,
          mid
        );
        rec.updatedAt = Date.now();
      })
    );
    schedulePersistTelemetry();
    reportAutoCandidateOutcome({
      providerID: pid,
      modelID: mid,
      ok: false,
      statusCode,
      message: errMsg,
    });
    return;
  }

  if (info.time?.completed && info.time.completed > 0) {
    const okKey = `${info.id}:completed`;
    if (!addBoundedKey(processedMessageKeys, okKey, MAX_PROCESSED_MESSAGE_KEYS)) return;

    const durationMs = Math.max(0, info.time.completed - (info.time.created || info.time.completed));
    const outTokens = info.tokens?.output ?? 0;
    const tps =
      outTokens > 3 && durationMs > 250
        ? Math.round((outTokens / (durationMs / 1000)) * 10) / 10
        : 0;
    const cacheRead = info.tokens?.cache?.read ?? 0;
    const cacheWrite = info.tokens?.cache?.write ?? 0;
    const totalInput = (info.tokens?.input ?? 0) + cacheRead + cacheWrite;
    const hasCacheHit = cacheRead > 0;
    const isCacheEligible = hasCacheHit || totalInput >= 2048;
    const hasReasoning = (info.tokens?.reasoning ?? 0) > 0;

    setWorkspace(
      produce((state) => {
        const rec = (state.providerTelemetry[pid] ||= emptyStats(pid));
        rec.totalTurns += 1;
        rec.successTurns += 1;
        if (tps > 0 && tps < 800) {
          rec.tpsSamples = pushSample(rec.tpsSamples, tps);
        }
        if (hasCacheHit) rec.cacheHitTurns += 1;
        if (isCacheEligible) rec.cacheEligibleTurns = (rec.cacheEligibleTurns || 0) + 1;
        if (hasReasoning) rec.reasoningTurns = (rec.reasoningTurns || 0) + 1;
        const m = ensureModelStats(rec, mid);
        if (m) {
          m.totalTurns += 1;
          m.successTurns += 1;
          if (tps > 0 && tps < 800) {
            m.tpsSamples = pushSample(m.tpsSamples, tps);
          }
          if (hasCacheHit) m.cacheHitTurns += 1;
          if (isCacheEligible) m.cacheEligibleTurns = (m.cacheEligibleTurns || 0) + 1;
          if (hasReasoning) m.reasoningTurns = (m.reasoningTurns || 0) + 1;
          m.updatedAt = Date.now();
        }
        rec.updatedAt = Date.now();
      })
    );
    schedulePersistTelemetry();
    // Report time-to-first-token, not the full agentic turn duration, so the
    // shared breaker's latency average reflects the model's responsiveness.
    const ttftMs = activeTurnsBySession.get(info.sessionID)?.ttftMs ?? 0;
    activeTurnsBySession.delete(info.sessionID);
    reportAutoCandidateOutcome({
      providerID: pid,
      modelID: mid,
      ok: true,
      latencyMs: ttftMs > 0 ? ttftMs : undefined,
    });
  }
}

export function recordUserRevertAction(sessionID: string, messageID?: string) {
  const turns = workspace.messagesBySession[sessionID] ?? [];
  let targetProviderID = "";
  let targetModelID = "";

  if (messageID) {
    const idx = turns.findIndex((t) => t.info.id === messageID);
    for (let i = idx >= 0 ? idx : turns.length - 1; i < turns.length; i++) {
      if (turns[i]?.info.role === "assistant" && turns[i].info.providerID) {
        targetProviderID = turns[i].info.providerID!;
        targetModelID = turns[i].info.modelID || "";
        break;
      }
    }
  }
  if (!targetProviderID) {
    const resolved = resolveSessionProvider(sessionID);
    if (!resolved) return;
    targetProviderID = resolved.providerID;
    targetModelID = resolved.modelID;
  }

  setWorkspace(
    produce((state) => {
      const rec = (state.providerTelemetry[targetProviderID] ||= emptyStats(targetProviderID));
      rec.revertCount += 1;
      rec.hallucinationFlags += 1;
      const m = ensureModelStats(rec, targetModelID);
      if (m) {
        m.revertCount += 1;
        m.hallucinationFlags += 1;
        m.updatedAt = Date.now();
      }
      rec.recentIncidents = pushIncident(
        rec.recentIncidents,
        "user_revert",
        "User reverted conversation/code checkpoint",
        targetModelID
      );
      rec.updatedAt = Date.now();
    })
  );
  schedulePersistTelemetry();
}

export function recordUserAbortAction(sessionID: string) {
  const ctx = activeTurnsBySession.get(sessionID);
  activeTurnsBySession.delete(sessionID);
  if (!ctx || !ctx.providerID) return;
  const elapsedMs = Date.now() - ctx.dispatchedAt;
  if (elapsedMs < 10_000) return;

  setWorkspace(
    produce((state) => {
      const rec = (state.providerTelemetry[ctx.providerID] ||= emptyStats(ctx.providerID));
      rec.timeoutTurns += 1;
      const m = ensureModelStats(rec, ctx.modelID);
      if (m) {
        m.timeoutTurns += 1;
        m.updatedAt = Date.now();
      }
      rec.recentIncidents = pushIncident(
        rec.recentIncidents,
        "timeout",
        `Aborted after ${(elapsedMs / 1000).toFixed(0)}s stall`,
        ctx.modelID
      );
      rec.updatedAt = Date.now();
    })
  );
  schedulePersistTelemetry();
}

export function recordProbeTelemetry(
  providerID: string,
  ok: boolean,
  latencyMs?: number,
  error?: string,
  modelID?: string
) {
  const pid = providerID.trim();
  if (!pid) return;
  setWorkspace(
    produce((state) => {
      const rec = (state.providerTelemetry[pid] ||= emptyStats(pid));
      const now = Date.now();
      rec.lastProbeOk = ok;
      if (latencyMs && latencyMs > 0) {
        rec.lastProbeLatencyMs = latencyMs;
      }
      const m = ensureModelStats(rec, modelID);
      if (m) {
        m.lastProbeOk = ok;
        m.lastProbeLatencyMs = latencyMs && latencyMs > 0 ? latencyMs : undefined;
        m.updatedAt = now;
      }
      if (!ok && error) {
        const isTimeout = isTimeoutErrorText(error);
        if (isTimeout) rec.timeoutTurns += 1;
        rec.recentIncidents = pushIncident(
          rec.recentIncidents,
          isTimeout ? "timeout" : "api_error",
          error,
          modelID
        );
      }
      rec.updatedAt = now;
    })
  );
  schedulePersistTelemetry();
}

export type ProviderModelProbeInput = Parameters<typeof hoxiAPI.testProviderModel>[0];

/** Sends a one-shot probe request to a provider model and records it in provider telemetry. */
export async function probeProviderModel(
  input: ProviderModelProbeInput
): Promise<{ ok: boolean; latencyMs?: number; error?: string }> {
  const pid = input.providerID;
  try {
    const res = await hoxiAPI.testProviderModel(input);
    if (pid) recordProbeTelemetry(pid, res.ok, res.latencyMs, res.error, input.modelID);
    return res;
  } catch (err: any) {
    if (pid) recordProbeTelemetry(pid, false, undefined, err?.message || String(err), input.modelID);
    throw err;
  }
}
