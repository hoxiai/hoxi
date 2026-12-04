// web/src/components/timeline/SubagentAvatar.tsx
// Deterministic semantic micro-avatar & role glyph for subagents (`@explore`,
// `@scout`, `@review`, `@general`, `@executor`, and custom project/global agents).
import { Dynamic } from "solid-js/web";
import {
  Bot,
  Bug,
  Compass,
  Database,
  FileText,
  Palette,
  Radar,
  ShieldCheck,
  Terminal,
  Wrench,
  Zap,
} from "lucide-solid";
import { normalizeAgentID } from "../../store/workspace";

export type SubagentVisualTone =
  | "sky"
  | "cyan"
  | "amber"
  | "emerald"
  | "indigo"
  | "rose"
  | "teal"
  | "violet";

export type SubagentVisualIcon =
  | "compass"
  | "radar"
  | "shield"
  | "wrench"
  | "terminal"
  | "bug"
  | "doc"
  | "database"
  | "zap"
  | "palette"
  | "bot";

export interface SubagentVisualSpec {
  id: string;
  tone: SubagentVisualTone;
  icon: SubagentVisualIcon;
  avatarClass: string;
  badgeClass: string;
  textClass: string;
}

const TONE_STYLES: Record<
  SubagentVisualTone,
  { avatarClass: string; badgeClass: string; textClass: string }
> = {
  sky: {
    avatarClass: "border-sky-500/30 bg-sky-500/15 text-sky-600 dark:text-sky-400",
    badgeClass: "border-sky-500/30 bg-sky-500/10 text-sky-700 dark:text-sky-300",
    textClass: "text-sky-600 dark:text-sky-400",
  },
  cyan: {
    avatarClass: "border-cyan-500/30 bg-cyan-500/15 text-cyan-600 dark:text-cyan-400",
    badgeClass: "border-cyan-500/30 bg-cyan-500/10 text-cyan-700 dark:text-cyan-300",
    textClass: "text-cyan-600 dark:text-cyan-400",
  },
  amber: {
    avatarClass: "border-amber-500/35 bg-amber-500/15 text-amber-600 dark:text-amber-400",
    badgeClass: "border-amber-500/35 bg-amber-500/10 text-amber-700 dark:text-amber-300",
    textClass: "text-amber-600 dark:text-amber-400",
  },
  emerald: {
    avatarClass: "border-emerald-500/30 bg-emerald-500/15 text-emerald-600 dark:text-emerald-400",
    badgeClass: "border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300",
    textClass: "text-emerald-600 dark:text-emerald-400",
  },
  indigo: {
    avatarClass: "border-indigo-500/30 bg-indigo-500/15 text-indigo-600 dark:text-indigo-400",
    badgeClass: "border-indigo-500/30 bg-indigo-500/10 text-indigo-700 dark:text-indigo-300",
    textClass: "text-indigo-600 dark:text-indigo-400",
  },
  rose: {
    avatarClass: "border-rose-500/30 bg-rose-500/15 text-rose-600 dark:text-rose-400",
    badgeClass: "border-rose-500/30 bg-rose-500/10 text-rose-700 dark:text-rose-300",
    textClass: "text-rose-600 dark:text-rose-400",
  },
  teal: {
    avatarClass: "border-teal-500/30 bg-teal-500/15 text-teal-600 dark:text-teal-400",
    badgeClass: "border-teal-500/30 bg-teal-500/10 text-teal-700 dark:text-teal-300",
    textClass: "text-teal-600 dark:text-teal-400",
  },
  violet: {
    avatarClass: "border-[var(--violet-border)] bg-[var(--violet-surface)] text-[var(--violet-text)]",
    badgeClass: "border-[var(--violet-border)] bg-[var(--violet-surface)] text-[var(--violet-text)]",
    textClass: "text-[var(--violet-text)]",
  },
};

const HASH_TONES: readonly SubagentVisualTone[] = [
  "sky",
  "cyan",
  "emerald",
  "amber",
  "indigo",
  "rose",
  "teal",
  "violet",
];

function fnv1aHash(input: string): number {
  let hash = 0x811c9dc5;
  for (let i = 0; i < input.length; i++) {
    hash ^= input.charCodeAt(i);
    hash = Math.imul(hash, 0x01000193) >>> 0;
  }
  return hash;
}

function tokenizeAgentID(lower: string): string[] {
  return lower.split(/[^a-z0-9]+/).filter(Boolean);
}

function hasAnyToken(tokens: readonly string[], lower: string, keywords: readonly string[]): boolean {
  for (const kw of keywords) {
    if (tokens.includes(kw)) return true;
    if (kw.length >= 4 && lower.includes(kw)) return true;
  }
  return false;
}

/**
 * Resolves a deterministic semantic color tone and icon for any subagent ID.
 * Built-in roles receive fixed high-contrast pairings; custom subagents match
 * domain keywords first and otherwise get a stable hashed palette.
 */
export function resolveSubagentVisual(agentID?: string | null): SubagentVisualSpec {
  const id = normalizeAgentID(agentID);
  const lower = id.toLowerCase();
  if (!lower || lower === "subagent") {
    return { id: id || "subagent", tone: "violet", icon: "bot", ...TONE_STYLES.violet };
  }

  // 1. Canonical built-in subagent identities.
  if (lower === "explore") return { id, tone: "sky", icon: "compass", ...TONE_STYLES.sky };
  if (lower === "scout") return { id, tone: "cyan", icon: "radar", ...TONE_STYLES.cyan };
  if (lower === "review") return { id, tone: "amber", icon: "shield", ...TONE_STYLES.amber };
  if (lower === "general") return { id, tone: "emerald", icon: "wrench", ...TONE_STYLES.emerald };
  if (lower === "executor") return { id, tone: "indigo", icon: "terminal", ...TONE_STYLES.indigo };

  // 2. Domain-keyword semantics for project/global custom subagents.
  const tokens = tokenizeAgentID(lower);
  let tone: SubagentVisualTone | null = null;
  let icon: SubagentVisualIcon = "bot";

  if (hasAnyToken(tokens, lower, ["sec", "security", "audit", "review", "reviewer", "guard", "verify", "lint", "compliance"])) {
    tone = "amber";
    icon = "shield";
  } else if (hasAnyToken(tokens, lower, ["explore", "search", "research", "find", "map", "index"])) {
    tone = "sky";
    icon = "compass";
  } else if (hasAnyToken(tokens, lower, ["scout", "scan", "trace", "watch", "monitor", "probe"])) {
    tone = "cyan";
    icon = "radar";
  } else if (hasAnyToken(tokens, lower, ["test", "qa", "bug", "debug", "triage", "e2e"])) {
    tone = "rose";
    icon = "bug";
  } else if (hasAnyToken(tokens, lower, ["exec", "executor", "ops", "deploy", "shell", "cli", "infra", "ci"])) {
    tone = "indigo";
    icon = "terminal";
  } else if (hasAnyToken(tokens, lower, ["data", "db", "sql", "schema", "migrate", "api", "sync"])) {
    tone = "teal";
    icon = "database";
  } else if (hasAnyToken(tokens, lower, ["perf", "bench", "speed", "fast", "optimize"])) {
    tone = "amber";
    icon = "zap";
  } else if (hasAnyToken(tokens, lower, ["ui", "ux", "design", "style", "css", "theme"])) {
    tone = "violet";
    icon = "palette";
  } else if (hasAnyToken(tokens, lower, ["doc", "docs", "write", "writer", "copy", "summary", "spec"])) {
    tone = "violet";
    icon = "doc";
  } else if (hasAnyToken(tokens, lower, ["build", "dev", "coder", "fix", "worker", "impl"])) {
    tone = "emerald";
    icon = "wrench";
  }

  const finalTone = tone ?? HASH_TONES[fnv1aHash(lower) % HASH_TONES.length];
  return { id, tone: finalTone, icon, ...TONE_STYLES[finalTone] };
}

const ICON_COMPONENTS = {
  compass: Compass,
  radar: Radar,
  shield: ShieldCheck,
  wrench: Wrench,
  terminal: Terminal,
  bug: Bug,
  doc: FileText,
  database: Database,
  zap: Zap,
  palette: Palette,
  bot: Bot,
} as const;

export function SubagentGlyph(props: {
  agent?: string | null;
  size?: number;
  class?: string;
}) {
  const icon = () => resolveSubagentVisual(props.agent).icon;
  return (
    <Dynamic
      component={ICON_COMPONENTS[icon()]}
      size={props.size ?? 12}
      class={`shrink-0 ${props.class ?? ""}`}
    />
  );
}

export type SubagentAvatarSize = "xs" | "sm" | "md" | "lg";

const AVATAR_SIZE_STYLES: Record<SubagentAvatarSize, { box: string; icon: number }> = {
  xs: { box: "h-4 w-4 rounded-full", icon: 9.5 },
  sm: { box: "h-5 w-5 rounded-full", icon: 11 },
  md: { box: "h-6 w-6 rounded-lg", icon: 13 },
  lg: { box: "h-7 w-7 rounded-xl", icon: 15 },
};

export function SubagentAvatar(props: {
  agent?: string | null;
  size?: SubagentAvatarSize;
  title?: string;
  class?: string;
}) {
  const visual = () => resolveSubagentVisual(props.agent);
  const spec = () => AVATAR_SIZE_STYLES[props.size ?? "sm"];
  return (
    <span
      class={`inline-flex shrink-0 items-center justify-center border ${spec().box} ${visual().avatarClass} ${props.class ?? ""}`}
      title={props.title ?? (visual().id ? `@${visual().id}` : undefined)}
      aria-hidden={props.title ? undefined : true}
    >
      <SubagentGlyph agent={props.agent} size={spec().icon} />
    </span>
  );
}
