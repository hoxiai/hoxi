// web/src/store/side-chat.ts
// Bounded per-session state for read-only Side Chat questions asked beside a
// running or idle main conversation without polluting its context.
import { createSignal } from "solid-js";
import { createStore, produce } from "solid-js/store";
import { t } from "../i18n";
import { errorMessageOf } from "../services/http";
import {
  askSideChat,
  type SideChatHistoryItem,
  type SideChatSnapshotMeta,
} from "../services/side-chat-api";
import { AUTO_PROVIDER_ID, getEffectivePoolCandidates, peekAutoModelTarget } from "./auto-models";
import { peekOrchestratorConcreteModel } from "./orchestrator-mode";
import {
  getInternalLLMProviderModelGroups,
  getSideChatProviderModelGroups,
  LOCAL_CLI_RUNTIME_PROVIDERS,
  type ConnectedProviderGroup,
} from "./provider-catalog";
import { sessionDirectory } from "./session-query";
import {
  ORCHESTRATOR_PROVIDER_ID,
  readStorageJSON,
  removeStorageItem,
  workspace,
  writeStorageJSON,
  type SelectedModel,
} from "./workspace-state";

export const SIDE_CHAT_MODEL_KEY = "hoxi:side-chat-model:v1";

export type SideChatModelIssue = "disconnected" | "no-model" | "no-providers";

export interface SideChatModelState {
  mode: "pinned" | "follow-session";
  model?: SelectedModel;
  runtime?: string;
  isLocalCLI?: boolean;
  sessionModel?: SelectedModel;
  sessionModelSupported: boolean;
  sessionModelIssue?: SideChatModelIssue;
  supported: boolean;
  issue?: SideChatModelIssue;
}

export interface SideChatEntry {
  id: string;
  question: string;
  quote?: string;
  status: "pending" | "answered" | "error";
  answer?: string;
  error?: string;
  providerID?: string;
  modelID?: string;
  durationMs?: number;
  snapshot?: SideChatSnapshotMeta;
  createdAt: number;
}

const MAX_SIDE_CHAT_SESSIONS = 32;
const MAX_ENTRIES_PER_SESSION = 30;
const MAX_HISTORY_CARRIED = 12;

function parseSideChatModelInput(
  value: SelectedModel | string | null | undefined
): SelectedModel | null {
  if (!value) return null;
  if (typeof value === "string") {
    const trimmed = value.trim();
    const slash = trimmed.indexOf("/");
    if (slash <= 0 || slash >= trimmed.length - 1) return null;
    const providerID = trimmed.slice(0, slash).trim();
    const modelID = trimmed.slice(slash + 1).trim();
    return providerID && modelID ? { providerID, modelID } : null;
  }
  const providerID = value.providerID?.trim();
  const modelID = value.modelID?.trim();
  return providerID && modelID ? { providerID, modelID } : null;
}

function readInitialSideChatModel(): SelectedModel | null {
  const raw = readStorageJSON<SelectedModel | string>(SIDE_CHAT_MODEL_KEY);
  return parseSideChatModelInput(raw);
}

const [sideChatOpen, setSideChatOpen] = createSignal(false);
const [sideChatQuote, setSideChatQuote] = createSignal<string | null>(null);
const [sideChatPreferredModel, setSideChatPreferredModel] = createSignal<SelectedModel | null>(
  readInitialSideChatModel()
);
const [sideChatStore, setSideChatStore] = createStore<{
  entriesBySession: Record<string, SideChatEntry[]>;
  busyBySession: Record<string, boolean>;
}>({
  entriesBySession: {},
  busyBySession: {},
});

const sessionOrder: string[] = [];
const activeControllers = new Map<string, AbortController>();
const sessionGenerations = new Map<string, number>();
let entrySeq = 0;

function bumpGeneration(sessionID: string): number {
  const next = (sessionGenerations.get(sessionID) ?? 0) + 1;
  sessionGenerations.set(sessionID, next);
  return next;
}

function touchSessionOrder(sessionID: string): void {
  const idx = sessionOrder.indexOf(sessionID);
  if (idx >= 0) sessionOrder.splice(idx, 1);
  sessionOrder.push(sessionID);
  while (sessionOrder.length > MAX_SIDE_CHAT_SESSIONS) {
    const evictIdx = sessionOrder.findIndex(
      (id) => id !== workspace.activeSessionID && !activeControllers.has(id)
    );
    if (evictIdx < 0) break;
    const [oldest] = sessionOrder.splice(evictIdx, 1);
    setSideChatStore(
      produce((draft) => {
        delete draft.entriesBySession[oldest];
        delete draft.busyBySession[oldest];
      })
    );
    sessionGenerations.delete(oldest);
  }
}

export { sideChatOpen, sideChatPreferredModel, sideChatQuote, sideChatStore };

export function openSideChat(quote?: string): void {
  if (typeof quote === "string" && quote.trim() !== "") {
    setSideChatQuote(quote.trim());
  }
  setSideChatOpen(true);
}

export function closeSideChat(): void {
  setSideChatOpen(false);
}

export function toggleSideChat(): void {
  setSideChatOpen((v) => !v);
}

export function setSideChatModel(value: SelectedModel | string | null | undefined): void {
  const parsed = parseSideChatModelInput(value);
  setSideChatPreferredModel(parsed);
  if (parsed) {
    writeStorageJSON(SIDE_CHAT_MODEL_KEY, parsed);
  } else {
    removeStorageItem(SIDE_CHAT_MODEL_KEY);
  }
}

export function sideChatModelChoiceKey(): string {
  const pinned = sideChatPreferredModel();
  return pinned ? `${pinned.providerID}/${pinned.modelID}` : "";
}

function isModelInGroups(groups: ConnectedProviderGroup[], cand: SelectedModel): boolean {
  return groups.some(
    (g) => g.providerID === cand.providerID && g.models.some((m) => m.id === cand.modelID)
  );
}

function resolveSideChatCandidateRuntime(candidate: SelectedModel | undefined): string | undefined {
  if (!candidate?.providerID) return undefined;
  const prov = workspace.providers.find((p) => p.id === candidate.providerID);
  if (prov?.source === "runner") return prov.id;
  if (
    !prov &&
    !workspace.hoxiProviders?.[candidate.providerID] &&
    LOCAL_CLI_RUNTIME_PROVIDERS.has(candidate.providerID)
  ) {
    return candidate.providerID;
  }
  return undefined;
}

function rawSessionOrDefaultModel(
  sessionID: string | null | undefined
): SelectedModel | undefined {
  const cfg = (sessionID ? workspace.aiBySession[sessionID] : undefined) ?? workspace.defaultAI;
  const raw = cfg?.model?.modelID
    ? { providerID: cfg.model.providerID, modelID: cfg.model.modelID }
    : undefined;
  if (!raw) return undefined;
  if (raw.providerID === ORCHESTRATOR_PROVIDER_ID) {
    const concrete = peekOrchestratorConcreteModel(sessionID, "orchestrator");
    if (concrete?.providerID && concrete?.modelID) {
      return { providerID: concrete.providerID, modelID: concrete.modelID };
    }
    return undefined;
  }
  return raw;
}

function evaluateCandidateSupport(
  candidate: SelectedModel | undefined,
  catalogLoaded: boolean,
  groups: ConnectedProviderGroup[],
  httpGroups: ConnectedProviderGroup[],
  allowAutoProvider: boolean
): {
  supported: boolean;
  issue?: SideChatModelIssue;
  resolvedModel?: SelectedModel;
  runtime?: string;
} {
  const hasProviders = !catalogLoaded || groups.length > 0;
  if (!candidate) {
    return { supported: false, issue: hasProviders ? "no-model" : "no-providers" };
  }
  if (!catalogLoaded) {
    const runtime = resolveSideChatCandidateRuntime(candidate);
    return { supported: true, resolvedModel: candidate, runtime };
  }
  if (allowAutoProvider && candidate.providerID === AUTO_PROVIDER_ID) {
    if (groups.length === 0) {
      return { supported: false, issue: "no-providers" };
    }
    const poolCandidates = getEffectivePoolCandidates(candidate.modelID);
    const hasHTTPMember = poolCandidates.some((c) =>
      isModelInGroups(httpGroups, { providerID: c.providerID, modelID: c.modelID })
    );
    if (hasHTTPMember) {
      return { supported: true, resolvedModel: candidate };
    }
    const peeked = peekAutoModelTarget(candidate.modelID);
    const concrete =
      peeked && isModelInGroups(groups, peeked)
        ? peeked
        : poolCandidates.find((c) =>
            isModelInGroups(groups, { providerID: c.providerID, modelID: c.modelID })
          );
    if (concrete) {
      const target = { providerID: concrete.providerID, modelID: concrete.modelID };
      return {
        supported: true,
        resolvedModel: target,
        runtime: resolveSideChatCandidateRuntime(target),
      };
    }
    return { supported: false, issue: "disconnected" };
  }
  if (isModelInGroups(groups, candidate)) {
    return {
      supported: true,
      resolvedModel: candidate,
      runtime: resolveSideChatCandidateRuntime(candidate),
    };
  }
  return {
    supported: false,
    issue: hasProviders ? "disconnected" : "no-providers",
    resolvedModel: candidate,
    runtime: resolveSideChatCandidateRuntime(candidate),
  };
}

export function resolveSideChatModelState(
  sessionID: string | null | undefined
): SideChatModelState {
  const sessionModel = rawSessionOrDefaultModel(sessionID);
  const pinned = sideChatPreferredModel();
  const catalogLoaded = workspace.providers.length > 0;
  const groups = catalogLoaded ? getSideChatProviderModelGroups() : [];
  const httpGroups = catalogLoaded ? getInternalLLMProviderModelGroups() : [];
  const sessionCheck = evaluateCandidateSupport(
    sessionModel,
    catalogLoaded,
    groups,
    httpGroups,
    true
  );

  if (pinned) {
    const pinnedCheck = evaluateCandidateSupport(
      pinned,
      catalogLoaded,
      groups,
      httpGroups,
      false
    );
    return {
      mode: "pinned",
      model: pinnedCheck.resolvedModel ?? pinned,
      runtime: pinnedCheck.runtime,
      isLocalCLI: Boolean(pinnedCheck.runtime),
      sessionModel,
      sessionModelSupported: sessionCheck.supported,
      sessionModelIssue: sessionCheck.issue,
      supported: pinnedCheck.supported,
      issue: pinnedCheck.issue,
    };
  }

  return {
    mode: "follow-session",
    model: sessionCheck.resolvedModel ?? sessionModel,
    runtime: sessionCheck.runtime,
    isLocalCLI: Boolean(sessionCheck.runtime),
    sessionModel,
    sessionModelSupported: sessionCheck.supported,
    sessionModelIssue: sessionCheck.issue,
    supported: sessionCheck.supported,
    issue: sessionCheck.issue,
  };
}

export function resolveSideChatModel(
  sessionID: string | null | undefined
): SelectedModel | undefined {
  return resolveSideChatModelState(sessionID).model;
}

export function formatSideChatModelDisplay(
  providerID?: string,
  modelID?: string
): { providerName: string; modelName: string; fullKey: string } {
  const pid = (providerID || "").trim();
  const mid = (modelID || "").trim();
  const prov = pid ? workspace.providers.find((p) => p.id === pid) : undefined;
  const hoxiProv = pid ? workspace.hoxiProviders?.[pid] : undefined;
  const cfgProv = pid ? workspace.globalConfig?.provider?.[pid] : undefined;
  const providerName = hoxiProv?.name || cfgProv?.name || prov?.name || pid;
  const modelMeta = mid
    ? (prov?.models?.[mid] ?? hoxiProv?.models?.[mid] ?? cfgProv?.models?.[mid])
    : undefined;
  const modelName =
    (typeof modelMeta?.name === "string" && modelMeta.name.trim()) || mid || providerName;
  const fullKey = pid && mid ? `${pid}/${mid}` : mid || pid;
  return { providerName, modelName, fullKey };
}

export function clearSideChatQuote(): void {
  setSideChatQuote(null);
}

export function sideChatEntriesFor(sessionID: string | null | undefined): SideChatEntry[] {
  if (!sessionID) return [];
  return sideChatStore.entriesBySession[sessionID] ?? [];
}

export function isSideChatBusy(sessionID: string | null | undefined): boolean {
  if (!sessionID) return false;
  return Boolean(sideChatStore.busyBySession[sessionID]);
}

export function cancelSideChat(sessionID: string | null | undefined): void {
  if (!sessionID) return;
  const ctrl = activeControllers.get(sessionID);
  if (ctrl) {
    activeControllers.delete(sessionID);
    ctrl.abort();
  }
  bumpGeneration(sessionID);
  setSideChatStore(
    produce((draft) => {
      draft.busyBySession[sessionID] = false;
      const list = draft.entriesBySession[sessionID];
      if (list) {
        const pending = list.find((e) => e.status === "pending");
        if (pending) {
          pending.status = "error";
          pending.error = t("timeline.sideChatCanceled");
        }
      }
    })
  );
}

export function clearSessionSideChat(sessionID: string | null | undefined): void {
  if (!sessionID) return;
  const ctrl = activeControllers.get(sessionID);
  if (ctrl) {
    activeControllers.delete(sessionID);
    ctrl.abort();
  }
  // Deleting the generation key still invalidates any in-flight gen (> 0)
  // while guaranteeing bounded map size on session delete (web/src/AGENTS.md §2).
  sessionGenerations.delete(sessionID);
  const idx = sessionOrder.indexOf(sessionID);
  if (idx >= 0) sessionOrder.splice(idx, 1);
  setSideChatStore(
    produce((draft) => {
      delete draft.entriesBySession[sessionID];
      delete draft.busyBySession[sessionID];
    })
  );
}

export async function submitSideChatQuestion(
  sessionID: string,
  rawQuestion: string,
  options?: {
    quote?: string | null;
    providerID?: string;
    modelID?: string;
    runtime?: string;
    askFn?: typeof askSideChat;
  }
): Promise<boolean> {
  const sid = sessionID.trim();
  const question = rawQuestion.trim();
  const quote = (options?.quote ?? sideChatQuote() ?? "").trim();
  if (!sid || (question === "" && quote === "")) return false;
  if (sideChatStore.busyBySession[sid]) return false;

  touchSessionOrder(sid);
  const prior = sideChatStore.entriesBySession[sid] ?? [];
  const history: SideChatHistoryItem[] = prior
    .filter((item) => item.status === "answered" && Boolean(item.answer))
    .slice(-MAX_HISTORY_CARRIED)
    .map((item) => ({
      question: item.quote ? `> ${item.quote}\n\n${item.question}` : item.question,
      answer: item.answer ?? "",
    }));

  const id = `side_${Date.now()}_${++entrySeq}`;
  const gen = bumpGeneration(sid);
  const ctrl = new AbortController();
  activeControllers.set(sid, ctrl);
  if (options?.quote === undefined) setSideChatQuote(null);

  setSideChatStore(
    produce((draft) => {
      draft.busyBySession[sid] = true;
      const list = draft.entriesBySession[sid] ?? (draft.entriesBySession[sid] = []);
      list.push({
        id,
        question,
        quote: quote || undefined,
        status: "pending",
        providerID: options?.providerID,
        modelID: options?.modelID,
        createdAt: Date.now(),
      });
      if (list.length > MAX_ENTRIES_PER_SESSION) {
        list.splice(0, list.length - MAX_ENTRIES_PER_SESSION);
      }
    })
  );

  const dir = sessionDirectory(sid) ?? undefined;
  const invoker = options?.askFn ?? askSideChat;
  try {
    const resp = await invoker(
      sid,
      dir,
      {
        question,
        quote: quote || undefined,
        history: history.length > 0 ? history : undefined,
        providerID: options?.providerID,
        modelID: options?.modelID,
        runtime: options?.runtime,
      },
      ctrl.signal
    );
    if (sessionGenerations.get(sid) !== gen) return false;
    setSideChatStore(
      produce((draft) => {
        draft.busyBySession[sid] = false;
        const target = draft.entriesBySession[sid]?.find((item) => item.id === id);
        if (target) {
          target.status = "answered";
          target.answer = resp.answer;
          target.providerID = resp.providerID;
          target.modelID = resp.modelID;
          target.durationMs = resp.durationMs;
          target.snapshot = resp.snapshot;
        }
      })
    );
    return true;
  } catch (err) {
    if (sessionGenerations.get(sid) !== gen) return false;
    setSideChatStore(
      produce((draft) => {
        draft.busyBySession[sid] = false;
        const target = draft.entriesBySession[sid]?.find((item) => item.id === id);
        if (target) {
          target.status = "error";
          target.error = errorMessageOf(err, t("timeline.sideChatRequestFailed"));
        }
      })
    );
    return false;
  } finally {
    if (activeControllers.get(sid) === ctrl) {
      activeControllers.delete(sid);
    }
  }
}

export async function retrySideChatEntry(
  sessionID: string,
  entryID: string,
  options?: {
    providerID?: string;
    modelID?: string;
    runtime?: string;
    askFn?: typeof askSideChat;
  }
): Promise<boolean> {
  const sid = sessionID.trim();
  if (!sid || sideChatStore.busyBySession[sid]) return false;
  const list = sideChatStore.entriesBySession[sid] ?? [];
  const target = list.find((item) => item.id === entryID);
  if (!target || target.status !== "error") return false;
  const question = target.question;
  const quote = target.quote ?? "";
  setSideChatStore(
    produce((draft) => {
      const items = draft.entriesBySession[sid];
      if (!items) return;
      const idx = items.findIndex((item) => item.id === entryID);
      if (idx >= 0) items.splice(idx, 1);
    })
  );
  const state = resolveSideChatModelState(sid);
  const resolved = options?.modelID
    ? { providerID: options.providerID, modelID: options.modelID, runtime: options.runtime }
    : { providerID: state.model?.providerID, modelID: state.model?.modelID, runtime: state.runtime };
  return submitSideChatQuestion(sid, question, {
    quote,
    providerID: resolved.providerID,
    modelID: resolved.modelID,
    runtime: resolved.runtime,
    askFn: options?.askFn,
  });
}
