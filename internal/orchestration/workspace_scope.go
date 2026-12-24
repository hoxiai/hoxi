package orchestration

import (
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

// WorkspaceFolderResolver is optionally implemented by Sessions to report the
// configured folders (primary + additional roots) of a plan's workspace.
// Tasks may only target paths within planDir or one of these additional roots.
type WorkspaceFolderResolver interface {
	WorkspaceFolders(planDir, parentSessionID string) []string
}

func sameWorkspaceRoot(a, b string) bool {
	ca := filepath.Clean(strings.TrimSpace(a))
	cb := filepath.Clean(strings.TrimSpace(b))
	if ca == "" || cb == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func (s *Service) allowedWorkspaceRoots(planDir, parentSessionID string) []string {
	if s == nil || s.sessions == nil {
		return nil
	}
	resolver, ok := s.sessions.(WorkspaceFolderResolver)
	if !ok {
		return nil
	}
	cleanPlan := filepath.Clean(strings.TrimSpace(planDir))
	rawRoots := resolver.WorkspaceFolders(cleanPlan, strings.TrimSpace(parentSessionID))
	if len(rawRoots) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(rawRoots))
	out := make([]string, 0, len(rawRoots))
	for _, raw := range rawRoots {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || !filepath.IsAbs(trimmed) {
			continue
		}
		canon, err := hoxipaths.CanonicalProjectDir(trimmed)
		if err != nil {
			continue
		}
		if sameWorkspaceRoot(canon, cleanPlan) {
			continue
		}
		// Folders nested inside planDir are already handled via relative paths
		// and nested Git repository detection under planDir.
		if cleanPlan != "" && filepath.IsAbs(cleanPlan) {
			if _, relErr := hoxipaths.NormalizeRelScopePath(cleanPlan, canon); relErr == nil {
				continue
			}
		}
		key := canon
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, canon)
	}
	// Match deepest configured root first when one additional root is nested
	// under another additional root.
	sort.SliceStable(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func matchAdditionalRoot(additionalRoots []string, raw string) (root string, rel string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return "", "", false
	}
	for _, candidate := range additionalRoots {
		normRel, err := hoxipaths.NormalizeRelScopePath(candidate, trimmed)
		if err == nil {
			return candidate, normRel, true
		}
	}
	return "", "", false
}

func joinAdditionalRootPath(root, normRel string) string {
	if normRel == "" || normRel == "." {
		return root
	}
	return filepath.Join(root, filepath.FromSlash(normRel))
}

func inferAdditionalRootForTargets(planDir string, additionalRoots []string, rawTargets []string) string {
	if len(additionalRoots) == 0 || len(rawTargets) == 0 || len(rawTargets) > 64 {
		return ""
	}
	var inferredRoot string
	for _, rawTarget := range rawTargets {
		trimmedTarget := strings.TrimSpace(rawTarget)
		if trimmedTarget == "" || !filepath.IsAbs(trimmedTarget) {
			return ""
		}
		if _, err := normalizeTaskScopePath(planDir, trimmedTarget); err == nil {
			return ""
		}
		root, _, ok := matchAdditionalRoot(additionalRoots, trimmedTarget)
		if !ok {
			return ""
		}
		if inferredRoot == "" {
			inferredRoot = root
		} else if !sameWorkspaceRoot(inferredRoot, root) {
			return ""
		}
	}
	return inferredRoot
}

func normalizeTargetListAgainstRoot(taskID, root string, rawTargets []string) ([]string, error) {
	if len(rawTargets) > 64 {
		return nil, fmt.Errorf("task %q specifies too many target paths", taskID)
	}
	if len(rawTargets) == 0 {
		return nil, nil
	}
	normTargets := make([]string, 0, len(rawTargets))
	seen := make(map[string]bool, len(rawTargets))
	for _, rawTarget := range rawTargets {
		normTarget, err := normalizeTaskScopePath(root, rawTarget)
		if err != nil {
			return nil, fmt.Errorf("task %q has invalid target path: %w", taskID, err)
		}
		if normTarget == "" {
			return nil, fmt.Errorf("task %q has empty target path", taskID)
		}
		if !seen[normTarget] {
			seen[normTarget] = true
			normTargets = append(normTargets, normTarget)
		}
	}
	return normTargets, nil
}

func inspectExternalTaskPath(
	inspector WorkspaceScopeInspector,
	planDir, parentSessionID, rawPath string,
	isTargetPath bool,
) ExternalPathEvaluation {
	// A path that looks lexically inside planDir yet failed NormalizeRelScopePath
	// escaped planDir via an internal symlink; always fail closed as forbidden.
	trimmed := strings.TrimSpace(rawPath)
	if trimmed != "" && filepath.IsAbs(trimmed) && planDir != "" && filepath.IsAbs(planDir) {
		clean := filepath.Clean(trimmed)
		cleanPlan := filepath.Clean(planDir)
		if sameWorkspaceRoot(cleanPlan, clean) || isSubpath(cleanPlan, clean) {
			return ExternalPathEvaluation{Code: ScopeErrorForbiddenPath, CanonicalPath: clean}
		}
	}
	var eval ExternalPathEvaluation
	if inspector != nil {
		eval = inspector.InspectExternalPath(rawPath, planDir, isTargetPath)
	} else {
		eval = DefaultInspectExternalPath(rawPath, planDir, isTargetPath)
	}
	if eval.Code == ScopeErrorOutsideWorkspace && inspector != nil {
		if access := inspector.ScopeAccess(planDir, parentSessionID); access.BlockedCode != "" {
			eval.Code = access.BlockedCode
			eval.SuggestedRoot = ""
		}
	}
	return eval
}

func classifyBoundRootTargetIssue(taskID, root string, rawTargets []string, targetErr error) ScopeIssue {
	if len(rawTargets) > 64 {
		return ScopeIssue{
			Code:    ScopeErrorInvalidPath,
			TaskID:  taskID,
			Message: targetErr.Error(),
		}
	}
	for _, rawTarget := range rawTargets {
		trimmed := strings.TrimSpace(rawTarget)
		if trimmed == "" {
			return ScopeIssue{
				Code:    ScopeErrorInvalidPath,
				TaskID:  taskID,
				Message: targetErr.Error(),
			}
		}
		norm, err := normalizeTaskScopePath(root, rawTarget)
		if err != nil {
			code := ScopeErrorInvalidPath
			msg := strings.ToLower(err.Error())
			if strings.Contains(msg, "escape") ||
				strings.Contains(msg, "symlink") ||
				strings.Contains(msg, "nul") ||
				strings.Contains(msg, "too long") ||
				strings.Contains(msg, "drive prefix") {
				code = ScopeErrorForbiddenPath
			}
			issue := ScopeIssue{
				Code:   code,
				TaskID: taskID,
				Path:   trimmed,
			}
			issue.Message = formatScopeIssueMessage(issue)
			return issue
		}
		if norm == "" {
			return ScopeIssue{
				Code:    ScopeErrorInvalidPath,
				TaskID:  taskID,
				Message: targetErr.Error(),
			}
		}
	}
	return ScopeIssue{
		Code:    ScopeErrorInvalidPath,
		TaskID:  taskID,
		Message: targetErr.Error(),
	}
}

// resolveTaskScopeWithRoots validates and normalizes a task's directory and
// targetPaths against planDir and any additional configured workspace roots.
// Tasks targeting planDir keep workspaceDir="" and relative directory/targets.
// Tasks targeting an additional root record workspaceDir=<canonical root>,
// directory=<canonical path inside root>, and targetPaths relative to root.
func resolveTaskScopeWithRoots(
	planDir string,
	additionalRoots []string,
	taskID, rawDir string,
	rawTargets []string,
) (workspaceDir string, normDir string, normTargets []string, err error) {
	ws, dir, targets, issue, rawErr := resolveTaskScopeDetailed(
		planDir, "", additionalRoots, nil, taskID, rawDir, rawTargets,
	)
	if issue != nil {
		return "", "", nil, buildScopeError([]ScopeIssue{*issue}, rawErr)
	}
	return ws, dir, targets, rawErr
}

func resolveTaskScopeDetailed(
	planDir, parentSessionID string,
	additionalRoots []string,
	inspector WorkspaceScopeInspector,
	taskID, rawDir string,
	rawTargets []string,
) (workspaceDir string, normDir string, normTargets []string, issue *ScopeIssue, err error) {
	trimmedDir := strings.TrimSpace(rawDir)
	if trimmedDir != "" {
		dir, dirErr := normalizeTaskScopePath(planDir, trimmedDir)
		if dirErr == nil {
			targets, targetErr := normalizeTargetListAgainstRoot(taskID, planDir, rawTargets)
			if targetErr != nil {
				iss := classifyBoundRootTargetIssue(taskID, planDir, rawTargets, targetErr)
				return "", "", nil, &iss, targetErr
			}
			return "", dir, targets, nil, nil
		}
		if root, rel, ok := matchAdditionalRoot(additionalRoots, trimmedDir); ok {
			targets, targetErr := normalizeTargetListAgainstRoot(taskID, root, rawTargets)
			if targetErr != nil {
				iss := classifyBoundRootTargetIssue(taskID, root, rawTargets, targetErr)
				return "", "", nil, &iss, targetErr
			}
			return root, joinAdditionalRootPath(root, rel), targets, nil, nil
		}
		wrappedErr := fmt.Errorf("task %q has invalid directory: %w", taskID, dirErr)
		if !filepath.IsAbs(trimmedDir) {
			iss := ScopeIssue{
				Code:   ScopeErrorForbiddenPath,
				TaskID: taskID,
				Path:   trimmedDir,
			}
			iss.Message = formatScopeIssueMessage(iss)
			return "", "", nil, &iss, wrappedErr
		}
		eval := inspectExternalTaskPath(inspector, planDir, parentSessionID, trimmedDir, false)
		if eval.Code == ScopeErrorOutsideWorkspace && eval.SuggestedRoot != "" && len(rawTargets) > 0 {
			if _, tErr := normalizeTargetListAgainstRoot(taskID, eval.SuggestedRoot, rawTargets); tErr != nil {
				iss := classifyBoundRootTargetIssue(taskID, eval.SuggestedRoot, rawTargets, tErr)
				return "", "", nil, &iss, tErr
			}
		}
		pathVal := strings.TrimSpace(eval.CanonicalPath)
		if pathVal == "" {
			pathVal = trimmedDir
		}
		iss := ScopeIssue{
			Code:          eval.Code,
			TaskID:        taskID,
			Path:          pathVal,
			SuggestedRoot: eval.SuggestedRoot,
		}
		iss.Message = formatScopeIssueMessage(iss)
		return "", "", nil, &iss, wrappedErr
	}

	if len(rawTargets) == 0 {
		return "", "", nil, nil, nil
	}
	targets, targetErr := normalizeTargetListAgainstRoot(taskID, planDir, rawTargets)
	if targetErr == nil {
		return "", "", targets, nil, nil
	}
	if len(rawTargets) > 64 {
		iss := ScopeIssue{Code: ScopeErrorInvalidPath, TaskID: taskID, Message: targetErr.Error()}
		return "", "", nil, &iss, targetErr
	}

	if len(additionalRoots) > 0 {
		// Only infer an additional root when directory is omitted and EVERY target
		// path is an absolute path inside the same additional root.
		if inferredRoot := inferAdditionalRootForTargets(planDir, additionalRoots, rawTargets); inferredRoot != "" {
			normTargets, err = normalizeTargetListAgainstRoot(taskID, inferredRoot, rawTargets)
			if err == nil {
				return inferredRoot, inferredRoot, normTargets, nil, nil
			}
		}
	}

	iss := classifyTargetOnlyScopeIssue(planDir, parentSessionID, inspector, taskID, rawTargets, targetErr)
	return "", "", nil, &iss, targetErr
}

func classifyTargetOnlyScopeIssue(
	planDir, parentSessionID string,
	inspector WorkspaceScopeInspector,
	taskID string,
	rawTargets []string,
	targetErr error,
) ScopeIssue {
	var (
		hasPlanTarget     bool
		mixedRoots        bool
		commonRoot        string
		firstExternalPath string
		blockedEval       ExternalPathEvaluation
		firstBadPath      string
	)
	for _, rawTarget := range rawTargets {
		trimmed := strings.TrimSpace(rawTarget)
		if trimmed == "" {
			return ScopeIssue{Code: ScopeErrorInvalidPath, TaskID: taskID, Message: targetErr.Error()}
		}
		if !filepath.IsAbs(trimmed) {
			if _, err := normalizeTaskScopePath(planDir, trimmed); err != nil {
				iss := ScopeIssue{Code: ScopeErrorForbiddenPath, TaskID: taskID, Path: trimmed}
				iss.Message = formatScopeIssueMessage(iss)
				return iss
			}
			hasPlanTarget = true
			continue
		}
		if _, err := normalizeTaskScopePath(planDir, trimmed); err == nil {
			hasPlanTarget = true
			continue
		}
		if firstBadPath == "" {
			firstBadPath = trimmed
		}
		eval := inspectExternalTaskPath(inspector, planDir, parentSessionID, trimmed, true)
		switch eval.Code {
		case ScopeErrorForbiddenPath, ScopeErrorPathNotFound, ScopeErrorInvalidPath:
			pathVal := strings.TrimSpace(eval.CanonicalPath)
			if pathVal == "" {
				pathVal = trimmed
			}
			iss := ScopeIssue{Code: eval.Code, TaskID: taskID, Path: pathVal}
			iss.Message = formatScopeIssueMessage(iss)
			return iss
		case ScopeErrorUnattendedCrossRoot, ScopeErrorRestrictedSession:
			if blockedEval.Code == "" {
				blockedEval = eval
			}
		case ScopeErrorOutsideWorkspace:
			if firstExternalPath == "" {
				firstExternalPath = strings.TrimSpace(eval.CanonicalPath)
				if firstExternalPath == "" {
					firstExternalPath = trimmed
				}
			}
			if eval.SuggestedRoot == "" {
				mixedRoots = true
			} else if commonRoot == "" {
				commonRoot = eval.SuggestedRoot
			} else if !sameWorkspaceRoot(commonRoot, eval.SuggestedRoot) {
				mixedRoots = true
			}
		}
	}
	if blockedEval.Code != "" && !hasPlanTarget {
		pathVal := strings.TrimSpace(blockedEval.CanonicalPath)
		if pathVal == "" {
			pathVal = firstBadPath
		}
		iss := ScopeIssue{Code: blockedEval.Code, TaskID: taskID, Path: pathVal}
		iss.Message = formatScopeIssueMessage(iss)
		return iss
	}
	if !hasPlanTarget && !mixedRoots && commonRoot != "" {
		if _, err := normalizeTargetListAgainstRoot(taskID, commonRoot, rawTargets); err == nil {
			iss := ScopeIssue{
				Code:          ScopeErrorOutsideWorkspace,
				TaskID:        taskID,
				Path:          firstExternalPath,
				SuggestedRoot: commonRoot,
			}
			iss.Message = formatScopeIssueMessage(iss)
			return iss
		}
	}
	iss := ScopeIssue{Code: ScopeErrorInvalidPath, TaskID: taskID, Path: firstBadPath}
	iss.Message = formatScopeIssueMessage(iss)
	return iss
}

// EffectiveWorkspaceDir returns the canonical workspace root folder in which
// this task executes (either its configured additional workspace root or the
// plan's primary directory).
func (t TaskSpec) EffectiveWorkspaceDir(planDir string) string {
	if root := strings.TrimSpace(t.WorkspaceDir); root != "" {
		return filepath.Clean(root)
	}
	return filepath.Clean(strings.TrimSpace(planDir))
}

// RelativeDirectory returns the task's target directory relative to its
// EffectiveWorkspaceDir (empty when targeting the workspace root itself).
func (t TaskSpec) RelativeDirectory(planDir string) string {
	dir := strings.TrimSpace(t.Directory)
	if dir == "" {
		return ""
	}
	root := strings.TrimSpace(t.WorkspaceDir)
	if root == "" {
		if dir == "." {
			return ""
		}
		return dir
	}
	rel, err := hoxipaths.NormalizeRelScopePath(root, dir)
	if err != nil || rel == "." {
		return ""
	}
	return rel
}

// TargetWorkspaceDirs returns the distinct canonical workspace roots targeted
// by tasks in this plan, preserving task order and falling back to r.Directory.
func (r PlanRequest) TargetWorkspaceDirs() []string {
	planDir := strings.TrimSpace(r.Directory)
	seen := make(map[string]bool, len(r.Tasks)+1)
	out := make([]string, 0, len(r.Tasks)+1)
	add := func(dir string) {
		clean := filepath.Clean(strings.TrimSpace(dir))
		if clean == "" || clean == "." {
			return
		}
		key := clean
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, clean)
	}
	for _, task := range r.Tasks {
		add(task.EffectiveWorkspaceDir(planDir))
	}
	if len(out) == 0 && planDir != "" {
		add(planDir)
	}
	return out
}

func taskStateWorkspaceDir(planDir string, task TaskState) string {
	if root := strings.TrimSpace(task.WorkspaceDir); root != "" {
		return filepath.Clean(root)
	}
	return filepath.Clean(strings.TrimSpace(planDir))
}

func planHasMultipleWorkspaceRoots(plan Plan) bool {
	planDir := strings.TrimSpace(plan.Directory)
	for _, task := range plan.Tasks {
		if root := strings.TrimSpace(task.WorkspaceDir); root != "" && !sameWorkspaceRoot(planDir, root) {
			return true
		}
	}
	return false
}

func taskWorktreeDisplayPath(planDir string, task TaskState) string {
	sid := strings.TrimSpace(task.SessionID)
	if sid == "" {
		return ""
	}
	if root := strings.TrimSpace(task.WorkspaceDir); root != "" && !sameWorkspaceRoot(planDir, root) {
		return filepath.Join(root, ".hoxi", "worktrees", sid)
	}
	return ".hoxi/worktrees/" + sid
}

// partitionTaskPrerequisites splits a task's direct dependencies into same-root
// and cross-root IDs, and collects the minimal ordered set of same-root
// prerequisite session IDs whose worktrees should be merged before running this
// task (walking through cross-root intermediaries to preserve transitive
// same-root changes).
func partitionTaskPrerequisites(plan Plan, taskIndex int) (sameRootIDs []string, crossRootIDs []string, mergeSessionIDs []string) {
	if taskIndex < 0 || taskIndex >= len(plan.Tasks) {
		return nil, nil, nil
	}
	task := plan.Tasks[taskIndex]
	if len(task.DependsOn) == 0 {
		return nil, nil, nil
	}
	targetRoot := taskStateWorkspaceDir(plan.Directory, task)
	indexByID := make(map[string]int, len(plan.Tasks))
	for i, item := range plan.Tasks {
		indexByID[item.ID] = i
	}

	mergeIndices := make(map[int]bool)
	visited := make(map[string]bool)
	var walk func(depID string, direct bool)
	walk = func(depID string, direct bool) {
		idx, ok := indexByID[depID]
		if !ok {
			return
		}
		dep := plan.Tasks[idx]
		sameRoot := sameWorkspaceRoot(taskStateWorkspaceDir(plan.Directory, dep), targetRoot)
		if direct {
			if sameRoot {
				sameRootIDs = append(sameRootIDs, dep.ID)
			} else {
				crossRootIDs = append(crossRootIDs, dep.ID)
			}
		}
		if visited[depID] {
			return
		}
		visited[depID] = true
		if sameRoot {
			if strings.TrimSpace(dep.SessionID) != "" {
				mergeIndices[idx] = true
			}
			// dep already merged its own same-root prerequisites.
			return
		}
		for _, parentDep := range dep.DependsOn {
			walk(parentDep, false)
		}
	}

	for _, depID := range task.DependsOn {
		walk(depID, true)
	}
	if len(mergeIndices) == 0 {
		return sameRootIDs, crossRootIDs, nil
	}
	// A dependency can also be an ancestor of another dependency. Merging
	// both would replay an older version of an already inherited change.
	return sameRootIDs, crossRootIDs, leafSessionIDsPerRoot(plan, mergeIndices)
}

// leafSessionIDsPerRoot returns same-root leaves in plan order. Only selected
// tasks can supersede each other (nil selects the whole plan), but paths between
// them may pass through any task, including tasks in other repositories.
func leafSessionIDsPerRoot(plan Plan, selected map[int]bool) []string {
	n := len(plan.Tasks)
	if n == 0 {
		return nil
	}
	indexByID := make(map[string]int, n)
	roots := make([]string, n)
	for i, task := range plan.Tasks {
		indexByID[task.ID] = i
		roots[i] = taskStateWorkspaceDir(plan.Directory, task)
	}

	// Mark task u as superseded if any task v in the same workspace root
	// transitively depends on u.
	superseded := make([]bool, n)
	for v := 0; v < n; v++ {
		if selected != nil && !selected[v] {
			continue
		}
		vRoot := roots[v]
		visited := make([]bool, n)
		stack := append([]string(nil), plan.Tasks[v].DependsOn...)
		for len(stack) > 0 {
			depID := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			u, ok := indexByID[depID]
			if !ok || visited[u] {
				continue
			}
			visited[u] = true
			if sameWorkspaceRoot(roots[u], vRoot) {
				superseded[u] = true
			}
			stack = append(stack, plan.Tasks[u].DependsOn...)
		}
	}

	out := make([]string, 0, n)
	for i, task := range plan.Tasks {
		if (selected == nil || selected[i]) && !superseded[i] && strings.TrimSpace(task.SessionID) != "" {
			out = append(out, strings.TrimSpace(task.SessionID))
		}
	}
	return out
}
