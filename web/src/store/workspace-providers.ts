// web/src/store/workspace-providers.ts
import { t } from "../i18n";
import {
  hoxiAPI,
  runnerAPI,
  type AgentInfo,
  type ProviderInfo,
} from "../services/api";
import { syncOfficialModelPricing } from "./leaderboard-state";
import {
  AUTO_PROVIDER_ID,
  buildAutoVirtualProvider,
  inferProviderNpmFromEndpoint,
  syncAutoPoolsFromServer,
} from "./auto-models";
import {
  fetchOrchestratorConfig,
  peekOrchestratorConcreteModel,
} from "./orchestrator-mode";
import { splitAgyModelEffortSuffix } from "./provider-catalog";
import { syncEngineSubagentsFromAgentList } from "./subagent-config";
import { getTurnDispatchState } from "./auto-failover";
import { parseModelString, sessionAIConfig, updateSessionAI } from "./session-ai";
import {
  applyManualEffortSwitchToSession,
  applyManualModelSwitchToSession,
} from "./workspace-session-messages";
import { desktopAuth, desktopAuthGeneration } from "./auth-state";
import { normalizeFolderPath } from "./workspace-folders";
import {
  DEFAULT_AGENTS,
  EFFORT_KEY,
  FAVORITE_MODELS_KEY,
  OFFICIAL_PROVIDER_ID,
  ORCHESTRATOR_PROVIDER_ID,
  RECENT_MODELS_KEY,
  SELECTED_MODEL_KEY,
  setWorkspace,
  workspace,
  writeStorageItem,
  writeStorageJSON,
  type ReasoningEffort,
  type SelectedModel,
  type SessionAIConfig,
} from "./workspace-state";

export const MASKED_SECRET = "********";

export const POPULAR_PROVIDER_IDS = [
  "opencode",
  "opencode-go",
  "anthropic",
  "openai",
  "google",
  "deepseek",
  "openrouter",
  "xai",
  "zai",
  "moonshotai",
  "alibaba",
  "groq",
  "mistral",
  "ollama",
] as const;

const AGENTS_CACHE_TTL_MS = 60_000;
const AGENTS_CACHE_MAX_DIRS = 32;
const agentsCacheByDir = new Map<
  string,
  { agents: AgentInfo[]; rawAgents: AgentInfo[]; fetchedAt: number; fetcher: typeof hoxiAPI.listAgents }
>();
const agentsInflightByDir = new Map<string, Promise<AgentInfo[]>>();
let loadAgentsGeneration = 0;

export async function loadAgents(
  directory?: string,
  options?: { preferCache?: boolean }
): Promise<void> {
  const effectiveDir = normalizeFolderPath(directory || workspace.rootDir) || undefined;
  const cacheKey = effectiveDir || "__default__";
  const fetcher = hoxiAPI.listAgents;
  const cached = agentsCacheByDir.get(cacheKey);

  if (options?.preferCache && cached && cached.fetcher === fetcher) {
    if (!effectiveDir || normalizeFolderPath(workspace.rootDir) === effectiveDir) {
      setWorkspace("agents", cached.agents);
      if (cached.rawAgents.length > 0) syncEngineSubagentsFromAgentList(cached.rawAgents);
    }
    if (Date.now() - cached.fetchedAt <= AGENTS_CACHE_TTL_MS) {
      return;
    }
  }

  const gen = ++loadAgentsGeneration;
  const isCurrentTarget = () =>
    gen === loadAgentsGeneration ||
    Boolean(effectiveDir && normalizeFolderPath(workspace.rootDir) === effectiveDir);

  try {
    let pending = agentsInflightByDir.get(cacheKey);
    if (!pending || !options?.preferCache) {
      pending = fetcher.call(hoxiAPI, effectiveDir).finally(() => {
        if (agentsInflightByDir.get(cacheKey) === pending) {
          agentsInflightByDir.delete(cacheKey);
        }
      });
      agentsInflightByDir.set(cacheKey, pending);
    }
    const list = await pending;
    let resolved: AgentInfo[] = DEFAULT_AGENTS;
    if (Array.isArray(list) && list.length > 0) {
      const primaries = list.filter(
        (a) => (a.mode === "primary" || a.mode === "all" || !a.mode) && !a.hidden
      );
      if (primaries.length > 0) {
        resolved = primaries;
      }
    }
    const rawList = Array.isArray(list) ? list : [];
    agentsCacheByDir.delete(cacheKey);
    agentsCacheByDir.set(cacheKey, { agents: resolved, rawAgents: rawList, fetchedAt: Date.now(), fetcher });
    while (agentsCacheByDir.size > AGENTS_CACHE_MAX_DIRS) {
      const oldest = agentsCacheByDir.keys().next().value;
      if (oldest === undefined) break;
      agentsCacheByDir.delete(oldest);
    }
    if (isCurrentTarget()) {
      setWorkspace("agents", resolved);
      if (rawList.length > 0) syncEngineSubagentsFromAgentList(rawList);
    }
  } catch (err) {
    console.error("load agents error:", err);
    if (isCurrentTarget()) {
      setWorkspace("agents", DEFAULT_AGENTS);
    }
  }
}

export function pushRecentModel(model: SelectedModel) {
  const filtered = workspace.recentModels.filter(
    (m) => !(m.providerID === model.providerID && m.modelID === model.modelID)
  );
  const next = [model, ...filtered].slice(0, 6);
  setWorkspace("recentModels", next);
  writeStorageJSON(RECENT_MODELS_KEY, next);
}

export function resolveConfiguredDefaultModel(): SelectedModel | null {
  const fromConfig =
    typeof workspace.globalConfig?.model === "string"
      ? parseModelString(workspace.globalConfig.model)
      : null;
  if (fromConfig) return fromConfig;
  return workspace.defaultAI.model ?? null;
}

export function partitionQuickAccessModels<
  T extends { providerID: string; modelID: string },
>(
  pool: T[],
  lookupPool: T[],
  options?: {
    defaultModel?: SelectedModel | null;
    selectedModel?: SelectedModel | null;
    recentModels?: SelectedModel[];
    maxQuick?: number;
  }
): { quick: T[]; rest: T[] } {
  const maxQuick = options?.maxQuick ?? 6;
  const byKey = new Map<string, T>();
  for (const m of lookupPool) {
    byKey.set(`${m.providerID}/${m.modelID}`, m);
  }
  const quick: T[] = [];
  const seen = new Set<string>();
  const push = (sel: SelectedModel | null | undefined) => {
    if (!sel?.providerID || !sel?.modelID || quick.length >= maxQuick) return;
    const key = `${sel.providerID}/${sel.modelID}`;
    if (seen.has(key)) return;
    const found = byKey.get(key);
    if (!found) return;
    seen.add(key);
    quick.push(found);
  };

  push(options && "defaultModel" in options ? options.defaultModel : resolveConfiguredDefaultModel());
  push(options && "selectedModel" in options ? options.selectedModel : workspace.selectedModel);
  const recents = options?.recentModels ?? workspace.recentModels;
  for (const item of recents) {
    push(item);
  }

  const rest = pool.filter((m) => !seen.has(`${m.providerID}/${m.modelID}`));
  return { quick, rest };
}

export const COMPACT_CONNECTED_MODEL_THRESHOLD = 6;

export function shouldAutoExpandConnectedModels(
  quickCount: number,
  totalConnected: number
): boolean {
  return quickCount === 0 || totalConnected <= COMPACT_CONNECTED_MODEL_THRESHOLD;
}

function canPersistDefaultModelSelection(model: SelectedModel): boolean {
  if (!model?.providerID || !model?.modelID) return false;
  if (model.providerID === ORCHESTRATOR_PROVIDER_ID) return true;
  if (workspace.providers.length === 0) return true;
  return isModelSelectionValid(model);
}

export function selectModel(model: SelectedModel, autoRetryOnError = true) {
  const sid = workspace.activeSessionID;
  const prev = sid ? sessionAIConfig(sid) : workspace.defaultAI;
  const prevModel = prev.model;
  const dispatchTarget = sid ? getTurnDispatchState(sid)?.target : undefined;
  const patch: { model: SelectedModel; effort?: ReasoningEffort } = { model };
  if (model.providerID === "antigravity" && workspace.reasoningEffort) {
    const agySplit = splitAgyModelEffortSuffix(model.modelID);
    if (agySplit && agySplit.effort !== workspace.reasoningEffort) {
      patch.effort = agySplit.effort;
    }
  }
  const changed =
    prevModel?.providerID !== model.providerID ||
    prevModel?.modelID !== model.modelID ||
    (patch.effort !== undefined && patch.effort !== prev.effort) ||
    (dispatchTarget !== undefined &&
      (dispatchTarget.providerID !== model.providerID || dispatchTarget.modelID !== model.modelID));
  updateSessionAI(patch);
  pushRecentModel(model);
  if (!sid) {
    writeStorageJSON(SELECTED_MODEL_KEY, model);
    if (patch.effort !== undefined) writeStorageItem(EFFORT_KEY, patch.effort);
  } else {
    if (canPersistDefaultModelSelection(model)) {
      updateSessionAI(patch, null);
      writeStorageJSON(SELECTED_MODEL_KEY, model);
      if (patch.effort !== undefined) writeStorageItem(EFFORT_KEY, patch.effort);
    }
    if (autoRetryOnError && changed) {
      applyManualModelSwitchToSession(sid, model, patch.effort);
    }
  }
}

export function activeModelInfo() {
  const sel = workspace.selectedModel;
  if (!sel) return undefined;
  if (sel.providerID === AUTO_PROVIDER_ID) {
    return buildAutoVirtualProvider().models?.[sel.modelID];
  }
  if (sel.providerID === ORCHESTRATOR_PROVIDER_ID) {
    const concrete = peekOrchestratorConcreteModel(workspace.activeSessionID, "orchestrator");
    if (!concrete) return undefined;
    return workspace.providers.find((p) => p.id === concrete.providerID)?.models?.[concrete.modelID];
  }
  const prov = workspace.providers.find((p) => p.id === sel.providerID);
  return prov?.models?.[sel.modelID];
}

export function selectDefaultModel(model: SelectedModel) {
  updateSessionAI({ model }, null);
  writeStorageJSON(SELECTED_MODEL_KEY, model);
}

function isActiveSessionBusy(): boolean {
  const sid = workspace.activeSessionID;
  if (!sid) return false;
  const st = workspace.statusBySession[sid]?.type;
  return st === "busy" || st === "retry";
}

export function selectProviderModelPreservingBusySession(model: SelectedModel) {
  if (isActiveSessionBusy()) {
    selectDefaultModel(model);
    pushRecentModel(model);
    return;
  }
  selectModel(model, false);
}

function resolveAgyEffortSibling(
  model: SelectedModel | null | undefined,
  effort: ReasoningEffort
): SelectedModel | undefined {
  if (model?.providerID !== "antigravity" || !effort) return undefined;
  const agySplit = splitAgyModelEffortSuffix(model.modelID);
  if (!agySplit) return undefined;
  const siblingID = `${agySplit.base}-${effort}`;
  const prov = workspace.providers.find((p) => p.id === "antigravity");
  if (!prov?.models?.[siblingID]) return undefined;
  return { providerID: "antigravity", modelID: siblingID };
}

export function setReasoningEffort(effort: ReasoningEffort) {
  const sid = workspace.activeSessionID;
  const prev = sid ? sessionAIConfig(sid) : workspace.defaultAI;
  const dispatchState = sid ? getTurnDispatchState(sid) : undefined;
  const patch: { effort: ReasoningEffort; model?: SelectedModel } = { effort };
  const activeSibling = resolveAgyEffortSibling(workspace.selectedModel, effort);
  if (activeSibling) {
    patch.model = activeSibling;
  }
  const changed =
    prev.effort !== effort ||
    (patch.model !== undefined &&
      (prev.model?.providerID !== patch.model.providerID ||
        prev.model?.modelID !== patch.model.modelID)) ||
    (dispatchState !== undefined && (dispatchState.effort || "") !== effort);
  updateSessionAI(patch);
  if (!sid) {
    writeStorageItem(EFFORT_KEY, effort);
    if (patch.model) writeStorageJSON(SELECTED_MODEL_KEY, patch.model);
  } else {
    const defaultPatch: Partial<SessionAIConfig> = { effort };
    const defaultSibling = resolveAgyEffortSibling(workspace.defaultAI.model, effort);
    if (defaultSibling && canPersistDefaultModelSelection(defaultSibling)) {
      defaultPatch.model = defaultSibling;
    }
    updateSessionAI(defaultPatch, null);
    writeStorageItem(EFFORT_KEY, effort);
    if (defaultPatch.model) writeStorageJSON(SELECTED_MODEL_KEY, defaultPatch.model);
    if (changed) {
      applyManualEffortSwitchToSession(sid, effort, patch.model);
    }
  }
}

export function isFavoriteModel(providerID: string, modelID: string): boolean {
  return workspace.favoriteModels.some(
    (m) => m.providerID === providerID && m.modelID === modelID
  );
}

export function toggleFavoriteModel(providerID: string, modelID: string) {
  const exists = isFavoriteModel(providerID, modelID);
  const next = exists
    ? workspace.favoriteModels.filter(
        (m) => !(m.providerID === providerID && m.modelID === modelID)
      )
    : [...workspace.favoriteModels, { providerID, modelID }];
  setWorkspace("favoriteModels", next);
  writeStorageJSON(FAVORITE_MODELS_KEY, next);
}

let inFlightLoadProviders: Promise<void> | null = null;

export async function waitForInFlightProvidersLoad(): Promise<void> {
  if (inFlightLoadProviders) {
    await inFlightLoadProviders;
  }
}

export function isModelSelectionValid(model: SelectedModel | null | undefined): boolean {
  if (!model?.providerID || !model?.modelID) return false;
  if (model.providerID === AUTO_PROVIDER_ID) {
    return Boolean(buildAutoVirtualProvider().models?.[model.modelID]);
  }
  return Boolean(
    workspace.providers.some((p) => p.id === model.providerID && p.models?.[model.modelID]) ||
      workspace.hoxiProviders?.[model.providerID]?.models?.[model.modelID]
  );
}

export function shouldAutoSelectProvisionedModel(providerID: string): boolean {
  const cur = workspace.selectedModel;
  if (!cur) return true;
  if (cur.providerID === providerID) {
    return !isModelSelectionValid(cur);
  }
  if (isModelSelectionValid(cur)) return false;
  return workspace.providers.some((p) => p.id !== providerID);
}

export async function loadProviders(forceRefresh = false): Promise<void> {
  const account = desktopAuthGeneration();
  const run = async () => {
  try {
    const dir = workspace.rootDir || undefined;
    const [res, cfg, authMethods, hoxiCfg, agyRunner, geminiRunner, claudeRunner, codeBuddyRunner, qoderRunner, codexRunner, openCodeCLIRunner] = await Promise.all([
      hoxiAPI
        .listProviders(dir)
        .catch(() => ({ all: [], connected: [] as string[], default: {} as Record<string, string> })),
      hoxiAPI.getGlobalConfig().catch(() => ({} as Record<string, any>)),
      hoxiAPI.getProviderAuthMethods(dir).catch(() => ({})),
      hoxiAPI.getHoxiModelsConfig().catch(() => ({
        hoxiProviders: {} as Record<string, any>,
        videoReadModels: {} as Record<string, string>,
        openCodeProviders: [] as string[],
        configPath: ".hoxi/models.json",
      })),
      runnerAPI.listModels("antigravity", forceRefresh).catch(() => null),
      runnerAPI.listModels("gemini-cli", forceRefresh).catch(() => null),
      runnerAPI.listModels("claude-code", forceRefresh).catch(() => null),
      runnerAPI.listModels("codebuddy", forceRefresh).catch(() => null),
      runnerAPI.listModels("qoder", forceRefresh).catch(() => null),
      runnerAPI.listModels("codex", forceRefresh).catch(() => null),
      runnerAPI.listModels("opencode", forceRefresh).catch(() => null),
      syncOfficialModelPricing(forceRefresh).catch(() => {}),
    ]);

    if (account !== desktopAuthGeneration() || dir !== (workspace.rootDir || undefined)) return;
    const hoxiMap = hoxiCfg?.hoxiProviders ?? {};
    const openCodeList = Array.isArray(hoxiCfg?.openCodeProviders)
      ? hoxiCfg.openCodeProviders
      : [];

    const mergedCfg: Record<string, any> = {
      ...(cfg || {}),
      provider: {
        ...(cfg?.provider || {}),
        ...hoxiMap,
      },
    };

    const rawAll = Array.isArray(res?.all) ? res.all : [];
    const connected = Array.isArray(res?.connected) ? [...res.connected] : [];
    const defaults = res?.default ?? {};

    const byId = new Map<string, ProviderInfo>();
    for (const p of rawAll) {
      byId.set(p.id, { ...p, models: { ...(p.models || {}) } });
    }
    for (const [pid, hProv] of Object.entries<any>(hoxiMap)) {
      if (!hProv || typeof hProv !== "object") continue;
      const rawModels = hProv.models || {};
      const existingProv = byId.get(pid);
      const exactModels: Record<string, any> = {};
      const orderedKeys: string[] = [];
      const seenKeys = new Set<string>();
      if (Array.isArray(hProv.options?.modelOrder)) {
        for (const k of hProv.options.modelOrder) {
          if (typeof k === "string" && k in rawModels && !seenKeys.has(k)) {
            seenKeys.add(k);
            orderedKeys.push(k);
          }
        }
      }
      for (const k of Object.keys(rawModels)) {
        if (!seenKeys.has(k)) {
          seenKeys.add(k);
          orderedKeys.push(k);
        }
      }
      for (const mid of orderedKeys) {
        const mCfg = rawModels[mid];
        if (!mCfg || typeof mCfg !== "object") continue;
        const rtModel = existingProv?.models?.[mid];
        const hasImgModality = Boolean(
          (Array.isArray(mCfg.modalities?.input) && mCfg.modalities.input.includes("image")) ||
            mCfg.attachment ||
            mCfg.capabilities?.attachment ||
            mCfg.capabilities?.input?.image ||
            rtModel?.capabilities?.input?.image
        );
        exactModels[mid] = {
          ...(rtModel || {}),
          id: mid,
          name: mCfg.name || rtModel?.name || mid,
          limit: mCfg.limit || rtModel?.limit,
          cost: mCfg.cost || rtModel?.cost,
          free: typeof mCfg.free === "boolean" ? mCfg.free : rtModel?.free,
          attachment: hasImgModality,
          reasoning: Boolean(mCfg.reasoning ?? rtModel?.reasoning),
          // Saved configs may only contain legacy low/medium/high defaults.
          // Preserve newer runtime tiers while retaining per-tier overrides.
          variants: { ...(rtModel?.variants || {}), ...(mCfg.variants || {}) },
          modalities: mCfg.modalities || rtModel?.modalities,
          capabilities: {
            ...(rtModel?.capabilities || {}),
            attachment: hasImgModality,
            reasoning: Boolean(mCfg.reasoning ?? rtModel?.capabilities?.reasoning),
            input: {
              ...(rtModel?.capabilities?.input || {}),
              image: hasImgModality,
            },
          },
        };
      }
      byId.set(pid, {
        ...(existingProv || { id: pid, name: hProv.name || pid }),
        id: pid,
        name: pid === "openai" && hProv.name === "OpenAI Codex (Local)"
          ? t("models.codexDirectProvider")
          : hProv.name || existingProv?.name || pid,
        npm:
          hProv.npm ||
          existingProv?.npm ||
          inferProviderNpmFromEndpoint(pid, hProv?.options?.baseURL || existingProv?.options?.baseURL) ||
          "@ai-sdk/openai-compatible",
        options: {
          ...(existingProv?.options || {}),
          ...(hProv.options || {}),
        },
        models: exactModels,
      });
      if (typeof hProv.options?.defaultModel === "string" && exactModels[hProv.options.defaultModel]) {
        defaults[pid] = hProv.options.defaultModel;
      }
      if (!connected.includes(pid)) {
        connected.push(pid);
      }
    }

    // Only the gateway knows the effective protocol/endpoint (including OAuth).
    for (const [pid, prov] of byId) {
      const mid = "gpt-6.3-astra";
      if (prov.models[mid]) {
        prov.models[mid] = { ...prov.models[mid], nativeTools: { videoRead: hoxiCfg.videoReadModels?.[pid] === mid } };
      }
    }

    const registerRunnerProvider = (pid: string, name: string, r: any) => {
      const isAvailable = r?.available !== undefined ? Boolean(r.available) : Boolean(r?.installed);
      if (!isAvailable || !Array.isArray(r?.models) || r.models.length === 0) return;
      const models: Record<string, any> = {};
      for (const m of r.models) {
        if (!m?.id) continue;
        const isFree = Boolean(m.free);
        const hasCost = isFree || m.inputCost !== undefined || m.outputCost !== undefined;
        models[m.id] = {
          id: m.id,
          name: m.name || m.id,
          reasoning: Boolean(m.reasoning),
          efforts: Array.isArray(m.efforts) ? m.efforts : undefined,
          defaultEffort: m.defaultEffort || undefined,
          free: isFree,
          multiplier: m.multiplier || undefined,
          limit:
            m.contextLimit || m.outputLimit
              ? {
                  context: m.contextLimit || undefined,
                  output: m.outputLimit || undefined,
                }
              : undefined,
          cost: hasCost
            ? {
                input: isFree ? 0 : m.inputCost,
                output: isFree ? 0 : m.outputCost,
              }
            : undefined,
          capabilities: {
            reasoning: Boolean(m.reasoning),
            toolcall: true,
            input: { image: Boolean(m.image) },
          },
        };
      }
      byId.set(pid, { id: pid, name, source: "runner", models });
      if (!connected.includes(pid)) connected.unshift(pid);
      if (r.default) defaults[pid] = r.default;
    };

    registerRunnerProvider("antigravity", t("timeline.runtimeAntigravityLocal"), agyRunner);
    if (!hoxiMap["gemini-cli"]) {
      registerRunnerProvider("gemini-cli", t("timeline.runtimeGeminiCLILocal"), geminiRunner);
    }
    if (!hoxiMap["claude-code"]) {
      registerRunnerProvider("claude-code", t("timeline.runtimeClaudeCodeLocal"), claudeRunner);
    }
    if (!hoxiMap["codebuddy"]) {
      registerRunnerProvider("codebuddy", t("timeline.runtimeCodeBuddyLocal"), codeBuddyRunner);
    }
    if (!hoxiMap["qoder"]) {
      registerRunnerProvider("qoder", t("timeline.runtimeQoderLocal"), qoderRunner);
    }
    if (!hoxiMap["codex"]) {
      registerRunnerProvider("codex", t("timeline.runtimeCodexLocal"), codexRunner);
    }
    const hoxiOpenCode = hoxiMap["opencode"];
    const hasConfiguredOpenCode = Boolean(
      hoxiOpenCode &&
        (Object.keys(hoxiOpenCode.models || {}).length > 0 ||
          hoxiOpenCode.options?.apiKey ||
          hoxiOpenCode.options?.baseURL)
    );
    if (!hasConfiguredOpenCode) {
      registerRunnerProvider("opencode", t("timeline.runtimeOpenCodeLocal"), openCodeCLIRunner);
    }

    const all = Array.from(byId.values()).filter((p) => p.id !== AUTO_PROVIDER_ID);
    const cleanConnected = connected.filter((id) => id !== AUTO_PROVIDER_ID);

    setWorkspace({
      providers: all,
      connectedProviders: cleanConnected,
      defaultModels: defaults,
      globalConfig: mergedCfg,
      hoxiProviders: hoxiMap,
      openCodeImportedProviders: openCodeList,
      providerAuthMethods: authMethods || {},
    });
    void syncAutoPoolsFromServer();
    void fetchOrchestratorConfig();

    const current = workspace.defaultAI.model;
    const autoVirt = buildAutoVirtualProvider();
    const isValid =
      Boolean(
        current &&
          (current.providerID === ORCHESTRATOR_PROVIDER_ID ||
            (current.providerID === AUTO_PROVIDER_ID && autoVirt.models?.[current.modelID]) ||
            all.some((p) => p.id === current.providerID && p.models && p.models[current.modelID]))
      );

    if (!isValid && all.length > 0) {
      const cfgModel = parseModelString(mergedCfg?.model);
      if (
        cfgModel &&
        ((cfgModel.providerID === AUTO_PROVIDER_ID && autoVirt.models?.[cfgModel.modelID]) ||
          all.some((p) => p.id === cfgModel.providerID && p.models?.[cfgModel.modelID]))
      ) {
        selectDefaultModel(cfgModel);
        return;
      }
      // Prefer the signed-in account's official channel when nothing valid is selected.
      if (desktopAuth.isLoggedIn) {
        const official = all.find((p) => p.id === OFFICIAL_PROVIDER_ID);
        const officialModel = official ? Object.keys(official.models || {})[0] : undefined;
        if (official && officialModel) {
          selectDefaultModel({ providerID: OFFICIAL_PROVIDER_ID, modelID: officialModel });
          return;
        }
      }
      for (const pid of cleanConnected) {
        if (pid === AUTO_PROVIDER_ID) continue;
        // OpenCode's built-in free service is not a user-configured provider.
        if (pid === "opencode" && !hoxiMap[pid] && !mergedCfg.provider?.[pid]) continue;
        const defModel = defaults[pid];
        const prov = all.find((p) => p.id === pid);
        if (prov && defModel && prov.models?.[defModel]) {
          selectDefaultModel({ providerID: pid, modelID: defModel });
          return;
        }
        const firstKey = prov?.models ? Object.keys(prov.models)[0] : undefined;
        if (prov && firstKey) {
          selectDefaultModel({ providerID: pid, modelID: firstKey });
          return;
        }
      }
    }  } catch (err) {
    console.error("Failed to load providers:", err);
  }
  };
  const promise = run();
  inFlightLoadProviders = promise;
  try {
    await promise;
  } finally {
    if (inFlightLoadProviders === promise) {
      inFlightLoadProviders = null;
    }
  }
}

export const refreshProviders = loadProviders;
