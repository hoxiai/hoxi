package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxiconfig"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/llm"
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

// CanIsolatePlan disables parent-repo worktree isolation when any convoy task
// targets a nested Git repository inside req.Directory, because parent
// `git worktree add` does not clone or merge nested repositories.
func (c convoySessions) CanIsolatePlan(req orchestration.PlanRequest) bool {
	if !c.CanIsolate(req.Directory) {
		return false
	}
	nested := worktree.NestedGitRepoPaths(req.Directory)
	if len(nested) == 0 {
		return true
	}
	return !convoyPlanTargetsNestedRepo(req, nested)
}

func convoyPlanTargetsNestedRepo(req orchestration.PlanRequest, nested []string) bool {
	if len(nested) == 0 {
		return false
	}
	baseDirs := make([]string, 0, 2)
	if raw := strings.TrimSpace(req.Directory); raw != "" {
		cleanSlash := strings.TrimRight(filepath.ToSlash(filepath.Clean(raw)), "/")
		if cleanSlash != "" {
			baseDirs = append(baseDirs, cleanSlash)
		}
		if resolved, err := filepath.EvalSymlinks(raw); err == nil {
			resSlash := strings.TrimRight(filepath.ToSlash(filepath.Clean(resolved)), "/")
			if resSlash != "" && resSlash != cleanSlash {
				baseDirs = append(baseDirs, resSlash)
			}
		}
	}
	texts := make([]string, 0, 1+len(req.Tasks)*2)
	if t := strings.TrimSpace(req.Title); t != "" {
		texts = append(texts, t)
	}
	for _, task := range req.Tasks {
		if t := strings.TrimSpace(task.Title); t != "" {
			texts = append(texts, t)
		}
		if p := strings.TrimSpace(task.Prompt); p != "" {
			texts = append(texts, p)
		}
	}
	for _, rawText := range texts {
		norm := strings.ReplaceAll(rawText, "\\", "/")
		for _, rel := range nested {
			if textReferencesNestedRepo(norm, baseDirs, rel) {
				return true
			}
		}
	}
	return false
}

func textReferencesNestedRepo(normText string, baseDirs []string, rel string) bool {
	rel = strings.Trim(strings.TrimSpace(rel), "/")
	if rel == "" {
		return false
	}
	for _, base := range baseDirs {
		if containsBoundedPathRef(normText, base+"/"+rel, true) {
			return true
		}
	}
	if containsBoundedPathRef(normText, "./"+rel, false) {
		return true
	}
	if strings.Contains(rel, "/") {
		return containsBoundedPathRef(normText, rel, false)
	}
	return containsBoundedPathPrefix(normText, rel+"/")
}

func isPathTokenChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func containsBoundedPathRef(text, needle string, allowLeadingSlash bool) bool {
	for offset := 0; offset < len(text); {
		idx := strings.Index(text[offset:], needle)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(needle)
		leftOK := start == 0 || (!isPathTokenChar(text[start-1]) && (allowLeadingSlash || text[start-1] != '/'))
		rightOK := end == len(text) || !isPathTokenChar(text[end])
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
	return false
}

func containsBoundedPathPrefix(text, prefix string) bool {
	for offset := 0; offset < len(text); {
		idx := strings.Index(text[offset:], prefix)
		if idx < 0 {
			return false
		}
		start := offset + idx
		if start == 0 || (!isPathTokenChar(text[start-1]) && text[start-1] != '/') {
			return true
		}
		offset = start + 1
	}
	return false
}

func (c convoySessions) MaxConcurrency(req orchestration.PlanRequest) int {
	provider := strings.TrimSpace(req.Provider)
	effectiveRuntime := ""
	if runner.IsValidRuntime(provider) {
		effectiveRuntime = provider
	} else if c.runner != nil {
		if parentID := strings.TrimSpace(req.ParentSessionID); parentID != "" {
			if parent, ok := c.runner.Store().Get(parentID); ok {
				effectiveRuntime = strings.TrimSpace(parent.Runtime)
				if (effectiveRuntime == "" || effectiveRuntime == string(runner.RuntimeNative)) &&
					isVirtualConvoyProvider(provider) &&
					runner.IsValidRuntime(strings.TrimSpace(parent.ProviderID)) {
					effectiveRuntime = strings.TrimSpace(parent.ProviderID)
				}
			}
		}
	}
	if orchestration.IsSubscriptionCLIRuntime(effectiveRuntime) {
		return orchestration.MaxLocalCLIConcurrency
	}
	return 0
}

func isVirtualConvoyProvider(provider string) bool {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "", "auto", "hoxi-auto", "hoxi-orchestrator":
		return true
	default:
		return false
	}
}

func isNativeOrOpenCodeRuntime(rt string) bool {
	trimmed := strings.TrimSpace(rt)
	return trimmed == "" || trimmed == string(runner.RuntimeNative) || trimmed == string(runner.RuntimeOpenCode)
}

func isDelegatableConvoySubagent(spec llm.AgentSpec) bool {
	if strings.EqualFold(strings.TrimSpace(spec.Mode), "primary") {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(spec.Name)) {
	case "", "build", "plan", "ask", "debug", "compaction", "title", "summary":
		return false
	default:
		return true
	}
}

func isNonExternalCLIProvider(provider string) bool {
	p := strings.TrimSpace(provider)
	return p == "" || p == string(runner.RuntimeNative) || !runner.IsValidRuntime(p)
}

func readConvoyJSONMap(path string) map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	return doc
}

func loadConvoyAgentConfig(directory string) (map[string]any, map[string]llm.AgentSpec, error) {
	var merged map[string]any
	if p := strings.TrimSpace(hoxipaths.Join("models.json")); p != "" {
		if base := readConvoyJSONMap(p); base != nil {
			merged = base
		}
	}
	if dir := strings.TrimSpace(directory); dir != "" {
		if localModels := readConvoyJSONMap(filepath.Join(dir, ".hoxi", "models.json")); localModels != nil {
			if merged == nil {
				merged = localModels
			} else {
				merged = hoxiconfig.Overlay(merged, localModels)
			}
		}
	}
	projCfg, err := hoxiconfig.Load(directory)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load project hoxi.json: %w", err)
	}
	if projCfg != nil {
		if merged == nil {
			merged = projCfg
		} else {
			merged = hoxiconfig.Overlay(merged, projCfg)
		}
	}
	_, byKey := llm.LoadAgents(directory, merged)
	return merged, byKey, nil
}

func resolveConvoyAgentSpec(directory, agentID string) (llm.AgentSpec, bool) {
	trimmed := strings.TrimSpace(agentID)
	if trimmed == "" {
		return llm.AgentSpec{}, false
	}
	_, byKey, err := loadConvoyAgentConfig(directory)
	if err != nil {
		return llm.AgentSpec{}, false
	}
	spec, ok := byKey[strings.ToLower(trimmed)]
	return spec, ok
}

func applyConvoySubagentModel(provider, model, specModel string) (string, string) {
	p, m := llm.SplitModelRef(specModel)
	if m == "" {
		return provider, model
	}
	if p != "" {
		return p, m
	}
	if provider != "" && !runner.IsValidRuntime(provider) && !isVirtualConvoyProvider(provider) {
		return provider, m
	}
	return provider, model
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
	taskAgent := strings.TrimLeft(strings.TrimSpace(req.Agent), "@")
	taskMode := strings.TrimSpace(req.Mode)
	planMode := strings.TrimSpace(req.PlanMode)
	if planMode == "" {
		if taskAgent == "" && taskMode != "" {
			planMode = taskMode
		} else {
			planMode = "build"
		}
	}
	effectiveRuntime := runtime
	if runner.IsValidRuntime(provider) {
		effectiveRuntime = provider
	}
	if taskAgent != "" {
		if !isNativeOrOpenCodeRuntime(effectiveRuntime) || !isNonExternalCLIProvider(provider) {
			rtLabel := effectiveRuntime
			if rtLabel == "" {
				rtLabel = provider
			}
			return "", fmt.Errorf("subagent %q delegation is only supported on Native and OpenCode runtimes (current runtime: %s)", taskAgent, rtLabel)
		}
		cfgDoc, byKey, cfgErr := loadConvoyAgentConfig(req.Directory)
		if cfgErr != nil {
			return "", cfgErr
		}
		spec, ok := byKey[strings.ToLower(taskAgent)]
		if !ok || spec.Disable {
			return "", fmt.Errorf("subagent %q is not available or disabled", taskAgent)
		}
		if !isDelegatableConvoySubagent(spec) {
			return "", fmt.Errorf("agent %q is a primary/system mode and cannot be delegated as a convoy subagent", spec.Name)
		}
		if llm.EvalTaskPolicyDecision(planMode, spec.Name, byKey, cfgDoc) == "deny" {
			return "", fmt.Errorf("subagent %q is denied by task delegation policy in %q mode", spec.Name, planMode)
		}
		if strings.EqualFold(planMode, "plan") && !spec.ReadOnly {
			return "", fmt.Errorf("cannot delegate writable subagent %q inside a read-only plan convoy", spec.Name)
		}
		taskAgent = spec.Name
		if taskMode == "" {
			taskMode = spec.Name
		}
		if isNativeOrOpenCodeRuntime(runtime) && isNonExternalCLIProvider(provider) && strings.TrimSpace(spec.Model) != "" {
			provider, model = applyConvoySubagentModel(provider, model, spec.Model)
		}
	} else if taskMode != "" {
		if spec, ok := resolveConvoyAgentSpec(req.Directory, taskMode); ok && spec.Disable {
			return "", fmt.Errorf("agent %q is disabled", spec.Name)
		}
	}
	body := runner.CreateSessionRequest{
		Title:       req.Title,
		Directory:   req.Directory,
		ParentID:    strings.TrimSpace(req.ParentSessionID),
		Runtime:     runtime,
		Mode:        taskMode,
		Agent:       taskAgent,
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
	return c.runner.RunPromptAndWait(ctx, sessionID, c.buildPromptRequest(sessionID, prompt, req))
}

func (c convoySessions) Resume(ctx context.Context, sessionID, prompt string, req orchestration.PlanRequest) (string, error) {
	return c.runner.ResumeOrRunPromptAndWait(ctx, sessionID, c.buildPromptRequest(sessionID, prompt, req))
}

func (c convoySessions) buildPromptRequest(sessionID, prompt string, req orchestration.PlanRequest) runner.PromptRequest {
	mode := strings.TrimSpace(req.Mode)
	provider := strings.TrimSpace(req.Provider)
	model := strings.TrimSpace(req.Model)
	targetRuntime := ""
	hasTaskAgent := false
	if sid := strings.TrimSpace(sessionID); sid != "" {
		if taskRec, ok := c.runner.Store().Get(sid); ok {
			if rt := strings.TrimSpace(taskRec.Runtime); rt != "" {
				targetRuntime = rt
			}
			if ag := strings.TrimSpace(taskRec.Agent); ag != "" {
				mode = ag
				hasTaskAgent = true
			}
			if hasTaskAgent && !isVirtualConvoyProvider(taskRec.ProviderID) && strings.TrimSpace(taskRec.ModelID) != "" {
				provider = strings.TrimSpace(taskRec.ProviderID)
				model = strings.TrimSpace(taskRec.ModelID)
			}
		}
	}
	turn := runner.PromptRequest{Text: prompt, Agent: mode}
	if strings.TrimSpace(req.ParentSessionID) != "" {
		if parent, ok := c.runner.Store().Get(strings.TrimSpace(req.ParentSessionID)); ok {
			if targetRuntime == "" {
				targetRuntime = parent.Runtime
			}
			if isVirtualConvoyProvider(provider) {
				provider = strings.TrimSpace(parent.ProviderID)
			}
			if model == "" || (isVirtualConvoyProvider(req.Provider) && !hasTaskAgent) {
				model = strings.TrimSpace(parent.ModelID)
			}
		}
	}
	if mode != "" && !hasTaskAgent && isNativeOrOpenCodeRuntime(targetRuntime) && isNonExternalCLIProvider(provider) {
		if spec, ok := resolveConvoyAgentSpec(req.Directory, mode); ok && !spec.Disable && isDelegatableConvoySubagent(spec) && strings.TrimSpace(spec.Model) != "" {
			provider, model = applyConvoySubagentModel(provider, model, spec.Model)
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
