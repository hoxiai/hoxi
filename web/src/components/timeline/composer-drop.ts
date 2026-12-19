// web/src/components/timeline/composer-drop.ts
// Desktop Wails OnFileDrop + HTML5 onDrop + Inspector file-tree folder drag
// coordination, plus bounded webkitGetAsEntry directory scanning for Web mode.
import type { Accessor } from "solid-js";
import { t } from "../../i18n";
import {
  errorMessageOf,
  inspectDroppedLocalPaths,
  isDesktopFileDropAvailable,
  normalizeFolderPath,
  onDesktopFileDrop,
  sessionDirectory,
  workspace,
  workspaceFoldersForDir,
} from "../../store/workspace";
import { getDraftEpoch, type DroppedFolderItem } from "./composer-drafts";
import {
  formatBlockedDropNotice,
  HOXI_FOLDER_DRAG_MIME,
  resolveEffectiveFolderScope,
  type createFolderReferences,
} from "./composer-folders";

export const MAX_WEB_DIR_SCAN_ENTRIES = 200;
export const MAX_WEB_DIR_SCAN_DEPTH = 5;

const NATIVE_DROP_CORRELATION_MS = 350;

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

export interface InternalFolderDragPayload {
  path: string;
  relativePath?: string;
  name?: string;
  baseDir?: string;
}

export function isAcceptedComposerDrag(dataTransfer?: DataTransfer | null): boolean {
  if (!dataTransfer?.types) return false;
  return (
    dataTransfer.types.includes("Files") ||
    dataTransfer.types.includes(HOXI_FOLDER_DRAG_MIME)
  );
}

export function extractInternalFolderDrop(
  dataTransfer?: DataTransfer | null
): InternalFolderDragPayload | null {
  if (!dataTransfer || typeof dataTransfer.getData !== "function") return null;
  const raw = dataTransfer.getData(HOXI_FOLDER_DRAG_MIME);
  if (!raw || !raw.trim()) return null;
  try {
    const parsed = JSON.parse(raw) as Partial<InternalFolderDragPayload>;
    const path = typeof parsed.path === "string" ? parsed.path.trim() : "";
    if (!path) return null;
    return {
      path,
      relativePath: typeof parsed.relativePath === "string" ? parsed.relativePath.trim() : undefined,
      name: typeof parsed.name === "string" ? parsed.name.trim() : undefined,
      baseDir: typeof parsed.baseDir === "string" ? parsed.baseDir.trim() : undefined,
    };
  } catch {
    return null;
  }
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

function pathBasenameLower(rawPath: string): string {
  const norm = rawPath.replace(/\\/g, "/").replace(/\/+$/, "");
  const idx = norm.lastIndexOf("/");
  return (idx >= 0 ? norm.slice(idx + 1) : norm).toLowerCase();
}

function isLikelyDirectoryPlaceholder(file: File, directories: WebkitFileSystemDirectoryEntry[]): boolean {
  const lower = (file.name || "").toLowerCase();
  if (directories.some((d) => (d.name || "").toLowerCase() === lower)) {
    return true;
  }
  return file.size === 0 && !file.type && !lower.includes(".");
}

/**
 * Coordinates desktop Wails native OS drops (`OnFileDrop`), Inspector file-tree
 * drags (`application/x-hoxi-folder`), and HTML5 `onDrop` so folders become
 * zero-copy path references on desktop, regular files keep full preview/staging
 * fidelity with zero double triggers, and pure-browser mode gracefully scans
 * dropped directories via `webkitGetAsEntry`.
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

  const handleInternalFolderPayload = (
    payload: InternalFolderDragPayload,
    originKey: string,
    originEpoch: number
  ) => {
    if (!params.folderRefs) return;
    const absRe = /^(?:\/|[A-Za-z]:[\\/])/;
    const isAbs = absRe.test(payload.path);
    if (isAbs && desktopDropBound && isDesktopFileDropAvailable()) {
      void handleNativePathsDrop([payload.path], originKey, originEpoch);
      return;
    }
    const activeDir =
      (params.sessionID?.() ? sessionDirectory(params.sessionID?.()) : "") ||
      params.directory?.() ||
      workspace.rootDir ||
      "";
    const rawRel = (payload.relativePath || "").trim();
    const hasTrueRelative = Boolean(rawRel) && !absRe.test(rawRel);
    const cleanRel = hasTrueRelative
      ? rawRel.replace(/\\/g, "/").replace(/^\/+|\/+$/g, "")
      : !isAbs
        ? payload.path.replace(/\\/g, "/").replace(/^\/+|\/+$/g, "")
        : "";
    const cleanBase = normalizeFolderPath(payload.baseDir || activeDir);
    const fullPath = isAbs
      ? normalizeFolderPath(payload.path) || payload.path
      : cleanBase && cleanRel && cleanRel !== "."
        ? `${cleanBase.replace(/\/+$/, "")}/${cleanRel}`
        : cleanBase || cleanRel;
    const name =
      payload.name ||
      fullPath.replace(/\\/g, "/").replace(/\/+$/, "").split("/").filter(Boolean).pop() ||
      fullPath;
    const scope = resolveEffectiveFolderScope({ path: fullPath, scope: hasTrueRelative ? "inside" : "workspace" }, activeDir);
    const item: DroppedFolderItem = {
      id: `fld_tree_${Date.now()}_${Math.random().toString(36).slice(2, 7)}`,
      path: fullPath,
      displayPath: scope === "inside" && cleanRel && cleanRel !== "." ? `${cleanRel}/` : name,
      name,
      scope,
      ...(scope === "inside" && cleanRel ? { relativePath: cleanRel } : {}),
    };
    params.folderRefs.addFolderDirect(item, originKey, originEpoch);
  };

  const handleDrop = (ev: DragEvent) => {
    params.setDragging(false);
    const originKey = params.currentKey();
    const originEpoch = getDraftEpoch(originKey);

    const internalFolder = extractInternalFolderDrop(ev.dataTransfer);
    if (internalFolder) {
      ev.preventDefault();
      handleInternalFolderPayload(internalFolder, originKey, originEpoch);
      return;
    }

    const { files, directories } = extractWebDroppedEntries(ev.dataTransfer);
    if (files.length === 0 && directories.length === 0) return;
    ev.preventDefault();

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
          if (expired.directories.length > 0 && isLikelyDirectoryPlaceholder(f, expired.directories)) {
            continue;
          }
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
