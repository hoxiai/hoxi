// web/src/components/timeline/selection-attachments.ts
// Extracts conversation attachments (file parts, promoted media tool outputs,
// and gallery images) intersecting a user's DOM selection inside MessageStream.
import type { MessagePart } from "../../services/sse-types";
import type { MessageClipboardAttachment, MessageTurn } from "../../store/workspace";
import { resolvePromotedMediaParts } from "./context-activity-turns";

function collectAttachmentPartsMap(
  turns: readonly MessageTurn[]
): Map<string, Extract<MessagePart, { type: "file" }>> {
  const map = new Map<string, Extract<MessagePart, { type: "file" }>>();
  for (const turn of turns) {
    for (const part of turn.parts) {
      if (part.type === "file" && part.url?.trim()) {
        map.set(part.id, part);
      } else if (part.type === "tool") {
        for (const mediaPart of resolvePromotedMediaParts(part)) {
          if (mediaPart.url?.trim()) {
            map.set(mediaPart.id, mediaPart);
          }
        }
      }
    }
  }
  return map;
}

export function extractSelectedAttachmentsFromDOM(
  range: Range,
  root: HTMLElement,
  turns: readonly MessageTurn[],
  defaults?: { sourceSessionID?: string; sourceDirectory?: string }
): MessageClipboardAttachment[] {
  const nodes = root.querySelectorAll<HTMLElement>(
    "[data-part-id], [data-hoxi-attachment-url]"
  );
  if (nodes.length === 0) return [];

  let partsByID: Map<string, Extract<MessagePart, { type: "file" }>> | null = null;
  const out: MessageClipboardAttachment[] = [];
  const seen = new Set<string>();

  for (const el of nodes) {
    let intersects = false;
    try {
      intersects = range.intersectsNode(el);
    } catch {
      intersects = false;
    }
    if (!intersects) continue;

    const partID = el.getAttribute("data-part-id");
    if (partID) {
      if (!partsByID) partsByID = collectAttachmentPartsMap(turns);
      const part = partsByID.get(partID);
      if (part && part.url?.trim() && !seen.has(part.url.trim())) {
        const url = part.url.trim();
        seen.add(url);
        out.push({
          url,
          filename: part.filename || "attachment",
          mime: part.mime || "application/octet-stream",
          sourceSessionID: part.sessionID || defaults?.sourceSessionID,
          sourceDirectory: defaults?.sourceDirectory,
        });
        continue;
      }
    }

    const explicitURL = (el.getAttribute("data-hoxi-attachment-url") || "").trim();
    if (explicitURL && !seen.has(explicitURL)) {
      seen.add(explicitURL);
      out.push({
        url: explicitURL,
        filename: el.getAttribute("data-hoxi-attachment-name") || "attachment",
        mime: el.getAttribute("data-hoxi-attachment-mime") || "application/octet-stream",
        sourceSessionID: defaults?.sourceSessionID,
        sourceDirectory: defaults?.sourceDirectory,
      });
    }
  }

  return out;
}
