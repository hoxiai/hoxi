import { render } from "solid-js/web";
import ImagePreviewOverlay from "../components/preview/ImagePreviewOverlay";
import { ComposerAttachmentChips } from "../components/timeline/composer-attachment-chips";
import { createImageAttachments } from "../components/timeline/composer-hooks";
import { t } from "../i18n";
import { hoxiAPI } from "../services/api";
import { closeImagePreview, imageViewer, openImagePreview } from "../store/image-viewer";
import { assertEqual, assertTrue } from "./test-harness";

async function until(check: () => boolean, message: string) {
  const start = performance.now();
  while (!check()) {
    if (performance.now() - start > 3000) throw new Error(message);
    await new Promise((resolve) => setTimeout(resolve, 10));
  }
}

export async function runBrowserTest(): Promise<string[]> {
  const host = document.createElement("div");
  document.body.append(host);
  const files = createImageAttachments(() => null, () => "/media-fixture");
  const upload = hoxiAPI.uploadAttachment;
  const stage = hoxiAPI.stageWorkspaceFile;
  const wavHeader = "RIFF\x64\x1f\0\0WAVEfmt \x10\0\0\0\x01\0\x01\0\x40\x1f\0\0\x40\x1f\0\0\x01\0\x08\0data\x40\x1f\0\0";
  const wav = Uint8Array.from(wavHeader + "\x80".repeat(8000), (c) => c.charCodeAt(0));
  const audioFile = new File([wav], "clip.wav", { type: "audio/wav" });
  hoxiAPI.uploadAttachment = async (req) => ({
    id: "att_image", filename: req.filename, mime: req.mime, size: 32, kind: "image", url: "/image-fixture",
  });
  hoxiAPI.stageWorkspaceFile = async (_directory, file) => ({
    ok: true, path: `inputs/${file.name}`, filename: file.name, mime: file.type,
    url: `/api/hoxi/file/content?path=inputs%2F${file.name}&directory=%2Fmedia-fixture&raw=1`,
  });
  let sends = 0;
  const dispose = render(() => <>
    <form onSubmit={(ev) => { ev.preventDefault(); sends++; }}>
      <textarea onPaste={ev => files.handleClipboardPaste(ev)} />
      <ComposerAttachmentChips images={files.images()} pastes={[]} onRemoveImage={files.removeImage} onRemovePaste={() => {}} />
    </form>
    <ImagePreviewOverlay />
  </>, host);
  const field = host.querySelector("textarea")!;
  field.value = "Keep my draft";
  field.focus();
  const button = (name: string, remove = false) => {
    const label = t(remove ? "timeline.removeAttachment" : "timeline.previewAttachment", { name });
    const result = host.querySelector<HTMLButtonElement>(`button[aria-label="${CSS.escape(label)}"]`);
    if (!result) throw new Error(`No attachment control: ${label}`);
    return result;
  };
  try {
    const clipboardData = new DataTransfer();
    clipboardData.items.add(new File(['<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"/>'], "shot.svg", { type: "image/svg+xml" }));
    clipboardData.items.add(audioFile);
    clipboardData.items.add(new File(["not a movie"], "bad.mp4", { type: "video/mp4" }));
    field.dispatchEvent(new ClipboardEvent("paste", { clipboardData, bubbles: true, cancelable: true }));
    await until(() => files.images().length === 3, "Paste did not produce three media chips");
    const outbound = JSON.stringify(files.toPromptAttachments());
    button("shot.svg").querySelector("img")!.click();
    assertTrue(imageViewer()?.src.startsWith("data:image/svg+xml") === true, "Use the pasted image, not the upload URL");
    assertTrue(!!document.querySelector(`button[aria-label="${CSS.escape(t("timeline.zoomIn"))}"]`));
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
    assertEqual(imageViewer(), null);

    button("clip.wav").querySelector("span")!.click(); // filename, not the play icon
    const audio = host.querySelector("dialog[open] audio")! as HTMLAudioElement;
    assertTrue(audio.controls && audio.autoplay);
    await until(() => audio.duration === 1, "The player did not decode the pasted WAV");
    const audioDialog = audio.closest("dialog")!;
    audioDialog.dispatchEvent(new Event("cancel", { cancelable: true })); // native Escape action
    assertTrue(!audio.isConnected && audio.paused, "Dismissing the preview must stop audio");

    button("bad.mp4").querySelector("video")!.click();
    const video = host.querySelector<HTMLVideoElement>("dialog[open] video")!;
    assertTrue(video.controls && video.autoplay && video.src.startsWith("blob:"));
    const videoDialog = video.closest("dialog")!;
    await until(() => !!videoDialog.querySelector('[role="alert"]'), "Missing unsupported video feedback");
    assertTrue(videoDialog.textContent!.includes(t("inspector.files.openInDefaultApp")));
    videoDialog.click();
    assertTrue(!videoDialog.isConnected);
    assertEqual(JSON.stringify(files.toPromptAttachments()), outbound, "Preview must not change the outbound attachments");
    assertEqual(field.value, "Keep my draft");

    button("clip.wav").click();
    const reopened = host.querySelector("dialog[open]")!;
    reopened.querySelector("button")!.click();
    assertTrue(!reopened.isConnected);
    button("bad.mp4", true).click();
    assertEqual(files.images().length, 2);
    assertEqual(host.querySelector("dialog"), null, "Removing a chip must not open its preview");

    button("shot.svg").click();
    openImagePreview({ src: imageViewer()!.src, alt: "another surface" });
    button("shot.svg", true).click();
    assertEqual(imageViewer()?.alt, "another surface", "Removing a chip must not close a newer image viewer");
    closeImagePreview();
    button("clip.wav").click();
    files.clearImages(); // send, draft switch, or teardown
    assertEqual(host.querySelector("dialog"), null);
    assertEqual(sends, 0);
    return [
      "pasted image thumbnail opens the zoom viewer, and Escape leaves the draft intact",
      "audio filename opens a decodable WAV with controls; dismissing it stops playback",
      "video thumbnail opens the local player with a staged-file fallback for an unsupported codec",
      "remove, close and draft replacement never submit the form or dismiss an unrelated preview",
    ];
  } finally {
    files.clearImages();
    closeImagePreview();
    dispose();
    host.remove();
    hoxiAPI.uploadAttachment = upload;
    hoxiAPI.stageWorkspaceFile = stage;
  }
}
