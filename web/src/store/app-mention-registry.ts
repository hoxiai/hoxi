// web/src/store/app-mention-registry.ts
// Domain-neutral @app:<id> mention parsing and visual metadata registry.
// Surface extensions (such as Hoxi Work) can register a visual resolver so
// sent-message badges and inline pills display app names/icons without coupling
// core timeline components to extension stores.
import { createSignal } from "solid-js";
import type { MessagePart } from "../services/sse-types";
import { parseHoxiContextPrompt } from "./context-protocol";

export interface ResolvedAppMentionVisual {
  appId: string;
  name: string;
  description?: string;
  iconUrl?: string;
  iconBg?: string;
  iconGlyph?: string;
  delegateEnabled?: boolean;
  capabilityCount?: number;
  status?: "ready" | "warn" | "error";
}

export interface AppMentionTextSegment {
  type: "text" | "app";
  text: string;
  appId?: string;
}

export type AppMentionVisualResolver = (appId: string) => ResolvedAppMentionVisual | null;

// Matches @app:<id> across ASCII and CJK boundaries without matching emails
// (e.g. email@app:test) or swallowing trailing sentence periods (@app:foo.).
const APP_MENTION_CAPTURE_RE =
  /(?:^|[^a-zA-Z0-9._-])(@app:([a-z0-9](?:[a-z0-9._-]{0,62}[a-z0-9])?))(?=$|[^a-zA-Z0-9._-]|\.(?=$|[^a-zA-Z0-9._-]))/gi;

const MAX_EXTRACTED_APP_MENTIONS = 8;

interface RegisteredAppMentionResolver {
  id: string;
  priority: number;
  resolve: AppMentionVisualResolver;
}

const resolvers: RegisteredAppMentionResolver[] = [];
const [resolverRevision, setResolverRevision] = createSignal(0);

export function registerAppMentionVisualResolver(
  id: string,
  resolve: AppMentionVisualResolver,
  priority = 0
): () => void {
  const cleanId = id.trim();
  const entry: RegisteredAppMentionResolver = { id: cleanId, priority, resolve };
  const idx = resolvers.findIndex((r) => r.id === cleanId);
  if (idx >= 0) {
    resolvers[idx] = entry;
  } else {
    resolvers.push(entry);
  }
  resolvers.sort((a, b) => b.priority - a.priority);
  setResolverRevision((n) => n + 1);
  return () => {
    const removeIdx = resolvers.findIndex((r) => r.id === cleanId && r.resolve === resolve);
    if (removeIdx >= 0) {
      resolvers.splice(removeIdx, 1);
      setResolverRevision((n) => n + 1);
    }
  };
}

export function resolveAppMentionVisual(appId: string): ResolvedAppMentionVisual | null {
  resolverRevision();
  const clean = appId.trim().toLowerCase();
  if (!clean) return null;
  for (const entry of resolvers) {
    try {
      const visual = entry.resolve(clean);
      if (visual) return visual;
    } catch {
      /* ignore faulty extension resolver */
    }
  }
  return null;
}

export function hasAppMentionSyntax(text: string): boolean {
  if (!text || !text.includes("@app:")) return false;
  APP_MENTION_CAPTURE_RE.lastIndex = 0;
  return APP_MENTION_CAPTURE_RE.test(text);
}

export function extractRawAppMentionIds(
  text: string,
  maxCount = MAX_EXTRACTED_APP_MENTIONS
): string[] {
  if (!text || !text.includes("@app:")) return [];
  const found: string[] = [];
  const seen = new Set<string>();
  APP_MENTION_CAPTURE_RE.lastIndex = 0;
  let match: RegExpExecArray | null;
  while ((match = APP_MENTION_CAPTURE_RE.exec(text)) !== null) {
    const id = (match[2] || "").toLowerCase();
    if (!id || seen.has(id)) continue;
    seen.add(id);
    found.push(id);
    if (found.length >= maxCount) break;
  }
  return found;
}

export function splitTextWithAppMentions(text: string): AppMentionTextSegment[] {
  if (!text) return [];
  if (!text.includes("@app:")) return [{ type: "text", text }];

  const segments: AppMentionTextSegment[] = [];
  let cursor = 0;
  APP_MENTION_CAPTURE_RE.lastIndex = 0;
  let match: RegExpExecArray | null;
  while ((match = APP_MENTION_CAPTURE_RE.exec(text)) !== null) {
    const full = match[0];
    const token = match[1];
    const appId = (match[2] || "").toLowerCase();
    const tokenStart = match.index + (full.length - token.length);
    const tokenEnd = tokenStart + token.length;
    if (tokenStart > cursor) {
      segments.push({ type: "text", text: text.slice(cursor, tokenStart) });
    }
    segments.push({ type: "app", text: token, appId });
    cursor = tokenEnd;
  }
  if (cursor === 0) return [{ type: "text", text }];
  if (cursor < text.length) {
    segments.push({ type: "text", text: text.slice(cursor) });
  }
  return segments;
}

export function extractUserTurnAppMentions(parts: readonly MessagePart[]): string[] {
  const found: string[] = [];
  const seen = new Set<string>();
  for (const part of parts) {
    if (part.type !== "text" || !part.text || !part.text.includes("@app:")) continue;
    const body = parseHoxiContextPrompt(part.text).bodyText;
    if (!body || !body.includes("@app:")) continue;
    for (const id of extractRawAppMentionIds(body)) {
      if (seen.has(id)) continue;
      seen.add(id);
      found.push(id);
      if (found.length >= MAX_EXTRACTED_APP_MENTIONS) return found;
    }
  }
  return found;
}
