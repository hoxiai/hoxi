import { createEffect, createSignal, onCleanup, untrack } from "solid-js";
import {
  hoxiAPI,
  type LocalCLIQuotaGroup,
  type LocalCLIQuotaResponse,
  type LocalCLIQuotaSnapshot,
  type LocalCLIQuotaTool,
  type LocalCLIQuotaWindow,
} from "../services/api";
import { desktopAuthGeneration } from "./auth-state";
import { workspace } from "./workspace-state";

const quotaTTL = 60_000;
type QuotaState = LocalCLIQuotaResponse & { checkedAt: number; loading: boolean; generation: number };
const [states, setStates] = createSignal<Partial<Record<LocalCLIQuotaTool, QuotaState>>>({});
const [clock, setClock] = createSignal(Date.now());
const pending = new Map<LocalCLIQuotaTool, Promise<void>>();

export function isQuotaTool(id: string): id is LocalCLIQuotaTool {
  return id === "codex-cli" || id === "gemini-antigravity";
}

// Tool IDs are not provider IDs. Even a provider named "codex" can be a
// custom endpoint, rather than the installed CLI.
export function localQuotaTool(providerID: string): LocalCLIQuotaTool | undefined {
  if (providerID === "openai") {
    const p = workspace.hoxiProviders?.openai;
    if ((p?.options?.codexDirect === true || p?.name === "OpenAI Codex (Local)") &&
        !p.options?.baseURL && !p.options?.apiKey) return "codex-cli";
    return undefined;
  }
  if (providerID !== "codex" && providerID !== "antigravity" && providerID !== "gemini-cli") return undefined;
  if (!workspace.providers.some((p) => p.id === providerID && p.source === "runner")) return undefined;
  return providerID === "codex" ? "codex-cli" : "gemini-antigravity";
}

export function localQuotaTools(providers: readonly string[]): LocalCLIQuotaTool[] {
  return [...new Set(providers.map(localQuotaTool).filter((id): id is LocalCLIQuotaTool => !!id))];
}

function currentState(id: LocalCLIQuotaTool) {
  const state = states()[id];
  return state?.generation === desktopAuthGeneration() ? state : undefined;
}

export function isLocalQuotaLoading(id: LocalCLIQuotaTool): boolean {
  return !!currentState(id)?.loading;
}

// Two account-scoped, memory-only slots. Never merge a failed refresh with
// another account's old percentages or with locally counted tokens.
export function loadLocalCLIQuota(id: LocalCLIQuotaTool, force = false): Promise<void> {
  const state = untrack(() => currentState(id));
  const existing = pending.get(id);
  if (state?.loading && existing) return existing;
  if (!force && state && Date.now() - state.checkedAt < quotaTTL) return Promise.resolve();
  const generation = desktopAuthGeneration();
  const request = hoxiAPI.getLocalCLIQuota(id)
    .catch(() => ({} as LocalCLIQuotaResponse))
    .then((res) => {
      if (pending.get(id) !== request || generation !== desktopAuthGeneration()) return;
      const checkedAt = Date.now();
      setClock(checkedAt);
      setStates((s) => ({ ...s, [id]: { ...res, loading: false, checkedAt, generation } }));
    })
    .finally(() => {
      if (pending.get(id) === request) pending.delete(id);
    });
  pending.set(id, request);
  setStates((s) => ({ ...s, [id]: { checkedAt: 0, ...state, loading: true, generation } }));
  return request;
}

// Scope the timer to the visible selector/settings, not each model row. Keep
// the composer clock current without launching CLIs on a loop while idle.
export function watchLocalCLIQuota(ids: () => LocalCLIQuotaTool[], expanded: () => boolean) {
  createEffect(() => {
    const tools = ids();
    if (!tools.length) return;
    const poll = expanded();
    const update = (fetch: boolean) => {
      if (document.hidden) return;
      setClock(Date.now());
      if (fetch) for (const id of tools) void loadLocalCLIQuota(id);
    };
    const resume = () => update(true);
    resume();
    const timer = setInterval(() => update(poll), 30_000);
    document.addEventListener("visibilitychange", resume);
    window.addEventListener("focus", resume);
    onCleanup(() => {
      clearInterval(timer);
      document.removeEventListener("visibilitychange", resume);
      window.removeEventListener("focus", resume);
    });
  });
}

export function quotaNow() {
  return Math.max(clock(), Date.now());
}

export function localQuotaWindows(q: LocalCLIQuotaSnapshot | LocalCLIQuotaGroup | undefined, now: number) {
  return [q?.primary, q?.secondary].filter((w): w is LocalCLIQuotaWindow =>
    typeof w?.remainingPercent === "number" && w.remainingPercent >= 0 && w.remainingPercent <= 100 &&
    (!w.resetsAt || w.resetsAt > now)
  );
}

export function quotaGroupsForModel(q: LocalCLIQuotaSnapshot | undefined, modelID?: string) {
  if (!q?.groups?.length) return q ? [q] : [];
  if (!modelID) return q.groups;
  const mid = modelID.toLowerCase();
  const family = /^(claude|gpt)-/.test(mid) ? "3p" : mid.startsWith("gemini-") ? "gemini" : undefined;
  return q.groups.filter((g) => g.family === family);
}

export function localQuotaForProvider(providerID: string, toolID?: string): LocalCLIQuotaSnapshot | undefined {
  const id = toolID ? (isQuotaTool(toolID) ? toolID : undefined) : localQuotaTool(providerID);
  const state = id && currentState(id);
  if (!state || quotaNow() - state.checkedAt > 5 * quotaTTL) return undefined;
  if (!toolID && providerID === "openai" && !state.codexDirect) return undefined;
  if (!toolID && providerID === "gemini-cli" && !state.geminiUsesAgy) return undefined;
  return state.quota;
}
