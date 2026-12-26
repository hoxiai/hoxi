import { render } from "solid-js/web";
import LocalCliBridgeBanner from "../components/models/LocalCliBridgeBanner";
import ModelSelector from "../components/models/ModelSelector";
import { t } from "../i18n";
import { hoxiAPI, runnerAPI } from "../services/api";
import { resolveEffectiveModelEffort } from "../store/provider-catalog";
import { loadProviders } from "../store/workspace-providers";
import { setWorkspace, workspace } from "../store/workspace-state";
import { assertEqual, assertTrue } from "./test-harness";
import "../styles.css";

const frame = () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));

export async function runBrowserTest(): Promise<string[]> {
  // Reproduce the live Codex catalog plus a legacy saved Hoxi config. All
  // requests stay in this fixture; changing effort must never dispatch a turn.
  window.fetch = async () => new Response("{}", { headers: { "Content-Type": "application/json" } });
  const model = { providerID: "openai", modelID: "gpt-6.1-sol" };
  const variants = Object.fromEntries(["low", "medium", "high", "xhigh", "max"].map(
    (effort) => [effort, { reasoningEffort: effort }]
  ));
  hoxiAPI.listProviders = async () => ({
    all: [{ id: "openai", name: "Codex", models: {
      [model.modelID]: { id: model.modelID, name: "GPT-6.1 Sol (Codex)", reasoning: true, variants },
    } }], connected: ["openai"], default: {},
  });
  hoxiAPI.getGlobalConfig = async () => ({});
  hoxiAPI.getProviderAuthMethods = async () => ({});
  hoxiAPI.getLocalCLIStatus = async () => ({ tools: [
    { id: "codex-cli", name: "Codex", installed: true, connected: true, authenticated: true,
      providerID: "codex", sessionCount: 1, authMode: "codex-runner",
      quota: { source: "history", updatedAt: Date.now(), primary: { windowMinutes: 300, remainingPercent: 99 } } },
    { id: "gemini-antigravity", name: "Antigravity", installed: true, connected: true, authenticated: true,
      providerID: "antigravity", sessionCount: 0, authMode: "antigravity-runner" },
  ] });
  hoxiAPI.getHoxiModelsConfig = async () => ({
    hoxiProviders: { openai: { options: { codexDirect: true }, models: {
      [model.modelID]: { reasoning: true, variants: {
        low: { reasoningEffort: "low" }, medium: { reasoningEffort: "medium" }, high: { reasoningEffort: "high" },
      } },
    } } }, openCodeProviders: [], configPath: "test",
  });
  runnerAPI.listModels = async (runtime) => runtime === "antigravity"
    ? { installed: true, available: true, models: [
      { id: "gemini-4-carbon-high", name: "Gemini 4 Carbon" },
      { id: "claude-opus-5-5-low", name: "Claude Opus" },
    ] }
    : { installed: false, available: false, models: [], default: "" };
  let codexReads = 0;
  hoxiAPI.getLocalCLIQuota = async (toolID) => {
    const updatedAt = Date.now();
    if (toolID === "codex-cli") {
      codexReads++;
      return { codexDirect: true, quota: { source: "cli", updatedAt,
        primary: { windowMinutes: 300, remainingPercent: 78, resetsAt: updatedAt + 3_600_000 },
        secondary: { windowMinutes: 10080, remainingPercent: codexReads === 1 ? 12 : 0 },
      } };
    }
    return { quota: { source: "cli", updatedAt, groups: [
      { family: "gemini", primary: { windowMinutes: 300, remainingPercent: 71 } },
      { family: "3p", primary: { windowMinutes: 300, remainingPercent: 23 } },
    ] } };
  };
  setWorkspace({ activeSessionID: null, defaultAI: { model, agent: "build", effort: "high" } });
  await loadProviders(true);
  const host = document.createElement("div");
  host.style.cssText = "position:fixed;left:20px;bottom:20px";
  document.body.append(host);
  const dispose = render(() => <ModelSelector />, host);
  const results: string[] = [];
  try {
    const triggerBtn = host.querySelector("button")!;
    assertEqual(codexReads, 0, "idle closed selector must not query local CLI quota");
    triggerBtn.click();
    await frame();
    await frame();
    const row = (id: string) => document.querySelector<HTMLElement>(`[data-model-row="${id}"]`);
    const railItem = (id: string) => document.querySelector<HTMLElement>(`[data-rail-item="${id}"]`);
    assertTrue(!triggerBtn.textContent?.includes("%"), "trigger must stay clean without inline quota pill");
    const codexRow = row("openai/gpt-6.1-sol");
    const codexInline = codexRow?.querySelector<HTMLElement>("[data-inline-quota]");
    assertTrue(!!codexInline?.textContent?.includes("12%"), "Codex tightest window missing in mixed rail");
    assertTrue(!codexInline?.textContent?.includes("78%"), "mixed rail row must show only the tightest window");
    assertTrue(
      !!codexInline?.getAttribute("title")?.includes("78%") && !!codexInline?.getAttribute("title")?.includes("12%"),
      "mixed rail tooltip must keep all quota windows"
    );
    assertTrue(!!row("antigravity/gemini-4-carbon-high")?.textContent?.includes("71%"), "Gemini quota missing");
    assertTrue(!!row("antigravity/claude-opus-5-5-low")?.textContent?.includes("23%"), "third-party quota missing");
    assertTrue(!codexRow?.textContent?.includes("$"), "local CLI picker row must not show fallback API $/M pricing");
    assertEqual(codexReads, 1, "open selector rows must share a single reading");
    // Switching to a single-provider rail moves shared pool quota to the pinned top bar
    // and keeps individual rows free of repeated badges.
    railItem("antigravity")!.click();
    await frame();
    const agyBar = document.querySelector<HTMLElement>('[data-provider-quota-bar="antigravity"]');
    assertTrue(Boolean(agyBar), "single-provider rail must show pinned provider quota bar");
    assertTrue(
      !!agyBar?.textContent?.includes("71%") && !!agyBar?.textContent?.includes("23%"),
      "Antigravity provider quota bar must show both model-family pools"
    );
    assertTrue(
      !row("antigravity/gemini-4-carbon-high")?.textContent?.includes("%") &&
        !row("antigravity/claude-opus-5-5-low")?.textContent?.includes("%"),
      "single-provider rows must not repeat pool quota percentages"
    );
    railItem("openai")!.click();
    await frame();
    const codexBar = document.querySelector<HTMLElement>('[data-provider-quota-bar="openai"]');
    assertTrue(
      !!codexBar?.textContent?.includes("78%") &&
        !!codexBar?.textContent?.includes("12%") &&
        !!codexBar?.textContent?.includes(t("models.cliQuotaWindowResetsAt", { time: "1h" })),
      "Codex provider quota bar must show both windows and reset time"
    );
    assertTrue(!row("openai/gpt-6.1-sol")?.textContent?.includes("%"), "Codex provider row must not duplicate bar quota");
    railItem("connected")!.click();
    await frame();
    const refresh = Array.from(document.querySelectorAll("button")).find((b) => b.textContent?.trim() === t("models.cliQuotaRefresh"));
    refresh!.click();
    await frame();
    assertEqual(codexReads, 2, "manual refresh bypasses cache");
    assertTrue(!triggerBtn.textContent?.includes("%"), "trigger must remain free of quota badges after refresh");
    assertTrue(!!row("openai/gpt-6.1-sol")?.textContent?.includes("0%"), "exhausted quota must remain visible in picker row");
    assertEqual(workspace.selectedModel?.modelID, model.modelID, "quota refresh must not change models");
    results.push("Codex and Antigravity quotas summarize cleanly per provider rail and stay quiet in mixed rows");
    const settings = document.createElement("div");
    document.body.append(settings);
    const disposeBanner = render(() => <LocalCliBridgeBanner />, settings);
    try {
      await frame();
      const collapsedText = settings.textContent || "";
      assertTrue(collapsedText.includes("71%") && collapsedText.includes("23%"), "missing Antigravity group summaries in collapsed settings");
      assertTrue(collapsedText.includes("0%"), "missing Codex tightest quota in collapsed settings");
      assertTrue(!collapsedText.includes(t("models.cliQuotaWindowResetsAt", { time: "1h" })), "detailed reset countdown should be collapsed by default");
      assertTrue(!collapsedText.includes("99%"), "history must not override a fresh quota");
      const expandButtons = Array.from(settings.querySelectorAll<HTMLButtonElement>('button[aria-expanded="false"]'));
      assertTrue(expandButtons.length >= 2, "expected collapsible quota details buttons for Codex and Antigravity");
      expandButtons.forEach((btn) => btn.click());
      await frame();
      const expandedText = settings.textContent || "";
      assertTrue(expandedText.includes("71%") && expandedText.includes("23%") && expandedText.includes("78%"), "missing expanded CLI groups in settings");
      assertTrue(expandedText.includes(t("models.cliQuotaWindowResetsAt", { time: "1h" })), "missing quota reset countdown after expanding");
      assertEqual(codexReads, 2, "settings and selector should share the quota snapshot");
      Array.from(settings.querySelectorAll<HTMLButtonElement>('button[aria-expanded="true"]'))
        .filter((btn) => btn.textContent?.trim() === t("models.cliQuotaCollapse"))
        .forEach((btn) => btn.click());
      await frame();
      assertTrue(!(settings.textContent || "").includes(t("models.cliQuotaWindowResetsAt", { time: "1h" })), "quota details should collapse again");
      const bannerToggle = settings.querySelector<HTMLButtonElement>('button[aria-expanded="true"]');
      assertTrue(Boolean(bannerToggle), "missing banner collapse toggle");
      bannerToggle!.click();
      await frame();
      assertTrue(!(settings.textContent || "").includes("71%"), "collapsing banner should hide tool cards");
      bannerToggle!.click();
      await frame();
      assertTrue((settings.textContent || "").includes("71%"), "expanding banner should restore tool cards");
      results.push("Local CLI settings default to compact quota summaries and expand/collapse cleanly without a second request");
    } finally {
      disposeBanner();
      settings.remove();
    }
    hoxiAPI.getLocalCLIQuota = async (id) => id === "codex-cli" ? {
      codexDirect: true,
      quota: { source: "cli", updatedAt: Date.now(), primary: { windowMinutes: 10080, remainingPercent: 9 } },
    } : {};
    refresh!.click();
    await frame();
    const weekly = t("models.cliQuotaWindow", { window: t("models.cliQuotaWeek"), percent: 9 });
    const compactWeekly = `${t("models.cliQuotaWeek")} 9%`;
    const refreshedCodexRow = row("openai/gpt-6.1-sol");
    assertTrue(!triggerBtn.textContent?.includes("%") && !!refreshedCodexRow?.textContent?.includes(compactWeekly), "wrong primary period");
    assertTrue(!refreshedCodexRow?.textContent?.includes("5h"), "weekly-only accounts must not have a fabricated five-hour limit");
    // Close popover and hover trigger to verify decluttered hover card still surfaces live quota cleanly.
    triggerBtn.click();
    await frame();
    triggerBtn.dispatchEvent(new MouseEvent("mouseenter", { bubbles: false }));
    await new Promise((resolve) => setTimeout(resolve, 260));
    await frame();
    const hoverCard = host.querySelector<HTMLElement>(`[aria-label="${t("models.hoverEffortHint")}"]`);
    assertTrue(Boolean(hoverCard), "hover card must appear on trigger hover");
    const hoverText = hoverCard!.textContent || "";
    assertTrue(hoverText.includes(weekly), "hover card must still surface live quota windows");
    assertTrue(!hoverText.includes(t("models.hoverSourceLabel")), "hover card must not repeat verbose source/provider rows");
    assertTrue(!hoverText.includes(t("models.hoverProviderLabel")), "hover card must not repeat provider label row");
    assertTrue(!hoverText.includes("$"), "local CLI hover card must not show fallback API $/M pricing");
    triggerBtn.dispatchEvent(new MouseEvent("mouseleave", { bubbles: false }));
    triggerBtn.click();
    await frame();
    const reopenRow = row("openai/gpt-6.1-sol");
    const reopenRefresh = Array.from(document.querySelectorAll("button")).find((b) => b.textContent?.trim() === t("models.cliQuotaRefresh"));
    results.push("Weekly-only Codex accounts show the actual primary window in the picker row and decluttered hover card");
    hoxiAPI.getLocalCLIQuota = async () => ({});
    reopenRefresh!.click();
    await frame();
    assertTrue(!!reopenRow?.textContent?.includes(t("models.cliQuotaUnknown")), "unavailable quota missing");
    assertTrue(!reopenRow?.textContent?.includes("%"), "failed refresh must not show exhaustion or a stale percentage");
    assertTrue(!triggerBtn.textContent?.includes("%"), "trigger must remain clean after failed refresh");
    results.push("Failed quota reads are clearly distinct from 0% remaining");
    const labels = (["effortAuto", "effortLow", "effortMedium", "effortHigh", "effortXHigh", "effortMax"] as const)
      .map((key) => t(`models.${key}`));
    const buttons = () => Array.from(document.querySelectorAll<HTMLButtonElement>("button[aria-pressed]"))
      .filter((button) => labels.includes(button.textContent?.trim() || ""));
    assertEqual(buttons().length, 6, "picker must render Auto plus all five reasoning levels");
    for (const option of [
      { level: "xhigh", label: t("models.effortXHigh") },
      { level: "max", label: t("models.effortMax") },
    ] as const) {
      const button = buttons().find((item) => item.textContent?.trim() === option.label);
      assertTrue(Boolean(button), `${option.level} button is missing`);
      const rect = button!.getBoundingClientRect();
      assertTrue(rect.width > 0 && rect.left >= 0 && rect.right <= innerWidth, `${option.level} must be visible`);
      button!.click();
      await frame();
      assertEqual(workspace.reasoningEffort, option.level, "selection must retain the requested level");
      assertEqual(button!.getAttribute("aria-pressed"), "true", "selected button must stay active");
      assertEqual(resolveEffectiveModelEffort(model, workspace.reasoningEffort), option.level, "dispatch must preserve selected effort");
      results.push(`loaded legacy Codex config: ${option.level} is visible, selectable and retained for dispatch`);
    }
  } finally {
    dispose();
    host.remove();
  }
  return results;
}
