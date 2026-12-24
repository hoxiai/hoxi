// web/src/store/diff-review.ts
import { createSignal } from "solid-js";
import { createStore } from "solid-js/store";
import { locale, t } from "../i18n";
import {
  hoxiAPI,
  type DiffReviewSeverity,
  type WorktreeDiffReviewFinding,
  type WorktreeDiffReviewResponse,
  type WorktreeVerifyState,
} from "../services/api";
import type { SnapshotFileDiff } from "../services/sse-types";
import { AUTO_PROVIDER_ID, resolveAutoModelTarget } from "./auto-models";
import { addReviewComment } from "./inspector";
import { peekOrchestratorConcreteModel } from "./orchestrator-mode";
import {
  getInternalLLMProviderModelGroups,
  resolveInternalLLMModel,
  type ConnectedProviderGroup,
} from "./provider-catalog";
import { activeDirectory, isSessionDeleted, sessionDirectory } from "./session-query";
import { activeWorkspaceFolders } from "./workspace-folders";
import {
  ORCHESTRATOR_PROVIDER_ID,
  workspace,
  type SelectedModel,
} from "./workspace-state";

const MAX_REVIEW_SESSIONS = 24;
const MAX_VERIFY_SESSIONS = 32;

export interface DiffReviewSessionState {
  loading: boolean;
  error: string | null;
  result: WorktreeDiffReviewResponse | null;
  reviewedFingerprint: string;
  selectedIDs: string[];
  reviewModelKey: string;
  isCrossModel: boolean;
  scope: "worktree" | "session";
  completedAt: number;
}

export interface DiffReviewModelResolution {
  model: SelectedModel | null;
  authorModel: SelectedModel | null;
  isCrossModel: boolean;
  groups: ConnectedProviderGroup[];
}

export interface DiffReviewOpenRequest {
  sessionKey: string;
  autoRun: boolean;
  nonce: number;
  createdAt: number;
}

const [reviewStore, setReviewStore] = createStore<{
  bySession: Record<string, DiffReviewSessionState | undefined>;
  selectedModelBySession: Record<string, string | undefined>;
  excludedFilesBySession: Record<string, Record<string, true> | undefined>;
}>({
  bySession: {},
  selectedModelBySession: {},
  excludedFilesBySession: {},
});

const [verifyStore, setVerifyStore] = createStore<{
  bySession: Record<string, { directory?: string; state: WorktreeVerifyState } | undefined>;
}>({
  bySession: {},
});

const [diffReviewOpenRequest, setDiffReviewOpenRequest] =
  createSignal<DiffReviewOpenRequest | null>(null);

const reviewOrder: string[] = [];
const verifyOrder: string[] = [];
const fileSelectionOrder: string[] = [];
const reviewGenerationBySession = new Map<string, number>();
interface VerifyScope {
  directory?: string;
  mutations: number;
  latestMutation: number;
  read?: { diffSignature?: string; promise: Promise<WorktreeVerifyState> };
}
const verifyScopes = new Map<string, VerifyScope>();
let openRequestNonce = 0;

function touchBoundedKey(order: string[], key: string, max: number, evict: (staleKey: string) => void) {
  const existing = order.indexOf(key);
  if (existing >= 0) order.splice(existing, 1);
  order.push(key);
  while (order.length > max) {
    const oldest = order.shift();
    if (oldest && oldest !== key) evict(oldest);
  }
}

function removeKeyFromOrder(order: string[], key: string) {
  const idx = order.indexOf(key);
  if (idx >= 0) order.splice(idx, 1);
}

export function worktreeVerifyState(sessionKey?: string | null, directory?: string): WorktreeVerifyState | undefined {
  const key = (sessionKey || "__root__").trim() || "__root__";
  const snapshot = verifyStore.bySession[key];
  const dir = directory ?? (key === "__root__" ? workspace.rootDir : undefined);
  return dir && snapshot?.directory !== dir ? undefined : snapshot?.state;
}

// A relink or __root__ switch starts a new lifetime. A late completion must
// neither publish into it nor decrement a new directory's mutation count.
function verifyScope(key: string, directory?: string): VerifyScope {
  const current = verifyScopes.get(key);
  if (current && current.directory === directory) return current;
  const scope = { directory, mutations: 0, latestMutation: 0 };
  verifyScopes.set(key, scope);
  return scope;
}

function releaseVerifyScope(key: string, scope: VerifyScope): void {
  if (!scope.read && !scope.mutations && verifyScopes.get(key) === scope) verifyScopes.delete(key);
}

// Passive readers share one snapshot. A changed diff or a mutation must not join
// a poll from before that change, even when the directory is unchanged.
export function fetchWorktreeVerifyState(
  sessionKey: string,
  directory?: string,
  options?: { refresh?: boolean; diffSignature?: string }
): Promise<WorktreeVerifyState> {
  const key = sessionKey.trim() || "__root__";
  const scope = verifyScope(key, directory);
  const pending = scope.read;
  if (!options?.refresh && pending &&
      (options?.diffSignature === undefined || pending.diffSignature === options.diffSignature)) return pending.promise;

  const promise = hoxiAPI.getWorktreeVerifyStatus(key, directory).then((state) => {
    if (verifyScopes.get(key) === scope && scope.read?.promise === promise && !scope.mutations &&
        (key === "__root__" || !isSessionDeleted(key))) {
      setWorktreeVerifyState(key, state, directory);
    }
    return state;
  }).finally(() => {
    if (scope.read?.promise === promise) scope.read = undefined;
    releaseVerifyScope(key, scope);
  });
  scope.read = { diffSignature: options?.diffSignature, promise };
  return promise;
}

export async function runWorktreeVerifyMutation(
  sessionKey: string, directory: string | undefined, request: () => Promise<WorktreeVerifyState>
): Promise<WorktreeVerifyState> {
  const key = sessionKey.trim() || "__root__";
  const scope = verifyScope(key, directory);
  const generation = ++scope.latestMutation;
  scope.mutations++;
  scope.read = undefined;
  try {
    const state = await request();
    if (verifyScopes.get(key) === scope && generation === scope.latestMutation &&
        (key === "__root__" || !isSessionDeleted(key))) {
      setWorktreeVerifyState(key, state, directory);
    }
    return state;
  } finally {
    scope.mutations--;
    scope.read = undefined; // Discard polls that raced this change, even on failure.
    releaseVerifyScope(key, scope);
  }
}

export function setWorktreeVerifyState(sessionKey: string, state: WorktreeVerifyState, directory = state.directory): void {
  const key = (sessionKey || "__root__").trim() || "__root__";
  // Replace the whole nested snapshot: omitted JSON fields clear old commands,
  // output and test flags rather than being merged into the previous response.
  setVerifyStore("bySession", key, { directory, state });
  touchBoundedKey(verifyOrder, key, MAX_VERIFY_SESSIONS, (oldKey) => {
    setVerifyStore("bySession", oldKey, undefined);
  });
}

export function forgetWorktreeVerifyState(sessionID?: string | null): void {
  const key = (sessionID || "").trim();
  if (!key) return;
  verifyScopes.delete(key);
  removeKeyFromOrder(verifyOrder, key);
  setVerifyStore("bySession", key, undefined);
}

export function isWorktreeTestFreshPass(state?: WorktreeVerifyState | null): boolean {
  return Boolean(state && state.lastTestStatus === "succeeded" && !state.testStale);
}

export function isDiffFileSelected(sessionKey: string | null | undefined, file: string): boolean {
  const key = (sessionKey || "__root__").trim() || "__root__";
  const excluded = reviewStore.excludedFilesBySession[key];
  return !excluded?.[file];
}

export function toggleDiffFileSelected(sessionKey: string | null | undefined, file: string): void {
  const key = (sessionKey || "__root__").trim() || "__root__";
  if (!file) return;
  const cur = reviewStore.excludedFilesBySession[key] ?? {};
  const next: Record<string, true> = { ...cur };
  if (next[file]) {
    delete next[file];
  } else {
    next[file] = true;
  }
  if (Object.keys(next).length === 0) {
    removeKeyFromOrder(fileSelectionOrder, key);
    setReviewStore("excludedFilesBySession", key, undefined);
    return;
  }
  setReviewStore("excludedFilesBySession", key, next);
  touchBoundedKey(fileSelectionOrder, key, MAX_REVIEW_SESSIONS, (oldKey) => {
    setReviewStore("excludedFilesBySession", oldKey, undefined);
  });
}

export function toggleDiffFilesBatch(
  sessionKey: string | null | undefined,
  files: readonly string[],
  selected: boolean
): void {
  const key = (sessionKey || "__root__").trim() || "__root__";
  if (files.length === 0) return;
  const cur = reviewStore.excludedFilesBySession[key] ?? {};
  const next: Record<string, true> = { ...cur };
  for (const file of files) {
    if (!file) continue;
    if (selected) delete next[file];
    else next[file] = true;
  }
  if (Object.keys(next).length === 0) {
    removeKeyFromOrder(fileSelectionOrder, key);
    setReviewStore("excludedFilesBySession", key, undefined);
    return;
  }
  setReviewStore("excludedFilesBySession", key, next);
  touchBoundedKey(fileSelectionOrder, key, MAX_REVIEW_SESSIONS, (oldKey) => {
    setReviewStore("excludedFilesBySession", oldKey, undefined);
  });
}

export function clearDiffFileSelection(sessionKey?: string | null): void {
  const key = (sessionKey || "__root__").trim() || "__root__";
  removeKeyFromOrder(fileSelectionOrder, key);
  setReviewStore("excludedFilesBySession", key, undefined);
}

export function filterSelectedDiffs(
  sessionKey: string | null | undefined,
  diffs: readonly SnapshotFileDiff[]
): SnapshotFileDiff[] {
  const key = (sessionKey || "__root__").trim() || "__root__";
  const excluded = reviewStore.excludedFilesBySession[key];
  if (!excluded) return [...diffs];
  return diffs.filter((d) => !excluded[d.file]);
}

export function hasPartialDiffSelection(
  sessionKey: string | null | undefined,
  diffs: readonly SnapshotFileDiff[]
): boolean {
  if (diffs.length === 0) return false;
  const key = (sessionKey || "__root__").trim() || "__root__";
  const excluded = reviewStore.excludedFilesBySession[key];
  if (!excluded) return false;
  return diffs.some((d) => Boolean(excluded[d.file]));
}

export function diffReviewState(sessionKey?: string | null): DiffReviewSessionState | undefined {
  const key = (sessionKey || "__root__").trim() || "__root__";
  return reviewStore.bySession[key];
}

export function latestDiffReviewOpenRequest(): DiffReviewOpenRequest | null {
  return diffReviewOpenRequest();
}

export function requestOpenDiffReview(sessionKey: string, autoRun = false): void {
  const key = (sessionKey || "__root__").trim() || "__root__";
  setDiffReviewOpenRequest({
    sessionKey: key,
    autoRun,
    nonce: ++openRequestNonce,
    createdAt: Date.now(),
  });
}

export function clearDiffReviewOpenRequest(): void {
  setDiffReviewOpenRequest(null);
}

export function computeDiffReviewFingerprint(diffs: readonly SnapshotFileDiff[]): string {
  if (!diffs.length) return "";
  return diffs
    .map((d) => `${d.file}|${d.status || ""}|${d.additions || 0}|${d.deletions || 0}|${d.stamp || ""}`)
    .sort()
    .join("\n");
}

export function isDiffReviewStale(
  sessionKey: string | null | undefined,
  currentDiffs: readonly SnapshotFileDiff[]
): boolean {
  const entry = diffReviewState(sessionKey);
  if (!entry?.result?.ok || !entry.reviewedFingerprint) return false;
  const current = computeDiffReviewFingerprint(currentDiffs);
  return Boolean(current && current !== entry.reviewedFingerprint);
}

export function inferReviewModelFamily(providerID?: string | null, modelID?: string | null): string {
  const model = (modelID || "").trim().toLowerCase();
  const provider = (providerID || "").trim().toLowerCase();
  const combined = `${provider}/${model}`;
  if (model.includes("claude") || provider.includes("anthropic")) return "claude";
  if (
    model.includes("gpt") ||
    model.includes("codex") ||
    /(^|[/:_-])o[134]([.-]|$)/.test(model) ||
    provider.includes("openai")
  ) {
    return "openai";
  }
  if (model.includes("gemini") || provider.includes("google") || provider.includes("antigravity")) {
    return "gemini";
  }
  if (model.includes("deepseek")) return "deepseek";
  if (model.includes("qwen")) return "qwen";
  if (model.includes("grok") || provider.includes("xai")) return "grok";
  if (model.includes("glm") || model.includes("zhipu")) return "glm";
  if (model.includes("kimi") || model.includes("moonshot")) return "kimi";
  if (model.includes("minimax")) return "minimax";
  return combined.split("/")[0] || "unknown";
}

function isLightweightModelID(modelID: string): boolean {
  const lower = modelID.toLowerCase();
  return ["nano", "lite", "flash-lite", "haiku", "mini", "small", "fast"].some((kw) =>
    lower.includes(kw)
  );
}

function resolveConcreteAuthorModel(sessionID?: string | null): SelectedModel | null {
  const raw =
    (sessionID ? workspace.aiBySession[sessionID]?.model : undefined) ||
    workspace.selectedModel ||
    null;
  if (!raw?.providerID || !raw?.modelID) return null;
  if (raw.providerID === AUTO_PROVIDER_ID) {
    return resolveAutoModelTarget(raw.modelID, { advance: false }) || raw;
  }
  if (raw.providerID === ORCHESTRATOR_PROVIDER_ID) {
    return peekOrchestratorConcreteModel(sessionID, "executor") || raw;
  }
  return raw;
}

export function formatModelChoiceKey(model: SelectedModel): string {
  return `${model.providerID}/${model.modelID}`;
}

export function parseModelChoiceKey(raw?: string | null): SelectedModel | null {
  const text = (raw || "").trim();
  const slash = text.indexOf("/");
  if (slash <= 0 || slash >= text.length - 1) return null;
  return { providerID: text.slice(0, slash), modelID: text.slice(slash + 1) };
}

export function setSelectedDiffReviewModel(sessionKey: string, modelKey: string): void {
  const key = (sessionKey || "__root__").trim() || "__root__";
  setReviewStore("selectedModelBySession", key, modelKey.trim() || undefined);
}

/**
 * Resolves the explicit reviewer destination model from connected HTTP-backed
 * internal LLM providers. When multiple model families are configured, prefers
 * a strong model from a different family than the authoring session for fresh
 * adversarial review, while always surfacing the exact choice in the UI.
 */
export function resolveDiffReviewModel(sessionID?: string | null): DiffReviewModelResolution {
  const key = (sessionID || "__root__").trim() || "__root__";
  const groups = getInternalLLMProviderModelGroups();
  const authorModel = resolveConcreteAuthorModel(sessionID);
  const authorFamily = authorModel
    ? inferReviewModelFamily(authorModel.providerID, authorModel.modelID)
    : "";

  const hasChoice = (cand: SelectedModel | null): cand is SelectedModel => {
    if (!cand?.providerID || !cand?.modelID) return false;
    return groups.some(
      (g) => g.providerID === cand.providerID && g.models.some((m) => m.id === cand.modelID)
    );
  };

  const explicit = parseModelChoiceKey(reviewStore.selectedModelBySession[key]);
  if (hasChoice(explicit)) {
    const fam = inferReviewModelFamily(explicit.providerID, explicit.modelID);
    return {
      model: explicit,
      authorModel,
      isCrossModel: Boolean(authorFamily && fam && fam !== authorFamily),
      groups,
    };
  }

  if (authorFamily) {
    let fallbackCross: SelectedModel | null = null;
    for (const g of groups) {
      for (const m of g.models) {
        const fam = inferReviewModelFamily(g.providerID, m.id);
        if (!fam || fam === authorFamily) continue;
        const cand: SelectedModel = { providerID: g.providerID, modelID: m.id };
        if (!isLightweightModelID(m.id)) {
          return { model: cand, authorModel, isCrossModel: true, groups };
        }
        if (!fallbackCross) fallbackCross = cand;
      }
    }
    if (fallbackCross) {
      return { model: fallbackCross, authorModel, isCrossModel: true, groups };
    }
  }

  const sameFamily = resolveInternalLLMModel(authorModel, workspace.defaultAI?.model, workspace.selectedModel);
  if (hasChoice(sameFamily)) {
    const fam = inferReviewModelFamily(sameFamily.providerID, sameFamily.modelID);
    return {
      model: sameFamily,
      authorModel,
      isCrossModel: Boolean(authorFamily && fam && fam !== authorFamily),
      groups,
    };
  }

  for (const g of groups) {
    if (g.models.length > 0) {
      const cand: SelectedModel = { providerID: g.providerID, modelID: g.models[0].id };
      const fam = inferReviewModelFamily(cand.providerID, cand.modelID);
      return {
        model: cand,
        authorModel,
        isCrossModel: Boolean(authorFamily && fam && fam !== authorFamily),
        groups,
      };
    }
  }

  return { model: null, authorModel, isCrossModel: false, groups };
}

function defaultSelectedFindingIDs(findings: readonly WorktreeDiffReviewFinding[]): string[] {
  return findings
    .filter((f) => f.severity === "critical" || f.severity === "warning")
    .map((f) => f.id);
}

export async function runIndependentDiffReview(options: {
  sessionID?: string | null;
  scope: "worktree" | "session";
  diffs: readonly SnapshotFileDiff[];
  selectedFiles?: readonly string[];
  model?: SelectedModel | null;
}): Promise<WorktreeDiffReviewResponse | null> {
  const sessionID = options.sessionID || null;
  const key = sessionID || "__root__";
  const resolved = resolveDiffReviewModel(sessionID);
  const chosen = options.model ?? resolved.model;
  if (!chosen?.providerID || !chosen?.modelID) {
    setReviewStore("bySession", key, {
      loading: false,
      error: t("inspector.diffs.reviewNoModelError"),
      result: reviewStore.bySession[key]?.result ?? null,
      reviewedFingerprint: reviewStore.bySession[key]?.reviewedFingerprint ?? "",
      selectedIDs: reviewStore.bySession[key]?.selectedIDs ?? [],
      reviewModelKey: "",
      isCrossModel: false,
      scope: options.scope,
      completedAt: Date.now(),
    });
    return null;
  }

  const authorFamily = resolved.authorModel
    ? inferReviewModelFamily(resolved.authorModel.providerID, resolved.authorModel.modelID)
    : "";
  const chosenFamily = inferReviewModelFamily(chosen.providerID, chosen.modelID);
  const isCrossModel = Boolean(authorFamily && chosenFamily && chosenFamily !== authorFamily);
  const modelKey = formatModelChoiceKey(chosen);

  const gen = (reviewGenerationBySession.get(key) ?? 0) + 1;
  reviewGenerationBySession.set(key, gen);

  const prev = reviewStore.bySession[key];
  const fingerprint = computeDiffReviewFingerprint(options.diffs);

  setReviewStore("bySession", key, {
    loading: true,
    error: null,
    result: prev?.result ?? null,
    reviewedFingerprint: prev?.reviewedFingerprint ?? "",
    selectedIDs: prev?.selectedIDs ?? [],
    reviewModelKey: modelKey,
    isCrossModel,
    scope: options.scope,
    completedAt: prev?.completedAt ?? 0,
  });
  touchBoundedKey(reviewOrder, key, MAX_REVIEW_SESSIONS, (oldKey) => {
    setReviewStore("bySession", oldKey, undefined);
    setReviewStore("selectedModelBySession", oldKey, undefined);
    reviewGenerationBySession.delete(oldKey);
  });

  const runtimeProv = workspace.providers.find((p) => p.id === chosen.providerID);
  const cfgProv = workspace.globalConfig?.provider?.[chosen.providerID];
  const baseURL = cfgProv?.options?.baseURL || runtimeProv?.options?.baseURL || undefined;
  const npm = cfgProv?.npm || runtimeProv?.npm || undefined;
  const directory =
    (sessionID ? sessionDirectory(sessionID) : undefined) ||
    activeDirectory() ||
    workspace.rootDir ||
    undefined;
  const extraDirs = activeWorkspaceFolders()
    .filter((f) => !f.isPrimary && !f.missing && f.path)
    .map((f) => f.path);
  const sessionTitle = sessionID
    ? workspace.sessions.find((s) => s.id === sessionID)?.title || undefined
    : undefined;
  const files =
    options.selectedFiles && options.selectedFiles.length > 0
      ? Array.from(new Set(options.selectedFiles.filter(Boolean)))
      : options.scope === "session"
        ? Array.from(new Set(options.diffs.map((d) => d.file).filter(Boolean)))
        : undefined;

  try {
    const res = await hoxiAPI.reviewWorktreeDiff({
      ...(sessionID ? { sessionID } : {}),
      ...(directory ? { directory } : {}),
      ...(extraDirs.length > 0 ? { extraDirs } : {}),
      scope: options.scope,
      ...(files && files.length > 0 ? { files } : {}),
      providerID: chosen.providerID,
      modelID: chosen.modelID,
      ...(baseURL ? { baseURL } : {}),
      ...(npm ? { npm } : {}),
      locale: locale(),
      ...(sessionTitle ? { sessionTitle } : {}),
    });

    if (reviewGenerationBySession.get(key) !== gen) return null;

    if (!res.ok) {
      setReviewStore("bySession", key, {
        loading: false,
        error: res.error || t("inspector.diffs.reviewFailed"),
        result: res,
        reviewedFingerprint: prev?.reviewedFingerprint ?? "",
        selectedIDs: [],
        reviewModelKey: modelKey,
        isCrossModel,
        scope: options.scope,
        completedAt: Date.now(),
      });
      return res;
    }

    const findings = res.findings ?? [];
    const settledFingerprint =
      fingerprint ||
      computeDiffReviewFingerprint(
        workspace.worktreeDiffsBySession[key] ??
          (sessionID ? workspace.diffsBySession[sessionID] : undefined) ??
          []
      );
    setReviewStore("bySession", key, {
      loading: false,
      error: null,
      result: res,
      reviewedFingerprint: settledFingerprint,
      selectedIDs: defaultSelectedFindingIDs(findings),
      reviewModelKey: modelKey,
      isCrossModel,
      scope: options.scope,
      completedAt: Date.now(),
    });
    return res;
  } catch (err: any) {
    if (reviewGenerationBySession.get(key) !== gen) return null;
    setReviewStore("bySession", key, {
      loading: false,
      error: err?.message || t("inspector.diffs.reviewFailed"),
      result: prev?.result ?? null,
      reviewedFingerprint: prev?.reviewedFingerprint ?? "",
      selectedIDs: prev?.selectedIDs ?? [],
      reviewModelKey: modelKey,
      isCrossModel,
      scope: options.scope,
      completedAt: Date.now(),
    });
    return null;
  }
}

export function toggleDiffReviewFinding(sessionKey: string, findingID: string): void {
  const key = (sessionKey || "__root__").trim() || "__root__";
  const cur = reviewStore.bySession[key];
  if (!cur) return;
  const exists = cur.selectedIDs.includes(findingID);
  const next = exists
    ? cur.selectedIDs.filter((id) => id !== findingID)
    : [...cur.selectedIDs, findingID];
  setReviewStore("bySession", key, "selectedIDs", next);
}

export function setAllDiffReviewFindings(sessionKey: string, selectAll: boolean): void {
  const key = (sessionKey || "__root__").trim() || "__root__";
  const cur = reviewStore.bySession[key];
  if (!cur) return;
  const next = selectAll ? (cur.result?.findings ?? []).map((f) => f.id) : [];
  setReviewStore("bySession", key, "selectedIDs", next);
}

export function getSelectedDiffReviewFindings(sessionKey?: string | null): WorktreeDiffReviewFinding[] {
  const cur = diffReviewState(sessionKey);
  if (!cur?.result?.ok || !cur.result.findings?.length || cur.selectedIDs.length === 0) {
    return [];
  }
  const picked = new Set(cur.selectedIDs);
  return cur.result.findings.filter((f) => picked.has(f.id));
}

export function diffReviewCriticalCount(sessionKey?: string | null): number {
  const cur = diffReviewState(sessionKey);
  if (!cur?.result?.ok || !cur.result.findings?.length) return 0;
  return cur.result.findings.filter((f) => f.severity === "critical").length;
}

function severityTag(sev: DiffReviewSeverity): string {
  switch (sev) {
    case "critical":
      return "[CRITICAL]";
    case "warning":
      return "[WARNING]";
    default:
      return "[SUGGESTION]";
  }
}

export function formatFindingCommentBody(finding: WorktreeDiffReviewFinding): string {
  const parts = [`${severityTag(finding.severity)} ${finding.title}`];
  if (finding.detail && finding.detail !== finding.title) {
    parts.push(finding.detail);
  }
  if (finding.suggestion) {
    parts.push(`Fix: ${finding.suggestion}`);
  }
  return parts.join("\n");
}

export function applySelectedReviewFindingsAsComments(sessionID: string): number {
  const sid = (sessionID || "").trim();
  if (!sid) return 0;
  const selected = getSelectedDiffReviewFindings(sid);
  if (selected.length === 0) return 0;

  const existing = workspace.reviewCommentsBySession[sid] ?? [];
  const existingKeys = new Set(
    existing.map((c) => `${c.file}:${c.line ?? 0}:${c.body.trim()}`)
  );
  let added = 0;
  for (const finding of selected) {
    const body = formatFindingCommentBody(finding);
    const line = finding.line && finding.line > 0 ? finding.line : undefined;
    const dedupeKey = `${finding.file}:${line ?? 0}:${body.trim()}`;
    if (existingKeys.has(dedupeKey)) continue;
    existingKeys.add(dedupeKey);
    addReviewComment(sid, {
      file: finding.file,
      ...(line ? { line } : {}),
      body,
    });
    added++;
  }
  return added;
}

export function buildDiffReviewFixPrompt(
  findings: readonly WorktreeDiffReviewFinding[],
  reviewerModel?: string
): string {
  if (findings.length === 0) return "";
  const header = reviewerModel
    ? `Please address the following findings from an independent code review (${reviewerModel}):`
    : "Please address the following findings from an independent code review:";
  const lines = [header, ""];
  findings.forEach((f, idx) => {
    const loc = f.line && f.line > 0 ? `${f.file}:${f.line}` : f.file;
    lines.push(`${idx + 1}. ${severityTag(f.severity)} \`${loc}\` — ${f.title}`);
    if (f.detail && f.detail !== f.title) {
      lines.push(`   - Issue: ${f.detail}`);
    }
    if (f.suggestion) {
      lines.push(`   - Suggested fix: ${f.suggestion}`);
    }
  });
  lines.push(
    "",
    "Fix each valid finding cleanly without unrelated refactors, then run the relevant tests to verify."
  );
  return lines.join("\n");
}

export function forgetSessionDiffReview(sessionID?: string | null): void {
  const key = (sessionID || "").trim();
  if (!key) return;
  reviewGenerationBySession.delete(key);
  removeKeyFromOrder(reviewOrder, key);
  removeKeyFromOrder(fileSelectionOrder, key);
  setReviewStore("bySession", key, undefined);
  setReviewStore("selectedModelBySession", key, undefined);
  setReviewStore("excludedFilesBySession", key, undefined);
  const req = diffReviewOpenRequest();
  if (req && req.sessionKey === key) {
    setDiffReviewOpenRequest(null);
  }
}
