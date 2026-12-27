import { batch } from "solid-js";
import { t } from "../i18n";
import {
  hoxiAPI,
  isRunnerSessionID,
  resolveRunnerRuntimeForProvider,
  type BranchListResponse,
  type PromptAttachment,
  type WorktreeMeta,
  type WorktreeVerifyConfig,
  type WorktreeVerifyState,
} from "../services/api";
import type { SessionInfo } from "../services/sse-types";
import { appSettings, updateAppSetting } from "./settings";
import { setWorkspace, workspace } from "./workspace-state";
import { initializeSessionAI, setFastMode } from "./session-ai";
import {
  getComposerSkill,
  revalidateSkillForTargetDirectory,
  selectComposerSkill,
  setComposerSkillNotice,
} from "./skills";
import {
  beginLocalSessionCreation,
  endLocalSessionCreation,
  replaceSession,
} from "./workspace-sessions";
import { exitSessionWorktree, removeSessionFromStore } from "./session-lifecycle";
import {
  isManagedSession,
  isSessionArchived,
  isSessionBusy,
  isSessionDeleted,
  isSessionTaskActive,
  resolveSessionTargetRuntime,
  sessionDirectory,
  sessionRuntimeForID,
  setPreferredAgentEngine,
  type AgentEngineMode,
} from "./session-query";
import { refreshWorktreeStatus } from "./session-diffs";
import { fetchWorktreeVerifyState, runWorktreeVerifyMutation } from "./diff-review";
import { indexSession, notifySessionDirectoryConfirmed } from "./session-index";
import { surfaceMode } from "./layout";
import { fetchClipboardAttachmentFile } from "./message-clipboard";
import { isWorkSurfacePath, normalizeFolderPath } from "./workspace-folders";

const pendingSandboxChanges = new Map<string, Promise<void>>();

export function startNewThreadDraft(): void {
  setComposerSkillNotice(null, null);
  setFastMode(false, null);
  setWorkspace({ activeSessionID: null, sessionSetupError: null,
    newThreadRequest: workspace.newThreadRequest + 1 });
}

export function hasPendingSessionSandbox(sessionID: string): boolean {
  return pendingSandboxChanges.has(sessionID);
}

export async function waitForSessionSandbox(sessionID: string): Promise<void> {
  await pendingSandboxChanges.get(sessionID);
}

async function changeSandbox(sessionID: string, change: () => Promise<void>): Promise<void> {
  if (pendingSandboxChanges.has(sessionID)) throw new Error(t("timeline.worktreeBusy"));
  const pending = Promise.resolve().then(change);
  pendingSandboxChanges.set(sessionID, pending);
  try {
    await pending;
  } finally {
    pendingSandboxChanges.delete(sessionID);
  }
}

async function prepareWorktree(sessionID: string, directory: string): Promise<void> {
  await changeSandbox(sessionID, async () => {
    const meta = await hoxiAPI.createWorktree(sessionID, directory);
    if (!meta.isolated || !meta.directory || normalizeFolderPath(meta.directory) === normalizeFolderPath(directory)) {
      throw new Error(t("timeline.worktreeIsolationUnavailable"));
    }
    setWorkspace("worktreeBySession", sessionID, meta);
    notifySessionDirectoryConfirmed(sessionID);
  });
}

/**
 * Deletes a freshly provisioned empty session when its initiating action fails
 * or cancels before any turn is accepted by the server. Never removes a session
 * that already holds confirmed turns or is busy.
 */
export async function cleanupUnusedNewSession(
  sessionID: string | null | undefined,
  directory?: string,
  restoreActiveSessionID: string | null = null
): Promise<void> {
  if (!sessionID || isSessionDeleted(sessionID)) return;
  const turns = workspace.messagesBySession[sessionID] ?? [];
  if (turns.some((m) => !m.info.id.startsWith("optimistic_")) || isSessionBusy(sessionID)) {
    return;
  }
  const targetDir = directory || sessionDirectory(sessionID) || workspace.rootDir || undefined;
  const wasActive = workspace.activeSessionID === sessionID;
  removeSessionFromStore(sessionID);
  if (wasActive) {
    setWorkspace("activeSessionID", restoreActiveSessionID);
  }
  try {
    await hoxiAPI.deleteSession(sessionID, targetDir);
  } catch (cleanupError) {
    console.warn("cleanup unused session failed:", cleanupError);
  }
}

function localMeta(sessionID: string, directory: string): WorktreeMeta {
  return {
    sessionID,
    isolated: false,
    directory,
    branch: workspace.worktreeBySession["__root__"]?.branch,
    createdAt: new Date().toISOString(),
  };
}

function formatSandboxError(error: unknown): string {
  const raw = error instanceof Error ? error.message : String(error);
  if (raw.includes("uncommitted changes")) {
    return t("timeline.sandboxDirtySwitchHint");
  }
  if (
    raw.includes("cannot create an isolated Git worktree") ||
    raw.includes("Git repository with at least one commit")
  ) {
    return t("timeline.worktreeIsolationUnavailable");
  }
  if (raw.includes("while the session is running")) {
    return t("timeline.worktreeBusy");
  }
  return raw;
}

function reportSetupError(error: unknown): void {
  setWorkspace("sessionSetupError", t("timeline.sessionSetupFailed", {
    error: formatSandboxError(error),
  }));
}

// Draft media is staged before the session exists. Reuse the authenticated
// clipboard transfer path, never broaden the runner's rooted file access.
async function restageDraftInputs(inputs: PromptAttachment[], source: string, target: string, sid: string) {
  for (const [i, input] of inputs.entries()) {
    if (!input.url.startsWith("/api/hoxi/file/content?")) continue;
    const query = new URLSearchParams(input.url.slice(input.url.indexOf("?") + 1));
    const path = query.get("path") ?? "";
    const dir = normalizeFolderPath(query.get("directory"));
    if (dir === normalizeFolderPath(target)) continue;
    if (dir !== source || !/^inputs\/[^/\\]+$/.test(path) || /^inputs\/\.{1,2}$/.test(path)) {
      throw new Error(t("timeline.attachmentReadFailed", { name: input.filename || path }));
    }
    const filename = path.slice("inputs/".length);
    const url = `/api/hoxi/file/content?${new URLSearchParams({ directory: source, path, raw: "1" })}`;
    const file = await fetchClipboardAttachmentFile({ url, filename, mime: input.mime });
    if (isSessionDeleted(sid)) throw new Error(t("timeline.sessionUnavailable"));
    const staged = await hoxiAPI.stageWorkspaceFile(target, file);
    if (!staged.ok || !staged.url) throw new Error(staged.error || t("timeline.attachmentReadFailed", { name: filename }));
    inputs[i] = { ...input, filename: staged.filename || filename, url: staged.url };
  }
}

export async function newIsolatedSession(
  title?: string,
  options?: {
    isolated?: boolean;
    directory?: string;
    /** Dispatch-owned copy, updated before optimistic staging or activation. */
    draftInputs?: PromptAttachment[];
    onSessionCreated?: (sessionID: string) => void;
    shouldActivate?: () => boolean;
  }
): Promise<string> {
  const directory = normalizeFolderPath(options?.directory) || workspace.rootDir;
  const initialAI = { ...workspace.defaultAI };
  const previousSessionID = workspace.activeSessionID;
  const runtime = resolveSessionTargetRuntime(null, initialAI.model?.providerID);
  const isRunner = runtime !== "opencode";
  const unattended = appSettings.approvalMode === "unattended";
  const currentSurface = isWorkSurfacePath(directory) ? "work" : surfaceMode();
  const shouldIsolate =
    unattended ||
    (options?.isolated ?? (currentSurface === "work" ? false : appSettings.defaultSandboxMode === "worktree"));
  let session: SessionInfo | undefined;
  setWorkspace("sessionSetupError", null);
  beginLocalSessionCreation();
  try {
    if (!directory) throw new Error(t("timeline.selectFolderHint"));
    session = await hoxiAPI.createSession(title, directory || undefined, {
      surface: currentSurface,
      runtime,
      modelID: initialAI.model?.modelID,
      providerID: initialAI.model?.providerID,
      mode: initialAI.agent,
      sandboxMode: shouldIsolate ? "worktree" : "local",
      commandSandbox: unattended ? true : undefined,
    });
    const serverProvisioned = Boolean(session.managed || (isRunner && (session.runtime || isRunnerSessionID(session.id))));
    if (serverProvisioned) {
      const wtDir = session.directory || directory;
      if (!wtDir || (shouldIsolate && (session.sandboxMode === "local" ||
          normalizeFolderPath(wtDir) === normalizeFolderPath(directory)))) {
        throw new Error(t("timeline.worktreeIsolationUnavailable"));
      }
      setWorkspace("worktreeBySession", session.id, {
        sessionID: session.id,
        isolated: shouldIsolate,
        directory: wtDir,
        branch: session.branch || (shouldIsolate ? undefined : workspace.worktreeBySession["__root__"]?.branch),
        createdAt: new Date().toISOString(),
      });
      void refreshWorktreeStatus(session.id);
    } else if (shouldIsolate) {
      await prepareWorktree(session.id, directory);
    } else {
      setWorkspace("worktreeBySession", session.id, localMeta(session.id, directory));
    }
    if (shouldIsolate && options?.draftInputs?.some((input) => input.url.startsWith("/api/hoxi/file/content?"))) {
      const target = sessionDirectory(session.id);
      if (!target) throw new Error(t("timeline.worktreeIsolationUnavailable"));
      await restageDraftInputs(options.draftInputs, directory, target, session.id);
      if (isSessionDeleted(session.id)) throw new Error(t("timeline.sessionUnavailable"));
    }
  } catch (error) {
    endLocalSessionCreation(session?.id);
    if (normalizeFolderPath(workspace.rootDir) === normalizeFolderPath(directory) && (options?.shouldActivate?.() ?? true)) {
      reportSetupError(error);
      if (session && workspace.activeSessionID === session.id) {
        setWorkspace("activeSessionID", previousSessionID);
      }
    }
    if (session) {
      const cleanupDir = sessionDirectory(session.id) || session.directory || directory;
      removeSessionFromStore(session.id);
      try {
        await hoxiAPI.deleteSession(session.id, cleanupDir || undefined);
      } catch (cleanupError) {
        console.warn("cleanup incomplete session failed:", cleanupError);
      }
    }
    throw error;
  }
  const attributed = session.directory ? session : { ...session, directory };
  indexSession(attributed);
  // The user may have switched workspaces while the session was being
  // provisioned. Never inject it into the workspace that is active now.
  try {
    batch(() => {
      const inActiveWorkspace =
        normalizeFolderPath(workspace.rootDir) === normalizeFolderPath(directory) && (options?.shouldActivate?.() ?? true);
      if (inActiveWorkspace) {
        setWorkspace("messagesBySession", session.id, []);
        setWorkspace("diffsBySession", session.id, []);
        setWorkspace("loadingMessagesBySession", session.id, false);
        setWorkspace("unreadCompletedBySession", session.id, false);
        replaceSession(attributed);
      }
      initializeSessionAI(session.id, initialAI);
      options?.onSessionCreated?.(session.id);
      if (inActiveWorkspace) {
        setWorkspace("activeSessionID", session.id);
      }
    });
  } finally {
    endLocalSessionCreation(session.id);
  }
  return session.id;
}

export async function switchActiveSessionSandboxMode(mode: "local" | "worktree"): Promise<void> {
  const id = workspace.activeSessionID;
  if (!id) {
    // Draft sandbox selection must not provision a session before the first send.
    updateAppSetting("defaultSandboxMode", mode);
    return;
  }
  const directory = workspace.rootDir;
  setWorkspace("sessionSetupError", null);
  try {
    if (isSessionBusy(id)) throw new Error(t("timeline.worktreeBusy"));
    if (isManagedSession(id)) {
      await changeSandbox(id, async () => {
        const targetSelector = sessionDirectory(id) || directory || undefined;
        const session = await hoxiAPI.setSandboxMode(id, mode, undefined, targetSelector);
        replaceSession(session);
        setWorkspace("worktreeBySession", id, {
          sessionID: id, isolated: session.sandboxMode === "worktree", directory: session.directory!,
          branch: session.branch, createdAt: new Date(session.time.created).toISOString(),
        });
      });
      await refreshWorktreeStatus(id);
    } else {
      const isolated = Boolean(workspace.worktreeBySession[id]?.isolated);
      if (mode === "worktree" && !isolated) {
        await prepareWorktree(id, directory);
        await refreshWorktreeStatus(id);
      } else if (mode === "local" && isolated) {
        await changeSandbox(id, async () => {
          await hoxiAPI.removeWorktree(id, true);
          setWorkspace("worktreeBySession", id, localMeta(id, directory));
        });
        await refreshWorktreeStatus(id);
      }
    }
    const existingSkill = getComposerSkill(id);
    if (existingSkill) {
      const targetDir = workspace.worktreeBySession[id]?.directory || directory || "";
      const check = await revalidateSkillForTargetDirectory({
        sessionID: id,
        directory: targetDir,
        runtime: sessionRuntimeForID(id),
        selection: existingSkill,
      });
      if (check.ok && check.selection) {
        selectComposerSkill(id, check.selection);
      } else {
        selectComposerSkill(id, null);
        setComposerSkillNotice(id, t("skills.sandboxSkillMissing", { name: existingSkill.name }));
      }
    }
  } catch (error) {
    reportSetupError(error);
    throw error;
  }
}

export async function applySessionWorktree(
  sessionID: string,
  mode: "patch" | "merge" = "patch",
  message?: string
): Promise<void> {
  await hoxiAPI.applyWorktree(sessionID, mode, message);
  await refreshWorktreeStatus(sessionID);
  await refreshWorktreeStatus("__root__");
}

export async function applyAndExitSessionWorktree(
  sessionID: string,
  mode: "patch" | "merge" = "patch",
  keepBranch = false,
  message?: string
): Promise<void> {
  await hoxiAPI.applyWorktree(sessionID, mode, message);
  await exitSessionWorktree(sessionID, keepBranch);
}

export function dismissSandboxMergePrompt(dismissKey: string): void {
  if (!dismissKey) return;
  setWorkspace("dismissedSandboxMergePrompts", dismissKey, true);
}

export async function renameSessionBranch(sessionID: string, newBranch: string): Promise<string> {
  const res = await hoxiAPI.renameBranch(sessionID, newBranch, workspace.rootDir || undefined);
  await refreshWorktreeStatus(sessionID);
  await refreshWorktreeStatus("__root__");
  return res.branch;
}

export async function checkoutLocalBranch(branch: string, create = false): Promise<void> {
  await hoxiAPI.checkoutBranch(branch, create, workspace.rootDir || undefined);
  await refreshWorktreeStatus("__root__");
  if (workspace.activeSessionID) {
    await refreshWorktreeStatus(workspace.activeSessionID);
  }
}

export function fetchProjectBranches(): Promise<BranchListResponse> {
  return hoxiAPI.listBranches(workspace.rootDir || undefined);
}

/** Removes idle sandbox worktrees of the project (except `excludeSessionID`). */
export async function pruneProjectSandboxes(excludeSessionID?: string): Promise<number> {
  const res = await hoxiAPI.pruneSandboxes(excludeSessionID, workspace.rootDir || undefined);
  await refreshWorktreeStatus("__root__");
  if (workspace.activeSessionID) {
    await refreshWorktreeStatus(workspace.activeSessionID);
  }
  return res.removedCount;
}

export async function syncSessionWorktree(sessionID: string): Promise<void> {
  await hoxiAPI.syncWorktree(sessionID, workspace.rootDir || undefined);
  await refreshWorktreeStatus(sessionID);
  await refreshWorktreeStatus("__root__");
}

export async function restoreSessionWorktree(sessionID: string): Promise<void> {
  await hoxiAPI.createWorktree(sessionID, workspace.rootDir || undefined);
  await refreshWorktreeStatus(sessionID);
  await refreshWorktreeStatus("__root__");
}

// The merge prompt and inspector can both be visible during the same test run.
const verifyPolls = new Map<string, { timer: ReturnType<typeof setInterval>; subscribers: number }>();

export function watchWorktreeVerify(sessionKey: string, directory?: string): () => void {
  const scope = JSON.stringify([sessionKey, directory]);
  let poll = verifyPolls.get(scope);
  if (!poll) {
    const timer = setInterval(() => {
      if (sessionKey !== "__root__" && isSessionDeleted(sessionKey)) return;
      void fetchWorktreeVerifyState(sessionKey, directory).catch(() => {});
    }, 1500);
    poll = { timer, subscribers: 0 };
    verifyPolls.set(scope, poll);
  }
  poll.subscribers++;
  let released = false;
  return () => {
    if (released) return;
    released = true;
    if (--poll.subscribers === 0) {
      clearInterval(poll.timer);
      verifyPolls.delete(scope);
    }
  };
}

/** Re-runs the setup script, then refreshes git status of the owning session. */
export async function retryWorktreeSetupScript(
  sessionKey: string,
  directory?: string,
  ownerSessionID?: string | null
): Promise<WorktreeVerifyState> {
  const res = await runWorktreeVerifyMutation(sessionKey, directory, () =>
    hoxiAPI.retryWorktreeSetup(sessionKey, directory));
  void refreshWorktreeStatus(ownerSessionID);
  return res;
}

export function saveWorktreeVerifyCommands(input: {
  directory?: string;
  runCommand: string;
  testCommand: string;
}): Promise<WorktreeVerifyConfig> {
  return hoxiAPI.saveWorktreeVerifyConfig(input);
}

export async function startWorktreeVerify(input: {
  sessionID: string;
  directory?: string;
  kind: "run" | "test";
  command?: string;
}): Promise<WorktreeVerifyState> {
  return runWorktreeVerifyMutation(input.sessionID, input.directory, () => hoxiAPI.runWorktreeVerify(input));
}

export async function stopWorktreeVerifyRun(
  sessionKey: string,
  directory?: string
): Promise<WorktreeVerifyState> {
  return runWorktreeVerifyMutation(sessionKey, directory, () => hoxiAPI.stopWorktreeVerify(sessionKey, directory));
}

export function isSandboxMergeConflictError(errorMsg?: string | null): boolean {
  const raw = (errorMsg || "").trim();
  if (!raw) return false;
  return /\b(merge conflict|conflicts?\b|CONFLICT|--3way|3-way|rebase onto .* had conflicts|Automatic merge failed)\b/i.test(
    raw
  );
}

export function buildSandboxConflictResolutionPrompt(input: {
  sessionID: string;
  sandboxBranch?: string;
  baseBranch?: string;
  errorDetail: string;
}): string {
  const base = (input.baseBranch || "main").trim() || "main";
  const sandbox = (input.sandboxBranch || `hoxi/${input.sessionID}`).trim();
  const detail = (input.errorDetail || "").trim().slice(0, 1200);
  return [
    `Merging or syncing this sandbox worktree branch (\`${sandbox}\`) with the base branch (\`${base}\`) failed due to a Git conflict:`,
    "<merge_conflict>",
    detail || "merge conflict",
    "</merge_conflict>",
    "",
    `Please resolve the conflict inside this isolated worktree so it can merge cleanly into \`${base}\`:`,
    `1. Inspect the divergence against \`refs/heads/${base}\` (for example \`git status\`, \`git log --oneline HEAD..refs/heads/${base}\`, and \`git diff refs/heads/${base}...HEAD\`).`,
    `2. Merge or rebase \`refs/heads/${base}\` into the current branch (\`${sandbox}\`), preserving both the base branch changes and this session's intended changes without leaving any \`<<<<<<<\` conflict markers.`,
    "3. Commit the resolved state in this worktree and run the relevant verification or unit tests.",
  ].join("\n");
}

export function buildWorktreeVerifyFailurePrompt(input: {
  kind: "setup" | "run" | "test";
  command?: string;
  output: string;
  exitCode?: number;
}): string {
  const label =
    input.kind === "setup"
      ? "worktree setup script"
      : input.kind === "test"
        ? "test command"
        : "run command";
  const cmdPart = input.command?.trim() ? ` (\`${input.command.trim()}\`)` : "";
  const codePart =
    typeof input.exitCode === "number" && input.exitCode !== 0
      ? ` with exit code ${input.exitCode}`
      : "";
  const tail = (input.output || "").trim().slice(-3500);
  return [
    `The ${label}${cmdPart} failed${codePart}.`,
    "",
    "<verify_output>",
    tail || "(no output captured)",
    "</verify_output>",
    "",
    "Please diagnose the root cause from the output above, fix the relevant code or configuration, and re-run verification to confirm it passes.",
  ].join("\n");
}

export function resolveEffectiveSandboxMode(sessionID?: string | null): "local" | "worktree" {
  if (sessionID) {
    if (workspace.worktreeBySession[sessionID]) {
      return workspace.worktreeBySession[sessionID].isolated ? "worktree" : "local";
    }
    const s = workspace.sessions.find((item) => item.id === sessionID);
    if (s?.sandboxMode) return s.sandboxMode;
    if (normalizeFolderPath(s?.directory).includes("/.hoxi/worktrees/")) return "worktree";
    if (s) return "local";
  }
  if (appSettings.approvalMode === "unattended") return "worktree";
  return appSettings.defaultSandboxMode;
}

function normalizeCompareFolderPath(p: string): string {
  const trimmed = p.trim();
  if (!trimmed) return "";
  if (trimmed === "/") return "/";
  const stripped = trimmed.replace(/[\\/]+$/, "");
  if (/^[A-Za-z]:(?:$|[\\/])/.test(stripped)) {
    return `${stripped[0].toUpperCase()}:${stripped.slice(2).replace(/\\+/g, "/")}`;
  }
  if (/^(?:\\\\|\/\/)[^\\/]/.test(stripped)) {
    return `//${stripped.slice(2).replace(/[\\/]+/g, "/")}`;
  }
  return stripped;
}

function isWindowsFolderPath(p: string): boolean {
  return /^[A-Za-z]:(?:\/|$)/.test(p) || p.startsWith("//");
}

function isSameOrNestedFolderPath(a: string, b: string): boolean {
  const normA = normalizeCompareFolderPath(a);
  const normB = normalizeCompareFolderPath(b);
  if (!normA || !normB) return false;
  const winBoth = isWindowsFolderPath(normA) && isWindowsFolderPath(normB);
  const left = winBoth ? normA.toLowerCase() : normA;
  const right = winBoth ? normB.toLowerCase() : normB;
  if (left === right) return true;
  if (
    left === "/" ||
    right === "/" ||
    /^[a-z]:$/i.test(left) ||
    /^[a-z]:$/i.test(right) ||
    /^\/\/[^/]+$/.test(left) ||
    /^\/\/[^/]+$/.test(right)
  ) {
    return false;
  }
  return left.startsWith(`${right}/`) || right.startsWith(`${left}/`);
}

/**
 * Active root sessions sharing the same or nested local (main-branch) project
 * directory as `sessionID` (or the current new-thread draft).
 */
export function concurrentLocalPeerSessions(
  sessionID?: string | null,
  directory?: string | null
): SessionInfo[] {
  const rawDir = directory || (sessionID ? sessionDirectory(sessionID) : workspace.rootDir);
  const targetDir = normalizeFolderPath(rawDir);
  if (!targetDir || isWorkSurfacePath(targetDir)) return [];
  const peers: SessionInfo[] = [];
  for (const s of workspace.sessions) {
    if (!s?.id || s.id === sessionID || s.parentID) continue;
    if (isSessionArchived(s) || isSessionDeleted(s.id)) continue;
    if (resolveEffectiveSandboxMode(s.id) !== "local") continue;
    if (!isSessionTaskActive(s.id)) continue;
    const peerDir = normalizeFolderPath(sessionDirectory(s.id));
    if (!isSameOrNestedFolderPath(peerDir, targetDir)) continue;
    peers.push(s);
  }
  return peers;
}

export async function switchActiveSessionEngine(nextEngine: AgentEngineMode): Promise<void> {
  setPreferredAgentEngine(nextEngine);
  const id = workspace.activeSessionID;
  if (!id || isSessionBusy(id)) return;
  const curRuntime = sessionRuntimeForID(id);
  if ((curRuntime !== "opencode" && curRuntime !== "native") || curRuntime === nextEngine) {
    return;
  }
  const targetDir = sessionDirectory(id) || workspace.rootDir || undefined;
  const model = workspace.aiBySession[id]?.model || workspace.defaultAI.model || undefined;
  const updated = await hoxiAPI.switchSessionRuntime(id, nextEngine, model, targetDir);
  replaceSession(updated);
}
