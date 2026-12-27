package gateway

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/orchestration"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func (c convoySessions) ResolveBaseCommit(directory string) string {
	return worktree.HeadCommit(directory)
}

func (c convoySessions) ValidateIsolatedTask(sessionID, directory string) error {
	rec, ok := c.runner.Store().Meta(sessionID)
	if !ok {
		return errors.New("convoy session not found: " + sessionID)
	}
	_, err := isolatedTaskWorktree(rec, directory)
	return err
}

// Validate and use the same session snapshot. Cleanup can switch WorktreePath
// back to the project root, which must never become a task's merge source.
func isolatedTaskWorktree(rec runner.SessionRecord, directory string) (string, error) {
	if rec.SandboxModeValue() != "worktree" {
		return "", errors.New("isolated task no longer owns its worktree")
	}
	root, err := filepath.EvalSymlinks(rec.ProjectDir)
	if err != nil || !sameCanonPath(root, directory) {
		return "", errors.New("isolated task project directory changed")
	}
	wt, err := filepath.EvalSymlinks(rec.WorktreePath)
	if err != nil || !sameCanonPath(hoxipaths.ProjectRootForWorktree(wt), root) || filepath.Base(wt) != rec.ID || !worktree.HasCommittedHead(wt) {
		return "", errors.New("invalid isolated task worktree directory")
	}
	return wt, runner.ValidateWorktreeDir(wt, root)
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
	dispatched, _, err := c.DispatchIfIdleWithID(ctx, sessionID, prompt, req)
	return dispatched, err
}

func (c convoySessions) DispatchIfIdleWithID(ctx context.Context, sessionID, prompt string, req orchestration.PlanRequest) (bool, string, error) {
	if c.runner == nil {
		return false, "", errors.New("runner is unavailable")
	}
	turn, err := c.buildParentFinalizePromptRequest(sessionID, prompt, req)
	if err != nil {
		return false, "", err
	}
	dispatched, receipt, err := c.runner.StartPromptIfIdleWithReceipt(ctx, sessionID, turn)
	if errors.Is(err, runner.ErrSessionNotFound) {
		return false, "", orchestration.ErrParentSessionNotFound
	}
	return dispatched, strings.TrimSpace(receipt.MessageID), err
}

func (c convoySessions) WaitTurnOutcome(ctx context.Context, sessionID, messageID string) (string, error) {
	if c.runner == nil {
		return "", errors.New("runner is unavailable")
	}
	out, err := c.runner.WaitTurnOutcome(ctx, sessionID, messageID)
	if errors.Is(err, runner.ErrSessionNotFound) {
		return out, orchestration.ErrParentSessionNotFound
	}
	return out, err
}

func (c convoySessions) NotifyPlanUpdated(plan orchestration.Plan) {
	if c.runner == nil {
		return
	}
	c.runner.BroadcastOrchestrationUpdated(
		plan.ID,
		plan.ParentSessionID,
		plan.Status,
		plan.FinalizeStatus,
		plan.FinalizeTurnStatus,
		plan.MergedAt,
	)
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
		rec, ok := c.runner.Store().Meta(id)
		if !ok {
			return errors.New("convoy session not found: " + id)
		}
		srcRoot := sessionProjectRoot(rec)
		srcKey := canonPathKey(srcRoot)
		dst := target.WorktreePath
		if srcKey != targetRootKey {
			if ungrantedIsolatedExtraRoots[srcKey] {
				return errors.New("cannot merge additional workspace folder into isolated worktree session without write access: " + id)
			}
			dst = authorizedExtraRoots[srcKey]
			if dst == "" {
				return errors.New("convoy session belongs to a different project: " + id)
			}
		}
		src, err := isolatedTaskWorktree(rec, srcRoot)
		if err != nil {
			return fmt.Errorf("cannot merge session %s: %w", id, err)
		}
		if rec.ID == target.ID || sameCanonPath(src, dst) {
			return errors.New("cannot merge a worktree into itself: " + id)
		}
		addSource(srcKey, dst, src)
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
