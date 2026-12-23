package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxiconfig"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/llm"
	"github.com/hoxiai/hoxi/internal/orchestration"
	"github.com/hoxiai/hoxi/internal/provider"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/worktree"
)

type convoyWorkspaceResolver interface {
	ProjectIDForDirectory(directory string) (string, bool)
	CanonicalProjectID(projectID string) (string, bool)
	ProjectRoots(projectID string) []string
}

// convoySessions backs orchestration with the runner, so convoy tasks are
// ordinary Hoxi conversations on the unified session plane.
type convoySessions struct {
	runner          *runner.Service
	providers       *provider.Service
	workspaces      convoyWorkspaceResolver
	grantedSiblings func(sessionID string) []string
}

func canonPathKey(dir string) string {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || clean == "." {
		return ""
	}
	if runtime.GOOS == "windows" {
		return strings.ToLower(clean)
	}
	return clean
}

func sameCanonPath(a, b string) bool {
	ka, kb := canonPathKey(a), canonPathKey(b)
	return ka != "" && ka == kb
}

func isIsolatedConvoySession(rec runner.SessionRecord) bool {
	return rec.SandboxModeValue() == "worktree" || hoxipaths.ProjectRootForWorktree(rec.WorktreePath) != ""
}

func (c convoySessions) isRestrictedCrossRootSession(rec runner.SessionRecord) bool {
	if strings.TrimSpace(rec.ParentID) != "" || rec.WorktreeWritesOnly || rec.HasPathScope() || rec.CommandSandbox {
		return true
	}
	return c.runner != nil && c.runner.ApprovalPolicy().Mode == runner.ApprovalModeUnattended
}

func (c convoySessions) grantedSiblingRoots(sessionID string) []string {
	if c.grantedSiblings != nil {
		return c.grantedSiblings(sessionID)
	}
	if c.runner == nil {
		return nil
	}
	return c.runner.GrantedSiblingWorkspaceRoots(sessionID)
}

func (c convoySessions) hasGrantedSiblingRoot(sessionID, targetDir string) bool {
	wantKey := canonPathKey(targetDir)
	if wantKey == "" {
		return false
	}
	for _, granted := range c.grantedSiblingRoots(sessionID) {
		if canonPathKey(granted) == wantKey {
			return true
		}
	}
	return false
}

// WorkspaceFolders returns the canonicalized folders configured on the
// workspace profile that owns planDir (verifying planDir itself belongs to that
// profile so a stale parentSessionID can never borrow another workspace).
func (c convoySessions) WorkspaceFolders(planDir, parentSessionID string) []string {
	if c.workspaces == nil {
		return nil
	}
	if c.runner != nil && c.runner.ApprovalPolicy().Mode == runner.ApprovalModeUnattended {
		return nil
	}
	canonPlan, err := hoxipaths.CanonicalProjectDir(planDir)
	if err != nil {
		return nil
	}
	cleanHome := ""
	if homeDir, hErr := os.UserHomeDir(); hErr == nil && strings.TrimSpace(homeDir) != "" {
		if ch, cErr := hoxipaths.CanonicalProjectDir(homeDir); cErr == nil {
			cleanHome = ch
		}
	}
	rootsForProject := func(projectID string) []string {
		projID := strings.TrimSpace(projectID)
		if projID == "" {
			return nil
		}
		if live, ok := c.workspaces.CanonicalProjectID(projID); ok && live != "" {
			projID = live
		}
		rawRoots := c.workspaces.ProjectRoots(projID)
		if len(rawRoots) == 0 {
			return nil
		}
		out := make([]string, 0, len(rawRoots))
		seen := make(map[string]bool, len(rawRoots))
		baseIncluded := false
		for _, raw := range rawRoots {
			canon, cErr := hoxipaths.CanonicalProjectDir(raw)
			if cErr != nil || canon == "" {
				continue
			}
			if filepath.Dir(canon) == canon {
				continue
			}
			if cleanHome != "" && sameCanonPath(canon, cleanHome) {
				continue
			}
			if sameCanonPath(canon, canonPlan) {
				baseIncluded = true
			}
			key := canonPathKey(canon)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, canon)
		}
		if !baseIncluded {
			return nil
		}
		return out
	}

	if sid := strings.TrimSpace(parentSessionID); sid != "" && c.runner != nil {
		if parent, ok := c.runner.Store().Get(sid); ok {
			if c.isRestrictedCrossRootSession(parent) {
				return nil
			}
			if roots := rootsForProject(parent.ProjectID); len(roots) > 0 {
				return roots
			}
		}
	}
	if projID, ok := c.workspaces.ProjectIDForDirectory(canonPlan); ok {
		return rootsForProject(projID)
	}
	return nil
}

func (c convoySessions) CanIsolate(directory string) bool {
	return worktree.HasCommittedHead(directory)
}

// CanIsolatePlan verifies that every targeted workspace folder can host
// isolated git worktrees and disables isolation when any convoy task explicitly
// targets a nested Git repository inside its workspace folder, because parent
// `git worktree add` does not clone or merge nested repositories.
// Isolation is driven strictly by structured task target fields (Directory and
// TargetPaths) rather than prompt prose, so documentation or read-only
// references to nested paths do not disable isolation.
func (c convoySessions) CanIsolatePlan(req orchestration.PlanRequest) bool {
	roots := req.TargetWorkspaceDirs()
	if len(roots) == 0 {
		return c.CanIsolate(req.Directory)
	}
	for _, root := range roots {
		if !c.CanIsolate(root) {
			return false
		}
	}
	return !convoyPlanTargetsNestedRepo(req)
}

func convoyPlanTargetsNestedRepo(req orchestration.PlanRequest) bool {
	planDir := strings.TrimSpace(req.Directory)
	if planDir == "" {
		return false
	}
	for _, task := range req.Tasks {
		rootDir := task.EffectiveWorkspaceDir(planDir)
		if rootDir == "" {
			continue
		}
		taskDir := task.RelativeDirectory(planDir)
		if taskDir != "" && worktree.PathBelongsToNestedGitRepo(rootDir, taskDir) {
			return true
		}
		for _, target := range task.TargetPaths {
			target = strings.TrimSpace(target)
			if target == "" {
				continue
			}
			if worktree.PathBelongsToNestedGitRepo(rootDir, target) {
				return true
			}
			// TargetPaths from normalized plans are already relative to rootDir.
			// Only combine with taskDir as a fallback for legacy/unnormalized
			// task-relative entries that do not exist under rootDir directly.
			if taskDir != "" && !filepath.IsAbs(target) {
				tdSlash := strings.Trim(filepath.ToSlash(filepath.Clean(taskDir)), "/")
				tgSlash := strings.Trim(filepath.ToSlash(filepath.Clean(target)), "/")
				if tdSlash != "" && tdSlash != "." && tgSlash != tdSlash && !strings.HasPrefix(tgSlash, tdSlash+"/") {
					if _, rootErr := os.Lstat(filepath.Join(rootDir, filepath.FromSlash(tgSlash))); os.IsNotExist(rootErr) {
						if worktree.PathBelongsToNestedGitRepo(rootDir, filepath.Join(taskDir, target)) {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

func (c convoySessions) MaxConcurrency(req orchestration.PlanRequest) int {
	provider := strings.TrimSpace(req.Provider)
	effectiveRuntime := ""
	if runner.IsValidRuntime(strings.ToLower(provider)) {
		effectiveRuntime = strings.ToLower(provider)
	} else if c.runner != nil {
		if parentID := strings.TrimSpace(req.ParentSessionID); parentID != "" {
			if parent, ok := c.runner.Store().Get(parentID); ok {
				effectiveRuntime = strings.ToLower(strings.TrimSpace(parent.Runtime))
				if !isVirtualConvoyProvider(provider) && isNonExternalCLIProvider(provider) && !isNativeOrOpenCodeRuntime(effectiveRuntime) {
					effectiveRuntime = ""
				}
				if (effectiveRuntime == "" || effectiveRuntime == string(runner.RuntimeNative)) &&
					isVirtualConvoyProvider(provider) &&
					runner.IsValidRuntime(strings.ToLower(strings.TrimSpace(parent.ProviderID))) {
					effectiveRuntime = strings.ToLower(strings.TrimSpace(parent.ProviderID))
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
	trimmed := strings.ToLower(strings.TrimSpace(rt))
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
	p := strings.ToLower(strings.TrimSpace(provider))
	return p == "" || p == string(runner.RuntimeNative) || !runner.IsValidRuntime(p)
}

func readConvoyJSONCMap(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}
	clean, err := hoxiconfig.SanitizeJSONC(raw)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", filepath.Base(path), err)
	}
	var doc map[string]any
	if err := json.Unmarshal(clean, &doc); err != nil {
		return nil, fmt.Errorf("decode %s: %w", filepath.Base(path), err)
	}
	return doc, nil
}

func (c convoySessions) loadConvoyAgentConfig(directory string) (map[string]any, map[string]llm.AgentSpec, error) {
	if c.providers != nil {
		merged, err := c.providers.LoadProjectConfigDoc(directory)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to load project config: %w", err)
		}
		_, byKey := llm.LoadAgents(directory, merged)
		return merged, byKey, nil
	}
	var merged map[string]any
	if p := strings.TrimSpace(hoxipaths.Join("models.json")); p != "" {
		base, err := readConvoyJSONCMap(p)
		if err != nil {
			return nil, nil, err
		}
		if base != nil {
			merged = base
		}
	}
	if dir := strings.TrimSpace(directory); dir != "" {
		localModels, err := readConvoyJSONCMap(filepath.Join(dir, ".hoxi", "models.json"))
		if err != nil {
			return nil, nil, err
		}
		if localModels != nil {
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

func (c convoySessions) resolveConvoyAgentSpec(directory, agentID string) (llm.AgentSpec, bool, error) {
	trimmed := strings.TrimSpace(agentID)
	if trimmed == "" {
		return llm.AgentSpec{}, false, nil
	}
	_, byKey, err := c.loadConvoyAgentConfig(directory)
	if err != nil {
		return llm.AgentSpec{}, false, err
	}
	spec, ok := byKey[strings.ToLower(trimmed)]
	return spec, ok, nil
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
	reqProvider := strings.TrimSpace(req.Provider)
	provider := reqProvider
	model := strings.TrimSpace(req.Model)
	runtime := ""
	if parentID := strings.TrimSpace(req.ParentSessionID); parentID != "" {
		if parent, ok := c.runner.Store().Get(parentID); ok {
			if parent.Runtime != "" {
				runtime = strings.ToLower(strings.TrimSpace(parent.Runtime))
			}
			if isVirtualConvoyProvider(reqProvider) {
				provider = strings.TrimSpace(parent.ProviderID)
				model = strings.TrimSpace(parent.ModelID)
			} else if model == "" && strings.EqualFold(reqProvider, strings.TrimSpace(parent.ProviderID)) {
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
	lowerProvider := strings.ToLower(provider)
	if runner.IsValidRuntime(lowerProvider) {
		effectiveRuntime = lowerProvider
	} else if !isVirtualConvoyProvider(reqProvider) && isNonExternalCLIProvider(provider) && !isNativeOrOpenCodeRuntime(effectiveRuntime) {
		// Explicit API provider overrides a parent session running on an external CLI.
		effectiveRuntime = ""
	}
	if taskAgent != "" {
		if !isNativeOrOpenCodeRuntime(effectiveRuntime) || !isNonExternalCLIProvider(provider) {
			rtLabel := effectiveRuntime
			if rtLabel == "" {
				rtLabel = provider
			}
			return "", fmt.Errorf("subagent %q delegation is only supported on Native and OpenCode runtimes (current runtime: %s)", taskAgent, rtLabel)
		}
		cfgDoc, byKey, cfgErr := c.loadConvoyAgentConfig(req.Directory)
		if cfgErr != nil {
			return "", cfgErr
		}
		spec, ok := byKey[strings.ToLower(taskAgent)]
		if !ok && strings.TrimSpace(req.PlanDirectory) != "" && !sameCanonPath(req.Directory, req.PlanDirectory) {
			if planDoc, planByKey, planErr := c.loadConvoyAgentConfig(req.PlanDirectory); planErr == nil {
				if planSpec, found := planByKey[strings.ToLower(taskAgent)]; found {
					cfgDoc, byKey, spec, ok = planDoc, planByKey, planSpec, true
				}
			}
		}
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
		if isNativeOrOpenCodeRuntime(effectiveRuntime) && isNonExternalCLIProvider(provider) && strings.TrimSpace(spec.Model) != "" {
			provider, model = applyConvoySubagentModel(provider, model, spec.Model)
		}
	} else if taskMode != "" {
		spec, ok, cfgErr := c.resolveConvoyAgentSpec(req.Directory, taskMode)
		if cfgErr != nil {
			return "", cfgErr
		}
		if ok && spec.Disable {
			return "", fmt.Errorf("agent %q is disabled", spec.Name)
		}
	}
	if runner.IsValidRuntime(strings.ToLower(provider)) {
		effectiveRuntime = strings.ToLower(provider)
	}
	reqRoot := req.Directory
	if canon, cErr := hoxipaths.CanonicalProjectDir(reqRoot); cErr == nil && canon != "" {
		reqRoot = canon
	}
	planRoot := strings.TrimSpace(req.PlanDirectory)
	if planRoot != "" {
		if canon, cErr := hoxipaths.CanonicalProjectDir(planRoot); cErr == nil && canon != "" {
			planRoot = canon
		}
	}
	if planRoot != "" && !sameCanonPath(reqRoot, planRoot) &&
		c.runner.ApprovalPolicy().Mode == runner.ApprovalModeUnattended {
		return "", fmt.Errorf("unattended mode cannot run convoy tasks in additional workspace folder %s", reqRoot)
	}
	if parentID := strings.TrimSpace(req.ParentSessionID); parentID != "" {
		if parent, ok := c.runner.Store().Get(parentID); ok {
			parentRoot := sessionProjectRoot(parent)
			if !sameCanonPath(reqRoot, parentRoot) {
				if c.isRestrictedCrossRootSession(parent) {
					return "", fmt.Errorf("restricted session cannot run convoy tasks in additional workspace folder %s", reqRoot)
				}
				if !req.Isolated && isIsolatedConvoySession(parent) && !c.hasGrantedSiblingRoot(parentID, reqRoot) {
					return "", fmt.Errorf("isolated worktree session requires workspace write access to run non-isolated tasks in %s", reqRoot)
				}
			}
		}
	}
	body := runner.CreateSessionRequest{
		Title:       req.Title,
		Directory:   req.Directory,
		ParentID:    strings.TrimSpace(req.ParentSessionID),
		Runtime:     effectiveRuntime,
		Mode:        taskMode,
		Agent:       taskAgent,
		ProviderID:  provider,
		ModelID:     model,
		SandboxMode: "local",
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

func mapConvoyTurnErr(out string, err error) (string, error) {
	if errors.Is(err, runner.ErrTurnAborted) {
		return out, fmt.Errorf("%w: %v", orchestration.ErrTaskCancelled, err)
	}
	return out, err
}

func (c convoySessions) Run(ctx context.Context, sessionID, prompt string, req orchestration.PlanRequest) (string, error) {
	return mapConvoyTurnErr(c.runner.RunPromptAndWait(ctx, sessionID, c.buildPromptRequest(sessionID, prompt, req)))
}

func (c convoySessions) Resume(ctx context.Context, sessionID, prompt string, req orchestration.PlanRequest) (string, error) {
	return mapConvoyTurnErr(c.runner.ResumeOrRunPromptAndWait(ctx, sessionID, c.buildPromptRequest(sessionID, prompt, req)))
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
				if !hasTaskAgent {
					model = strings.TrimSpace(parent.ModelID)
				}
			} else if model == "" && !hasTaskAgent && strings.EqualFold(provider, strings.TrimSpace(parent.ProviderID)) {
				model = strings.TrimSpace(parent.ModelID)
			}
		}
	}
	if mode != "" && !hasTaskAgent && isNativeOrOpenCodeRuntime(targetRuntime) && isNonExternalCLIProvider(provider) {
		if spec, ok, err := c.resolveConvoyAgentSpec(req.Directory, mode); err == nil && ok && !spec.Disable && isDelegatableConvoySubagent(spec) && strings.TrimSpace(spec.Model) != "" {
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

func (g *Gateway) initOrchestration() {
	if g == nil || g.runner == nil {
		return
	}
	options := []orchestration.Option{orchestration.WithLLM(g.providers)}
	if dir := hoxipaths.Join("orchestration"); dir != "" {
		options = append(options, orchestration.WithStore(orchestration.NewStore(dir)))
	}
	g.orchestration = orchestration.NewService(convoySessions{runner: g.runner, providers: g.providers, workspaces: g.workspaces}, options...)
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
	targetRootKey := canonPathKey(targetRoot)
	var authorizedExtraRoots map[string]string
	var ungrantedIsolatedExtraRoots map[string]bool
	restrictedTarget := c.isRestrictedCrossRootSession(target)
	isolatedTarget := isIsolatedConvoySession(target)
	if !restrictedTarget {
		var grantedKeys map[string]bool
		if isolatedTarget {
			for _, granted := range c.grantedSiblingRoots(targetSessionID) {
				if key := canonPathKey(granted); key != "" {
					if grantedKeys == nil {
						grantedKeys = make(map[string]bool)
					}
					grantedKeys[key] = true
				}
			}
		}
		for _, root := range c.WorkspaceFolders(targetRoot, targetSessionID) {
			key := canonPathKey(root)
			if key == "" || key == targetRootKey {
				continue
			}
			if isolatedTarget && !grantedKeys[key] {
				if ungrantedIsolatedExtraRoots == nil {
					ungrantedIsolatedExtraRoots = make(map[string]bool)
				}
				ungrantedIsolatedExtraRoots[key] = true
				continue
			}
			if authorizedExtraRoots == nil {
				authorizedExtraRoots = make(map[string]string)
			}
			authorizedExtraRoots[key] = root
		}
	}

	type mergeGroup struct {
		dstDir  string
		sources []string
	}
	var groupOrder []string
	groupsByKey := make(map[string]*mergeGroup)
	addSource := func(key, dstDir, srcWorktree string) {
		g := groupsByKey[key]
		if g == nil {
			g = &mergeGroup{dstDir: dstDir}
			groupsByKey[key] = g
			groupOrder = append(groupOrder, key)
		}
		g.sources = append(g.sources, srcWorktree)
	}

	for _, id := range sourceSessionIDs {
		rec, ok := c.runner.Store().Get(id)
		if !ok {
			return errors.New("convoy session not found: " + id)
		}
		srcRoot := sessionProjectRoot(rec)
		srcKey := canonPathKey(srcRoot)
		if srcKey == targetRootKey {
			addSource(srcKey, target.WorktreePath, rec.WorktreePath)
			continue
		}
		extraDst, authorized := authorizedExtraRoots[srcKey]
		if !authorized {
			if ungrantedIsolatedExtraRoots[srcKey] {
				return errors.New("cannot merge additional workspace folder into isolated worktree session without write access: " + id)
			}
			return errors.New("convoy session belongs to a different project: " + id)
		}
		addSource(srcKey, extraDst, rec.WorktreePath)
	}
	if len(groupOrder) == 0 {
		return nil
	}
	merges := make([]worktree.WorkingStateMerge, 0, len(groupOrder))
	for _, key := range groupOrder {
		g := groupsByKey[key]
		merges = append(merges, worktree.WorkingStateMerge{
			DstDir:  g.dstDir,
			SrcDirs: g.sources,
		})
	}
	return worktree.MergeWorkingStates(merges)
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
