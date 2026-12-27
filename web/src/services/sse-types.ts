// web/src/services/sse-types.ts
// Unified Hoxi SSE & session timeline contract (compatible across Hoxi Native Engine,
// Claude Code, Codex, OpenCode, Antigravity, Gemini CLI, Qoder, and CodeBuddy).

export type SessionRuntime = "opencode" | "native" | "codex" | "antigravity" | "gemini-cli" | "claude-code" | "codebuddy" | "qoder";
export type SessionSurface = "code" | "work";

export interface SessionCapabilities {
  approval?: boolean;
  steer?: boolean;
  resume?: boolean;
  revert?: boolean;
  fork?: boolean;
  attachments?: boolean;
  costStats?: boolean;
  /** Hoxi can compact the context itself (Native & OpenCode). */
  compact?: boolean;
}

export interface SessionInfo {
  id: string;
  title: string;
  titleUpdatedAt?: number;
  slug?: string;
  projectID?: string;
  parentID?: string;
  scheduleID?: string;
  surface?: SessionSurface;
  directory?: string;
  runtime?: SessionRuntime;
  mode?: string;
  /** Delegated subagent/agent profile ID that owns this session (child subagent or convoy task). */
  agent?: string;
  managed?: boolean;
  awaitingReply?: boolean;
  sandboxMode?: "local" | "worktree";
  commandSandbox?: boolean;
  readOnlyPaths?: string[];
  writablePaths?: string[];
  deniedTools?: string[];
  branch?: string;
  modelID?: string;
  providerID?: string;
  time: {
    created: number;
    updated: number;
    archived?: number;
  };
  revert?: {
    messageID: string;
    partID?: string;
    snapshot?: string;
    diff?: string;
    codeChanged?: boolean;
  };
  capabilities?: SessionCapabilities;
}

export interface MessageError {
  name: string;
  data?: {
    message?: string;
    statusCode?: number;
    isRetryable?: boolean;
    kind?: string;
    retryAfterMs?: number;
    upstream?: Record<string, any>;
    [key: string]: any;
  };
}

export interface MessageTokens {
  reportedCacheInput?: number;
  cacheDrop?: { cause: string; before: number; after: number };
  /** Subtotal included in the billing buckets below. */
  summary?: {
    input: number;
    output: number;
    reasoning: number;
    cacheRead: number;
    cacheWrite: number;
    costUSD: number;
  };
  total?: number;
  /** Single-step parent context window occupancy when turn buckets hold multi-step billing sums. */
  context?: number;
  input: number;
  output: number;
  reasoning: number;
  cache: {
    read: number;
    write: number;
  };
}

export interface MessageInfo {
  id: string;
  sessionID: string;
  role: "user" | "assistant";
  parentID?: string;
  time: {
    created: number;
    completed?: number;
  };
  modelID?: string;
  providerID?: string;
  agent?: string;
  serviceTier?: string;
  /** This user message resumes or steers the existing task. */
  continueTask?: boolean;
  /** Tracks native steering separately from the original prompt. */
  steerDelivery?: "pending" | "consumed" | "not_delivered";
  /** Distinguishes non-interrupting step-boundary append from preemptive steer. */
  steerMode?: "interrupt" | "append";
  /** True for historical turns materialized from external CLI handoff imports. */
  imported?: boolean;
  mode?: string;
  cost?: number;
  tokens?: MessageTokens;
  finish?: string;
  error?: MessageError;
}

export type ToolState =
  | {
      status: "pending";
      input: Record<string, any>;
      raw: string;
      title?: string;
      metadata?: Record<string, any>;
    }
  | {
      status: "running";
      input: Record<string, any>;
      title?: string;
      metadata?: Record<string, any>;
      time: { start: number };
    }
  | {
      status: "completed";
      input: Record<string, any>;
      output: string;
      title: string;
      metadata: Record<string, any>;
      attachments?: Array<{ type?: string; mime: string; filename?: string; url: string }>;
      time: { start: number; end: number; compacted?: number };
    }
  | {
      status: "error";
      input: Record<string, any>;
      error: string;
      title?: string;
      metadata?: Record<string, any>;
      time: { start: number; end: number };
    };

export type MessagePart =
  | {
      id: string;
      sessionID: string;
      messageID: string;
      type: "text";
      text: string;
      metadata?: Record<string, any>;
    }
  | {
      id: string;
      sessionID: string;
      messageID: string;
      type: "file";
      mime: string;
      filename?: string;
      url: string;
    }
  | {
      id: string;
      sessionID: string;
      messageID: string;
      type: "reasoning";
      text: string;
      time: { start: number; end?: number };
      metadata?: Record<string, unknown>;
    }
  | {
      id: string;
      sessionID: string;
      messageID: string;
      type: "tool";
      callID: string;
      tool: string;
      state: ToolState;
    }
  | {
      id: string;
      sessionID: string;
      messageID: string;
      type: "patch";
      hash: string;
      files: string[];
    };

export type ToolPart = Extract<MessagePart, { type: "tool" }>;

export interface SnapshotFileDiff {
  file: string;
  patch?: string;
  before?: string;
  after?: string;
  additions: number;
  deletions: number;
  status?: "added" | "deleted" | "modified";
  movedFrom?: string;
  repo?: string;
  repoDir?: string;
  branch?: string;
  generatedLike?: boolean;
  binary?: boolean;
  large?: boolean;
  stamp?: string;
}

export interface PermissionRequest {
  id: string;
  sessionID: string;
  subagentSessionID?: string;
  directory?: string;
  surface?: "code" | "work";
  permission: string;
  patterns: string[];
  metadata: Record<string, any>;
  always: string[];
  createdAt?: number;
  expiresAt?: number;
  tool?: {
    messageID: string;
    callID: string;
  };
}

export interface ApprovalGrant {
  id: string;
  sessionID: string;
  sessionTitle?: string;
  runtime?: string;
  kind: "bash" | "tool" | "doom_loop" | string;
  tool: string;
  // The raw lookup key (command text or tool+args hash) stays server-side:
  // it can contain credentials that `pattern` redacts.
  pattern: string;
  scope: "session_memory" | string;
  source: "desktop" | string;
  createdAt: number;
  expiresAt?: number;
}

export interface DevelopmentGrant {
  id: string;
  directory: string;
  kind: "project_sdk" | "project_script" | "build_probe";
  executable: string;
  action: string;
  createdAt?: number;
}

export interface ApprovalAuditEntry {
  id: string;
  timestamp: number;
  requestID: string;
  sessionID: string;
  subagentSessionID?: string;
  sessionTitle?: string;
  runtime?: string;
  permission: string;
  tool?: string;
  summary: string;
  directory?: string;
  destructive?: boolean;
  category?: string;
  decision: "once" | "always" | "reject" | "timeout" | "interrupted" | string;
  source: "desktop" | "tunnel" | "system" | "policy" | "exemption" | "own_process" | "sandbox" | string;
  message?: string;
}

export type HighRiskExemption =
  | "env_secrets"
  | "system_credentials"
  | "credential_egress"
  | "publish_deploy"
  | "git_force_push"
  | "privilege_system"
  | "process_control"
  | "destructive_delete"
  | "dynamic_exec";

/** Approval mode and per-tool overrides; the Go gate applies them to every runtime. */
export interface ApprovalPolicy {
  mode: "auto" | "smart" | "manual" | "trusted" | "unattended";
  edit?: "" | "allow" | "ask";
  webfetch?: "" | "allow" | "ask";
  bash?: "" | "allow" | "smart" | "ask";
  highRiskExemptions?: HighRiskExemption[];
  approvalTimeoutSeconds?: number;
  updatedAt?: number;
}

export interface ApprovalPolicyState {
  policy: ApprovalPolicy;
  /** False until the policy was saved once (the desktop migrates legacy settings then). */
  exists: boolean;
}

export interface QuestionOption {
  label: string;
  description: string;
}

export interface QuestionInfo {
  question: string;
  header: string;
  options: QuestionOption[];
  multiple?: boolean;
  custom?: boolean;
}

export interface PlanConsentPreview {
  title?: string;
  summary?: string;
  steps?: string[];
  files?: string[];
  risks?: string[];
}

export interface QuestionRequest {
  id: string;
  sessionID: string;
  subagentSessionID?: string;
  directory?: string;
  surface?: "code" | "work";
  kind?: string;
  plan?: PlanConsentPreview;
  questions: QuestionInfo[];
  createdAt?: number;
  expiresAt?: number;
  tool?: {
    messageID: string;
    callID: string;
  };
}

export type SessionStatus =
  | { type: "idle" }
  | { type: "busy"; stalledSince?: number; compactionRequest?: number }
  | { type: "retry"; attempt: number; message: string; next: number };

export type HoxiEvent =
  | {
      type: "message.updated";
      properties: { sessionID?: string; info: MessageInfo };
    }
  | {
      type: "message.part.updated";
      properties: { sessionID?: string; part: MessagePart };
    }
  | {
      type: "message.part.delta";
      properties: {
        sessionID: string;
        messageID: string;
        partID: string;
        field: string;
        delta: string;
      };
    }
  | {
      type: "message.removed";
      properties: {
        sessionID: string;
        messageID: string;
      };
    }
  | {
      type: "session.steer.updated";
      properties: {
        sessionID: string;
        messageIDs: string[];
      };
    }
  | {
      type: "permission.asked";
      properties: PermissionRequest;
    }
  | {
      type: "permission.replied";
      properties: {
        sessionID: string;
        requestID: string;
        reply: "once" | "always" | "reject";
      };
    }
  | {
      type: "question.asked" | "question.v2.asked";
      properties: QuestionRequest;
    }
  | {
      type: "question.replied" | "question.v2.replied";
      properties: {
        sessionID: string;
        requestID: string;
        answers: string[][];
      };
    }
  | {
      type: "question.rejected" | "question.v2.rejected";
      properties: {
        sessionID: string;
        requestID: string;
      };
    }
  | {
      type: "session.updated" | "session.created";
      properties: {
        info: SessionInfo;
      };
    }
  | {
      type: "session.deleted";
      properties: {
        info?: SessionInfo;
        sessionID?: string;
      };
    }
  | {
      type: "session.status";
      properties: {
        sessionID: string;
        cliRequestId?: string;
        status: SessionStatus;
        turnStartedAt?: number;
      };
    }
  | {
      type: "session.idle";
      properties: {
        sessionID: string;
        cliRequestId?: string;
      };
    }
  | {
      // Hoxi runner watchdog: a busy turn has produced no output since
      // `stalledSince` (unix ms); 0 clears the flag.
      type: "session.stall";
      properties: {
        sessionID: string;
        stalledSince: number;
      };
    }
  | {
      type: "session.diff";
      properties: {
        sessionID: string;
        diff: SnapshotFileDiff[];
      };
    }
  | {
      type: "session.error";
      properties: {
        sessionID?: string;
        error?: MessageError;
        turnStartedAt?: number;
      };
    }
  | {
      // Stream control from /api/hoxi/event: `server.heartbeat` proves the
      // connection is alive; `hoxi.stream.resync` means OpenCode or lagged
      // runner events were missed so clients should reload from snapshots.
      type: "server.heartbeat" | "hoxi.stream.resync";
      properties: {
        seq?: number;
      };
    }
  | {
      // Authoritative busy set for every Hoxi-managed session across all
      // projects. `scope: "managed"` means the runner's process table, so an
      // omitted session really is idle. It lets the sidebar keep showing
      // running work after the user switches projects.
      type: "hoxi.status.snapshot";
      properties: {
        scope: "managed";
        seq?: number;
        busy: string[];
        // sessionID -> unix ms when the turn was flagged as stalled.
        stalled?: Record<string, number>;
        // sessionID -> ordered pending steer user message IDs waiting to be consumed.
        pendingSteer?: Record<string, string[]>;
        compacting?: Record<string, number>;
        // Path-free attribution for busy sessions so collapsed workspaces can
        // show accurate running badges before loading their session lists.
        meta?: Record<
          string,
          {
            projectID?: string;
            parentID?: string;
            surface?: "code" | "work";
            archived?: boolean;
          }
        >;
      };
    }
  | {
      type: "hoxi.schedule.updated";
      properties: {
        scheduleID?: string;
      };
    }
  | {
      type: "hoxi.mcp.guard.updated";
      properties: {
        serverID?: string;
        changeCount?: number;
      };
    }
  | {
      type: "hoxi.intake.updated";
      properties: {
        directory?: string;
        taskID?: string;
      };
    }
  | {
      type: "hoxi.collab.updated";
      properties: {
        directory?: string;
        itemID?: string;
      };
    }
  | {
      type: "hoxi.orchestration.updated";
      properties: {
        planID?: string;
        parentSessionID?: string;
        status?: string;
        finalizeStatus?: string;
        finalizeTurnStatus?: import("./orchestration-api").ConvoyFinalizeTurnStatus;
        mergedAt?: number;
      };
    }
  | {
      type: "hoxi.delegation.updated";
      properties: {
        delegationID?: string;
        sourceSessionID?: string;
        targetSessionID?: string;
        status?: string;
        deleted?: boolean;
      };
    };

/** Legacy type alias retained for compatibility with existing imports and tests. */
export type OpenCodeEvent = HoxiEvent;
