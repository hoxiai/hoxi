// web/src/store/workspace.ts
// Flat barrel for the store layer. State lives in ./workspace-state and each
// domain module owns its own actions; this file only re-exports them so that
// components can import everything from "store/workspace".
export * from "./workspace-state";
export * from "./assistant-text";
export * from "./layout";
export * from "./inspector";
export * from "./session-query";
export * from "./session-index";
export * from "./workspace-folders";
export * from "./global-config";
export * from "./workspace-providers";
export * from "./provider-connections";
export * from "./provider-official";
export * from "./provider-catalog";
export * from "./model-limits";
export * from "./session-ai";
export * from "./workspace-projects";
export * from "./workspace-profiles";
export * from "./workspace-session-lists";
export * from "./workspace-sessions";
export * from "./session-lifecycle";
export * from "./session-diffs";
export * from "./workspace-session-messages";
export * from "./session-task-control";
export * from "./prompt-queue";
export * from "./subagent-sessions";
export * from "./session-revert";
export * from "./session-steer";
export * from "./session-stream";
export * from "./session-sandbox";
export * from "./session-status-sync";
export * from "./session-title";
export * from "./session-goal-state";
export * from "./session-goal";
export * from "./git-commit";
export * from "./diff-review";
export * from "./git-attribution";
export * from "./approval-mode";
export * from "./approval-sync";
export * from "./approval-records";
export * from "./development-grants";
export * from "./provider-telemetry";
export * from "./provider-health";
export * from "./settings";
export * from "./daily-pulse";
export * from "./model-pricing";
export * from "./usage-history";
export * from "./request-log";
export * from "./request-recovery";
export * from "./auth-state";
export * from "./handoff";
export * from "./local-cli-quota";
export * from "./updater-state";
export * from "./leaderboard-state";
export * from "./prompt-history";
export * from "./diagnostics";
export * from "./file-links";
export * from "./message-lookup";
export * from "./question-answers";
export * from "./auto-models";
export * from "./auto-pool-defaults";
export * from "./auto-breaker";
export * from "./auto-candidate-status";
export * from "./auto-failover";
export * from "./cli-failover";
export * from "./orchestrator-mode";
export type {
  OrchestratorConfig,
  PromptOrchestrator,
} from "../services/provider-api";
export * from "./skills";
export * from "./terminal-context";
export * from "./app-mention-registry";
export * from "./telemetry";
export * from "./session-capabilities";
export * from "./session-transcripts";
export * from "./renderer-memory";
export * from "./context-contributors";
export * from "./context-protocol";
export * from "./collab-prompt";
export * from "./timeline-activity";
export * from "./transcript-search";
export { createTranscriptSearchClient } from "./transcript-search-client";
export type { SearchPattern } from "./transcript-search-engine";
export * from "./session-history";
export * from "./orchestration";
export * from "./orchestration-parser";
export * from "./orchestration-polling";
export * from "./orchestration-display";
export * from "./orchestration-inline";
export * from "./orchestration-inline-draft";
export * from "./orchestration-scope";
export * from "./orchestration-scope-check";
export * from "./delegations";
export * from "./delegation-nav";
export * from "./session-forward";
export * from "./session-forward-policy";
export * from "./task-progress";
export * from "./turn-guidance";
export * from "./task-overview";
export * from "./task-history";
export * from "./command-sandbox";
export * from "./code-index";
export * from "./browser";
export * from "./browser-engine";
export * from "./computer";
export * from "./computer-grounding";
export * from "./computer-virtual-desktop";
export * from "./browser-controller";
export * from "./browser-clipboard";
export * from "./browser-workflows";
export * from "./browser-developer";
export * from "./browser-input";
export * from "./remote-tunnel";
export * from "./pairing";
export * from "./cloudflared";
export * from "./relay";
export * from "./deep-link";
export * from "./subagent-config";
export * from "./image-viewer";
export * from "./attachment-context-menu";
export * from "./message-clipboard";
export * from "./file-save";
export * from "./share-image";
export * from "./document-viewer";
export * from "./rich-view-registry";
export * from "./markdown-images";
export * from "./media-options";
export * from "./model-capabilities";
export type { FetchedCustomModelItem } from "../services/provider-api";
export * from "./wallpaper-optics";
export * from "./wallpaper";
export * from "./companion";
export * from "./host-profiles";
export * from "./mcp-auth";
export * from "./portal-mode";
export * from "./pending-collab";
export * from "./schedules";
export type {
  ScheduleExecutionSpec,
  ScheduleItem,
  ScheduleMisfirePolicy,
  ScheduleNotifyPolicy,
  SchedulePatchPayload,
  SchedulePreviewResponse,
  ScheduleRunRecord,
  ScheduleRunStatus,
  ScheduleSkillRef,
  ScheduleTriggerKind,
  ScheduleTriggerSpec,
  ScheduleUpsertPayload,
} from "../services/schedules-api";
export type {
  DataProfileItem,
  DataProfileKind,
  DataProfileTestResult,
  DataProfileTier,
  DataProfileUpsertPayload,
  OpenFileDialogResult,
  RemoteHostItem,
  RemoteHostProbeResponse,
  RemoteHostUpsertPayload,
  SSHAuthType,
  SSHConfigHostItem,
  SSHPortForwardItem,
} from "../services/host-profiles-api";
export type {
  MCPAuthDiscoveryResult,
  MCPAuthPollResponse,
  MCPAuthStartRequest,
  MCPAuthStartResponse,
  MCPTokenStatus,
} from "../services/mcp-auth-api";
export type {
  MediaAudioModelOption,
  MediaRolePrefs,
} from "../services/media-api";
export type { CliLinkStatus } from "../services/platform-api";

export * from "./app-grants";
export * from "./desktop-window";
export * from "./folder-prompt";
export * from "./side-chat";
export * from "./turn-undo";
export * from "./mcp-guard";
export * from "./mcp-scope-upgrade";
export * from "./thread-width";
export * from "./time-format";
export type {
  MCPGuardBaselineSummary,
  MCPGuardPendingAlert,
  MCPGuardStatusResponse,
  MCPToolChangeDiff,
} from "../services/mcp-guard-api";
export type {
  TurnUndoAction,
  TurnUndoApplyResponse,
  TurnUndoConflict,
  TurnUndoFilePreview,
  TurnUndoPreviewResponse,
} from "../services/turn-undo-api";
export type {
  DiffReviewSeverity,
  DiffReviewVerdict,
  DroppedPathBlockReason,
  DroppedPathInspection,
  DroppedPathKind,
  DroppedPathScope,
  InspectDroppedPathsResponse,
  WorktreeDiffReviewFinding,
  WorktreeDiffReviewRequest,
  WorktreeDiffReviewResponse,
  WorktreeVerifyConfig,
  WorktreeVerifyState,
} from "../services/worktree-api";
export { errorMessageOf, httpErrorStatus } from "../services/http";
