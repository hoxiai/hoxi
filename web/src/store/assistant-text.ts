// web/src/store/assistant-text.ts
// Pure helpers for splitting leading inline `<think>` / `<thinking>` wrappers
// out of assistant `text` parts so UI rendering and background store scanners
// always inspect the exact same visible body text.

export interface InlineThinkingSplit {
  hasLeadingThinking: boolean;
  thinkingText: string;
  visibleText: string;
  isUnclosedThinking: boolean;
}

const LEADING_LT_RE = /^\s*</;
const PARTIAL_OPEN_THINK_RE = /^<(?:t(?:h(?:i(?:n(?:k(?:i(?:n(?:g)?)?)?)?)?)?)?)?$/i;
const OPEN_THINK_TAG_RE = /^<think(?:ing)?>/i;
const CLOSE_THINK_TAG_RE = /<\/think(?:ing)?>/i;
const PARTIAL_CLOSE_THINK_SUFFIX_RE = /<\/(?:t(?:h(?:i(?:n(?:k(?:i(?:n(?:g)?)?)?)?)?)?)?)?$/i;

/**
 * Splits leading `<think>` / `<thinking>` blocks out of an assistant `text`
 * part. Handles closed blocks followed by visible reply text, pure thinking
 * blocks, and unclosed blocks emitted before a tool call or while streaming.
 */
export function splitInlineThinking(rawText?: string | null): InlineThinkingSplit {
  const source = rawText ?? "";
  if (!LEADING_LT_RE.test(source)) {
    return {
      hasLeadingThinking: false,
      thinkingText: "",
      visibleText: source,
      isUnclosedThinking: false,
    };
  }
  const trimmedStart = source.trimStart();
  if (PARTIAL_OPEN_THINK_RE.test(trimmedStart)) {
    return {
      hasLeadingThinking: true,
      thinkingText: "",
      visibleText: "",
      isUnclosedThinking: true,
    };
  }
  if (!OPEN_THINK_TAG_RE.test(trimmedStart)) {
    return {
      hasLeadingThinking: false,
      thinkingText: "",
      visibleText: source,
      isUnclosedThinking: false,
    };
  }

  let cursor = trimmedStart;
  const thinkingChunks: string[] = [];
  let isUnclosedThinking = false;

  while (true) {
    const leading = cursor.trimStart();
    if (leading && PARTIAL_OPEN_THINK_RE.test(leading)) {
      cursor = "";
      isUnclosedThinking = true;
      break;
    }
    const openMatch = leading.match(OPEN_THINK_TAG_RE);
    if (!openMatch) {
      cursor = leading;
      break;
    }
    const afterOpen = leading.slice(openMatch[0].length);
    const closeMatch = CLOSE_THINK_TAG_RE.exec(afterOpen);
    if (!closeMatch || closeMatch.index === undefined) {
      const cleanedTail = afterOpen.replace(PARTIAL_CLOSE_THINK_SUFFIX_RE, "").trim();
      if (cleanedTail) thinkingChunks.push(cleanedTail);
      cursor = "";
      isUnclosedThinking = true;
      break;
    }
    const inner = afterOpen.slice(0, closeMatch.index).trim();
    if (inner) thinkingChunks.push(inner);
    cursor = afterOpen.slice(closeMatch.index + closeMatch[0].length);
  }

  return {
    hasLeadingThinking: true,
    thinkingText: thinkingChunks.join("\n\n"),
    visibleText: cursor.trimStart(),
    isUnclosedThinking,
  };
}

export function extractVisibleAssistantText(rawText?: string | null): string {
  const split = splitInlineThinking(rawText);
  return split.hasLeadingThinking ? split.visibleText : (rawText ?? "");
}
