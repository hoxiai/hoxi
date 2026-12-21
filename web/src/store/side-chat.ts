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
import { sessionDirectory } from "./session-query";
import { workspace } from "./workspace-state";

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

const [sideChatOpen, setSideChatOpen] = createSignal(false);
const [sideChatQuote, setSideChatQuote] = createSignal<string | null>(null);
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

export { sideChatOpen, sideChatQuote, sideChatStore };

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

export function resolveSideChatModel(
  sessionID: string | null | undefined
): { providerID: string; modelID: string } | undefined {
  const ai = sessionID ? workspace.aiBySession[sessionID] : undefined;
  if (ai?.model?.modelID) {
    return { providerID: ai.model.providerID, modelID: ai.model.modelID };
  }
  if (workspace.defaultAI.model?.modelID) {
    return {
      providerID: workspace.defaultAI.model.providerID,
      modelID: workspace.defaultAI.model.modelID,
    };
  }
  return undefined;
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
  setSideChatQuote(null);

  setSideChatStore(
    produce((draft) => {
      draft.busyBySession[sid] = true;
      const list = draft.entriesBySession[sid] ?? (draft.entriesBySession[sid] = []);
      list.push({
        id,
        question,
        quote: quote || undefined,
        status: "pending",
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
