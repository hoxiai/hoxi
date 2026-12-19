import { render } from "solid-js/web";
import { reconcile, unwrap } from "solid-js/store";
import "../styles.css";
import { ComposerAttachmentChips } from "../components/timeline/composer-attachment-chips";
import {
  createFolderReferences,
  createImageAttachments,
} from "../components/timeline/composer-hooks";
import { t } from "../i18n";
import { hoxiAPI } from "../services/api";
import { setWorkspace, workspace } from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";

async function until(check: () => boolean, message: string) {
  const start = performance.now();
  while (!check()) {
    if (performance.now() - start > 3000) throw new Error(message);
    await new Promise((resolve) => setTimeout(resolve, 10));
  }
}

export async function runBrowserTest(): Promise<string[]> {
  const saved = structuredClone(unwrap(workspace));
  const host = document.createElement("div");
  document.body.append(host);
  const w = window as unknown as {
    wails?: { flags?: { enableWailsDragAndDrop?: boolean } };
    runtime?: {
      OnFileDrop?: (cb: (x: number, y: number, paths: string[]) => void, useDropTarget?: boolean) => void;
      OnFileDropOff?: () => void;
    };
  };
  const prevWails = w.wails;
  const prevRuntime = w.runtime;
  const origInspect = hoxiAPI.inspectDroppedPaths;
  const origUpdateWs = hoxiAPI.updateWorkspace;
  const origListSessions = hoxiAPI.listSessions;
  const origListWorkspaces = hoxiAPI.listWorkspaces;
  const origStatus = hoxiAPI.getWorktreeStatus;

  const dropCbBox: { fn: ((x: number, y: number, paths: string[]) => void) | null } = { fn: null };
  let updatedFolders: string[] = [];

  setWorkspace({
    rootDir: "/repo/primary",
    activeSessionID: "ses_folder_browser",
    savedWorkspaces: [
      {
        id: "ws_1",
        name: "primary",
        color: "#3b82f6",
        createdAt: "2026-01-01T00:00:00Z",
        updatedAt: "2026-01-01T00:00:00Z",
        folders: [{ id: "f1", path: "/repo/primary", isPrimary: true, position: 0 }],
      },
    ],
  });

  w.wails = { flags: { enableWailsDragAndDrop: true } };
  w.runtime = {
    OnFileDrop(cb) {
      dropCbBox.fn = cb;
    },
    OnFileDropOff() {
      dropCbBox.fn = null;
    },
  };

  hoxiAPI.inspectDroppedPaths = async () => ({
    items: [
      {
        path: "/repo/primary/web/src",
        name: "src",
        kind: "directory",
        scope: "inside",
        relativePath: "web/src",
        fileCount: 18,
      },
      {
        path: "/Users/alice/Desktop/spec-docs",
        name: "spec-docs",
        kind: "directory",
        scope: "outside",
        fileCount: 5,
      },
      {
        path: "/Users/alice/.ssh",
        name: ".ssh",
        kind: "directory",
        blocked: true,
        blockReason: "sensitive",
      },
    ],
  });
  hoxiAPI.updateWorkspace = async (_id, input) => {
    updatedFolders = input.folders.map((f) => f.path);
    return {
      id: "ws_1",
      name: input.name || "primary",
      color: input.color || "#3b82f6",
      createdAt: "2026-01-01T00:00:00Z",
      updatedAt: "2026-01-02T00:00:00Z",
      folders: input.folders.map((f, idx) => ({
        id: `f_${idx}`,
        path: f.path,
        isPrimary: Boolean(f.isPrimary),
        position: idx,
      })),
    };
  };
  hoxiAPI.listWorkspaces = async () => ({ workspaces: workspace.savedWorkspaces });
  hoxiAPI.listSessions = async () => [];
  hoxiAPI.getWorktreeStatus = async () => ({
    sessionID: "ses_folder_browser",
    directory: "/repo/primary",
    branch: "main",
    isolated: false,
    dirty: false,
    ahead: 0,
    behind: 0,
    changedFiles: 0,
    stagedFiles: 0,
    untrackedFiles: 0,
    uncommittedLines: 0,
    additions: 0,
    deletions: 0,
    canCommit: false,
    canPush: false,
  });

  let boxEl: HTMLDivElement | undefined;
  const folderRefs = createFolderReferences(
    () => workspace.activeSessionID,
    () => workspace.rootDir,
    { onNotice: (m) => imgAttach.setNotice(m) }
  );
  const imgAttach = createImageAttachments(
    () => workspace.activeSessionID,
    () => workspace.rootDir,
    { folderRefs }
  );

  const dispose = render(
    () => (
      <div
        ref={(el) => {
          boxEl = el;
        }}
        class="chat-composer-glass p-3"
      >
        <ComposerAttachmentChips
          images={imgAttach.images()}
          folders={folderRefs.folders()}
          activeDirectory={workspace.rootDir}
          onRemoveFolder={folderRefs.removeFolder}
          onAddFolderToWorkspace={(f) => void folderRefs.addFolderToActiveWorkspace(f)}
          isAddingFolder={folderRefs.isAddingFolder}
          pastes={[]}
          notice={imgAttach.notice()}
          onDismissNotice={() => imgAttach.clearNotice()}
          onRemoveImage={imgAttach.removeImage}
          onRemovePaste={() => {}}
        />
      </div>
    ),
    host
  );

  const unbind = imgAttach.bindDesktopFileDrop(() => boxEl ?? null, () => true);

  try {
    // 1. Verify CSS custom property marks .chat-composer-glass as a Wails drop target.
    const dropProp = window.getComputedStyle(boxEl!).getPropertyValue("--wails-drop-target").trim();
    assertEqual(dropProp, "drop", "Composer glass must expose --wails-drop-target: drop");

    // 2. Simulate Wails OnFileDrop delivering inside, outside, and sensitive paths.
    const rect = boxEl!.getBoundingClientRect();
    dropCbBox.fn?.(rect.left + 8, rect.top + 8, [
      "/repo/primary/web/src",
      "/Users/alice/Desktop/spec-docs",
      "/Users/alice/.ssh",
    ]);

    await until(
      () => host.querySelectorAll("[data-composer-folder-chip]").length === 2,
      "Expected two non-blocked folder chips to render"
    );

    const chips = Array.from(host.querySelectorAll<HTMLElement>("[data-composer-folder-chip]"));
    assertEqual(chips[0].getAttribute("data-folder-scope"), "inside");
    assertEqual(chips[1].getAttribute("data-folder-scope"), "outside");
    assertTrue(
      host.textContent?.includes(".ssh") === true,
      "Sensitive folder drop should display blocked notice"
    );

    // 3. Click "Add to workspace" on the external folder chip -> scope flips live to "workspace".
    const addBtn = Array.from(chips[1].querySelectorAll("button")).find((b) =>
      b.textContent?.includes(t("timeline.folderChipAddToWorkspace"))
    );
    assertTrue(Boolean(addBtn), "External folder chip must expose Add to workspace button");
    addBtn!.click();

    await until(
      () => chips[1].getAttribute("data-folder-scope") === "workspace",
      "External folder chip should transition to workspace scope after adding"
    );
    assertTrue(
      updatedFolders.includes("/Users/alice/Desktop/spec-docs"),
      "updateWorkspace should receive the added external folder path"
    );

    // 4. Remove the first folder chip via its close button.
    const removeBtn = chips[0].querySelector<HTMLButtonElement>(
      `button[aria-label="${CSS.escape(t("timeline.folderChipRemove", { name: "src" }))}"]`
    );
    assertTrue(Boolean(removeBtn), "Folder chip must have remove button");
    removeBtn!.click();
    await until(
      () => host.querySelectorAll("[data-composer-folder-chip]").length === 1,
      "Removing folder chip should drop it from the shelf"
    );

    return [
      "Composer glass exposes --wails-drop-target: drop and renders inside/outside folder chips while blocking .ssh",
      "One-click Add to workspace updates saved workspace folders and flips the chip scope live",
      "Folder chip removal updates the composer shelf cleanly",
    ];
  } finally {
    unbind();
    dispose();
    host.remove();
    w.wails = prevWails;
    w.runtime = prevRuntime;
    hoxiAPI.inspectDroppedPaths = origInspect;
    hoxiAPI.updateWorkspace = origUpdateWs;
    hoxiAPI.listSessions = origListSessions;
    hoxiAPI.listWorkspaces = origListWorkspaces;
    hoxiAPI.getWorktreeStatus = origStatus;
    setWorkspace(reconcile(saved));
  }
}
