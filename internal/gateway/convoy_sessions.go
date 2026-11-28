package gateway

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/orchestration"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/worktree"
)

// convoySessions backs orchestration with the runner, so convoy tasks are
// ordinary Hoxi conversations on the unified session plane.
type convoySessions struct {
	runner *runner.Service
}

func (c convoySessions) CanIsolate(directory string) bool {
	return worktree.HasCommittedHead(directory)
}

func isVirtualConvoyProvider(provider string) bool {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "", "auto", "hoxi-auto", "hoxi-orchestrator":
		return true
	default:
		return false
	}
}

func (c convoySessions) Create(ctx context.Context, req orchestration.SessionRequest) (string, error) {
	if c.runner == nil {
		return "", errors.New("runner is unavailable")
	}
	provider := strings.TrimSpace(req.Provider)
	model := strings.TrimSpace(req.Model)
	runtime := ""
	if parentID := strings.TrimSpace(req.ParentSessionID); parentID != "" {
		if parent, ok := c.runner.Store().Get(parentID); ok {
			if parent.Runtime != "" {
				runtime = parent.Runtime
			}
			if isVirtualConvoyProvider(provider) {
				provider = strings.TrimSpace(parent.ProviderID)
			}
			if model == "" || isVirtualConvoyProvider(req.Provider) {
				model = strings.TrimSpace(parent.ModelID)
			}
		}
	}
	if isVirtualConvoyProvider(provider) {
		provider = ""
		model = ""
	}
	body := runner.CreateSessionRequest{
		Title:       req.Title,
		Directory:   req.Directory,
		ParentID:    strings.TrimSpace(req.ParentSessionID),
		Runtime:     runtime,
		Mode:        req.Mode,
		ProviderID:  provider,
		ModelID:     model,
		SandboxMode: "local",
	}
	if runner.IsValidRuntime(provider) {
		// Native runtimes are addressed by their runtime ID as the provider.
		body.Runtime = provider
	}
	if req.Isolated {
		body.SandboxMode = "worktree"
	}
	info, _, err := c.runner.CreateConversation(ctx, body, req.Directory)
	if err != nil {
		return "", err
	}
	return info.ID, nil
}

func (c convoySessions) Run(ctx context.Context, sessionID, prompt string, req orchestration.PlanRequest) (string, error) {
	return c.runner.RunPromptAndWait(ctx, sessionID, c.buildPromptRequest(prompt, req))
}

func (c convoySessions) Resume(ctx context.Context, sessionID, prompt string, req orchestration.PlanRequest) (string, error) {
	return c.runner.ResumeOrRunPromptAndWait(ctx, sessionID, c.buildPromptRequest(prompt, req))
}

func (c convoySessions) buildPromptRequest(prompt string, req orchestration.PlanRequest) runner.PromptRequest {
	turn := runner.PromptRequest{Text: prompt, Agent: strings.TrimSpace(req.Mode)}
	provider := strings.TrimSpace(req.Provider)
	model := strings.TrimSpace(req.Model)
	if (isVirtualConvoyProvider(provider) || model == "") && strings.TrimSpace(req.ParentSessionID) != "" {
		if parent, ok := c.runner.Store().Get(strings.TrimSpace(req.ParentSessionID)); ok {
			if isVirtualConvoyProvider(provider) {
				provider = strings.TrimSpace(parent.ProviderID)
			}
			if model == "" || isVirtualConvoyProvider(req.Provider) {
				model = strings.TrimSpace(parent.ModelID)
			}
		}
	}
	if !isVirtualConvoyProvider(provider) && model != "" {
		turn.Model = &runner.PromptModel{ProviderID: provider, ModelID: model}
	}
	return turn
}

func (c convoySessions) buildParentFinalizePromptRequest(parentSessionID, prompt string, req orchestration.PlanRequest) (runner.PromptRequest, error) {
	parent, ok := c.runner.Store().Get(strings.TrimSpace(parentSessionID))
	if !ok {
		return runner.PromptRequest{}, orchestration.ErrParentSessionNotFound
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = strings.TrimSpace(parent.Mode)
	}
	if mode == "" {
		mode = "build"
	}
	turn := runner.PromptRequest{
		Text:    prompt,
		Agent:   mode,
		Runtime: strings.TrimSpace(parent.Runtime),
	}
	provider := strings.TrimSpace(parent.ProviderID)
	model := strings.TrimSpace(parent.ModelID)
	if isVirtualConvoyProvider(provider) || model == "" {
		planProvider := strings.TrimSpace(req.Provider)
		planModel := strings.TrimSpace(req.Model)
		canUsePlanModel := parent.Runtime == "" ||
			parent.Runtime == string(runner.RuntimeNative) ||
			parent.Runtime == string(runner.RuntimeOpenCode) ||
			planProvider == parent.Runtime
		if canUsePlanModel && !isVirtualConvoyProvider(planProvider) && planModel != "" {
			provider = planProvider
			model = planModel
		}
	}
	if !isVirtualConvoyProvider(provider) && model != "" {
		turn.Model = &runner.PromptModel{ProviderID: provider, ModelID: model}
	}
	return turn, nil
}

func (c convoySessions) WaitIdle(ctx context.Context, sessionID string) error {
	if c.runner == nil {
		return errors.New("runner is unavailable")
	}
	err := c.runner.WaitSessionIdle(ctx, sessionID)
	if errors.Is(err, runner.ErrSessionNotFound) {
		return orchestration.ErrParentSessionNotFound
	}
	return err
}

func (c convoySessions) IsBusy(sessionID string) bool {
	if c.runner == nil {
		return false
	}
	return c.runner.IsSessionBusy(sessionID)
}

func (c convoySessions) DispatchIfIdle(ctx context.Context, sessionID, prompt string, req orchestration.PlanRequest) (bool, error) {
	if c.runner == nil {
		return false, errors.New("runner is unavailable")
	}
	turn, err := c.buildParentFinalizePromptRequest(sessionID, prompt, req)
	if err != nil {
		return false, err
	}
	dispatched, err := c.runner.StartPromptIfIdle(ctx, sessionID, turn)
	if errors.Is(err, runner.ErrSessionNotFound) {
		return false, orchestration.ErrParentSessionNotFound
	}
	return dispatched, err
}

func (c convoySessions) NotifyPlanUpdated(plan orchestration.Plan) {
	if c.runner == nil {
		return
	}
	c.runner.BroadcastOrchestrationUpdated(plan.ID, plan.ParentSessionID, plan.Status, plan.FinalizeStatus, plan.MergedAt)
}

func sessionProjectRoot(rec runner.SessionRecord) string {
	var raw string
	if root := hoxipaths.ProjectRootForWorktree(rec.WorktreePath); root != "" {
		raw = filepath.Clean(root)
	} else if dir := strings.TrimSpace(rec.ProjectDir); dir != "" {
		raw = filepath.Clean(dir)
	} else {
		raw = filepath.Clean(strings.TrimSpace(rec.WorktreePath))
	}
	if raw == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(raw); err == nil {
		return filepath.Clean(resolved)
	}
	return raw
}

func (c convoySessions) Merge(targetSessionID string, sourceSessionIDs []string) error {
	target, ok := c.runner.Store().Get(targetSessionID)
	if !ok {
		return errors.New("convoy session not found: " + targetSessionID)
	}
	targetRoot := sessionProjectRoot(target)
	sources := make([]string, 0, len(sourceSessionIDs))
	for _, id := range sourceSessionIDs {
		rec, ok := c.runner.Store().Get(id)
		if !ok {
			return errors.New("convoy session not found: " + id)
		}
		if sessionProjectRoot(rec) != targetRoot {
			return errors.New("convoy session belongs to a different project: " + id)
		}
		sources = append(sources, rec.WorktreePath)
	}
	return worktree.MergeWorkingState(target.WorktreePath, sources...)
}

func (c convoySessions) CleanupWorktrees(sessionIDs []string) error {
	if c.runner == nil {
		return nil
	}
	var errs []error
	for _, id := range sessionIDs {
		if err := c.runner.CleanupSessionWorktree(id); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (c convoySessions) Abort(sessionID string) {
	c.runner.AbortSession(sessionID)
}
