import { createSignal } from "solid-js";
import { hoxiAPI } from "../services/api";
import type { BrowserEngine, BrowserSettingsResponse } from "../services/api-types";
import { errorMessageOf } from "../services/http";
import { locale, t } from "../i18n";

// Desktop-wide preferences; never mirror local paths in workspace state or transcripts.
export const browserEngines = ["auto", "chrome", "edge", "chromium", "custom"] as const;
const [browserEngineInfo, setInfo] = createSignal<BrowserSettingsResponse>();
const [pending, setPending] = createSignal(false);
const [failure, setFailure] = createSignal("");
export { browserEngineInfo, pending as browserEngineBusy, failure as browserEngineError };

export function isBrowserEngineMissing(message?: string) {
  return Boolean(message?.includes("automation browser unavailable:"));
}

export function browserEngineLabel(engine: BrowserEngine) {
  switch (engine) {
    case "auto": return t("inspector.browser.engineAuto");
    case "custom": return browserEngineInfo()?.customName || t("inspector.browser.enginePick");
    case "edge": return "Microsoft Edge";
    case "chromium": return "Chromium";
    case "chrome": return "Google Chrome";
  }
}

let revision = 0;
export async function updateBrowserEngine(engine?: BrowserEngine, reset?: Pick<BrowserSettingsResponse, "idleMinutes" | "defaultMode" | "backgroundProfileScope">) {
  if (pending() && !reset) return;
  const current = ++revision;
  setPending(true);
  setFailure("");
  try {
    const info = engine ? await hoxiAPI.setBrowserSettings({ ...reset, engine }, locale()) : await hoxiAPI.getBrowserSettings();
    if (current === revision) setInfo(info);
  } catch (err) {
    if (current !== revision) return;
    const reason = errorMessageOf(err, "");
    setFailure(reason === "browser picker unavailable" ? t("inspector.browser.pickerUnavailable")
      : reason.startsWith("choose an installed") ? t("inspector.browser.invalidEngine") : t("inspector.browser.engineFailed"));
  } finally {
    if (current === revision) setPending(false);
  }
}
