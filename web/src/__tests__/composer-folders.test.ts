import { createRoot, createSignal } from "solid-js";
import { reconcile, unwrap } from "solid-js/store";
import {
  createFolderReferences,
  createImageAttachments,
  createPasteCollapse,
  createSessionDraftSync,
  HOXI_FOLDER_DRAG_MIME,
  isAcceptedComposerDrag,
  MAX_ATTACHMENTS,
  MAX_DROPPED_FOLDERS,
  parseFolderReferencesFromPrompt,
  readDroppedWebDirectory,
  resolveEffectiveFolderScope,
  serializeFolderReferences,
} from "../components/timeline/composer-hooks";
import type {
  WebkitFileSystemDirectoryEntry,
  WebkitFileSystemEntry,
} from "../components/timeline/composer-drop";
import { hoxiAPI } from "../services/api";
import {
  isDesktopFileDropAvailable,
  onDesktopFileDrop,
} from "../services/desktop-events";
import {
  beginComposerDraftEdit,
  bindComposerQueuedEditBridge,
  editQueuedPrompt,
  enqueueSessionPrompt,
  extractLocalFallbackTitle,
  forgetPromptQueueState,
  setWorkspace,
  workspace,
} from "../store/workspace";
import { assertEqual, describe, it } from "./test-harness";

function makeFakeDirEntry(
  name: string,
  children: WebkitFileSystemEntry[]
): WebkitFileSystemDirectoryEntry {
  return {
    isFile: false,
    isDirectory: true,
    name,
    createReader() {
      let sent = false;
      return {
        readEntries(ok) {
          if (!sent) {
            sent = true;
            ok(children);
          } else {
            ok([]);
          }
        },
      };
    },
  };
}

function makeFakeFileEntry(name: string, type = "text/plain", content = "hi"): WebkitFileSystemEntry {
  const file = new File([content], name, { type });
  return {
    isFile: true,
    isDirectory: false,
    name,
    file(ok: (f: File) => void) {
      ok(file);
    },
  } as WebkitFileSystemEntry;
}

describe("desktop file drop service bridge", () => {
  it("coordinates shared Wails OnFileDrop subscriptions and cleans up once", () => {
    const prevWindow = (globalThis as Record<string, unknown>).window;
    const cbBox: { fn: ((x: number, y: number, paths: string[]) => void) | null } = { fn: null };
    let onCalls = 0;
    let offCalls = 0;
    try {
      (globalThis as Record<string, unknown>).window = {
        wails: { flags: { enableWailsDragAndDrop: true } },
        runtime: {
          OnFileDrop(cb: (x: number, y: number, paths: string[]) => void) {
            onCalls++;
            cbBox.fn = cb;
          },
          OnFileDropOff() {
            offCalls++;
            cbBox.fn = null;
          },
        },
      };

      assertEqual(isDesktopFileDropAvailable(), true);
      const gotA: string[][] = [];
      const gotB: string[][] = [];
      const offA = onDesktopFileDrop((p) => gotA.push(p.paths));
      const offB = onDesktopFileDrop((p) => gotB.push(p.paths));
      assertEqual(onCalls, 1);

      cbBox.fn?.(10, 20, [" /repo/src ", "", "/tmp/ext"]);
      assertEqual(gotA.length, 1);
      assertEqual(gotB.length, 1);
      assertEqual(gotA[0].join(","), "/repo/src,/tmp/ext");

      offA();
      assertEqual(offCalls, 0);
      offB();
      assertEqual(offCalls, 1);
    } finally {
      if (prevWindow === undefined) {
        delete (globalThis as Record<string, unknown>).window;
      } else {
        (globalThis as Record<string, unknown>).window = prevWindow;
      }
    }
  });
});

describe("composer folder references and drop coordination", () => {
  it("tracks inside/outside scope reactively and serializes clean prompt references", () => {
    const saved = structuredClone(unwrap(workspace));
    try {
      setWorkspace({
        rootDir: "/repo/primary",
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

      const notices: Array<string | null> = [];
      const refs = createFolderReferences(
        () => "ses_1",
        () => workspace.rootDir,
        { onNotice: (m) => notices.push(m) }
      );

      refs.addInspectionItems([
        {
          path: "/repo/primary/web/src",
          name: "src",
          kind: "directory",
          scope: "inside",
          relativePath: "web/src",
          fileCount: 12,
        },
        {
          path: "/Users/alice/Desktop/design specs",
          name: "design specs",
          kind: "directory",
          scope: "outside",
          fileCount: 4,
        },
        {
          path: "/Users/alice/.ssh",
          name: ".ssh",
          kind: "directory",
          blocked: true,
          blockReason: "sensitive",
        },
      ]);

      assertEqual(refs.folders().length, 2);
      assertEqual(Boolean(notices[notices.length - 1]?.includes(".ssh")), true);

      // Duplicate path is ignored.
      refs.addInspectionItems([
        {
          path: "/repo/primary/web/src",
          name: "src",
          kind: "directory",
          scope: "inside",
          relativePath: "web/src",
          fileCount: 12,
        },
      ]);
      assertEqual(refs.folders().length, 2);

      // Before adding external folder to workspace.
      const before = serializeFolderReferences(refs.folders(), "review these", workspace.rootDir);
      assertEqual(before.includes("- `web/src/` (workspace folder)"), true);
      assertEqual(
        before.includes("- `/Users/alice/Desktop/design specs` (external folder outside workspace)"),
        true
      );
      assertEqual(before.endsWith("\n\nreview these"), true);

      // Adding the folder to savedWorkspaces flips live scope immediately.
      setWorkspace("savedWorkspaces", [
        {
          id: "ws_1",
          name: "primary",
          color: "#3b82f6",
          createdAt: "2026-01-01T00:00:00Z",
          updatedAt: "2026-01-01T00:00:00Z",
          folders: [
            { id: "f1", path: "/repo/primary", isPrimary: true, position: 0 },
            { id: "f2", path: "/Users/alice/Desktop/design specs", isPrimary: false, position: 1 },
          ],
        },
      ]);
      assertEqual(resolveEffectiveFolderScope(refs.folders()[1], workspace.rootDir), "workspace");
      const after = serializeFolderReferences(refs.folders(), "review these", workspace.rootDir);
      assertEqual(
        after.includes("- `/Users/alice/Desktop/design specs` (workspace folder)"),
        true
      );
    } finally {
      setWorkspace(reconcile(saved));
    }
  });

  it("enforces MAX_DROPPED_FOLDERS limit with a user-facing notice", () => {
    const notices: Array<string | null> = [];
    const refs = createFolderReferences(
      () => "ses_limit",
      () => "/repo",
      { onNotice: (m) => notices.push(m) }
    );
    const items = Array.from({ length: MAX_DROPPED_FOLDERS + 2 }, (_, idx) => ({
      path: `/repo/dir-${idx}`,
      name: `dir-${idx}`,
      kind: "directory" as const,
      scope: "inside" as const,
      relativePath: `dir-${idx}`,
      fileCount: 1,
    }));
    refs.addInspectionItems(items);
    assertEqual(refs.folders().length, MAX_DROPPED_FOLDERS);
    assertEqual(Boolean(notices.some((n) => n && n.includes(String(MAX_DROPPED_FOLDERS)))), true);
  });

  it("reads dropped HTML5 directories while skipping hidden/build dirs and enforcing limits", async () => {
    const dir = makeFakeDirEntry("assets", [
      makeFakeFileEntry("readme.md", "text/markdown"),
      makeFakeFileEntry(".env", "text/plain"),
      makeFakeDirEntry(".git", [makeFakeFileEntry("HEAD", "text/plain")]),
      makeFakeDirEntry("node_modules", [makeFakeFileEntry("index.js", "text/javascript")]),
      makeFakeDirEntry("sub", [makeFakeFileEntry("notes.txt", "text/plain")]),
    ]);
    const res = await readDroppedWebDirectory(dir);
    assertEqual(res.truncated, false);
    assertEqual(res.files.map((f) => f.name).sort().join(","), "notes.txt,readme.md");
  });

  it("deduplicates desktop native folder drops against simultaneous HTML5 drop events", async () => {
    const saved = structuredClone(unwrap(workspace));
    const prevWindow = (globalThis as Record<string, unknown>).window;
    const origInspect = hoxiAPI.inspectDroppedPaths;
    const origUpload = hoxiAPI.uploadAttachment;
    const prevFileReader = (globalThis as Record<string, unknown>).FileReader;
    const nativeCbBox: { fn: ((x: number, y: number, paths: string[]) => void) | null } = { fn: null };

    try {
      setWorkspace({ rootDir: "/repo/primary" });
      (globalThis as Record<string, unknown>).window = {
        wails: { flags: { enableWailsDragAndDrop: true } },
        runtime: {
          OnFileDrop(cb: (x: number, y: number, paths: string[]) => void) {
            nativeCbBox.fn = cb;
          },
          OnFileDropOff() {
            nativeCbBox.fn = null;
          },
        },
      };
      // Stub FileReader so text file attachment completes synchronously in Node tests.
      (globalThis as Record<string, unknown>).FileReader = class MockFileReader {
        result: string | null = null;
        onload: (() => void) | null = null;
        onerror: (() => void) | null = null;
        readAsDataURL() {
          this.result = "data:text/plain;base64,aGk=";
          this.onload?.();
        }
      };
      (hoxiAPI as unknown as { uploadAttachment: typeof origUpload }).uploadAttachment = async (input) => ({
        id: "att_1",
        filename: input.filename,
        mime: input.mime,
        url: "/api/hoxi/attachments/att_1/content",
        size: 2,
        kind: "text",
      });
      (hoxiAPI as unknown as { inspectDroppedPaths: typeof origInspect }).inspectDroppedPaths = async () => ({
        items: [
          {
            path: "/repo/primary/docs",
            name: "docs",
            kind: "directory",
            scope: "inside",
            relativePath: "docs",
            fileCount: 3,
          },
          {
            path: "/Users/alice/.ssh",
            name: ".ssh",
            inputName: "ssh-alias",
            kind: "directory",
            blocked: true,
            blockReason: "sensitive",
          },
          {
            path: "/repo/primary/notes.md",
            name: "notes.md",
            kind: "file",
            scope: "inside",
            relativePath: "notes.md",
          },
        ],
      });

      const folderRefs = createFolderReferences(
        () => "ses_native_folder_drop",
        () => workspace.rootDir,
        { onNotice: (msg) => attach.setNotice(msg) }
      );
      const attach = createImageAttachments(
        () => "ses_native_folder_drop",
        () => workspace.rootDir,
        { folderRefs }
      );
      const fakeBox = { contains: () => true } as unknown as HTMLElement;
      const unbind = attach.bindDesktopFileDrop(() => fakeBox, () => true);

      // Simulate Windows WebView2 order: HTML5 drop fires first with dummy folder File,
      // renamed symlink File ("ssh-alias"), and valid notes.md, followed by Wails OnFileDrop.
      const dummyDirFile = new File([], "docs", { type: "" });
      const symlinkFile = new File([], "ssh-alias", { type: "" });
      const notesFile = new File(["hello"], "notes.md", { type: "text/markdown" });
      attach.handleDrop({
        preventDefault() {},
        dataTransfer: {
          items: [],
          files: [dummyDirFile, symlinkFile, notesFile],
        },
      } as unknown as DragEvent);

      nativeCbBox.fn?.(20, 30, ["/repo/primary/docs", "/repo/primary/ssh-alias", "/repo/primary/notes.md"]);
      await new Promise((r) => setTimeout(r, 20));

      assertEqual(folderRefs.folders().length, 1);
      assertEqual(folderRefs.folders()[0].displayPath, "docs/");
      assertEqual(attach.images().length, 1);
      assertEqual(attach.images()[0].filename, "notes.md");
      // Blocked notice for .ssh must survive alongside valid file attachment in the same drop.
      assertEqual(Boolean(attach.notice()?.includes(".ssh")), true);

      unbind();
    } finally {
      (hoxiAPI as unknown as { inspectDroppedPaths: typeof origInspect }).inspectDroppedPaths = origInspect;
      (hoxiAPI as unknown as { uploadAttachment: typeof origUpload }).uploadAttachment = origUpload;
      if (prevFileReader === undefined) {
        delete (globalThis as Record<string, unknown>).FileReader;
      } else {
        (globalThis as Record<string, unknown>).FileReader = prevFileReader;
      }
      if (prevWindow === undefined) {
        delete (globalThis as Record<string, unknown>).window;
      } else {
        (globalThis as Record<string, unknown>).window = prevWindow;
      }
      setWorkspace(reconcile(saved));
    }
  });

  it("handles browser-mode directory drop via webkitGetAsEntry with truncation notice", async () => {
    const prevFileReader = (globalThis as Record<string, unknown>).FileReader;
    const origUpload = hoxiAPI.uploadAttachment;
    try {
      (globalThis as Record<string, unknown>).FileReader = class MockFileReader {
        result: string | null = null;
        onload: (() => void) | null = null;
        onerror: (() => void) | null = null;
        readAsDataURL() {
          this.result = "data:text/plain;base64,aGk=";
          this.onload?.();
        }
      };
      (hoxiAPI as unknown as { uploadAttachment: typeof origUpload }).uploadAttachment = async (input) => ({
        id: `att_${input.filename}`,
        filename: input.filename,
        mime: input.mime,
        url: `/api/hoxi/attachments/${input.filename}/content`,
        size: 2,
        kind: "text",
      });

      const attach = createImageAttachments(() => "ses_web", () => "/repo");
      const files = Array.from({ length: MAX_ATTACHMENTS + 2 }, (_, idx) =>
        makeFakeFileEntry(`doc-${idx}.md`, "text/markdown")
      );
      const dirEntry = makeFakeDirEntry("many-docs", files);

      attach.handleDrop({
        preventDefault() {},
        dataTransfer: {
          items: [
            {
              kind: "file",
              webkitGetAsEntry: () => dirEntry,
              getAsFile: () => null,
            },
          ],
          files: [],
        },
      } as unknown as DragEvent);

      await new Promise((r) => setTimeout(r, 30));
      assertEqual(attach.images().length, MAX_ATTACHMENTS);
      assertEqual(Boolean(attach.notice()?.includes("many-docs")), true);
    } finally {
      (hoxiAPI as unknown as { uploadAttachment: typeof origUpload }).uploadAttachment = origUpload;
      if (prevFileReader === undefined) {
        delete (globalThis as Record<string, unknown>).FileReader;
      } else {
        (globalThis as Record<string, unknown>).FileReader = prevFileReader;
      }
    }
  });

  it("preserves dropped folder chips across session switches and failed send rollback", () => {
    createRoot((dispose) => {
      try {
        const [sid, setSid] = createSignal<string | null>("ses_a");
        const [text, setText] = createSignal("");
        const folderRefs = createFolderReferences(sid, () => "/repo");
        const imgAttach = createImageAttachments(sid, () => "/repo", { folderRefs });
        const pasteCollapse = createPasteCollapse();
        const draftSync = createSessionDraftSync({
          sessionID: sid,
          directory: () => "/repo",
          text,
          setText,
          imgAttach,
          pasteCollapse,
          folderRefs,
          onAfterRestore: () => {},
        });

        folderRefs.addInspectionItems([
          {
            path: "/repo/packages/core",
            name: "core",
            kind: "directory",
            scope: "inside",
            relativePath: "packages/core",
            fileCount: 9,
          },
        ]);
        assertEqual(folderRefs.folders().length, 1);

        // Switching sessions saves ses_a's folder and starts ses_b clean.
        setSid("ses_b");
        draftSync.sync();
        assertEqual(folderRefs.folders().length, 0);

        // Switching back restores ses_a's folder.
        setSid("ses_a");
        draftSync.sync();
        assertEqual(folderRefs.folders().length, 1);
        assertEqual(folderRefs.folders()[0].path, "/repo/packages/core");

        // Simulating failed send restores folder into composer.
        const snapshot = folderRefs.folders();
        folderRefs.clearFolders();
        assertEqual(folderRefs.folders().length, 0);
        draftSync.restoreFailedDraft(
          { text: "check this", images: [], pastes: [], folders: snapshot },
          "ses_a",
          "/repo",
          "send failed"
        );
        assertEqual(folderRefs.folders().length, 1);
        assertEqual(folderRefs.folders()[0].path, "/repo/packages/core");
        draftSync.clearCurrentDraft("ses_a", "/repo");
        draftSync.clearCurrentDraft("ses_b", "/repo");
      } finally {
        dispose();
      }
    });
  });

  it("round-trips Referenced folders blocks and ignores ordinary user Markdown", () => {
    const serialized = serializeFolderReferences(
      [
        {
          id: "f1",
          path: "/repo/primary/web/src",
          displayPath: "web/src/",
          name: "src",
          scope: "inside",
          relativePath: "web/src",
        },
        {
          id: "f2",
          path: "/repo/primary",
          displayPath: ".",
          name: "primary",
          scope: "inside",
          relativePath: ".",
        },
        {
          id: "f3",
          path: "/Users/alice/Desktop/design specs",
          displayPath: "design specs",
          name: "design specs",
          scope: "outside",
        },
      ],
      "Please inspect these folders",
      "/repo/primary"
    );

    const parsed = parseFolderReferencesFromPrompt(serialized, "/repo/primary");
    assertEqual(parsed.hasFolders, true);
    assertEqual(parsed.folders.length, 3);
    assertEqual(parsed.folders[0].displayPath, "web/src/");
    assertEqual(parsed.folders[0].scope, "inside");
    assertEqual(parsed.folders[1].relativePath, ".");
    assertEqual(parsed.folders[1].path, "/repo/primary");
    assertEqual(parsed.folders[2].path, "/Users/alice/Desktop/design specs");
    assertEqual(parsed.folders[2].scope, "outside");
    assertEqual(parsed.bodyText, "Please inspect these folders");

    // Non-matching user prose starting with the same header must not be stripped.
    const ordinary = "Referenced folders:\n- not a hoxi folder line\n\nkeep all text";
    const untouched = parseFolderReferencesFromPrompt(ordinary, "/repo/primary");
    assertEqual(untouched.hasFolders, false);
    assertEqual(untouched.bodyText, ordinary);
  });

  it("keeps the typed mode when switching sessions flushes a queued folder edit", () => {
    const saved = structuredClone(unwrap(workspace));
    const id = "ses_switch_folder_edit";
    createRoot((dispose) => {
      try {
        const [sid, setSid] = createSignal<string | null>(id);
        const [text, setText] = createSignal("");
        setWorkspace({ activeSessionID: id, rootDir: "/repo" });
        setWorkspace("statusBySession", id, { type: "busy" });
        const folderRefs = createFolderReferences(sid, () => "/repo");
        const draft = createSessionDraftSync({
          sessionID: sid, directory: () => "/repo", text, setText, folderRefs,
          imgAttach: createImageAttachments(sid, () => "/repo", { folderRefs }),
          pasteCollapse: createPasteCollapse(), onAfterRestore: () => {},
        });
        const queued = enqueueSessionPrompt(id, "before", { agent: "build" });
        editQueuedPrompt(id, queued.id);
        beginComposerDraftEdit(id, workspace.composerDraftEditBySession[id]!, { text: "", images: [], pastes: [] });
        folderRefs.addInspectionItems([{
          path: "/repo/src", name: "src", kind: "directory", scope: "inside", relativePath: "src",
        }]);
        setText("/plan inspect");
        setSid("ses_other");
        draft.sync();
        const restored = workspace.queuedPromptsBySession[id][0];
        assertEqual(restored.id, queued.id);
        assertEqual(restored.agent, "plan");
        assertEqual(restored.text, "Referenced folders:\n- `src/` (workspace folder)\n\ninspect");
      } finally {
        dispose();
        forgetPromptQueueState([id]);
        setWorkspace(reconcile(saved));
      }
    });
  });

  it("restores folder chips when editing a queued prompt via bindComposerQueuedEditBridge", () => {
    const saved = structuredClone(unwrap(workspace));
    const sid = "ses_qedit_folders";
    try {
      setWorkspace({
        rootDir: "/repo/primary",
        activeSessionID: sid,
      });
      const [text, setText] = createSignal("");
      const [, setCursor] = createSignal(0);
      const folderRefs = createFolderReferences(() => sid, () => workspace.rootDir);
      const imgAttach = createImageAttachments(() => sid, () => workspace.rootDir, { folderRefs });
      const pasteCollapse = createPasteCollapse();
      const bridge = bindComposerQueuedEditBridge({
        sessionID: () => sid,
        getText: text,
        setText,
        setCursorOffset: setCursor,
        getExpandedText: () => folderRefs.serializeIntoPrompt(text()),
        getPromptAttachments: () => imgAttach.toPromptAttachments(),
        getImages: () => imgAttach.images(),
        replaceImages: (items) => imgAttach.replaceImages(items),
        restoreFromAttachments: (atts) => imgAttach.restoreFromAttachments(atts),
        getPastes: () => pasteCollapse.pastes(),
        replacePastes: (items) => pasteCollapse.replacePastes(items),
        getFolders: () => folderRefs.folders(),
        replaceFolders: (items) => folderRefs.replaceFolders(items),
        extractFoldersFromText: (raw, append) => folderRefs.extractFromPromptText(raw, append),
        getSelectedSkill: () => null,
        selectSkill: () => {},
        resetHistoryCursor: () => {},
        focusEnd: () => {},
        onDrain: () => {},
      });

      const queuedText = serializeFolderReferences(
        [
          {
            id: "f_q",
            path: "/repo/primary/packages/api",
            displayPath: "packages/api/",
            name: "api",
            scope: "inside",
            relativePath: "packages/api",
          },
        ],
        "Refactor handlers",
        "/repo/primary"
      );
      const q = enqueueSessionPrompt(sid, queuedText);
      editQueuedPrompt(sid, q.id);
      bridge.syncDraftEdit();

      assertEqual(text(), "Refactor handlers");
      assertEqual(folderRefs.folders().length, 1);
      assertEqual(folderRefs.folders()[0].displayPath, "packages/api/");
      bridge.dispose();
    } finally {
      forgetPromptQueueState([sid]);
      setWorkspace(reconcile(saved));
    }
  });

  it("accepts internal Inspector file-tree folder drags cleanly in browser and desktop modes", () => {
    const folderRefs = createFolderReferences(() => "ses_tree", () => "/repo/primary");
    const attach = createImageAttachments(() => "ses_tree", () => "/repo/primary", { folderRefs });

    const dt = {
      types: [HOXI_FOLDER_DRAG_MIME, "text/plain"],
      getData(mime: string) {
        if (mime === HOXI_FOLDER_DRAG_MIME) {
          return JSON.stringify({
            path: "/repo/primary/internal/gateway",
            relativePath: "internal/gateway",
            name: "gateway",
            baseDir: "/repo/primary",
          });
        }
        return "internal/gateway";
      },
      items: [],
      files: [],
    } as unknown as DataTransfer;

    assertEqual(isAcceptedComposerDrag(dt), true);
    attach.handleDrop({
      preventDefault() {},
      dataTransfer: dt,
    } as unknown as DragEvent);

    assertEqual(folderRefs.folders().length, 1);
    assertEqual(folderRefs.folders()[0].displayPath, "internal/gateway/");
    assertEqual(folderRefs.folders()[0].path, "/repo/primary/internal/gateway");
    assertEqual(attach.images().length, 0);

    // Secondary workspace folder where /api/hoxi/file/list returns an absolute path
    // must keep its leading slash intact and classify as workspace scope.
    const saved = structuredClone(unwrap(workspace));
    try {
      setWorkspace({
        rootDir: "/repo/primary",
        savedWorkspaces: [
          {
            id: "ws_tree",
            name: "primary",
            color: "#3b82f6",
            createdAt: "2026-01-01T00:00:00Z",
            updatedAt: "2026-01-01T00:00:00Z",
            folders: [
              { id: "f1", path: "/repo/primary", isPrimary: true, position: 0 },
              { id: "f2", path: "/repo/secondary", isPrimary: false, position: 1 },
            ],
          },
        ],
      });
      const secDT = {
        types: [HOXI_FOLDER_DRAG_MIME],
        getData(mime: string) {
          if (mime === HOXI_FOLDER_DRAG_MIME) {
            return JSON.stringify({
              path: "/repo/secondary/pkg",
              relativePath: "/repo/secondary/pkg",
              name: "pkg",
              baseDir: "/repo/primary",
            });
          }
          return "";
        },
        items: [],
        files: [],
      } as unknown as DataTransfer;
      attach.handleDrop({ preventDefault() {}, dataTransfer: secDT } as unknown as DragEvent);
      assertEqual(folderRefs.folders().length, 2);
      assertEqual(folderRefs.folders()[1].path, "/repo/secondary/pkg");
      assertEqual(folderRefs.folders()[1].displayPath, "pkg");
      assertEqual(folderRefs.folders()[1].scope, "workspace");
    } finally {
      setWorkspace(reconcile(saved));
    }
  });

  it("derives clean session fallback titles instead of 'Referenced folders:'", () => {
    const withBody = serializeFolderReferences(
      [
        {
          id: "f1",
          path: "/repo/primary/web/src",
          displayPath: "web/src/",
          name: "src",
          scope: "inside",
          relativePath: "web/src",
        },
      ],
      "Refactor drop coordinator"
    );
    assertEqual(extractLocalFallbackTitle(withBody, "en-US"), "Refactor drop coordinator");
    assertEqual(extractLocalFallbackTitle(withBody, "zh-CN").startsWith("Refactor drop"), true);

    const folderOnly = serializeFolderReferences(
      [
        {
          id: "f2",
          path: "/Users/alice/Desktop/design specs",
          displayPath: "design specs",
          name: "design specs",
          scope: "outside",
        },
      ],
      ""
    );
    assertEqual(extractLocalFallbackTitle(folderOnly), "design specs");
  });
});
