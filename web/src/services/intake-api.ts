// Shared DTOs and extension contract. Detect QA URLs even without an adapter:
// a portal navigation must never fall back to initializing the desktop.

export type IntakeTaskStatus =
  | "staged"
  | "running"
  | "succeeded"
  | "awaiting_retest"
  | "reopened"
  | "resolved"
  | "failed"
  | "rejected";

export interface IntakeLinkItem {
  id: string;
  directory: string;
  projectName: string;
  label: string;
  readOnlyPaths?: string[];
  writablePaths?: string[];
  enabled: boolean;
  portalPath: string;
  localUrl?: string;
  lanUrl?: string;
  relayUrl?: string;
  createdAt: number;
  updatedAt: number;
  expiresAt?: number;
}

export interface IntakeAttachmentRef {
  id: string;
  filename: string;
  mime: string;
  size: number;
  kind: string;
  url?: string;
}

export interface IntakeTaskComment {
  id: string;
  authorRole: "tester" | "developer";
  authorLabel?: string;
  action?: string;
  text: string;
  attachments?: IntakeAttachmentRef[];
  createdAt: number;
}

export interface IntakeTaskItem {
  id: string;
  linkId: string;
  submitterLabel: string;
  directory?: string;
  projectName: string;
  title: string;
  description: string;
  steps?: string;
  attachments?: IntakeAttachmentRef[];
  comments?: IntakeTaskComment[];
  status: IntakeTaskStatus;
  sessionID?: string;
  hasTimeline?: boolean;
  developerNote?: string;
  summary?: string;
  error?: string;
  createdAt: number;
  updatedAt: number;
  revision?: number;
  approvedAt?: number;
  completedAt?: number;
}

export interface SanitizedTodoItem {
  content: string;
  status: string;
}

export interface SanitizedFileChange {
  file: string;
  additions?: number;
  deletions?: number;
}

export interface SanitizedExecutionStep {
  id: string;
  kind: "tool" | "text" | "todo" | "notice";
  category?: string;
  label?: string;
  text?: string;
  status?: "pending" | "running" | "completed" | "error" | string;
  todos?: SanitizedTodoItem[];
  additions?: number;
  deletions?: number;
  files?: SanitizedFileChange[];
  startTime?: number;
  endTime?: number;
}

export interface SanitizedExecutionTurn {
  id: string;
  createdAt: number;
  completedAt?: number;
  steps: SanitizedExecutionStep[];
}

export interface SanitizedExecutionTimeline {
  taskId: string;
  busy: boolean;
  turns: SanitizedExecutionTurn[];
}

export interface PortalBootstrapInfo {
  projectName: string;
  label: string;
  tasks: IntakeTaskItem[];
}

export interface PortalStreamEvent {
  type: "connected" | "heartbeat" | "revoked" | "task.updated" | "timeline.updated";
  taskId?: string;
}

const PORTAL_PATH_RE = /^\/qa\/(hqa_[0-9a-f]{32,128})\/?$/;

export function extractPortalRouteToken(pathname?: string): string | null {
  const target =
    typeof pathname === "string"
      ? pathname
      : typeof window !== "undefined"
        ? window.location.pathname
        : "";
  const match = PORTAL_PATH_RE.exec(target.trim());
  return match ? match[1] : null;
}

export interface IntakeAPI {
  listLinks(directory: string): Promise<IntakeLinkItem[]>;
  createLink(payload: {
    directory: string;
    label: string;
    projectName?: string;
    readOnlyPaths?: string[];
    writablePaths?: string[];
    expiresInHours?: number;
  }): Promise<IntakeLinkItem>;
  updateLink(payload: {
    id: string;
    label?: string;
    readOnlyPaths?: string[];
    writablePaths?: string[];
  }): Promise<IntakeLinkItem>;
  deleteLink(id: string): Promise<void>;
  listTasks(directory?: string): Promise<IntakeTaskItem[]>;
  approveTask(payload: {
    taskId: string;
    directory?: string;
    mode?: string;
    providerID?: string;
    model?: string;
  }): Promise<IntakeTaskItem>;
  updateTaskStatus(payload: {
    taskId: string;
    status: "awaiting_retest" | "rejected" | "resolved" | "cancel";
    developerNote?: string;
  }): Promise<IntakeTaskItem>;
  getPortalInfo(token: string): Promise<PortalBootstrapInfo>;
  uploadPortalFile(token: string, file: File): Promise<IntakeAttachmentRef>;
  submitPortalTask(token: string, payload: {
    title: string;
    description: string;
    steps?: string;
    attachmentIds?: string[];
  }): Promise<IntakeTaskItem>;
  submitPortalFeedback(token: string, payload: {
    taskId: string;
    action: "pass" | "reopen" | "comment";
    text?: string;
    attachmentIds?: string[];
  }): Promise<IntakeTaskItem>;
  getPortalTimeline(token: string, taskId: string): Promise<SanitizedExecutionTimeline>;
  connectPortalStream(token: string, handlers: {
    onEvent: (evt: PortalStreamEvent) => void;
    onConnectionChange?: (connected: boolean) => void;
  }): () => void;
}

export let intakeAPI: IntakeAPI | undefined;

export function setIntakeAPI(api: IntakeAPI | undefined): void {
  intakeAPI = api;
}

export function requireIntakeAPI(): IntakeAPI {
  if (!intakeAPI) throw new Error("QA extension unavailable");
  return intakeAPI;
}
