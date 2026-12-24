import { createContext, type Accessor } from "solid-js";
import { t } from "../../i18n";
import type { SnapshotFileDiff } from "../../services/sse-types";
import {
  openChangedFileInInspector,
  openDiffInInspector,
  openResultFileInInspector,
  showAttachmentActionFeedback,
  surfaceMode,
} from "../../store/workspace";
import type { SurfaceExtension } from "../layout/surface-extension";

// Read static capabilities at desktop bootstrap. The optional surface imports
// timeline helpers itself, so those helpers cannot import its runtime entry.
let workFilePreview = false;
export function configureFileNavigation(extension: SurfaceExtension) {
  const tabs = extension.inspectorTabs;
  workFilePreview = Boolean(extension.enabled && (extension.preferFilePreview ||
    (tabs && !tabs.primary.includes("diffs") && !tabs.secondary.includes("diffs"))));
}

export function prefersFilePreview(): boolean {
  return workFilePreview && surfaceMode() === "work";
}

// Descendant Markdown images must inherit the passive, exact-path policy
// rather than falling back to a fuzzy chat attachment lookup.
export const ResultFilePreviewContext = createContext<Accessor<boolean>>(() => false);

type ChangedFile = SnapshotFileDiff | string;

export function openTimelineFile(
  file: ChangedFile,
  group: readonly ChangedFile[],
  codeTarget: "session" | "diff" | "file" = "session"
) {
  if (!prefersFilePreview()) {
    if (codeTarget === "file") openChangedFileInInspector(file);
    else openDiffInInspector(file, codeTarget === "session" ? "session" : undefined);
    return;
  }
  if (typeof file !== "string" && file.status === "deleted") {
    showAttachmentActionFeedback(t("inspector.files.deleted"), "error");
    return;
  }
  const paths = group.flatMap((item) =>
    typeof item === "string" ? [item] : item.status === "deleted" ? [] : [item.file]
  );
  if (!openResultFileInInspector(typeof file === "string" ? file : file.file, paths)) {
    showAttachmentActionFeedback(t("inspector.files.unavailable"), "error");
  }
}
