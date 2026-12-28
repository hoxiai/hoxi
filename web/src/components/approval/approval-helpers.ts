// web/src/components/approval/approval-helpers.ts
import type { PermissionRequest, SnapshotFileDiff } from "../../services/sse-types";

/** Preview only MCP discovery scope; never return any argument value for display. */
export function mcpDoomLoopPreview(request: PermissionRequest) {
  const tool = request.metadata?.tool ?? request.patterns?.[0];
  const input: unknown = request.metadata?.input;
  if (request.permission !== "doom_loop" || tool !== "mcp_list_tools") return;
  if (!input || typeof input !== "object" || Array.isArray(input)) return;

  // Match Go's case-insensitive fields (including ſ folding to s), but skip ambiguous aliases.
  const args = new Map<string, unknown>();
  for (const [key, value] of Object.entries(input)) {
    const field = key.replaceAll("ſ", "s").toLowerCase();
    if (field !== "server" && field !== "cursor") continue;
    if (args.has(field)) return;
    args.set(field, value);
  }
  const server = args.get("server");
  const cursor = args.get("cursor");
  if (server != null && typeof server !== "string") return;
  if (cursor != null && typeof cursor !== "string") return;
  // Go trims Unicode White_Space; JS trim() handles a different set.
  const targeted = /\P{White_Space}/u.test(server ?? "");
  const hasCursor = typeof cursor === "string";
  if (!targeted && hasCursor) return;
  return { targeted, hasCursor };
}

export interface ExtractedPermissionDiff {
  file: string;
  patch?: string;
  diff?: SnapshotFileDiff;
  additions: number;
  deletions: number;
}

/**
 * Ported from kilocode permission-diff-utils.ts:
 * Extracts structured file diffs (`filediff`, `files[]`, or raw `diff`) from a PermissionRequest.
 */
export function extractPermissionDiffs(request: PermissionRequest): ExtractedPermissionDiff[] {
  const meta = request.metadata ?? {};

  // 1. Direct `filediff` object (patch or before/after)
  if (meta.filediff && typeof meta.filediff === "object") {
    const fd = meta.filediff as Record<string, unknown>;
    const file =
      typeof fd.file === "string"
        ? fd.file
        : typeof fd.filePath === "string"
          ? fd.filePath
          : typeof meta.filepath === "string"
            ? meta.filepath
            : "patch";
    const additions = typeof fd.additions === "number" ? fd.additions : 0;
    const deletions = typeof fd.deletions === "number" ? fd.deletions : 0;
    if (typeof fd.patch === "string" && fd.patch.trim()) {
      return [{ file, patch: fd.patch, additions, deletions }];
    }
    if (typeof fd.before === "string" || typeof fd.after === "string") {
      return [
        {
          file,
          diff: {
            file,
            before: typeof fd.before === "string" ? fd.before : "",
            after: typeof fd.after === "string" ? fd.after : "",
            additions,
            deletions,
          },
          additions,
          deletions,
        },
      ];
    }
  }

  // 2. Multi-file `files` array (apply_patch / multiedit)
  if (Array.isArray(meta.files)) {
    const list: ExtractedPermissionDiff[] = [];
    for (const raw of meta.files) {
      if (!raw || typeof raw !== "object") continue;
      const item = raw as Record<string, unknown>;
      const file =
        typeof item.relativePath === "string"
          ? item.relativePath
          : typeof item.filePath === "string"
            ? item.filePath
            : typeof item.file === "string"
              ? item.file
              : "";
      if (!file) continue;
      const additions = typeof item.additions === "number" ? item.additions : 0;
      const deletions = typeof item.deletions === "number" ? item.deletions : 0;
      if (typeof item.patch === "string" && item.patch.trim()) {
        list.push({ file, patch: item.patch, additions, deletions });
      } else if (typeof item.before === "string" || typeof item.after === "string") {
        list.push({
          file,
          diff: {
            file,
            before: typeof item.before === "string" ? item.before : "",
            after: typeof item.after === "string" ? item.after : "",
            additions,
            deletions,
          },
          additions,
          deletions,
        });
      }
    }
    if (list.length > 0) return list;
  }

  // 3. Raw `diff` string
  if (typeof meta.diff === "string" && meta.diff.trim()) {
    const file =
      typeof meta.filepath === "string"
        ? meta.filepath
        : typeof meta.filePath === "string"
          ? meta.filePath
          : request.patterns?.[0] || "patch";
    return [{ file, patch: meta.diff, additions: 0, deletions: 0 }];
  }

  return [];
}

const WILDCARD_RE = /[*?[]/;

/** A persisted allow rule must be exact; OpenCode matches saved patterns as globs. */
export function isExactRule(rule: string): boolean {
  return Boolean(rule.trim()) && !WILDCARD_RE.test(rule);
}

/**
 * Whether a rule may be written to the global permission config.
 *
 * Allows must be exact (`git status`, `src/main.ts`) — a saved glob would let
 * `git push --force` skip the approval gate. Denies may be broader, but never
 * the bare `*` catch-all: saving `edit: { "*": "deny" }` would disable the
 * tool for every session with no obvious way back.
 */
export function isPersistableRule(rule: string, decision: "allow" | "deny"): boolean {
  const trimmed = rule.trim();
  if (!trimmed) return false;
  if (decision === "allow") return isExactRule(trimmed);
  return trimmed !== "*";
}

/**
 * Exact allow rules Hoxi is willing to persist for a request.
 *
 * Wildcards are refused on purpose: OpenCode evaluates the persisted
 * `permission` patterns in its core before Hoxi sees the request, so saving
 * the suggested `git *` (or `npm *`) would let a destructive variant such as
 * `git push --force` run without ever reaching the approval gate.
 *
 * Only shell commands are persisted. Edit / webfetch patterns are paths and
 * URLs relative to one worktree, while `.hoxi/models.json` is global — saving
 * them would grant the same relative path in every project. Those stay
 * session-scoped through `reply: "always"`.
 */
export function exactAllowRules(
  request: PermissionRequest,
  destructive = false
): Record<string, "allow" | "deny"> {
  if (destructive) return {};
  const permission = String(request.permission || "bash").toLowerCase();
  if (permission !== "bash" && permission !== "shell") return {};
  const rules: Record<string, "allow" | "deny"> = {};
  for (const raw of request.patterns ?? []) {
    const resource = String(raw ?? "").trim();
    if (!isExactRule(resource)) continue;
    rules[resource] = "allow";
  }
  return rules;
}

/**
 * Rules persisted alongside a reply. Only rules explicitly selected in the
 * rule accordion persist to the global permission config: clicking the main
 * "Always Allow (Session)" button stays strictly session-scoped in Go memory
 * (approval_opencode_always.go) instead of silently writing global rules.
 * Destructive requests persist nothing.
 */
export function rulesForReply(
  _request: PermissionRequest,
  mode: "once" | "always" | "reject",
  destructive: boolean,
  selected: Record<string, "allow" | "deny">,
  override?: Record<string, "allow" | "deny">
): Record<string, "allow" | "deny"> {
  if (override) return override;
  if (destructive) return {};
  const denied = persistable(selected, "deny");
  if (mode === "reject") return denied;
  if (mode === "always") {
    const allowed = persistable(selected, "allow");
    for (const rule of Object.keys(denied)) delete allowed[rule];
    return allowed;
  }
  return {};
}

function persistable(
  selected: Record<string, "allow" | "deny">,
  decision: "allow" | "deny"
): Record<string, "allow" | "deny"> {
  return Object.fromEntries(
    Object.entries(selected).filter(
      ([rule, picked]) => picked === decision && isPersistableRule(rule, picked)
    )
  );
}

/**
 * Derives hierarchical command/file rules from `request.always`, `metadata.rules`, or bash tokens.
 */
export function deriveHierarchicalRules(request: PermissionRequest, commandStr: string): string[] {
  const metaRules = Array.isArray(request.metadata?.rules)
    ? (request.metadata.rules as string[])
    : [];
  const alwaysRules = Array.isArray(request.always) ? request.always : [];
  const combined = [...new Set([...metaRules, ...alwaysRules].filter(Boolean))];
  if (combined.length > 0) return combined;

  if (commandStr) {
    const tokens = commandStr.trim().split(/\s+/);
    const derived: string[] = [];
    if (tokens.length >= 2) derived.push(`${tokens[0]} ${tokens[1]} *`);
    if (tokens.length >= 1 && tokens[0]) derived.push(`${tokens[0]} *`);
    return derived;
  }
  return [];
}

const REDUNDANT_BACKEND_REASON: Record<string, Set<string>> = {
  secret_read: new Set(["secret_read", "env_secrets", "system_credentials", "credential_egress"]),
  protected_path: new Set(["protected_path", "protected_control", "structural_floor"]),
  publish_or_force_push: new Set(["publish_or_force_push", "publish_deploy", "git_force_push"]),
  privilege_or_process: new Set(["privilege_or_process", "privilege_system", "process_control"]),
  destructive_delete: new Set(["destructive_delete"]),
  pipe_to_shell: new Set(["pipe_to_shell", "dynamic_exec"]),
  explicit_project_rule: new Set(["explicit_project_rule"]),
  opaque_shell: new Set(["opaque_shell"]),
  path_scope: new Set(["path_scope"]),
  mode_policy: new Set(["mode_policy"]),
};

/**
 * Strips backend category codes already conveyed by the primary frontend
 * explanation so danger banners do not repeat near-identical sentences.
 */
export function extraBackendApprovalCategories(
  frontendCode: string,
  backendCategory: unknown
): string {
  if (typeof backendCategory !== "string" || !backendCategory.trim()) return "";
  const covered = REDUNDANT_BACKEND_REASON[frontendCode];
  const kept = backendCategory
    .split(",")
    .map((s) => s.trim())
    .filter((code) => code && (!covered || !covered.has(code)));
  return kept.join(",");
}

/**
 * Returns the most informative tool badge label for an approval card header.
 * Runner tool calls set `permission: "tool"` and put the real name in `metadata.tool`.
 */
export function approvalToolBadgeLabel(request: PermissionRequest): string {
  const perm = String(request.permission || "").trim();
  const metaTool = typeof request.metadata?.tool === "string" ? request.metadata.tool.trim() : "";
  if (perm === "hoxi_mcp_guard" || metaTool === "hoxi_mcp_guard") return "MCP Guard";
  if ((!perm || perm === "tool") && metaTool) return metaTool;
  return perm || metaTool || "tool";
}

export interface PersistedGlobalPermissionRule {
  tool: string;
  pattern: string;
  decision: "allow" | "deny";
}

/**
 * Lists user-saved global allow/deny pattern rules from `~/.hoxi/models.json`,
 * excluding Hoxi's internal `"*": "ask"` enforcement sentinel.
 */
export function extractGlobalPermissionRules(
  permissionConfig: Record<string, any> | undefined
): PersistedGlobalPermissionRule[] {
  if (!permissionConfig || typeof permissionConfig !== "object") return [];
  const rules: PersistedGlobalPermissionRule[] = [];
  for (const [tool, entry] of Object.entries(permissionConfig)) {
    if (!entry || typeof entry !== "object" || Array.isArray(entry)) continue;
    for (const [pattern, rawDecision] of Object.entries(entry as Record<string, unknown>)) {
      if (rawDecision !== "allow" && rawDecision !== "deny") continue;
      if (pattern === "*" && rawDecision === "allow") continue;
      rules.push({ tool, pattern, decision: rawDecision });
    }
  }
  return rules.sort((a, b) => a.tool.localeCompare(b.tool) || a.pattern.localeCompare(b.pattern));
}

export interface GroupedApprovalFile {
  fullPath: string;
  fileName: string;
  subDir: string;
}

export interface GroupedApprovalFileList {
  commonDir: string;
  items: GroupedApprovalFile[];
}

interface ParsedApprovalPath {
  fullPath: string;
  sep: "/" | "\\";
  prefix: string;
  dirSegments: string[];
  fileName: string;
}

function parseApprovalPath(raw: string): ParsedApprovalPath {
  const sep: "/" | "\\" = raw.includes("\\") && !raw.includes("/") ? "\\" : "/";
  const trimmed = sep === "\\" ? raw.replace(/\\+$/g, "") : raw.replace(/\/+$/g, "");
  let prefix = "";
  let segments: string[] = [];

  if (sep === "\\") {
    const unc = trimmed.match(/^(\\\\[^\\]+\\[^\\]+)(?:\\(.*))?$/);
    if (unc) {
      prefix = unc[1];
      segments = unc[2] ? unc[2].split("\\").filter(Boolean) : [];
    } else {
      const drive = trimmed.match(/^([A-Za-z]:)(?:\\(.*))?$/);
      if (drive) {
        prefix = `${drive[1]}\\`;
        segments = drive[2] ? drive[2].split("\\").filter(Boolean) : [];
      } else {
        segments = trimmed.split("\\").filter(Boolean);
      }
    }
  } else {
    const isAbs = trimmed.startsWith("/");
    prefix = isAbs ? "/" : "";
    const body = isAbs ? trimmed.slice(1) : trimmed;
    segments = body ? body.split("/").filter(Boolean) : [];
  }

  const fileName = segments.length > 0 ? segments[segments.length - 1] : raw;
  const dirSegments = segments.length > 1 ? segments.slice(0, -1) : [];
  return { fullPath: raw, sep, prefix, dirSegments, fileName };
}

function formatDirSegments(prefix: string, segments: string[], sep: "/" | "\\"): string {
  if (segments.length === 0) return prefix;
  if (!prefix) return segments.join(sep);
  if (prefix.endsWith(sep)) return `${prefix}${segments.join(sep)}`;
  return `${prefix}${sep}${segments.join(sep)}`;
}

/**
 * Groups approval target file paths by their longest shared parent directory so
 * long repeated prefixes stay in one header instead of burying filenames.
 */
export function groupApprovalFilePaths(paths: readonly string[]): GroupedApprovalFileList {
  const parsed = paths.map((p) => parseApprovalPath(String(p)));
  if (parsed.length === 0) return { commonDir: "", items: [] };

  const first = parsed[0];
  let commonLen = first.dirSegments.length;
  for (let i = 1; i < parsed.length; i++) {
    const cur = parsed[i];
    if (cur.sep !== first.sep || cur.prefix !== first.prefix) {
      commonLen = 0;
      break;
    }
    const limit = Math.min(commonLen, cur.dirSegments.length);
    let matched = 0;
    while (matched < limit && first.dirSegments[matched] === cur.dirSegments[matched]) {
      matched++;
    }
    commonLen = matched;
    if (commonLen === 0) break;
  }

  const commonDir =
    commonLen > 0
      ? formatDirSegments(first.prefix, first.dirSegments.slice(0, commonLen), first.sep)
      : "";

  const items: GroupedApprovalFile[] = parsed.map((p) => {
    const subDir =
      commonLen > 0
        ? p.dirSegments.slice(commonLen).join(p.sep)
        : formatDirSegments(p.prefix, p.dirSegments, p.sep);
    return {
      fullPath: p.fullPath,
      fileName: p.fileName,
      subDir,
    };
  });

  return { commonDir, items };
}

export interface PatchDiffStats {
  additions: number;
  deletions: number;
}

/** Counts added/removed lines in an apply_patch or unified diff payload for summary preview. */
export function countPatchDiffStats(patch: string): PatchDiffStats {
  let additions = 0;
  let deletions = 0;
  for (const line of patch.split("\n")) {
    if (line.startsWith("+") && !line.startsWith("+++")) {
      additions++;
    } else if (line.startsWith("-") && !line.startsWith("---")) {
      deletions++;
    }
  }
  return { additions, deletions };
}

export type PatchLineKind = "meta" | "file" | "hunk" | "add" | "del" | "context";

export function classifyPatchLine(line: string): PatchLineKind {
  if (
    line.startsWith("*** Update File:") ||
    line.startsWith("*** Add File:") ||
    line.startsWith("*** Delete File:") ||
    line.startsWith("*** Move to:") ||
    line.startsWith("+++ ") ||
    line.startsWith("--- ") ||
    line.startsWith("diff --git ")
  ) {
    return "file";
  }
  if (
    line.startsWith("*** Begin Patch") ||
    line.startsWith("*** End Patch") ||
    line.startsWith("*** End of File")
  ) {
    return "meta";
  }
  if (line.startsWith("@@")) return "hunk";
  if (line.startsWith("+")) return "add";
  if (line.startsWith("-")) return "del";
  return "context";
}
