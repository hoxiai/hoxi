// web/src/store/folder-prompt.ts
// Shared parser for Hoxi's leading `Referenced folders:` prompt header so
// session titles, auto-model intent routing, timeline outline, share images,
// and Composer round-trip editing all share one canonical implementation.
import type { DroppedPathScope } from "../services/worktree-api";
import { normalizeFolderPath } from "./workspace-folders";

export interface DroppedFolderItem {
  id: string;
  path: string;
  displayPath: string;
  name: string;
  scope: DroppedPathScope;
  relativePath?: string;
  fileCount?: number;
  truncated?: boolean;
}

export interface ParsedFolderPrompt {
  hasFolders: boolean;
  folders: DroppedFolderItem[];
  bodyText: string;
}

export const FOLDER_BLOCK_HEADER = "Referenced folders:";
export const REVIEW_BLOCK_HEADER = "Please address the following inline code review comments:";

// The composer prepends inline reviews *after* serializing folder references.
// Only look for the folder block at a generated header boundary, not in prose.
export function splitInlineReviews(text: string): { reviews: string; rest: string } {
  if (!text.startsWith(REVIEW_BLOCK_HEADER)) return { reviews: "", rest: text };
  const normalized = text.replace(/\r\n/g, "\n");
  if (!normalized.startsWith(`${REVIEW_BLOCK_HEADER}\n- \``)) return { reviews: "", rest: text };
  const folders = normalized.indexOf(`\n\n${FOLDER_BLOCK_HEADER}\n`);
  const boundary = folders >= 0 ? folders : normalized.indexOf("\n\n/");
  return boundary < 0
    ? { reviews: normalized, rest: "" }
    : { reviews: normalized.slice(0, boundary), rest: normalized.slice(boundary + 2) };
}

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

/**
 * Strictly parses a leading Hoxi `Referenced folders:` block emitted by
 * `serializeFolderReferences`, leaving arbitrary user Markdown untouched.
 */
export function parseFolderReferencesFromPrompt(
  rawText: string,
  activeDir?: string
): ParsedFolderPrompt {
  if (!rawText) return { hasFolders: false, folders: [], bodyText: "" };
  const { reviews, rest: trimmedLeading } = splitInlineReviews(rawText.replace(/^(?:\r?\n)+/, ""));
  if (
    !trimmedLeading.startsWith(`${FOLDER_BLOCK_HEADER}\n`) &&
    !trimmedLeading.startsWith(`${FOLDER_BLOCK_HEADER}\r\n`)
  ) {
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
    return { hasFolders: false, folders: [], bodyText: rawText };
  }

  if (folders.length === 0) {
    return { hasFolders: false, folders: [], bodyText: rawText };
  }

  while (cursor < lines.length && lines[cursor] === "") {
    cursor++;
  }
  const bodyText = [reviews, lines.slice(cursor).join("\n")].filter(Boolean).join("\n\n");
  return { hasFolders: true, folders, bodyText };
}

export function stripLeadingFolderReferences(rawText: string): string {
  return parseFolderReferencesFromPrompt(rawText).bodyText;
}
