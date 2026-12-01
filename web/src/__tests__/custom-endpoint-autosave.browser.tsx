import { render } from "solid-js/web";
import CustomEndpointTab from "../components/models/CustomEndpointTab";
import { ProviderConnectView } from "../components/models/ProviderConnectSubView";
import { t } from "../i18n";
import { hoxiAPI, runnerAPI } from "../services/api";
import {
  appSettings,
  openSettingsModal,
  requestCloseSettingsModal,
} from "../store/settings";
import { loadProviders } from "../store/workspace-providers";
import { setWorkspace, workspace } from "../store/workspace-state";
import { assertDeepEqual, assertEqual, assertTrue } from "./test-harness";
import "../styles.css";

const frame = () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
const tick = async (ms = 30) => {
  await new Promise<void>((resolve) => setTimeout(resolve, ms));
  await frame();
};

function findButtonByText(root: ParentNode, text: string): HTMLButtonElement | undefined {
  return Array.from(root.querySelectorAll<HTMLButtonElement>("button")).find((btn) =>
    btn.textContent?.includes(text)
  );
}

function findModelCheckbox(root: ParentNode, modelID: string): HTMLInputElement | undefined {
  const checkboxes = Array.from(root.querySelectorAll<HTMLInputElement>('input[type="checkbox"]'));
  return checkboxes.find((cb) => cb.closest("div")?.textContent?.includes(modelID));
}

function setInputValue(input: HTMLInputElement, value: string) {
  input.value = value;
  input.dispatchEvent(new Event("input", { bubbles: true }));
}

export async function runBrowserTest(): Promise<string[]> {
  window.fetch = async () =>
    new Response("{}", { headers: { "Content-Type": "application/json" } });

  let savedCalls: Array<{ pid: string; cfg: Record<string, any> }> = [];
  let storedHoxiProviders: Record<string, any> = {
    "my-relay": {
      name: "My Relay",
      npm: "@ai-sdk/openai-compatible",
      options: { baseURL: "https://relay.example/v1", apiKey: "sk-relay" },
      models: { "gpt-4o": { name: "GPT-4o", tool_call: true } },
    },
    other: {
      name: "Other",
      npm: "@ai-sdk/openai-compatible",
      options: { baseURL: "https://other.example/v1", apiKey: "sk-other" },
      models: { "claude-sonnet": { name: "Claude Sonnet", tool_call: true } },
    },
    deepseek: {
      name: "DeepSeek",
      npm: "@ai-sdk/openai-compatible",
      options: { baseURL: "https://api.deepseek.com/v1" },
      models: { "deepseek-chat": { name: "DeepSeek Chat", tool_call: true } },
    },
  };

  hoxiAPI.listProviders = async () => ({
    all: [
      {
        id: "deepseek",
        name: "DeepSeek",
        npm: "@ai-sdk/openai-compatible",
        options: { baseURL: "https://api.deepseek.com/v1" },
        models: { "deepseek-chat": { id: "deepseek-chat", name: "DeepSeek Chat" } },
      },
    ],
    connected: ["deepseek"],
    default: {},
  });
  hoxiAPI.getGlobalConfig = async () => ({});
  hoxiAPI.getProviderAuthMethods = async () => ({});
  hoxiAPI.getHoxiModelsConfig = async () => ({
    hoxiProviders: structuredClone(storedHoxiProviders),
    openCodeProviders: [],
    configPath: "test",
  });
  hoxiAPI.saveHoxiProviderConfig = async (pid: string, cfg: Record<string, any>) => {
    const plain = JSON.parse(JSON.stringify(cfg));
    savedCalls.push({ pid, cfg: plain });
    storedHoxiProviders = { ...storedHoxiProviders, [pid]: plain };
    return { ok: true, hoxiProviders: structuredClone(storedHoxiProviders), configPath: "test" };
  };
  hoxiAPI.fetchCustomProviderModels = async () => ({
    ok: true,
    models: [
      { id: "gpt-4o", name: "GPT-4o" },
      { id: "gpt-5", name: "GPT-5" },
    ],
  });
  hoxiAPI.testProviderModel = async () => ({ ok: true, latencyMs: 42 });
  hoxiAPI.getLocalCLIStatus = async () => ({ tools: [] });
  hoxiAPI.getMediaCapabilities = async () => ({ roles: {}, providers: [] } as any);
  runnerAPI.listModels = async () => ({ installed: false, available: false, models: [], default: "" });

  setWorkspace({
    activeSessionID: null,
    defaultAI: { model: { providerID: "other", modelID: "claude-sonnet" }, agent: "build", effort: "high" },
    recentModels: [{ providerID: "other", modelID: "claude-sonnet" }],
  });
  await loadProviders(true);

  const results: string[] = [];
  const host = document.createElement("div");
  host.style.cssText = "position:fixed;inset:0;display:flex;flex-direction:column;background:#111;";
  document.body.append(host);

  // Scenario 1: Editing existing custom provider auto-saves fetched models without clicking Save
  openSettingsModal("custom", "my-relay");
  let dispose = render(() => <CustomEndpointTab />, host);
  try {
    await tick();
    const fetchBtn = findButtonByText(host, t("models.fetchModels"));
    assertTrue(Boolean(fetchBtn), "Fetch Models button must exist");
    fetchBtn!.click();
    await tick();

    // FetchedModelsModal opens: select gpt-5 and click Verify & Add Selected
    const gpt5Box = findModelCheckbox(document, "gpt-5");
    assertTrue(Boolean(gpt5Box), "gpt-5 candidate checkbox must render in FetchedModelsModal");
    gpt5Box!.click();
    await frame();

    const verifyAddBtn = findButtonByText(document, t("models.verifyAndAddSelected", { count: 1 }));
    assertTrue(Boolean(verifyAddBtn), "Verify & Add Selected button must render");
    verifyAddBtn!.click();
    await tick(60);

    assertEqual(savedCalls.length, 1, "adding a model to an existing provider must auto-save once");
    assertEqual(savedCalls[0].pid, "my-relay");
    assertTrue(Boolean(savedCalls[0].cfg.models?.["gpt-5"]), "gpt-5 must be written in auto-save");
    assertDeepEqual(
      workspace.selectedModel,
      { providerID: "other", modelID: "claude-sonnet" },
      "auto-save must not hijack active workspace model"
    );
    assertTrue(
      document.body.textContent?.includes(t("models.autoSaved")) ?? false,
      "auto-saved status badge must be visible"
    );

    // Leaving settings immediately after auto-save must NOT show unsaved-changes dialog
    // First verify Escape closes only FetchedModelsModal and does not close settings.
    const escEvent = new KeyboardEvent("keydown", { key: "Escape", cancelable: true, bubbles: true });
    window.dispatchEvent(escEvent);
    await tick();
    assertTrue(escEvent.defaultPrevented, "Escape inside FetchedModelsModal must prevent outer shell close");
    assertTrue(appSettings.modalOpen, "settings modal must remain open after Escape closes FetchedModelsModal");

    requestCloseSettingsModal();
    await frame();
    assertTrue(!appSettings.modalOpen, "closing settings after auto-save must succeed without prompt");
    results.push("existing custom provider auto-saves fetched models without clicking Save and closes cleanly");

    // Scenario 2: Modifying Base URL on existing provider triggers unsaved guard with Save & Leave
    openSettingsModal("custom", "my-relay");
    await tick();
    const urlInput = Array.from(host.querySelectorAll<HTMLInputElement>("input")).find(
      (el) => el.value === "https://relay.example/v1"
    );
    assertTrue(Boolean(urlInput), "Base URL input must exist");
    setInputValue(urlInput!, "https://relay-v2.example/v1");
    await frame();

    savedCalls = [];
    requestCloseSettingsModal();
    await tick();
    assertTrue(appSettings.modalOpen, "dirty connection fields must block closing settings");
    assertTrue(
      document.body.textContent?.includes(t("models.unsavedChangesTitle")) ?? false,
      "unsaved changes dialog must appear"
    );

    const saveAndLeaveBtn = findButtonByText(document, t("models.saveAndLeave"));
    assertTrue(Boolean(saveAndLeaveBtn), "Save & Leave button must appear when form is valid");
    saveAndLeaveBtn!.click();
    await tick(60);
    assertEqual(savedCalls.length, 1, "Save & Leave must persist modified Base URL");
    assertEqual(savedCalls[0].cfg.options?.baseURL, "https://relay-v2.example/v1");
    assertTrue(!appSettings.modalOpen, "settings modal must close after Save & Leave succeeds");
    results.push("modified connection credentials trigger unsaved dialog and persist via Save & Leave");

    // Scenario 3: New custom provider draft does NOT auto-save and guards on leave
    savedCalls = [];
    openSettingsModal("custom", null);
    await tick();
    const inputs = Array.from(host.querySelectorAll<HTMLInputElement>("input"));
    const idInput = inputs.find((el) => el.placeholder === t("models.providerIdPlaceholder"));
    const newUrlInput = inputs.find((el) => el.placeholder.startsWith("http"));
    assertTrue(Boolean(idInput && newUrlInput), "new provider ID and URL inputs must exist");
    setInputValue(idInput!, "brand-new");
    setInputValue(newUrlInput!, "https://new.example/v1");
    await frame();

    findButtonByText(host, t("models.fetchModels"))!.click();
    await tick();
    findModelCheckbox(document, "gpt-5")!.click();
    await frame();
    findButtonByText(document, t("models.verifyAndAddSelected", { count: 1 }))!.click();
    await tick(60);

    assertEqual(savedCalls.length, 0, "new custom provider draft must NOT auto-save");
    findButtonByText(document, t("common.confirm"))!.click();
    await tick();

    requestCloseSettingsModal();
    await tick();
    assertTrue(appSettings.modalOpen, "new unsaved draft must prompt before closing");
    const discardBtn = findButtonByText(document, t("models.discardChanges"));
    assertTrue(Boolean(discardBtn), "Discard Changes button must appear");
    discardBtn!.click();
    await tick();
    assertTrue(!appSettings.modalOpen, "Discard Changes must close settings without saving");
    assertEqual(savedCalls.length, 0, "discarded draft must not persist");
    results.push("new custom provider stays draft until saved and prompts before discarding");
  } finally {
    dispose();
  }

  // Scenario 4: Connected preset provider quick-saves extra model on Verify & Add
  savedCalls = [];
  const deepseekProvider = workspace.providers.find((p) => p.id === "deepseek")!;
  dispose = render(
    () => <ProviderConnectView provider={deepseekProvider} connected={true} onBack={() => {}} />,
    host
  );
  try {
    await tick();
    const extraInput = Array.from(host.querySelectorAll<HTMLInputElement>("input")).find(
      (el) => el.placeholder === t("models.extraModelPlaceholder")
    );
    assertTrue(Boolean(extraInput), "extra model input must exist on ProviderConnectView");
    setInputValue(extraInput!, "deepseek-reasoner-v2");
    await frame();

    const quickAddBtn = findButtonByText(host, t("models.verifyAndAddModel"));
    assertTrue(Boolean(quickAddBtn), "connected preset provider must offer Verify & Add button");
    quickAddBtn!.click();
    await tick(60);

    assertEqual(savedCalls.length, 1, "Verify & Add must immediately save the extra model");
    assertEqual(savedCalls[0].pid, "deepseek");
    assertTrue(Boolean(savedCalls[0].cfg.models?.["deepseek-reasoner-v2"]), "extra model must be persisted");
    assertEqual(extraInput!.value, "", "extra model input should clear after quick-save");
    assertDeepEqual(
      workspace.selectedModel,
      { providerID: "other", modelID: "claude-sonnet" },
      "quick-saving extra model must preserve active workspace model"
    );
    results.push("connected preset provider verifies and immediately saves extra model without clicking Save & Connect");
  } finally {
    dispose();
    host.remove();
  }

  return results;
}
