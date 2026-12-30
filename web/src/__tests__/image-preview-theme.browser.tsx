import { render } from "solid-js/web";
import ImagePreviewOverlay from "../components/preview/ImagePreviewOverlay";
import { t } from "../i18n";
import { attachmentActionFeedback, clearAttachmentActionFeedback } from "../store/attachment-context-menu";
import { closeImagePreview, openImagePreview } from "../store/image-viewer";
import { applyThemeClass } from "../store/settings";
import "../styles.css";
import { assertEqual, assertTrue } from "./test-harness";

const frame = () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));

export async function runBrowserTest(): Promise<string[]> {
  const root = document.documentElement;
  const originalDark = root.classList.contains("dark");
  const originalScheme = root.getAttribute("data-color-scheme");
  const host = document.createElement("div");
  const colorProbe = document.createElement("span");
  colorProbe.hidden = true;
  document.body.append(host, colorProbe);
  const dispose = render(() => <ImagePreviewOverlay />, host);

  const themeColor = (token: string) => {
    colorProbe.style.color = `var(${token})`;
    return getComputedStyle(colorProbe).color;
  };

  const openFixture = () => openImagePreview({
    src: "data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='24' height='24'/%3E",
    alt: "Image theme fixture",
  });

  const readPreview = (alt = "Image theme fixture") => {
    const image = document.querySelector<HTMLImageElement>(`img[alt="${CSS.escape(alt)}"]`);
    const canvas = image?.parentElement;
    const panel = canvas?.parentElement;
    const backdrop = panel?.parentElement;
    if (!image || !canvas || !panel || !backdrop) throw new Error("Image preview did not open");
    const control = (label: string) => {
      const button = panel.querySelector<HTMLButtonElement>(`button[aria-label="${CSS.escape(label)}"]`);
      if (!button) throw new Error(`Missing image preview control: ${label}`);
      return button;
    };
    const zoomIn = control(t("timeline.zoomIn"));
    const close = control(t("common.close"));
    return { image, canvas, panel, backdrop, zoomIn, close, control };
  };

  const checkFullscreen = async () => {
    openImagePreview({
      src: "data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='2400' height='1600'/%3E",
      alt: "Large image",
    });
    const { panel, canvas, image, zoomIn, backdrop, control } = readPreview("Large image");
    await image.decode();
    const enter = () => control(t("timeline.enterFullscreen")).click();
    const press = (key: string) => window.dispatchEvent(new KeyboardEvent("keydown", { key, cancelable: true }));
    const normalHeight = panel.offsetHeight;
    assertTrue(normalHeight < window.innerHeight, "preview starts windowed");

    enter();
    assertEqual(panel.offsetWidth, window.innerWidth, "fullscreen must use the full window width at 100% zoom");
    assertEqual(panel.offsetHeight, window.innerHeight, "fullscreen must use the full window height");
    assertEqual(image.offsetHeight, canvas.clientHeight, "the image must not retain the dialog height limit");
    assertEqual(image.offsetWidth, canvas.clientWidth, "the image should use all available width");
    assertEqual(getComputedStyle(image).objectFit, "contain", "fullscreen must show the entire image");
    zoomIn.click();
    assertTrue(image.style.transform.includes("scale(1.25)"), "zoom should work in fullscreen");
    control(t("timeline.resetZoom")).click();
    assertTrue(image.style.transform.includes("scale(1)"), "clicking the percentage should reset zoom");
    zoomIn.click();
    press("0");
    assertTrue(image.style.transform.includes("scale(1)"), "0 should still reset zoom");
    assertEqual(panel.offsetHeight, window.innerHeight, "reset zoom should keep fullscreen");
    control(t("timeline.exitFullscreen")).click();
    assertEqual(panel.offsetHeight, normalHeight, "the restore button should return to the dialog");

    zoomIn.click();
    enter();
    assertTrue(image.style.transform.includes("scale(1)"), "entering fullscreen should fit a zoomed image");
    image.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
    press("Escape");
    assertEqual(panel.offsetHeight, window.innerHeight, "dismissing the context menu must keep fullscreen");
    press("Escape");
    assertEqual(panel.offsetHeight, normalHeight, "Escape in fullscreen should restore the dialog");
    press("Escape");
    assertTrue(!backdrop.isConnected, "Escape in the dialog should close the preview");

    openFixture();
    readPreview().control(t("timeline.enterFullscreen")).click();
    openFixture();
    assertTrue(readPreview().panel.offsetHeight < window.innerHeight, "a new preview should not inherit fullscreen");
  };

  const checkCopyFeedback = async () => {
    const clipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    const pendingWrites: Array<() => void> = [];
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { write: () => new Promise<void>((resolve) => pendingWrites.push(resolve)) },
    });
    const copyButton = (panel: HTMLElement) => {
      const button = [...panel.querySelectorAll("button")]
        .find((control) => control.title === t("timeline.copyImage"));
      if (!button) throw new Error("Preview should offer Copy image");
      return button;
    };
    const finishWrite = async () => {
      const finish = pendingWrites.shift();
      if (!finish) throw new Error("Expected a pending clipboard write");
      finish();
      await frame();
    };
    try {
      openFixture();
      copyButton(readPreview().panel).click();
      const second = {
        src: "data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='32' height='32'/%3E",
        alt: "Second image",
      };
      openImagePreview(second);
      const secondCopy = copyButton(readPreview(second.alt).panel);
      await finishWrite();
      assertEqual(secondCopy.title, t("timeline.copyImage"), "the next image must not show a late copy as its own");
      assertEqual(attachmentActionFeedback(), null, "a stale write must not publish a toast for the new preview");

      secondCopy.click();
      readPreview(second.alt).close.click();
      openImagePreview(second);
      const reopenedCopy = copyButton(readPreview(second.alt).panel);
      await finishWrite();
      assertEqual(reopenedCopy.title, t("timeline.copyImage"), "reopening the same source must start a fresh preview");
      assertEqual(attachmentActionFeedback(), null);

      reopenedCopy.click();
      await finishWrite();
      assertEqual(reopenedCopy.title, t("timeline.copiedImage"), "copying the current image should still show success");
      assertEqual(attachmentActionFeedback()?.tone, "ok");
    } finally {
      for (const finish of pendingWrites) finish();
      if (clipboard) Object.defineProperty(navigator, "clipboard", clipboard);
      else Reflect.deleteProperty(navigator, "clipboard");
      clearAttachmentActionFeedback();
    }
  };

  try {
    applyThemeClass("light");
    root.removeAttribute("data-color-scheme");
    openFixture();
    await frame();

    const { image, canvas, panel, backdrop, zoomIn, close } = readPreview();

    const checkColors = (mode: string) => {
      assertEqual(getComputedStyle(panel).backgroundColor, themeColor("--bg-panel"), `${mode} panel`);
      assertEqual(getComputedStyle(canvas).backgroundColor, themeColor("--bg-canvas"), `${mode} image canvas`);
      assertEqual(getComputedStyle(backdrop).backgroundColor, themeColor("--overlay-backdrop"), `${mode} backdrop`);
      assertEqual(getComputedStyle(panel).borderTopColor, themeColor("--border-subtle"), `${mode} border`);
      assertEqual(getComputedStyle(zoomIn).color, themeColor("--text-secondary"), `${mode} toolbar`);
      return getComputedStyle(panel).backgroundColor;
    };

    const lightPanel = checkColors("light");
    zoomIn.click();
    assertTrue(image.style.transform.includes("scale(1.25)"), "zoom should increase before changing theme");
    applyThemeClass("dark");
    const darkPanel = checkColors("dark");
    assertTrue(darkPanel !== lightPanel, "panel background should change while open");

    root.setAttribute("data-color-scheme", "warm");
    assertTrue(checkColors("warm dark") !== darkPanel, "panel background should follow the chosen palette");
    assertTrue(image.isConnected && image.style.transform.includes("scale(1.25)"), "theme changes should preserve the open image and zoom");

    close.click();
    assertTrue(!backdrop.isConnected, "close button should remove the whole preview immediately");

    openFixture();
    const reopened = readPreview();
    assertTrue(reopened.image.style.transform.includes("scale(1)"), "reopening should reset zoom");
    reopened.backdrop.click();
    assertTrue(!reopened.backdrop.isConnected, "clicking the backdrop should remove the whole preview immediately");

    openFixture();
    const keyboardPreview = readPreview();
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
    assertTrue(!keyboardPreview.backdrop.isConnected, "Escape should remove the whole preview immediately");

    await checkFullscreen();
    await checkCopyFeedback();

    return [
      "open image preview follows light, dark, and custom palettes without resetting zoom",
      "close button, backdrop and Escape remove the entire image preview without leaving an empty panel",
      "fullscreen fits the image, keeps zoom separate and restores via toolbar or Escape",
      "clipboard feedback belongs only to the preview that started the copy",
    ];
  } finally {
    closeImagePreview();
    dispose();
    host.remove();
    colorProbe.remove();
    applyThemeClass(originalDark ? "dark" : "light");
    if (originalScheme === null) root.removeAttribute("data-color-scheme");
    else root.setAttribute("data-color-scheme", originalScheme);
  }
}
