package delegation

import (
	"context"
	"errors"
)

const (
	StatusRunning   = "running"
	StatusAwaiting  = "awaiting"
	StatusCompleted = "completed"
	StatusError     = "error"
)

const (
	maxTitleRunes       = 160
	maxPromptRunes      = 64000
	maxContextNoteRunes = 32000
	maxSummaryRunes     = 2400
	maxListedItems      = 100
)

var (
	ErrNotFound                = errors.New("delegation not found")
	ErrUnattendedForbidden     = errors.New("cross-workspace delegation is disabled in unattended mode")
	ErrRestrictedSession       = errors.New("restricted or subagent sessions cannot delegate across workspaces")
	ErrNestedDelegation        = errors.New("a delegated session cannot delegate again to another workspace")
	ErrSourceSessionNotFound   = errors.New("source session not found")
	ErrTargetWorkspaceNotFound = errors.New("target workspace must be a registered visible workspace")
	ErrSameWorkspace           = errors.New("target workspace must be different from the current workspace")
	ErrInvalidSandboxMode      = errors.New("sandboxMode must be \"worktree\" or \"local\"")
	ErrBackendUnavailable      = errors.New("delegation backend is unavailable")
)

// Delegation records a user-approved cross-workspace task handoff linking a
// source session in Workspace A to an independent root session in Workspace B.
type Delegation struct {
	ID string `json:"id"`

	SourceSessionID      string `json:"sourceSessionID"`
	SourceProjectID      string `json:"sourceProjectID,omitempty"`
	SourceWorkspaceName  string `json:"sourceWorkspaceName,omitempty"`
	SourceWorkspaceColor string `json:"sourceWorkspaceColor,omitempty"`
	SourceDirectory      string `json:"sourceDirectory"`
	SourceSessionTitle   string `json:"sourceSessionTitle,omitempty"`
	SourceMessageID      string `json:"sourceMessageID,omitempty"`
	SourceMissing        bool   `json:"sourceMissing,omitempty"`

	TargetSessionID      string `json:"targetSessionID"`
	TargetProjectID      string `json:"targetProjectID,omitempty"`
	TargetWorkspaceName  string `json:"targetWorkspaceName,omitempty"`
	TargetWorkspaceColor string `json:"targetWorkspaceColor,omitempty"`
	TargetDirectory      string `json:"targetDirectory"`
	TargetSessionTitle   string `json:"targetSessionTitle,omitempty"`
	TargetMissing        bool   `json:"targetMissing,omitempty"`

	Title       string `json:"title"`
	Prompt      string `json:"prompt"`
	ContextNote string `json:"contextNote,omitempty"`
	SandboxMode string `json:"sandboxMode,omitempty"`
	Runtime     string `json:"runtime,omitempty"`
	ProviderID  string `json:"providerID,omitempty"`
	ModelID     string `json:"modelID,omitempty"`

	Status        string `json:"status"`
	ResultSummary string `json:"resultSummary,omitempty"`
	Error         string `json:"error,omitempty"`
	SentBackAt    int64  `json:"sentBackAt,omitempty"`
	CreatedAt     int64  `json:"createdAt"`
	UpdatedAt     int64  `json:"updatedAt"`
	CompletedAt   int64  `json:"completedAt,omitempty"`
}

// CreateRequest is the JSON payload for POST /api/hoxi/delegations.
type CreateRequest struct {
	SourceSessionID string `json:"sourceSessionID"`
	SourceMessageID string `json:"sourceMessageID,omitempty"`
	TargetProjectID string `json:"targetProjectID,omitempty"`
	TargetDirectory string `json:"targetDirectory,omitempty"`
	Title           string `json:"title,omitempty"`
	Prompt          string `json:"prompt"`
	ContextNote     string `json:"contextNote,omitempty"`
	SandboxMode     string `json:"sandboxMode,omitempty"`
	Runtime         string `json:"runtime,omitempty"`
	ProviderID      string `json:"providerID,omitempty"`
	ModelID         string `json:"modelID,omitempty"`
}

// SessionDelegations summarizes cross-workspace delegation relationships for a
// single session: at most one incoming link (when this session was delegated
// from another workspace) plus any outgoing delegations created from it.
type SessionDelegations struct {
	SessionID string       `json:"sessionID"`
	Incoming  *Delegation  `json:"incoming,omitempty"`
	Outgoing  []Delegation `json:"outgoing"`
}

// WorkspaceInfo describes a registered workspace profile resolved by gateway.
type WorkspaceInfo struct {
	ID         string
	Name       string
	Color      string
	PrimaryDir string
	Surface    string
	Hidden     bool
	Archived   bool
}

// SessionSnapshot captures the live state of a session without importing
// internal/runner into internal/delegation.
type SessionSnapshot struct {
	Exists        bool
	ID            string
	ProjectID     string
	ParentID      string
	Directory     string
	Title         string
	Runtime       string
	ProviderID    string
	ModelID       string
	Surface       string
	Busy          bool
	AwaitingReply bool
	Archived      bool
	Restricted    bool
	LastReply     string
	LastError     string
}

// TargetSessionSpec describes the independent root session to create in the
// target workspace.
type TargetSessionSpec struct {
	Title       string
	Directory   string
	SandboxMode string
	Runtime     string
	ProviderID  string
	ModelID     string
	Mode        string
}

// Backend abstracts runner, workspace, and worktree operations injected by the
// Tier 2 gateway.
type Backend interface {
	ResolveWorkspace(projectID, directory string) (WorkspaceInfo, bool)
	InspectSession(sessionID string) SessionSnapshot
	IsUnattendedMode() bool
	CanIsolate(directory string) bool
	CreateTargetSession(ctx context.Context, spec TargetSessionSpec) (SessionSnapshot, error)
	StartTargetPrompt(ctx context.Context, sessionID, prompt, mode, providerID, modelID string) error
	NotifyDelegationUpdated(d Delegation)
	NotifyDelegationDeleted(id, sourceSessionID, targetSessionID string)
}
