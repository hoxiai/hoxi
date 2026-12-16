import { createSignal } from "solid-js";
import { runnerAPI, type AgyChannelStatus } from "../services/runner-api";
import type { AutoFailoverError, TurnDispatchState } from "./auto-failover";
import { AUTO_PROVIDER_ID, detectRequiredAttachmentModalities, isCandidateCoolingDown, isNonChatUtilityModelID, modelSupportsModalityInput } from "./auto-models";
import { matchesModelSlot, normalizeStoredModelCapabilities } from "./model-capabilities";
import { LOCAL_CLI_RUNTIME_PROVIDERS } from "./provider-catalog";
import { resolveSessionTargetRuntime, sessionDirectory } from "./session-query";
import { ORCHESTRATOR_PROVIDER_ID, readStorageJSON, workspace, writeStorageJSON, type SelectedModel } from "./workspace-state";

const KEY = "hoxi.cli-failover:v1";
export type { AgyChannelStatus };
const [agyChannelResetRevision, notifyReset] = createSignal(0);
export { agyChannelResetRevision };
export async function fetchAgyChannel(change?: { strictProxy: boolean } | { reset: true }, geminiModel?: string) {
  const status = await runnerAPI.agyChannel(change, geminiModel);
  if (change && "reset" in change) notifyReset((revision) => revision + 1);
  return status;
}
const [revision, setRevision] = createSignal(0);
export const CLI_BACKUP_COUNT = 3;
export interface CLIBackupRule { enabled: boolean; targets: string[] }
export interface CLIBackupPlan { source: string; directory: string; targets: string[] }

// Keep the approval list local to this desktop. Read it again before sending
// so disabling a rule in a second window revokes in-flight consent too.
export function cliBackupRule(source: string): CLIBackupRule {
  revision();
  const rule = readStorageJSON<Record<string, CLIBackupRule>>(KEY)?.[source];
  if (!rule || !Array.isArray(rule.targets) || rule.targets.some((key) => typeof key !== "string")) {
    return { enabled: false, targets: [] };
  }
  return { enabled: rule.enabled === true, targets: rule.targets.slice(0, CLI_BACKUP_COUNT) };
}

export function updateCLIBackupRule(source: string, rule: CLIBackupRule): boolean {
  if (!LOCAL_CLI_RUNTIME_PROVIDERS.has(source)) return false;
  const rules = readStorageJSON<Record<string, CLIBackupRule>>(KEY);
  const targets = Array.from({ length: CLI_BACKUP_COUNT }, (_, i) => rule.targets[i] || "");
  const next = { enabled: rule.enabled && targets.some(Boolean), targets };
  writeStorageJSON(KEY, { ...rules, [source]: next });
  setRevision((v) => v + 1);
  return JSON.stringify(cliBackupRule(source)) === JSON.stringify(next);
}

export function resetCLIBackupRules(): void {
  writeStorageJSON(KEY, {});
  setRevision((v) => v + 1);
}

export function sharesCLIChannel(a: string, b: string): boolean {
  // A Gemini CLI selection can resolve to agy depending on model and login.
  const google = (id: string) => id === "antigravity" || id === "gemini-cli";
  return a === b || (google(a) && google(b));
}

export function isExternalCLITarget(sessionID: string, provider: string): boolean {
  return LOCAL_CLI_RUNTIME_PROVIDERS.has(provider) && resolveSessionTargetRuntime(sessionID, provider) === provider;
}

export function cliBackupCandidates(source: string): SelectedModel[] {
  const connected = new Set(workspace.connectedProviders);
  const disabled = Array.isArray(workspace.globalConfig?.disabled_providers) ? workspace.globalConfig.disabled_providers : [];
  const out: SelectedModel[] = [];
  for (const p of workspace.providers) {
    if (!connected.has(p.id) || disabled.includes(p.id) || p.id.includes("/") || sharesCLIChannel(source, p.id) ||
        p.source === "auto" || p.id === AUTO_PROVIDER_ID || p.id === ORCHESTRATOR_PROVIDER_ID) continue;
    for (const [id, model] of Object.entries(p.models || {})) {
      if (!id || isNonChatUtilityModelID(id) || !matchesModelSlot(normalizeStoredModelCapabilities(id, model), "chat")) continue;
      out.push({ providerID: p.id, modelID: id });
    }
  }
  return out;
}

export function captureCLIBackupPlan(sessionID: string, source: string | undefined, directory?: string): CLIBackupPlan | undefined {
  if (!source || !directory || !isExternalCLITarget(sessionID, source)) return;
  const rule = cliBackupRule(source);
  if (!rule.enabled || !rule.targets.some(Boolean)) return;
  return { source, directory, targets: rule.targets };
}

export function isCLIBackupAuthorized(sessionID: string, plan: CLIBackupPlan, target: SelectedModel): boolean {
  if (sessionDirectory(sessionID) !== plan.directory) return false;
  const rule = cliBackupRule(plan.source);
  const key = `${target.providerID}/${target.modelID}`;
  return rule.enabled && plan.targets.includes(key) && rule.targets.includes(key) &&
    cliBackupCandidates(plan.source).some((c) => c.providerID === target.providerID && c.modelID === target.modelID);
}

export function nextCLIBackup(sessionID: string, state: TurnDispatchState, error: AutoFailoverError): SelectedModel | undefined {
  const plan = state.cliPlan;
  if (!plan || state.poolID || state.subagent || state.skillSelection || !state.requestID ||
      error.data?.cliRequestId !== state.requestID || error.data?.cliCanFallback !== true ||
      !isExternalCLITarget(sessionID, state.target.providerID)) return;
  const required = detectRequiredAttachmentModalities(state.attachments);
  const attempted = [...state.triedKeys].map((key) => key.split("/", 1)[0]);
  for (const key of plan.targets) {
    const slash = key.indexOf("/");
    if (slash <= 0) continue;
    const target = { providerID: key.slice(0, slash), modelID: key.slice(slash + 1) };
    if (attempted.some((id) => sharesCLIChannel(id, target.providerID)) ||
        !isCLIBackupAuthorized(sessionID, plan, target) || isCandidateCoolingDown(target.providerID, target.modelID) ||
        !required.every((m) => modelSupportsModalityInput(target.providerID, target.modelID, m, sessionID))) continue;
    return target;
  }
}
