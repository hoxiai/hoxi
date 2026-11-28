import { type Accessor, createSignal, onCleanup } from "solid-js";
import { readStorageJSON, removeStorageItem, writeStorageJSON } from "./workspace-state";

export const PROMPT_HISTORY_KEY = "hoxi-prompt-history:v1";
export const PROMPT_FRECENCY_KEY = "hoxi.prompt-frecency:v1";
export const PROMPT_HISTORY_CLEARED_EVENT = "hoxi:prompt-history-cleared";

const MAX_HISTORY = 50;
const MAX_FRECENCY_ENTRIES = 120;
const MAX_TRACKED_PROJECTS = 8;
const MIN_REUSABLE_LENGTH = 2;
const MAX_REUSABLE_LENGTH = 80;
export const MIN_FRECENCY_COUNT = 3;
export const FRECENCY_HALF_LIFE_MS = 14 * 24 * 60 * 60 * 1000;
export const FRECENCY_MAX_AGE_MS = 30 * 24 * 60 * 60 * 1000;
const PROJECT_AFFINITY_BOOST = 1.35;

const URL_RE = /https?:\/\//i;
const MENTION_TOKEN_RE = /(?:^|\s)@\S+/;
const ABSOLUTE_PATH_RE =
  /(?:^|[\s"'`])(?:\/(?:Users|home|var|etc|tmp|opt|usr|System|Library)\/|[A-Za-z]:\\)/;
const CREDENTIAL_PATTERNS = [
  /\bBearer\s+\S+/i,
  /\b(?:sk|pk|ghp|gho|ghu|ghs|github_pat|glpat|xox[baprs]|AIza|AKIA|hox_[a-z]+)[-_A-Za-z0-9]{8,}/,
  /\b(?:api[_-]?key|access[_-]?token|refresh[_-]?token|secret|password|passwd|private[_-]?key)\s*[:=]\s*\S+/i,
  /[A-Za-z0-9+/_-]{32,}/,
];
const TRAILING_PUNCT_RE = /[。！？.!?，,；;:：]+$/g;

export interface PromptFrecencyEntry {
  normalized: string;
  text: string;
  count: number;
  lastUsedAt: number;
  projects?: string[];
}

export interface PromptGhostSuggestion {
  normalized: string;
  text: string;
  suffix: string;
  count: number;
}

export function normalizeReusablePrompt(raw: string): string | null {
  const trimmed = raw.trim();
  if (!trimmed || trimmed.includes("\n") || trimmed.includes("\r")) return null;
  if (trimmed.length < MIN_REUSABLE_LENGTH || trimmed.length > MAX_REUSABLE_LENGTH) return null;
  if (trimmed.startsWith("/") || MENTION_TOKEN_RE.test(trimmed)) return null;
  if (URL_RE.test(trimmed) || ABSOLUTE_PATH_RE.test(trimmed)) return null;
  for (const pattern of CREDENTIAL_PATTERNS) {
    if (pattern.test(trimmed)) return null;
  }
  const collapsed = trimmed.replace(/\s+/g, " ");
  const stripped = collapsed.replace(TRAILING_PUNCT_RE, "").trim();
  const normalized = stripped.toLowerCase();
  return normalized.length >= MIN_REUSABLE_LENGTH ? normalized : null;
}

function frecencyScore(entry: PromptFrecencyEntry, now: number, directory?: string): number {
  const ageMs = Math.max(0, now - entry.lastUsedAt);
  const decay = Math.pow(0.5, ageMs / FRECENCY_HALF_LIFE_MS);
  const dir = directory?.trim() || "";
  const boost = dir && entry.projects?.includes(dir) ? PROJECT_AFFINITY_BOOST : 1;
  return entry.count * decay * boost;
}

export function updateFrecencyEntries(
  prev: readonly PromptFrecencyEntry[],
  raw: string,
  options?: { directory?: string; now?: number }
): PromptFrecencyEntry[] {
  const now = options?.now ?? Date.now();
  const active = prev.filter((item) => now - item.lastUsedAt <= FRECENCY_MAX_AGE_MS);
  const normalized = normalizeReusablePrompt(raw);
  if (!normalized) return active;

  const displayText = raw.trim().replace(/\s+/g, " ");
  const dir = options?.directory?.trim() || "";
  const existing = active.find((item) => item.normalized === normalized);
  const nextProjects = dir
    ? [dir, ...(existing?.projects ?? []).filter((p) => p !== dir)].slice(0, MAX_TRACKED_PROJECTS)
    : existing?.projects;

  const updated: PromptFrecencyEntry = {
    normalized,
    text: displayText,
    count: (existing?.count ?? 0) + 1,
    lastUsedAt: now,
    ...(nextProjects && nextProjects.length > 0 ? { projects: nextProjects } : {}),
  };

  const merged = [updated, ...active.filter((item) => item.normalized !== normalized)];
  if (merged.length <= MAX_FRECENCY_ENTRIES) return merged;
  return merged
    .slice()
    .sort((a, b) => frecencyScore(b, now) - frecencyScore(a, now))
    .slice(0, MAX_FRECENCY_ENTRIES);
}

export function rankFrequentPromptCompletion(
  entries: readonly PromptFrecencyEntry[],
  draft: string,
  options?: {
    directory?: string;
    now?: number;
    minCount?: number;
    dismissed?: ReadonlySet<string> | null;
  }
): PromptGhostSuggestion | null {
  if (!draft || draft.includes("\n") || draft.includes("\r")) return null;
  if (draft !== draft.trimStart() || draft.trim().length === 0) return null;
  if (draft.startsWith("/") || draft.startsWith("@")) return null;
  if (draft.length < 2 && /^[\x00-\x7F]$/.test(draft)) return null;

  const now = options?.now ?? Date.now();
  const minCount = options?.minCount ?? MIN_FRECENCY_COUNT;
  const dir = options?.directory?.trim() || "";
  const draftLower = draft.toLowerCase();

  let best: PromptFrecencyEntry | null = null;
  let bestScore = -1;

  for (const entry of entries) {
    if (entry.count < minCount) continue;
    if (now - entry.lastUsedAt > FRECENCY_MAX_AGE_MS) continue;
    if (options?.dismissed?.has(entry.normalized)) continue;
    if (entry.text.length <= draft.length) continue;
    if (!entry.text.toLowerCase().startsWith(draftLower)) continue;

    const score = frecencyScore(entry, now, dir);
    if (
      !best ||
      score > bestScore ||
      (score === bestScore && entry.lastUsedAt > best.lastUsedAt) ||
      (score === bestScore &&
        entry.lastUsedAt === best.lastUsedAt &&
        entry.text.length < best.text.length)
    ) {
      best = entry;
      bestScore = score;
    }
  }

  if (!best) return null;
  return {
    normalized: best.normalized,
    text: best.text,
    suffix: best.text.slice(draft.length),
    count: best.count,
  };
}

function loadStoredHistory(): string[] {
  const parsed = readStorageJSON<unknown>(PROMPT_HISTORY_KEY);
  return Array.isArray(parsed) ? parsed.filter((s): s is string => typeof s === "string") : [];
}

function loadStoredFrecency(): PromptFrecencyEntry[] {
  const parsed = readStorageJSON<unknown>(PROMPT_FRECENCY_KEY);
  if (!Array.isArray(parsed)) return [];
  const now = Date.now();
  const valid: PromptFrecencyEntry[] = [];
  for (const raw of parsed) {
    if (!raw || typeof raw !== "object") continue;
    const item = raw as Partial<PromptFrecencyEntry>;
    if (
      typeof item.normalized !== "string" ||
      typeof item.text !== "string" ||
      typeof item.count !== "number" ||
      !Number.isFinite(item.count) ||
      item.count < 1 ||
      typeof item.lastUsedAt !== "number" ||
      !Number.isFinite(item.lastUsedAt) ||
      now - item.lastUsedAt > FRECENCY_MAX_AGE_MS
    ) {
      continue;
    }
    const projects = Array.isArray(item.projects)
      ? item.projects.filter((p): p is string => typeof p === "string" && p.length > 0).slice(0, MAX_TRACKED_PROJECTS)
      : undefined;
    valid.push({
      normalized: item.normalized,
      text: item.text,
      count: Math.floor(item.count),
      lastUsedAt: item.lastUsedAt,
      ...(projects && projects.length > 0 ? { projects } : {}),
    });
  }
  return valid.slice(0, MAX_FRECENCY_ENTRIES);
}

const clearListeners = new Set<() => void>();

export function clearLocalPromptHistory(): boolean {
  removeStorageItem(PROMPT_HISTORY_KEY);
  removeStorageItem(PROMPT_FRECENCY_KEY);
  if (typeof window !== "undefined") {
    window.dispatchEvent(new Event(PROMPT_HISTORY_CLEARED_EVENT));
  } else {
    for (const listener of clearListeners) listener();
  }
  return true;
}

/**
 * Shell-style Up/Down arrow history navigation plus frecency-ranked inline
 * ghost completions for frequently reused short prompts in Composer.
 */
export function createPromptHistory(
  sessionID: Accessor<string | null>,
  directory?: Accessor<string | undefined>
) {
  const [entries, setEntries] = createSignal<string[]>(loadStoredHistory());
  const [frecency, setFrecency] = createSignal<PromptFrecencyEntry[]>(loadStoredFrecency());
  const [cursorIdx, setCursorIdx] = createSignal(-1);
  let savedDraft = "";
  let lastSession: string | null = null;

  const clearHistory = () => {
    setEntries([]);
    setFrecency([]);
    setCursorIdx(-1);
    savedDraft = "";
  };
  clearListeners.add(clearHistory);
  onCleanup(() => { clearListeners.delete(clearHistory); });
  if (typeof window !== "undefined") {
    window.addEventListener(PROMPT_HISTORY_CLEARED_EVENT, clearHistory);
    onCleanup(() => window.removeEventListener(PROMPT_HISTORY_CLEARED_EVENT, clearHistory));
  }

  const syncSession = () => {
    const cur = sessionID();
    if (cur !== lastSession) {
      lastSession = cur;
      setCursorIdx(-1);
      savedDraft = "";
    }
  };

  const recordPrompt = (text: string, options?: { directory?: string; now?: number }) => {
    const cleaned = text.trim();
    if (!cleaned || cleaned.length > 4000) return;
    setCursorIdx(-1);
    savedDraft = "";
    setEntries((prev) => {
      const deduped = [cleaned, ...prev.filter((item) => item !== cleaned)].slice(
        0,
        MAX_HISTORY
      );
      writeStorageJSON(PROMPT_HISTORY_KEY, deduped);
      return deduped;
    });
    const dir = options?.directory ?? directory?.();
    setFrecency((prev) => {
      const next = updateFrecencyEntries(prev, cleaned, { directory: dir, now: options?.now });
      writeStorageJSON(PROMPT_FRECENCY_KEY, next);
      return next;
    });
  };

  const suggestCompletion = (
    draft: string,
    dismissed?: ReadonlySet<string> | null
  ): PromptGhostSuggestion | null =>
    rankFrequentPromptCompletion(frecency(), draft, {
      directory: directory?.(),
      dismissed,
    });

  const navigateHistory = (
    direction: "up" | "down",
    currentText: string,
    selectionStart: number
  ): string | null => {
    syncSession();
    const list = entries();
    if (list.length === 0) return null;

    const browsing = cursorIdx() >= 0;
    if (direction === "up") {
      if (!browsing && currentText.trim().length > 0) return null;
      const onFirstLine = !currentText.slice(0, selectionStart).includes("\n");
      if (!onFirstLine) return null;

      if (cursorIdx() === -1) {
        savedDraft = currentText;
        setCursorIdx(0);
        return list[0] ?? null;
      }
      const next = cursorIdx() + 1;
      if (next >= list.length) return null;
      setCursorIdx(next);
      return list[next] ?? null;
    }

    if (!browsing) return null;
    const onLastLine = !currentText.slice(selectionStart).includes("\n");
    if (!onLastLine) return null;

    if (cursorIdx() > 0) {
      const next = cursorIdx() - 1;
      setCursorIdx(next);
      return list[next] ?? null;
    }
    setCursorIdx(-1);
    return savedDraft;
  };

  return {
    recordPrompt,
    suggestCompletion,
    navigateHistory,
    resetHistoryCursor: () => {
      setCursorIdx(-1);
      savedDraft = "";
    },
  };
}
