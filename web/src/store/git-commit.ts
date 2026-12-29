// web/src/store/git-commit.ts
import { createSignal } from "solid-js";
import { locale, t } from "../i18n";
import { hoxiAPI, type CommitAndPushResponse } from "../services/api";
import {
  createPullRequest,
  type CreateForgePullRequestResponse,
} from "../services/forge";
import type { MessagePart, SnapshotFileDiff } from "../services/sse-types";
import { AUTO_PROVIDER_ID, isModelFree, resolveAutoModelTarget } from "./auto-models";
import { peekOrchestratorConcreteModel } from "./orchestrator-mode";
import { ORCHESTRATOR_PROVIDER_ID } from "./workspace-state";
import { resolveInternalLLMModel } from "./provider-catalog";
import {
  workspace,
  type SelectedModel,
} from "./workspace-state";
import { activeDirectory, isSessionDeleted, isSessionTaskActive, sessionDirectory } from "./session-query";
import { normalizeFolderPath } from "./workspace-folders";
import { refreshWorktreeStatus } from "./session-diffs";
import { loadSessionMessages, loadSessionMessagesOnly } from "./workspace-sessions";

const [aiCommitFallbackNotice, setAiCommitFallbackNotice] = createSignal(false);

export function hasAICommitFallbackNotice(): boolean {
  return aiCommitFallbackNotice();
}

export function dismissAICommitFallback(): void {
  setAiCommitFallbackNotice(false);
}

function parseProviderModelKey(raw?: unknown): SelectedModel | null {
  if (typeof raw !== "string" || !raw.includes("/")) return null;
  const idx = raw.indexOf("/");
  const providerID = raw.slice(0, idx).trim();
  const modelID = raw.slice(idx + 1).trim();
  if (!providerID || !modelID) return null;
  if (providerID === AUTO_PROVIDER_ID) {
    return resolveAutoModelTarget(modelID, { advance: true });
  }
  if (providerID === ORCHESTRATOR_PROVIDER_ID) {
    return peekOrchestratorConcreteModel(workspace.activeSessionID, "executor");
  }
  const exists = workspace.providers.some(
    (p) => p.id === providerID && p.models && p.models[modelID]
  );
  return exists ? { providerID, modelID } : null;
}

export function isMalformedLLMText(text?: string | null): boolean {
  if (!text) return true;
  const t = text.trim();
  if (!t) return true;
  return (
    t.startsWith("{") ||
    t.startsWith("[") ||
    t.includes('"choices"') ||
    t.includes('"finish_reason"') ||
    t.includes('"logprobs"')
  );
}

export function resolveEffectiveCommitModel(): SelectedModel | null {
  // 1. Prefer configured global small_model
  const small = parseProviderModelKey(workspace.globalConfig?.small_model);
  if (small) return small;

  const cheapKeywords = ["flash", "mini", "haiku", "lite", "nano", "small", "fast"];

  // 2. Check the user's currently active provider first (guaranteed to be authenticated & working)
  if (workspace.selectedModel?.providerID) {
    const activeProv = workspace.providers.find(
      (p) => p.id === workspace.selectedModel?.providerID
    );
    if (activeProv?.models) {
      for (const [mID, mInfo] of Object.entries(activeProv.models)) {
        const isReasoning = Boolean(mInfo?.reasoning || mInfo?.capabilities?.reasoning);
        if (!isReasoning && cheapKeywords.some((kw) => mID.toLowerCase().includes(kw))) {
          return { providerID: activeProv.id, modelID: mID };
        }
      }
      return workspace.selectedModel;
    }
  }

  // 3. Otherwise scan connected non-opencode providers, then opencode
  const connSet = new Set(workspace.connectedProviders);
  const cfgProviders = workspace.globalConfig?.provider ?? {};
  const orderedProviders = [...workspace.providers].sort((a, b) =>
    a.id === "opencode" ? 1 : b.id === "opencode" ? -1 : 0
  );

  for (const allowReasoning of [false, true]) {
    for (const p of orderedProviders) {
      const isConn = connSet.has(p.id) || Boolean(cfgProviders[p.id]);
      if (!isConn || !p.models) continue;
      for (const [mID, mInfo] of Object.entries(p.models)) {
        const isReasoning = Boolean(mInfo?.reasoning || mInfo?.capabilities?.reasoning);
        if (!allowReasoning && isReasoning) continue;
        if (
          cheapKeywords.some((kw) => mID.toLowerCase().includes(kw)) ||
          isModelFree(p.id, mID, mInfo)
        ) {
          return { providerID: p.id, modelID: mID };
        }
      }
    }
  }

  return workspace.selectedModel || null;
}

/**
 * Pure English structural fallback commit message derived strictly from modified file paths
 * and statuses (never copies raw user chat prompts or Chinese session titles).
 */
export function synthesizeLocalCommitMessage(
  _sessionID: string | null | undefined,
  diffs: SnapshotFileDiff[]
): string {
  const files = diffs.map((d) => d.file).filter(Boolean);
  if (files.length === 0) {
    return "chore(workspace): update project files";
  }

  const topDirs = Array.from(
    new Set(
      files.map((f) => {
        const parts = f.split("/").filter(Boolean);
        return parts.length > 1
          ? parts[parts.length - 2]
          : parts[0]?.replace(/\.[^.]+$/, "") || "core";
      })
    )
  ).slice(0, 2);
  const scope = topDirs.join(",") || "workspace";

  const allTests = files.every((f) => /(test|spec)\./i.test(f) || f.includes("__tests__"));
  const allDocs = files.every((f) => /\.(md|txt|rst)$/i.test(f));
  const anyAdded = diffs.some((d) => d.status === "added");
  const allDeleted = diffs.length > 0 && diffs.every((d) => d.status === "deleted");

  let prefix = "feat";
  if (allTests) prefix = "test";
  else if (allDocs) prefix = "docs";
  else if (allDeleted) prefix = "chore";

  const verb = allDeleted ? "remove" : anyAdded && diffs.length <= 3 ? "add and update" : "update";
  const baseNames = Array.from(
    new Set(
      files.map((f) => {
        const name = f.split("/").pop() || f;
        return name.replace(/\.(tsx|ts|jsx|js|go|py|rs|md|json|css)$/i, "");
      })
    )
  );

  const listed = baseNames.slice(0, 3).join(", ");
  const suffix = baseNames.length > 3 ? ` and ${baseNames.length - 3} more files` : "";
  return `${prefix}(${scope}): ${verb} ${listed}${suffix}`;
}

function buildSessionConversationDigest(sessionID?: string | null): string {
  if (!sessionID) return "";
  const turns = workspace.messagesBySession[sessionID] ?? [];
  if (turns.length === 0) return "";

  const recentTurns = turns.slice(-6);
  const entries: string[] = [];

  for (const turn of recentTurns) {
    const role = turn.info.role === "user" ? "User" : "Assistant";
    const textParts: string[] = [];
    for (const p of turn.parts) {
      if (p.type === "text" && p.text?.trim()) {
        textParts.push(p.text.trim().slice(0, 320));
      }
    }
    if (textParts.length > 0) {
      entries.push(`[${role}]: ${textParts.join(" ").replace(/\s+/g, " ").slice(0, 360)}`);
    }
  }

  return entries.slice(-4).join("\n");
}

function extractLastUserPrompt(sessionID?: string | null): string {
  if (!sessionID) return "";
  const turns = workspace.messagesBySession[sessionID] ?? [];
  for (let i = turns.length - 1; i >= 0; i--) {
    if (turns[i].info.role === "user") {
      const textPart = turns[i].parts.find(
        (p): p is Extract<MessagePart, { type: "text" }> => p.type === "text"
      );
      if (textPart?.text) return textPart.text.trim();
    }
  }
  return "";
}

function buildCompactDiffSummary(diffs: SnapshotFileDiff[]): string {
  const lines: string[] = [];
  for (const d of diffs.slice(0, 20)) {
    lines.push(
      `${d.status || "modified"} ${d.file} (+${d.additions || 0} -${d.deletions || 0})`
    );
  }
  let patchExcerpt = "";
  for (const d of diffs.slice(0, 6)) {
    if (!d.patch) continue;
    const snippet = d.patch
      .split("\n")
      .filter((l) => (l.startsWith("+") || l.startsWith("-")) && !l.startsWith("+++") && !l.startsWith("---"))
      .slice(0, 14)
      .join("\n");
    if (snippet) {
      patchExcerpt += `\n[${d.file}]\n${snippet}\n`;
      if (patchExcerpt.length > 1200) break;
    }
  }
  return `${lines.join("\n")}${patchExcerpt ? `\n${patchExcerpt.slice(0, 1200)}` : ""}`;
}

export async function generateSmartCommitMessage(
  sessionID?: string | null,
  providedDiffs?: SnapshotFileDiff[]
): Promise<string> {
  const activeID = sessionID ?? workspace.activeSessionID;
  const key = activeID || "__root__";
  let diffs = providedDiffs ?? workspace.diffsBySession[key] ?? [];
  if (providedDiffs === undefined && diffs.length === 0) {
    const dirArg = key === "__root__" ? workspace.rootDir || undefined : sessionDirectory(key);
    diffs = await hoxiAPI.getWorktreeDiff(key, dirArg).catch(() => [] as SnapshotFileDiff[]);
  }

  const fallback = synthesizeLocalCommitMessage(activeID, diffs);
  // Commit-message synthesis runs through Hoxi's HTTP LLM client, so CLI
  // runtime models must never be selected here even though they are valid
  // conversation models for runner-dispatched agent commits below.
  const targetModel = resolveInternalLLMModel(
    resolveEffectiveCommitModel(),
    parseProviderModelKey(workspace.globalConfig?.model),
    workspace.defaultAI?.model,
    workspace.selectedModel
  );
  if (!targetModel) {
    return fallback;
  }

  const provID = targetModel.providerID;
  const modID = targetModel.modelID;
  const runtimeProv = workspace.providers.find((p) => p.id === provID);
  const cfgProv = workspace.globalConfig?.provider?.[provID];
  const baseURL =
    cfgProv?.options?.baseURL ||
    runtimeProv?.options?.baseURL ||
    undefined;
  const npm = cfgProv?.npm || runtimeProv?.npm || undefined;

  try {
    const res = await hoxiAPI.generateCommitMessage({
      providerID: provID,
      modelID: modID,
      baseURL,
      npm,
      sessionDigest: buildSessionConversationDigest(activeID),
      lastPrompt: extractLastUserPrompt(activeID),
      diffSummary: buildCompactDiffSummary(diffs),
      locale: locale(),
    });
    const candidate = res?.message?.trim() || "";
    if (res?.ok && candidate && !isMalformedLLMText(candidate)) {
      setAiCommitFallbackNotice(false);
      return candidate;
    }
    setAiCommitFallbackNotice(true);
  } catch (err) {
    console.warn("LLM commit message synthesis failed, using local fallback:", err);
    setAiCommitFallbackNotice(true);
  }
  return fallback;
}

/**
 * Real uncommitted worktree files for a session (from the git diff, not the
 * transcript).
 */
export function uncommittedSessionFiles(sessionID?: string | null): SnapshotFileDiff[] {
  if (!sessionID) return [];
  return workspace.diffsBySession[sessionID] ?? [];
}

function worktreeTarget(directory?: string): { sessionID: string | null; key: string; directory?: string } {
  const sessionID = workspace.activeSessionID;
  const boundDir = sessionID
    ? workspace.worktreeBySession[sessionID]?.directory || sessionDirectory(sessionID) || activeDirectory()
    : undefined;
  const resolvedDir = directory || activeDirectory() || workspace.rootDir || undefined;
  const targetsDifferentRepo = Boolean(
    sessionID &&
    directory &&
    boundDir &&
    normalizeFolderPath(directory) !== normalizeFolderPath(boundDir)
  );
  return {
    sessionID,
    key: targetsDifferentRepo ? "__root__" : (sessionID || "__root__"),
    directory: resolvedDir,
  };
}

let pendingCommitAttempt: { signature: string; clientRequestId: string } | null = null;

// The inspector may mount lazily. Pass only a short-lived navigation intent,
// never a prompt, a commit command, or the content of any files.
const [commitDraftRequest, setCommitDraftRequest] = createSignal<{
  sessionID: string; messageID: string; directory: string; expires: number;
} | null>(null);

export function requestSessionCommitDraft(sessionID: string, messageID: string): void {
  const directory = sessionDirectory(sessionID);
  if (!directory || workspace.activeSessionID !== sessionID) return;
  setCommitDraftRequest({ sessionID, messageID, directory, expires: Date.now() + 5000 });
}

export function takeSessionCommitDraft(): boolean {
  const request = commitDraftRequest();
  if (!request) return false;
  setCommitDraftRequest(null);
  const sid = request.sessionID;
  return request.expires > Date.now() && workspace.activeSessionID === sid &&
    workspace.inspectorOpen && workspace.inspectorTab === "diffs" && workspace.diffScope === "session" &&
    sessionDirectory(sid) === request.directory && !isSessionDeleted(sid) && !isSessionTaskActive(sid) &&
    workspace.messagesBySession[sid]?.at(-1)?.info.id === request.messageID;
}

// A session is bound to its root. Preserve prefixed paths for the backend's
// umbrella-repo resolver. Never reinterpret an unrelated external repository
// as a folder of the same name under that root, or commit a historical preview.
export function canCommitSessionFiles(sid: string | null, directory?: string, files?: readonly string[]): boolean {
  const wt = sid && workspace.worktreeBySession[sid];
  if (!sid || !wt || wt.sessionID !== sid || !wt.dirty || !directory || directory !== wt.directory ||
      !files?.length || isSessionDeleted(sid) || isSessionTaskActive(sid)) return false;
  const root = normalizeFolderPath(directory);
  const selected = new Set(files);
  let repoDir: string | undefined;
  for (const file of files) {
    if (!file || file.trim() !== file || /^[a-z]:/i.test(file) || /[\\\0\r\n]/.test(file) ||
        file.split("/").some((p) => !p || p === "." || p === ".." || p.toLowerCase() === ".git")) return false;
  }
  // A secondary workspace folder can have the same display prefix as a
  // local folder. Check both snapshots, even when session metadata is sparse.
  for (const source of ["diffsBySession", "worktreeDiffsBySession"] as const) {
    const seen = new Set<string>();
    for (const d of workspace[source][sid] ?? []) {
      if (!selected.has(d.file)) continue;
      if (seen.has(d.file)) return false;
      seen.add(d.file);
      const dir = normalizeFolderPath(d.repoDir) || root;
      if (dir !== root && (!d.repo || !d.file.startsWith(`${d.repo}/`) || normalizeFolderPath(`${root}/${d.repo}`) !== dir)) return false;
      if (repoDir && repoDir !== dir) return false;
      repoDir = dir;
    }
    if (source === "diffsBySession" && seen.size !== selected.size) return false;
  }
  return true;
}

/**
 * Commits the active session's worktree (or one repo of a multi-repo workspace
 * via `directory`), optionally pushing, then refreshes git status and the
 * transcript of the session that was committed.
 */
export async function commitWorktreeChanges(
  message: string,
  options: { push?: boolean; directory?: string; files?: string[]; clientRequestId?: string } = {}
): Promise<CommitAndPushResponse> {
  const target = worktreeTarget(options.directory);
  // An omitted list means an explicit whole-worktree commit on the server.
  // Never widen a session selection, even for a single file or Select All.
  if (workspace.diffScope === "session"
    ? !canCommitSessionFiles(target.sessionID, target.directory, options.files)
    : options.files && (!options.files.length || options.files.some((f) => !f || f.trim() !== f))) {
    throw new Error(t("inspector.diffs.commitScopeInvalid"));
  }
  const filesPart =
    options.files !== undefined
      ? `\0files:${JSON.stringify(
          Array.from(new Set(options.files.map((f) => f.trim()).filter(Boolean))).sort()
        )}`
      : "";
  const signature = `${target.key}\0${message.trim()}\0${Boolean(options.push)}\0${target.directory || ""}${filesPart}`;
  const clientRequestId =
    options.clientRequestId?.trim() ||
    (pendingCommitAttempt?.signature === signature
      ? pendingCommitAttempt.clientRequestId
      : `commit_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 10)}`);
  pendingCommitAttempt = { signature, clientRequestId };

  try {
    const res = await hoxiAPI.commitWorktree(target.key, message, {
      push: options.push,
      directory: target.directory,
      ...(options.files !== undefined ? { files: options.files } : {}),
      clientRequestId,
    });
    if (pendingCommitAttempt?.clientRequestId === clientRequestId) pendingCommitAttempt = null;
    // A failed read after Git has committed must not invite a duplicate write.
    const sid = target.sessionID;
    if (!sid || !isSessionDeleted(sid)) await refreshWorktreeStatus(sid);
    if (sid && !isSessionDeleted(sid)) {
      await loadSessionMessagesOnly(sid).catch(() => console.warn("post-commit transcript refresh failed"));
    }
    return res;
  } catch (err) {
    if (err instanceof Error && err.name === "RequestOutcomeUnknownError") {
      if (pendingCommitAttempt?.clientRequestId === clientRequestId) pendingCommitAttempt = null;
      await refreshWorktreeStatus(target.sessionID).catch(() => {});
    }
    throw err;
  }
}

/** Pushes the active session's worktree branch (or one repo via `directory`). */
export async function pushWorktreeChanges(directory?: string): Promise<CommitAndPushResponse> {
  const target = worktreeTarget(directory);
  const res = await hoxiAPI.pushWorktree(target.key, target.directory);
  await refreshWorktreeStatus(target.sessionID);
  return res;
}

/**
 * Discards one file's uncommitted changes (`directory` selects the repo in a
 * multi-repo workspace), then refreshes git status and the active transcript.
 */
export async function revertWorktreeFileChanges(
  sessionKey: string,
  file: string,
  directory?: string
): Promise<void> {
  const sessionID = workspace.activeSessionID;
  await hoxiAPI.revertWorktreeFile(sessionKey, file, directory || activeDirectory() || workspace.rootDir || undefined);
  await refreshWorktreeStatus(sessionID);
  if (sessionID) await loadSessionMessages(sessionID);
}

/**
 * Builds a non-private PR description strictly from commit subject and changed
 * file paths (never includes raw user/assistant conversation transcripts).
 */
export function buildDefaultPullRequestBody(input?: {
  directory?: string;
  sessionID?: string | null;
}): string {
  const target = worktreeTarget(input?.directory);
  const key = input?.sessionID || target.sessionID || "__root__";
  const wt = workspace.worktreeBySession[key];
  const diffs =
    (input?.sessionID ? workspace.diffsBySession[input.sessionID] : undefined) ??
    workspace.worktreeDiffsBySession[key] ??
    [];
  const sections: string[] = [];
  const headSubject = (wt?.headSubject || "").trim();
  if (headSubject) {
    sections.push(`## Summary\n- ${headSubject}`);
  }
  const files = Array.from(new Set(diffs.map((d) => d.file).filter(Boolean))).slice(0, 12);
  if (files.length > 0) {
    sections.push(`## Changed Files\n${files.map((f) => `- \`${f}\``).join("\n")}`);
  }
  return sections.join("\n\n").trim();
}

export async function createBranchPullRequest(input?: {
  directory?: string;
  sessionID?: string | null;
  title?: string;
  body?: string;
  base?: string;
  head?: string;
  draft?: boolean;
}): Promise<CreateForgePullRequestResponse> {
  const target = worktreeTarget(input?.directory);
  const directory = (input?.directory || target.directory || "").trim();
  const wt = workspace.worktreeBySession[input?.sessionID || target.sessionID || "__root__"];
  const head = (input?.head || wt?.branch || "").trim();
  const base = (input?.base || wt?.baseBranch || "").trim();
  const title = (input?.title || wt?.headSubject || "").trim();
  const body = (
    input?.body ??
    buildDefaultPullRequestBody({
      directory: input?.directory,
      sessionID: input?.sessionID,
    })
  ).trim();
  return createPullRequest({
    directory,
    ...(title ? { title } : {}),
    ...(body ? { body } : {}),
    ...(base ? { base } : {}),
    ...(head ? { head } : {}),
    ...(input?.draft ? { draft: true } : {}),
  });
}
