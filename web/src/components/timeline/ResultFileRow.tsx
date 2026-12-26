import { createEffect, createMemo, createSignal, onCleanup, onMount, Show } from "solid-js";
import { Ellipsis, FolderOpen } from "lucide-solid";
import { t } from "../../i18n";
import type { SnapshotFileDiff } from "../../services/sse-types";
import { loadResultFileSummary } from "../../store/markdown-images";
import {
  activeDirectory, attachmentContextMenu, closeAttachmentContextMenu, isAnyPortalMode,
  openAttachmentContextMenu, openExternalFile, resultFileActionPath, resultFilePath,
  showAttachmentActionFeedback, workspace, type ContextEnvelope,
} from "../../store/workspace";
import { FileIcon } from "../icons";
import { baseName, formatByteSize } from "../inspector/file-tree-helpers";

export default function ResultFileRow(props: {
  diff: SnapshotFileDiff;
  compact?: boolean;
  menuOwnerID?: string;
  resultSessionID?: string;
  onSelect: (diff: SnapshotFileDiff) => void;
}) {
  let row!: HTMLDivElement;
  const [visible, setVisible] = createSignal(false);
  const [src, setSrc] = createSignal<string>();
  const [size, setSize] = createSignal<number>();
  const [revealing, setRevealing] = createSignal(false);
  const name = () => baseName(props.diff.file);
  const deleted = () => props.diff.status === "deleted";
  const path = createMemo(() => resultFilePath(props.diff.file, activeDirectory() || ""));
  const relative = () => !/^(?:[~/]|[a-z]:)|(?:^|\/)\.\.(?:\/|$)/i.test(path());
  const open = () => props.onSelect(props.diff);

  // Reuse the visible row's successful, exact file summary. A tool path alone
  // is not evidence that a file is available in this session.
  const target = createMemo(() => {
    const sessionID = props.resultSessionID;
    const directory = activeDirectory();
    const file = path();
    if (!sessionID || sessionID !== workspace.activeSessionID || !directory || props.compact ||
        deleted() || !relative() || !file || !size() || /[\x00-\x1f:]/.test(file) ||
        file.split("/").some((part) => !part || part.startsWith(".")) || isAnyPortalMode()) return;
    return { sessionID, directory, file };
  });
  const reference = () => {
    const current = target();
    if (!current || disposed || isAnyPortalMode()) return;
    const envelope: ContextEnvelope = { version: 1, items: [
      { kind: "quote", title: name(), content: current.file },
    ] };
    window.dispatchEvent(new CustomEvent("hoxi:composer-fill", {
      detail: { contexts: [envelope], appendContexts: true },
    }));
  };
  let disposed = false;
  onCleanup(() => { disposed = true; });
  const reveal = async () => {
    const current = target();
    if (!current || disposed || revealing() || isAnyPortalMode()) return;
    setRevealing(true);
    try {
      await openExternalFile(resultFileActionPath(current.file, current.directory), {
        action: "reveal", directory: current.directory, sessionID: current.sessionID,
      });
    } catch {
      if (!disposed && current === target()) showAttachmentActionFeedback(t("share.revealFailed"), "error");
    } finally {
      if (!disposed) setRevealing(false);
    }
  };

  onMount(() => {
    if (typeof IntersectionObserver === "undefined") return;
    const observer = new IntersectionObserver((entries) => setVisible(entries[entries.length - 1].isIntersecting));
    observer.observe(row);
    onCleanup(() => observer.disconnect());
  });

  createEffect(() => {
    // Visibility changes (including the observer's initial notification)
    // must not dismiss a menu rendered in a separate portal.
    void workspace.activeSessionID;
    void activeDirectory();
    void path();
    void deleted();
    onCleanup(() => {
      if (attachmentContextMenu()?.target.onOpenOriginal === open) closeAttachmentContextMenu();
    });
  });

  createEffect(() => {
    const directory = activeDirectory();
    const sid = workspace.activeSessionID;
    const file = path();
    void props.diff.stamp;
    setSrc(undefined);
    setSize(undefined);
    if (!visible() || !directory || !sid || !file || !relative() || deleted() || isAnyPortalMode()) return;
    const controller = new AbortController();
    const signal = controller.signal;
    onCleanup(() => controller.abort());
    void loadResultFileSummary(file, directory, sid, signal).then((summary) => {
      if (signal.aborted) return;
      setSize(summary.size);
      setSrc(summary.thumbnail);
    }).catch(() => { /* Missing, protected or undecodable: keep the file icon. */ });
  });

  const menu = (event: MouseEvent) => {
    const dir = activeDirectory();
    if (!dir || deleted() || isAnyPortalMode()) return;
    openAttachmentContextMenu(event, {
      kind: "file", src: "", filename: name(), onOpenOriginal: open,
      originalLabel: t("timeline.previewFile"),
      localPath: resultFileActionPath(path(), dir), directory: dir, ownerID: props.menuOwnerID,
    });
  };

  return (
    <div ref={row} onContextMenu={menu}
      class={`flex items-center gap-1 hover:bg-[var(--bg-hover)] ${props.compact ? "rounded-xl px-2" : "px-4"}`}>
      <button type="button" disabled={deleted()} onClick={open}
        title={deleted() ? `${props.diff.file} · ${t("inspector.files.deleted")}` : props.diff.file}
        class="flex min-w-0 flex-1 cursor-pointer items-center gap-3 py-2 text-left disabled:cursor-default">
        <span class={`flex shrink-0 items-center justify-center overflow-hidden rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-inset)] ${props.compact ? "size-7" : "size-10"}`}>
          <Show when={src()} fallback={<FileIcon node={{ path: props.diff.file, type: "file" }} class="size-5" />}>
            <img src={src()} alt="" class="size-full object-contain p-0.5" />
          </Show>
        </span>
        <span class="min-w-0 flex-1">
          <span class="block truncate text-[13px] font-medium text-[var(--text-primary)]" classList={{ "line-through": deleted() }}>{name()}</span>
          <span class="block truncate text-[11px] text-[var(--text-muted)]">
            {deleted() ? t("timeline.deletedResult") : [
              name().match(/\.([a-z0-9]{1,10})$/i)?.[1].toUpperCase(),
              size() !== undefined ? formatByteSize(size()) : "",
              path().slice(0, path().lastIndexOf("/") + 1),
            ].filter(Boolean).join(" · ")}
          </span>
        </span>
      </button>
      <Show when={target()}>
        <button type="button" onClick={reference} title={t("tasks.referenceResultHint")}
          aria-label={t("tasks.referenceResultName", { name: path() })}
          class="shrink-0 cursor-pointer rounded-lg px-2 py-1 text-xs text-[var(--accent-primary)] hover:bg-[var(--accent-surface)]">
          {t("tasks.referenceResult")}
        </button>
        <button type="button" onClick={() => void reveal()} disabled={revealing()}
          aria-label={`${t("inspector.files.revealInFinder")} · ${path()}`} title={t("inspector.files.revealInFinder")}
          class="shrink-0 cursor-pointer rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-inset)] hover:text-[var(--text-primary)] disabled:opacity-50">
          <FolderOpen size={15} />
        </button>
      </Show>
      <Show when={!deleted() && activeDirectory() && !isAnyPortalMode()}>
        <button type="button" aria-haspopup="menu" aria-label={t("timeline.fileActions", { name: name() })}
          onClick={menu} class="shrink-0 rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-inset)] hover:text-[var(--text-primary)] cursor-pointer">
          <Ellipsis size={16} />
        </button>
      </Show>
    </div>
  );
}
