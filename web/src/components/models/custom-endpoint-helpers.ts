import {
  inferProviderNpmFromEndpoint,
  isCustomOrConfiguredProvider,
  isHoxiCustomProvider,
  isImportedOpenCodeProvider,
  isKnownPureTextModelID,
  isNonChatUtilityModelID,
  isNonThinkingGeminiModelID,
  MASKED_SECRET,
  normalizeModelCapabilities,
  normalizeStoredModelCapabilities,
  workspace,
  type CustomModelCategory,
  type CustomProviderModelDraft,
  type FetchedCustomModelItem,
} from "../../store/workspace";

export { inferProviderNpmFromEndpoint };

export interface ModelProbeResult {
  status: "testing" | "ok" | "error";
  latencyMs?: number;
  error?: string;
}

export type ModelAutoSaveState =
  | { state: "idle" }
  | { state: "saving" }
  | { state: "saved" }
  | { state: "pending-connection" }
  | { state: "pending-empty" }
  | { state: "error"; message: string };

export interface CustomProviderBaseline {
  connectionKey: string;
  modelsKey: string;
}

export const CUSTOM_PROVIDER_ID_RE = /^[a-zA-Z0-9._-]+$/;
export const CUSTOM_PROVIDER_URL_RE = /^https?:\/\/.+/;

/** Default capability guess for a model fetched from a provider's model list. */
export function guessFetchedModelDraft(rm: FetchedCustomModelItem): CustomProviderModelDraft {
  const cleanID = rm.id.trim().replace(/^models\/(?=gemini|imagen|gemma|veo|embedding|text-embedding)/i, "");
  const normalized = normalizeModelCapabilities({
    modelID: cleanID,
    modality: rm.modality,
    category: rm.category,
    capabilities: Array.isArray(rm.capabilities) ? rm.capabilities : undefined,
    imageTranslate: rm.image_translate,
  });
  const caps = normalized.capabilities;
  const has = (c: string) => caps.includes(c as any);

  let category: CustomModelCategory = "chat";
  if (has("image_translate")) {
    category = "image_translate";
  } else if (has("image_generate") || has("image_edit")) {
    category = "image";
  } else if (has("video")) {
    category = "video";
  } else if (has("music") || has("sound")) {
    category = has("music") ? "music" : "sound";
  } else if (has("tts") || has("asr")) {
    category = "audio";
  } else if (has("embedding") || has("rerank") || has("moderation")) {
    category = "embedding";
  }

  const baseMeta = {
    ...(rm.modality ? { modality: rm.modality } : {}),
    capabilityTags: caps,
    ...(normalized.imageTranslate?.outputModes?.length
      ? { imageTranslateOutputModes: normalized.imageTranslate.outputModes }
      : {}),
  };

  if (category === "image") {
    return {
      id: cleanID,
      name: rm.name || cleanID,
      category: "image",
      reasoning: false,
      image: has("image_edit"),
      toolCall: false,
      pdf: false,
      media: false,
      ...baseMeta,
    };
  }
  if (category !== "chat" || caps.length === 0 || isNonChatUtilityModelID(cleanID)) {
    return {
      id: cleanID,
      name: rm.name || cleanID,
      category,
      reasoning: false,
      image: false,
      toolCall: false,
      pdf: false,
      media: false,
      ...baseMeta,
    };
  }
  const lower = cleanID.toLowerCase();
  const isGemini = lower.includes("gemini");
  const isClaudePdf =
    lower.includes("claude-3-5") ||
    lower.includes("claude-3-7") ||
    /claude-(?:sonnet-|opus-|haiku-|fable-)?[4-9]/.test(lower);
  const isOpenAIPdf = /^(gpt-4o|chatgpt-4o|gpt-4\.1|gpt-[5-9]|o3|o4)/i.test(lower);
  const supportsMedia =
    isGemini ||
    lower.includes("omni") ||
    lower.includes("qwen2.5-vl") ||
    lower.includes("qwen3-vl") ||
    /qwen-?3\.[5-9]|qwen-?[4-9]/.test(lower);
  const isToollessVariant = /-speciale\b/i.test(lower);

  const hasExplicitCapabilitiesOrModality =
    Array.isArray(rm.capabilities) || Boolean((rm.modality || "").trim());

  return {
    id: cleanID,
    name: rm.name || cleanID,
    category: "chat",
    reasoning: !isNonThinkingGeminiModelID(cleanID),
    image: hasExplicitCapabilitiesOrModality
      ? has("vision")
      : has("vision") || !isKnownPureTextModelID(cleanID),
    toolCall: !isToollessVariant,
    pdf: isGemini || isClaudePdf || isOpenAIPdf,
    media: supportsMedia,
    ...baseMeta,
  };
}

export const PROVIDER_VARIANTS = [
  { value: "@ai-sdk/openai-compatible", label: "OpenAI Compatible (/v1/chat/completions)" },
  { value: "@ai-sdk/openai", label: "OpenAI Responses (/v1/responses)" },
  { value: "@ai-sdk/anthropic", label: "Anthropic Messages (/v1/messages)" },
  { value: "@ai-sdk/google", label: "Google Gemini (/v1beta/models)" },
] as const;

export function defaultProviderNpm(providerID?: string | null): string {
  const pid = (providerID || "").trim().toLowerCase();
  if (pid === "google" || pid === "gemini" || pid.startsWith("gemini-") || pid.startsWith("google-")) {
    return "@ai-sdk/google";
  }
  if (pid === "anthropic" || pid.startsWith("anthropic-")) return "@ai-sdk/anthropic";
  return "@ai-sdk/openai-compatible";
}

export interface CustomProviderFormState {
  providerID: string;
  displayName: string;
  npmPkg: string;
  baseURL: string;
  apiKey: string;
  preserveExistingKey: boolean;
  models: CustomProviderModelDraft[];
  headers: Array<{ key: string; value: string }>;
}

interface RawConfigModelEntry {
  name?: string;
  category?: CustomModelCategory;
  modality?: string;
  capabilityTags?: string[];
  imageTranslate?: { outputModes?: string[]; output_modes?: string[] };
  image_translate?: { output_modes?: string[]; outputModes?: string[] };
  tool_call?: boolean;
  attachment?: boolean;
  reasoning?: boolean;
  modalities?: { input?: string[]; output?: string[] };
  capabilities?: {
    toolcall?: boolean;
    attachment?: boolean;
    reasoning?: boolean;
    input?: { image?: boolean; pdf?: boolean; audio?: boolean; video?: boolean };
  };
}

interface RawConfigProviderEntry {
  name?: string;
  npm?: string;
  options?: {
    baseURL?: string;
    apiKey?: string;
    headers?: Record<string, unknown>;
  };
  models?: Record<string, RawConfigModelEntry>;
  mediaModels?: Record<string, RawConfigModelEntry>;
}

export function listExistingCustomProviders(): Array<{
  id: string;
  name: string;
  imported: boolean;
}> {
  const out: Array<{ id: string; name: string; imported: boolean }> = [];
  const seen = new Set<string>();

  const hoxiProviders = (workspace.hoxiProviders ?? {}) as Record<string, RawConfigProviderEntry>;
  for (const [id, cfg] of Object.entries(hoxiProviders)) {
    if (cfg && typeof cfg === "object") {
      seen.add(id);
      out.push({ id, name: cfg.name || id, imported: false });
    }
  }

  const cfgProviders = (workspace.globalConfig?.provider ?? {}) as Record<
    string,
    RawConfigProviderEntry
  >;
  for (const [id, cfg] of Object.entries(cfgProviders)) {
    if (seen.has(id)) continue;
    if (cfg && typeof cfg === "object" && isCustomOrConfiguredProvider(id)) {
      out.push({ id, name: cfg.name || id, imported: isImportedOpenCodeProvider(id) });
    }
  }
  return out;
}

export function extractCustomProviderFormState(editID: string | null): CustomProviderFormState {
  if (!editID) {
    return {
      providerID: "",
      displayName: "",
      npmPkg: "@ai-sdk/openai-compatible",
      baseURL: "",
      apiKey: "",
      preserveExistingKey: false,
      models: [],
      headers: [],
    };
  }

  const isHoxi = isHoxiCustomProvider(editID);
  const cfgProv = (
    isHoxi
      ? workspace.hoxiProviders?.[editID]
      : workspace.globalConfig?.provider?.[editID] ?? {}
  ) as RawConfigProviderEntry;
  const runtimeProv = workspace.providers.find((p) => p.id === editID);
  const hasConnectedAuth =
    workspace.connectedProviders.includes(editID) ||
    Boolean(runtimeProv?.key) ||
    Boolean(cfgProv?.options?.apiKey);

  let apiKey = "";
  let preserveExistingKey = false;
  if (typeof cfgProv?.options?.apiKey === "string" && cfgProv.options.apiKey.startsWith("{env:")) {
    apiKey = cfgProv.options.apiKey;
  } else if (hasConnectedAuth) {
    apiKey = MASKED_SECRET;
    preserveExistingKey = true;
  }

  const rawModels: Record<string, RawConfigModelEntry> = {
    ...((cfgProv.models || runtimeProv?.models || {}) as Record<string, RawConfigModelEntry>),
    ...((cfgProv.mediaModels || {}) as Record<string, RawConfigModelEntry>),
  };
  const loadedModels: CustomProviderModelDraft[] = [];
  for (const [mID, mVal] of Object.entries(rawModels)) {
    if (!mVal || typeof mVal !== "object") continue;
    const rtModel = runtimeProv?.models?.[mID] as RawConfigModelEntry | undefined;
    const guessed = guessFetchedModelDraft({ id: mID, name: mVal.name || rtModel?.name || mID });
    const category: CustomModelCategory =
      mVal.category ||
      (Array.isArray(mVal.modalities?.output) && mVal.modalities.output.includes("image")
        ? "image"
        : guessed.category || "chat");

    const hasExplicitReasoning =
      mVal.reasoning !== undefined ||
      mVal.capabilities?.reasoning !== undefined ||
      rtModel?.capabilities?.reasoning !== undefined ||
      rtModel?.reasoning !== undefined;
    const reasoning = hasExplicitReasoning
      ? Boolean(
          mVal.reasoning ??
            mVal.capabilities?.reasoning ??
            rtModel?.capabilities?.reasoning ??
            rtModel?.reasoning
        )
      : guessed.reasoning;

    const hasExplicitImage =
      mVal.attachment !== undefined ||
      mVal.capabilities?.attachment !== undefined ||
      Array.isArray(mVal.modalities?.input) ||
      mVal.capabilities?.input?.image !== undefined ||
      rtModel?.capabilities?.input?.image !== undefined ||
      rtModel?.attachment !== undefined;
    const image = hasExplicitImage
      ? Boolean(
          mVal.capabilities?.input?.image ??
            (Array.isArray(mVal.modalities?.input) ? mVal.modalities.input.includes("image") : undefined) ??
            mVal.attachment ??
            mVal.capabilities?.attachment ??
            rtModel?.capabilities?.input?.image ??
            rtModel?.attachment
        )
      : guessed.image;

    const hasExplicitTools =
      mVal.tool_call !== undefined ||
      mVal.capabilities?.toolcall !== undefined ||
      rtModel?.capabilities?.toolcall !== undefined ||
      rtModel?.tool_call !== undefined;
    const toolCall = hasExplicitTools
      ? Boolean(
          mVal.tool_call ??
            mVal.capabilities?.toolcall ??
            rtModel?.capabilities?.toolcall ??
            rtModel?.tool_call
        )
      : guessed.toolCall;

    const pdf =
      mVal.capabilities?.input?.pdf !== undefined
        ? Boolean(mVal.capabilities.input.pdf)
        : Array.isArray(mVal.modalities?.input)
        ? mVal.modalities.input.includes("pdf")
        : Boolean(guessed.pdf);

    const media =
      mVal.capabilities?.input?.audio !== undefined || mVal.capabilities?.input?.video !== undefined
        ? Boolean(mVal.capabilities?.input?.audio || mVal.capabilities?.input?.video)
        : Array.isArray(mVal.modalities?.input)
        ? mVal.modalities.input.includes("audio") || mVal.modalities.input.includes("video")
        : Boolean(guessed.media);

    const storedNorm = normalizeStoredModelCapabilities(mID, mVal as Record<string, any>);
    loadedModels.push({
      id: mID,
      name: mVal.name || rtModel?.name || mID,
      category,
      ...(mVal.modality ? { modality: mVal.modality } : {}),
      ...(storedNorm.capabilities.length > 0 || Array.isArray(mVal.capabilityTags)
        ? { capabilityTags: storedNorm.capabilities }
        : {}),
      ...(storedNorm.imageTranslate?.outputModes?.length
        ? { imageTranslateOutputModes: storedNorm.imageTranslate.outputModes }
        : {}),
      reasoning,
      image,
      toolCall,
      pdf,
      media,
    });
  }

  const rawHeaders = (cfgProv?.options?.headers || runtimeProv?.options?.headers || {}) as Record<
    string,
    unknown
  >;
  const loadedHeaders = Object.entries(rawHeaders)
    .filter(([, v]) => typeof v === "string")
    .map(([k, v]) => ({ key: k, value: String(v) }));

  return {
    providerID: editID,
    displayName: cfgProv.name || runtimeProv?.name || editID,
    npmPkg: cfgProv.npm || runtimeProv?.npm || defaultProviderNpm(editID),
    baseURL: cfgProv?.options?.baseURL || runtimeProv?.options?.baseURL || "",
    apiKey,
    preserveExistingKey,
    models: loadedModels,
    headers: loadedHeaders,
  };
}

export function buildHeadersMap(
  headers: ReadonlyArray<{ key: string; value: string }>
): Record<string, string> {
  const out: Record<string, string> = {};
  for (const h of headers) {
    const k = h.key.trim();
    const v = h.value.trim();
    if (k && v) out[k] = v;
  }
  return out;
}

export function serializeConnectionFields(fields: {
  providerID: string;
  displayName: string;
  npmPkg: string;
  baseURL: string;
  apiKey: string;
  preserveExistingKey: boolean;
  headers: ReadonlyArray<{ key: string; value: string }>;
}): string {
  const normalizedHeaders = fields.headers
    .map((h) => [h.key.trim(), h.value.trim()] as const)
    .filter(([k, v]) => k.length > 0 && v.length > 0);
  // Focusing the masked API key input clears it temporarily before blur restores MASKED_SECRET.
  const effectiveKey =
    fields.preserveExistingKey && (fields.apiKey === "" || fields.apiKey === MASKED_SECRET)
      ? MASKED_SECRET
      : fields.apiKey.trim();
  return JSON.stringify({
    providerID: fields.providerID.trim(),
    displayName: fields.displayName.trim(),
    npmPkg: fields.npmPkg,
    baseURL: fields.baseURL.trim(),
    apiKey: effectiveKey,
    headers: normalizedHeaders,
  });
}

export function serializeModelDrafts(models: ReadonlyArray<CustomProviderModelDraft>): string {
  return JSON.stringify(
    models
      .filter((m) => m.id.trim().length > 0)
      .map((m) => ({
        id: m.id.trim(),
        name: (m.name || m.id).trim(),
        category: m.category || "chat",
        modality: m.modality || "",
        capabilityTags: m.capabilityTags ? [...m.capabilityTags] : null,
        imageTranslateOutputModes: m.imageTranslateOutputModes
          ? [...m.imageTranslateOutputModes]
          : null,
        reasoning: Boolean(m.reasoning),
        image: Boolean(m.image),
        toolCall: m.toolCall !== false,
        pdf: Boolean(m.pdf),
        media: Boolean(m.media),
      }))
  );
}

export function buildCustomProviderBaseline(state: CustomProviderFormState): CustomProviderBaseline {
  return {
    connectionKey: serializeConnectionFields(state),
    modelsKey: serializeModelDrafts(state.models),
  };
}

export type ModelAutoSaveScheduleMode = "immediate" | "debounced-toggle" | "debounced-text";

export interface ModelAutoSaverOptions<T> {
  capturePayload: () => { data: T; modelsKey: string } | null;
  persist: (data: T) => Promise<void>;
  onSaved: (modelsKey: string) => void;
  onStatusChange: (status: ModelAutoSaveState) => void;
  onNoPayload?: () => void;
  formatError: (err: unknown) => string;
  toggleDebounceMs?: number;
  textDebounceMs?: number;
  savedFadeMs?: number;
}

export interface ModelAutoSaver {
  schedule: (mode: ModelAutoSaveScheduleMode) => void;
  runNow: () => void;
  flush: () => void;
  cancelPending: () => void;
  waitForInFlight: () => Promise<void>;
  reset: () => void;
  hasPendingTimer: () => boolean;
  isInFlight: () => boolean;
  dispose: () => void;
}

/**
 * Serializes model-list auto-saves so rapid edits never race or overwrite newer drafts.
 * Pending debounced saves flush cleanly before switching providers or unmounting.
 */
export function createModelAutoSaver<T>(opts: ModelAutoSaverOptions<T>): ModelAutoSaver {
  const toggleDelay = opts.toggleDebounceMs ?? 160;
  const textDelay = opts.textDebounceMs ?? 450;
  const fadeDelay = opts.savedFadeMs ?? 2600;

  let gen = 0;
  let disposed = false;
  let debounceTimer: ReturnType<typeof setTimeout> | undefined;
  let savedFadeTimer: ReturnType<typeof setTimeout> | undefined;
  let inFlight: Promise<void> | null = null;
  let rerun = false;

  const clearDebounce = () => {
    if (debounceTimer !== undefined) {
      clearTimeout(debounceTimer);
      debounceTimer = undefined;
    }
  };

  const clearSavedFade = () => {
    if (savedFadeTimer !== undefined) {
      clearTimeout(savedFadeTimer);
      savedFadeTimer = undefined;
    }
  };

  const scheduleSavedFade = (runGen: number) => {
    clearSavedFade();
    if (fadeDelay > 0) {
      savedFadeTimer = setTimeout(() => {
        savedFadeTimer = undefined;
        if (!disposed && gen === runGen) {
          opts.onStatusChange({ state: "idle" });
        }
      }, fadeDelay);
    }
  };

  const runNow = (capturedOverride?: { data: T; modelsKey: string }) => {
    const runGen = gen;
    const payload = capturedOverride ?? opts.capturePayload();
    if (!payload) {
      if (!capturedOverride) opts.onNoPayload?.();
      return;
    }
    if (inFlight) {
      rerun = true;
      return;
    }

    clearSavedFade();
    if (!disposed && gen === runGen) {
      opts.onStatusChange({ state: "saving" });
    }

    let work: Promise<void> | null = null;
    work = (async () => {
      try {
        await opts.persist(payload.data);
        if (!disposed && gen === runGen) {
          opts.onSaved(payload.modelsKey);
          opts.onStatusChange({ state: "saved" });
          scheduleSavedFade(runGen);
        }
      } catch (err: unknown) {
        if (gen === runGen) {
          rerun = false;
          if (!disposed) {
            opts.onStatusChange({ state: "error", message: opts.formatError(err) });
          }
        }
      } finally {
        if (inFlight === work) {
          inFlight = null;
        }
        if (!disposed && rerun) {
          rerun = false;
          runNow();
        } else {
          rerun = false;
        }
      }
    })();
    inFlight = work;
  };

  const schedule = (mode: ModelAutoSaveScheduleMode) => {
    clearDebounce();
    if (mode === "immediate") {
      runNow();
      return;
    }
    const delay = mode === "debounced-text" ? textDelay : toggleDelay;
    debounceTimer = setTimeout(() => {
      debounceTimer = undefined;
      runNow();
    }, delay);
  };

  const flush = () => {
    if (debounceTimer === undefined) return;
    clearDebounce();
    const payload = opts.capturePayload();
    if (!payload) return;
    if (inFlight) {
      const prev = inFlight;
      const runGen = gen;
      rerun = false;
      let chained: Promise<void> | null = null;
      chained = prev
        .catch(() => {})
        .then(async () => {
          try {
            await opts.persist(payload.data);
            if (!disposed && gen === runGen) {
              opts.onSaved(payload.modelsKey);
              opts.onStatusChange({ state: "saved" });
              scheduleSavedFade(runGen);
            }
          } catch (err: unknown) {
            if (!disposed && gen === runGen) {
              opts.onStatusChange({ state: "error", message: opts.formatError(err) });
            }
          } finally {
            if (inFlight === chained) {
              inFlight = null;
            }
            if (!disposed && rerun) {
              rerun = false;
              runNow();
            } else {
              rerun = false;
            }
          }
        });
      inFlight = chained;
      return;
    }
    runNow(payload);
  };

  const cancelPending = () => {
    clearDebounce();
    clearSavedFade();
    rerun = false;
  };

  const waitForInFlight = async () => {
    if (inFlight) {
      await inFlight.catch(() => {});
    }
  };

  const reset = () => {
    flush();
    gen++;
    cancelPending();
    if (!disposed) opts.onStatusChange({ state: "idle" });
  };

  const dispose = () => {
    disposed = true;
    clearSavedFade();
    flush();
  };

  return {
    schedule,
    runNow: () => runNow(),
    flush,
    cancelPending,
    waitForInFlight,
    reset,
    hasPendingTimer: () => debounceTimer !== undefined,
    isInFlight: () => inFlight !== null,
    dispose,
  };
}
