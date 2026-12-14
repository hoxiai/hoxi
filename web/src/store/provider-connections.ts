// web/src/store/provider-connections.ts
import { createStore } from "solid-js/store";
import { t } from "../i18n";
import {
  hoxiAPI,
  isRunnerAuthMode,
  runnerAPI,
  type LocalCLIStatusItem,
  type ProviderAuthAuthorization,
} from "../services/api";
import { errorMessageOf } from "../services/http";
import type { ProviderMcpOAuthPollResponse } from "../services/platform-api";
import { desktopAuth, desktopAuthGeneration } from "./auth-state";
import { disposeOpenCodeInstance, patchGlobalConfig } from "./global-config";
import {
  AUTO_PROVIDER_ID,
  inferDedicatedMediaModality,
  inferProviderNpmFromEndpoint,
  isModelFree,
  isNonChatUtilityModelID,
  isNonThinkingGeminiModelID,
  supportsMultimodalImageEditModelID,
  type FreeTierGuideItem,
} from "./auto-models";
import {
  normalizeModelCapabilities,
  type ImageTranslateOutputMode,
  type ModelCapability,
} from "./model-capabilities";
import { ensureLocalCLIStatusLoaded, localCLIStatusItems, setLocalCLIStatusItems } from "./handoff";
import { refreshMediaCapabilities } from "./media-options";
import { parseModelString, updateSessionAI } from "./session-ai";
import {
  loadAgents,
  loadProviders,
  MASKED_SECRET,
  pushRecentModel,
  selectDefaultModel,
  selectModel,
  selectProviderModelPreservingBusySession,
  shouldAutoSelectProvisionedModel,
} from "./workspace-providers";
import {
  OFFICIAL_PROVIDER_ID,
  SELECTED_MODEL_KEY,
  workspace,
  writeStorageJSON,
  type SelectedModel,
} from "./workspace-state";

export type CustomModelCategory =
  | "chat"
  | "image"
  | "image_translate"
  | "video"
  | "audio"
  | "music"
  | "sound"
  | "embedding";

export interface CustomProviderModelDraft {
  id: string;
  name: string;
  reasoning: boolean;
  image: boolean;
  toolCall?: boolean;
  pdf?: boolean;
  media?: boolean;
  category?: CustomModelCategory;
  modality?: string;
  capabilityTags?: ModelCapability[];
  imageTranslateOutputModes?: ImageTranslateOutputMode[];
  free?: boolean;
}

export interface SaveCustomProviderInput {
  providerID: string;
  name: string;
  npm: string;
  baseURL: string;
  apiKey?: string;
  preserveExistingKey?: boolean;
  headers?: Record<string, string>;
  models: CustomProviderModelDraft[];
  /** Persist config without switching the active session model unless it was removed. */
  preserveSelection?: boolean;
}

function normalizeModelIDForProtocol(rawID: string, npm: string): string {
  const trimmed = rawID.trim();
  if (!trimmed) return "";
  if (npm.toLowerCase().includes("google") || npm.toLowerCase().includes("gemini")) {
    return trimmed.replace(/^models\//i, "").trim();
  }
  return trimmed;
}

export async function connectProviderWithKey(opts: {
  providerID: string;
  apiKey: string;
  baseURL?: string;
  customName?: string;
  customModelID?: string;
  /** Persist without switching the active model unless no model is currently selected. */
  preserveSelection?: boolean;
}): Promise<void> {
  const pid = opts.providerID.trim();
  const key = opts.apiKey.trim();
  if (key) await hoxiAPI.setProviderAuth(pid, key);

  const existingProvider = workspace.hoxiProviders?.[pid] ?? {};
  const resolvedNpm =
    inferProviderNpmFromEndpoint(pid, opts.baseURL || existingProvider?.options?.baseURL) ||
    existingProvider.npm ||
    "@ai-sdk/openai-compatible";
  const normalizedCustomModelID = opts.customModelID
    ? normalizeModelIDForProtocol(opts.customModelID, resolvedNpm)
    : "";

  if (opts.baseURL?.trim() || normalizedCustomModelID) {
    const updatedProvider: Record<string, any> = {
      ...existingProvider,
      ...(opts.customName ? { name: opts.customName.trim() } : {}),
      ...(normalizedCustomModelID
        ? {
            npm: resolvedNpm,
            models: {
              ...(existingProvider.models || {}),
              [normalizedCustomModelID]: (() => {
                const mid = normalizedCustomModelID;
                const isImgGen = inferDedicatedMediaModality(mid) === "image";
                const allowImgIn = isImgGen
                  ? supportsMultimodalImageEditModelID(mid)
                  : !isNonChatUtilityModelID(mid);
                return {
                  name: mid,
                  attachment: allowImgIn,
                  reasoning:
                    !isImgGen && !isNonChatUtilityModelID(mid) && !isNonThinkingGeminiModelID(mid),
                  modalities: {
                    input: allowImgIn ? ["text", "image"] : ["text"],
                    output: isImgGen ? ["text", "image"] : ["text"],
                  },
                };
              })(),
            },
          }
        : {}),
      ...(opts.baseURL?.trim()
        ? { options: { ...(existingProvider.options || {}), baseURL: opts.baseURL.trim() } }
        : {}),
    };
    await hoxiAPI.saveHoxiProviderConfig(pid, updatedProvider);
  } else {
    await hoxiAPI.disposeGlobal().catch(() => {});
  }

  await Promise.all([
    loadProviders(),
    ensureLocalCLIStatusLoaded(true),
  ]);
  void refreshMediaCapabilities();

  if (opts.preserveSelection) {
    if (!workspace.selectedModel) {
      const fallbackID =
        normalizedCustomModelID ||
        workspace.defaultModels[pid] ||
        Object.keys(workspace.providers.find((p) => p.id === pid)?.models || {})[0];
      if (fallbackID) {
        selectProviderModelPreservingBusySession({ providerID: pid, modelID: fallbackID });
      }
    }
  } else if (normalizedCustomModelID) {
    selectProviderModelPreservingBusySession({ providerID: pid, modelID: normalizedCustomModelID });
  } else if (!workspace.selectedModel) {
    const prov = workspace.providers.find((p) => p.id === pid);
    const defModel = workspace.defaultModels[pid] || Object.keys(prov?.models || {})[0];
    if (defModel) selectProviderModelPreservingBusySession({ providerID: pid, modelID: defModel });
  }
}

export async function saveCustomProvider(input: SaveCustomProviderInput): Promise<void> {
  const pid = input.providerID.trim();
  const previous = workspace.hoxiProviders?.[pid] ?? workspace.globalConfig?.provider?.[pid] ?? {};
  const effectiveNpm = input.npm || inferProviderNpmFromEndpoint(pid, input.baseURL) || "@ai-sdk/openai-compatible";

  const previousMediaModels =
    previous?.mediaModels && typeof previous.mediaModels === "object"
      ? (previous.mediaModels as Record<string, unknown>)
      : {};
  const nextModels: Record<string, any> = {};
  const nextMediaModels: Record<string, any> = {};
  let firstChatModelID: string | undefined;
  let firstSessionModelID: string | undefined;
  for (const m of input.models) {
    const mid = normalizeModelIDForProtocol(m.id, effectiveNpm);
    if (!mid) continue;
    const normalizedCaps = normalizeModelCapabilities({
      modelID: mid,
      modality: m.modality,
      category: m.category,
      capabilities: m.capabilityTags,
      imageTranslateOutputModes: m.imageTranslateOutputModes,
      attachment: m.image,
      supportsImageInput: m.image,
    });
    const inferredCat: CustomModelCategory =
      m.category ||
      (normalizedCaps.capabilities.includes("image_translate")
        ? "image_translate"
        : normalizedCaps.capabilities.includes("image_generate") ||
          normalizedCaps.capabilities.includes("image_edit")
        ? "image"
        : normalizedCaps.capabilities.includes("video")
        ? "video"
        : normalizedCaps.capabilities.includes("music")
        ? "music"
        : normalizedCaps.capabilities.includes("sound")
        ? "sound"
        : normalizedCaps.capabilities.includes("tts") || normalizedCaps.capabilities.includes("asr")
        ? "audio"
        : normalizedCaps.capabilities.includes("embedding") || normalizedCaps.capabilities.includes("rerank")
        ? "embedding"
        : "chat");
    const isImgGen = inferredCat === "image";
    const isVideoGen = inferredCat === "video";
    const isUtility = inferredCat !== "chat";
    const allowTools = isUtility ? false : m.toolCall !== false;
    const allowReasoning = isUtility ? false : Boolean(m.reasoning);
    const allowImg = Boolean(m.image);
    const allowPdf = !isUtility && Boolean(m.pdf);
    const allowMedia = !isUtility && Boolean(m.media);
    const inputMods = ["text"];
    if (allowImg) inputMods.push("image");
    if (allowPdf) inputMods.push("pdf");
    if (allowMedia) inputMods.push("audio", "video");
    const outputMods = isImgGen ? ["text", "image"] : isVideoGen ? ["video"] :
      inferredCat === "music" || inferredCat === "sound" ? ["audio"] : ["text"];
    const modelEntry = {
      name: (m.name || mid).trim(),
      category: inferredCat,
      ...(m.modality ? { modality: m.modality } : {}),
      capabilityTags: normalizedCaps.capabilities,
      ...(normalizedCaps.imageTranslate?.outputModes?.length
        ? { imageTranslate: { outputModes: normalizedCaps.imageTranslate.outputModes } }
        : {}),
      tool_call: allowTools,
      attachment: Boolean(allowImg || allowPdf || allowMedia),
      reasoning: allowReasoning,
      capabilities: {
        toolcall: allowTools,
        reasoning: allowReasoning,
        attachment: Boolean(allowImg || allowPdf || allowMedia),
        input: {
          text: true,
          image: allowImg,
          pdf: allowPdf,
          audio: allowMedia,
          video: allowMedia,
        },
      },
      modalities: {
        input: inputMods,
        output: outputMods,
      },
    };
    const isPureMediaOrUtility =
      inferredCat === "image_translate" ||
      inferredCat === "embedding" ||
      inferredCat === "audio" ||
      inferredCat === "music" ||
      inferredCat === "sound" ||
      normalizedCaps.capabilities.length === 0 ||
      (inferredCat !== "chat" && mid in previousMediaModels);
    if (isPureMediaOrUtility) {
      nextMediaModels[mid] = modelEntry;
    } else {
      nextModels[mid] = modelEntry;
      if (!firstChatModelID && normalizedCaps.capabilities.includes("chat")) {
        firstChatModelID = mid;
      } else if (!firstSessionModelID && (isImgGen || isVideoGen)) {
        firstSessionModelID = mid;
      }
    }
  }

  const nextHeaders: Record<string, string> = {};
  if (input.headers) {
    for (const [k, v] of Object.entries(input.headers)) {
      if (k.trim() && v.trim()) nextHeaders[k.trim()] = v.trim();
    }
  }

  const nextOptions: Record<string, any> = { baseURL: input.baseURL.trim() };
  if (previous?.options?.codexDirect === true) nextOptions.codexDirect = true;
  if (Object.keys(nextHeaders).length > 0) nextOptions.headers = nextHeaders;

  const rawKey = (input.apiKey ?? "").trim();
  if (rawKey && rawKey !== MASKED_SECRET) {
    nextOptions.apiKey = rawKey;
    if (/^\{env:[^}]+\}$/.test(rawKey)) {
      await hoxiAPI.removeProviderAuth(pid).catch(() => {});
    } else {
      const primaryKey =
        rawKey
          .split(/[\s,;\n]+/)
          .map((s) => s.trim())
          .find(Boolean) || rawKey;
      await hoxiAPI.setProviderAuth(pid, primaryKey).catch(() => {});
    }
  } else if (input.preserveExistingKey && typeof previous?.options?.apiKey === "string") {
    nextOptions.apiKey = previous.options.apiKey;
  } else if (!rawKey && !input.preserveExistingKey) {
    await hoxiAPI.removeProviderAuth(pid).catch(() => {});
  }

  await hoxiAPI.saveHoxiProviderConfig(pid, {
    name: input.name.trim() || pid,
    npm: effectiveNpm,
    options: nextOptions,
    models: nextModels,
    ...(Object.keys(nextMediaModels).length > 0 ? { mediaModels: nextMediaModels } : {}),
  });
  await Promise.all([
    loadProviders(),
    ensureLocalCLIStatusLoaded(true),
  ]);
  void refreshMediaCapabilities();

  const primarySelectableID = firstChatModelID || firstSessionModelID;
  const cur = workspace.selectedModel;
  if (input.preserveSelection) {
    if (!cur && primarySelectableID) {
      selectProviderModelPreservingBusySession({ providerID: pid, modelID: primarySelectableID });
    } else if (cur?.providerID === pid && !nextModels[cur.modelID]) {
      if (primarySelectableID) {
        selectProviderModelPreservingBusySession({ providerID: pid, modelID: primarySelectableID });
      } else {
        reconcileSelectionAfterProviderDisconnect([pid]);
      }
    }
  } else if (primarySelectableID) {
    if (!cur || cur.providerID === pid) {
      const targetModelID =
        cur?.providerID === pid && nextModels[cur.modelID] ? cur.modelID : primarySelectableID;
      selectProviderModelPreservingBusySession({ providerID: pid, modelID: targetModelID });
    } else {
      pushRecentModel({ providerID: pid, modelID: primarySelectableID });
    }
  } else if (cur?.providerID === pid && !nextModels[cur.modelID]) {
    reconcileSelectionAfterProviderDisconnect([pid]);
  }
}

function pickFallbackConnectedModel(excludedProviderIDs: ReadonlySet<string>): SelectedModel | null {
  if (desktopAuth.isLoggedIn && !excludedProviderIDs.has(OFFICIAL_PROVIDER_ID)) {
    const official = workspace.providers.find((p) => p.id === OFFICIAL_PROVIDER_ID);
    const officialModel = official ? Object.keys(official.models || {})[0] : undefined;
    if (official && officialModel) {
      return { providerID: OFFICIAL_PROVIDER_ID, modelID: officialModel };
    }
  }
  const disabledSet = new Set<string>(
    Array.isArray(workspace.globalConfig?.disabled_providers)
      ? workspace.globalConfig.disabled_providers
      : []
  );
  for (const pid of workspace.connectedProviders) {
    if (!pid || pid === AUTO_PROVIDER_ID || excludedProviderIDs.has(pid) || disabledSet.has(pid)) {
      continue;
    }
    if (pid === "opencode" && !workspace.hoxiProviders?.[pid] && !workspace.globalConfig?.provider?.[pid]) {
      continue;
    }
    const prov = workspace.providers.find((p) => p.id === pid);
    const defModel = workspace.defaultModels[pid];
    if (prov && defModel && prov.models?.[defModel]) {
      return { providerID: pid, modelID: defModel };
    }
    const firstKey = prov?.models ? Object.keys(prov.models)[0] : undefined;
    if (prov && firstKey) {
      return { providerID: pid, modelID: firstKey };
    }
  }
  return null;
}

function reconcileSelectionAfterProviderDisconnect(providerIDs: readonly string[]): void {
  const removed = new Set(providerIDs.map((id) => id.trim()).filter(Boolean));
  if (removed.size === 0) return;
  const fallback = pickFallbackConnectedModel(removed);
  if (workspace.defaultAI.model && removed.has(workspace.defaultAI.model.providerID)) {
    if (fallback) {
      selectDefaultModel(fallback);
    } else {
      updateSessionAI({ model: null }, null);
      writeStorageJSON(SELECTED_MODEL_KEY, null);
    }
  }
  if (workspace.selectedModel && removed.has(workspace.selectedModel.providerID)) {
    if (fallback) {
      selectProviderModelPreservingBusySession(fallback);
    } else if (workspace.activeSessionID) {
      updateSessionAI({ model: null }, workspace.activeSessionID);
    }
  }
}

export async function disconnectProvider(providerID: string): Promise<void> {
  const pid = providerID.trim();
  if (!pid) return;
  await hoxiAPI.disconnectProvider(pid);
  await Promise.all([
    loadProviders(true),
    ensureLocalCLIStatusLoaded(true),
  ]);
  void refreshMediaCapabilities();
  reconcileSelectionAfterProviderDisconnect([pid]);
}

export async function toggleDisabledProvider(providerID: string, disabled: boolean): Promise<void> {
  const currentCfg: Record<string, any> = await hoxiAPI.getGlobalConfig().catch(() => ({}));
  const currentList: string[] = Array.isArray(currentCfg?.disabled_providers) ? currentCfg.disabled_providers : [];
  const nextList = disabled
    ? Array.from(new Set([...currentList, providerID]))
    : currentList.filter((id) => id !== providerID);

  await hoxiAPI.updateGlobalConfig({ disabled_providers: nextList });
  await hoxiAPI.disposeGlobal().catch(() => {});
  await loadProviders();
  void refreshMediaCapabilities();
}

export type FreeOpenCodeSetupPhase = "idle" | "checking" | "installing" | "loading" | "error";

export interface FreeOpenCodeSetupState {
  phase: FreeOpenCodeSetupPhase;
  error: string | null;
}

export const [freeOpenCodeSetupState, setFreeOpenCodeSetupState] =
  createStore<FreeOpenCodeSetupState>({
    phase: "idle",
    error: null,
  });

export interface FreeOpenCodeSetupResult {
  providerID: "opencode";
  modelID: string;
  installedNow: boolean;
  freeCount: number;
}

let inFlightFreeOpenCodeSetup: Promise<FreeOpenCodeSetupResult> | null = null;

export function clearFreeOpenCodeSetupError(): void {
  if (freeOpenCodeSetupState.phase === "error" || freeOpenCodeSetupState.error) {
    setFreeOpenCodeSetupState({ phase: "idle", error: null });
  }
}

/**
 * Ensures OpenCode CLI is available (reusing an existing local binary or
 * installing Hoxi's SHA-256-pinned binary when absent), refreshes provider
 * catalogs, and selects a ready-to-use free (0x) OpenCode model.
 */
export async function enableFreeOpenCodeModels(): Promise<FreeOpenCodeSetupResult> {
  if (inFlightFreeOpenCodeSetup) {
    return inFlightFreeOpenCodeSetup;
  }
  const run = async (): Promise<FreeOpenCodeSetupResult> => {
    setFreeOpenCodeSetupState({ phase: "checking", error: null });
    try {
      const disabledList = Array.isArray(workspace.globalConfig?.disabled_providers)
        ? workspace.globalConfig.disabled_providers
        : [];
      if (disabledList.includes("opencode")) {
        await toggleDisabledProvider("opencode", false);
      }

      const probe = await runnerAPI.listModels("opencode", true).catch(() => null);
      const alreadyInstalled = Boolean(probe?.installed ?? probe?.available);
      let installedNow = false;
      if (!alreadyInstalled) {
        setFreeOpenCodeSetupState({ phase: "installing", error: null });
        await hoxiAPI.installEngine(false);
        installedNow = true;
      }

      setFreeOpenCodeSetupState({ phase: "loading", error: null });
      await Promise.allSettled([
        loadProviders(true),
        ensureLocalCLIStatusLoaded(true),
      ]);

      const ocProv = workspace.providers.find((p) => p.id === "opencode");
      const entries = Object.entries(ocProv?.models || {});
      const freeEntries = entries.filter(([mID, mInfo]) => isModelFree("opencode", mID, mInfo));
      const defaultOCModel = workspace.defaultModels.opencode;
      const chosenID =
        freeEntries[0]?.[0] ||
        (defaultOCModel && ocProv?.models?.[defaultOCModel] ? defaultOCModel : undefined) ||
        entries[0]?.[0];

      if (!chosenID) {
        throw new Error(t("models.freeSetupNoModelsError"));
      }

      const target: SelectedModel = { providerID: "opencode", modelID: chosenID };
      if (!workspace.defaultAI.model) {
        selectDefaultModel(target);
      }
      selectProviderModelPreservingBusySession(target);
      setFreeOpenCodeSetupState({ phase: "idle", error: null });
      return {
        providerID: "opencode",
        modelID: chosenID,
        installedNow,
        freeCount: freeEntries.length,
      };
    } catch (err) {
      const message = errorMessageOf(err, t("models.freeSetupFailed"));
      setFreeOpenCodeSetupState({ phase: "error", error: message });
      throw err;
    } finally {
      inFlightFreeOpenCodeSetup = null;
    }
  };
  inFlightFreeOpenCodeSetup = run();
  return inFlightFreeOpenCodeSetup;
}

/** Installs the pinned engine when missing, or restarts the supervised daemon. */
export async function installOpenCodeEngine(restart = false): Promise<void> {
  await hoxiAPI.installEngine(restart);
  await Promise.allSettled([
    loadProviders(true),
    loadAgents(workspace.rootDir || undefined),
  ]);
}

/** Reloads provider configs, external CLI runner catalogs, and agent definitions. */
export async function reloadRuntimeCatalogs(): Promise<void> {
  await Promise.allSettled([
    loadProviders(true),
    loadAgents(workspace.rootDir || undefined),
    ensureLocalCLIStatusLoaded(true),
  ]);
}

export function authorizeProviderOAuth(
  providerID: string,
  method: number
): Promise<ProviderAuthAuthorization> {
  return hoxiAPI.authorizeProviderOAuth(providerID, method, undefined, workspace.rootDir || undefined);
}

/** Finishes an OAuth flow, restarts OpenCode so it loads the credential, and reloads providers. */
export async function completeProviderOAuth(providerID: string, method: number, code?: string): Promise<void> {
  await hoxiAPI.completeProviderOAuth(providerID, method, code, workspace.rootDir || undefined);
  await disposeOpenCodeInstance().catch(() => {});
  await loadProviders();
}

export async function updateGlobalModelConfig(patch: Record<string, any>): Promise<void> {
  await patchGlobalConfig(patch);
  if (typeof patch.model === "string") {
    const parsed = parseModelString(patch.model);
    if (parsed) selectDefaultModel(parsed);
  }
  if (patch.agent && typeof patch.agent === "object") {
    const active = workspace.activeMode;
    if (active && patch.agent[active] !== undefined) {
      const nextAgentModel = patch.agent[active]?.model;
      if (typeof nextAgentModel === "string" && nextAgentModel) {
        const parsed = parseModelString(nextAgentModel);
        if (parsed) selectModel(parsed, false);
      } else if (nextAgentModel === null || nextAgentModel === "") {
        if (workspace.defaultAI.model) {
          selectModel(workspace.defaultAI.model, false);
        }
      }
    }
  }
}

export async function applyFreeTierGuideProvider(item: FreeTierGuideItem): Promise<void> {
  if (!item.customMode || !item.baseURL) return;
  if (workspace.hoxiProviders?.[item.providerID]) return;
  const modelsObj: Record<string, any> = {};
  for (const m of item.defaultModels || []) {
    modelsObj[m.id] = {
      name: m.name,
      reasoning: m.reasoning,
      cost: m.free ? { input: 0, output: 0 } : undefined,
    };
  }
  try {
    await hoxiAPI.saveHoxiProviderConfig(item.providerID, {
      name: item.title || (item.providerID === "siliconflow" ? "SiliconFlow" : item.providerID),
      npm: "@ai-sdk/openai-compatible",
      options: { baseURL: item.baseURL },
      models: modelsObj,
    });
    await loadProviders();
  } catch {
    /* ignore */
  }
}

export async function syncLocalCLIModel(
  tool: LocalCLIStatusItem,
  options?: { overwrite?: boolean }
) {
  const sessionID = workspace.activeSessionID;
  const directory = workspace.rootDir;
  const authGeneration = desktopAuthGeneration();
  const isRunner = isRunnerAuthMode(tool.authMode);
  let providerID = tool.providerID;
  if (!isRunner) {
    const result = await hoxiAPI.importLocalCLI(
      tool.id,
      options?.overwrite ? { overwrite: true } : undefined
    );
    if (!result.ok) throw new Error(result.error || t("common.error"));
    providerID = result.providerID;
  }
  await loadProviders(true);
  const status = await hoxiAPI.getLocalCLIStatus();
  setLocalCLIStatusItems(status.tools || []);
  if (workspace.activeSessionID !== sessionID || workspace.rootDir !== directory || desktopAuthGeneration() !== authGeneration) {
    return status;
  }
  const current = status.tools.find((item) => item.id === tool.id);
  const modelID = current?.defaultModel || workspace.defaultModels[providerID] || current?.models?.[0];
  if (!modelID || !workspace.providers.some((p) => p.id === providerID && (!isRunner || p.source === "runner") && p.models?.[modelID])) {
    throw new Error(t("leftNav.handoffCliModelUnavailable", { model: modelID || tool.name }));
  }
  const disabledList = Array.isArray(workspace.globalConfig?.disabled_providers)
    ? workspace.globalConfig.disabled_providers
    : [];
  if (disabledList.includes(providerID)) {
    await toggleDisabledProvider(providerID, false);
    if (workspace.activeSessionID !== sessionID || workspace.rootDir !== directory || desktopAuthGeneration() !== authGeneration) {
      return status;
    }
  }
  selectProviderModelPreservingBusySession({ providerID, modelID });
  return status;
}

export async function disconnectLocalCLIModel(
  tool: LocalCLIStatusItem
): Promise<LocalCLIStatusItem[]> {
  if (isRunnerAuthMode(tool.authMode)) {
    return ensureLocalCLIStatusLoaded(true);
  }
  const res = await hoxiAPI.disconnectLocalCLI(tool.id);
  if (!res.ok) {
    throw new Error(res.error || t("models.disconnectFailed"));
  }
  await Promise.all([
    loadProviders(true),
    ensureLocalCLIStatusLoaded(true),
  ]);
  const removedIDs =
    Array.isArray(res.disconnected) && res.disconnected.length > 0
      ? res.disconnected
      : [tool.providerID];
  reconcileSelectionAfterProviderDisconnect(removedIDs);
  return localCLIStatusItems();
}

export interface ProviderMcpOAuthUIState {
  authorizingProviderID: string | null;
  pendingState: string | null;
  authURL: string | null;
  error: string | null;
}

export const [providerMcpOAuthState, setProviderMcpOAuthState] = createStore<ProviderMcpOAuthUIState>({
  authorizingProviderID: null,
  pendingState: null,
  authURL: null,
  error: null,
});

let activeMcpOAuthRunID = 0;

export function cancelProviderMcpOAuth(): void {
  activeMcpOAuthRunID++;
  setProviderMcpOAuthState({ authorizingProviderID: null, pendingState: null, authURL: null, error: null });
}

export async function connectProviderWithMcpOAuth(opts: {
  providerID: string;
  providerName?: string;
  siteURL?: string;
  baseURL?: string;
  recommendedModels?: string[];
}): Promise<ProviderMcpOAuthPollResponse | null> {
  const pid = (opts.providerID || "hoxi-gateway").trim();
  const runID = ++activeMcpOAuthRunID;
  setProviderMcpOAuthState({ authorizingProviderID: pid, pendingState: null, authURL: null, error: null });

  try {
    const startRes = await hoxiAPI.startProviderMcpOAuth({
      providerId: pid,
      providerName: opts.providerName || pid,
      siteUrl: opts.siteURL,
      baseUrl: opts.baseURL,
      recommendedModels: opts.recommendedModels,
    });
    if (runID !== activeMcpOAuthRunID) return null;
    setProviderMcpOAuthState({ pendingState: startRes.state, authURL: startRes.authUrl });

    const deadline = Date.now() + 180_000;
    while (Date.now() < deadline && runID === activeMcpOAuthRunID) {
      await new Promise((resolve) => setTimeout(resolve, 1600));
      if (runID !== activeMcpOAuthRunID) return null;

      const pollRes = await hoxiAPI.pollProviderMcpOAuth(startRes.state);
      if (runID !== activeMcpOAuthRunID) return null;
      if (pollRes.status === "pending") continue;
      if (pollRes.status === "expired" || pollRes.status === "error") {
        const msg = pollRes.error || t("models.mcpOAuthFailed");
        setProviderMcpOAuthState({ authorizingProviderID: null, pendingState: null, error: msg });
        throw new Error(msg);
      }

      if (pollRes.status === "authorized") {
        await loadProviders(true);
        void refreshMediaCapabilities();
        const chatSyncedID = (pollRes.models || []).find((m) => {
          const mid = m?.id?.trim();
          if (!mid) return false;
          return normalizeModelCapabilities({
            modelID: mid,
            modality: m.modality,
            category: m.category,
            capabilities: m.capabilities,
            imageTranslate: m.image_translate,
          }).capabilities.includes("chat");
        })?.id?.trim();
        const fallbackStoredID = Object.keys(workspace.hoxiProviders?.[pid]?.models || {}).find(
          (mid) =>
            normalizeModelCapabilities({
              modelID: mid,
              ...(workspace.hoxiProviders?.[pid]?.models?.[mid] || {}),
            }).capabilities.includes("chat")
        );
        const firstModelID =
          chatSyncedID || fallbackStoredID || opts.recommendedModels?.[0]?.trim();
        if (firstModelID) {
          if (shouldAutoSelectProvisionedModel(pid)) {
            selectProviderModelPreservingBusySession({ providerID: pid, modelID: firstModelID });
          } else {
            pushRecentModel({ providerID: pid, modelID: firstModelID });
          }
        }

        setProviderMcpOAuthState({ authorizingProviderID: null, pendingState: null, authURL: null, error: null });
        return pollRes;
      }
    }

    if (runID === activeMcpOAuthRunID) {
      const timeoutMsg = t("models.mcpOAuthExpired");
      setProviderMcpOAuthState({ authorizingProviderID: null, pendingState: null, error: timeoutMsg });
      throw new Error(timeoutMsg);
    }
    return null;
  } catch (err: any) {
    if (runID === activeMcpOAuthRunID) {
      setProviderMcpOAuthState({ authorizingProviderID: null, pendingState: null, error: err?.message || t("models.mcpOAuthFailed") });
    }
    throw err;
  }
}
