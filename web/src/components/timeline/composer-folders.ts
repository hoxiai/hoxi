// web/src/components/timeline/composer-folders.ts
// Manages dropped folder references for the Composer (desktop path references
// with inside/workspace/outside scope detection and one-click add-to-workspace,
// plus bounded HTML5 webkitGetAsEntry directory scanning for pure Web mode).
import { type Accessor, createSignal } from "solid-js";
import { t } from "../../i18n";
import {
  addFolderPathToWorkspace,
  errorMessageOf,
  inspectDroppedLocalPaths,
  isDesktopFileDropAvailable,
  normalizeFolderPath,
  onDesktopFileDrop,
  sessionDirectory,
  workspace,
  workspaceFoldersForDir,
  type DroppedPathBlockReason,
  type DroppedPathInspection,
  type DroppedPathScope,
} from "../../store/workspace";
import {
  composerDraftKey,
  getDraftEpoch,
  sessionDrafts,
  setSessionDraft,
  type DroppedFolderItem,
} from "./composer-drafts";

export { type DroppedFolderItem };

export const MAX_DROPPED_FOLDERS = 8;
export const MAX_WEB_DIR_SCAN_ENTRIES = 200;
export const MAX_WEB_DIR_SCAN_DEPTH = 5;

const SKIPPED_WEB_DIRS = new Set([
  "node_modules",
  "dist",
  "build",
  "target",
  "vendor",
  "coverage",
  "pods",
  "deriveddata",
  "go-build",
  "go-build-cache",
  "__pycache__",
  "venv",
]);

const SKIPPED_WEB_FILES = new Set(["thumbs.db", "desktop.ini", "hoxi.json"]);

export interface WebkitFileSystemEntry {
  readonly isFile: boolean;
  readonly isDirectory: boolean;
  readonly name: string;
}

export interface WebkitFileSystemFileEntry extends WebkitFileSystemEntry {
  readonly isFile: true;
  readonly isDirectory: false;
  file(
    successCallback: (file: File) => void,
    errorCallback?: (err: unknown) => void
  ): void;
}

export interface WebkitFileSystemDirectoryReader {
  readEntries(
    successCallback: (entries: WebkitFileSystemEntry[]) => void,
    errorCallback?: (err: unknown) => void
  ): void;
}

export interface WebkitFileSystemDirectoryEntry extends WebkitFileSystemEntry {
  readonly isFile: false;
  readonly isDirectory: true;
  createReader(): WebkitFileSystemDirectoryReader;
}

export interface ExtractedDropEntries {
  files: File[];
  directories: WebkitFileSystemDirectoryEntry[];
}

export interface WebDirectoryScanResult {
  files: File[];
  truncated: boolean;
  scannedEntries: number;
}

function normalizedSlashPath(raw?: string | null): string {
  const norm = normalizeFolderPath(raw);
  return norm ? norm.replace(/\\/g, "/").replace(/\/+$/, "") : "";
}

function isPathInsideBase(base: string, target: string): boolean {
  const b = normalizedSlashPath(base).toLowerCase();
  const tgt = normalizedSlashPath(target).toLowerCase();
  if (!b || !tgt) return false;
  return tgt === b || tgt.startsWith(`${b}/`);
}

function relativeSlashPath(base: string, target: string): string | undefined {
  const b = normalizedSlashPath(base);
  const tgt = normalizedSlashPath(target);
  if (!b || !tgt) return undefined;
  if (tgt.toLowerCase() === b.toLowerCase()) return ".";
  if (tgt.toLowerCase().startsWith(`${b.toLowerCase()}/`)) {
    return tgt.slice(b.length + 1);
  }
  return undefined;
}

/**
 * Computes the live scope of a dropped folder against the active workspace's
 * current folder list so clicking "Add to workspace" immediately updates both
 * the chip state and prompt serialization without mutating stored drafts.
 */
export function resolveEffectiveFolderScope(
  folder: Pick<DroppedFolderItem, "path" | "scope">,
  activeDir?: string
): DroppedPathScope {
  const baseDir = activeDir || workspace.rootDir || "";
  const wsFolders = baseDir ? workspaceFoldersForDir(baseDir) : [];
  if (wsFolders.length > 0) {
    const primary = wsFolders.find((f) => f.isPrimary) ?? wsFolders[0];
    if (primary?.path && isPathInsideBase(primary.path, folder.path)) {
      return "inside";
    }
    for (const f of wsFolders) {
      if (f.path && isPathInsideBase(f.path, folder.path)) {
        return "workspace";
      }
    }
    return "outside";
  }
  if (baseDir && isPathInsideBase(baseDir, folder.path)) {
    return "inside";
  }
  return folder.scope;
}

export function formatBlockedDropNotice(
  name: string,
  reason?: DroppedPathBlockReason
): string {
  const displayName = name || "path";
  switch (reason) {
    case "sensitive":
      return t("timeline.folderDropBlockedSensitive", { name: displayName });
    case "protected":
      return t("timeline.folderDropBlockedProtected", { name: displayName });
    case "root":
      return t("timeline.folderDropBlockedRoot");
    default:
      return t("timeline.folderDropNotFound", { name: displayName });
  }
}

export function folderFromInspection(
  item: DroppedPathInspection,
  activeDir?: string
): DroppedFolderItem {
  const cleanPath = normalizeFolderPath(item.path) || item.path;
  const rel =
    item.relativePath ||
    (activeDir && isPathInsideBase(activeDir, cleanPath)
      ? relativeSlashPath(activeDir, cleanPath)
      : undefined);
  const displayPath =
    item.scope === "inside" && rel && rel !== "."
      ? `${rel.replace(/\/+$/, "")}/`
      : item.name || cleanPath;
  return {
    id: `fld_${Date.now()}_${Math.random().toString(36).slice(2, 7)}`,
    path: cleanPath,
    displayPath,
    name: item.name || cleanPath.split(/[\\/]/).filter(Boolean).pop() || cleanPath,
    scope: item.scope || "outside",
    ...(rel ? { relativePath: rel } : {}),
    ...(typeof item.fileCount === "number" ? { fileCount: item.fileCount } : {}),
    ...(item.truncated ? { truncated: true } : {}),
  };
}

export function serializeFolderReferences(
  folders: DroppedFolderItem[],
  typedText: string,
  activeDir?: string
): string {
  if (!folders || folders.length === 0) return typedText;
  const lines = folders.map((folder) => {
    const scope = resolveEffectiveFolderScope(folder, activeDir);
    if (scope === "inside") {
      const rel = (
        folder.relativePath ||
        (activeDir ? relativeSlashPath(activeDir, folder.path) : undefined) ||
        ""
      ).replace(/^\/+|\/+$/g, "");
      if (!rel || rel === ".") {
        return `- \`.\` (workspace root: \`${folder.path}\`)`;
      }
      return `- \`${rel}/\` (workspace folder)`;
    }
    if (scope === "workspace") {
      return `- \`${folder.path}\` (workspace folder)`;
    }
    return `- \`${folder.path}\` (external folder outside workspace)`;
  });
  const header = `Referenced folders:\n${lines.join("\n")}`;
  const body = typedText.trim();
  return body ? `${header}\n\n${body}` : header;
}

export function extractWebDroppedEntries(
  dataTransfer?: DataTransfer | null
): ExtractedDropEntries {
  const files: File[] = [];
  const directories: WebkitFileSystemDirectoryEntry[] = [];
  if (!dataTransfer) return { files, directories };

  const items = Array.from(dataTransfer.items ?? []);
  if (items.length > 0) {
    for (const item of items) {
      if (item.kind !== "file") continue;
      const withEntry = item as DataTransferItem & {
        webkitGetAsEntry?: () => WebkitFileSystemEntry | null;
      };
      const entry =
        typeof withEntry.webkitGetAsEntry === "function"
          ? withEntry.webkitGetAsEntry()
          : null;
      if (
        entry?.isDirectory &&
        typeof (entry as unknown as { createReader?: unknown }).createReader === "function"
      ) {
        directories.push(entry as unknown as WebkitFileSystemDirectoryEntry);
        continue;
      }
      const f = item.getAsFile();
      if (f) files.push(f);
    }
    if (files.length > 0 || directories.length > 0) {
      return { files, directories };
    }
  }

  if (dataTransfer.files?.length) {
    for (const f of Array.from(dataTransfer.files)) {
      files.push(f);
    }
  }
  return { files, directories };
}

function isSkippedWebDirName(name: string): boolean {
  const trimmed = (name || "").trim();
  if (!trimmed || trimmed.startsWith(".")) return true;
  return SKIPPED_WEB_DIRS.has(trimmed.toLowerCase());
}

function isSkippedWebFileName(name: string): boolean {
  const trimmed = (name || "").trim();
  if (!trimmed || trimmed.startsWith(".")) return true;
  return SKIPPED_WEB_FILES.has(trimmed.toLowerCase());
}

function readAllDirectoryBatchEntries(
  reader: WebkitFileSystemDirectoryReader
): Promise<WebkitFileSystemEntry[]> {
  return new Promise((resolve) => {
    const out: WebkitFileSystemEntry[] = [];
    const readNext = () => {
      try {
        reader.readEntries(
          (batch) => {
            if (!batch || batch.length === 0) {
              resolve(out);
              return;
            }
            out.push(...batch);
            if (out.length >= MAX_WEB_DIR_SCAN_ENTRIES) {
              resolve(out);
              return;
            }
            readNext();
          },
          () => resolve(out)
        );
      } catch {
        resolve(out);
      }
    };
    readNext();
  });
}

function readWebkitFileEntry(entry: WebkitFileSystemFileEntry): Promise<File | null> {
  return new Promise((resolve) => {
    try {
      entry.file(
        (file) => resolve(file),
        () => resolve(null)
      );
    } catch {
      resolve(null);
    }
  });
}

/**
 * Recursively collects visible files from an HTML5 FileSystemDirectoryEntry
 * with strict depth and entry bounds for pure-browser mode (where local OS
 * paths are unavailable).
 */
export async function readDroppedWebDirectory(
  root: WebkitFileSystemDirectoryEntry,
  limits?: { maxEntries?: number; maxDepth?: number }
): Promise<WebDirectoryScanResult> {
  const maxEntries = limits?.maxEntries ?? MAX_WEB_DIR_SCAN_ENTRIES;
  const maxDepth = limits?.maxDepth ?? MAX_WEB_DIR_SCAN_DEPTH;
  const files: File[] = [];
  let scannedEntries = 0;
  let truncated = false;

  const walk = async (dir: WebkitFileSystemDirectoryEntry, depth: number) => {
    if (truncated) return;
    if (depth > maxDepth) {
      truncated = true;
      return;
    }
    const children = await readAllDirectoryBatchEntries(dir.createReader());
    for (const child of children) {
      scannedEntries++;
      if (scannedEntries > maxEntries) {
        truncated = true;
        return;
      }
      if (child.isDirectory) {
        if (isSkippedWebDirName(child.name)) continue;
        await walk(child as WebkitFileSystemDirectoryEntry, depth + 1);
        if (truncated) return;
      } else if (child.isFile) {
        if (isSkippedWebFileName(child.name)) continue;
        const file = await readWebkitFileEntry(child as WebkitFileSystemFileEntry);
        if (file) files.push(file);
      }
    }
  };

  await walk(root, 1);
  return { files, truncated, scannedEntries };
}

export function createFolderReferences(
  sessionID?: Accessor<string | null>,
  directory?: Accessor<string>,
  options?: {
    onNotice?: (message: string | null) => void;
  }
) {
  const [folders, setFolders] = createSignal<DroppedFolderItem[]>([]);
  const [addingPaths, setAddingPaths] = createSignal<Record<string, boolean>>({});

  const currentKey = () => composerDraftKey(sessionID?.(), directory?.());
  const effectiveActiveDir = () =>
    (sessionID?.() ? sessionDirectory(sessionID?.()) : "") ||
    directory?.() ||
    workspace.rootDir ||
    "";

  const commitFolderForTarget = (
    targetKey: string,
    targetEpoch: number,
    item: DroppedFolderItem
  ): "added" | "duplicate" | "limit" | "stale" => {
    if (targetEpoch !== getDraftEpoch(targetKey)) return "stale";
    const normNew = normalizedSlashPath(item.path).toLowerCase();
    if (currentKey() !== targetKey) {
      const existing = sessionDrafts.get(targetKey) ?? {
        text: "",
        images: [],
        pastes: [],
      };
      const curFolders = existing.folders ?? [];
      if (curFolders.some((f) => normalizedSlashPath(f.path).toLowerCase() === normNew)) {
        return "duplicate";
      }
      if (curFolders.length >= MAX_DROPPED_FOLDERS) return "limit";
      setSessionDraft(targetKey, {
        ...existing,
        folders: [...curFolders, item],
      });
      return "added";
    }
    const result: { outcome: "added" | "duplicate" | "limit" } = { outcome: "added" };
    setFolders((prev) => {
      if (prev.some((f) => normalizedSlashPath(f.path).toLowerCase() === normNew)) {
        result.outcome = "duplicate";
        return prev;
      }
      if (prev.length >= MAX_DROPPED_FOLDERS) {
        result.outcome = "limit";
        return prev;
      }
      return [...prev, item];
    });
    if (result.outcome === "limit") {
      options?.onNotice?.(t("timeline.folderLimitReached", { max: MAX_DROPPED_FOLDERS }));
    }
    return result.outcome;
  };

  const addInspectionItems = (
    items: DroppedPathInspection[],
    targetKey = currentKey(),
    targetEpoch = getDraftEpoch(targetKey)
  ): { added: number; blockedNotice: string | null } => {
    let added = 0;
    let hitLimit = false;
    let blockedNotice: string | null = null;
    const activeDir = effectiveActiveDir();

    for (const item of items) {
      if (item.blocked) {
        blockedNotice = formatBlockedDropNotice(item.name || item.path, item.blockReason);
        continue;
      }
      if (item.kind !== "directory") continue;
      const folder = folderFromInspection(item, activeDir);
      const res = commitFolderForTarget(targetKey, targetEpoch, folder);
      if (res === "added") {
        added++;
      } else if (res === "limit") {
        hitLimit = true;
      }
    }
    if (targetEpoch === getDraftEpoch(targetKey) && currentKey() === targetKey) {
      if (blockedNotice) {
        options?.onNotice?.(blockedNotice);
      } else if (!hitLimit && added > 0) {
        options?.onNotice?.(null);
      }
    }
    return { added, blockedNotice };
  };

  const removeFolder = (id: string) => {
    setFolders((prev) => prev.filter((f) => f.id !== id));
  };

  const clearFolders = () => {
    setFolders([]);
  };

  const replaceFolders = (items: DroppedFolderItem[]) => {
    setFolders(items);
  };

  const addFolderToActiveWorkspace = async (folder: DroppedFolderItem) => {
    const key = normalizedSlashPath(folder.path).toLowerCase();
    if (!key || addingPaths()[key]) return;
    setAddingPaths((prev) => ({ ...prev, [key]: true }));
    try {
      const targetWorkspace = directory?.() || workspace.rootDir || "";
      await addFolderPathToWorkspace(targetWorkspace, folder.path);
    } catch (err) {
      options?.onNotice?.(errorMessageOf(err, t("common.error")));
    } finally {
      setAddingPaths((prev) => {
        const next = { ...prev };
        delete next[key];
        return next;
      });
    }
  };

  const isAddingFolder = (folderPath: string) =>
    Boolean(addingPaths()[normalizedSlashPath(folderPath).toLowerCase()]);

  const serializeIntoPrompt = (typedText: string): string =>
    serializeFolderReferences(folders(), typedText, effectiveActiveDir());

  return {
    folders,
    addInspectionItems,
    removeFolder,
    clearFolders,
    replaceFolders,
    addFolderToActiveWorkspace,
    isAddingFolder,
    serializeIntoPrompt,
  };
}

interface PendingHtmlDrop {
  files: File[];
  directories: WebkitFileSystemDirectoryEntry[];
  originKey: string;
  originEpoch: number;
  timer: ReturnType<typeof setTimeout>;
}

interface InFlightNativeDrop {
  startedAt: number;
  promise: Promise<{ handledNames: Set<string>; blockedNotice: string | null }>;
}

const NATIVE_DROP_CORRELATION_MS = 220;

function pathBasenameLower(rawPath: string): string {
  const norm = rawPath.replace(/\\/g, "/").replace(/\/+$/, "");
  const idx = norm.lastIndexOf("/");
  return (idx >= 0 ? norm.slice(idx + 1) : norm).toLowerCase();
}

/**
 * Coordinates desktop Wails native OS drops (`OnFileDrop` with real absolute
 * paths) alongside HTML5 `onDrop` so folders become zero-copy path references
 * on desktop, regular files keep full preview/staging fidelity with zero double
 * triggers, and pure-browser mode gracefully scans dropped directories via
 * `webkitGetAsEntry`.
 */
export function createComposerDropCoordinator(params: {
  sessionID?: Accessor<string | null>;
  directory?: Accessor<string>;
  currentKey: () => string;
  remainingAttachmentSlots: () => number;
  addFile: (file: File) => void;
  canAcceptFile: (file: File) => boolean;
  setDragging: (dragging: boolean) => void;
  setNotice: (notice: string | null) => void;
  adjustPendingCount: (delta: number) => void;
  folderRefs?: ReturnType<typeof createFolderReferences>;
}) {
  let desktopDropBound = false;
  let pendingHtmlDrop: PendingHtmlDrop | null = null;
  let inFlightNativeDrop: InFlightNativeDrop | null = null;

  const claimPendingHtmlDrop = (): PendingHtmlDrop | null => {
    const cur = pendingHtmlDrop;
    if (!cur) return null;
    clearTimeout(cur.timer);
    pendingHtmlDrop = null;
    return cur;
  };

  const handleWebDirectories = async (
    directories: WebkitFileSystemDirectoryEntry[],
    originKey: string,
    originEpoch: number
  ) => {
    if (directories.length === 0) return;
    for (const dirEntry of directories) {
      if (originEpoch !== getDraftEpoch(originKey) || params.currentKey() !== originKey) {
        return;
      }
      params.adjustPendingCount(1);
      let scanned: WebDirectoryScanResult;
      try {
        scanned = await readDroppedWebDirectory(dirEntry);
      } finally {
        params.adjustPendingCount(-1);
      }
      if (originEpoch !== getDraftEpoch(originKey) || params.currentKey() !== originKey) {
        return;
      }
      const accepted = scanned.files.filter((f) => params.canAcceptFile(f));
      const slots = Math.max(0, params.remainingAttachmentSlots());
      const toAdd = accepted.slice(0, slots);
      for (const f of toAdd) {
        params.addFile(f);
      }
      const skipped = Math.max(0, scanned.files.length - toAdd.length);
      if (toAdd.length === 0) {
        params.setNotice(t("timeline.folderWebDropEmpty", { name: dirEntry.name }));
      } else if (skipped > 0 || scanned.truncated) {
        params.setNotice(
          t("timeline.folderWebDropTruncated", {
            added: toAdd.length,
            name: dirEntry.name,
            skipped: Math.max(1, skipped),
          })
        );
      }
    }
  };

  const handleNativePathsDrop = (
    paths: string[],
    originKey = params.currentKey(),
    originEpoch = getDraftEpoch(originKey)
  ): Promise<{ handledNames: Set<string>; blockedNotice: string | null }> => {
    const pending = claimPendingHtmlDrop();
    const run = (async (): Promise<{ handledNames: Set<string>; blockedNotice: string | null }> => {
      const handledNames = new Set<string>();
      let inspectSucceeded = false;
      let blockedNotice: string | null = null;
      params.adjustPendingCount(1);
      try {
        const sid = params.sessionID?.() || "";
        const activeDir = (sid ? sessionDirectory(sid) : "") || params.directory?.() || workspace.rootDir || "";
        const wsFolders = activeDir
          ? workspaceFoldersForDir(activeDir).map((f) => f.path).filter(Boolean)
          : [];
        const resp = await inspectDroppedLocalPaths({
          directory: activeDir || undefined,
          sessionID: sid || undefined,
          workspaceFolders: wsFolders,
          paths,
        });
        inspectSucceeded = true;
        const items = Array.isArray(resp?.items) ? resp.items : [];
        if (params.folderRefs) {
          const res = params.folderRefs.addInspectionItems(items, originKey, originEpoch);
          blockedNotice = res.blockedNotice;
        } else {
          for (const it of items) {
            if (it.blocked) {
              blockedNotice = formatBlockedDropNotice(it.name || it.path, it.blockReason);
            }
          }
          if (blockedNotice && originEpoch === getDraftEpoch(originKey) && params.currentKey() === originKey) {
            params.setNotice(blockedNotice);
          }
        }
        for (const it of items) {
          if (it.kind === "directory" || it.blocked) {
            const byName = (it.name || "").trim().toLowerCase();
            if (byName) handledNames.add(byName);
            const byInput = (it.inputName || "").trim().toLowerCase();
            if (byInput) handledNames.add(byInput);
            const byPath = pathBasenameLower(it.path);
            if (byPath) handledNames.add(byPath);
          }
        }
      } catch (err) {
        if (originEpoch === getDraftEpoch(originKey) && params.currentKey() === originKey) {
          params.setNotice(
            t("timeline.folderDropInspectFailed", {
              error: errorMessageOf(err, t("common.error")),
            })
          );
        }
      } finally {
        params.adjustPendingCount(-1);
      }
      if (pending && pending.originEpoch === getDraftEpoch(pending.originKey) && params.currentKey() === pending.originKey) {
        for (const f of pending.files) {
          if (!inspectSucceeded || !handledNames.has((f.name || "").toLowerCase())) {
            params.addFile(f);
          }
        }
        if (blockedNotice) {
          params.setNotice(blockedNotice);
        }
      }
      return { handledNames, blockedNotice };
    })();

    inFlightNativeDrop = { startedAt: Date.now(), promise: run };
    return run;
  };

  const handleDrop = (ev: DragEvent) => {
    params.setDragging(false);
    const { files, directories } = extractWebDroppedEntries(ev.dataTransfer);
    if (files.length === 0 && directories.length === 0) return;
    ev.preventDefault();

    const originKey = params.currentKey();
    const originEpoch = getDraftEpoch(originKey);

    if (desktopDropBound && isDesktopFileDropAvailable()) {
      const recentNative =
        inFlightNativeDrop &&
        Date.now() - inFlightNativeDrop.startedAt < NATIVE_DROP_CORRELATION_MS
          ? inFlightNativeDrop
          : null;
      if (recentNative) {
        if (files.length > 0) {
          void recentNative.promise.then(({ handledNames, blockedNotice }) => {
            if (originEpoch !== getDraftEpoch(originKey) || params.currentKey() !== originKey) {
              return;
            }
            for (const f of files) {
              if (!handledNames.has((f.name || "").toLowerCase())) {
                params.addFile(f);
              }
            }
            if (blockedNotice) {
              params.setNotice(blockedNotice);
            }
          });
        }
        return;
      }

      const prev = claimPendingHtmlDrop();
      if (prev && prev.originEpoch === getDraftEpoch(prev.originKey) && params.currentKey() === prev.originKey) {
        for (const f of prev.files) params.addFile(f);
      }
      const timer = setTimeout(() => {
        if (!pendingHtmlDrop || pendingHtmlDrop.timer !== timer) return;
        const expired = claimPendingHtmlDrop();
        if (!expired) return;
        if (expired.originEpoch !== getDraftEpoch(expired.originKey) || params.currentKey() !== expired.originKey) {
          return;
        }
        for (const f of expired.files) {
          params.addFile(f);
        }
        if (expired.directories.length > 0) {
          void handleWebDirectories(expired.directories, expired.originKey, expired.originEpoch);
        }
      }, NATIVE_DROP_CORRELATION_MS);
      pendingHtmlDrop = { files, directories, originKey, originEpoch, timer };
      return;
    }

    for (const file of files) {
      params.addFile(file);
    }
    if (directories.length > 0) {
      void handleWebDirectories(directories, originKey, originEpoch);
    }
  };

  const bindDesktopFileDrop = (
    getDropTargetEl: () => HTMLElement | null,
    isEnabled?: () => boolean
  ): (() => void) => {
    desktopDropBound = true;
    const unsubscribe = onDesktopFileDrop((payload) => {
      if (isEnabled && !isEnabled()) return;
      const targetEl = getDropTargetEl();
      if (!targetEl) return;
      if (
        typeof document !== "undefined" &&
        typeof document.elementFromPoint === "function" &&
        Number.isFinite(payload.x) &&
        Number.isFinite(payload.y) &&
        (payload.x > 0 || payload.y > 0)
      ) {
        const hit = document.elementFromPoint(payload.x, payload.y);
        if (hit && !targetEl.contains(hit)) return;
      }
      params.setDragging(false);
      void handleNativePathsDrop(payload.paths);
    });
    return () => {
      desktopDropBound = false;
      claimPendingHtmlDrop();
      unsubscribe();
    };
  };

  return {
    handleDrop,
    handleNativePathsDrop,
    bindDesktopFileDrop,
  };
}
