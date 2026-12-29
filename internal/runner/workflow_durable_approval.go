package runner

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// DurableWorkflowApprovalRequest configures a suspendable approval prompt
// attached to a durable workflow run. When the user answers via
// POST /api/hoxi/permission/{id}/reply (from desktop or mobile), Hoxi delivers
// the reply to onDecision so the workflow can resume in-place from checkpoint.
type DurableWorkflowApprovalRequest struct {
	ApprovalID  string
	SessionID   string
	Directory   string
	Runtime     string
	MessageID   string
	RunID       string
	AppID       string
	StoreID     string
	ToolName    string
	ServerName  string
	Action      string
	Domain      string
	Reason      string
	Redline     string
	Arguments   map[string]any
	WaitTimeout time.Duration
}

// DurableWorkflowApprovalDecision captures the user's answer on a durable
// workflow suspension prompt.
type DurableWorkflowApprovalDecision struct {
	ApprovalID string
	Approved   bool
	Reply      string // "once" | "always" | "reject" | "timeout" | "interrupted"
	Source     string
	Message    string
}

// NewDurableWorkflowApprovalID allocates a runner-owned durable workflow
// approval ID so callers can persist SuspensionInfo before registering the
// interactive approval waiter (eliminating reply-before-persist races).
func NewDurableWorkflowApprovalID() string {
	return runnerPermissionID + "wf_" + randomHex(10)
}

// StartDurableWorkflowApproval registers a pending permission card (with an
// optional deterministic ApprovalID so restarts can re-hydrate the exact same
// card ID) and invokes onDecision asynchronously when answered or timed out.
// Returns the assigned approvalID and a cancel function.
func (s *Service) StartDurableWorkflowApproval(
	ctx context.Context,
	req DurableWorkflowApprovalRequest,
	onDecision func(DurableWorkflowApprovalDecision),
) (string, func(), error) {
	if s == nil || s.gate == nil {
		return "", nil, errors.New("runner approval gate unavailable")
	}
	sid := strings.TrimSpace(req.SessionID)
	if sid == "" {
		return "", nil, errors.New("sessionID is required for durable workflow approval")
	}
	approvalID := strings.TrimSpace(req.ApprovalID)
	if approvalID == "" {
		approvalID = runnerPermissionID + "wf_" + randomHex(10)
	} else if !strings.HasPrefix(approvalID, runnerPermissionID) {
		approvalID = runnerPermissionID + approvalID
	}

	pretty, _ := json.MarshalIndent(req.Arguments, "", "  ")
	desc := strings.TrimSpace(req.Reason)
	if desc == "" {
		desc = "Durable workflow step requires approval: " + strings.TrimSpace(req.ToolName)
	}
	meta := map[string]any{
		"tool":        strings.TrimSpace(req.ToolName),
		"server":      strings.TrimSpace(req.ServerName),
		"workflow":    true,
		"workflowRun": strings.TrimSpace(req.RunID),
		"action":      strings.TrimSpace(req.Action),
		"args":        string(pretty),
		"description": redactApprovalText(desc, 240),
		"source":      firstNonEmptyStr(strings.TrimSpace(req.Runtime), string(RuntimeNative)),
	}
	if strings.TrimSpace(req.Directory) != "" {
		meta["cwd"] = strings.TrimSpace(req.Directory)
	}
	if strings.TrimSpace(req.AppID) != "" {
		meta["appId"] = strings.TrimSpace(req.AppID)
	}
	if strings.TrimSpace(req.StoreID) != "" {
		meta["storeId"] = strings.TrimSpace(req.StoreID)
	}
	if strings.TrimSpace(req.Domain) != "" {
		meta["domain"] = strings.TrimSpace(req.Domain)
	}
	if strings.TrimSpace(req.Redline) != "" {
		meta["redlineReason"] = strings.TrimSpace(req.Redline)
		meta["destructive"] = true
	}

	permReq := map[string]any{
		"id":         approvalID,
		"sessionID":  sid,
		"directory":  strings.TrimSpace(req.Directory),
		"permission": "tool",
		"patterns":   []string{firstNonEmptyStr(strings.TrimSpace(req.ToolName), "workflow_step")},
		"metadata":   meta,
		"always":     []string{}, // durable redline/escalation approvals are one-shot per suspended step
		"tool": map[string]any{
			"messageID": strings.TrimSpace(req.MessageID),
		},
	}

	waitLimit := req.WaitTimeout
	if waitLimit <= 0 {
		waitLimit = 30 * time.Minute
	}
	waitCtx, cancel := context.WithCancel(ctx)
	cred := hookCredential{
		runtime:   firstNonEmptyStr(strings.TrimSpace(req.Runtime), string(RuntimeNative)),
		sessionID: sid,
		messageID: strings.TrimSpace(req.MessageID),
		waitLimit: waitLimit,
	}

	go func() {
		defer cancel()
		answer := s.awaitPermissionReply(waitCtx, cred, approvalID, permReq)
		approved := answer.Reply == "once" || answer.Reply == "always"
		replyKind := answer.Reply
		if answer.Source == approvalSourceTimeout {
			replyKind = "timeout"
		} else if answer.Source == "system" && !approved {
			replyKind = "interrupted"
		}
		if onDecision != nil {
			onDecision(DurableWorkflowApprovalDecision{
				ApprovalID: approvalID,
				Approved:   approved,
				Reply:      replyKind,
				Source:     answer.Source,
				Message:    answer.Message,
			})
		}
	}()

	return approvalID, cancel, nil
}

// BroadcastEvent emits a structured SSE event for sessionID (such as browser
// handoff or durable workflow state transitions).
func (s *Service) BroadcastEvent(sessionID, eventType string, props map[string]any) {
	if s == nil || strings.TrimSpace(eventType) == "" {
		return
	}
	s.broadcast(strings.TrimSpace(sessionID), SSEEvent{
		Type:       strings.TrimSpace(eventType),
		Properties: props,
	})
}
