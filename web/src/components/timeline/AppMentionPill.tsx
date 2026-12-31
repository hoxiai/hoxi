// web/src/components/timeline/AppMentionPill.tsx
// Compact app-delegation badges and inline @app:<id> pill formatting for
// user message bubbles, queued prompts, and composer chips.
import { createMemo, createSignal, For, Show } from "solid-js";
import { Blocks } from "lucide-solid";
import {
  resolveAppMentionVisual,
  splitTextWithAppMentions,
} from "../../store/workspace";
import { t } from "../../i18n";

export function AppMentionAvatar(props: {
  appId: string;
  name?: string;
  iconUrl?: string;
  iconBg?: string;
  iconGlyph?: string;
  size?: number;
}) {
  const [failedUrl, setFailedUrl] = createSignal<string | null>(null);
  const px = () => props.size ?? 14;
  const showImage = () => Boolean(props.iconUrl && failedUrl() !== props.iconUrl);
  const glyph = () => (props.iconGlyph || props.name || props.appId || "A").trim().slice(0, 1).toUpperCase();

  return (
    <Show
      when={showImage()}
      fallback={
        <Show
          when={props.iconBg}
          fallback={<Blocks size={Math.max(10, px() - 2)} class="shrink-0 text-[var(--accent-primary)]" />}
        >
          <span
            class="inline-flex shrink-0 items-center justify-center rounded-[4px] font-sans font-bold text-white select-none leading-none"
            style={{
              width: `${px()}px`,
              height: `${px()}px`,
              "font-size": `${Math.max(8, Math.round(px() * 0.62))}px`,
              background: props.iconBg,
            }}
          >
            {glyph()}
          </span>
        </Show>
      }
    >
      <img
        src={props.iconUrl}
        alt={props.name || props.appId}
        onError={() => setFailedUrl(props.iconUrl ?? null)}
        class="shrink-0 rounded-[4px] object-cover select-none"
        style={{ width: `${px()}px`, height: `${px()}px` }}
      />
    </Show>
  );
}

export function DelegatedAppBadge(props: {
  appId: string;
  size?: "xs" | "sm";
  class?: string;
}) {
  const visual = createMemo(() => resolveAppMentionVisual(props.appId));
  const displayName = () => visual()?.name?.trim() || props.appId;
  const tooltip = () => {
    const base = t("toolCard.appMeshDelegatedTooltip", {
      name: displayName(),
      id: props.appId,
    });
    const desc = visual()?.description?.trim();
    return desc ? `${base} · ${desc}` : base;
  };
  const sizeClass = () =>
    props.size === "xs"
      ? "gap-1 px-1.5 py-0.5 text-[10.5px] leading-none"
      : "gap-1.5 px-2 py-0.5 text-[11px] leading-tight";
  const toneClass = () => {
    const st = visual()?.status;
    if (st === "error") {
      return "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]";
    }
    if (st === "warn") {
      return "border-amber-500/35 bg-amber-500/10 text-amber-600 dark:text-amber-400";
    }
    return "border-[var(--accent-border)] bg-[var(--bg-panel)]/85 text-[var(--accent-text)]";
  };

  return (
    <span
      data-app-mention-badge={props.appId}
      title={tooltip()}
      class={`inline-flex max-w-full shrink-0 items-center rounded-md border font-medium ${sizeClass()} ${toneClass()} ${props.class ?? ""}`}
    >
      <AppMentionAvatar
        appId={props.appId}
        name={visual()?.name}
        iconUrl={visual()?.iconUrl}
        iconBg={visual()?.iconBg}
        iconGlyph={visual()?.iconGlyph}
        size={props.size === "xs" ? 12 : 14}
      />
      <span class="truncate">
        {t("toolCard.appMeshDelegatedBadge", { name: displayName() })}
      </span>
    </span>
  );
}

export function AppMentionInlineText(props: { text: string }) {
  const segments = createMemo(() => splitTextWithAppMentions(props.text));

  return (
    <For each={segments()}>
      {(seg) => (
        <Show when={seg.type === "app" && seg.appId} fallback={seg.text}>
          {(() => {
            const appId = seg.appId!;
            const visual = createMemo(() => resolveAppMentionVisual(appId));
            const title = () => {
              const name = visual()?.name?.trim() || appId;
              const base = t("toolCard.appMeshDelegatedTooltip", { name, id: appId });
              const desc = visual()?.description?.trim();
              return desc ? `${base} · ${desc}` : base;
            };
            const toneClass = () => {
              const st = visual()?.status;
              if (st === "error") {
                return "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]";
              }
              if (st === "warn") {
                return "border-amber-500/35 bg-amber-500/10 text-amber-600 dark:text-amber-400";
              }
              return "border-[var(--accent-border)] bg-[var(--bg-panel)]/90 text-[var(--accent-primary)]";
            };
            return (
              <span
                data-app-mention-pill={appId}
                title={title()}
                class={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 mx-0.5 align-baseline font-mono text-[12px] font-semibold leading-snug ${toneClass()}`}
              >
                <AppMentionAvatar
                  appId={appId}
                  name={visual()?.name}
                  iconUrl={visual()?.iconUrl}
                  iconBg={visual()?.iconBg}
                  iconGlyph={visual()?.iconGlyph}
                  size={13}
                />
                <span>{seg.text}</span>
              </span>
            );
          })()}
        </Show>
      )}
    </For>
  );
}
