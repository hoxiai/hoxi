package orchestration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	maxPlanTasks       = 20
	maxPlanPromptBytes = 120000
)

var (
	// ErrPlanCannotAppend reports that a plan has already settled or been
	// cancelled/merged and can no longer accept dynamically appended tasks.
	ErrPlanCannotAppend = errors.New("orchestration plan is no longer active and cannot accept new tasks")
	// ErrPlanIsolationIncompatible reports that appended tasks cannot run safely
	// under the existing plan's worktree isolation mode (for example, targeting a
	// nested Git repository inside an isolated plan).
	ErrPlanIsolationIncompatible = errors.New("appended tasks are incompatible with the active plan's isolation mode")
)

// ParentContextProvider is an optional extension implemented by session
// backends to supply a concise, read-only summary of the parent conversation's
// recent goals, active checklist, and edited files so background subtasks
// inherit live context without duplicating full transcripts.
type ParentContextProvider interface {
	ParentContextBrief(parentSessionID string) string
}

// AppendTasksRequest adds one or more tasks to an active (running or
// pending-finalization) orchestration plan without interrupting existing tasks.
type AppendTasksRequest struct {
	Tasks       []TaskSpec `json:"tasks"`
	Concurrency int        `json:"concurrency,omitempty"`
}

func ensureWakeChLocked(run *planRun) chan struct{} {
	if run.wakeCh == nil {
		run.wakeCh = make(chan struct{}, 1)
	}
	return run.wakeCh
}

func signalWakeCh(ch chan struct{}) {
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func taskSpecFromState(task TaskState) TaskSpec {
	return TaskSpec{
		ID:           strings.TrimSpace(task.ID),
		Title:        task.Title,
		Agent:        task.Agent,
		WorkspaceDir: task.WorkspaceDir,
		Directory:    task.Directory,
		TargetPaths:  append([]string(nil), task.TargetPaths...),
		Prompt:       task.Prompt,
		DependsOn:    append([]string(nil), task.DependsOn...),
	}
}

func planRequestFromPlan(plan Plan) PlanRequest {
	tasks := make([]TaskSpec, 0, len(plan.Tasks))
	for _, task := range plan.Tasks {
		tasks = append(tasks, taskSpecFromState(task))
	}
	return PlanRequest{
		Directory:       plan.Directory,
		ParentSessionID: plan.ParentSessionID,
		Title:           plan.Title,
		Mode:            plan.Mode,
		Model:           plan.Model,
		Provider:        plan.Provider,
		Concurrency:     plan.Concurrency,
		AutoFinalize:    boolPtr(plan.AutoFinalize),
		AutoMerge:       boolPtr(plan.AutoMerge),
		Tasks:           tasks,
	}
}

func nextAutoSubtaskID(seen map[string]bool) string {
	for n := len(seen) + 1; ; n++ {
		cand := fmt.Sprintf("subtask-%d", n)
		if !seen[cand] {
			return cand
		}
	}
}

func (s *Service) parentContextBrief(parentSessionID string) string {
	sid := strings.TrimSpace(parentSessionID)
	if s == nil || s.sessions == nil || sid == "" {
		return ""
	}
	provider, ok := s.sessions.(ParentContextProvider)
	if !ok {
		return ""
	}
	return strings.TrimSpace(provider.ParentContextBrief(sid))
}

// AppendTasks dynamically appends tasks to a running plan (or one waiting in
// FinalizePending prior to merge/wrap-up) without interrupting in-flight tasks
// or the parent conversation.
func (s *Service) AppendTasks(id string, req AppendTasksRequest) (Plan, error) {
	if s == nil || s.sessions == nil {
		return Plan{}, errors.New("convoy sessions are unavailable")
	}
	if len(req.Tasks) == 0 {
		return Plan{}, errors.New("at least one task is required")
	}
	if len(req.Tasks) > maxPlanTasks {
		return Plan{}, fmt.Errorf("a plan supports at most %d tasks", maxPlanTasks)
	}

	s.mu.Lock()
	run := s.plans[id]
	if run == nil {
		s.mu.Unlock()
		return Plan{}, ErrPlanNotFound
	}
	if err := checkAppendableLocked(run); err != nil {
		s.mu.Unlock()
		return Plan{}, err
	}
	planDir := run.plan.Directory
	parentID := run.plan.ParentSessionID
	planIsolated := run.plan.Isolated
	existingBaseCommits := cloneBaseCommits(run.plan.BaseCommits)
	probeReq := planRequestFromPlan(run.plan)
	if req.Concurrency > probeReq.Concurrency {
		probeReq.Concurrency = req.Concurrency
	}
	s.mu.Unlock()

	additionalRoots := s.allowedWorkspaceRoots(planDir, parentID)
	inspector := s.scopeInspector()
	normalized := make([]TaskSpec, len(req.Tasks))
	var scopeIssues []ScopeIssue
	var firstScopeErr error
	for i, raw := range req.Tasks {
		task := TaskSpec{
			ID:          strings.TrimSpace(raw.ID),
			Title:       normalizeTaskTitle(raw.Title),
			Agent:       strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw.Agent), "@")),
			Directory:   raw.Directory,
			TargetPaths: append([]string(nil), raw.TargetPaths...),
			Prompt:      strings.TrimSpace(raw.Prompt),
			DependsOn:   append([]string(nil), raw.DependsOn...),
		}
		if task.ID != "" && !validID(task.ID) {
			return Plan{}, fmt.Errorf("task id %q may only contain letters, digits, dash and underscore", task.ID)
		}
		if task.Agent != "" && (!validID(task.Agent) || len(task.Agent) > 64) {
			return Plan{}, fmt.Errorf("task %q has invalid agent %q", task.ID, task.Agent)
		}
		if task.Prompt == "" {
			return Plan{}, fmt.Errorf("task %d requires a prompt", i+1)
		}
		if len(task.Prompt) > 20000 {
			return Plan{}, fmt.Errorf("task %d prompt is too long", i+1)
		}
		labelID := task.ID
		if labelID == "" {
			labelID = fmt.Sprintf("task-%d", i+1)
		}
		wsDir, normDir, normTargets, issue, err := resolveTaskScopeDetailed(
			planDir,
			parentID,
			additionalRoots,
			inspector,
			labelID,
			task.Directory,
			task.TargetPaths,
		)
		if err != nil {
			if issue != nil {
				scopeIssues = append(scopeIssues, *issue)
				if firstScopeErr == nil {
					firstScopeErr = err
				}
			} else {
				return Plan{}, err
			}
		} else {
			task.WorkspaceDir = wsDir
			task.Directory = normDir
			task.TargetPaths = normTargets
		}
		normalized[i] = task
	}
	if len(scopeIssues) > 0 {
		return Plan{}, buildScopeError(scopeIssues, firstScopeErr)
	}

	var appendBaseCommits map[string]string
	if planIsolated {
		isoProbe := probeReq
		isoProbe.Tasks = normalized
		if !s.canIsolatePlan(isoProbe) {
			return Plan{}, ErrPlanIsolationIncompatible
		}
		var err error
		appendBaseCommits, err = s.resolveBaseCommits(isoProbe.TargetWorkspaceDirs(), existingBaseCommits)
		if err != nil {
			return Plan{}, err
		}
	}
	cappedConcurrency := s.capConcurrency(probeReq, planIsolated)

	s.lockPlanUpdates(id)
	run = s.plans[id]
	if run == nil {
		s.mu.Unlock()
		return Plan{}, ErrPlanNotFound
	}
	if err := checkAppendableLocked(run); err != nil {
		s.mu.Unlock()
		return Plan{}, err
	}
	if len(run.plan.Tasks)+len(normalized) > maxPlanTasks {
		s.mu.Unlock()
		return Plan{}, fmt.Errorf("a plan supports at most %d tasks", maxPlanTasks)
	}

	seen := make(map[string]bool, len(run.plan.Tasks)+len(normalized))
	totalPromptBytes := 0
	combinedSpecs := make([]TaskSpec, 0, len(run.plan.Tasks)+len(normalized))
	for _, existing := range run.plan.Tasks {
		seen[existing.ID] = true
		totalPromptBytes += len(existing.Prompt)
		combinedSpecs = append(combinedSpecs, taskSpecFromState(existing))
	}
	finalNew := make([]TaskSpec, len(normalized))
	for i, task := range normalized {
		if task.ID == "" {
			task.ID = nextAutoSubtaskID(seen)
		}
		if seen[task.ID] {
			s.mu.Unlock()
			return Plan{}, fmt.Errorf("duplicate task id %q", task.ID)
		}
		seen[task.ID] = true
		totalPromptBytes += len(task.Prompt)
		finalNew[i] = task
		combinedSpecs = append(combinedSpecs, task)
	}
	if totalPromptBytes > maxPlanPromptBytes {
		s.mu.Unlock()
		return Plan{}, errors.New("plan prompts exceed the total size limit")
	}
	for i := range finalNew {
		task := &finalNew[i]
		for j, dep := range task.DependsOn {
			dep = strings.TrimSpace(dep)
			task.DependsOn[j] = dep
			if dep == task.ID {
				s.mu.Unlock()
				return Plan{}, fmt.Errorf("task %q cannot depend on itself", task.ID)
			}
			if !seen[dep] {
				s.mu.Unlock()
				return Plan{}, fmt.Errorf("task %q depends on unknown task %q", task.ID, dep)
			}
		}
		combinedSpecs[len(run.plan.Tasks)+i].DependsOn = task.DependsOn
	}
	if err := validateAcyclic(combinedSpecs); err != nil {
		s.mu.Unlock()
		return Plan{}, err
	}

	plan := clonePlan(run.plan)
	if plan.Isolated && len(appendBaseCommits) > 0 {
		for root, commit := range appendBaseCommits {
			if existingBaseCommit(plan.BaseCommits, root) == "" {
				if plan.BaseCommits == nil {
					plan.BaseCommits = make(map[string]string)
				}
				plan.BaseCommits[root] = commit
			}
		}
	}
	for _, task := range finalNew {
		plan.Tasks = append(plan.Tasks, TaskState{
			ID:           task.ID,
			Title:        task.Title,
			Agent:        task.Agent,
			WorkspaceDir: task.WorkspaceDir,
			Directory:    task.Directory,
			TargetPaths:  append([]string(nil), task.TargetPaths...),
			Prompt:       task.Prompt,
			DependsOn:    append([]string(nil), task.DependsOn...),
			Status:       StatusQueued,
		})
	}
	if req.Concurrency > plan.Concurrency && cappedConcurrency > plan.Concurrency {
		plan.Concurrency = cappedConcurrency
	}
	return s.commitPlanChangeLocked(run, plan, terminal(plan.Status))
}

// commitPlanChangeLocked takes ownership of a detached candidate and releases
// Service.mu on every return. No worker can observe a task before it is durable,
// and a failed save never rolls back another writer's task/cancellation state.
func (s *Service) commitPlanChangeLocked(run *planRun, plan Plan, reopen bool) (Plan, error) {
	if s.closed || run.plan.RestartPending || run.dispatchDone != nil {
		s.mu.Unlock()
		return Plan{}, ErrPlanStopping
	}
	if reopen {
		plan.Status = StatusRunning
		plan.Error = ""
		plan.FinalizeStatus = FinalizeNone
		plan.FinalizeMessageID = ""
		plan.FinalizeTurnStatus = FinalizeTurnNone
		plan.FinalizeTurnError = ""
		plan.FinalizeCompletedAt = 0
		plan.FinalizeError = ""
		plan.FinalizedAt = 0
		plan.MergeError = ""
		plan.Epoch = run.epoch + 1
	}
	plan.UpdatedAt = time.Now().UnixMilli()
	run.commitDone = make(chan struct{})
	run.seq++
	snap := planSnapshot{plan: plan, seq: run.seq}
	s.bg.Add(1)
	defer s.bg.Done()
	s.mu.Unlock()

	err := s.persist(snap)
	s.mu.Lock()
	close(run.commitDone)
	run.commitDone = nil
	if err != nil {
		s.mu.Unlock()
		return Plan{}, fmt.Errorf("could not persist orchestration plan: %w", err)
	}
	// An already admitted save can finish during Close. Publish what is on
	// disk, but don't create a new scheduler after shutdown has cancelled it.
	run.plan = clonePlan(plan)
	run.epoch = plan.Epoch
	if s.closed {
		s.mu.Unlock()
		return plan, nil
	}
	if reopen {
		prevCancel := run.cancel
		ctx, cancel := context.WithCancel(context.Background())
		run.cancel = cancel
		run.wakeCh = make(chan struct{}, 1)
		s.mu.Unlock()
		if prevCancel != nil {
			prevCancel()
		}
		request := planRequestFromPlan(plan)
		s.notifyPlan(clonePlan(plan))
		s.spawn(func() { s.run(ctx, plan.ID, request, plan.Epoch) })
	} else {
		wakeCh := ensureWakeChLocked(run)
		s.mu.Unlock()
		s.notifyPlan(clonePlan(plan))
		signalWakeCh(wakeCh)
	}
	return plan, nil
}

func checkAppendableLocked(run *planRun) error {
	if run.merging {
		return ErrPlanMergeInProgress
	}
	if run.plan.MergedAt > 0 || run.plan.Status == StatusCancelled {
		return ErrPlanCannotAppend
	}
	if !terminal(run.plan.Status) {
		return nil
	}
	if run.plan.FinalizeStatus == FinalizePending {
		for _, task := range run.plan.Tasks {
			if task.Status == StatusRunning {
				return ErrPlanStopping
			}
		}
		return nil
	}
	return ErrPlanCannotAppend
}
