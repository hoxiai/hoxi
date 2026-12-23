package gateway

import (
	"context"
	"errors"
	"strings"

	"github.com/hoxiai/hoxi/internal/delegation"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/workspace"
	"github.com/hoxiai/hoxi/internal/worktree"
)

type delegationWorkspaceLookup interface {
	LookupProject(projectID, directory string) (workspace.ProjectSummary, bool)
}

type delegationBackend struct {
	runner     *runner.Service
	workspaces delegationWorkspaceLookup
}

func (b delegationBackend) ResolveWorkspace(projectID, directory string) (delegation.WorkspaceInfo, bool) {
	if b.workspaces == nil {
		return delegation.WorkspaceInfo{}, false
	}
	summary, ok := b.workspaces.LookupProject(projectID, directory)
	if !ok {
		return delegation.WorkspaceInfo{}, false
	}
	return delegation.WorkspaceInfo{
		ID:         summary.ID,
		Name:       summary.Name,
		Color:      summary.Color,
		PrimaryDir: summary.PrimaryDir,
		Surface:    summary.Surface,
		Hidden:     summary.Hidden,
		Archived:   summary.Archived,
	}, true
}

func (b delegationBackend) InspectSession(sessionID string) delegation.SessionSnapshot {
	if b.runner == nil || b.runner.Store() == nil {
		return delegation.SessionSnapshot{}
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return delegation.SessionSnapshot{}
	}
	rec, ok := b.runner.Store().Meta(sid)
	if !ok {
		return delegation.SessionSnapshot{}
	}
	busy := b.runner.IsSessionBusy(sid)
	restricted := strings.TrimSpace(rec.ParentID) != "" ||
		rec.Subagent ||
		len(rec.DeniedTools) > 0 ||
		rec.WorktreeWritesOnly ||
		rec.HasPathScope() ||
		rec.CommandSandbox
	snap := delegation.SessionSnapshot{
		Exists:        true,
		ID:            rec.ID,
		ProjectID:     strings.TrimSpace(rec.ProjectID),
		ParentID:      strings.TrimSpace(rec.ParentID),
		Directory:     sessionProjectRoot(rec),
		Title:         strings.TrimSpace(rec.Title),
		Runtime:       strings.TrimSpace(rec.Runtime),
		ProviderID:    strings.TrimSpace(rec.ProviderID),
		ModelID:       strings.TrimSpace(rec.ModelID),
		Surface:       strings.TrimSpace(rec.Surface),
		Busy:          busy,
		AwaitingReply: rec.AwaitingReply,
		Archived:      rec.ArchivedAt > 0,
		Restricted:    restricted,
	}
	if !busy {
		if reply, err := b.runner.LastTurnOutcome(sid); err == nil {
			snap.LastReply = reply
		} else if errors.Is(err, runner.ErrTurnAborted) {
			snap.LastReply = reply
			snap.LastError = "target session was stopped before completion"
		} else if !errors.Is(err, runner.ErrSessionNotFound) {
			snap.LastReply = reply
			snap.LastError = err.Error()
		}
	}
	return snap
}

func (b delegationBackend) IsUnattendedMode() bool {
	return b.runner != nil && b.runner.ApprovalPolicy().Mode == runner.ApprovalModeUnattended
}

func (b delegationBackend) CanIsolate(directory string) bool {
	return worktree.HasCommittedHead(directory)
}

func (b delegationBackend) CreateTargetSession(ctx context.Context, spec delegation.TargetSessionSpec) (delegation.SessionSnapshot, error) {
	if b.runner == nil {
		return delegation.SessionSnapshot{}, errors.New("runner is unavailable")
	}
	req := runner.CreateSessionRequest{
		Title:       spec.Title,
		Directory:   spec.Directory,
		Surface:     "code",
		Runtime:     spec.Runtime,
		ProviderID:  spec.ProviderID,
		ModelID:     spec.ModelID,
		Mode:        spec.Mode,
		SandboxMode: spec.SandboxMode,
	}
	info, _, err := b.runner.CreateConversation(ctx, req, spec.Directory)
	if err != nil {
		return delegation.SessionSnapshot{}, err
	}
	return delegation.SessionSnapshot{
		Exists:     true,
		ID:         info.ID,
		ProjectID:  strings.TrimSpace(info.ProjectID),
		Directory:  spec.Directory,
		Title:      strings.TrimSpace(info.Title),
		Runtime:    strings.TrimSpace(info.Runtime),
		ProviderID: strings.TrimSpace(info.ProviderID),
		ModelID:    strings.TrimSpace(info.ModelID),
		Surface:    strings.TrimSpace(info.Surface),
	}, nil
}

func (b delegationBackend) StartTargetPrompt(ctx context.Context, sessionID, prompt, mode, providerID, modelID string) error {
	if b.runner == nil {
		return errors.New("runner is unavailable")
	}
	sid := strings.TrimSpace(sessionID)
	rt := ""
	if rec, ok := b.runner.Store().Meta(sid); ok {
		rt = strings.TrimSpace(rec.Runtime)
		if providerID == "" {
			providerID = strings.TrimSpace(rec.ProviderID)
		}
		if modelID == "" {
			modelID = strings.TrimSpace(rec.ModelID)
		}
	}
	turn := runner.PromptRequest{
		Text:    prompt,
		Agent:   strings.TrimSpace(mode),
		Runtime: rt,
	}
	if turn.Agent == "" {
		turn.Agent = "build"
	}
	if !isVirtualConvoyProvider(providerID) && strings.TrimSpace(modelID) != "" {
		turn.Model = &runner.PromptModel{ProviderID: strings.TrimSpace(providerID), ModelID: strings.TrimSpace(modelID)}
	}
	started, err := b.runner.StartPromptIfIdle(context.WithoutCancel(ctx), sid, turn)
	if err != nil {
		return err
	}
	if !started {
		return errors.New("target session is busy")
	}
	return nil
}

func (b delegationBackend) NotifyDelegationUpdated(d delegation.Delegation) {
	if b.runner == nil {
		return
	}
	b.runner.BroadcastDelegationUpdated(d.ID, d.SourceSessionID, d.TargetSessionID, d.Status)
}

func (b delegationBackend) NotifyDelegationDeleted(id, sourceSessionID, targetSessionID string) {
	if b.runner == nil {
		return
	}
	b.runner.BroadcastDelegationDeleted(id, sourceSessionID, targetSessionID)
}

func (g *Gateway) initDelegation() {
	if g == nil || g.runner == nil {
		return
	}
	var opts []delegation.Option
	if dir := hoxipaths.Join("delegations"); dir != "" {
		opts = append(opts, delegation.WithStore(delegation.NewStore(dir)))
	}
	g.delegation = delegation.NewService(delegationBackend{
		runner:     g.runner,
		workspaces: g.workspaces,
	}, opts...)
	g.runner.SetSessionLifecycleObserver(func(sessionID, _ string) {
		if g.delegation != nil {
			g.delegation.OnSessionEvent(sessionID)
		}
	})
}

func (g *Gateway) registerDelegationRoutes() {
	if g != nil && g.delegation != nil {
		g.delegation.RegisterRoutes(g.mux)
	}
}
