import type { SessionInfo } from "../services/sse-types";
import { getSessionDelegations } from "./delegations";
import { getCachedProjectSessions, indexedSession, resolveSessionSurface, sessionBelongsToProject } from "./session-index";
import { isSessionArchived, isSessionDeleted, sessionDirectory } from "./session-query";
import { appSettings } from "./settings";
import { resolveParentSessionID } from "./subagent-sessions";
import { normalizeFolderPath, visibleSavedWorkspaces, workspacePrimaryFolder } from "./workspace-folders";
import { workspace, type QueuedPromptItem } from "./workspace-state";

export type ForwardScope = NonNullable<QueuedPromptItem["forward"]>;

export function eligibleForwardSession(session?: SessionInfo): session is SessionInfo {
  return Boolean(session?.id && !session.parentID && !indexedSession(session.id)?.parentID &&
    !session.commandSandbox && !session.deniedTools?.length && !session.readOnlyPaths?.length &&
    !session.writablePaths?.length && !isSessionDeleted(session.id) && !isSessionArchived(session) &&
    resolveSessionSurface(session) === "code");
}

export function canForwardAcrossProjects(sourceID: string) {
  const links = getSessionDelegations(sourceID);
  return appSettings.approvalMode !== "unattended" && links?.sessionID === sourceID && !links.incoming;
}

// The active project may have changed between preview, draft restoration and
// queue drain. Never reclassify a cross-project forward as local on navigation.
export function validForwardScope(id: string, scope: ForwardScope): boolean {
  if (scope.sourceRoot !== scope.root && !canForwardAcrossProjects(scope.sourceID)) return false;
  const local = scope.root === normalizeFolderPath(workspace.rootDir);
  if ((!local || scope.sourceRoot !== scope.root) && !visibleSavedWorkspaces().some(p =>
    p.id === scope.projectID && normalizeFolderPath(workspacePrimaryFolder(p)) === scope.root)) return false;
  const session = (local ? workspace.sessions : getCachedProjectSessions(scope.root))?.find(s => s.id === id);
  return id !== scope.sourceID && eligibleForwardSession(session) && !resolveParentSessionID(id) &&
    sessionBelongsToProject(session, scope.root, scope.projectID) &&
    normalizeFolderPath(sessionDirectory(id)) === scope.directory;
}
