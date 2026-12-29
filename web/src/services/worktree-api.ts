// web/src/services/worktree-api.ts
import type { SnapshotFileDiff } from "./sse-types";
import type {
  BranchListResponse,
  CommitAndPushResponse,
  ExternalSessionDetail,
  FileContentResponse,
  FileValidateResponse,
  HandoffImportResponse,
  HandoffSessionsResponse,
  LocalCLIImportResponse,
  LocalCLIQuotaResponse,
  LocalCLIQuotaTool,
  LocalCLIStatusResponse,
  ProjectInfo,
  RequestInspectKind,
  RequestInspectResponse,
  SaveWorkspaceInput,
  SpreadsheetSheetPreview,
  WorkspaceProfile,
  WorktreeMeta,
  WorktreeStatus,
} from "./api-types";
import { requestJSON, resolveDesktopLoopbackURL, withDir } from "./http";
import { commitWorktreeWithRecovery, inspectHoxiRequest } from "./request-ledger";

export type WorkspaceAssetKind =
  | "image"
  | "pdf"
  | "audio"
  | "video"
  | "spreadsheet"
  | "document"
  | "text";

export type WorkspaceAssetZone = "inputs" | "outputs" | "workspace";

export interface WorkspaceAssetItem {
  name: string;
  path: string;
  dir: string;
  zone: WorkspaceAssetZone;
  kind: WorkspaceAssetKind;
  mime: string;
  size: number;
  modTime: number;
  url: string;
}

export interface WorkspaceAssetFolder {
  name: string;
  path: string;
  fileCount: number;
}

export interface WorkspaceAssetsCounts {
  all: number;
  inputs: number;
  outputs: number;
  workspace: number;
}

export type DroppedPathKind = "directory" | "file" | "missing";
export type DroppedPathScope = "inside" | "workspace" | "outside";
export type DroppedPathBlockReason =
  | "sensitive"
  | "protected"
  | "root"
  | "symlink"
  | "not_found"
  | "invalid";

export interface DroppedPathInspection {
  path: string;
  name: string;
  inputName?: string;
  kind: DroppedPathKind;
  scope?: DroppedPathScope;
  relativePath?: string;
  fileCount?: number;
  truncated?: boolean;
  blocked?: boolean;
  blockReason?: DroppedPathBlockReason;
}

export interface InspectDroppedPathsResponse {
  items: DroppedPathInspection[];
}

export interface WorktreeVerifyConfig {
  runCommand: string;
  testCommand: string;
}

export interface WorktreeVerifyState {
  sessionID: string;
  directory: string;
  setupScript?: string;
  setupStatus: "none" | "running" | "succeeded" | "failed" | string;
  setupOutput?: string;
  setupError?: string;
  runCommand?: string;
  testCommand?: string;
  activeKind?: "" | "setup" | "run" | "test" | string;
  runStatus: "idle" | "running" | "succeeded" | "failed" | "stopped" | string;
  allocatedPort?: number;
  previewURL?: string;
  output?: string;
  exitCode?: number;
  updatedAt?: string;
  lastTestStatus?: "" | "running" | "succeeded" | "failed" | "stopped" | string;
  lastTestExitCode?: number;
  lastTestCommand?: string;
  lastTestOutput?: string;
  lastTestUpdatedAt?: string;
  testStale?: boolean;
}

export type DiffReviewSeverity = "critical" | "warning" | "suggestion";
export type DiffReviewVerdict = "approve" | "comment" | "request_changes";

export interface WorktreeDiffReviewFinding {
  id: string;
  severity: DiffReviewSeverity;
  file: string;
  line?: number;
  title: string;
  detail: string;
  suggestion?: string;
}

export interface WorktreeDiffReviewRequest {
  sessionID?: string;
  directory?: string;
  extraDirs?: string[];
  scope?: "worktree" | "session";
  files?: string[];
  providerID: string;
  modelID: string;
  baseURL?: string;
  npm?: string;
  locale?: string;
  sessionTitle?: string;
}

export interface WorktreeDiffReviewResponse {
  ok: boolean;
  verdict?: DiffReviewVerdict;
  summary?: string;
  findings?: WorktreeDiffReviewFinding[];
  reviewedFiles?: string[];
  skippedFiles?: string[];
  skippedSensitiveFiles?: string[];
  truncatedFiles?: string[];
  providerID?: string;
  modelID?: string;
  durationMs?: number;
  error?: string;
}

export interface WorkspaceAssetsResponse {
  directory: string;
  subpath: string;
  truncated: boolean;
  counts: WorkspaceAssetsCounts;
  folders: WorkspaceAssetFolder[];
  assets: WorkspaceAssetItem[];
}

export const fileAndPtyAPI = {
  searchFiles(
    query: string,
    directory?: string,
    sessionID?: string,
    limit = 60
  ): Promise<Array<{ path: string; name: string; type: string }>> {
    const params = new URLSearchParams({ q: query });
    if (directory) params.set("directory", directory);
    if (sessionID) params.set("sessionID", sessionID);
    if (limit > 0) params.set("limit", String(limit));
    return requestJSON(`/api/hoxi/file/search?${params.toString()}`);
  },
  listFiles(
    path = "",
    directory?: string,
    sessionID?: string
  ): Promise<Array<{ path: string; name?: string; absolute?: string; type?: string }>> {
    const q = `path=${encodeURIComponent(path)}${sessionID ? `&sessionID=${encodeURIComponent(sessionID)}` : ""}`;
    return requestJSON(withDir(`/api/hoxi/file/list?${q}`, directory));
  },
  listWorkspaceAssets(options: {
    directory?: string;
    sessionID?: string;
    subpath?: string;
    recursive?: boolean;
    kinds?: WorkspaceAssetKind[];
    query?: string;
    limit?: number;
  }): Promise<WorkspaceAssetsResponse> {
    const params = new URLSearchParams();
    if (options.directory) params.set("directory", options.directory);
    if (options.sessionID) params.set("sessionID", options.sessionID);
    if (options.subpath) params.set("subpath", options.subpath);
    if (options.recursive === false) params.set("recursive", "0");
    if (options.kinds && options.kinds.length > 0) params.set("kinds", options.kinds.join(","));
    if (options.query?.trim()) params.set("q", options.query.trim());
    if (options.limit && options.limit > 0) params.set("limit", String(options.limit));
    return requestJSON(`/api/hoxi/file/assets?${params.toString()}`);
  },
  async findFiles(query: string, directory?: string): Promise<string[]> {
    const entries = await fileAndPtyAPI.searchFiles(query, directory, undefined, 15);
    return Array.isArray(entries) ? entries.map((e) => e.path).filter(Boolean) : [];
  },
  readFileContent(
    filePath: string,
    directory?: string,
    sessionID?: string,
    locale?: string,
    options?: { preview?: "summary" | "exact"; signal?: AbortSignal }
  ): Promise<FileContentResponse> {
    const q = `path=${encodeURIComponent(filePath)}${sessionID ? `&sessionID=${encodeURIComponent(sessionID)}` : ""}${locale ? `&locale=${encodeURIComponent(locale)}` : ""}`;
    const preview = options?.preview ? `&preview=${options.preview}` : "";
    return requestJSON(withDir(`/api/hoxi/file/content?${q}${preview}`, directory), { signal: options?.signal });
  },
  updateSpreadsheetCells(input: {
    path: string;
    directory?: string;
    sessionID?: string;
    sheet?: string;
    edits: Record<string, string>;
  }): Promise<{ ok: boolean; resolvedPath: string; sheets?: SpreadsheetSheetPreview[] }> {
    return requestJSON(withDir("/api/hoxi/file/spreadsheet-edit", input.directory), {
      method: "POST",
      body: JSON.stringify(input),
    });
  },
  validateFiles(paths: string[], directory?: string, sessionID?: string): Promise<FileValidateResponse> {
    const q = sessionID ? `?sessionID=${encodeURIComponent(sessionID)}` : "";
    return requestJSON(withDir(`/api/hoxi/file/validate${q}`, directory), {
      method: "POST",
      body: JSON.stringify({
        paths,
        ...(directory ? { directory } : {}),
        ...(sessionID ? { sessionID } : {}),
      }),
    });
  },
  inspectDroppedPaths(input: {
    directory?: string;
    sessionID?: string;
    workspaceFolders?: string[];
    paths: string[];
  }): Promise<InspectDroppedPathsResponse> {
    return requestJSON(withDir("/api/hoxi/file/inspect-dropped", input.directory), {
      method: "POST",
      body: JSON.stringify({
        paths: input.paths,
        ...(input.directory ? { directory: input.directory } : {}),
        ...(input.sessionID ? { sessionID: input.sessionID } : {}),
        ...(input.workspaceFolders?.length ? { workspaceFolders: input.workspaceFolders } : {}),
      }),
    });
  },
  openExternalFile(
    filePath: string,
    opts?: { directory?: string; sessionID?: string; action?: "open" | "reveal"; locale?: string }
  ): Promise<{ ok: boolean; path: string; action: string }> {
    return requestJSON(withDir("/api/hoxi/file/open", opts?.directory), {
      method: "POST",
      body: JSON.stringify({
        path: filePath,
        ...(opts?.directory ? { directory: opts.directory } : {}),
        ...(opts?.sessionID ? { sessionID: opts.sessionID } : {}),
        ...(opts?.action ? { action: opts.action } : {}),
        ...(opts?.locale ? { locale: opts.locale } : {}),
      }),
    });
  },
  saveImages(input: {
    title?: string;
    defaultDir?: string;
    images: Array<{ filename: string; dataUrl: string }>;
  }): Promise<{
    supported: boolean;
    saved?: boolean;
    canceled?: boolean;
    paths?: string[];
    directory?: string;
    error?: string;
  }> {
    return requestJSON(resolveDesktopLoopbackURL("/api/hoxi/file/save-images"), {
      method: "POST",
      body: JSON.stringify(input),
    });
  },
  saveFile(input: {
    title?: string;
    defaultDir?: string;
    filename: string;
    dataUrl: string;
  }): Promise<{
    supported: boolean;
    saved?: boolean;
    canceled?: boolean;
    path?: string;
    directory?: string;
    error?: string;
  }> {
    return requestJSON(resolveDesktopLoopbackURL("/api/hoxi/file/save"), {
      method: "POST",
      body: JSON.stringify(input),
    });
  },
  saveMemory(input: {
    scope: "project" | "session";
    sessionID?: string;
    directory?: string;
    content: string;
  }): Promise<{ ok: boolean; scope: string; path: string; content: string }> {
    return requestJSON(withDir("/api/hoxi/memory", input.directory), {
      method: "PUT",
      body: JSON.stringify(input),
    });
  },
  promoteSessionMemory(input: {
    sessionID?: string;
    directory?: string;
    content?: string;
  }): Promise<{ ok: boolean; path: string; content: string; addedCount: number }> {
    return requestJSON(withDir("/api/hoxi/memory/promote", input.directory), {
      method: "POST",
      body: JSON.stringify(input),
    });
  },

  // Built-in PTY Terminal
  createPTY(directory?: string): Promise<{ id: string; title: string; cwd: string }> {
    return requestJSON(withDir("/api/hoxi/pty", directory), {
      method: "POST",
      body: JSON.stringify({ cwd: directory, title: "Hoxi Terminal" }),
    });
  },
  resizePTY(ptyID: string, cols: number, rows: number, directory?: string): Promise<void> {
    return requestJSON(withDir(`/api/hoxi/pty/${encodeURIComponent(ptyID)}`, directory), {
      method: "PUT",
      body: JSON.stringify({ size: { cols, rows } }),
    });
  },
  deletePTY(ptyID: string, directory?: string): Promise<void> {
    return requestJSON(withDir(`/api/hoxi/pty/${encodeURIComponent(ptyID)}`, directory), {
      method: "DELETE",
    });
  },
};

export const worktreeAndWorkspaceAPI = {
  // Git Worktree Sandbox Manager
  createWorktree(sessionID: string, directory?: string): Promise<WorktreeMeta> {
    return requestJSON("/api/hoxi/worktree/create", {
      method: "POST",
      body: JSON.stringify({ sessionID, ...(directory ? { directory } : {}) }),
    });
  },
  getWorktreeStatus(sessionID: string, directory?: string, extraDirs?: string[]): Promise<WorktreeStatus> {
    const extra = extraDirs?.length ? extraDirs.map((d) => `&extraDir=${encodeURIComponent(d)}`).join("") : "";
    const q = `sessionID=${encodeURIComponent(sessionID)}${directory ? `&directory=${encodeURIComponent(directory)}` : ""}${extra}`;
    return requestJSON(`/api/hoxi/worktree/status?${q}`);
  },
  getWorktreeDiff(sessionID: string, directory?: string, extraDirs?: string[]): Promise<SnapshotFileDiff[]> {
    const extra = extraDirs?.length ? extraDirs.map((d) => `&extraDir=${encodeURIComponent(d)}`).join("") : "";
    const q = `sessionID=${encodeURIComponent(sessionID)}${directory ? `&directory=${encodeURIComponent(directory)}` : ""}${extra}`;
    return requestJSON(`/api/hoxi/worktree/diff?${q}`);
  },
  getWorktreeFileDiff(sessionID: string, file: string, directory?: string, extraDirs?: string[]): Promise<SnapshotFileDiff> {
    const extra = extraDirs?.length ? extraDirs.map((d) => `&extraDir=${encodeURIComponent(d)}`).join("") : "";
    const q = `sessionID=${encodeURIComponent(sessionID)}&file=${encodeURIComponent(file)}${directory ? `&directory=${encodeURIComponent(directory)}` : ""}${extra}`;
    return requestJSON(`/api/hoxi/worktree/diff?${q}`);
  },
  applyWorktree(sessionID: string, mode: "patch" | "merge" = "patch", message?: string): Promise<{ ok: boolean }> {
    return requestJSON("/api/hoxi/worktree/apply", {
      method: "POST",
      body: JSON.stringify({
        sessionID,
        mode,
        ...(message?.trim() ? { message: message.trim() } : {}),
      }),
    });
  },
  syncWorktree(sessionID: string, directory?: string): Promise<WorktreeStatus> {
    return requestJSON("/api/hoxi/worktree/sync", {
      method: "POST",
      body: JSON.stringify({ sessionID, ...(directory ? { directory } : {}) }),
    });
  },
  revertWorktreeFile(sessionID: string, file: string, directory?: string): Promise<{ ok: boolean }> {
    return requestJSON("/api/hoxi/worktree/revert-file", {
      method: "POST",
      body: JSON.stringify({ sessionID, file, ...(directory ? { directory } : {}) }),
    });
  },
  commitWorktree(
    sessionID: string,
    message: string,
    opts?: {
      push?: boolean;
      directory?: string;
      sessionDiffs?: SnapshotFileDiff[];
      files?: string[];
      clientRequestId?: string;
    }
  ): Promise<CommitAndPushResponse> {
    return commitWorktreeWithRecovery(sessionID, message, opts);
  },
  inspectRequest<T = unknown>(input: {
    clientRequestId: string;
    kind: RequestInspectKind;
    scope: string;
    directory?: string;
    digest?: string;
  }): Promise<RequestInspectResponse<T>> {
    return inspectHoxiRequest<T>(input);
  },
  pushWorktree(sessionID: string, directory?: string): Promise<CommitAndPushResponse> {
    return requestJSON("/api/hoxi/worktree/push", {
      method: "POST",
      body: JSON.stringify({ sessionID, ...(directory ? { directory } : {}) }),
    });
  },
  removeWorktree(sessionID: string, force = false, keepBranch = false): Promise<{ ok: boolean }> {
    return requestJSON(
      `/api/hoxi/worktree/${encodeURIComponent(sessionID)}?force=${force ? "true" : "false"}&keepBranch=${keepBranch ? "true" : "false"}`,
      { method: "DELETE" }
    );
  },
  listBranches(directory?: string): Promise<BranchListResponse> {
    return requestJSON(`/api/hoxi/worktree/branches${directory ? `?directory=${encodeURIComponent(directory)}` : ""}`);
  },
  checkoutBranch(branch: string, create = false, directory?: string): Promise<WorktreeStatus> {
    return requestJSON("/api/hoxi/worktree/checkout", {
      method: "POST",
      body: JSON.stringify({ branch, create, ...(directory ? { directory } : {}) }),
    });
  },
  renameBranch(sessionID: string, newBranch: string, directory?: string): Promise<{ ok: boolean; branch: string }> {
    return requestJSON("/api/hoxi/worktree/rename-branch", {
      method: "POST",
      body: JSON.stringify({ sessionID, newBranch, ...(directory ? { directory } : {}) }),
    });
  },
  pruneSandboxes(excludeSessionID?: string, directory?: string): Promise<{ ok: boolean; removedCount: number }> {
    return requestJSON("/api/hoxi/worktree/prune-sandboxes", {
      method: "POST",
      body: JSON.stringify({
        ...(excludeSessionID ? { excludeSessionID } : {}),
        ...(directory ? { directory } : {}),
      }),
    });
  },
  retryWorktreeSetup(sessionID: string, directory?: string): Promise<WorktreeVerifyState> {
    return requestJSON("/api/hoxi/worktree/setup-retry", {
      method: "POST",
      body: JSON.stringify({ sessionID, ...(directory ? { directory } : {}) }),
    });
  },
  getWorktreeVerifyStatus(sessionID: string, directory?: string): Promise<WorktreeVerifyState> {
    const q = `sessionID=${encodeURIComponent(sessionID)}${directory ? `&directory=${encodeURIComponent(directory)}` : ""}`;
    return requestJSON(`/api/hoxi/worktree/verify-status?${q}`);
  },
  saveWorktreeVerifyConfig(input: {
    directory?: string;
    runCommand: string;
    testCommand: string;
  }): Promise<WorktreeVerifyConfig> {
    return requestJSON("/api/hoxi/worktree/verify-config", {
      method: "POST",
      body: JSON.stringify(input),
    });
  },
  runWorktreeVerify(input: {
    sessionID: string;
    directory?: string;
    kind: "run" | "test";
    command?: string;
  }): Promise<WorktreeVerifyState> {
    return requestJSON("/api/hoxi/worktree/verify-run", {
      method: "POST",
      body: JSON.stringify(input),
    });
  },
  stopWorktreeVerify(sessionID: string, directory?: string): Promise<WorktreeVerifyState> {
    return requestJSON("/api/hoxi/worktree/verify-stop", {
      method: "POST",
      body: JSON.stringify({ sessionID, ...(directory ? { directory } : {}) }),
    });
  },
  reviewWorktreeDiff(input: WorktreeDiffReviewRequest): Promise<WorktreeDiffReviewResponse> {
    return requestJSON(withDir("/api/hoxi/worktree/review", input.directory), {
      method: "POST",
      body: JSON.stringify(input),
    });
  },

  // Hoxi Native Project & Workspace Manager
  listProjects(): Promise<ProjectInfo[]> {
    return requestJSON("/api/hoxi/projects");
  },
  listWorkspaces(): Promise<{ workspaces: WorkspaceProfile[]; dismissed?: string[] }> {
    return requestJSON("/api/hoxi/workspaces");
  },
  createWorkspace(input: SaveWorkspaceInput): Promise<WorkspaceProfile> {
    return requestJSON("/api/hoxi/workspaces", { method: "POST", body: JSON.stringify(input) });
  },
  updateWorkspace(id: string, input: SaveWorkspaceInput): Promise<WorkspaceProfile> {
    const byBody = id.includes("/") || id.includes("\\");
    return requestJSON(byBody ? "/api/hoxi/workspaces" : `/api/hoxi/workspaces/${encodeURIComponent(id)}`, {
      method: "PUT",
      body: JSON.stringify({ ...input, id }),
    });
  },
  archiveWorkspace(
    idOrPath: string,
    archived: boolean,
    surface?: "code" | "work"
  ): Promise<WorkspaceProfile> {
    return requestJSON("/api/hoxi/workspaces/archive", {
      method: "POST",
      body: JSON.stringify({ id: idOrPath, archived, ...(surface ? { surface } : {}) }),
    });
  },
  deleteWorkspace(id: string): Promise<{ ok: boolean; deleted?: boolean; dismissed?: string[] }> {
    const byQuery = id.includes("/") || id.includes("\\");
    return requestJSON(
      byQuery ? `/api/hoxi/workspaces?id=${encodeURIComponent(id)}` : `/api/hoxi/workspaces/${encodeURIComponent(id)}`,
      { method: "DELETE" }
    );
  },
  openDirectoryDialog(): Promise<{ path: string; error?: string }> {
    return requestJSON("/api/hoxi/dialog/open-directory", { method: "POST" });
  },

  // Cross-Tool Session Handoff & Local CLI Bridge
  listExternalSessions(opts?: {
    directory?: string;
    query?: string;
    source?: string;
    onlyCurrent?: boolean;
  }): Promise<HandoffSessionsResponse> {
    const params = new URLSearchParams();
    if (opts?.directory) params.set("directory", opts.directory);
    if (opts?.query) params.set("query", opts.query);
    if (opts?.source) params.set("source", opts.source);
    if (opts?.onlyCurrent) params.set("onlyCurrent", "1");
    return requestJSON(`/api/hoxi/handoff/sessions?${params.toString()}`);
  },
  getExternalSessionPreview(source: string, id: string, cwd?: string): Promise<ExternalSessionDetail> {
    const params = new URLSearchParams({ source, id, ...(cwd ? { cwd } : {}) });
    return requestJSON(`/api/hoxi/handoff/preview?${params.toString()}`);
  },
  importExternalSession(req: {
    source: string;
    sessionID: string;
    sourceCwd?: string;
    targetDirectory?: string;
    preferredProviderID?: string;
    preferredModelID?: string;
  }): Promise<HandoffImportResponse> {
    return requestJSON("/api/hoxi/handoff/import", { method: "POST", body: JSON.stringify(req) });
  },
  getLocalCLIStatus(): Promise<LocalCLIStatusResponse> {
    return requestJSON("/api/hoxi/local-cli/status");
  },
  getLocalCLIQuota(toolID: LocalCLIQuotaTool): Promise<LocalCLIQuotaResponse> {
    return requestJSON(`/api/hoxi/local-cli/quota?toolID=${encodeURIComponent(toolID)}`);
  },
  importLocalCLI(toolID: string, options?: { overwrite?: boolean }): Promise<LocalCLIImportResponse> {
    return requestJSON("/api/hoxi/local-cli/import", {
      method: "POST",
      body: JSON.stringify({ toolID, ...(options?.overwrite ? { overwrite: true } : {}) }),
    });
  },
  disconnectLocalCLI(toolID: string): Promise<import("./handoff-types").LocalCLIDisconnectResponse> {
    return requestJSON("/api/hoxi/local-cli/disconnect", {
      method: "POST",
      body: JSON.stringify({ toolID }),
    });
  },
};
