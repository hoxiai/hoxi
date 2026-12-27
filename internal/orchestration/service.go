package orchestration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

var (
	ErrPlanNotFound          = errors.New("orchestration plan not found")
	ErrPlanActive            = errors.New("orchestration plan is still running")
	ErrPlanStopping          = errors.New("a task is still stopping; try again shortly")
	ErrPlanAlreadySucceeded  = errors.New("orchestration plan already succeeded")
	ErrPlanNotSucceeded      = errors.New("orchestration plan has not succeeded")
	ErrPlanNotIsolated       = errors.New("orchestration plan is not isolated")
	ErrTargetSessionRequired = errors.New("target session is required")
	ErrTargetSessionMismatch = errors.New("target session does not match plan parent session")
	ErrTaskCancelled         = errors.New("orchestration task cancelled")
)

const interruptedError = "interrupted by a Hoxi restart"

// Sessions runs convoy tasks as Hoxi conversations. The gateway implements it
// over the runner, so convoy sessions share the UI's session plane: they are
// stored and listed, drive the status bar, pass the runtime approval gates and
// the stall watchdog, and can be steered or stopped like any other session.
type Sessions interface {
	// CanIsolate reports whether directory can host one git worktree per task.
	CanIsolate(directory string) bool
	Create(ctx context.Context, req SessionRequest) (string, error)
	// Run sends prompt as one turn and blocks until it ends, returning the
	// final assistant text.
	Run(ctx context.Context, sessionID, prompt string, req PlanRequest) (string, error)
	// Merge folds the uncommitted changes of sources, in order, into target's
	// workspace, failing without side effects on conflict.
	Merge(targetSessionID string, sourceSessionIDs []string) error
	Abort(sessionID string)
}

// SessionRequest describes the conversation that hosts one convoy task.
type SessionRequest struct {
	Directory       string
	PlanDirectory   string
	ParentSessionID string
	Title           string
	PlanMode        string
	Mode            string
	Agent           string
	Provider        string
	Model           string
	// BaseCommit optionally pins the isolated worktree's initial commit SHA.
	BaseCommit string
	// Isolated asks for a dedicated git worktree instead of Directory itself.
	Isolated bool
}

// Service runs convoy plans: a DAG of tasks, each executed as its own Hoxi
// conversation. When the project is a git repository every task gets its own
// worktree, and a dependent task starts from its prerequisites' merged
// changes; otherwise tasks share the directory and run one at a time.
type Service struct {
	sessions Sessions
	store    *Store
	llm      llm.Client
	mu       sync.Mutex
	plans    map[string]*planRun
	closed   bool
	// sharedLocks serializes tasks of plans that share one working tree. Only
	// isolated plans get per-task worktrees; without this, two convoys started
	// on the same folder would edit the same files at the same time.
	sharedLocks sharedDirLocks
	// finalizeLocks serializes auto-merge and wrap-up dispatch per parent session.
	finalizeLocks sharedDirLocks
	bg            sync.WaitGroup
}

type planRun struct {
	plan   Plan
	cancel context.CancelFunc
	wakeCh chan struct{}
	// epoch advances on every retry or reopen. A superseded scheduler or task
	// must not write results into the new run.
	epoch int64
	// seq advances on every persisted snapshot so out-of-order writes outside
	// Service.mu cannot overwrite a newer state.
	seq uint64
	// Non-nil while admitting an append/retry. Readers see the last committed plan.
	commitDone chan struct{}
	// A wrap-up being submitted outside mu must settle before a restart
	// checkpoint can decide whether to dispatch or track it.
	dispatchDone chan struct{}
	// The merger owns this channel until it records or discards its result.
	autoMergeDone chan struct{}
	// merging guards manual and automatic worktree merges for this plan.
	merging    bool
	mergeToken uint64
}

type planSnapshot struct {
	plan Plan
	seq  uint64
}

func clonePlan(plan Plan) Plan {
	tasks := make([]TaskState, len(plan.Tasks))
	for i, task := range plan.Tasks {
		task.DependsOn = append([]string(nil), task.DependsOn...)
		task.TargetPaths = append([]string(nil), task.TargetPaths...)
		tasks[i] = task
	}
	plan.Tasks = tasks
	plan.BaseCommits = cloneBaseCommits(plan.BaseCommits)
	return plan
}

func snapshotLocked(run *planRun) planSnapshot {
	run.seq++
	return planSnapshot{plan: clonePlan(run.plan), seq: run.seq}
}

// Option configures optional Service dependencies.
type Option func(*Service)

// WithStore persists plans so history and retries survive app restarts.
func WithStore(store *Store) Option {
	return func(s *Service) { s.store = store }
}

// WithLLM enables drafting a convoy plan from a natural-language goal.
func WithLLM(client llm.Client) Option {
	return func(s *Service) { s.llm = client }
}

func NewService(sessions Sessions, options ...Option) *Service {
	s := &Service{sessions: sessions, plans: make(map[string]*planRun)}
	for _, option := range options {
		option(s)
	}
	s.restore()
	return s
}

// restore loads persisted plans. Graceful restart checkpoints remain queued for
// ResumeAfterRestart, while ungraceful crashes surface as failed tasks.
func (s *Service) restore() {
	if s.store == nil {
		return
	}
	plans, err := s.store.Load()
	if err != nil {
		return
	}
	now := time.Now().UnixMilli()
	for _, plan := range plans {
		s.plans[plan.ID] = s.restorePlan(plan, now)
	}
}

func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/hoxi/orchestration/plans", s.handlePlans)
	mux.HandleFunc("/api/hoxi/orchestration/plans/", s.handlePlan)
	mux.HandleFunc("/api/hoxi/orchestration/draft", s.HandleDraft)
	mux.HandleFunc("/api/hoxi/orchestration/normalize-scope", s.handleNormalizeScope)
}

func (s *Service) Create(request PlanRequest) (Plan, error) {
	directory, err := canonicalDirectory(request.Directory)
	if err != nil {
		return Plan{}, err
	}
	request.Directory = directory
	additionalRoots := s.allowedWorkspaceRoots(directory, request.ParentSessionID)
	request, err = normalizePlanWithScope(request, additionalRoots, s.scopeInspector())
	if err != nil {
		return Plan{}, err
	}
	if s.sessions == nil {
		return Plan{}, errors.New("convoy sessions are unavailable")
	}
	isolated := s.canIsolatePlan(request)
	request.Concurrency = s.capConcurrency(request, isolated)
	autoFinalize, autoMerge := resolveAutoFinalize(request, isolated)
	var baseCommits map[string]string
	if isolated {
		baseCommits, err = s.resolveBaseCommits(request.TargetWorkspaceDirs(), nil)
		if err != nil {
			return Plan{}, err
		}
	}
	plan := Plan{
		Isolated:        isolated,
		AutoFinalize:    autoFinalize,
		AutoMerge:       autoMerge,
		Epoch:           1,
		ID:              newPlanID(),
		ParentSessionID: request.ParentSessionID,
		Title:           request.Title,
		Directory:       directory,
		BaseCommits:     baseCommits,
		Mode:            request.Mode,
		Provider:        request.Provider,
		Model:           request.Model,
		Concurrency:     request.Concurrency,
		Status:          StatusRunning,
		CreatedAt:       time.Now().UnixMilli(),
		UpdatedAt:       time.Now().UnixMilli(),
		Tasks:           make([]TaskState, len(request.Tasks)),
	}
	for i, task := range request.Tasks {
		plan.Tasks[i] = TaskState{
			ID: task.ID, Title: task.Title, Agent: task.Agent, WorkspaceDir: task.WorkspaceDir, Directory: task.Directory, TargetPaths: append([]string(nil), task.TargetPaths...), Prompt: task.Prompt, DependsOn: task.DependsOn, Status: StatusQueued,
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &planRun{plan: plan, cancel: cancel, wakeCh: make(chan struct{}, 1), epoch: 1}
	snap := snapshotLocked(run)
	if err := s.persist(snap); err != nil {
		cancel()
		return Plan{}, fmt.Errorf("could not persist orchestration plan: %w", err)
	}
	s.mu.Lock()
	s.plans[plan.ID] = run
	evicted := s.pruneLocked(directory)
	epoch := run.epoch
	s.mu.Unlock()
	for _, id := range evicted {
		_ = s.store.Delete(id)
	}
	s.notifyPlan(snap.plan)
	s.spawn(func() { s.run(ctx, plan.ID, request, epoch) })
	snapshot, _ := s.Get(plan.ID)
	return snapshot, nil
}

func (s *Service) Get(id string) (Plan, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run := s.plans[id]
	if run == nil {
		return Plan{}, false
	}
	return clonePlan(run.plan), true
}

func (s *Service) List(directory string) []Plan {
	directory = strings.TrimSpace(directory)
	if directory != "" {
		if canon, err := canonicalDirectory(directory); err == nil {
			directory = canon
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	plans := make([]Plan, 0, len(s.plans))
	for _, run := range s.plans {
		if directory != "" && run.plan.Directory != directory {
			continue
		}
		plans = append(plans, clonePlan(run.plan))
	}
	sortPlans(plans)
	return plans
}

// ListBySession finds the plans that own sessionID as one of their task
// sessions. The UI uses it to keep the plan visible while a task's isolated
// worktree directory is the active one.
func (s *Service) ListBySession(sessionID string) []Plan {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return []Plan{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	plans := make([]Plan, 0, 1)
	for _, run := range s.plans {
		owned := run.plan.ParentSessionID == sessionID
		if !owned {
			for _, task := range run.plan.Tasks {
				if task.SessionID == sessionID {
					owned = true
					break
				}
			}
		}
		if !owned {
			continue
		}
		plans = append(plans, clonePlan(run.plan))
	}
	sortPlans(plans)
	return plans
}

func sortPlans(plans []Plan) {
	sort.Slice(plans, func(i, j int) bool {
		if plans[i].CreatedAt == plans[j].CreatedAt {
			return plans[i].ID > plans[j].ID
		}
		return plans[i].CreatedAt > plans[j].CreatedAt
	})
}

func (s *Service) Cancel(id string) (Plan, error) {
	s.lockPlanUpdates(id)
	run := s.plans[id]
	if run == nil {
		s.mu.Unlock()
		return Plan{}, ErrPlanNotFound
	}
	// Neither the worktree merge nor parent dispatch can be rolled back by
	// cancelling the scheduler. Preserve the receipt while either is in flight.
	if run.dispatchDone != nil || run.autoMergeDone != nil {
		s.mu.Unlock()
		return Plan{}, ErrPlanActive
	}
	var snap planSnapshot
	var cancel context.CancelFunc
	if !terminal(run.plan.Status) {
		run.plan.Status = StatusCancelled
		run.plan.RestartPending = false
		if run.plan.FinalizeStatus == FinalizePending {
			run.plan.FinalizeStatus = FinalizeSkipped
		}
		for i := range run.plan.Tasks {
			if run.plan.Tasks[i].Status == StatusQueued {
				run.plan.Tasks[i].Status = StatusCancelled
			}
		}
		run.plan.UpdatedAt = time.Now().UnixMilli()
		snap = snapshotLocked(run)
		cancel = run.cancel
		run.cancel = nil
	} else if run.plan.FinalizeStatus == FinalizePending {
		run.plan.FinalizeStatus = FinalizeSkipped
		run.plan.RestartPending = false
		run.plan.UpdatedAt = time.Now().UnixMilli()
		snap = snapshotLocked(run)
		cancel = run.cancel
		run.cancel = nil
	}
	plan := clonePlan(run.plan)
	// Collect live sessions before cancelling: a cancelled task marks itself
	// cancelled at once and would otherwise drop out of the abort list.
	var live []string
	for _, task := range run.plan.Tasks {
		if task.SessionID != "" && task.Status == StatusRunning {
			live = append(live, task.SessionID)
		}
	}
	s.mu.Unlock()
	if snap.plan.ID != "" {
		_ = s.persistAndNotify(snap)
	}
	if cancel != nil {
		cancel()
	}
	s.spawn(func() {
		for _, sessionID := range live {
			s.sessions.Abort(sessionID)
		}
	})
	return plan, nil
}

func checkRetryableLocked(run *planRun) error {
	if run == nil {
		return ErrPlanNotFound
	}
	if !terminal(run.plan.Status) || run.plan.finalizing() {
		return ErrPlanActive
	}
	if run.merging {
		return ErrPlanMergeInProgress
	}
	if run.plan.Status == StatusSucceeded {
		return ErrPlanAlreadySucceeded
	}
	for _, task := range run.plan.Tasks {
		if task.Status == StatusRunning {
			return ErrPlanStopping
		}
	}
	return nil
}

// Retry restarts a terminal plan's unfinished tasks. Tasks that already
// succeeded keep their sessions and results; failed, blocked and cancelled
// tasks run again with fresh sessions, in dependency order.
func (s *Service) Retry(id string) (Plan, error) {
	s.mu.Lock()
	run := s.plans[id]
	if err := checkRetryableLocked(run); err != nil {
		s.mu.Unlock()
		return Plan{}, err
	}
	probeReq := PlanRequest{
		Directory:       run.plan.Directory,
		ParentSessionID: run.plan.ParentSessionID,
		Title:           run.plan.Title,
		Mode:            run.plan.Mode,
		Model:           run.plan.Model,
		Provider:        run.plan.Provider,
		Concurrency:     run.plan.Concurrency,
		AutoFinalize:    boolPtr(run.plan.AutoFinalize),
		AutoMerge:       boolPtr(run.plan.AutoMerge),
	}
	isolated := run.plan.Isolated
	retryProbePlan := clonePlan(run.plan)
	s.mu.Unlock()

	cappedConcurrency := s.capConcurrency(probeReq, isolated)
	var retryBaseCommits map[string]string
	if isolated {
		succeededRoots := make(map[string]bool)
		allRoots := make([]string, 0, len(retryProbePlan.Tasks)+1)
		for _, task := range retryProbePlan.Tasks {
			root := taskStateWorkspaceDir(retryProbePlan.Directory, task)
			allRoots = append(allRoots, root)
			if task.Status == StatusSucceeded {
				succeededRoots[root] = true
			}
		}
		preserved := make(map[string]string)
		for root := range succeededRoots {
			if commit := retryProbePlan.baseCommitForDir(root); commit != "" {
				preserved[root] = commit
			}
		}
		var err error
		retryBaseCommits, err = s.resolveBaseCommits(allRoots, preserved)
		if err != nil {
			return Plan{}, err
		}
	}

	s.lockPlanUpdates(id)
	run = s.plans[id]
	if err := checkRetryableLocked(run); err != nil {
		s.mu.Unlock()
		return Plan{}, err
	}
	if run.epoch != retryProbePlan.Epoch {
		s.mu.Unlock()
		return Plan{}, ErrPlanActive
	}
	plan := clonePlan(run.plan)
	plan.Concurrency = cappedConcurrency
	if plan.Isolated && len(retryBaseCommits) > 0 {
		plan.BaseCommits = cloneBaseCommits(retryBaseCommits)
	}
	for i := range plan.Tasks {
		task := &plan.Tasks[i]
		if task.Status == StatusSucceeded {
			continue
		}
		task.Status = StatusQueued
		task.SessionID = ""
		task.PrerequisitesMerged = false
		task.Summary = ""
		task.Error = ""
		task.StartedAt = 0
		task.EndedAt = 0
	}
	plan.MergedAt = 0
	return s.commitPlanChangeLocked(run, plan, true)
}

func terminal(status string) bool {
	return status == StatusSucceeded || status == StatusFailed || status == StatusCancelled
}

func (s *Service) run(ctx context.Context, id string, request PlanRequest, epoch int64) {
	running := make(map[string]bool)
	// Buffer up to maxPlanTasks so dynamically appended tasks can always report
	// completion without blocking even if the scheduler exits early.
	doneCh := make(chan string, maxPlanTasks)

	type launchedTask struct {
		index int
		spec  TaskSpec
	}

	for {
		if ctx.Err() != nil {
			return
		}
		s.lockPlanUpdates(id)
		run := s.plans[id]
		if run == nil || run.epoch != epoch || run.plan.Status == StatusCancelled || ctx.Err() != nil {
			s.mu.Unlock()
			return
		}
		wakeCh := ensureWakeChLocked(run)
		ready, blockedAny := sortedReady(&run.plan)
		capacity := run.plan.Concurrency - len(running)
		if capacity < 0 {
			capacity = 0
		}
		var launch []launchedTask
		now := time.Now().UnixMilli()
		for _, index := range ready {
			if len(launch) >= capacity {
				break
			}
			task := &run.plan.Tasks[index]
			if running[task.ID] {
				continue
			}
			task.Status = StatusRunning
			task.StartedAt = now
			running[task.ID] = true
			launch = append(launch, launchedTask{index: index, spec: taskSpecFromState(*task)})
		}
		finished := len(running) == 0 && len(launch) == 0
		if finished {
			snap, shouldFinalize := s.finishLocked(id, epoch)
			s.mu.Unlock()
			if snap.plan.ID != "" {
				_ = s.persistAndNotify(snap)
			}
			if shouldFinalize {
				s.spawn(func() { s.finalizeParent(ctx, id, request, epoch) })
			} else {
				s.releaseRunCancel(id, epoch)
			}
			return
		}
		var snap planSnapshot
		if len(launch) > 0 || blockedAny {
			run.plan.UpdatedAt = now
			snap = snapshotLocked(run)
		}
		s.mu.Unlock()
		if snap.plan.ID != "" {
			_ = s.persistAndNotify(snap)
		}

		for _, item := range launch {
			item := item
			s.spawn(func() {
				defer func() {
					select {
					case doneCh <- item.spec.ID:
					case <-ctx.Done():
					}
				}()
				s.executeTask(ctx, id, item.index, item.spec, request, epoch)
			})
		}

		// Wait for any running task to finish or for a dynamically appended
		// task signal before re-evaluating ready tasks and concurrency slots.
		select {
		case finishedID := <-doneCh:
			delete(running, finishedID)
		case <-wakeCh:
		case <-ctx.Done():
			return
		}
		// Drain any additional tasks that finished concurrently so we backfill
		// all freed slots in one scheduling pass and persisted snapshot.
		for draining := true; draining; {
			select {
			case finishedID := <-doneCh:
				delete(running, finishedID)
			default:
				draining = false
			}
		}
	}
}

func (s *Service) executeTask(ctx context.Context, planID string, index int, spec TaskSpec, request PlanRequest, epoch int64) {
	taskID := spec.ID
	taskRoot := spec.EffectiveWorkspaceDir(request.Directory)
	s.mu.Lock()
	run := s.plans[planID]
	if run == nil || run.epoch != epoch {
		s.mu.Unlock()
		return
	}
	isolated := run.plan.Isolated
	baseCommit := run.plan.baseCommitForDir(taskRoot)
	existingSessionID := strings.TrimSpace(run.plan.Tasks[index].SessionID)
	alreadyMerged := run.plan.Tasks[index].PrerequisitesMerged
	sameRootDeps, crossRootDeps, prerequisites := partitionTaskPrerequisites(run.plan, index)
	s.mu.Unlock()
	if !isolated {
		// Shared-directory plans run one task per directory, not just one per
		// plan: a second convoy on the same folder must not edit files
		// concurrently with this one.
		release, ok := s.sharedLocks.acquire(ctx, taskRoot)
		if !ok {
			s.completeTask(planID, epoch, taskID, existingSessionID, "", ctx.Err())
			return
		}
		defer release()
	}

	taskReq := request
	taskReq.Directory = taskRoot
	taskAgent := strings.TrimSpace(spec.Agent)
	if taskAgent != "" {
		taskReq.Mode = taskAgent
	}
	sessionID := existingSessionID
	isResume := sessionID != ""
	if !isResume {
		sessionLabel := taskID
		if cleanTitle := strings.TrimSpace(spec.Title); cleanTitle != "" {
			sessionLabel = clip(cleanTitle, 64)
		}
		createdID, err := s.sessions.Create(ctx, SessionRequest{
			Directory:       taskRoot,
			PlanDirectory:   request.Directory,
			ParentSessionID: taskReq.ParentSessionID,
			Title:           fmt.Sprintf("Convoy · %s · %s", planID, sessionLabel),
			PlanMode:        request.Mode,
			Mode:            taskReq.Mode,
			Agent:           taskAgent,
			Provider:        taskReq.Provider,
			Model:           taskReq.Model,
			BaseCommit:      baseCommit,
			Isolated:        isolated,
		})
		if err != nil {
			s.completeTask(planID, epoch, taskID, "", "", err)
			return
		}
		sessionID = createdID
		s.lockPlanUpdates(planID)
		var snap planSnapshot
		if run := s.plans[planID]; run != nil && run.epoch == epoch {
			run.plan.Tasks[index].SessionID = sessionID
			run.plan.UpdatedAt = time.Now().UnixMilli()
			snap = snapshotLocked(run)
		} else {
			s.mu.Unlock()
			// A retry superseded this task while its session was starting.
			s.sessions.Abort(sessionID)
			return
		}
		s.mu.Unlock()
		_ = s.persistAndNotify(snap)
	}
	if ctx.Err() != nil {
		s.completeTask(planID, epoch, taskID, sessionID, "", ctx.Err())
		return
	}
	if isolated && isResume {
		if validator, ok := s.sessions.(IsolatedTaskValidator); ok {
			if err := validator.ValidateIsolatedTask(sessionID, taskRoot); err != nil {
				s.completeTask(planID, epoch, taskID, sessionID, "", err)
				return
			}
		}
	}
	if isolated && len(prerequisites) > 0 && !alreadyMerged {
		if err := s.sessions.Merge(sessionID, prerequisites); err != nil {
			// Cleanup switches the session back to local mode. Never do it while
			// a restart checkpoint can still resume this task as isolated.
			saved := s.completeTask(planID, epoch, taskID, sessionID, "", fmt.Errorf("could not combine prerequisite changes: %w", err))
			if saved && !isResume {
				s.cleanupCleanTaskWorktree(sessionID)
			}
			return
		}
		s.lockPlanUpdates(planID)
		var mergedSnap planSnapshot
		if run := s.plans[planID]; run != nil && run.epoch == epoch {
			run.plan.Tasks[index].PrerequisitesMerged = true
			run.plan.UpdatedAt = time.Now().UnixMilli()
			mergedSnap = snapshotLocked(run)
		}
		s.mu.Unlock()
		if mergedSnap.plan.ID != "" {
			_ = s.persistAndNotify(mergedSnap)
		}
	}
	parentBrief := ""
	if !isResume {
		parentBrief = s.parentContextBrief(request.ParentSessionID)
	}
	summary, err := s.resumeOrRunSession(ctx, sessionID, convoyPromptForTaskWithContext(request.Directory, spec, sameRootDeps, crossRootDeps, isolated, parentBrief), taskReq, isResume)
	s.completeTask(planID, epoch, taskID, sessionID, clip(summary, 2000), err)
}

func (s *Service) completeTask(planID string, epoch int64, taskID, sessionID, summary string, err error) bool {
	s.lockPlanUpdates(planID)
	run := s.plans[planID]
	if run == nil || run.epoch != epoch {
		s.mu.Unlock()
		return false
	}
	for i := range run.plan.Tasks {
		task := &run.plan.Tasks[i]
		if task.ID != taskID {
			continue
		}
		if sessionID != "" {
			task.SessionID = sessionID
		}
		task.EndedAt = time.Now().UnixMilli()
		task.Summary = summary
		switch {
		case run.plan.Status == StatusCancelled || errors.Is(err, context.Canceled) || errors.Is(err, ErrTaskCancelled):
			task.Status = StatusCancelled
			task.Error = "cancelled"
		case err != nil:
			task.Status = StatusFailed
			task.Error = err.Error()
		default:
			task.Status = StatusSucceeded
		}
		break
	}
	run.plan.UpdatedAt = time.Now().UnixMilli()
	snap := snapshotLocked(run)
	s.mu.Unlock()
	return s.persistAndNotify(snap) == nil
}

func (s *Service) finishLocked(planID string, epoch int64) (planSnapshot, bool) {
	run := s.plans[planID]
	if run == nil || run.epoch != epoch {
		return planSnapshot{}, false
	}
	status := StatusSucceeded
	var hasFailed, hasCancelled, hasSucceeded bool
	for _, task := range run.plan.Tasks {
		switch task.Status {
		case StatusSucceeded:
			hasSucceeded = true
		case StatusFailed, StatusBlocked:
			hasFailed = true
		case StatusCancelled:
			hasCancelled = true
		case StatusRunning, StatusQueued:
			if run.plan.Status == StatusCancelled {
				hasCancelled = true
			}
		}
	}
	switch {
	case run.plan.Status == StatusCancelled:
		status = StatusCancelled
	case hasFailed:
		status = StatusFailed
	case hasCancelled && !hasSucceeded:
		status = StatusCancelled
	case hasCancelled:
		status = StatusFailed
	}
	run.plan.Status = status
	shouldFinalize := false
	if status == StatusCancelled {
		if run.plan.FinalizeStatus == FinalizePending {
			run.plan.FinalizeStatus = FinalizeSkipped
		}
	} else if s.canAutoFinalizeLocked(run, epoch) {
		run.plan.FinalizeStatus = FinalizePending
		run.plan.FinalizeMessageID = ""
		run.plan.FinalizeTurnStatus = FinalizeTurnNone
		run.plan.FinalizeTurnError = ""
		run.plan.FinalizeCompletedAt = 0
		run.plan.FinalizeError = ""
		run.plan.MergeError = ""
		shouldFinalize = true
	}
	run.plan.UpdatedAt = time.Now().UnixMilli()
	return snapshotLocked(run), shouldFinalize
}

func (s *Service) persist(snap planSnapshot) error {
	if s.store == nil || snap.plan.ID == "" {
		return nil
	}
	return s.store.SaveSeq(snap.plan, snap.seq)
}
