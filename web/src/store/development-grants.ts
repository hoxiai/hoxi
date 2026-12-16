import { createSignal } from "solid-js";
import { t } from "../i18n";
import { parseDevelopmentCommand } from "../policy/development-command.js";
import { hoxiAPI, isRunnerPermissionID } from "../services/api";
import type { DevelopmentGrant, PermissionRequest } from "../services/sse-types";
import { markPermissionResolved } from "./approval-mode";
import { loadApprovalGrants, loadApprovalAudit } from "./approval-records";

const [projectGrants, setProjectGrants] = createSignal<DevelopmentGrant[]>([]);
const [projectGrantsFailed, setProjectGrantsFailed] = createSignal(false);
export { projectGrants, projectGrantsFailed };
let generation = 0;

export async function loadProjectGrants(): Promise<void> {
  const current = ++generation;
  try {
    const grants = await hoxiAPI.listProjectGrants();
    if (current !== generation) return;
    setProjectGrants(Array.isArray(grants) ? grants : []);
    setProjectGrantsFailed(!Array.isArray(grants));
  } catch {
    if (current === generation) setProjectGrantsFailed(true);
  }
}

export async function revokeProjectGrant(id: string): Promise<void> {
  await hoxiAPI.revokeProjectGrant(id);
  setProjectGrants((prev) => prev.filter((g) => g.id !== id));
  await loadProjectGrants();
}

export function developmentGrantOffer(req: PermissionRequest): DevelopmentGrant | undefined {
  const meta = req.metadata;
  const offer = meta?.hoxiDevelopmentGrant as DevelopmentGrant | undefined;
  if (!offer || !isRunnerPermissionID(req.id) || req.permission !== "bash" || req.subagentSessionID ||
    meta.explicitAsk || meta.hoxiApprovalOnceReason || meta.destructive || !req.directory ||
    req.directory !== offer.directory || !/^[a-f0-9]{64}$/.test(offer.id)) return;
  const parsed = parseDevelopmentCommand(meta.command);
  if (parsed && parsed.kind === offer.kind && parsed.executable === offer.executable && parsed.action === offer.action) return offer;
}

export async function approveDevelopmentGrant(req: PermissionRequest, scope: "project" | "session"): Promise<void> {
  const grant = developmentGrantOffer(req);
  const requestID = req.id;
  if (!grant || !(await hoxiAPI.approveDevelopment(requestID, grant.id, grant.directory, scope))) {
    throw new Error(t("approval.grantSaveFailed"));
  }
  markPermissionResolved(requestID);
  void (scope === "project" ? loadProjectGrants() : loadApprovalGrants());
  void loadApprovalAudit();
}
