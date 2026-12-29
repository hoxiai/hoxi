// web/src/store/auto-failover.ts
//
// When a turn sent through an auto pool fails, decide whether moving to the
// next pool candidate can help, how long the failed candidate should rest, and
// remember each switch so the timeline shows "switched from X to Y" instead of
// a dead-end error with manual retry buttons.
import { createSignal } from "solid-js";
import type { SkillSelection } from "../services/api";
import { reportAutoCandidateOutcome } from "./auto-breaker";
import { isExternalCLITarget, nextCLIBackup, sharesCLIChannel, type CLIBackupPlan } from "./cli-failover";
import {
  detectRequiredAttachmentModalities,
  getEffectivePoolCandidates,
  isAutoModel,
  markAutoCandidateCooldown,
  resolveAutoModelTarget,
} from "./auto-models";
import {
  readStorageJSON,
  workspace,
  writeStorageJSON,
  type ReasoningEffort,
  type SelectedModel,
} from "./workspace-state";

export type AutoFailoverFaultKind =
  | "aborted"
  | "upstream_canceled"
  | "stalled"
  | "no_turn_replay"
  | "outcome_unknown"
  | "context"
  | "policy"
  | "model"
  | "quota"
  | "rateLimit"
  | "auth"
  | "server"
  | "network"
  | "regionUnavailable"
  | "regionCooldown" // Legacy local rejection, not a cooldown to apply.
  | "proxyUnavailable"
  | "unsupportedEffort"
  | "modelCatalogUnavailable"
  | "badRequest";

export interface AutoFailoverError {
  name: string;
  data?: {
    message?: string;
    statusCode?: number;
    isRetryable?: boolean;
    kind?: AutoFailoverFaultKind | string;
    retryAfterMs?: number;
    cliRequestId?: string;
    cliCanFallback?: boolean;
  };
}

export function isUpstreamRequestCanceled(error?: AutoFailoverError): boolean {
  // Older transcripts used kind=aborted for an HTTP 499 from the model service.
  return error?.data?.statusCode === 499 || error?.data?.kind === "upstream_canceled";
}

export type AutoFailoverReason =
  | "region"
  | "rateLimit"
  | "quota"
  | "auth"
  | "model"
  | "server"
  | "network"
  | "other";

export interface AutoFailoverDecision {
  /** Retry the prompt on the next pool candidate. */
  failover: boolean;
  /** The failure is the endpoint's fault, so the candidate should rest. */
  penalize: boolean;
  reason: AutoFailoverReason;
}

// An unknown error that arrives this fast is almost always the endpoint, not
// the conversation, so it is worth one more candidate.
const FAST_FAILURE_MS = 45_000;
// Every candidate in the pool may be tried once, but a pool of many look-alike
// endpoints should not turn one prompt into a long chain of resends.
const MAX_FAILOVER_ATTEMPTS = 5;
const MAX_RESET_WAIT_MS = 24 * 60 * 60 * 1000;
const QUOTA_RESET_PROMOTE_AFTER_MS = 10 * 60 * 1000;

export const MAX_TURN_RETRY_DELAY_MS = 15_000;
export const MAX_TURN_RETRY_ATTEMPTS = 3;

// Errors caused by the conversation or by the user: another endpoint of the
// same pool would fail the same way, so the error card handles them.
const NEVER_SWITCH_NAMES = new Set([
  "runnerstallederror",
  "repeatedtoolfailureerror",
  "messageabortederror",
  "contextoverflowerror",
  "messageoutputlengtherror",
]);
// Chinese phrases below are \u-escaped for the i18n lint. They cover upstream
// wording such as 上下文过长, 内容安全, 违规, 余额不足, 额度, 均已限额, 使用量已超出,
// 频率, 限流, 请求过于频繁, 鉴权, 认证失败, 服务繁忙/不可用, 连接失败/中断.
const ABORT_RE = /\baborted?\b/;
const CONTEXT_RE =
  /context (limit|length|window)|maximum context|too many tokens|prompt is too long|reduce the length|\u4e0a\u4e0b\u6587.*(\u8d85|\u8fc7\u957f)/;
const POLICY_RE = /content.?(policy|filter|management)|safety (system|policy)|\u5185\u5bb9\u5b89\u5168|\u8fdd\u89c4|\u654f\u611f\u5185\u5bb9/i;
const CYBER_POLICY_RE = /\bcyber_policy\b|this content was flagged for possible cybersecurity risk/i;
const HIGH_SPECIFICITY_POLICY_CODE_RE = /\b(?:cyber_policy|content_policy_violation|content_filter)\b/i;

export function isPolicyRejection(kind?: string, message = ""): boolean {
  // Earlier clients saved gateway-wrapped policy rejections as retryable 502s.
  if (kind === "policy" || CYBER_POLICY_RE.test(message)) return true;
  if (!kind) return POLICY_RE.test(message);
  if (kind === "server") return HIGH_SPECIFICITY_POLICY_CODE_RE.test(message);
  return false;
}
const MODEL_RE = /model not found|model_not_found|model.*not.*available|is not loaded in the running engine|unknown model/;
const QUOTA_RE =
  /insufficient.?(quota|balance|credits?|funds)|exceeded your current quota|quota exceeded for|subscription[_ ]quota[_ ]exceeded|credit balance|out of credits|payment required|billing|freeusagelimiterror|plan limit reached|daily usage limit|usage limit reached|budget exceeded|\u4f59\u989d\u4e0d\u8db3|\u989d\u5ea6|\u79ef\u5206\u4e0d\u8db3|\u6b20\u8d39|\u5747\u5df2\u9650\u989d|\u4f7f\u7528\u91cf\u5df2\u8d85\u51fa|\u914d\u989d\u5df2\u7528\u5c3d|\u8c03\u7528\u6b21\u6570\u5df2\u8fbe\u4e0a\u9650/;
const RATE_RE = /\b429\b|rate.?limit|too many requests|\u9891\u7387|\u9650\u6d41|\u8bf7\u6c42\u8fc7\u4e8e\u9891\u7e41/;
const AUTH_RE = /unauthorized|invalid api key|incorrect api key|authentication|forbidden|\u9274\u6743|\u8ba4\u8bc1\u5931\u8d25|\u65e0\u6548.{0,4}(key|\u4ee4\u724c)/;
const SERVER_RE =
  /overloaded|service unavailable|bad gateway|gateway timeout|temporarily unavailable|\b50[0234]\b|\b52[0249]\b|internal server error|backend returned an empty conversation id|failed to start conversation.{0,40}empty conversation id|\u670d\u52a1.{0,4}(\u7e41\u5fd9|\u4e0d\u53ef\u7528)/;
const NETWORK_RE =
  /timeout|timed out|econn|connection reset|connection refused|connection aborted|software caused connection abort|connection closed|closed network connection|closed idle connection|peer closed connection|close_notify|error reading a body from connection|error decoding response body|broken pipe|epipe|enetunreach|ehostunreach|eai_again|unexpected[- ]eof|\beof\b|fetch failed|network|socket|stream was interrupted|stream interrupted|connection interrupted|network interrupted|unexpectedly interrupted|read tcp|write tcp|dial tcp|tls handshake|deadline exceeded|i\/o timeout|client connection lost|server sent goaway|\u8d85\u65f6|\u6d41(\u8bfb\u53d6)?\u4e2d\u65ad|\u8fde\u63a5.{0,4}(\u5931\u8d25|\u4e2d\u65ad|\u91cd\u7f6e|\u8d85\u65f6)|\u7f51\u7edc.{0,4}(\u5f02\u5e38|\u9519\u8bef|\u4e2d\u65ad)/;
const THINKING_PROTOCOL_MISMATCH_RE =
  /(?:thinking|redacted_thinking)[\s\S]{0,60}(?:signature|must start with|expected|cannot be modified)|thought_?signature/;

export function decideAutoFailover(
  error: AutoFailoverError,
  elapsedMs: number
): AutoFailoverDecision {
  const name = (error.name || "").toLowerCase();
  const msg = `${error.data?.message || ""}`.toLowerCase();
  const status = error.data?.statusCode;
  const kind = (error.data?.kind || "").trim();
  // Not the endpoint's fault: neither switch nor bench the candidate.
  const notEndpoint = { failover: false, penalize: false, reason: "other" as const };
  const yes = (reason: AutoFailoverReason) => ({ failover: true, penalize: true, reason });

  if (isUpstreamRequestCanceled(error) || isPolicyRejection(kind, msg)) return notEndpoint;
  if (name === "streaminterruptederror" && error.data?.isRetryable === false) {
    return notEndpoint;
  }

  switch (kind) {
    case "regionUnavailable":
    case "regionCooldown":
      return { failover: true, penalize: false, reason: "region" };
    case "unsupportedEffort":
    case "proxyUnavailable":
    case "aborted":
    case "stalled":
    case "no_turn_replay":
    case "outcome_unknown":
    case "context":
      return notEndpoint;
    case "badRequest":
      if (THINKING_PROTOCOL_MISMATCH_RE.test(msg)) {
        return { failover: true, penalize: false, reason: "other" };
      }
      return notEndpoint;
    case "modelCatalogUnavailable":
      return yes("server");
    case "model":
    case "quota":
    case "rateLimit":
    case "auth":
    case "server":
    case "network":
      return yes(kind);
  }

  if (NEVER_SWITCH_NAMES.has(name) || ABORT_RE.test(name) || (ABORT_RE.test(msg) && !NETWORK_RE.test(msg))) return notEndpoint;
  if (CONTEXT_RE.test(msg)) return notEndpoint;
  if (name === "providermodelnotfounderror" || MODEL_RE.test(msg)) return yes("model");
  if (status === 402 || QUOTA_RE.test(msg)) return yes("quota");
  if (status === 429 || RATE_RE.test(msg)) return yes("rateLimit");
  if (status === 401 || status === 403 || AUTH_RE.test(msg)) return yes("auth");
  if (status === 404) return yes("model");
  if ((status !== undefined && status >= 500) || SERVER_RE.test(msg)) return yes("server");
  if (status === 408 || NETWORK_RE.test(msg)) return yes("network");
  if (error.data?.isRetryable) return yes("server");
  if (status === 400 || status === 413 || status === 422) {
    if (THINKING_PROTOCOL_MISMATCH_RE.test(msg)) {
      return { failover: true, penalize: false, reason: "other" };
    }
    return notEndpoint;
  }
  return elapsedMs < FAST_FAILURE_MS
    ? yes("other")
    : { failover: false, penalize: true, reason: "other" };
}

/** How many candidates one prompt may go through, counting the first. */
export function maxAutoFailoverAttempts(poolID: string): number {
  const size = getEffectivePoolCandidates(poolID).length;
  return Math.max(1, Math.min(size, MAX_FAILOVER_ATTEMPTS));
}

/**
 * Reads the reset time an upstream states in its error ("将在 2026-10-30
 * 22:48:16 UTC+8 重置", "try again in 20s") and returns the wait in ms, capped
 * at a day. Mirrors internal/llm/retry.go.
 */
export function parseQuotaResetMs(message: string, now = Date.now()): number | undefined {
  const text = (message || "").toLowerCase();
  if (!/\u91cd\u7f6e|\u91cd\u8bd5|\u6062\u590d|reset|retry|try again|available|until/.test(text)) return undefined;
  const cap = (ms: number) => (ms > 0 ? Math.min(ms, MAX_RESET_WAIT_MS) : undefined);

  const abs = text.match(
    /(\d{4})-(\d{2})-(\d{2})[ t](\d{2}):(\d{2})(?::(\d{2}))?(?:\.\d+)?\s*(z|(?:utc|gmt)?\s*[+-]\d{1,2}(?::?\d{2})?|utc|gmt)?/
  );
  if (abs) {
    const [, y, mo, d, h, mi, s, zone] = abs;
    const fields = [Number(y), Number(mo) - 1, Number(d), Number(h), Number(mi), Number(s || 0)] as const;
    let at: number | undefined;
    if (!zone) {
      at = new Date(...fields).getTime();
    } else {
      const offset = parseZoneOffsetMinutes(zone);
      if (offset !== undefined) at = Date.UTC(...fields) - offset * 60_000;
    }
    if (at !== undefined && at > now) return cap(at - now);
  }

  const rel =
    text.match(
      /(?:retry[-_\s]+after|try\s+again\s+in|reset(?:s|\s+in)?|in|after)\s*[:=]?\s*(\d+(?:\.\d+)?)\s*(ms|milliseconds?|s|secs?|seconds?|m|mins?|minutes?|h|hrs?|hours?)\b/
    ) || text.match(/(\d+(?:\.\d+)?)\s*(\u6beb\u79d2|\u79d2|\u5206\u949f|\u5c0f\u65f6)\s*\u540e/);
  if (rel) {
    const n = Number(rel[1]);
    const unit = rel[2];
    const base =
      unit === "ms" || unit === "\u6beb\u79d2" || unit.startsWith("milli")
        ? 1
        : unit === "\u79d2" || unit.startsWith("s")
          ? 1000
          : unit === "\u5206\u949f" || unit.startsWith("m")
            ? 60_000
            : 3_600_000;
    return cap(n * base);
  }
  return undefined;
}

function parseZoneOffsetMinutes(zone: string): number | undefined {
  const z = zone.trim().replace(/^(utc|gmt)/, "").trim();
  if (!z || z === "z") return 0;
  const m = z.match(/^([+-])(\d{1,2})(?::?(\d{2}))?$/);
  if (!m) return undefined;
  const hours = Number(m[2]);
  const minutes = Number(m[3] || 0);
  if (hours > 14 || minutes > 59) return undefined;
  return (m[1] === "-" ? -1 : 1) * (hours * 60 + minutes);
}

// ---------------------------------------------------------------------------
// Failover notices shown on the failed turn.

export interface AutoFailoverNotice {
  sessionID: string;
  from: { providerID: string; modelID: string };
  to: { providerID: string; modelID: string };
  reason: AutoFailoverReason;
  at: number;
  cooldownUntil?: number;
}

export const AUTO_FAILOVER_STORAGE_KEY = "hoxi:auto-failover:v1";
const NOTICE_TTL_MS = 7 * 24 * 60 * 60 * 1000;
const MAX_NOTICES = 200;
// A failed turn is marked completed just before session.error arrives and the
// next candidate is dispatched, so the switch lands shortly after it.
const NOTICE_MATCH_WINDOW_MS = 120_000;
const AUTO_FAILOVER_PENDING_TTL_MS = 5_000;
const autoFailoverPendingAtBySession = new Map<string, number>();

export function markAutoFailoverPending(sessionID: string): void {
  if (!sessionID) return;
  autoFailoverPendingAtBySession.set(sessionID, Date.now());
}

export function clearAutoFailoverPending(sessionID: string): void {
  if (!sessionID) return;
  autoFailoverPendingAtBySession.delete(sessionID);
}

export function isAutoFailoverPending(sessionID: string): boolean {
  if (!sessionID) return false;
  const at = autoFailoverPendingAtBySession.get(sessionID);
  if (at === undefined) return false;
  if (Date.now() - at > AUTO_FAILOVER_PENDING_TTL_MS) {
    autoFailoverPendingAtBySession.delete(sessionID);
    return false;
  }
  return true;
}

function loadNotices(): AutoFailoverNotice[] {
  const parsed = readStorageJSON<AutoFailoverNotice[]>(AUTO_FAILOVER_STORAGE_KEY);
  const cutoff = Date.now() - NOTICE_TTL_MS;
  return Array.isArray(parsed) ? parsed.filter((n) => n && n.at > cutoff) : [];
}

const [autoFailoverNotices, setAutoFailoverNotices] = createSignal<AutoFailoverNotice[]>(loadNotices());

export function recordAutoFailover(notice: AutoFailoverNotice): void {
  const next = [...autoFailoverNotices(), notice].slice(-MAX_NOTICES);
  setAutoFailoverNotices(next);
  writeStorageJSON(AUTO_FAILOVER_STORAGE_KEY, next);
}

/** The switch made after this failed assistant turn, if the pool made one. */
export function findAutoFailoverNotice(info: {
  sessionID: string;
  providerID?: string;
  modelID?: string;
  time?: { created?: number; completed?: number };
  error?: AutoFailoverError;
}): AutoFailoverNotice | undefined {
  if (isUpstreamRequestCanceled(info.error)) return undefined;
  const created = info.time?.created ?? 0;
  const end = (info.time?.completed ?? created) + NOTICE_MATCH_WINDOW_MS;
  const list = autoFailoverNotices();
  for (let i = list.length - 1; i >= 0; i--) {
    const n = list[i];
    if (
      n.sessionID === info.sessionID &&
      n.from.providerID === info.providerID &&
      n.from.modelID === info.modelID &&
      n.at >= created &&
      n.at <= end
    ) {
      return n;
    }
  }
  return undefined;
}

// ---------------------------------------------------------------------------
// Per-session turn dispatch state for pool failover & same-model retry.

export const MAX_SAME_MODEL_RETRIES = 2;

export interface TurnDispatchState {
  requestID?: string;
  cliPlan?: CLIBackupPlan;
  poolID: string;
  target: { providerID: string; modelID: string };
  promptText: string;
  agent?: string;
  subagent?: string;
  effort?: ReasoningEffort;
  fastMode?: boolean;
  attachments?: Array<{ type: "file"; mime: string; filename?: string; url: string }>;
  skillSelection?: SkillSelection;
  system?: string;
  triedKeys: Set<string>;
  sameModelRetries: number;
  backendRetried: boolean;
  retrying?: boolean;
  manualModel?: SelectedModel;
  manualEffort?: ReasoningEffort;
  priorTailID?: string;
  dispatchedAt: number;
}

const lastDispatchBySession = new Map<string, TurnDispatchState>();

export function rememberTurnDispatch(sessionID: string, state: TurnDispatchState): void {
  if (!sessionID) return;
  lastDispatchBySession.set(sessionID, state);
}

export function getTurnDispatchState(sessionID: string): TurnDispatchState | undefined {
  if (!sessionID) return undefined;
  return lastDispatchBySession.get(sessionID);
}

export function clearTurnDispatchState(sessionID: string): void {
  if (!sessionID) return;
  lastDispatchBySession.delete(sessionID);
}

export function markSessionBackendRetried(sessionID: string): void {
  if (!sessionID) return;
  const st = lastDispatchBySession.get(sessionID);
  if (st) {
    st.backendRetried = true;
    st.retrying = true;
  }
}

export function clearSessionRetrying(sessionID: string): void {
  if (!sessionID) return;
  const st = lastDispatchBySession.get(sessionID);
  if (st && st.retrying) st.retrying = false;
}

export function isSessionTurnRetrying(sessionID: string): boolean {
  if (!sessionID) return false;
  if (workspace.statusBySession[sessionID]?.type === "retry") return true;
  if (isAutoFailoverPending(sessionID)) return true;
  return Boolean(lastDispatchBySession.get(sessionID)?.retrying);
}

export function noteTurnManualModelSelection(
  sessionID: string,
  model: SelectedModel,
  effort?: ReasoningEffort
): void {
  if (!sessionID) return;
  const st = lastDispatchBySession.get(sessionID);
  if (!st) return;
  st.manualModel = { ...model };
  if (effort !== undefined) st.manualEffort = effort;
}

export function noteTurnManualEffortSelection(
  sessionID: string,
  effort: ReasoningEffort
): void {
  if (!sessionID) return;
  const st = lastDispatchBySession.get(sessionID);
  if (!st) return;
  st.manualEffort = effort;
  st.effort = effort || undefined;
}

export function shouldRetrySameModelOnError(
  error: AutoFailoverError,
  decision: AutoFailoverDecision,
  state: TurnDispatchState
): boolean {
  if (!state.poolID) return false;
  if (state.backendRetried || state.sameModelRetries >= MAX_SAME_MODEL_RETRIES) return false;
  const name = (error.name || "").toLowerCase();
  // Native CLI turns already run their own in-process retry loop in Go runner.
  if (name === "runnererror" || name === "runnerprocesserror") return false;
  if (!decision.failover) return false;
  return decision.reason === "network" || decision.reason === "server";
}

export function isPermanentRetryMessage(message: string, statedResetMs = 0): boolean {
  const msg = (message || "").toLowerCase();
  if (!msg) return false;
  if (statedResetMs >= QUOTA_RESET_PROMOTE_AFTER_MS) return true;
  return (
    QUOTA_RE.test(msg) ||
    AUTH_RE.test(msg) ||
    MODEL_RE.test(msg) ||
    CONTEXT_RE.test(msg) ||
    isPolicyRejection(undefined, msg)
  );
}

export function hasWarmPrefixForCandidate(
  sessionID: string,
  candidate: { providerID: string; modelID: string }
): boolean {
  return (workspace.messagesBySession[sessionID] ?? []).some(
    (t) =>
      t.info.role === "assistant" &&
      !t.info.error &&
      (!t.info.providerID ||
        (t.info.providerID === candidate.providerID && t.info.modelID === candidate.modelID))
  );
}

export function canSwitchPoolCandidate(
  sessionID: string,
  autoState: TurnDispatchState
): boolean {
  if (!autoState.poolID) return false;
  if (autoState.triedKeys.size >= maxAutoFailoverAttempts(autoState.poolID)) return false;
  const requiredModalities = detectRequiredAttachmentModalities(autoState.attachments);
  const resolved = resolveAutoModelTarget(autoState.poolID, {
    advance: true,
    excludeKeys: autoState.triedKeys,
    requireImage: requiredModalities.includes("image"),
    requiredModalities,
    sessionID,
  });
  return Boolean(
    resolved &&
      `${resolved.providerID}/${resolved.modelID}` !==
        `${autoState.target.providerID}/${autoState.target.modelID}`
  );
}

function breakerClassForReason(reason: AutoFailoverReason): string | undefined {
  switch (reason) {
    case "rateLimit":
      return "rate_limit";
    case "quota":
      return "quota";
    case "auth":
    case "model":
      return "config";
    case "server":
    case "network":
      return "transient";
    default:
      return undefined;
  }
}

export function selectNextDispatchTarget(
  sessionID: string,
  currentError: AutoFailoverError,
  autoState: TurnDispatchState
): {
  target: { providerID: string; modelID: string };
  switchedPoolCandidate: boolean;
  reason: AutoFailoverReason;
  cooldownUntil?: number;
  errText: string;
  cliBackup?: boolean;
} | null {
  // Surface the failure and let the user decide whether to resend.
  if (isUpstreamRequestCanceled(currentError) || currentError.data?.kind === "no_turn_replay") return null;
  if (isPolicyRejection(currentError.data?.kind, currentError.data?.message)) return null;
  if (currentError.data?.cliRequestId || isExternalCLITarget(sessionID, autoState.target.providerID)) {
    if (!autoState.requestID || currentError.data?.cliRequestId !== autoState.requestID || currentError.data.cliCanFallback !== true) return null;
  }
  const errText = currentError.data?.message || currentError.name || "error";
  const status = currentError.data?.statusCode;
  const failed = autoState.target;
  const rawRetryAfterMs = currentError.data?.retryAfterMs;
  const cooldownMs =
    typeof rawRetryAfterMs === "number" && rawRetryAfterMs > 0
      ? Math.min(rawRetryAfterMs, MAX_RESET_WAIT_MS)
      : parseQuotaResetMs(errText);
  const decision = decideAutoFailover(currentError, Date.now() - autoState.dispatchedAt);
  if (decision.reason === "region" && (!currentError.data?.cliRequestId || !currentError.data.cliCanFallback)) return null;
  const lowerErrName = (currentError.name || "").toLowerCase();
  const isAbortedOrStalled =
    NEVER_SWITCH_NAMES.has(lowerErrName) ||
    ABORT_RE.test(lowerErrName) ||
    currentError.data?.kind === "aborted" ||
    currentError.data?.kind === "stalled" ||
    currentError.data?.kind === "outcome_unknown" ||
    (lowerErrName === "streaminterruptederror" && currentError.data?.isRetryable === false);
  if (autoState.manualModel && !isAbortedOrStalled) {
    if (autoState.poolID && decision.penalize) {
      markAutoCandidateCooldown(failed.providerID, failed.modelID, errText, status, cooldownMs);
      reportAutoCandidateOutcome({
        providerID: failed.providerID,
        modelID: failed.modelID,
        ok: false,
        statusCode: status,
        message: errText,
        class: breakerClassForReason(decision.reason),
      });
    }
    const manual = autoState.manualModel;
    autoState.manualModel = undefined;
    if (autoState.manualEffort !== undefined) {
      autoState.effort = autoState.manualEffort || undefined;
      autoState.manualEffort = undefined;
    }
    const requiredModalities = detectRequiredAttachmentModalities(autoState.attachments);
    const nextPoolID = isAutoModel(manual) ? manual.modelID : "";
    const resolvedManual = nextPoolID
      ? resolveAutoModelTarget(nextPoolID, {
          advance: true,
          excludeKeys: autoState.triedKeys,
          requireImage: requiredModalities.includes("image"),
          requiredModalities,
          sessionID,
        })
      : manual;
    if (resolvedManual) {
      const switched =
        `${resolvedManual.providerID}/${resolvedManual.modelID}` !==
        `${failed.providerID}/${failed.modelID}`;
      autoState.poolID = nextPoolID;
      autoState.cliPlan = undefined;
      autoState.target = { ...resolvedManual };
      autoState.triedKeys.add(`${resolvedManual.providerID}/${resolvedManual.modelID}`);
      autoState.sameModelRetries = 0;
      autoState.backendRetried = false;
      autoState.retrying = true;
      autoState.dispatchedAt = Date.now();
      return {
        target: { ...resolvedManual },
        switchedPoolCandidate: switched,
        reason: decision.reason,
        cooldownUntil: cooldownMs ? Date.now() + cooldownMs : undefined,
        errText,
      };
    }
  }
  const hasWarmPrefixOnFailed = hasWarmPrefixForCandidate(sessionID, failed);
  if (decision.failover && !autoState.poolID && autoState.cliPlan) {
    const target = nextCLIBackup(sessionID, autoState, currentError);
    if (!target) return null;
    autoState.triedKeys.add(`${target.providerID}/${target.modelID}`);
    autoState.target = target;
    autoState.effort = undefined;
    autoState.fastMode = undefined;
    autoState.sameModelRetries = 0;
    autoState.backendRetried = false;
    autoState.retrying = true;
    autoState.dispatchedAt = Date.now();
    return { target, switchedPoolCandidate: true, reason: decision.reason, errText, cliBackup: true };
  }
  // Preserve multi-turn KV cache on transient network/5xx blips by retrying the
  // warm sticky candidate once before cooling it down and switching providers.
  const preferSameModelForCache =
    Boolean(autoState.poolID) &&
    hasWarmPrefixOnFailed &&
    autoState.sameModelRetries === 0 &&
    shouldRetrySameModelOnError(currentError, decision, autoState);

  if (autoState.poolID && decision.penalize && !preferSameModelForCache) {
    markAutoCandidateCooldown(failed.providerID, failed.modelID, errText, status, cooldownMs);
    reportAutoCandidateOutcome({
      providerID: failed.providerID,
      modelID: failed.modelID,
      ok: false,
      statusCode: status,
      message: errText,
      class: breakerClassForReason(decision.reason),
    });
  }
  let nextCand: { providerID: string; modelID: string } | null = null;
  if (
    autoState.poolID &&
    decision.failover &&
    !preferSameModelForCache &&
    autoState.triedKeys.size < maxAutoFailoverAttempts(autoState.poolID)
  ) {
    const requiredModalities = detectRequiredAttachmentModalities(autoState.attachments);
    const excludeKeys = new Set(autoState.triedKeys);
    if (decision.reason === "region") {
      for (const c of getEffectivePoolCandidates(autoState.poolID)) {
        if (sharesCLIChannel(c.providerID, failed.providerID)) excludeKeys.add(`${c.providerID}/${c.modelID}`);
      }
    }
    const resolved = resolveAutoModelTarget(autoState.poolID, {
      advance: true,
      excludeKeys,
      requireImage: requiredModalities.includes("image"),
      requiredModalities,
      sessionID,
    });
    if (resolved && `${resolved.providerID}/${resolved.modelID}` !== `${failed.providerID}/${failed.modelID}`) {
      nextCand = resolved;
    }
  }
  const sameModelRetry =
    Boolean(autoState.poolID) &&
    !nextCand &&
    shouldRetrySameModelOnError(currentError, decision, autoState);
  if (!nextCand && !sameModelRetry) return null;
  const target = nextCand ?? failed;
  if (nextCand) {
    autoState.triedKeys.add(`${nextCand.providerID}/${nextCand.modelID}`);
    autoState.target = nextCand;
  } else {
    autoState.sameModelRetries += 1;
  }
  autoState.retrying = true;
  autoState.dispatchedAt = Date.now();
  return {
    target,
    switchedPoolCandidate: Boolean(nextCand),
    reason: decision.reason,
    cooldownUntil: cooldownMs ? Date.now() + cooldownMs : undefined,
    errText,
  };
}
