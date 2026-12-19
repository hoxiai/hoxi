// web/src/components/timeline/composer-folders.ts
// Folder reference model, live workspace scope resolution, prompt serialization
// and round-trip parsing, plus reactive Composer state for dropped folders.
import { type Accessor, createSignal } from "solid-js";
import { t } from "../../i18n";
import {
  addFolderPathToWorkspace,
  errorMessageOf,
  normalizeFolderPath,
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
export const HOXI_FOLDER_DRAG_MIME = "application/x-hoxi-folder";

export interface ParsedFolderPrompt {
  hasFolders: boolean;
  folders: DroppedFolderItem[];
  bodyText: string;
}

const FOLDER_BLOCK_HEADER = "Referenced folders:";
const FOLDER_ROOT_LINE_RE = /^- `\.` \(workspace root: `([^`\r\n]+)`\)$/;
const FOLDER_WORKSPACE_LINE_RE = /^- `([^`\r\n]+)` \(workspace folder\)$/;
const FOLDER_EXTERNAL_LINE_RE = /^- `([^`\r\n]+)` \(external folder outside workspace\)$/;

function normalizedSlashPath(raw?: string | null): string {
  const norm = normalizeFolderPath(raw);
  return norm ? norm.replace(/\\/g, "/").replace(/\/+$/, "") : "";
}

function basenameOfPath(raw: string): string {
  const cleaned = raw.replace(/\\/g, "/").replace(/\/+$/, "");
  const parts = cleaned.split("/").filter(Boolean);
  return parts[parts.length - 1] || cleaned || ".";
}

function joinBaseAndRel(base: string, rel: string): string {
  const b = normalizedSlashPath(base);
  const r = rel.replace(/\\/g, "/").replace(/^\/+|\/+$/g, "");
  if (!b) return r;
  if (!r || r === ".") return b;
  return `${b}/${r}`;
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
    name: item.name || basenameOfPath(cleanPath),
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
  const header = `${FOLDER_BLOCK_HEADER}\n${lines.join("\n")}`;
  const body = typedText.trim();
  return body ? `${header}\n\n${body}` : header;
}

/**
 * Strictly parses a leading Hoxi `Referenced folders:` block emitted by
 * `serializeFolderReferences`, leaving arbitrary user Markdown untouched.
 * Used both for timeline folder chip rendering and round-trip restore when
 * editing queued prompts or reverting user turns.
 */
export function parseFolderReferencesFromPrompt(
  rawText: string,
  activeDir?: string
): ParsedFolderPrompt {
  if (!rawText) return { hasFolders: false, folders: [], bodyText: "" };
  const trimmedLeading = rawText.replace(/^(?:\r?\n)+/, "");
  if (!trimmedLeading.startsWith(`${FOLDER_BLOCK_HEADER}\n`) && !trimmedLeading.startsWith(`${FOLDER_BLOCK_HEADER}\r\n`)) {
    return { hasFolders: false, folders: [], bodyText: rawText };
  }

  const lines = trimmedLeading.split(/\r?\n/);
  const folders: DroppedFolderItem[] = [];
  let cursor = 1;
  let seq = 0;

  while (cursor < lines.length) {
    const line = lines[cursor];
    if (line === "") break;
    const rootMatch = line.match(FOLDER_ROOT_LINE_RE);
    if (rootMatch) {
      const absPath = normalizeFolderPath(rootMatch[1]) || rootMatch[1];
      folders.push({
        id: `fld_parsed_${++seq}`,
        path: absPath,
        displayPath: ".",
        name: basenameOfPath(absPath),
        scope: "inside",
        relativePath: ".",
      });
      cursor++;
      continue;
    }
    const wsMatch = line.match(FOLDER_WORKSPACE_LINE_RE);
    if (wsMatch) {
      const rawVal = wsMatch[1];
      const looksAbs = /^(?:\/|[A-Za-z]:[\\/])/.test(rawVal);
      if (!looksAbs) {
        const cleanRel = rawVal.replace(/^\/+|\/+$/g, "");
        const resolvedPath = activeDir ? joinBaseAndRel(activeDir, cleanRel) : cleanRel;
        folders.push({
          id: `fld_parsed_${++seq}`,
          path: resolvedPath,
          displayPath: `${cleanRel}/`,
          name: basenameOfPath(cleanRel),
          scope: "inside",
          relativePath: cleanRel,
        });
      } else {
        const cleanAbs = normalizeFolderPath(rawVal) || rawVal;
        folders.push({
          id: `fld_parsed_${++seq}`,
          path: cleanAbs,
          displayPath: basenameOfPath(cleanAbs),
          name: basenameOfPath(cleanAbs),
          scope: "workspace",
        });
      }
      cursor++;
      continue;
    }
    const extMatch = line.match(FOLDER_EXTERNAL_LINE_RE);
    if (extMatch) {
      const cleanAbs = normalizeFolderPath(extMatch[1]) || extMatch[1];
      folders.push({
        id: `fld_parsed_${++seq}`,
        path: cleanAbs,
        displayPath: basenameOfPath(cleanAbs),
        name: basenameOfPath(cleanAbs),
        scope: "outside",
      });
      cursor++;
      continue;
    }
    // Non-matching line before blank separator means this isn't our serialized header.
    return { hasFolders: false, folders: [], bodyText: rawText };
  }

  if (folders.length === 0) {
    return { hasFolders: false, folders: [], bodyText: rawText };
  }

  while (cursor < lines.length && lines[cursor] === "") {
    cursor++;
  }
  const bodyText = lines.slice(cursor).join("\n");
  return { hasFolders: true, folders, bodyText };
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

  const addFolderDirect = (
    item: DroppedFolderItem,
    targetKey = currentKey(),
    targetEpoch = getDraftEpoch(targetKey)
  ) => {
    const res = commitFolderForTarget(targetKey, targetEpoch, item);
    if (res === "added" && targetEpoch === getDraftEpoch(targetKey) && currentKey() === targetKey) {
      options?.onNotice?.(null);
    }
    return res;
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

  const extractFromPromptText = (rawText: string, append = false): string => {
    const parsed = parseFolderReferencesFromPrompt(rawText, effectiveActiveDir());
    if (!parsed.hasFolders) {
      if (!append) clearFolders();
      return rawText;
    }
    const fresh = parsed.folders.map((f, idx) => ({
      ...f,
      id: `fld_restored_${Date.now()}_${idx}_${Math.random().toString(36).slice(2, 6)}`,
    }));
    if (!append) {
      replaceFolders(fresh.slice(0, MAX_DROPPED_FOLDERS));
    } else {
      const targetKey = currentKey();
      const targetEpoch = getDraftEpoch(targetKey);
      for (const f of fresh) {
        commitFolderForTarget(targetKey, targetEpoch, f);
      }
    }
    return parsed.bodyText;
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
    addFolderDirect,
    addInspectionItems,
    extractFromPromptText,
    removeFolder,
    clearFolders,
    replaceFolders,
    addFolderToActiveWorkspace,
    isAddingFolder,
    serializeIntoPrompt,
  };
}
