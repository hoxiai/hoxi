import { reconcile, unwrap } from "solid-js/store";
import {
  buildHeadersMap,
  createModelAutoSaver,
  serializeConnectionFields,
  serializeModelDrafts,
  type ModelAutoSaveState,
} from "../components/models/custom-endpoint-helpers";
import { hoxiAPI, runnerAPI } from "../services/api";
import {
  connectProviderWithKey,
  saveCustomProvider,
} from "../store/provider-connections";
import { MASKED_SECRET } from "../store/workspace-providers";
import {
  appSettings,
  openSettingsModal,
  registerSettingsNavigationGuard,
  requestCloseSettingsModal,
  requestSettingsTab,
} from "../store/settings";
import { setWorkspace, workspace } from "../store/workspace-state";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

describe("custom endpoint auto-save & navigation guard", () => {
  it("preserveSelection keeps active model and recent list intact on custom provider model edits", async () => {
    const origHoxiAPI = { ...hoxiAPI };
    const origListRunnerModels = runnerAPI.listModels;
    const savedWorkspace = structuredClone(unwrap(workspace));

    let storedConfig: Record<string, any> = {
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
    };

    try {
      hoxiAPI.saveHoxiProviderConfig = async (pid: string, cfg: Record<string, any>) => {
        storedConfig = { ...storedConfig, [pid]: cfg };
        return { ok: true, hoxiProviders: storedConfig, configPath: "test" };
      };
      hoxiAPI.listProviders = async () => ({ all: [], default: {}, connected: [] });
      hoxiAPI.getGlobalConfig = async () => ({});
      hoxiAPI.getProviderAuthMethods = async () => ({});
      hoxiAPI.getHoxiModelsConfig = async () => ({
        hoxiProviders: storedConfig,
        openCodeProviders: [],
        configPath: "test",
      });
      hoxiAPI.getLocalCLIStatus = async () => ({ tools: [] });
      runnerAPI.listModels = async () => ({ installed: false, available: false, models: [], default: "" });
      hoxiAPI.getMediaCapabilities = async () => ({ roles: {}, providers: [] } as any);

      setWorkspace("hoxiProviders", storedConfig);
      setWorkspace("activeSessionID", null);
      setWorkspace("defaultAI", "model", { providerID: "other", modelID: "claude-sonnet" });
      setWorkspace("recentModels", [{ providerID: "other", modelID: "claude-sonnet" }]);

      // Adding a model to my-relay with preserveSelection: true must NOT switch away or touch recentModels.
      await saveCustomProvider({
        providerID: "my-relay",
        name: "My Relay",
        npm: "@ai-sdk/openai-compatible",
        baseURL: "https://relay.example/v1",
        apiKey: MASKED_SECRET,
        preserveExistingKey: true,
        models: [
          { id: "gpt-4o", name: "GPT-4o", reasoning: false, image: false, toolCall: true },
          { id: "gpt-5", name: "GPT-5", reasoning: true, image: false, toolCall: true },
        ],
        preserveSelection: true,
      });

      assertDeepEqual(workspace.selectedModel, { providerID: "other", modelID: "claude-sonnet" });
      assertDeepEqual(workspace.recentModels, [{ providerID: "other", modelID: "claude-sonnet" }]);
      assertTrue(Boolean(storedConfig["my-relay"]?.models?.["gpt-5"]), "new model must be persisted");

      // If active model belongs to my-relay and is removed, preserveSelection falls back to a remaining model.
      setWorkspace("defaultAI", "model", { providerID: "my-relay", modelID: "gpt-4o" });
      await saveCustomProvider({
        providerID: "my-relay",
        name: "My Relay",
        npm: "@ai-sdk/openai-compatible",
        baseURL: "https://relay.example/v1",
        apiKey: MASKED_SECRET,
        preserveExistingKey: true,
        models: [{ id: "gpt-5", name: "GPT-5", reasoning: true, image: false, toolCall: true }],
        preserveSelection: true,
      });
      assertDeepEqual(workspace.selectedModel, { providerID: "my-relay", modelID: "gpt-5" });

      // connectProviderWithKey preserveSelection registers an extra model without hijacking active model.
      setWorkspace("defaultAI", "model", { providerID: "other", modelID: "claude-sonnet" });
      await connectProviderWithKey({
        providerID: "my-relay",
        apiKey: "",
        customModelID: "gpt-5-mini",
        preserveSelection: true,
      });
      assertDeepEqual(workspace.selectedModel, { providerID: "other", modelID: "claude-sonnet" });
      assertTrue(Boolean(storedConfig["my-relay"]?.models?.["gpt-5-mini"]), "extra model must be saved");
    } finally {
      Object.assign(hoxiAPI, origHoxiAPI);
      runnerAPI.listModels = origListRunnerModels;
      setWorkspace(reconcile(savedWorkspace));
    }
  });

  it("serializes connection and model drafts without false dirty state on masked API keys", () => {
    const base = {
      providerID: "relay",
      displayName: "Relay",
      npmPkg: "@ai-sdk/openai-compatible",
      baseURL: "https://relay.example/v1",
      apiKey: MASKED_SECRET,
      preserveExistingKey: true,
      headers: [{ key: "X-Org", value: "acme" }],
    };
    const keyInitial = serializeConnectionFields(base);
    // Focusing masked input clears apiKey temporarily to ""; must still equal initial baseline.
    const keyFocused = serializeConnectionFields({
      ...base,
      apiKey: "",
      headers: [{ key: "X-Org", value: "acme" }, { key: "", value: "" }],
    });
    assertEqual(keyInitial, keyFocused);

    // Entering a real replacement key must mark connection dirty.
    const keyChanged = serializeConnectionFields({ ...base, apiKey: "sk-new-key" });
    assertTrue(keyChanged !== keyInitial, "new API key must alter connection key");

    assertDeepEqual(
      buildHeadersMap([
        { key: " X-Org ", value: " acme " },
        { key: "", value: "ignored" },
      ]),
      { "X-Org": "acme" }
    );

    const m1 = serializeModelDrafts([
      { id: "gpt-4o", name: "GPT-4o", reasoning: false, image: false, toolCall: true },
    ]);
    const m2 = serializeModelDrafts([
      { id: "gpt-4o", name: "GPT-4o", reasoning: true, image: false, toolCall: true },
    ]);
    assertTrue(m1 !== m2, "toggling reasoning capability must change modelsKey");
  });

  it("createModelAutoSaver serializes rapid edits, flushes pending debounces, and handles errors and resets", async () => {
    const persisted: string[][] = [];
    const statuses: ModelAutoSaveState["state"][] = [];
    let savedKey = "";
    let currentModels = ["m1"];
    let releaseFirst!: () => void;
    let firstBlocked = true;
    let shouldFail = false;

    const saver = createModelAutoSaver<string[]>({
      capturePayload: () => {
        const key = currentModels.join(",");
        if (key === savedKey) return null;
        return { data: [...currentModels], modelsKey: key };
      },
      persist: async (data) => {
        if (shouldFail) throw new Error("disk full");
        if (firstBlocked) {
          firstBlocked = false;
          await new Promise<void>((r) => {
            releaseFirst = r;
          });
        }
        persisted.push(data);
      },
      onSaved: (key) => {
        savedKey = key;
      },
      onStatusChange: (st) => statuses.push(st.state),
      formatError: (e) => (e instanceof Error ? e.message : String(e)),
      toggleDebounceMs: 25,
      textDebounceMs: 40,
      savedFadeMs: 0,
    });

    // 1. Immediate save starts and blocks in flight; second edit while in flight triggers serialized rerun.
    saver.schedule("immediate");
    assertTrue(saver.isInFlight(), "first immediate save should be in flight");
    currentModels = ["m1", "m2"];
    saver.schedule("immediate");
    assertEqual(persisted.length, 0);

    releaseFirst();
    await sleep(15);
    assertDeepEqual(persisted, [["m1"], ["m1", "m2"]]);
    assertEqual(savedKey, "m1,m2");
    assertEqual(statuses[statuses.length - 1], "saved");

    // 2. Rapid debounced toggles coalesce into a single persist call; flush persists immediately.
    currentModels = ["m1", "m2", "m3"];
    saver.schedule("debounced-toggle");
    assertTrue(saver.hasPendingTimer(), "debounced timer should be armed");
    currentModels = ["m1", "m2", "m3", "m4"];
    saver.schedule("debounced-toggle");
    saver.flush();
    await saver.waitForInFlight();
    assertDeepEqual(persisted[persisted.length - 1], ["m1", "m2", "m3", "m4"]);

    // 3. Error state preserves old savedKey and recovers cleanly on manual retry.
    shouldFail = true;
    currentModels = ["m1", "m2", "m3", "m4", "m5"];
    saver.schedule("immediate");
    await saver.waitForInFlight();
    assertEqual(statuses[statuses.length - 1], "error");
    assertEqual(savedKey, "m1,m2,m3,m4");

    shouldFail = false;
    saver.runNow();
    await saver.waitForInFlight();
    assertEqual(savedKey, "m1,m2,m3,m4,m5");
    assertEqual(statuses[statuses.length - 1], "saved");

    // 4. Switching provider (reset) while previous save is in flight ignores stale response
    //    yet still runs a newly scheduled save for the new provider.
    let releaseProviderA!: () => void;
    let providerASaved = false;
    const providerBPersists: string[] = [];
    let activeProvider = "A";
    let keyByProvider: Record<string, string> = { A: "a0", B: "b0" };
    let draftByProvider: Record<string, string> = { A: "a1", B: "b0" };

    const multiSaver = createModelAutoSaver<{ pid: string; val: string }>({
      capturePayload: () => {
        const pid = activeProvider;
        const val = draftByProvider[pid];
        if (val === keyByProvider[pid]) return null;
        return { data: { pid, val }, modelsKey: `${pid}:${val}` };
      },
      persist: async ({ pid, val }) => {
        if (pid === "A") {
          await new Promise<void>((r) => {
            releaseProviderA = r;
          });
          providerASaved = true;
        } else {
          providerBPersists.push(val);
        }
      },
      onSaved: (mk) => {
        const [pid, val] = mk.split(":");
        keyByProvider[pid] = val;
      },
      onStatusChange: () => {},
      formatError: String,
      savedFadeMs: 0,
    });

    multiSaver.schedule("immediate"); // Starts provider A save in flight
    activeProvider = "B";
    multiSaver.reset(); // Switch form to provider B
    draftByProvider.B = "b1";
    multiSaver.schedule("immediate"); // Queues provider B save while A is still in flight
    releaseProviderA();
    await sleep(20);

    assertTrue(providerASaved, "provider A write should still finish");
    assertEqual(keyByProvider.A, "a0"); // Stale A completion did not clobber onSaved after reset
    assertDeepEqual(providerBPersists, ["b1"]);
    assertEqual(keyByProvider.B, "b1");

    // 5. flush() while another persist is in flight chains cleanly so waitForInFlight()
    //    awaits the flushed write with zero concurrent overlap and updates savedKey.
    let releaseOverlapFirst!: () => void;
    let activeWrites = 0;
    let maxConcurrentWrites = 0;
    const flushOrder: string[] = [];
    let flushSaved = "s0";
    let flushDraft = "s1";

    const flushSaver = createModelAutoSaver<string>({
      capturePayload: () =>
        flushDraft === flushSaved ? null : { data: flushDraft, modelsKey: flushDraft },
      persist: async (val) => {
        activeWrites++;
        maxConcurrentWrites = Math.max(maxConcurrentWrites, activeWrites);
        try {
          if (val === "s1") {
            await new Promise<void>((r) => {
              releaseOverlapFirst = r;
            });
          }
          flushOrder.push(val);
        } finally {
          activeWrites--;
        }
      },
      onSaved: (mk) => {
        flushSaved = mk;
      },
      onStatusChange: () => {},
      formatError: String,
      toggleDebounceMs: 50,
      savedFadeMs: 0,
    });

    flushSaver.schedule("immediate");
    assertTrue(flushSaver.isInFlight(), "s1 persist should be in flight");
    flushDraft = "s2";
    flushSaver.schedule("debounced-toggle");
    flushSaver.flush();
    releaseOverlapFirst();
    await flushSaver.waitForInFlight();

    assertEqual(maxConcurrentWrites, 1);
    assertDeepEqual(flushOrder, ["s1", "s2"]);
    assertEqual(flushSaved, "s2");

    saver.dispose();
    multiSaver.dispose();
    flushSaver.dispose();
  });

  it("settings navigation guard intercepts close and tab switch until confirmed", () => {
    openSettingsModal("custom", "my-relay");
    assertTrue(appSettings.modalOpen);
    assertEqual(appSettings.activeTab, "custom");

    let pendingProceed: (() => void) | null = null;
    const unregister = registerSettingsNavigationGuard((proceed) => {
      pendingProceed = proceed;
      return false;
    });

    try {
      requestSettingsTab("providers", null);
      assertEqual(appSettings.activeTab, "custom");
      assertTrue(pendingProceed !== null, "tab switch should be intercepted");

      pendingProceed!();
      assertEqual(appSettings.activeTab, "providers");

      pendingProceed = null;
      requestCloseSettingsModal();
      assertTrue(appSettings.modalOpen, "close should be intercepted");
      pendingProceed!();
      assertTrue(!appSettings.modalOpen, "confirmed close should close settings");
    } finally {
      unregister();
    }

    openSettingsModal("custom", null);
    requestCloseSettingsModal();
    assertTrue(!appSettings.modalOpen, "unregistered guard must allow direct close");
  });

  it("saveCustomProvider preserves options.codexDirect marker when renaming an imported Codex Direct provider", async () => {
    const origHoxiAPI = { ...hoxiAPI };
    const origListRunnerModels = runnerAPI.listModels;
    const savedWorkspace = structuredClone(unwrap(workspace));

    let storedConfig: Record<string, any> = {
      openai: {
        name: "OpenAI Codex (Local)",
        npm: "@ai-sdk/openai",
        options: { defaultModel: "gpt-5-codex", codexDirect: true },
        models: { "gpt-5-codex": { name: "GPT-5 Codex", tool_call: true } },
      },
    };

    try {
      hoxiAPI.saveHoxiProviderConfig = async (pid: string, cfg: Record<string, any>) => {
        storedConfig = { ...storedConfig, [pid]: cfg };
        return { ok: true, hoxiProviders: storedConfig, configPath: "test" };
      };
      hoxiAPI.listProviders = async () => ({ all: [], default: {}, connected: [] });
      hoxiAPI.getGlobalConfig = async () => ({});
      hoxiAPI.getProviderAuthMethods = async () => ({});
      hoxiAPI.getHoxiModelsConfig = async () => ({
        hoxiProviders: storedConfig,
        openCodeProviders: [],
        configPath: "test",
      });
      hoxiAPI.getLocalCLIStatus = async () => ({ tools: [] });
      runnerAPI.listModels = async () => ({ installed: false, available: false, models: [], default: "" });
      hoxiAPI.getMediaCapabilities = async () => ({ roles: {}, providers: [] } as any);

      setWorkspace("hoxiProviders", storedConfig);
      await saveCustomProvider({
        providerID: "openai",
        name: "My Renamed Codex",
        npm: "@ai-sdk/openai",
        baseURL: "",
        apiKey: "",
        models: [{ id: "gpt-5-codex", name: "GPT-5 Codex", reasoning: true, image: false, toolCall: true }],
        preserveSelection: true,
      });

      assertEqual(storedConfig.openai?.name, "My Renamed Codex");
      assertEqual(storedConfig.openai?.options?.codexDirect, true);
    } finally {
      Object.assign(hoxiAPI, origHoxiAPI);
      runnerAPI.listModels = origListRunnerModels;
      setWorkspace(reconcile(savedWorkspace));
    }
  });
});
