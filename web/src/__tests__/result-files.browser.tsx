import { createSignal, Show } from "solid-js";
import { render } from "solid-js/web";
import InspectorPane from "../components/inspector/InspectorPane";
import { configureFileNavigation, prefersFilePreview } from "../components/inspector/file-navigation";
import { surfaceExtension } from "../components/layout/surface-extension";
import AttachmentContextMenu from "../components/preview/AttachmentContextMenu";
import ChangedFilesSummary from "../components/timeline/ChangedFilesSummary";
import { collectCycleChangedFiles, parseApplyPatchText } from "../components/timeline/tool-card-state";
import { t } from "../i18n";
import type { SnapshotFileDiff } from "../services/sse-types";
import { setSurfaceMode, setWorkspace, workspace } from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";
import "../styles.css";

const tick = () => new Promise<void>((resolve) => setTimeout(resolve, 20));
async function waitFor(check: () => boolean, label: string) {
  for (let i = 0; i < 120; i++) {
    if (check()) return;
    await tick();
  }
  throw new Error(`Timed out: ${label}`);
}

export async function runBrowserTest(): Promise<string[]> {
  const sid = "ses_result_files";
  const dir = "/workspace/design";
  const paths = ["brand/logo.svg", "brand/favicon.svg", "brand/README.md", "missing.md"];
  const files: SnapshotFileDiff[] = paths.map((file) => ({
    file, status: "added", additions: 17, deletions: 0, patch: "@@ -0,0 +1,1 @@\n+new",
  }));
  const [items, setItems] = createSignal(files);
  const [showPane, setShowPane] = createSignal(true);
  const root = document.createElement("div");
  document.body.append(root);
  const svg = '<svg xmlns="http://www.w3.org/2000/svg" width="180" height="120"><rect width="100" height="50"/></svg>';
  const requested: URLSearchParams[] = [];
  const originalFetch = window.fetch;
  let delayed = false;
  let finish: (() => void) | undefined;
  let opened: { path: string; directory: string; action: string; sessionID: string } | undefined;
  window.fetch = async (input, init) => {
    const url = new URL(String(input), location.href);
    const q = url.searchParams;
    if (url.pathname === "/api/hoxi/file/open") {
      opened = JSON.parse(String(init?.body));
      return Response.json({ ok: true });
    }
    if (url.pathname !== "/api/hoxi/file/content") return Response.json([]);
    requested.push(q);
    const path = q.get("path")!;
    if (path === "missing.md" || path === "brand/absent.png") return Response.json({ error: "missing" }, { status: 404 });
    if (q.get("preview") === "summary") {
      return Response.json(path.endsWith(".svg")
        ? { type: "binary", content: btoa(svg), encoding: "base64", mimeType: "image/svg+xml", size: 123 }
        : { size: 32, content: "" });
    }
    if (delayed && path === paths[0]) await new Promise<void>((resolve) => { finish = resolve; });
    const markdown = path.endsWith(".md");
    return Response.json({ type: "text", content: markdown ? "# Result heading\n\n![missing](absent.png)" : svg,
      mimeType: markdown ? "text/markdown" : "image/svg+xml", resolvedPath: `${dir}/${path}` });
  };
  if (!surfaceExtension.enabled) {
    surfaceExtension.enabled = true;
    surfaceExtension.inspectorTabs = { primary: ["files", "browser"], secondary: [] };
    surfaceExtension.preferFilePreview = true;
  }
  surfaceExtension.customInspectorTabs = () => [{ id: "extra", label: "Extra", render: () => <div>Custom pane</div> }];
  surfaceExtension.syncCollabTasks = undefined;
  configureFileNavigation(surfaceExtension);
  setSurfaceMode("work", { persist: false });
  assertTrue(prefersFilePreview());
  setWorkspace({ rootDir: "/workspace", activeSessionID: sid, activeInspectorFolder: "/workspace/other",
    sessions: [sid, "ses_other"].map((id) => ({ id, directory: dir, title: id, time: { created: 1, updated: 1 } })),
    inspectorOpen: true, inspectorTab: "files", diffScope: "worktree" });
  const dispose = render(() => <>
    <div id="card" style={{ width: "430px" }}><ChangedFilesSummary files={items()} /></div>
    <div id="pill"><ChangedFilesSummary files={items()} variant="pill" /></div>
    <div id="pane" style={{ width: "370px", height: "450px" }}><Show when={showPane()}><InspectorPane /></Show></div>
    <AttachmentContextMenu />
  </>, root);
  const card = root.querySelector<HTMLElement>("#card")!;
  const pane = root.querySelector<HTMLElement>("#pane")!;
  const pill = root.querySelector<HTMLElement>("#pill")!;
  const button = (host: ParentNode, label: string) => {
    const found = [...host.querySelectorAll("button")].find((el) => el.title === label ||
      el.textContent?.trim() === label || el.getAttribute("aria-label") === label);
    if (!found) throw new Error(`No button: ${label} (${host.textContent?.slice(0, 250)})`);
    return found;
  };
  const next = () => button(pane, t("inspector.diffs.nextFileTooltip"));
  const prev = () => button(pane, t("inspector.diffs.prevFileTooltip"));
  const image = (path: string) => Boolean(pane.querySelector<HTMLImageElement>(`img[alt="${path}"]`)?.naturalWidth);
  const results: string[] = [];
  try {
    const changed = collectCycleChangedFiles([{
      info: { id: "msg_change", sessionID: sid, role: "assistant", time: { created: 1 } },
      parts: [{ type: "tool", tool: "write", sessionID: sid, id: "prt_file", messageID: "msg_change", callID: "write",
        state: { status: "completed", input: { filePath: `${dir}/${paths[0]}`, content: svg },
          metadata: {}, output: "", title: "", time: { start: 1, end: 2 } } }],
    }], sid);
    assertEqual(changed[0].file, paths[0]);
    assertEqual(parseApplyPatchText(`*** Add File: ${dir}/${paths[1]}\n+svg\n*** End Patch`, sid)[0].file, paths[1]);
    results.push("tool paths under a nested session directory are normalized only once");
    assertTrue(!card.querySelector('[data-component="diff-changes"]'));
    assertTrue(card.textContent!.includes(t("timeline.createdFilesCount", { count: 4 })));
    await waitFor(() => card.querySelectorAll("img").length === 2, "visible image thumbnails");
    assertTrue(card.textContent!.includes("123 B"));
    assertTrue(!requested.some((q) => q.get("path") === paths[3]), "hidden rows must not fetch");
    results.push("Work shows only visible thumbnails, file sizes and names instead of Git counts");

    button(pane, "Extra").click();
    assertTrue(pane.textContent!.includes("Custom pane"));
    button(card, paths[1]).click();
    await waitFor(() => image(paths[1]), "selected SVG preview from custom tab");
    assertEqual(workspace.inspectorTab, "files");
    assertEqual(workspace.activeInspectorFolder, null);
    assertTrue(pane.textContent!.includes("2/4"));
    const before = requested.filter((q) => q.get("preview") === "exact").length;
    setWorkspace("diffsBySession", sid, [{ ...files[1], stamp: "new-stamp" }]);
    await tick();
    assertEqual(requested.filter((q) => q.get("preview") === "exact").length, before, "no passive reread");
    next().click();
    await waitFor(() => pane.textContent!.includes("Result heading"), "Markdown reader");
    assertTrue(!pane.textContent!.includes("# Result heading"));
    await waitFor(() => requested.some((q) => q.get("path") === "brand/absent.png"), "inline document image");
    await tick();
    assertTrue(requested.some((q) => q.get("path") === "brand/absent.png" && q.get("preview") === "summary"));
    assertTrue(!requested.some((q) => q.get("path") === "absent.png"), "no fallback to a different directory");
    results.push("diff events never reread a result and Markdown images use passive session-scoped reads only");
    next().click();
    await waitFor(() => pane.textContent!.includes(t("inspector.files.missing")), "missing file explanation");
    assertTrue(next().disabled);
    prev().click();
    await waitFor(() => pane.textContent!.includes("Result heading"), "return from missing file");
    results.push("a file click exits a custom tab; next/previous includes folded rows and recovers from a missing file");

    button(card, t("timeline.previewFiles")).click();
    await waitFor(() => image(paths[0]), "view all starts at first file");
    assertTrue(prev().disabled);
    button(card, t("timeline.fileActions", { name: "favicon.svg" })).click();
    const menu = document.querySelector('[role="menu"]')!;
    assertEqual(menu.querySelectorAll('[role="menuitem"]').length, 4);
    button(menu, t("inspector.files.revealInFinder")).click();
    await waitFor(() => Boolean(opened), "reveal file");
    assertEqual(opened?.path, `${dir}/${paths[1]}`);
    assertEqual(opened?.directory, dir);
    assertEqual(opened?.sessionID, sid);
    assertEqual(opened?.action, "reveal");
    results.push("View all and the file actions menu use the active session, not the last file-tree folder");

    setItems([{ ...files[0], status: "deleted" }, ...files.slice(1)]);
    assertTrue(card.textContent!.includes(t("timeline.deletedResult")));
    button(card, t("timeline.previewFiles")).click();
    await waitFor(() => image(paths[1]), "deleted rows skipped");
    assertTrue(pane.textContent!.includes("1/3"));
    pill.querySelector("button")!.click();
    button(pill, t("timeline.fileActions", { name: "README.md" })).click();
    pill.firstElementChild!.dispatchEvent(new MouseEvent("mouseleave"));
    await new Promise((resolve) => setTimeout(resolve, 170));
    const preview = button(document.querySelector('[role="menu"]')!, t("timeline.previewFile"));
    preview.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    assertTrue(preview.isConnected, "menu must survive pointerdown outside its owner popover");
    preview.click();
    await waitFor(() => pane.textContent!.includes("Result heading"), "pill enters preview");
    assertTrue(!pill.querySelector('[role="dialog"]'));
    results.push("deleted files are labelled and skipped, and the composer popover opens the selected file");

    setItems(files);
    delayed = true;
    button(card, paths[0]).click();
    await waitFor(() => Boolean(finish), "pending preview");
    next().click();
    await waitFor(() => image(paths[1]), "second preview");
    finish!();
    await tick();
    assertTrue(image(paths[1]), "a late response cannot overwrite the next result");
    assertTrue(requested.every((q) => q.get("directory") === dir && q.get("sessionID") === sid &&
      ["exact", "summary"].includes(q.get("preview")!)));
    setWorkspace("activeSessionID", "ses_other");
    await tick();
    assertTrue(!image(paths[1]) && !pane.textContent!.includes("2/4"));
    results.push("stale results and same-directory session switches cannot leak the previous preview");

    setShowPane(false);
    setSurfaceMode("code", { persist: false });
    assertTrue(!!card.querySelector('[data-component="diff-changes"]'));
    button(card, paths[1]).click();
    assertEqual(workspace.inspectorTab, "diffs");
    assertEqual(workspace.inspectedDiffFile, paths[1]);
    assertEqual(workspace.diffScope, "session");
    assertEqual(workspace.inspectedFileBatch, null);
    button(card, t("timeline.viewChanges")).click();
    assertEqual(workspace.inspectedDiffFile, paths[0]);
    results.push("Code keeps session Diff for the file row and View changes");
    return results;
  } finally {
    dispose();
    root.remove();
    window.fetch = originalFetch;
  }
}
