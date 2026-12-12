import { createMemo, createSignal, For, Match, onCleanup, onMount, Show, Switch } from "solid-js";
import { Dynamic } from "solid-js/web";
import { ExternalLink, FileText, Play, X } from "lucide-solid";
import { t } from "../../i18n";
import {
  closeImagePreview, imageViewer, isLoopbackMediaURL, openImagePreview,
  openStagedMediaExternally, resolveMediaPlaybackURL, sessionAIConfig, sessionRuntimeForID, workspace,
} from "../../store/workspace";
import { classifyAttachmentKind, type ImageItem } from "./composer-hooks";

function PlaybackDialog(props: {
  item: ImageItem;
  kind: "audio" | "video";
  src: string;
  onClose: () => void;
}) {
  let dialog!: HTMLDialogElement;
  let player: HTMLMediaElement | undefined;
  const [failed, setFailed] = createSignal(false);

  onMount(() => dialog.showModal());
  onCleanup(() => {
    player?.pause();
    if (dialog.open) dialog.close();
  });

  return (
    <dialog
      ref={dialog}
      aria-label={props.item.filename}
      onCancel={(ev) => { ev.preventDefault(); props.onClose(); }}
      onClick={(ev) => { if (ev.target === dialog) props.onClose(); }}
      class="m-auto max-w-[90vw] overflow-hidden rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] p-0 text-[var(--text-primary)] shadow-xl backdrop:bg-[var(--overlay-backdrop)]"
    >
      <div class="flex items-center justify-between gap-3 border-b border-[var(--border-subtle)] px-3.5 py-2 text-[12px]">
        <span class="truncate font-mono">{props.item.filename}</span>
        <button type="button" aria-label={t("common.close")} onClick={props.onClose}
          class="shrink-0 cursor-pointer rounded-md p-1 hover:bg-[var(--bg-hover)]"><X size={15} /></button>
      </div>
      <Show when={!failed()} fallback={
        <div class="flex max-w-sm flex-col items-center gap-3 p-5 text-center text-[12px]">
          <span role="alert">{props.kind === "audio" ? t("timeline.audioPlaybackFailed") : t("timeline.videoPlaybackFailed")}</span>
          <Show when={props.item.dataUrl.startsWith("/api/hoxi/file/content?")}>
            <button type="button" onClick={() => openStagedMediaExternally(props.item.dataUrl, "open")}
              class="inline-flex cursor-pointer items-center gap-1.5 text-[var(--accent-text)] hover:underline">
              <ExternalLink size={13} />{t("inspector.files.openInDefaultApp")}
            </button>
          </Show>
        </div>
      }>
        <Dynamic component={props.kind} ref={(el: HTMLMediaElement) => { player = el; }}
          crossOrigin={isLoopbackMediaURL(props.src) ? "anonymous" : undefined}
          src={props.src} controls autoplay playsinline onError={() => setFailed(true)}
          class={props.kind === "audio" ? "m-3 block max-w-[80vw]" : "block max-h-[80vh] max-w-[88vw] bg-black object-contain"} />
      </Show>
    </dialog>
  );
}

export function ComposerFileChips(props: { items: ImageItem[]; onRemove: (id: string) => void }) {
  const [playingID, setPlayingID] = createSignal<string | null>(null);
  const videoNotice = createMemo(() => {
    const videos = props.items.filter((item) => (item.kind || classifyAttachmentKind(item.filename, item.mime)) === "video");
    if (!videos.length) return "";
    const sid = workspace.activeSessionID;
    const model = sessionAIConfig(sid).model || workspace.selectedModel;
    if (!model || model.modelID !== "gpt-6.3-astra") return "";
    const info = workspace.providers.find((p) => p.id === model.providerID)?.models?.[model.modelID];
    if (sessionRuntimeForID(sid) !== "native" || !info?.nativeTools?.videoRead) return t("timeline.videoReadUnavailable");
    return videos.reduce((n, item) => n + (item.size || 0), 0) > 20 * 1024 * 1024
      ? t("timeline.videoReadLimit") : t("timeline.videoReadNotice");
  });
  const nameClass = "max-w-[130px] truncate font-mono text-[var(--text-secondary)]";
  return (
    <>
    <Show when={videoNotice()}>
      <span role="note" class="basis-full text-[11px] text-[var(--text-secondary)]">{videoNotice()}</span>
    </Show>
    <For each={props.items}>{(item) => {
      const kind = createMemo(() => classifyAttachmentKind(item.filename, item.mime) ?? item.kind);
      const src = createMemo(() => {
        const raw = item.previewUrl || item.dataUrl;
        return kind() === "image" ? raw : resolveMediaPlaybackURL(raw);
      });
      const label = () => t("timeline.previewAttachment", { name: item.filename });
      let ownedImage: ReturnType<typeof imageViewer> = null;

      // Removing an attachment or replacing the draft must also dismiss its preview,
      // but must never close an image opened later by a different surface.
      onCleanup(() => {
        if (ownedImage && ownedImage === imageViewer()) closeImagePreview();
        if (playingID() === item.id) setPlayingID(null);
      });

      return (
        <div class="flex items-center gap-1.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] py-1 pl-1.5 pr-2 text-[11px]">
          <Show when={kind() === "image" || kind() === "audio" || kind() === "video"} fallback={
            <>
              <span class={`inline-flex h-6 items-center gap-1 rounded bg-[var(--bg-inset)] px-1.5 font-mono font-semibold ${kind() === "pdf" ? "text-rose-500" : kind() === "spreadsheet" ? "text-emerald-500" : "text-[var(--accent-primary)]"}`}>
                <FileText size={12} />{kind() === "pdf" ? "PDF" : (item.filename.split(".").pop() || "TXT").toUpperCase().slice(0, 4)}
              </span>
              <span class={nameClass}>{item.filename}</span>
            </>
          }>
            <button type="button" title={label()} aria-label={label()}
              class="inline-flex min-w-0 cursor-pointer items-center gap-1.5 rounded hover:bg-[var(--bg-hover)] hover:underline"
              onClick={(ev) => {
                ev.currentTarget.focus();
                if (kind() === "image") {
                  openImagePreview({ src: src(), alt: item.filename, filename: item.filename });
                  ownedImage = imageViewer();
                } else setPlayingID(item.id);
              }}>
              <Switch fallback={<Play size={16} class="text-amber-500" />}>
                <Match when={kind() === "image"}>
                  <img src={src()} alt="" class="h-8 w-8 rounded object-cover" />
                </Match>
                <Match when={kind() === "video"}>
                  <span class="relative block h-8 w-12 shrink-0 overflow-hidden rounded bg-black">
                    <video crossOrigin={isLoopbackMediaURL(src()) ? "anonymous" : undefined} src={src()}
                      muted playsinline preload="metadata" class="pointer-events-none h-full w-full object-cover" />
                    <span class="absolute inset-0 grid place-items-center bg-black/35"><Play size={12} class="fill-white text-white" /></span>
                  </span>
                </Match>
              </Switch>
              <span class={nameClass}>{item.filename}</span>
            </button>
          </Show>
          <button type="button" aria-label={t("timeline.removeAttachment", { name: item.filename })}
            onClick={() => props.onRemove(item.id)} class="cursor-pointer text-[var(--text-muted)] hover:text-[var(--danger-text)]">
            <X size={11} />
          </button>
          <Show when={playingID() === item.id}>
            <PlaybackDialog item={item} kind={kind() === "audio" ? "audio" : "video"} src={src()} onClose={() => setPlayingID(null)} />
          </Show>
        </div>
      );
    }}</For>
    </>
  );
}
