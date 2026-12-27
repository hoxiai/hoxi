package orchestration

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

type TaskSpec struct {
	ID           string   `json:"id"`
	Title        string   `json:"title,omitempty"`
	Agent        string   `json:"agent,omitempty"`
	WorkspaceDir string   `json:"workspaceDir,omitempty"`
	Directory    string   `json:"directory,omitempty"`
	TargetPaths  []string `json:"targetPaths,omitempty"`
	Prompt       string   `json:"prompt"`
	DependsOn    []string `json:"dependsOn,omitempty"`
}

type PlanRequest struct {
	Directory       string     `json:"directory"`
	ParentSessionID string     `json:"parentSessionID,omitempty"`
	Title           string     `json:"title,omitempty"`
	Mode            string     `json:"mode,omitempty"`
	Model           string     `json:"model,omitempty"`
	Provider        string     `json:"providerID,omitempty"`
	ProviderAlias   string     `json:"provider,omitempty"`
	Concurrency     int        `json:"concurrency"`
	AutoFinalize    *bool      `json:"autoFinalize,omitempty"`
	AutoMerge       *bool      `json:"autoMerge,omitempty"`
	Tasks           []TaskSpec `json:"tasks"`
}

type TaskState struct {
	ID                  string   `json:"id"`
	Title               string   `json:"title,omitempty"`
	Agent               string   `json:"agent,omitempty"`
	WorkspaceDir        string   `json:"workspaceDir,omitempty"`
	Directory           string   `json:"directory,omitempty"`
	TargetPaths         []string `json:"targetPaths,omitempty"`
	Prompt              string   `json:"prompt"`
	DependsOn           []string `json:"dependsOn,omitempty"`
	Status              string   `json:"status"`
	SessionID           string   `json:"sessionID,omitempty"`
	PrerequisitesMerged bool     `json:"prerequisitesMerged,omitempty"`
	Summary             string   `json:"summary,omitempty"`
	Error               string   `json:"error,omitempty"`
	StartedAt           int64    `json:"startedAt,omitempty"`
	EndedAt             int64    `json:"endedAt,omitempty"`
}

type Plan struct {
	ID                  string            `json:"id"`
	ParentSessionID     string            `json:"parentSessionID,omitempty"`
	Title               string            `json:"title"`
	Directory           string            `json:"directory"`
	BaseCommits         map[string]string `json:"baseCommits,omitempty"`
	Mode                string            `json:"mode,omitempty"`
	Provider            string            `json:"provider,omitempty"`
	Model               string            `json:"model,omitempty"`
	Concurrency         int               `json:"concurrency"`
	Isolated            bool              `json:"isolated"` // every task runs in its own git worktree
	AutoFinalize        bool              `json:"autoFinalize,omitempty"`
	AutoMerge           bool              `json:"autoMerge,omitempty"`
	Epoch               int64             `json:"epoch,omitempty"`
	Status              string            `json:"status"`
	FinalizeStatus      string            `json:"finalizeStatus,omitempty"`
	FinalizeMessageID   string            `json:"finalizeMessageID,omitempty"`
	FinalizeTurnStatus  string            `json:"finalizeTurnStatus,omitempty"`
	FinalizeTurnError   string            `json:"finalizeTurnError,omitempty"`
	FinalizeCompletedAt int64             `json:"finalizeCompletedAt,omitempty"`
	FinalizedEpoch      int64             `json:"finalizedEpoch,omitempty"`
	FinalizedAt         int64             `json:"finalizedAt,omitempty"`
	FinalizeError       string            `json:"finalizeError,omitempty"`
	MergeError          string            `json:"mergeError,omitempty"`
	RestartPending      bool              `json:"restartPending,omitempty"`
	RestartRecoveries   int               `json:"restartRecoveries,omitempty"`
	Tasks               []TaskState       `json:"tasks"`
	CreatedAt           int64             `json:"createdAt"`
	UpdatedAt           int64             `json:"updatedAt"`
	MergedAt            int64             `json:"mergedAt,omitempty"`
	Error               string            `json:"error,omitempty"`
}

const (
	StatusQueued    = "queued"
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusBlocked   = "blocked"
	StatusCancelled = "cancelled"
)

const (
	FinalizeNone       = ""
	FinalizePending    = "pending"
	FinalizeDispatched = "dispatched"
	FinalizeSkipped    = "skipped"
	FinalizeFailed     = "failed"
)

const (
	FinalizeTurnNone      = ""
	FinalizeTurnRunning   = "running"
	FinalizeTurnCompleted = "completed"
	FinalizeTurnFailed    = "failed"
)

const (
	// MaxLocalCLIConcurrency caps parallel convoy tasks for consumer
	// subscription CLI runtimes (Antigravity, Claude Code, Codex, Gemini CLI,
	// Qoder, CodeBuddy) to avoid burst traffic that can trigger vendor rate
	// limits or automated anti-abuse flags.
	MaxLocalCLIConcurrency = 2
)

// ConcurrencyLimiter is optionally implemented by Sessions to cap convoy
// concurrency using resolved session state (such as a parent session's runtime).
type ConcurrencyLimiter interface {
	MaxConcurrency(req PlanRequest) int
}

// PlanIsolator is optionally implemented by Sessions to decide git worktree
// isolation with access to the full PlanRequest (for example, serializing in
// the shared directory when tasks target nested Git repositories that parent
// `git worktree add` does not isolate).
type PlanIsolator interface {
	CanIsolatePlan(req PlanRequest) bool
}

// BaseCommitResolver is optionally implemented by Sessions to capture each
// repository root's current HEAD commit SHA when an isolated convoy plan starts
// so all subtask worktrees in that repository share a single base commit.
type BaseCommitResolver interface {
	ResolveBaseCommit(directory string) string
}

func cloneBaseCommits(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func (s *Service) resolveBaseCommits(dirs []string, existing map[string]string) (map[string]string, error) {
	out := cloneBaseCommits(existing)
	if s == nil || s.sessions == nil {
		return out, nil
	}
	resolver, ok := s.sessions.(BaseCommitResolver)
	if !ok {
		return out, nil
	}
	for _, dir := range dirs {
		clean := strings.TrimSpace(dir)
		if clean == "" {
			continue
		}
		if existingBaseCommit(out, clean) != "" {
			continue
		}
		commit := strings.TrimSpace(resolver.ResolveBaseCommit(clean))
		if commit == "" {
			return nil, fmt.Errorf("cannot pin base commit for isolated workspace %q", clean)
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[clean] = commit
	}
	return out, nil
}

func existingBaseCommit(baseCommits map[string]string, dir string) string {
	if len(baseCommits) == 0 {
		return ""
	}
	if direct := strings.TrimSpace(baseCommits[dir]); direct != "" {
		return direct
	}
	for k, v := range baseCommits {
		if sameWorkspaceRoot(k, dir) && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (p Plan) baseCommitForDir(dir string) string {
	return existingBaseCommit(p.BaseCommits, dir)
}

func (s *Service) canIsolatePlan(req PlanRequest) bool {
	if s == nil || s.sessions == nil {
		return false
	}
	if isolator, ok := s.sessions.(PlanIsolator); ok {
		return isolator.CanIsolatePlan(req)
	}
	for _, root := range req.TargetWorkspaceDirs() {
		if !s.sessions.CanIsolate(root) {
			return false
		}
	}
	return true
}

// IsSubscriptionCLIRuntime reports whether runtimeOrProvider identifies a local
// consumer-subscription agent CLI runtime whose convoy parallelism should be
// conservatively bounded.
func IsSubscriptionCLIRuntime(runtimeOrProvider string) bool {
	switch strings.ToLower(strings.TrimSpace(runtimeOrProvider)) {
	case agentcli.RuntimeAntigravity,
		agentcli.RuntimeGeminiCLI,
		agentcli.RuntimeClaudeCode,
		agentcli.RuntimeCodex,
		agentcli.RuntimeCodeBuddy,
		agentcli.RuntimeQoder:
		return true
	default:
		return false
	}
}

func (s *Service) capConcurrency(req PlanRequest, isolated bool) int {
	if !isolated {
		// Without per-task worktrees, parallel agents would edit the same files.
		return 1
	}
	limit := req.Concurrency
	if limit <= 0 {
		limit = 3
	}
	if limit > 8 {
		limit = 8
	}
	if IsSubscriptionCLIRuntime(req.Provider) && limit > MaxLocalCLIConcurrency {
		limit = MaxLocalCLIConcurrency
	}
	if s != nil && s.sessions != nil {
		if limiter, ok := s.sessions.(ConcurrencyLimiter); ok {
			if maxN := limiter.MaxConcurrency(req); maxN > 0 && limit > maxN {
				limit = maxN
			}
		}
	}
	return limit
}

func boolPtr(v bool) *bool { return &v }

func resolveAutoFinalize(req PlanRequest, isolated bool) (autoFinalize, autoMerge bool) {
	if strings.TrimSpace(req.ParentSessionID) == "" {
		return false, false
	}
	autoFinalize = req.AutoFinalize == nil || *req.AutoFinalize
	if !autoFinalize {
		return false, false
	}
	autoMerge = isolated && (req.AutoMerge == nil || *req.AutoMerge)
	return autoFinalize, autoMerge
}

func normalizePlan(req PlanRequest) (PlanRequest, error) {
	return normalizePlanWithScope(req, nil, nil)
}

func normalizePlanWithRoots(req PlanRequest, additionalRoots []string) (PlanRequest, error) {
	return normalizePlanWithScope(req, additionalRoots, nil)
}

func normalizePlanWithScope(req PlanRequest, additionalRoots []string, inspector WorkspaceScopeInspector) (PlanRequest, error) {
	req.ParentSessionID = strings.TrimSpace(req.ParentSessionID)
	req.Title = strings.TrimSpace(req.Title)
	req.Provider = strings.TrimSpace(req.Provider)
	if req.Provider == "" {
		req.Provider = strings.TrimSpace(req.ProviderAlias)
	}
	req.ProviderAlias = ""
	req.Model = strings.TrimSpace(req.Model)
	if req.Concurrency <= 0 {
		req.Concurrency = 3
	}
	if req.Concurrency > 8 {
		req.Concurrency = 8
	}
	if IsSubscriptionCLIRuntime(req.Provider) && req.Concurrency > MaxLocalCLIConcurrency {
		req.Concurrency = MaxLocalCLIConcurrency
	}
	if req.Mode == "" {
		req.Mode = "build"
	}
	if len(req.Tasks) == 0 {
		return req, errors.New("at least one task is required")
	}
	if len(req.Tasks) > 20 {
		return req, errors.New("a plan supports at most 20 tasks")
	}
	seen := make(map[string]bool, len(req.Tasks))
	prompts := 0
	var scopeIssues []ScopeIssue
	var firstScopeErr error
	for i := range req.Tasks {
		task := &req.Tasks[i]
		task.ID = strings.TrimSpace(task.ID)
		task.Title = normalizeTaskTitle(task.Title)
		task.Agent = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(task.Agent), "@"))
		task.Prompt = strings.TrimSpace(task.Prompt)
		// Never trust caller-supplied WorkspaceDir; always derive it from validated
		// planDir + server-authorized additional workspace roots.
		task.WorkspaceDir = ""
		if task.ID == "" {
			return req, fmt.Errorf("task %d requires an id", i+1)
		}
		if !validID(task.ID) {
			return req, fmt.Errorf("task id %q may only contain letters, digits, dash and underscore", task.ID)
		}
		if task.Agent != "" && (!validID(task.Agent) || len(task.Agent) > 64) {
			return req, fmt.Errorf("task %q has invalid agent %q", task.ID, task.Agent)
		}
		if seen[task.ID] {
			return req, fmt.Errorf("duplicate task id %q", task.ID)
		}
		if task.Prompt == "" {
			return req, fmt.Errorf("task %q requires a prompt", task.ID)
		}
		if len(task.Prompt) > 20000 {
			return req, fmt.Errorf("task %q prompt is too long", task.ID)
		}
		wsDir, normDir, normTargets, issue, err := resolveTaskScopeDetailed(
			req.Directory,
			req.ParentSessionID,
			additionalRoots,
			inspector,
			task.ID,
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
				return req, err
			}
		} else {
			task.WorkspaceDir = wsDir
			task.Directory = normDir
			task.TargetPaths = normTargets
		}
		prompts += len(task.Prompt)
		seen[task.ID] = true
	}
	if len(scopeIssues) > 0 {
		return req, buildScopeError(scopeIssues, firstScopeErr)
	}
	if prompts > 120000 {
		return req, errors.New("plan prompts exceed the total size limit")
	}
	for i := range req.Tasks {
		task := &req.Tasks[i]
		for j, dep := range task.DependsOn {
			dep = strings.TrimSpace(dep)
			task.DependsOn[j] = dep
			if dep == task.ID {
				return req, fmt.Errorf("task %q cannot depend on itself", task.ID)
			}
			if !seen[dep] {
				return req, fmt.Errorf("task %q depends on unknown task %q", task.ID, dep)
			}
		}
	}
	if err := validateAcyclic(req.Tasks); err != nil {
		return req, err
	}
	if req.Title == "" {
		req.Title = "Convoy " + time.Now().Format("2006-01-02 15:04")
	}
	return req, nil
}

func normalizeTaskScopePath(planDir, raw string) (string, error) {
	return hoxipaths.NormalizeRelScopePath(planDir, raw)
}

func validID(value string) bool {
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return value != ""
}

func validateAcyclic(tasks []TaskSpec) error {
	indegree := make(map[string]int, len(tasks))
	edges := make(map[string][]string, len(tasks))
	for _, task := range tasks {
		indegree[task.ID] = len(task.DependsOn)
		for _, dep := range task.DependsOn {
			edges[dep] = append(edges[dep], task.ID)
		}
	}
	queue := make([]string, 0, len(tasks))
	for id, degree := range indegree {
		if degree == 0 {
			queue = append(queue, id)
		}
	}
	visited := 0
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		visited++
		for _, next := range edges[id] {
			indegree[next]--
			if indegree[next] == 0 {
				queue = append(queue, next)
			}
		}
	}
	if visited != len(tasks) {
		return errors.New("task dependencies contain a cycle")
	}
	return nil
}

// sortedReady marks queued tasks whose dependencies can no longer succeed as
// blocked (propagating transitively across multi-hop dependencies), and returns
// the indices of queued tasks ready to run along with whether any task newly
// became blocked.
func sortedReady(plan *Plan) (ready []int, blockedAny bool) {
	statusByID := make(map[string]string, len(plan.Tasks))
	for _, task := range plan.Tasks {
		statusByID[task.ID] = task.Status
	}
	for {
		changed := false
		for i := range plan.Tasks {
			task := &plan.Tasks[i]
			if task.Status != StatusQueued {
				continue
			}
			for _, dep := range task.DependsOn {
				status := statusByID[dep]
				if status == StatusFailed || status == StatusBlocked || status == StatusCancelled {
					task.Status = StatusBlocked
					statusByID[task.ID] = StatusBlocked
					blockedAny = true
					changed = true
					break
				}
			}
		}
		if !changed {
			break
		}
	}
	for i := range plan.Tasks {
		task := &plan.Tasks[i]
		if task.Status != StatusQueued {
			continue
		}
		ok := true
		for _, dep := range task.DependsOn {
			if statusByID[dep] != StatusSucceeded {
				ok = false
				break
			}
		}
		if ok {
			ready = append(ready, i)
		}
	}
	sort.Ints(ready)
	return ready, blockedAny
}

// leafSessionIDs returns the session IDs of per-repository leaf tasks (DAG
// sinks within each workspace root), preserving plan task order. Each sink
// already includes merged changes from its transitive same-root prerequisites.
func leafSessionIDs(plan Plan) []string {
	return leafSessionIDsPerRoot(plan, nil)
}

func convoyPrompt(spec TaskSpec, isolated bool) string {
	return convoyPromptForTask("", spec, spec.DependsOn, nil, isolated)
}

func convoyPromptForTask(planDir string, spec TaskSpec, sameRootDeps, crossRootDeps []string, isolated bool) string {
	return convoyPromptForTaskWithContext(planDir, spec, sameRootDeps, crossRootDeps, isolated, "")
}

func convoyPromptForTaskWithContext(planDir string, spec TaskSpec, sameRootDeps, crossRootDeps []string, isolated bool, parentContext string) string {
	var b strings.Builder
	b.WriteString("Hoxi convoy task `")
	b.WriteString(spec.ID)
	b.WriteString("`.\n")
	if strings.TrimSpace(spec.Agent) != "" {
		b.WriteString("Delegated role: @")
		b.WriteString(strings.TrimSpace(spec.Agent))
		b.WriteString(". Do not invoke `plan_consent`; complete the delegated task directly and end with a concise hand-off report.\n")
	}
	if len(sameRootDeps) > 0 {
		b.WriteString("Completed prerequisites: ")
		b.WriteString(strings.Join(sameRootDeps, ", "))
		b.WriteString(". Their changes are already in this workspace.\n")
	}
	if len(crossRootDeps) > 0 {
		b.WriteString("Completed cross-repository prerequisites: ")
		b.WriteString(strings.Join(crossRootDeps, ", "))
		b.WriteString(". Their changes live in their respective workspace repositories.\n")
	}
	if wsDir := strings.TrimSpace(spec.WorkspaceDir); wsDir != "" {
		if isolated {
			b.WriteString("Target repository: `")
			b.WriteString(wsDir)
			b.WriteString("` (running in an isolated Git worktree; apply all edits relative to your current working directory, not the base checkout path).\n")
		} else {
			b.WriteString("Target repository: `")
			b.WriteString(wsDir)
			b.WriteString("`.\n")
		}
	}
	if relDir := strings.TrimSpace(spec.RelativeDirectory(planDir)); relDir != "" {
		b.WriteString("Target directory: `")
		b.WriteString(relDir)
		b.WriteString("`.\n")
	}
	if len(spec.TargetPaths) > 0 {
		b.WriteString("Target paths: ")
		b.WriteString(strings.Join(spec.TargetPaths, ", "))
		b.WriteString(".\n")
	}
	b.WriteString("Work only within the workspace, report the files you changed, and end with a short hand-off summary.\n")
	if isolated {
		b.WriteString("Do not commit: leave your changes uncommitted so dependent tasks can build on them.\n")
	}
	if brief := strings.TrimSpace(parentContext); brief != "" {
		b.WriteString("\n<parent_session_context>\n")
		b.WriteString(brief)
		b.WriteString("\n</parent_session_context>\n")
	}
	b.WriteString("\n")
	b.WriteString(spec.Prompt)
	return b.String()
}

func canonicalDirectory(directory string) (string, error) {
	if strings.TrimSpace(directory) == "" {
		return "", errors.New("directory is required")
	}
	dir, err := hoxipaths.CanonicalProjectDir(directory)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", errors.New("directory does not exist")
		}
		return "", err
	}
	return dir, nil
}

func newPlanID() string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return "plan_" + strconv.FormatInt(time.Now().UnixMilli(), 36) + "_" + hex.EncodeToString(buf[:])
}

func normalizeTaskTitle(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	return clip(strings.Join(strings.Fields(trimmed), " "), 160)
}

func clip(value string, max int) string {
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max]) + "…"
}
