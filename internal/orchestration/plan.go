package orchestration

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

type TaskSpec struct {
	ID          string   `json:"id"`
	Title       string   `json:"title,omitempty"`
	Agent       string   `json:"agent,omitempty"`
	Directory   string   `json:"directory,omitempty"`
	TargetPaths []string `json:"targetPaths,omitempty"`
	Prompt      string   `json:"prompt"`
	DependsOn   []string `json:"dependsOn,omitempty"`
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
	ID                string      `json:"id"`
	ParentSessionID   string      `json:"parentSessionID,omitempty"`
	Title             string      `json:"title"`
	Directory         string      `json:"directory"`
	Mode              string      `json:"mode,omitempty"`
	Provider          string      `json:"provider,omitempty"`
	Model             string      `json:"model,omitempty"`
	Concurrency       int         `json:"concurrency"`
	Isolated          bool        `json:"isolated"` // every task runs in its own git worktree
	AutoFinalize      bool        `json:"autoFinalize,omitempty"`
	AutoMerge         bool        `json:"autoMerge,omitempty"`
	Epoch             int64       `json:"epoch,omitempty"`
	Status            string      `json:"status"`
	FinalizeStatus    string      `json:"finalizeStatus,omitempty"`
	FinalizedEpoch    int64       `json:"finalizedEpoch,omitempty"`
	FinalizedAt       int64       `json:"finalizedAt,omitempty"`
	FinalizeError     string      `json:"finalizeError,omitempty"`
	MergeError        string      `json:"mergeError,omitempty"`
	RestartPending    bool        `json:"restartPending,omitempty"`
	RestartRecoveries int         `json:"restartRecoveries,omitempty"`
	Tasks             []TaskState `json:"tasks"`
	CreatedAt         int64       `json:"createdAt"`
	UpdatedAt         int64       `json:"updatedAt"`
	MergedAt          int64       `json:"mergedAt,omitempty"`
	Error             string      `json:"error,omitempty"`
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

func (s *Service) canIsolatePlan(req PlanRequest) bool {
	if s == nil || s.sessions == nil {
		return false
	}
	if isolator, ok := s.sessions.(PlanIsolator); ok {
		return isolator.CanIsolatePlan(req)
	}
	return s.sessions.CanIsolate(req.Directory)
}

func sameOrNestedLockKey(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	if !filepath.IsAbs(a) || !filepath.IsAbs(b) {
		return false
	}
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	if isPathWithinOrSame(ca, cb) || isPathWithinOrSame(cb, ca) {
		return true
	}
	return isFilesystemAncestorOrSame(ca, cb) || isFilesystemAncestorOrSame(cb, ca)
}

func isPathWithinOrSame(parent, child string) bool {
	p, c := filepath.Clean(parent), filepath.Clean(child)
	if runtime.GOOS == "windows" {
		p, c = strings.ToLower(p), strings.ToLower(c)
	}
	if p == c {
		return true
	}
	rel, err := filepath.Rel(p, c)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// isFilesystemAncestorOrSame checks directory ancestry by real filesystem
// identity (os.SameFile), catching case-insensitive volumes (such as macOS
// APFS) and symlinked prefixes while preserving case-sensitive volume semantics.
func isFilesystemAncestorOrSame(parent, child string) bool {
	parentInfo, err := os.Stat(parent)
	if err != nil {
		return false
	}
	cur := filepath.Clean(child)
	for {
		if fi, statErr := os.Stat(cur); statErr == nil && os.SameFile(parentInfo, fi) {
			return true
		}
		next := filepath.Dir(cur)
		if next == cur {
			return false
		}
		cur = next
	}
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
	for i := range req.Tasks {
		task := &req.Tasks[i]
		task.ID = strings.TrimSpace(task.ID)
		task.Title = normalizeTaskTitle(task.Title)
		task.Agent = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(task.Agent), "@"))
		task.Prompt = strings.TrimSpace(task.Prompt)
		if dir, err := normalizeTaskScopePath(req.Directory, task.Directory); err != nil {
			return req, fmt.Errorf("task %q has invalid directory: %w", task.ID, err)
		} else {
			task.Directory = dir
		}
		if len(task.TargetPaths) > 64 {
			return req, fmt.Errorf("task %q specifies too many target paths", task.ID)
		}
		if len(task.TargetPaths) > 0 {
			normTargets := make([]string, 0, len(task.TargetPaths))
			seenTarget := make(map[string]bool, len(task.TargetPaths))
			for _, rawTarget := range task.TargetPaths {
				normTarget, err := normalizeTaskScopePath(req.Directory, rawTarget)
				if err != nil {
					return req, fmt.Errorf("task %q has invalid target path: %w", task.ID, err)
				}
				if normTarget == "" {
					return req, fmt.Errorf("task %q has empty target path", task.ID)
				}
				if !seenTarget[normTarget] {
					seenTarget[normTarget] = true
					normTargets = append(normTargets, normTarget)
				}
			}
			task.TargetPaths = normTargets
		}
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
		prompts += len(task.Prompt)
		seen[task.ID] = true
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
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) > 1024 || strings.ContainsRune(trimmed, 0) {
		return "", errors.New("path is too long or contains NUL")
	}
	if filepath.IsAbs(trimmed) {
		clean := filepath.Clean(trimmed)
		planDir = strings.TrimSpace(planDir)
		if planDir == "" || !filepath.IsAbs(planDir) {
			return "", fmt.Errorf("absolute path %q requires an absolute plan directory", raw)
		}
		rel, ok := relativizeScopePath(planDir, clean)
		if !ok {
			return "", fmt.Errorf("path %q is outside plan directory", raw)
		}
		norm := path.Clean(filepath.ToSlash(rel))
		if norm == ".." || strings.HasPrefix(norm, "../") || strings.HasPrefix(norm, "/") {
			return "", fmt.Errorf("path %q escapes plan directory", raw)
		}
		return norm, nil
	}
	norm := path.Clean(strings.ReplaceAll(trimmed, "\\", "/"))
	if norm == ".." || strings.HasPrefix(norm, "../") || strings.HasPrefix(norm, "/") {
		return "", fmt.Errorf("path %q escapes plan directory", raw)
	}
	return norm, nil
}

func relativizeScopePath(planDir, absTarget string) (string, bool) {
	cleanRoot := filepath.Clean(planDir)
	cleanTarget := filepath.Clean(absTarget)
	if rel, ok := lexicalRelWithin(cleanRoot, cleanTarget); ok {
		return rel, true
	}
	if resolvedRoot, err := filepath.EvalSymlinks(cleanRoot); err == nil {
		resolvedRoot = filepath.Clean(resolvedRoot)
		if resolvedRoot != cleanRoot {
			if rel, ok := lexicalRelWithin(resolvedRoot, cleanTarget); ok {
				return rel, true
			}
		}
	}
	rootInfo, err := os.Stat(cleanRoot)
	if err != nil {
		return "", false
	}
	var revSegs []string
	cur := cleanTarget
	for {
		if fi, statErr := os.Stat(cur); statErr == nil && os.SameFile(rootInfo, fi) {
			if len(revSegs) == 0 {
				return ".", true
			}
			for i, j := 0, len(revSegs)-1; i < j; i, j = i+1, j-1 {
				revSegs[i], revSegs[j] = revSegs[j], revSegs[i]
			}
			return filepath.Join(revSegs...), true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		revSegs = append(revSegs, filepath.Base(cur))
		cur = parent
	}
}

func lexicalRelWithin(base, target string) (string, bool) {
	sep := string(filepath.Separator)
	rel, err := filepath.Rel(base, target)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+sep) && !filepath.IsAbs(rel) {
		return rel, true
	}
	if runtime.GOOS == "windows" {
		if strings.EqualFold(base, target) {
			return ".", true
		}
		baseVol := filepath.VolumeName(base)
		targetVol := filepath.VolumeName(target)
		if !strings.EqualFold(baseVol, targetVol) {
			return "", false
		}
		splitTrim := func(p string) []string {
			trimmed := strings.Trim(p, `\/`)
			if trimmed == "" {
				return nil
			}
			return strings.Split(trimmed, sep)
		}
		baseSegs := splitTrim(base[len(baseVol):])
		targetSegs := splitTrim(target[len(targetVol):])
		if len(targetSegs) < len(baseSegs) {
			return "", false
		}
		for i, seg := range baseSegs {
			if !strings.EqualFold(seg, targetSegs[i]) {
				return "", false
			}
		}
		if len(targetSegs) == len(baseSegs) {
			return ".", true
		}
		return filepath.Join(targetSegs[len(baseSegs):]...), true
	}
	return "", false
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

// leafSessionIDs returns the session IDs of tasks that no other task in the
// plan depends on (the DAG sinks), preserving plan task order. Each sink
// already includes merged changes from its transitive prerequisites.
func leafSessionIDs(plan Plan) []string {
	depended := make(map[string]bool, len(plan.Tasks))
	for _, task := range plan.Tasks {
		for _, dep := range task.DependsOn {
			depended[dep] = true
		}
	}
	out := make([]string, 0, len(plan.Tasks))
	for _, task := range plan.Tasks {
		if !depended[task.ID] && strings.TrimSpace(task.SessionID) != "" {
			out = append(out, strings.TrimSpace(task.SessionID))
		}
	}
	return out
}

func convoyPrompt(spec TaskSpec, isolated bool) string {
	var b strings.Builder
	b.WriteString("Hoxi convoy task `")
	b.WriteString(spec.ID)
	b.WriteString("`.\n")
	if strings.TrimSpace(spec.Agent) != "" {
		b.WriteString("Delegated role: @")
		b.WriteString(strings.TrimSpace(spec.Agent))
		b.WriteString(". Do not invoke `plan_consent`; complete the delegated task directly and end with a concise hand-off report.\n")
	}
	if len(spec.DependsOn) > 0 {
		b.WriteString("Completed prerequisites: ")
		b.WriteString(strings.Join(spec.DependsOn, ", "))
		b.WriteString(". Their changes are already in this workspace.\n")
	}
	if dir := strings.TrimSpace(spec.Directory); dir != "" {
		b.WriteString("Target directory: `")
		b.WriteString(dir)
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
	b.WriteString("\n")
	b.WriteString(spec.Prompt)
	return b.String()
}

func canonicalDirectory(directory string) (string, error) {
	directory = strings.TrimSpace(directory)
	if directory == "" {
		return "", errors.New("directory is required")
	}
	abs, err := filepath.Abs(directory)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil || !st.IsDir() {
		return "", errors.New("directory does not exist")
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	if root := hoxipaths.ProjectRootForWorktree(abs); root != "" {
		if st, err := os.Stat(root); err == nil && st.IsDir() {
			if resolved, err := filepath.EvalSymlinks(root); err == nil {
				abs = resolved
			} else {
				abs = root
			}
		}
	}
	return abs, nil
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
