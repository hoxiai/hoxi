// web/src/components/timeline/ToolMissingMediaCard.tsx
import { createMemo, Show, type JSX } from "solid-js";
import { KeyRound, WandSparkles } from "lucide-solid";
import { t } from "../../i18n";
import type { MessagePart } from "../../services/sse-types";
import {
  dispatchSessionPrompt,
  openProviderModal,
  workspace,
} from "../../store/workspace";

// Registered once before mount. Do not import the surface here: it renders
// the same timeline in its session dock.
let renderMediaFallback: ((sessionID: string, cap: MissingMediaCapability) => JSX.Element) | undefined;
export function registerMediaFallback(render: (sessionID: string, cap: MissingMediaCapability) => JSX.Element) {
  renderMediaFallback = render;
}

type ToolPart = Extract<MessagePart, { type: "tool" }>;
export type MissingMediaCapability = "image" | "video" | "speech" | "music" | "sound";

/**
 * Detects whether a failed media generation tool call failed specifically
 * because neither the active session model nor any configured local provider
 * supports the requested media modality (avoiding false positives on normal
 * network/rate-limit errors).
 */
export function resolveMissingMediaCapability(
  part: ToolPart
): MissingMediaCapability | null {
  if (!part || part.state.status !== "error") return null;
  const metaCap = part.state.metadata?.missingCapability;
  if (metaCap === "image" || metaCap === "video" || metaCap === "speech" || metaCap === "music" || metaCap === "sound") {
    return metaCap;
  }
  const toolLower = (part.tool || "").toLowerCase();
  if (part.state.error?.includes("no matching music generation model") && toolLower === "hoxi_music") return "music";
  if (part.state.error?.includes("no matching sound generation model") && toolLower === "hoxi_sound") return "sound";
  if (
    toolLower !== "hoxi_image" &&
    toolLower !== "hoxi_video" &&
    toolLower !== "hoxi_speech"
  ) {
    return null;
  }
  const errText = String(part.state.error || "").toLowerCase();
  if (
    !errText.includes("neither the active model nor any configured local provider") &&
    !errText.includes("no image generation model is configured") &&
    !errText.includes("no video generation model") &&
    !errText.includes("supports speech synthesis")
  ) {
    return null;
  }
  if (toolLower === "hoxi_video") return "video";
  if (toolLower === "hoxi_speech") return "speech";
  return "image";
}

export default function ToolMissingMediaCard(props: { part: ToolPart }) {
  const missingCap = createMemo(() => resolveMissingMediaCapability(props.part));
  const superseded = createMemo(() => {
    const turns = workspace.messagesBySession[props.part.sessionID] ?? [];
    const idx = turns.findIndex((m) => m.info.id === props.part.messageID);
    if (idx < 0) return false;
    return turns.slice(idx + 1).some((m) => m.info.role === "user");
  });

  const hintText = createMemo(() => {
    const cap = missingCap();
    if (cap === "video") return t("toolCard.missingVideoModelHint");
    if (cap === "speech") return t("toolCard.missingSpeechModelHint");
    if (cap === "music") return t("toolCard.missingMusicModelHint");
    if (cap === "sound") return t("toolCard.missingSoundModelHint");
    return t("toolCard.missingImageModelHint");
  });

  const handleConfigureLocal = (e: MouseEvent) => {
    e.stopPropagation();
    openProviderModal(workspace.providers.length > 0 ? "models" : "providers");
  };

  const handleSvgFallback = (e: MouseEvent) => {
    e.stopPropagation();
    void dispatchSessionPrompt(
      t("toolCard.svgFallbackPrompt"),
      props.part.sessionID
    );
  };

  return (
    <Show when={!superseded() && missingCap() ? missingCap() : null}>
      {(cap) => (
        <div
          class="ml-3 mt-1.5 flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/70 px-3 py-2 text-[12px]"
          onClick={(e) => e.stopPropagation()}
        >
          <span class="text-[var(--text-secondary)]">{hintText()}</span>
          <div class="flex flex-wrap items-center gap-1.5">
            <button
              type="button"
              onClick={handleConfigureLocal}
              class="inline-flex items-center gap-1 rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)] px-2.5 py-1 text-[11px] font-medium text-[var(--accent-primary)] hover:opacity-90 transition-opacity cursor-pointer"
            >
              <KeyRound size={11} />
              <span>{t("toolCard.configureLocalMediaModel")}</span>
            </button>

            {renderMediaFallback?.(props.part.sessionID, cap())}

            <Show when={cap() === "image"}>
              <button
                type="button"
                onClick={handleSvgFallback}
                class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1 text-[11px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
              >
                <WandSparkles size={11} />
                <span>{t("toolCard.continueWithSvgFallback")}</span>
              </button>
            </Show>
          </div>
        </div>
      )}
    </Show>
  );
}
