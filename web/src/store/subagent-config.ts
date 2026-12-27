// web/src/store/subagent-config.ts
// Subagent roster and delegation policy on top of OpenCode's `agent` config.
// OpenCode has no `subagent_model` key: a subagent's model is `agent.<name>.model`,
// and which subagents a primary agent may invoke is `agent.<primary>.permission.task`.
import { createSignal } from "solid-js";
import { createStore } from "solid-js/store";
import { t } from "../i18n";
import { hoxiAPI, type AgentInfo } from "../services/api";
import type { MessagePart, SessionRuntime } from "../services/sse-types";
import { AUTO_PROVIDER_ID } from "./auto-models";
import { isImageGenerationModel, isVideoGenerationModel } from "./auto-pool-defaults";
import { patchGlobalConfig } from "./global-config";
import { getSideChatProviderModelGroups, LOCAL_CLI_RUNTIME_PROVIDERS } from "./provider-catalog";
import { sessionAIConfig } from "./session-ai";
import { effectiveSessionRuntimeForModel } from "./session-query";
import { projectSessionByID } from "./subagent-sessions";
import { normalizeFolderPath } from "./workspace-folders";
import { ORCHESTRATOR_PROVIDER_ID, workspace, type SelectedModel } from "./workspace-state";

export type TaskPermissionMode = "allow" | "ask" | "deny";
export type SubagentSource = "builtin" | "global" | "project";

export interface DelegatedUserTurnSubagent {
  id: string;
  readOnly?: boolean;
  model?: string;
}

/** How one primary agent may delegate to subagents. */
export type DelegationPolicy =
  | { kind: "inherit" }
  | { kind: "all"; action: TaskPermissionMode }
  | { kind: "allowlist"; allow: string[] };

export interface SubagentEntry {
  id: string;
  builtin: boolean;
  source: SubagentSource;
  description: string;
  /** True when the user or project explicitly customized the description. */
  descriptionCustomized?: boolean;
  mode: "subagent" | "all";
  model: string;
  /** Agentic iteration cap; 0 means unlimited. */
  steps: number;
  hidden: boolean;
  disabled: boolean;
  /** Denies file edits: the agent can only read and report. */
  readOnly: boolean;
  prompt: string;
  /** True when the user explicitly overrode the prompt in global config. */
  promptCustomized?: boolean;
}

export const BUILTIN_SUBAGENT_IDS = ["general", "explore", "scout", "review"] as const;

// Only model-only CLI drivers can be used inside native task. Qoder's
// disallowed-tools list cannot isolate all local tools.
const SUBAGENT_CLI_PROVIDERS = new Set(["antigravity", "claude-code", "codex", "gemini-cli", "codebuddy"]);

export function getSubagentProviderModelGroups() {
  const byID = new Map(workspace.providers.map((p) => [p.id, p]));
  return getSideChatProviderModelGroups().filter((group) => {
    const provider = byID.get(group.providerID);
    if (provider?.source === "runner" || LOCAL_CLI_RUNTIME_PROVIDERS.has(group.providerID)) {
      return provider?.source === "runner" && SUBAGENT_CLI_PROVIDERS.has(group.providerID);
    }
    return group.providerID !== ORCHESTRATOR_PROVIDER_ID;
  }).map((group) => ({
    ...group,
    models: group.models.filter((item) => {
      const model = byID.get(group.providerID)?.models?.[item.id];
      return model?.tool_call !== false && model?.capabilities?.toolcall !== false;
    }),
  })).filter((group) => group.models.length > 0);
}

const BUILTIN_DEFAULT_ENGINE_DESCRIPTIONS: Record<string, string> = {
  general: "General-purpose multi-step research and execution subagent with full tool access",
  explore: "Broad read-only codebase and web exploration subagent",
  scout: "Lightweight read-only multi-area symbol and file locator subagent",
  review: "Cold-eyed read-only code review subagent for auditing diffs, concurrency races, security boundaries, and edge cases",
};

/** Returns the localized default description for a built-in subagent ID. */
export function defaultBuiltinSubagentDescription(id?: string | null): string {
  switch (normalizeAgentID(id).toLowerCase()) {
    case "general":
      return t("models.subagentBuiltinGeneralDesc");
    case "explore":
      return t("models.subagentBuiltinExploreDesc");
    case "scout":
      return t("models.subagentBuiltinScoutDesc");
    case "review":
      return t("models.subagentBuiltinReviewDesc");
    default:
      return "";
  }
}

/**
 * Returns the UI description for a subagent: respects explicit user/project
 * customization first, falling back to localized copy for built-in subagents.
 */
export function displaySubagentDescription(
  entry: Pick<SubagentEntry, "id" | "builtin" | "description" | "descriptionCustomized">
): string {
  const raw = (entry.description || "").trim();
  if (!entry.builtin) return raw;
  if (entry.descriptionCustomized) return raw || defaultBuiltinSubagentDescription(entry.id);
  const builtinEng = BUILTIN_DEFAULT_ENGINE_DESCRIPTIONS[entry.id.toLowerCase()];
  if (raw && (!builtinEng || raw !== builtinEng)) return raw;
  return defaultBuiltinSubagentDescription(entry.id) || raw;
}

// Hidden system agents and the primary modes Hoxi ships or upstream defines.
// They are never part of the subagent roster even when `mode` is omitted.
const NON_SUBAGENT_IDS = new Set([
  "build",
  "plan",
  "ask",
  "debug",
  "compaction",
  "title",
  "summary",
]);

export function isReservedAgentID(id: string): boolean {
  const clean = (id || "").trim().toLowerCase();
  return (
    NON_SUBAGENT_IDS.has(clean) ||
    (BUILTIN_SUBAGENT_IDS as readonly string[]).includes(clean)
  );
}

type ConfigDoc = Record<string, any> | undefined;

function agentMap(config: ConfigDoc): Record<string, any> {
  const agents = config?.agent;
  return agents && typeof agents === "object" ? agents : {};
}

function agentEntry(config: ConfigDoc, id: string): Record<string, any> {
  const entry = agentMap(config)[id];
  return entry && typeof entry === "object" ? entry : {};
}

// Engine-side agent metadata (descriptions, modes, project `.hoxi/agents/*.md`,
// `hoxi.json` definitions) as reported by `/api/hoxi/agents`.
const [engineSubagents, setEngineSubagents] = createSignal<SubagentEntry[]>([]);
export { engineSubagents };

export function supportsSubagentDelegationRuntime(
  runtime?: SessionRuntime | string | null
): boolean {
  const clean = (runtime || "").trim().toLowerCase();
  return !clean || clean === "native" || clean === "opencode";
}

export function normalizeAgentID(raw?: string | null): string {
  return (raw || "").trim().replace(/^@+/, "");
}

export function formatAgentMention(id?: string | null): string {
  const clean = normalizeAgentID(id);
  return clean ? `@${clean}` : "";
}

/** Syncs the reactive subagent catalog from an already-fetched `/api/hoxi/agents` payload. */
export function syncEngineSubagentsFromAgentList(list: readonly AgentInfo[]): void {
  if (!Array.isArray(list)) return;
  const globalAgents = agentMap(workspace.globalConfig);
  setEngineSubagents(
    list
      .filter((agent) => agent?.name && agent.mode !== "primary" && !NON_SUBAGENT_IDS.has(agent.name))
      .map((agent) => {
        const isBuiltin =
          agent.builtIn === true ||
          (BUILTIN_SUBAGENT_IDS as readonly string[]).includes(agent.name);
        const hasGlobal = Object.prototype.hasOwnProperty.call(globalAgents, agent.name);
        const source: SubagentSource = isBuiltin ? "builtin" : hasGlobal ? "global" : "project";
        const steps = typeof agent.steps === "number" && Number.isFinite(agent.steps) && agent.steps > 0
          ? Math.floor(agent.steps)
          : 0;
        return {
          id: agent.name,
          builtin: isBuiltin,
          source,
          description: agent.description || "",
          mode: agent.mode === "subagent" ? "subagent" : "all",
          model: typeof agent.model === "string" ? agent.model : "",
          steps,
          hidden: agent.hidden === true,
          disabled: false,
          readOnly: agent.readOnly === true,
          prompt: typeof agent.prompt === "string" ? agent.prompt : "",
        };
      })
  );
}

let subagentCatalogGen = 0;

/** Reloads the engine's agent list so the roster can show builtin & project subagents. */
export async function refreshSubagentCatalog(): Promise<void> {
  const gen = ++subagentCatalogGen;
  const targetDir = normalizeFolderPath(workspace.rootDir);
  try {
    const list = await hoxiAPI.listAgents(workspace.rootDir || undefined);
    if (!Array.isArray(list)) return;
    if (gen !== subagentCatalogGen || normalizeFolderPath(workspace.rootDir) !== targetDir) {
      return;
    }
    syncEngineSubagentsFromAgentList(list);
  } catch {
    /* the roster still renders from config overrides */
  }
}

/** Reads every agent OpenCode/Native can invoke as a subagent. */
export function readSubagents(config: ConfigDoc = workspace.globalConfig): SubagentEntry[] {
  const agents = agentMap(config);
  const primaryOnlyIDs = new Set(
    (workspace.agents || [])
      .filter((a) => a?.name && a.mode === "primary")
      .map((a) => a.name.toLowerCase())
  );
  const ids = new Set<string>(BUILTIN_SUBAGENT_IDS);
  for (const [id, value] of Object.entries(agents)) {
    if (!value || typeof value !== "object") continue;
    if (NON_SUBAGENT_IDS.has(id) || primaryOnlyIDs.has(id.toLowerCase())) continue;
    const mode = (value as Record<string, any>).mode;
    if (mode === "primary") continue;
    ids.add(id);
  }
  const engineByID = new Map(engineSubagents().map((entry) => [entry.id, entry]));
  for (const id of engineByID.keys()) {
    if (NON_SUBAGENT_IDS.has(id) || primaryOnlyIDs.has(id.toLowerCase())) continue;
    if (agentEntry(config, id).mode === "primary") continue;
    ids.add(id);
  }
  return [...ids]
    .filter((id) => !NON_SUBAGENT_IDS.has(id) && !primaryOnlyIDs.has(id.toLowerCase()))
    .map((id) => {
      const hasGlobal = Object.prototype.hasOwnProperty.call(agents, id);
      const raw = agentEntry(config, id);
      return mergeEngineEntry(toEntry(id, raw, hasGlobal), raw, engineByID.get(id), hasGlobal);
    })
    .sort((a, b) => {
      const builtinDelta = Number(b.builtin) - Number(a.builtin);
      if (builtinDelta !== 0) return builtinDelta;
      const ai = BUILTIN_SUBAGENT_IDS.indexOf(a.id as (typeof BUILTIN_SUBAGENT_IDS)[number]);
      const bi = BUILTIN_SUBAGENT_IDS.indexOf(b.id as (typeof BUILTIN_SUBAGENT_IDS)[number]);
      if (ai !== -1 || bi !== -1) return (ai === -1 ? 99 : ai) - (bi === -1 ? 99 : bi);
      return a.id.localeCompare(b.id);
    });
}

/** The engine's metadata fills gaps for builtins and project-defined subagents. */
function mergeEngineEntry(
  entry: SubagentEntry,
  rawConfig: Record<string, any>,
  engine?: SubagentEntry,
  hasGlobal = false
): SubagentEntry {
  if (!engine) return entry;
  const builtin = entry.builtin || engine.builtin;
  const source: SubagentSource = builtin ? "builtin" : hasGlobal ? "global" : "project";
  const engineDesc = (engine.description || "").trim();
  const builtinEngDesc = BUILTIN_DEFAULT_ENGINE_DESCRIPTIONS[entry.id.toLowerCase()];
  const engineCustomizedDesc = Boolean(engineDesc && (!builtin || !builtinEngDesc || engineDesc !== builtinEngDesc));
  return {
    ...entry,
    builtin,
    source,
    description: entry.description || engine.description,
    descriptionCustomized: Boolean(entry.descriptionCustomized || engineCustomizedDesc),
    model: entry.model || engine.model,
    steps: entry.steps > 0 ? entry.steps : engine.steps,
    prompt: entry.prompt || engine.prompt,
    promptCustomized: entry.promptCustomized,
    mode: typeof rawConfig.mode === "string" ? entry.mode : engine.mode,
    hidden: typeof rawConfig.hidden === "boolean" ? entry.hidden : engine.hidden,
    readOnly: typeof rawConfig.permission?.edit === "string" ? entry.readOnly : engine.readOnly,
  };
}

function toEntry(id: string, entry: Record<string, any>, hasGlobal = false): SubagentEntry {
  const permission = entry.permission && typeof entry.permission === "object" ? entry.permission : {};
  const steps = typeof entry.steps === "number" ? entry.steps : typeof entry.maxSteps === "number" ? entry.maxSteps : 0;
  const builtin = (BUILTIN_SUBAGENT_IDS as readonly string[]).includes(id);
  const rawDesc = typeof entry.description === "string" ? entry.description.trim() : "";
  const rawPrompt = typeof entry.prompt === "string" ? entry.prompt : "";
  return {
    id,
    builtin,
    source: builtin ? "builtin" : hasGlobal ? "global" : "project",
    description: rawDesc,
    descriptionCustomized: rawDesc.length > 0,
    mode: entry.mode === "subagent" ? "subagent" : "all",
    model: typeof entry.model === "string" ? entry.model : "",
    steps: Number.isFinite(steps) && steps > 0 ? Math.floor(steps) : 0,
    hidden: entry.hidden === true,
    disabled: entry.disable === true,
    readOnly: permission.edit === "deny",
    prompt: rawPrompt,
    promptCustomized: rawPrompt.trim().length > 0,
  };
}

/** Global `permission.task`; `inherit` means the engine default (allow). */
export function readGlobalTaskPolicy(
  config: ConfigDoc = workspace.globalConfig
): TaskPermissionMode | "inherit" {
  const task = config?.permission?.task;
  if (task === "allow" || task === "ask" || task === "deny") return task;
  return "inherit";
}

/** Reads one primary agent's delegation policy. */
export function readDelegationPolicy(
  primaryID: string,
  config: ConfigDoc = workspace.globalConfig
): DelegationPolicy {
  const task = agentEntry(config, primaryID).permission?.task;
  if (task === "allow" || task === "ask" || task === "deny") {
    return { kind: "all", action: task };
  }
  if (!task || typeof task !== "object") return { kind: "inherit" };
  const allow: string[] = [];
  let fallback: TaskPermissionMode | null = null;
  for (const [pattern, action] of Object.entries(task as Record<string, unknown>)) {
    if (pattern === "*") {
      if (action === "allow" || action === "ask" || action === "deny") fallback = action;
      continue;
    }
    if (action === "allow") allow.push(pattern);
  }
  if (allow.length > 0) return { kind: "allowlist", allow: allow.sort() };
  if (fallback) return { kind: "all", action: fallback };
  return { kind: "inherit" };
}

/**
 * Builds the `permission.task` value for one primary agent. Existing allow
 * patterns that are no longer selected are sent as `null` so the gateway's
 * deep merge drops them instead of leaving a stale grant behind.
 */
export function buildDelegationTaskValue(
  current: unknown,
  policy: DelegationPolicy
): Record<string, TaskPermissionMode | null> | TaskPermissionMode | null {
  if (policy.kind === "inherit") return null;
  if (policy.kind === "all") return policy.action;
  const value: Record<string, TaskPermissionMode | null> = { "*": "deny" };
  for (const id of policy.allow) value[id] = "allow";
  if (current && typeof current === "object") {
    for (const key of Object.keys(current as Record<string, unknown>)) {
      if (key === "*" || key in value) continue;
      value[key] = null;
    }
  }
  return value;
}

function normalizeTaskAction(raw: unknown): TaskPermissionMode | "" {
  if (typeof raw !== "string") return "";
  const clean = raw.trim().toLowerCase();
  return clean === "allow" || clean === "ask" || clean === "deny" ? clean : "";
}

function globPatternToRegex(pattern: string): RegExp {
  const escaped = pattern.replace(/[.+^${}()|[\]\\]/g, "\\$&").replace(/\*/g, ".*").replace(/\?/g, ".");
  return new RegExp(`^${escaped}$`, "i");
}

function evalWildcardTaskPolicy(raw: unknown, subagentID: string): TaskPermissionMode | "" {
  const direct = normalizeTaskAction(raw);
  if (direct) return direct;
  if (!raw || typeof raw !== "object") return "";
  const target = subagentID.trim();
  if (!target) return "";
  let bestAction: TaskPermissionMode | "" = "";
  let bestSpecificity = -1;
  let bestRank = -1;
  const actionRank = (a: TaskPermissionMode) => (a === "deny" ? 3 : a === "ask" ? 2 : 1);
  for (const [pattern, val] of Object.entries(raw as Record<string, unknown>)) {
    const act = normalizeTaskAction(val);
    if (!act) continue;
    const trimmed = pattern.trim();
    if (!trimmed) continue;
    let specificity = -1;
    if (trimmed === "*") {
      specificity = 0;
    } else if (!/[*?]/.test(trimmed)) {
      if (trimmed.toLowerCase() === target.toLowerCase()) specificity = 2;
    } else if (globPatternToRegex(trimmed).test(target)) {
      specificity = 1;
    }
    if (specificity < 0) continue;
    const rank = actionRank(act);
    if (specificity > bestSpecificity || (specificity === bestSpecificity && rank > bestRank)) {
      bestSpecificity = specificity;
      bestRank = rank;
      bestAction = act;
    }
  }
  return bestAction;
}

/** Evaluates effective task delegation decision mirroring backend `llm.EvalTaskPolicyDecision`. */
export function evalTaskPolicyDecision(
  primaryID: string,
  subagentID: string,
  config: ConfigDoc = workspace.globalConfig
): TaskPermissionMode {
  const primaryDecision = evalWildcardTaskPolicy(agentEntry(config, primaryID).permission?.task, subagentID);
  if (primaryDecision) return primaryDecision;
  const globalDecision = evalWildcardTaskPolicy(config?.permission?.task, subagentID);
  if (globalDecision) return globalDecision;
  return "allow";
}

/** Ids a primary agent may invoke right now, or null when unrestricted. */
export function effectiveAllowedSubagents(
  primaryID: string,
  subagentIDs: string[],
  config: ConfigDoc = workspace.globalConfig
): string[] | null {
  const primaryTask = agentEntry(config, primaryID).permission?.task;
  const globalTask = config?.permission?.task;
  if (primaryTask === undefined && globalTask === undefined) return null;
  const allowed = subagentIDs.filter((id) => evalTaskPolicyDecision(primaryID, id, config) !== "deny");
  if (allowed.length === subagentIDs.length) {
    const policy = readDelegationPolicy(primaryID, config);
    if (policy.kind === "inherit" && readGlobalTaskPolicy(config) !== "deny") return null;
    if (policy.kind === "all" && policy.action !== "deny") return null;
  }
  return allowed;
}

/** Legacy `subagent_model`, written by older Hoxi versions but ignored by OpenCode. */
export function legacySubagentModel(config: ConfigDoc = workspace.globalConfig): string {
  return typeof config?.subagent_model === "string" ? config.subagent_model : "";
}

async function patchAgent(id: string, patch: Record<string, unknown>): Promise<void> {
  await patchGlobalConfig({ agent: { [id]: patch } });
}

export async function updateSubagent(
  id: string,
  patch: {
    model?: string | null;
    description?: string | null;
    prompt?: string | null;
    steps?: number | null;
    hidden?: boolean | null;
    disable?: boolean | null;
    readOnly?: boolean;
  }
): Promise<void> {
  const entry: Record<string, unknown> = {};
  if (patch.model !== undefined) entry.model = patch.model || null;
  if (patch.description !== undefined) entry.description = patch.description || null;
  if (patch.prompt !== undefined) entry.prompt = patch.prompt || null;
  if (patch.steps !== undefined) entry.steps = patch.steps && patch.steps > 0 ? patch.steps : null;
  if (patch.hidden !== undefined) entry.hidden = patch.hidden ? true : null;
  if (patch.disable !== undefined) entry.disable = patch.disable ? true : null;
  if (patch.readOnly !== undefined) {
    // Only a read-only agent needs an override; sending `allow` would quietly
    // weaken a stricter global edit policy.
    entry.permission = { edit: patch.readOnly ? "deny" : null };
  }
  await patchAgent(id, entry);
  // A stale engine snapshot otherwise resurrects the old binding when the
  // user clears it. Reload so genuine project overrides still appear.
  if (patch.model !== undefined) await refreshSubagentCatalog();
}

export async function createSubagent(input: {
  id: string;
  description: string;
  prompt: string;
  model?: string;
  readOnly?: boolean;
}): Promise<void> {
  if (isReservedAgentID(input.id)) {
    throw new Error(`Reserved agent id: ${input.id}`);
  }
  const entry: Record<string, unknown> = {
    mode: "subagent",
    description: input.description,
    prompt: input.prompt,
  };
  if (input.readOnly) entry.permission = { edit: "deny" };
  if (input.model) entry.model = input.model;
  await patchAgent(input.id, entry);
}

export async function deleteSubagent(id: string): Promise<void> {
  await patchGlobalConfig({ agent: { [id]: null } });
}

export async function setGlobalTaskPolicy(mode: TaskPermissionMode | "inherit"): Promise<void> {
  await patchGlobalConfig({ permission: { task: mode === "inherit" ? null : mode } });
}

export async function setDelegationPolicy(
  primaryID: string,
  policy: DelegationPolicy
): Promise<void> {
  const current = agentEntry(workspace.globalConfig, primaryID).permission?.task;
  const value = buildDelegationTaskValue(current, policy);
  await patchAgent(primaryID, { permission: { task: value } });
}

/** Moves the ignored legacy key onto `general`, the closest equivalent. */
export async function migrateLegacySubagentModel(): Promise<void> {
  const legacy = legacySubagentModel();
  if (!legacy) return;
  await patchGlobalConfig({ subagent_model: null, agent: { general: { model: legacy } } });
}

const ECONOMY_FAMILIES = new Set(["gemini-flash", "gpt-nano", "claude-haiku"]);
// Match model tier tokens, not the trailing "mini" in every Gemini model.
const ECONOMY_ID_RE = /(?:^|[-_/.])(?:flash|mini|nano|haiku)(?:$|[-_/.0-9])/i;
const EXCLUDE_SUBAGENT_MODEL_RE = /(image|imagen|dall-e|flux|embed|whisper|tts|rerank|moderation|veo|sora)/i;

/**
 * Recommends a fast, low-cost tool-calling model (`providerID/modelID`) for
 * read-only exploration subagents (`explore`, `scout`), preferring the active
 * model's own provider when available.
 */
export function recommendEconomySubagentModel(
  preferredProviderID = workspace.selectedModel?.providerID
): string | null {
  const eligible = new Set(getSubagentProviderModelGroups().flatMap((group) => group.models.map((m) => m.fullKey)));
  const orderedProviders = [...workspace.providers].sort((a, b) => {
    const aPref = a.id === preferredProviderID ? 1 : 0;
    const bPref = b.id === preferredProviderID ? 1 : 0;
    if (aPref !== bPref) return bPref - aPref;
    return a.id.localeCompare(b.id);
  });

  for (const prov of orderedProviders) {
    if (prov.id === "hoxi-official") continue;
    const candidates = Object.values(prov.models || {}).filter((m) => {
      if (!m?.id || !eligible.has(`${prov.id}/${m.id}`) || EXCLUDE_SUBAGENT_MODEL_RE.test(m.id)) return false;
      if (m.tool_call === false || m.capabilities?.toolcall === false) return false;
      const outMods = m.modalities?.output || [];
      if (outMods.length > 0 && !outMods.includes("text")) return false;
      return ECONOMY_FAMILIES.has(m.family || "") || ECONOMY_ID_RE.test(m.id);
    });
    if (candidates.length === 0) continue;
    candidates.sort((a, b) => {
      const aLite = /lite|nano/i.test(a.id) ? 1 : 0;
      const bLite = /lite|nano/i.test(b.id) ? 1 : 0;
      if (aLite !== bLite) return aLite - bLite;
      return a.id.localeCompare(b.id);
    });
    return `${prov.id}/${candidates[0].id}`;
  }
  return null;
}

/**
 * Assigns the recommended economy model to built-in read-only subagents (`explore`, `scout`)
 * that do not already have an explicit model override.
 */
export async function applyEconomyModelToReadOnlySubagents(): Promise<string | null> {
  const recommended = recommendEconomySubagentModel();
  if (!recommended) return null;
  const current = agentMap(workspace.globalConfig);
  const patch: Record<string, unknown> = {};
  for (const id of ["explore", "scout"] as const) {
    const existing = current[id];
    if (existing && typeof existing === "object" && typeof existing.model === "string" && existing.model.trim()) {
      continue;
    }
    patch[id] = { model: recommended, permission: { edit: "deny" } };
  }
  if (Object.keys(patch).length > 0) {
    await patchGlobalConfig({ agent: patch });
  }
  return recommended;
}

/**
 * Single source of truth for delegatable subagents in Composer `@` autocomplete,
 * Convoy task pickers, and Subagent Roster actions.
 */
export function listDelegatableSubagents(options?: {
  primaryMode?: string;
  runtime?: SessionRuntime | string | null;
  includeHidden?: boolean;
  config?: ConfigDoc;
}): SubagentEntry[] {
  if (!supportsSubagentDelegationRuntime(options?.runtime)) {
    return [];
  }
  const config = options?.config ?? workspace.globalConfig;
  const primaryMode = (options?.primaryMode || "build").trim().toLowerCase() || "build";
  const all = readSubagents(config).filter((entry) => !entry.disabled);
  const allowed = effectiveAllowedSubagents(
    primaryMode,
    all.map((entry) => entry.id),
    config
  );
  const allowedSet = allowed ? new Set(allowed.map((id) => id.toLowerCase())) : null;
  return all
    .filter((entry) => {
      if (!options?.includeHidden && entry.hidden) return false;
      if (options?.runtime === "opencode" && LOCAL_CLI_RUNTIME_PROVIDERS.has(entry.model.split("/")[0])) return false;
      if (allowedSet && !allowedSet.has(entry.id.toLowerCase())) return false;
      return true;
    })
    .map((entry) =>
      primaryMode === "plan" && !entry.readOnly ? { ...entry, readOnly: true } : entry
    );
}

/** True when a concrete image/video generation model is explicitly pinned (cannot delegate). */
export function isDedicatedMediaModelSelected(model?: SelectedModel | null): boolean {
  if (!model?.providerID || !model?.modelID) return false;
  if (model.providerID === AUTO_PROVIDER_ID || model.providerID === ORCHESTRATOR_PROVIDER_ID) {
    return false;
  }
  return (
    isImageGenerationModel(model.providerID, model.modelID) ||
    isVideoGenerationModel(model.providerID, model.modelID)
  );
}

function effectiveSessionModelForDelegation(
  sessionID?: string | null,
  overrideModel?: SelectedModel | null
): SelectedModel | null | undefined {
  if (overrideModel !== undefined) return overrideModel;
  return sessionID ? workspace.aiBySession[sessionID]?.model : workspace.defaultAI.model;
}

/**
 * Single source of truth for whether a session's active runtime and selected
 * model support explicit `@agent` subagent delegation UI & dispatch.
 */
export function canDelegateSubagentsInSession(
  sessionID?: string | null,
  overrideModel?: SelectedModel | null
): boolean {
  const runtimeModel = effectiveSessionModelForDelegation(sessionID, overrideModel);
  const runtime = effectiveSessionRuntimeForModel(sessionID, runtimeModel);
  if (!supportsSubagentDelegationRuntime(runtime)) return false;
  const mediaModel =
    overrideModel !== undefined ? overrideModel : (runtimeModel ?? sessionAIConfig(sessionID ?? null).model);
  return !isDedicatedMediaModelSelected(mediaModel);
}

/**
 * Resolves the delegatable subagent roster for a specific session, gating by
 * effective target runtime, non-media model capability, and `permission.task`.
 */
export function listSessionDelegatableSubagents(
  sessionID?: string | null,
  options?: {
    primaryMode?: string;
    includeHidden?: boolean;
    config?: ConfigDoc;
    overrideModel?: SelectedModel | null;
  }
): SubagentEntry[] {
  const aiCfg = sessionAIConfig(sessionID ?? null);
  const runtimeModel = effectiveSessionModelForDelegation(sessionID, options?.overrideModel);
  const runtime = effectiveSessionRuntimeForModel(sessionID, runtimeModel);
  if (!supportsSubagentDelegationRuntime(runtime)) return [];
  const mediaModel =
    options?.overrideModel !== undefined ? options.overrideModel : (runtimeModel ?? aiCfg.model);
  if (isDedicatedMediaModelSelected(mediaModel)) return [];
  return listDelegatableSubagents({
    primaryMode: options?.primaryMode ?? (aiCfg.agent || "build"),
    runtime,
    includeHidden: options?.includeHidden,
    config: options?.config,
  });
}

// ---------------------------------------------------------------------------
// Per-session Composer delegated subagent selection (`@review`, `@explore`, ...).

const [composerSubagentStore, setComposerSubagentStore] = createStore<{
  selectedBySession: Record<string, string | null>;
}>({
  selectedBySession: {},
});

function composerSubagentSessionKey(sessionID?: string | null, directory?: string | null): string {
  if (sessionID) return sessionID;
  const dir = normalizeFolderPath(directory ?? workspace.rootDir);
  return dir ? `__new__:${dir}` : "__new__";
}

export function getComposerSubagent(
  sessionID?: string | null,
  directory?: string | null
): string | null {
  return composerSubagentStore.selectedBySession[composerSubagentSessionKey(sessionID, directory)] ?? null;
}

export function selectComposerSubagent(
  sessionID: string | null | undefined,
  subagentID: string | null,
  directory?: string | null
): void {
  const key = composerSubagentSessionKey(sessionID, directory);
  const clean = normalizeAgentID(subagentID);
  setComposerSubagentStore("selectedBySession", key, clean || null);
}

export function transferDraftComposerSubagent(
  toSessionID: string,
  directory?: string | null
): void {
  const fromKey = composerSubagentSessionKey(null, directory);
  const current = composerSubagentStore.selectedBySession[fromKey] ?? null;
  setComposerSubagentStore("selectedBySession", fromKey, null);
  setComposerSubagentStore("selectedBySession", toSessionID, current);
}

export function migrateRootlessComposerSubagent(toDirectory: string): void {
  const nextDir = normalizeFolderPath(toDirectory);
  if (!nextDir) return;
  const rootless = composerSubagentStore.selectedBySession["__new__"] ?? null;
  const nextKey = composerSubagentSessionKey(null, nextDir);
  if (rootless && !composerSubagentStore.selectedBySession[nextKey]) {
    setComposerSubagentStore("selectedBySession", nextKey, rootless);
    setComposerSubagentStore("selectedBySession", "__new__", null);
  }
}

export function forgetComposerSubagents(sessionIDs: readonly string[]): void {
  for (const id of sessionIDs) {
    if (!id) continue;
    setComposerSubagentStore("selectedBySession", id, undefined as unknown as null);
  }
}

/** Extracts persisted delegated subagent metadata from a user turn's parts. */
export function extractUserTurnSubagent(
  parts: readonly MessagePart[]
): DelegatedUserTurnSubagent | null {
  for (const part of parts) {
    if (part.type !== "text") continue;
    const meta = (part as { metadata?: Record<string, unknown> }).metadata;
    const raw = meta?.hoxiSubagent;
    if (!raw || typeof raw !== "object") continue;
    const rec = raw as Record<string, unknown>;
    const id = typeof rec.id === "string" ? normalizeAgentID(rec.id) : "";
    if (!id) continue;
    return {
      id,
      ...(typeof rec.readOnly === "boolean" ? { readOnly: rec.readOnly } : {}),
      ...(typeof rec.model === "string" && rec.model.trim() ? { model: rec.model.trim() } : {}),
    };
  }
  return null;
}

/** Resolves the delegated subagent/agent ID owning a child or convoy session. */
export function resolveSessionDelegatedAgent(sessionID?: string | null): string {
  const sid = (sessionID || "").trim();
  if (!sid) return "";
  const session = projectSessionByID(sid);
  if (!session) return "";
  const explicit = normalizeAgentID(session.agent);
  if (explicit) return explicit;
  const mode = normalizeAgentID(session.mode);
  if (mode && !NON_SUBAGENT_IDS.has(mode.toLowerCase())) {
    return mode;
  }
  return "";
}
