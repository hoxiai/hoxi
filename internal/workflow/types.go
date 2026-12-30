// Package workflow provides durable workflow state persistence, checkpointing,
// cross-restart recovery classification, and (appId, storeId) store-level
// mutual exclusion locks for Hoxi background and interactive workflows.
package workflow

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
)

const (
	RunIDPrefix   = "wfr_"
	TraceIDPrefix = "trc_"

	MaxStoredRuns     = 500
	MaxRestartRetries = 3
)

// RunStatus identifies the lifecycle state of a durable workflow run.
type RunStatus string

const (
	StatusPending           RunStatus = "pending"
	StatusRunning           RunStatus = "running"
	StatusSuspendedApproval RunStatus = "suspended_approval"
	StatusSuspendedHandoff  RunStatus = "suspended_handoff"
	StatusCompleted         RunStatus = "completed"
	StatusFailed            RunStatus = "failed"
	StatusCancelled         RunStatus = "cancelled"
)

// IsTerminal reports whether a workflow run will make no further progress.
func (s RunStatus) IsTerminal() bool {
	return s == StatusCompleted || s == StatusFailed || s == StatusCancelled
}

// ResumePolicy controls what happens to an in-flight workflow after a restart.
type ResumePolicy string

const (
	ResumePolicyAuto    ResumePolicy = "auto"
	ResumePolicyConfirm ResumePolicy = "confirm"
)

// StepRecord captures one completed deterministic call_tool step so resumed or
// restarted runs never re-execute already-committed side effects.
type StepRecord struct {
	Seq         int    `json:"seq"`
	Key         string `json:"key"`
	Tool        string `json:"tool"`
	Server      string `json:"server,omitempty"`
	Status      string `json:"status"` // "completed" | "error"
	Result      any    `json:"result,omitempty"`
	Error       string `json:"error,omitempty"`
	LeaseID     string `json:"leaseId,omitempty"`
	DurationMs  int64  `json:"durationMs,omitempty"`
	CompletedAt int64  `json:"completedAt"`
}

// SuspensionInfo records why a durable workflow is currently paused and what
// human action (approval reply, browser handoff return, or restart confirmation)
// will resume it in-place from its persisted checkpoint.
type SuspensionInfo struct {
	Kind        string         `json:"kind"` // "approval" | "handoff" | "restart_confirm"
	Reason      string         `json:"reason,omitempty"`
	StepKey     string         `json:"stepKey,omitempty"`
	Tool        string         `json:"tool,omitempty"`
	Server      string         `json:"server,omitempty"`
	Arguments   map[string]any `json:"arguments,omitempty"`
	Domain      string         `json:"domain,omitempty"`
	Redline     string         `json:"redline,omitempty"`
	ApprovalID  string         `json:"approvalId,omitempty"`
	HandoffID   string         `json:"handoffId,omitempty"`
	Approved    bool           `json:"approved,omitempty"`
	Resumed     bool           `json:"resumed,omitempty"`
	SuspendedAt int64          `json:"suspendedAt"`
}

// RunRecord is the persisted durable state machine for one workflow execution.
type RunRecord struct {
	ID             string                `json:"id"`
	TraceID        string                `json:"traceId"`
	SessionID      string                `json:"sessionId"`
	Directory      string                `json:"directory"`
	Runtime        string                `json:"runtime,omitempty"`
	Mode           string                `json:"mode,omitempty"`
	MessageID      string                `json:"messageId,omitempty"`
	AppID          string                `json:"appId,omitempty"`
	StoreID        string                `json:"storeId,omitempty"`
	LeaseID        string                `json:"leaseId,omitempty"`
	ScheduleID     string                `json:"scheduleId,omitempty"`
	Script         string                `json:"script"`
	Args           map[string]any        `json:"args,omitempty"`
	TimeoutSeconds int                   `json:"timeoutSeconds,omitempty"`
	Status         RunStatus             `json:"status"`
	ResumePolicy   ResumePolicy          `json:"resumePolicy"`
	Checkpoint     map[string]any        `json:"checkpoint,omitempty"`
	StepCache      map[string]StepRecord `json:"stepCache,omitempty"`
	ApprovedSteps  map[string]bool       `json:"approvedSteps,omitempty"`
	NextStepSeq    int                   `json:"nextStepSeq"`
	Suspension     *SuspensionInfo       `json:"suspension,omitempty"`
	Result         any                   `json:"result,omitempty"`
	Logs           []string              `json:"logs,omitempty"`
	Error          string                `json:"error,omitempty"`
	RestartCount   int                   `json:"restartCount,omitempty"`
	CreatedAt      int64                 `json:"createdAt"`
	UpdatedAt      int64                 `json:"updatedAt"`
	CompletedAt    int64                 `json:"completedAt,omitempty"`
}

// CreateRunInput initializes a new durable workflow run.
type CreateRunInput struct {
	SessionID      string
	Directory      string
	Runtime        string
	Mode           string
	MessageID      string
	AppID          string
	StoreID        string
	LeaseID        string
	ScheduleID     string
	Script         string
	Args           map[string]any
	TimeoutSeconds int
	ResumePolicy   ResumePolicy
	Checkpoint     map[string]any
}

// RunFilter filters listed durable workflow runs.
type RunFilter struct {
	Status    RunStatus
	SessionID string
	AppID     string
	StoreID   string
	Limit     int
}

// RecoveryMetadata summarizes non-terminal durable workflows that survived a
// service restart and remain resumable (automatically or via one-click resume).
type RecoveryMetadata struct {
	RecoveredAt        int64    `json:"recoveredAt,omitempty"`
	ResumableRunIDs    []string `json:"resumableRunIds"`
	AutoResumedIDs     []string `json:"autoResumedIds,omitempty"`
	NeedsConfirmIDs    []string `json:"needsConfirmIds,omitempty"`
	PendingApprovalIDs []string `json:"pendingApprovalIds,omitempty"`
	PendingHandoffIDs  []string `json:"pendingHandoffIds,omitempty"`
}

// StoreLockInfo describes the active holder of an (appId, storeId) write/browser lock.
type StoreLockInfo struct {
	AppID      string `json:"appId"`
	StoreID    string `json:"storeId"`
	OwnerID    string `json:"ownerId"`
	Kind       string `json:"kind"` // "workflow" | "schedule" | "chat" | "browser"
	Purpose    string `json:"purpose,omitempty"`
	AcquiredAt int64  `json:"acquiredAt"`
}

var (
	ErrRunNotFound        = errors.New("durable workflow run not found")
	ErrStorageUnavailable = errors.New("durable workflow storage unavailable")
	ErrStoreLockBusy      = errors.New("store browser/write lock is currently held by another task")
)

func newRandomID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

func cloneAnyValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneAnyMap(x)
	case map[string]string:
		if x == nil {
			return nil
		}
		out := make(map[string]string, len(x))
		for k, val := range x {
			out[k] = val
		}
		return out
	case []any:
		if x == nil {
			return nil
		}
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = cloneAnyValue(item)
		}
		return out
	case []string:
		if x == nil {
			return nil
		}
		return append([]string(nil), x...)
	default:
		return v
	}
}

func cloneAnyMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = cloneAnyValue(v)
	}
	return out
}

func cloneRunRecord(in RunRecord) RunRecord {
	out := in
	out.Args = cloneAnyMap(in.Args)
	out.Checkpoint = cloneAnyMap(in.Checkpoint)
	out.Result = cloneAnyValue(in.Result)
	if in.StepCache != nil {
		out.StepCache = make(map[string]StepRecord, len(in.StepCache))
		for k, v := range in.StepCache {
			v.Result = cloneAnyValue(v.Result)
			out.StepCache[k] = v
		}
	}
	if in.ApprovedSteps != nil {
		out.ApprovedSteps = make(map[string]bool, len(in.ApprovedSteps))
		for k, v := range in.ApprovedSteps {
			out.ApprovedSteps[k] = v
		}
	}
	if in.Suspension != nil {
		cp := *in.Suspension
		cp.Arguments = cloneAnyMap(in.Suspension.Arguments)
		out.Suspension = &cp
	}
	if in.Logs != nil {
		out.Logs = append([]string(nil), in.Logs...)
	}
	return out
}

func normalizeStoreLockKey(appID, storeID string) string {
	return strings.ToLower(strings.TrimSpace(appID)) + "\x00" + strings.ToLower(strings.TrimSpace(storeID))
}
