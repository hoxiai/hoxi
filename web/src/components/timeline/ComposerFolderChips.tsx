// web/src/components/timeline/ComposerFolderChips.tsx
// Interactive chips for dropped folder references above the Composer textarea,
// displaying live workspace scope, bounded file count, and a one-click action
// to add external folders to the active multi-folder workspace.
import { createMemo, For, Show } from "solid-js";
import { Folder, FolderPlus, LoaderCircle, X } from "lucide-solid";
import { t } from "../../i18n";
import { resolveEffectiveFolderScope, type DroppedFolderItem } from "./composer-folders";

export function ComposerFolderChips(props: {
  folders: DroppedFolderItem[];
  activeDirectory?: string;
  onRemove: (id: string) => void;
  onAddToWorkspace?: (folder: DroppedFolderItem) => void;
  isAdding?: (folderPath: string) => boolean;
}) {
  return (
    <For each={props.folders}>
      {(folder) => {
        const scope = createMemo(() =>
          resolveEffectiveFolderScope(folder, props.activeDirectory)
        );
        const isOutside = () => scope() === "outside";
        const isAdding = () => Boolean(props.isAdding?.(folder.path));
        const fileCountLabel = createMemo(() => {
          if (typeof folder.fileCount !== "number") return "";
          return folder.truncated
            ? t("timeline.folderChipFileCountMore", { count: folder.fileCount })
            : t("timeline.folderChipFileCount", { count: folder.fileCount });
        });

        return (
          <div
            data-composer-folder-chip={folder.id}
            data-folder-scope={scope()}
            title={folder.path}
            class={`inline-flex max-w-full items-center gap-1.5 rounded-lg border px-2 py-1 text-[11px] transition-colors ${
              isOutside()
                ? "border-amber-500/35 bg-amber-500/8 text-[var(--text-primary)]"
                : "border-[var(--border-subtle)] bg-[var(--bg-panel)] text-[var(--text-primary)]"
            }`}
          >
            <Folder
              size={12}
              class={`shrink-0 ${
                isOutside() ? "text-amber-500" : "text-[var(--accent-primary)]"
              }`}
            />
            <span class="max-w-[190px] truncate font-mono font-medium">
              {folder.displayPath}
            </span>
            <Show when={fileCountLabel()}>
              <span class="shrink-0 text-[10.5px] text-[var(--text-muted)]">
                · {fileCountLabel()}
              </span>
            </Show>
            <Show
              when={isOutside()}
              fallback={
                <Show when={scope() === "workspace"}>
                  <span class="shrink-0 rounded bg-[var(--bg-inset)] px-1 py-0.5 text-[10px] font-medium text-[var(--text-muted)]">
                    {t("timeline.folderChipAddedToWorkspace")}
                  </span>
                </Show>
              }
            >
              <span class="shrink-0 rounded bg-amber-500/15 px-1 py-0.5 text-[10px] font-medium text-amber-600 dark:text-amber-400">
                {t("timeline.folderChipExternal")}
              </span>
              <Show when={props.onAddToWorkspace}>
                <button
                  type="button"
                  disabled={isAdding()}
                  onClick={() => props.onAddToWorkspace?.(folder)}
                  class="inline-flex shrink-0 cursor-pointer items-center gap-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--text-secondary)] hover:border-[var(--accent-border)] hover:text-[var(--accent-text)] disabled:cursor-default disabled:opacity-60"
                >
                  <Show
                    when={!isAdding()}
                    fallback={<LoaderCircle size={10} class="animate-spin" />}
                  >
                    <FolderPlus size={10} />
                  </Show>
                  <span>
                    {isAdding()
                      ? t("timeline.folderChipAddingToWorkspace")
                      : t("timeline.folderChipAddToWorkspace")}
                  </span>
                </button>
              </Show>
            </Show>
            <button
              type="button"
              aria-label={t("timeline.folderChipRemove", { name: folder.name })}
              onClick={() => props.onRemove(folder.id)}
              class="shrink-0 cursor-pointer text-[var(--text-muted)] hover:text-[var(--danger-text)]"
            >
              <X size={11} />
            </button>
          </div>
        );
      }}
    </For>
  );
}

/**
 * Compact read-only folder chips rendered inside sent user timeline bubbles and
 * queued prompt cards so serialized `Referenced folders:` headers stay visually
 * clean and localized without leaking raw English boilerplate into chat turns.
 */
export function UserFolderReferenceChips(props: {
  folders: DroppedFolderItem[];
  activeDirectory?: string;
}) {
  return (
    <Show when={props.folders.length > 0}>
      <div class="mb-1.5 flex flex-wrap items-center gap-1.5" data-user-folder-chips="">
        <For each={props.folders}>
          {(folder) => {
            const scope = createMemo(() =>
              resolveEffectiveFolderScope(folder, props.activeDirectory)
            );
            const isOutside = () => scope() === "outside";
            return (
              <span
                data-user-folder-chip={folder.displayPath}
                data-folder-scope={scope()}
                title={folder.path}
                class={`inline-flex max-w-full items-center gap-1.5 rounded-lg border px-2 py-0.5 text-[11px] ${
                  isOutside()
                    ? "border-amber-500/35 bg-amber-500/8 text-[var(--text-primary)]"
                    : "border-[var(--border-subtle)] bg-[var(--bg-panel)]/85 text-[var(--text-primary)]"
                }`}
              >
                <Folder
                  size={11}
                  class={`shrink-0 ${
                    isOutside() ? "text-amber-500" : "text-[var(--accent-primary)]"
                  }`}
                />
                <span class="max-w-[240px] truncate font-mono font-medium selectable-text">
                  {folder.displayPath}
                </span>
                <Show when={isOutside()}>
                  <span class="shrink-0 rounded bg-amber-500/15 px-1 py-0.5 text-[10px] font-medium text-amber-600 dark:text-amber-400">
                    {t("timeline.folderChipExternal")}
                  </span>
                </Show>
              </span>
            );
          }}
        </For>
      </div>
    </Show>
  );
}
