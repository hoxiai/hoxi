// web/src/components/timeline/context-activity-turns.ts
import type { MessageInfo, MessagePart, ToolPart } from "../../services/sse-types";
import {
  isSessionBusy,
  type MessageTurn,
  type StructuredRichViewSpec,
} from "../../store/workspace";
import { inlineToolMediaRevision } from "../../store/tool-memory";
import {
  expandInlineThinkingParts,
  extractVisibleAssistantText,
  isRenderableAssistantPart,
  isVisibleFilePart,
  isVisibleTextPart,
  isWorkPart,
} from "./context-activity-parts";
import { resolveToolMediaAttachments } from "./tool-card-helpers";
import { isGeneratedAudioTool, isImageGenTool, isVideoGenTool } from "./tool-taxonomy";
import { resolveToolRichView } from "./rich-view-spec";

export type TurnRenderItem =
  | { kind: "single"; part: MessagePart }
  | { kind: "activity-group"; parts: MessagePart[] }
  | { kind: "media-gallery"; parts: Array<Extract<MessagePart, { type: "file" }>> }
  | { kind: "rich-view"; partID: string; spec: StructuredRichViewSpec };

const MAX_PROMOTED_RICH_VIEWS_PER_GROUP = 2;

function isImageFilePart(part: MessagePart): part is Extract<MessagePart, { type: "file" }> {
  if (part.type !== "file" || !part.url?.trim()) return false;
  const mime = (part.mime || "").toLowerCase();
  return (
    mime.startsWith("image/") ||
    /^data:image\//i.test(part.url) ||
    /\.(png|jpe?g|webp|gif|bmp|tiff?|svg|heic|heif|avif)$/i.test(part.filename || "")
  );
}

const TRANSITIONAL_TEXT_MAX_CHARS = 180;
const MARKDOWN_IMAGE_URL_RE = /!\[[^\]]*\]\(\s*<?([^)\s>]+)>?(?:\s+["'][^"']*["'])?\s*\)/g;

type SyntheticFilePart = Extract<MessagePart, { type: "file" }>;
let promotedToolMediaCacheRev = -1;
let promotedToolMediaCache = new WeakMap<object, SyntheticFilePart[]>();

function isPromotableMediaTool(tool: string): boolean {
  return isImageGenTool(tool) || isVideoGenTool(tool) || isGeneratedAudioTool(tool);
}

function collectEmbeddedMediaURLs(parts: MessagePart[]): Set<string> {
  const urls = new Set<string>();
  for (const part of parts) {
    if (isVisibleFilePart(part)) {
      const u = part.url.trim();
      if (u) urls.add(u);
    } else if (isVisibleTextPart(part)) {
      const text = extractVisibleAssistantText(part.text);
      MARKDOWN_IMAGE_URL_RE.lastIndex = 0;
      let m: RegExpExecArray | null;
      while ((m = MARKDOWN_IMAGE_URL_RE.exec(text)) !== null) {
        const u = (m[1] || "").trim();
        if (u) urls.add(u);
      }
    }
  }
  return urls;
}

export function resolvePromotedMediaParts(part: ToolPart): SyntheticFilePart[] {
  if (!isPromotableMediaTool(part.tool) || part.state.status !== "completed") return [];
  const rev = inlineToolMediaRevision();
  if (rev !== promotedToolMediaCacheRev) {
    promotedToolMediaCache = new WeakMap<object, SyntheticFilePart[]>();
    promotedToolMediaCacheRev = rev;
  }
  const cached = promotedToolMediaCache.get(part.state);
  if (cached) return cached;
  const atts = resolveToolMediaAttachments(part.state);
  if (atts.length === 0) return [];
  const built: SyntheticFilePart[] = atts.map((att, idx) => ({
    id: `${part.id}#media:${idx}`,
    sessionID: part.sessionID,
    messageID: part.messageID,
    type: "file",
    mime: att.mime,
    filename: att.filename,
    url: att.url,
  }));
  promotedToolMediaCache.set(part.state, built);
  return built;
}

/**
 * Collects user-facing file/media attachments across an assistant turn cycle
 * (direct file parts + promoted generated image/video/audio tool outputs),
 * deduplicated by URL while preserving display order.
 */
export function collectAssistantCycleAttachments(
  turns: ReadonlyArray<{ parts: MessagePart[] }>
): Array<{ url: string; mime?: string; filename?: string }> {
  const out: Array<{ url: string; mime?: string; filename?: string }> = [];
  const seen = new Set<string>();
  const push = (url?: string, mime?: string, filename?: string) => {
    const trimmed = (url || "").trim();
    if (!trimmed || seen.has(trimmed)) return;
    seen.add(trimmed);
    out.push({ url: trimmed, mime, filename });
  };
  for (const turn of turns) {
    for (const part of turn.parts) {
      if (isVisibleFilePart(part)) {
        push(part.url, part.mime, part.filename);
      } else if (part.type === "tool") {
        for (const mediaPart of resolvePromotedMediaParts(part)) {
          push(mediaPart.url, mediaPart.mime, mediaPart.filename);
        }
      }
    }
  }
  return out;
}

/**
 * Identifies brief 1–2 line procedural narration ("Let me check the files:",
 * "我先看一下相关配置：") that models emit right before invoking a tool.
 */
export function isShortTransitionalText(rawText: string): boolean {
  const visible = extractVisibleAssistantText(rawText ?? "").trim();
  if (!visible || visible.length > TRANSITIONAL_TEXT_MAX_CHARS) return false;
  if (visible.includes("```") || visible.includes("~~~")) return false;
  const lines = visible
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean);
  if (lines.length === 0 || lines.length > 2) return false;
  for (const line of lines) {
    if (/^#{1,6}\s/.test(line)) return false;
    if (/^\|.*\|$/.test(line)) return false;
  }
  if (lines.length === 2 && lines.every((line) => /^(?:[-*+]|\d+\.)\s/.test(line))) {
    return false;
  }
  return true;
}

export function groupAssistantParts(parts: MessagePart[]): TurnRenderItem[] {
  const expanded = expandInlineThinkingParts(parts);
  const items: TurnRenderItem[] = [];
  const seenMediaURLs = collectEmbeddedMediaURLs(expanded);
  let buffer: MessagePart[] = [];

  const flushBuffer = () => {
    if (buffer.length === 0) return;
    const promoted: SyntheticFilePart[] = [];
    const promotedRich: Array<{ partID: string; spec: StructuredRichViewSpec }> = [];
    for (const step of buffer) {
      if (step.type !== "tool") continue;
      for (const mediaPart of resolvePromotedMediaParts(step)) {
        const key = mediaPart.url.trim();
        if (!key || seenMediaURLs.has(key)) continue;
        seenMediaURLs.add(key);
        promoted.push(mediaPart);
      }
      const richSpec = resolveToolRichView(step);
      if (richSpec?.promote) {
        promotedRich.push({ partID: `${step.id}#rich`, spec: richSpec });
      }
    }
    items.push({ kind: "activity-group", parts: buffer });
    for (const mediaPart of promoted) {
      items.push({ kind: "single", part: mediaPart });
    }
    for (const richItem of promotedRich.slice(-MAX_PROMOTED_RICH_VIEWS_PER_GROUP)) {
      items.push({ kind: "rich-view", partID: richItem.partID, spec: richItem.spec });
    }
    buffer = [];
  };

  for (let idx = 0; idx < expanded.length; idx++) {
    const part = expanded[idx];
    if (isWorkPart(part)) {
      buffer.push(part);
    } else if (isVisibleTextPart(part)) {
      const hasToolAfter = expanded.slice(idx + 1).some((p) => p.type === "tool");
      if (hasToolAfter && part.type === "text" && isShortTransitionalText(part.text)) {
        buffer.push(part);
        continue;
      }
      flushBuffer();
      items.push({ kind: "single", part });
    } else if (isVisibleFilePart(part)) {
      flushBuffer();
      items.push({ kind: "single", part });
    }
  }
  flushBuffer();

  // Collapse >= 2 consecutive image file parts into a responsive MediaGallery item.
  const collapsed: TurnRenderItem[] = [];
  for (let i = 0; i < items.length; i++) {
    const cur = items[i];
    if (cur.kind === "single" && isImageFilePart(cur.part)) {
      const imgRun: Array<Extract<MessagePart, { type: "file" }>> = [cur.part];
      let j = i + 1;
      while (j < items.length) {
        const next = items[j];
        if (next.kind === "single" && isImageFilePart(next.part)) {
          imgRun.push(next.part);
          j++;
        } else {
          break;
        }
      }
      if (imgRun.length >= 2) {
        collapsed.push({ kind: "media-gallery", parts: imgRun });
        i = j - 1;
        continue;
      }
    }
    collapsed.push(cur);
  }
  return collapsed;
}

const SYNTHETIC_MEDIA_PART_RE = /^(.+)#media:\d+$/;
const SYNTHETIC_RICH_PART_RE = /^(.+)#rich$/;

function isPromotedGroupMediaPart(
  part: MessagePart,
  groupPartIDs: ReadonlySet<string>
): boolean {
  if (part.type !== "file") return false;
  const match = SYNTHETIC_MEDIA_PART_RE.exec(part.id);
  return Boolean(match && groupPartIDs.has(match[1]));
}

function isPromotedFromActivityGroup(
  item: TurnRenderItem,
  groupPartIDs: ReadonlySet<string>
): boolean {
  if (item.kind === "rich-view") {
    const match = SYNTHETIC_RICH_PART_RE.exec(item.partID);
    return Boolean(match && groupPartIDs.has(match[1]));
  }
  if (item.kind === "single") {
    return isPromotedGroupMediaPart(item.part, groupPartIDs);
  }
  if (item.kind === "media-gallery") {
    return (
      item.parts.length > 0 &&
      item.parts.every((part) => isPromotedGroupMediaPart(part, groupPartIDs))
    );
  }
  return false;
}

/**
 * Returns true when `items[idx]` is an `activity-group` followed only by items
 * promoted out of that same group (`rich-view` cards and synthetic `#media:`
 * outputs), with no subsequent substantive text, non-synthetic file, or later
 * `activity-group`.
 */
export function isLiveTailActivityGroupIndex(
  items: readonly TurnRenderItem[],
  idx: number
): boolean {
  const group = items[idx];
  if (!group || group.kind !== "activity-group") return false;
  if (idx === items.length - 1) return true;
  const groupPartIDs = new Set<string>();
  for (const part of group.parts) {
    if (part.id) groupPartIDs.add(part.id);
  }
  for (let i = idx + 1; i < items.length; i++) {
    const tail = items[i];
    if (!tail || !isPromotedFromActivityGroup(tail, groupPartIDs)) {
      return false;
    }
  }
  return true;
}

/**
 * Defers `rich-view` items promoted from the currently running tail
 * `activity-group` while the turn is still live (`isSessionBusy && ownsLiveTail`),
 * so cards from early tool calls are not pinned underneath the live step list
 * while work continues. Promoted `#media:` images/galleries remain visible, and
 * deferred `rich-view` cards appear as soon as the tail group ends (when
 * visible text/files follow or the turn is no longer busy).
 */
export function filterVisibleTurnRenderItems(
  items: TurnRenderItem[],
  isLiveTailTurn: boolean
): TurnRenderItem[] {
  if (!isLiveTailTurn || items.length < 2) return items;
  let liveTailGroupIdx = -1;
  for (let i = items.length - 1; i >= 0; i--) {
    if (items[i]?.kind === "activity-group") {
      if (isLiveTailActivityGroupIndex(items, i)) {
        liveTailGroupIdx = i;
      }
      break;
    }
  }
  if (liveTailGroupIdx < 0) return items;
  let hasDeferredRichView = false;
  for (let i = liveTailGroupIdx + 1; i < items.length; i++) {
    if (items[i]?.kind === "rich-view") {
      hasDeferredRichView = true;
      break;
    }
  }
  if (!hasDeferredRichView) return items;
  return items.filter(
    (item, idx) => !(idx > liveTailGroupIdx && item.kind === "rich-view")
  );
}

function samePartReferenceList(a: MessagePart[], b: MessagePart[]): boolean {
  if (a === b) return true;
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

/**
 * Preserves `TurnRenderItem` object and array identities across high-frequency
 * token deltas (`message.part.delta`) when the underlying part references have
 * not changed.
 */
export function stabilizeTurnRenderItems(
  prev: TurnRenderItem[] | undefined,
  next: TurnRenderItem[]
): TurnRenderItem[] {
  if (!prev || prev.length === 0) return next;
  let reusedAll = prev.length === next.length;
  const stabilized = next.map((item, idx) => {
    const prior = prev[idx];
    if (!prior || prior.kind !== item.kind) {
      reusedAll = false;
      return item;
    }
    if (item.kind === "single" && prior.kind === "single") {
      if (
        prior.part === item.part ||
        (prior.part.type === "file" &&
          item.part.type === "file" &&
          prior.part.id === item.part.id &&
          prior.part.url === item.part.url &&
          prior.part.mime === item.part.mime &&
          prior.part.filename === item.part.filename)
      ) {
        return prior;
      }
      reusedAll = false;
      return item;
    }
    if (item.kind === "activity-group" && prior.kind === "activity-group") {
      if (samePartReferenceList(prior.parts, item.parts)) return prior;
      reusedAll = false;
      return item;
    }
    if (item.kind === "media-gallery" && prior.kind === "media-gallery") {
      if (
        prior.parts.length === item.parts.length &&
        prior.parts.every(
          (p, i) =>
            p === item.parts[i] ||
            (p.id === item.parts[i].id &&
              p.url === item.parts[i].url &&
              p.filename === item.parts[i].filename)
        )
      ) {
        return prior;
      }
      reusedAll = false;
      return item;
    }
    if (item.kind === "rich-view" && prior.kind === "rich-view") {
      if (prior.partID === item.partID && prior.spec === item.spec) return prior;
      reusedAll = false;
      return item;
    }
    reusedAll = false;
    return item;
  });
  return reusedAll ? prev : stabilized;
}

export interface MergedTurnResolution {
  effectiveParts: MessagePart[];
  /** Later turns whose leading work this turn renders inside its own trailing group. */
  carriedTurnIDs: string[];
  isVisuallyEmpty: boolean;
  isFirstVisualTurnInCycle: boolean;
  isCycleEnd: boolean;
  /** This turn's trailing work run is still open at the end of the transcript. */
  ownsLiveTail: boolean;
}

function sameStringList(a: string[], b: string[]): boolean {
  if (a === b) return true;
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

export function stabilizeMergedTurnResolution(
  prev: MergedTurnResolution | undefined,
  next: MergedTurnResolution
): MergedTurnResolution {
  if (!prev) return next;
  if (
    prev.isVisuallyEmpty === next.isVisuallyEmpty &&
    prev.isFirstVisualTurnInCycle === next.isFirstVisualTurnInCycle &&
    prev.isCycleEnd === next.isCycleEnd &&
    prev.ownsLiveTail === next.ownsLiveTail &&
    samePartReferenceList(prev.effectiveParts, next.effectiveParts) &&
    sameStringList(prev.carriedTurnIDs, next.carriedTurnIDs)
  ) {
    return prev;
  }
  return next;
}

const isRenderablePart = isRenderableAssistantPart;

function hasToolAfterInCycle(
  allTurns: MessageTurn[],
  turnIdx: number,
  expandedParts: MessagePart[],
  partIdx: number
): boolean {
  for (let p = partIdx + 1; p < expandedParts.length; p++) {
    if (expandedParts[p]?.type === "tool") return true;
  }
  for (let t = turnIdx + 1; t < allTurns.length && allTurns[t]?.info.role === "assistant"; t++) {
    const nextTurn = allTurns[t];
    if (nextTurn.info.error) break;
    if (nextTurn.parts.some((p) => p.type === "tool")) return true;
  }
  return false;
}

export function findFirstSubstantiveTextIndex(
  allTurns: MessageTurn[],
  turnIdx: number,
  expandedParts: MessagePart[]
): number {
  for (let idx = 0; idx < expandedParts.length; idx++) {
    const part = expandedParts[idx];
    if (isVisibleFilePart(part)) return idx;
    if (!isVisibleTextPart(part)) continue;
    if (
      part.type === "text" &&
      isShortTransitionalText(part.text) &&
      hasToolAfterInCycle(allTurns, turnIdx, expandedParts, idx)
    ) {
      continue;
    }
    return idx;
  }
  return -1;
}

export function hasSubstantiveTurnText(
  allTurns: MessageTurn[],
  turnIdx: number
): boolean {
  const turn = allTurns[turnIdx];
  if (!turn) return false;
  return findFirstSubstantiveTextIndex(allTurns, turnIdx, expandInlineThinkingParts(turn.parts)) >= 0;
}

/**
 * Returns true when an assistant cycle ends with a completed turn that emitted
 * ONLY `reasoning` parts (0 `tool` parts and 0 visible `text` parts).
 * Such turns must not be swallowed into an earlier turn's collapsed tool group,
 * because the reasoning block is the sole final output of the turn.
 */
export function isCompletedStandaloneReasoningTurn(
  allTurns: MessageTurn[],
  index: number
): boolean {
  const turn = allTurns[index];
  const isLatestTurn = index === allTurns.length - 1;
  if (
    !turn ||
    turn.info.role !== "assistant" ||
    turn.info.error ||
    !turn.info.time?.completed ||
    (isLatestTurn && isSessionBusy(turn.info.sessionID))
  ) {
    return false;
  }
  const isEnd =
    isLatestTurn || allTurns[index + 1]?.info.role !== "assistant";
  if (!isEnd) return false;
  const parts = expandInlineThinkingParts(turn.parts);
  if (parts.some(isVisibleTextPart) || parts.some(isVisibleFilePart) || parts.some((p) => p.type === "tool")) {
    return false;
  }
  return parts.some((p) => p.type === "reasoning" && Boolean(p.text?.trim()));
}

/**
 * Aggregates contiguous work parts (`reasoning` + `tool`) across consecutive
 * assistant turns within the same user prompt cycle into a single Execution
 * Activity Bar.
 *
 * The run is anchored at the turn where it started: later work-only turns fold
 * forward into that anchor instead of the anchor moving to the newest turn. New
 * steps therefore only append parts to an already-mounted group, so streaming
 * never unmounts and rebuilds the group DOM (which caused flashes and height
 * jumps on every step).
 */
export function resolveMergedTurnParts(
  allTurns: MessageTurn[],
  globalIndex: number,
  minStartIndex = 0
): MergedTurnResolution {
  const turn = allTurns[globalIndex];
  const isCycleEnd =
    globalIndex === allTurns.length - 1 || allTurns[globalIndex + 1]?.info.role !== "assistant";
  if (!turn || turn.info.role !== "assistant") {
    return {
      effectiveParts: turn?.parts ?? [],
      carriedTurnIDs: [],
      isVisuallyEmpty: false,
      isFirstVisualTurnInCycle: true,
      isCycleEnd,
      ownsLiveTail: false,
    };
  }

  // The nearest earlier mounted turn that renders anything decides whether a work
  // run is still open (owned by some earlier turn) or was closed by an error.
  let runOpen = false;
  let hasPriorVisualTurnInCycle = false;
  for (let i = globalIndex - 1; i >= minStartIndex && allTurns[i]?.info.role === "assistant"; i--) {
    const prior = allTurns[i];
    if (prior.info.error) {
      hasPriorVisualTurnInCycle = true;
      break;
    }
    if (prior.parts.some(isRenderablePart)) {
      runOpen = true;
      hasPriorVisualTurnInCycle = true;
      break;
    }
  }

  const turnParts = expandInlineThinkingParts(turn.parts);
  const firstTextIdx = findFirstSubstantiveTextIndex(allTurns, globalIndex, turnParts);
  const error = Boolean(turn.info.error);
  const standaloneFinalReasoning = isCompletedStandaloneReasoningTurn(allTurns, globalIndex);
  // Leading work joins the open run; this turn renders from its first substantive text
  // (or its own reasoning when it is a completed cycle-ending reasoning-only turn).
  const own =
    error || !runOpen || standaloneFinalReasoning
      ? turnParts
      : firstTextIdx < 0
        ? []
        : turnParts.slice(firstTextIdx);
  const ownsRun = !error && !standaloneFinalReasoning && (runOpen ? firstTextIdx >= 0 : turnParts.some(isRenderablePart));

  const carriedWork: MessagePart[] = [];
  const carriedTurnIDs: string[] = [];
  let ownsLiveTail = false;
  if (ownsRun) {
    let i = globalIndex + 1;
    for (; i < allTurns.length && allTurns[i].info.role === "assistant"; i++) {
      const next = allTurns[i];
      if (next.info.error || isCompletedStandaloneReasoningTurn(allTurns, i)) break;
      const nextParts = expandInlineThinkingParts(next.parts);
      const nextTextIdx = findFirstSubstantiveTextIndex(allTurns, i, nextParts);
      const lead = (nextTextIdx < 0 ? nextParts : nextParts.slice(0, nextTextIdx)).filter(
        isRenderableAssistantPart
      );
      if (lead.length > 0) {
        carriedWork.push(...lead);
        carriedTurnIDs.push(next.info.id);
      }
      if (nextTextIdx >= 0) break;
    }
    const lastCarriedAssistant = allTurns[i - 1];
    const onlyTrailingSteerUsers =
      i < allTurns.length &&
      !lastCarriedAssistant?.info.time?.completed &&
      !lastCarriedAssistant?.info.error &&
      allTurns.slice(i).every((t) => t.info.role === "user");
    ownsLiveTail = i === allTurns.length || onlyTrailingSteerUsers;
  }

  const effectiveParts = carriedWork.length > 0 ? [...own, ...carriedWork] : own;
  return {
    effectiveParts,
    carriedTurnIDs,
    isVisuallyEmpty: !error && !effectiveParts.some(isRenderablePart),
    isFirstVisualTurnInCycle: !hasPriorVisualTurnInCycle,
    isCycleEnd,
    ownsLiveTail,
  };
}

// Folded turns have no visual anchor. Find the turn that actually renders their parts.
export function resolveTurnNavigationTarget(turns: MessageTurn[], messageID: string, partID?: string): string {
  const sourceIndex = turns.findIndex((turn) => turn.info.id === messageID);
  const source = turns[sourceIndex];
  if (!source || source.info.role !== "assistant") return messageID;
  const partIDs = new Set(
    partID ? [partID, `${partID}#thinking`] : source.parts.map((part) => part.id)
  );
  const ownParts = resolveMergedTurnParts(turns, sourceIndex).effectiveParts;
  if (source.info.error || ownParts.some((part) => partIDs.has(part.id))) return messageID;
  let cycleStart = sourceIndex;
  while (cycleStart > 0 && turns[cycleStart - 1]?.info.role === "assistant") cycleStart--;
  for (let index = cycleStart; index < turns.length && turns[index].info.role === "assistant"; index++) {
    if (index === sourceIndex) continue;
    const merged = resolveMergedTurnParts(turns, index);
    if (merged.effectiveParts.some((part) => partIDs.has(part.id))) return turns[index].info.id;
  }
  return messageID;
}

/**
 * Returns true when the latest assistant cycle ends with an active work group
 * (no visible text part after the last tool/reasoning part), meaning the inline
 * `<ContextActivityGroupView isLiveTail />` is already serving as the live bottom
 * status bar.
 */
export function hasLiveTailWorkGroup(
  cycleTurns: Array<{ info: MessageInfo; parts: MessagePart[] }>
): boolean {
  for (let i = cycleTurns.length - 1; i >= 0; i--) {
    const turn = cycleTurns[i];
    if (turn.info.role !== "assistant" || turn.info.error) return false;
    for (let p = turn.parts.length - 1; p >= 0; p--) {
      const part = turn.parts[p];
      if (isVisibleTextPart(part) || isVisibleFilePart(part)) return false;
      if (isWorkPart(part)) return true;
    }
  }
  return false;
}

/**
 * Returns true once the latest assistant cycle has already mounted any visible
 * work or text output in the timeline, preventing the bottom waiting placeholder
 * from re-mounting underneath streaming markdown responses.
 */
export function hasLiveTailRenderedOutput(
  cycleTurns: Array<{ info: MessageInfo; parts: MessagePart[] }>
): boolean {
  let runStart = cycleTurns.length;
  while (runStart > 0) {
    const turn = cycleTurns[runStart - 1];
    if (turn.info.role !== "assistant" || turn.info.error) break;
    runStart--;
  }
  for (let i = runStart; i < cycleTurns.length; i++) {
    const parts = cycleTurns[i].parts;
    for (let p = 0; p < parts.length; p++) {
      if (isRenderableAssistantPart(parts[p])) return true;
    }
  }
  return false;
}

/**
 * Resolves the active user->assistant cycle for live status indicators.
 * When a steer prompt is injected mid-turn, a trailing user turn sits at the
 * end of the list while the preceding assistant step is still running; keep
 * tracking that in-flight assistant cycle until its step completes.
 */
export function resolveActiveExecutionCycle(
  list: MessageTurn[]
): { userTurn: MessageTurn; cycleTurns: MessageTurn[] } | null {
  let lastUserIdx = -1;
  for (let i = list.length - 1; i >= 0; i--) {
    if (list[i].info.role === "user") {
      lastUserIdx = i;
      break;
    }
  }
  if (lastUserIdx < 0) return null;

  const trailingTurns = list.slice(lastUserIdx + 1);
  if (trailingTurns.length > 0) {
    return { userTurn: list[lastUserIdx], cycleTurns: trailingTurns };
  }

  let priorIdx = lastUserIdx - 1;
  while (priorIdx >= 0 && list[priorIdx].info.role === "user") {
    priorIdx--;
  }
  if (
    priorIdx >= 0 &&
    list[priorIdx].info.role === "assistant" &&
    !list[priorIdx].info.time?.completed &&
    !list[priorIdx].info.error
  ) {
    let cycleStart = priorIdx;
    while (cycleStart > 0 && list[cycleStart - 1].info.role === "assistant") {
      cycleStart--;
    }
    const anchorUser =
      cycleStart > 0 && list[cycleStart - 1].info.role === "user"
        ? list[cycleStart - 1]
        : list[lastUserIdx];
    return {
      userTurn: anchorUser,
      cycleTurns: list.slice(cycleStart, priorIdx + 1),
    };
  }

  return { userTurn: list[lastUserIdx], cycleTurns: trailingTurns };
}
