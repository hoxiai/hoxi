// web/src/store/delegation-nav.ts
// Cross-workspace navigation helpers for delegations (separated from
// ./delegations so session-lifecycle cleanup never forms an import cycle with
// ./deep-link).
import {
  markDelegationSentBack,
  type DelegationItem,
} from "../services/delegations-api";
import { fillDesktopComposer } from "../services/desktop-events";
import { openSessionDeepLink } from "./deep-link";
import {
  applyUpdatedDelegationInCache,
  formatDelegationResultForComposer,
  schedulePendingDelegationComposerFill,
} from "./delegations";
import {
  findWorkspaceProfileById,
  workspacePrimaryFolder,
} from "./workspace-folders";
import { workspace } from "./workspace-state";

export function jumpToDelegationSession(
  sessionID: string,
  directory?: string,
  messageID?: string,
  projectID?: string
): void {
  const sid = sessionID.trim();
  if (!sid) return;
  const profile = projectID?.trim()
    ? findWorkspaceProfileById(projectID.trim())
    : undefined;
  const resolvedDir =
    (profile ? workspacePrimaryFolder(profile) : "") ||
    directory?.trim() ||
    undefined;
  openSessionDeepLink({
    sessionID: sid,
    directory: resolvedDir,
    messageID: messageID?.trim() || undefined,
    surface: "code",
  });
}

export async function bringDelegationResultBack(
  item: DelegationItem,
  fallbackSummary?: string
): Promise<void> {
  const text = formatDelegationResultForComposer(item, fallbackSummary);
  try {
    const updated = await markDelegationSentBack(item.id);
    applyUpdatedDelegationInCache(updated);
  } catch (err) {
    console.error("Failed to mark delegation sent back:", err);
  }

  if (
    workspace.activeSessionID === item.sourceSessionID &&
    !workspace.bootstrappingSessions
  ) {
    fillDesktopComposer(text);
    return;
  }
  schedulePendingDelegationComposerFill(item.sourceSessionID, text);
  jumpToDelegationSession(
    item.sourceSessionID,
    item.sourceDirectory,
    undefined,
    item.sourceProjectID
  );
}
