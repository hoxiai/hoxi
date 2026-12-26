import { createRoot } from "solid-js";
import { createImageAttachments, MAX_ATTACHMENTS } from "../components/timeline/composer-hooks";
import { collectAssistantCycleAttachments } from "../components/timeline/context-activity-turns";
import { hoxiAPI } from "../services/api";
import type { MessagePart } from "../services/sse-types";
import { activeDirectory, setWorkspace, workspace } from "../store/workspace";
import {
  clearMessageClipboard,
  copyAttachmentTextValue,
  copyMessageToClipboard,
  markMessageClipboardBlurredForTest,
  matchMessageClipboardOnPaste,
  peekMessageClipboardForTest,
  recordDomSelectionClipboardCopy,
} from "../store/message-clipboard";
import { assertEqual, assertTrue, describe, it } from "./test-harness";

function makePasteEvent(opts: {
  plainText?: string;
  html?: string;
  files?: File[];
}) {
  let prevented = false;
  const files = opts.files ?? [];
  const ev = {
    preventDefault: () => {
      prevented = true;
    },
    clipboardData: {
      items: files.map((f) => ({ kind: "file", getAsFile: () => f })),
      files,
      getData: (type: string) => {
        if (type === "text/plain") return opts.plainText ?? "";
        if (type === "text/html") return opts.html ?? "";
        return "";
      },
    },
  } as unknown as ClipboardEvent;
  return { ev, isPrevented: () => prevented };
}

async function flushMicrotasks(turns = 6) {
  for (let i = 0; i < turns; i++) {
    await new Promise((r) => setTimeout(r, 0));
  }
}

describe("message clipboard copy and composer paste with attachments", () => {
  it("copies text + image/video/pdf attachments and restores all on paste while letting text paste natively", async () => {
    clearMessageClipboard();
    const origNav = globalThis.navigator;
    let writtenText = "";
    Object.defineProperty(globalThis, "navigator", {
      configurable: true,
      value: {
        clipboard: {
          writeText: async (text: string) => {
            writtenText = text;
          },
        },
      },
    });

    try {
      const ok = await copyMessageToClipboard({
        text: "Please analyze this diagram, video clip, and PDF",
        sourceSessionID: "ses_a",
        sourceDirectory: "/repo-a",
        attachments: [
          {
            url: "/api/hoxi/attachments/att_img_1/content",
            mime: "image/png",
            filename: "diagram.png",
          },
          {
            url: "/api/hoxi/file/content?path=inputs%2Fdemo.mp4&directory=%2Frepo-a&raw=1",
            mime: "video/mp4",
            filename: "demo.mp4",
          },
          {
            url: "/api/hoxi/attachments/att_pdf_1/content",
            mime: "application/pdf",
            filename: "spec.pdf",
          },
        ],
      });
      assertEqual(ok, true);
      assertEqual(writtenText, "Please analyze this diagram, video clip, and PDF");

      createRoot((dispose) => {
        try {
          const attach = createImageAttachments(() => "ses_a", () => "/repo-a");
          const paste = makePasteEvent({ plainText: writtenText });
          // Must return false and NOT preventDefault so native textarea / pasteCollapse inserts the text.
          const handled = attach.handleClipboardPaste(paste.ev);
          assertEqual(handled, false);
          assertEqual(paste.isPrevented(), false);
          assertEqual(attach.images().length, 3);
          assertEqual(attach.images()[0]?.filename, "diagram.png");
          assertEqual(attach.images()[0]?.kind, "image");
          assertEqual(attach.images()[1]?.filename, "demo.mp4");
          assertEqual(attach.images()[1]?.kind, "video");
          assertEqual(attach.images()[2]?.filename, "spec.pdf");
          assertEqual(attach.images()[2]?.kind, "pdf");
        } finally {
          dispose();
        }
      });
    } finally {
      Object.defineProperty(globalThis, "navigator", { configurable: true, value: origNav });
      clearMessageClipboard();
    }
  });

  it("invalidates stale message attachments when user copies different text or an external file", async () => {
    clearMessageClipboard();
    const origNav = globalThis.navigator;
    Object.defineProperty(globalThis, "navigator", {
      configurable: true,
      value: { clipboard: { writeText: async () => {} } },
    });

    try {
      await copyMessageToClipboard({
        text: "original message",
        attachments: [
          { url: "/api/hoxi/attachments/att_img_1/content", mime: "image/png", filename: "a.png" },
        ],
      });
      assertTrue(peekMessageClipboardForTest() !== null);

      // Pasting different text must NOT attach stale files and must clear the cache.
      const mismatch = matchMessageClipboardOnPaste({
        plainText: "copied from chrome",
        hasClipboardFiles: false,
      });
      assertEqual(mismatch, null);
      assertEqual(peekMessageClipboardForTest(), null);

      // Re-copy and verify external screenshot/file paste invalidates text-mode entry.
      await copyMessageToClipboard({
        text: "original message",
        attachments: [
          { url: "/api/hoxi/attachments/att_img_1/content", mime: "image/png", filename: "a.png" },
        ],
      });
      const fileMismatch = matchMessageClipboardOnPaste({
        plainText: "original message",
        hasClipboardFiles: true,
      });
      assertEqual(fileMismatch, null);
      assertEqual(peekMessageClipboardForTest(), null);

      // Copying a plain text value (e.g. file path) clears previous rich attachments.
      await copyMessageToClipboard({
        text: "with video",
        attachments: [
          { url: "/api/hoxi/attachments/att_vid_1/content", mime: "video/mp4", filename: "v.mp4" },
        ],
      });
      await copyAttachmentTextValue("inputs/v.mp4");
      assertEqual(peekMessageClipboardForTest(), null);
    } finally {
      Object.defineProperty(globalThis, "navigator", { configurable: true, value: origNav });
      clearMessageClipboard();
    }
  });

  it("supports attachment-only copy via desktop file pasteboard and suppresses stray filename text on paste", async () => {
    clearMessageClipboard();
    const origFetch = globalThis.fetch;
    let clipboardFilesCalled = 0;
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.includes("/api/hoxi/clipboard/files")) {
        clipboardFilesCalled++;
        return new Response(JSON.stringify({ ok: true, filenames: ["demo.mp4", "spec.pdf"] }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      return new Response("{}", { status: 404 });
    }) as typeof fetch;

    try {
      const ok = await copyMessageToClipboard({
        text: "",
        sourceSessionID: "ses_1",
        sourceDirectory: "/repo-1",
        attachments: [
          {
            url: "/api/hoxi/file/content?path=inputs%2Fdemo.mp4&directory=%2Frepo-1&raw=1",
            mime: "video/mp4",
            filename: "demo.mp4",
          },
          {
            url: "/api/hoxi/attachments/att_pdf_9/content",
            mime: "application/pdf",
            filename: "spec.pdf",
          },
        ],
      });
      assertEqual(ok, true);
      assertEqual(clipboardFilesCalled, 1);
      assertEqual(peekMessageClipboardForTest()?.osMode, "files");

      createRoot((dispose) => {
        try {
          const attach = createImageAttachments(() => "ses_1", () => "/repo-1");
          // macOS NSPasteboard with file URLs puts newline-separated basenames in text/plain.
          const paste = makePasteEvent({ plainText: "demo.mp4\nspec.pdf" });
          const handled = attach.handleClipboardPaste(paste.ev);
          assertEqual(handled, true);
          assertEqual(paste.isPrevented(), true);
          assertEqual(attach.images().length, 2);
          assertEqual(attach.images()[0]?.filename, "demo.mp4");
          assertEqual(attach.images()[1]?.filename, "spec.pdf");
        } finally {
          dispose();
        }
      });

      // After leaving Hoxi window, files-mode cache yields to OS pasteboard so new external copies win.
      markMessageClipboardBlurredForTest();
      const afterBlur = matchMessageClipboardOnPaste({
        plainText: "demo.mp4\nspec.pdf",
        hasClipboardFiles: false,
      });
      assertEqual(afterBlur, null);
    } finally {
      globalThis.fetch = origFetch;
      clearMessageClipboard();
    }
  });

  it("yields to an external file or screenshot even without a window blur", async () => {
    const origFetch = globalThis.fetch;
    const origNav = globalThis.navigator;
    const origItem = Object.getOwnPropertyDescriptor(globalThis, "ClipboardItem");
    Object.defineProperty(globalThis, "navigator", {
      configurable: true, value: { clipboard: { write: async () => {} } },
    });
    Object.defineProperty(globalThis, "ClipboardItem", { configurable: true, value: class {} });
    globalThis.fetch = async (input) => String(input).includes("/clipboard/files")
      ? Response.json({ ok: true, filenames: ["old.pdf"] })
      : new Response("png", { headers: { "Content-Type": "image/png" } });
    try {
      for (const mode of ["files", "image"] as const) {
        const image = mode === "image";
        await copyMessageToClipboard({ text: "", attachments: [{
          url: "/api/hoxi/attachments/att_old/content",
          filename: image ? "old.png" : "old.pdf",
          mime: image ? "image/png" : "application/pdf",
        }] });
        assertEqual(peekMessageClipboardForTest()?.osMode, mode);
        assertEqual(matchMessageClipboardOnPaste({ plainText: "", hasClipboardFiles: true }), null);
        assertEqual(peekMessageClipboardForTest(), null);
      }
    } finally {
      globalThis.fetch = origFetch;
      if (origItem) Object.defineProperty(globalThis, "ClipboardItem", origItem);
      else Reflect.deleteProperty(globalThis, "ClipboardItem");
      Object.defineProperty(globalThis, "navigator", { configurable: true, value: origNav });
      clearMessageClipboard();
    }
  });

  it("falls back cleanly to readable text sentinel when desktop file clipboard is unavailable", async () => {
    clearMessageClipboard();
    const origFetch = globalThis.fetch;
    const origNav = globalThis.navigator;
    let writtenText = "";
    globalThis.fetch = (async () => new Response("{}", { status: 501 })) as typeof fetch;
    Object.defineProperty(globalThis, "navigator", {
      configurable: true,
      value: {
        clipboard: {
          writeText: async (text: string) => {
            writtenText = text;
          },
        },
      },
    });

    try {
      const ok = await copyMessageToClipboard({
        text: "",
        sourceSessionID: "ses_web",
        sourceDirectory: "/repo-web",
        attachments: [
          {
            url: "/api/hoxi/file/content?path=inputs%2Fclip.mp4&directory=%2Frepo-web&raw=1",
            mime: "video/mp4",
            filename: "clip.mp4",
          },
        ],
      });
      assertEqual(ok, true);
      assertEqual(writtenText, "clip.mp4");

      createRoot((dispose) => {
        try {
          const attach = createImageAttachments(() => "ses_web", () => "/repo-web");
          const paste = makePasteEvent({ plainText: "clip.mp4" });
          const handled = attach.handleClipboardPaste(paste.ev);
          assertEqual(handled, true);
          assertEqual(paste.isPrevented(), true);
          assertEqual(attach.images().length, 1);
          assertEqual(attach.images()[0]?.filename, "clip.mp4");
        } finally {
          dispose();
        }
      });
    } finally {
      globalThis.fetch = origFetch;
      Object.defineProperty(globalThis, "navigator", { configurable: true, value: origNav });
      clearMessageClipboard();
    }
  });

  it("re-stages cross-workspace staged videos and cross-session attachment videos without false limit rejections", async () => {
    clearMessageClipboard();
    const origFetch = globalThis.fetch;
    const origNav = globalThis.navigator;
    const stagedCalls: string[] = [];

    Object.defineProperty(globalThis, "navigator", {
      configurable: true,
      value: { clipboard: { writeText: async () => {} } },
    });
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.includes("/api/hoxi/file/stage")) {
        const parsed = new URL(url, "http://localhost");
        const dir = parsed.searchParams.get("directory") || "";
        const fname = parsed.searchParams.get("filename") || "video.mp4";
        stagedCalls.push(`${dir}:${fname}`);
        return new Response(
          JSON.stringify({
            ok: true,
            path: `inputs/${fname}`,
            filename: fname,
            mime: "video/mp4",
            url: `/api/hoxi/file/content?path=${encodeURIComponent(`inputs/${fname}`)}&directory=${encodeURIComponent(dir)}&raw=1`,
            size: 16,
          }),
          { status: 200, headers: { "Content-Type": "application/json" } }
        );
      }
      return new Response(new Uint8Array([0, 0, 0, 24, 102, 116, 121, 112]), {
        status: 200,
        headers: { "Content-Type": "video/mp4" },
      });
    }) as typeof fetch;

    try {
      // 6 cross-workspace / cross-session videos pasted at once must all succeed (no off-by-1 pendingCount rejection).
      const videos = Array.from({ length: MAX_ATTACHMENTS }, (_, idx) => ({
        url:
          idx === 0
            ? `/api/hoxi/attachments/att_vid_${idx}/content`
            : `/api/hoxi/file/content?path=inputs%2Fv${idx}.mp4&directory=%2Frepo-a&raw=1`,
        mime: "video/mp4",
        filename: `v${idx}.mp4`,
      }));
      await copyMessageToClipboard({
        text: "compare all clips",
        sourceSessionID: "ses_a",
        sourceDirectory: "/repo-a",
        attachments: videos,
      });

      let disposeFn = () => {};
      let attach!: ReturnType<typeof createImageAttachments>;
      createRoot((dispose) => {
        disposeFn = dispose;
        attach = createImageAttachments(() => "ses_b", () => "/repo-b");
        const paste = makePasteEvent({ plainText: "compare all clips" });
        attach.handleClipboardPaste(paste.ev);
      });
      await flushMicrotasks(12);
      try {
        assertEqual(stagedCalls.length, MAX_ATTACHMENTS);
        assertEqual(attach.images().length, MAX_ATTACHMENTS);
        assertEqual(attach.notice(), null);
        assertTrue(attach.images().every((item) => item.dataUrl.includes("directory=%2Frepo-b")));
      } finally {
        disposeFn();
      }
    } finally {
      globalThis.fetch = origFetch;
      Object.defineProperty(globalThis, "navigator", { configurable: true, value: origNav });
      clearMessageClipboard();
    }
  });

  it("uploads a pasted PDF under its new session instead of retaining a deletable source blob", async () => {
    const origFetch = globalThis.fetch;
    const origUpload = hoxiAPI.uploadAttachment;
    const origReader = Object.getOwnPropertyDescriptor(globalThis, "FileReader");
    const origWindow = Object.getOwnPropertyDescriptor(globalThis, "window");
    let owner: string | undefined;
    globalThis.fetch = async () => new Response("pdf", { headers: { "Content-Type": "application/pdf" } });
    hoxiAPI.uploadAttachment = async (input) => {
      owner = input.sessionID;
      return { id: "att_target", url: "/api/hoxi/attachments/att_target/content", filename: input.filename, mime: input.mime, size: 3, kind: "pdf" };
    };
    Object.defineProperty(globalThis, "FileReader", { configurable: true, value: class {
      result = "data:application/pdf;base64,cGRm";
      onload?: () => void;
      readAsDataURL() { this.onload?.(); }
    } });
    Object.defineProperty(globalThis, "window", { configurable: true, value: { location: { origin: "http://localhost" } } });
    try {
      recordDomSelectionClipboardCopy(new Event("copy"), {
        text: "pdf", sourceSessionID: "ses_pdf_source", sourceDirectory: "/repo",
        attachments: [{ url: "/api/hoxi/attachments/att_source/content", filename: "spec.pdf", mime: "application/pdf" }],
      });
      const attach = createImageAttachments(() => "ses_pdf_target", () => "/repo");
      attach.handleClipboardPaste(makePasteEvent({ plainText: "pdf" }).ev);
      await flushMicrotasks();
      assertEqual(owner, "ses_pdf_target");
      assertEqual(attach.images()[0]?.dataUrl, "/api/hoxi/attachments/att_target/content");
    } finally {
      globalThis.fetch = origFetch;
      hoxiAPI.uploadAttachment = origUpload;
      if (origReader) Object.defineProperty(globalThis, "FileReader", origReader);
      else Reflect.deleteProperty(globalThis, "FileReader");
      if (origWindow) Object.defineProperty(globalThis, "window", origWindow);
      else Reflect.deleteProperty(globalThis, "window");
      clearMessageClipboard();
    }
  });

  it("stages only to the session worktree and discards downloads after switching drafts", async () => {
    const origFetch = globalThis.fetch;
    const origNav = globalThis.navigator;
    const prev = { rootDir: workspace.rootDir, sessions: workspace.sessions, activeSessionID: workspace.activeSessionID };
    const sid = "ses_paste_worktree";
    const worktree = "/repo-b/worktree-b";
    const staged: string[] = [];
    let nativeDir: string | null = null;
    let resolveDownload!: (r: Response) => void;
    globalThis.fetch = async (input) => {
      const url = new URL(String(input), "http://localhost");
      if (url.pathname.endsWith("/stage")) {
        staged.push(url.searchParams.get("directory") || "");
        return Response.json({ ok: true, path: "inputs/video.mp4" });
      }
      if (url.pathname.endsWith("/clipboard/images")) {
        nativeDir = url.searchParams.get("directory");
        return Response.json({ images: [], staged: [] });
      }
      return new Promise<Response>((resolve) => { resolveDownload = resolve; });
    };
    Object.defineProperty(globalThis, "navigator", {
      configurable: true, value: { clipboard: { writeText: async () => {} } },
    });
    setWorkspace({ rootDir: "/repo-b", activeSessionID: sid, sessions: [...prev.sessions, {
      id: sid, title: "test", directory: worktree, time: { created: 1, updated: 1 },
    }] });
    const attach = createImageAttachments(() => workspace.activeSessionID, () => activeDirectory() ?? "");
    try {
      attach.handleClipboardPaste(makePasteEvent({ plainText: "finder.mp4" }).ev);
      await flushMicrotasks();
      assertEqual(nativeDir, worktree);
      await copyMessageToClipboard({ text: "video", sourceSessionID: "ses_src", attachments: [{
        url: "/api/hoxi/file/content?path=inputs%2Fvideo.mp4&directory=%2Frepo-b&raw=1",
        filename: "video.mp4", mime: "video/mp4",
      }] });
      for (const switchDraft of [false, true]) {
        attach.handleClipboardPaste(makePasteEvent({ plainText: "video" }).ev);
        assertEqual(attach.pendingCount(), 1);
        if (switchDraft) setWorkspace({ activeSessionID: null, rootDir: "/repo-c" });
        resolveDownload(new Response("clip", { headers: { "Content-Type": "video/mp4" } }));
        await flushMicrotasks();
        assertEqual(attach.pendingCount(), 0);
        assertEqual(staged.length, 1);
        assertEqual(staged[0], worktree);
        assertEqual(attach.images().length, switchDraft ? 0 : 1);
        attach.clearImages();
      }
    } finally {
      globalThis.fetch = origFetch;
      Object.defineProperty(globalThis, "navigator", { configurable: true, value: origNav });
      setWorkspace(prev);
      clearMessageClipboard();
    }
  });

  it("attaches staged videos returned by native OS pasteboard read (Finder/Explorer paste)", async () => {
    clearMessageClipboard();
    const origFetch = globalThis.fetch;
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.includes("/api/hoxi/clipboard/images")) {
        assertTrue(url.includes("directory=%2Frepo-finder"));
        return new Response(
          JSON.stringify({
            images: [],
            staged: [
              {
                filename: "finder-clip.mp4",
                mime: "video/mp4",
                url: "/api/hoxi/file/content?path=inputs%2Ffinder-clip.mp4&directory=%2Frepo-finder&raw=1",
                path: "inputs/finder-clip.mp4",
                size: 42_000_000,
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } }
        );
      }
      return new Response("{}", { status: 404 });
    }) as typeof fetch;

    try {
      let disposeFn = () => {};
      let attach!: ReturnType<typeof createImageAttachments>;
      createRoot((dispose) => {
        disposeFn = dispose;
        attach = createImageAttachments(() => "ses_f", () => "/repo-finder");
        const paste = makePasteEvent({ plainText: "finder-clip.mp4" });
        const handled = attach.handleClipboardPaste(paste.ev);
        assertEqual(handled, true);
        assertEqual(paste.isPrevented(), true);
      });
      await flushMicrotasks(6);
      try {
        assertEqual(attach.images().length, 1);
        assertEqual(attach.images()[0]?.filename, "finder-clip.mp4");
        assertEqual(attach.images()[0]?.kind, "video");
        assertEqual(attach.images()[0]?.size, 42_000_000);
      } finally {
        disposeFn();
      }
    } finally {
      globalThis.fetch = origFetch;
      clearMessageClipboard();
    }
  });

  it("collects both direct assistant file parts and promoted media tool outputs without duplicates", () => {
    const parts: MessagePart[] = [
      {
        id: "prt_t1",
        sessionID: "ses_1",
        messageID: "msg_1",
        type: "tool",
        tool: "hoxi_video",
        callID: "call_1",
        state: {
          status: "completed",
          input: { prompt: "ocean" },
          output: "done",
          title: "Generate video",
          time: { start: 1, end: 2 },
          metadata: {
            mediaAttachments: [
              { url: "/api/hoxi/attachments/att_v1/content", mime: "video/mp4", filename: "ocean.mp4" },
            ],
          },
        },
      },
      {
        id: "prt_f1",
        sessionID: "ses_1",
        messageID: "msg_1",
        type: "file",
        mime: "video/mp4",
        filename: "ocean.mp4",
        url: "/api/hoxi/attachments/att_v1/content",
      },
      {
        id: "prt_f2",
        sessionID: "ses_1",
        messageID: "msg_1",
        type: "file",
        mime: "image/png",
        filename: "cover.png",
        url: "/api/hoxi/attachments/att_i1/content",
      },
    ];
    const collected = collectAssistantCycleAttachments([{ parts }]);
    assertEqual(collected.length, 2);
    assertEqual(collected[0]?.filename, "ocean.mp4");
    assertEqual(collected[1]?.filename, "cover.png");
  });
});
