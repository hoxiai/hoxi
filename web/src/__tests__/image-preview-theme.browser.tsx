import { render } from "solid-js/web";
import ImagePreviewOverlay from "../components/preview/ImagePreviewOverlay";
import { t } from "../i18n";
import { closeImagePreview, openImagePreview } from "../store/image-viewer";
import { applyThemeClass } from "../store/settings";
import "../styles.css";
import { assertEqual, assertTrue } from "./test-harness";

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

  try {
    applyThemeClass("light");
    root.removeAttribute("data-color-scheme");
    openImagePreview({
      src: "data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='24' height='24'/%3E",
      alt: "Image theme fixture",
    });
    await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));

    const image = document.querySelector<HTMLImageElement>('img[alt="Image theme fixture"]');
    const canvas = image?.parentElement;
    const panel = canvas?.parentElement;
    const backdrop = panel?.parentElement;
    const controls = panel?.querySelectorAll("button");
    const zoomIn = [...(controls ?? [])].find((button) => button.getAttribute("aria-label") === t("timeline.zoomIn"));
    if (!image || !canvas || !panel || !backdrop || !zoomIn) throw new Error("Image preview did not open");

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

    return ["open image preview follows light, dark, and custom palettes without resetting zoom"];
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
