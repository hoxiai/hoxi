package orchestration

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const (
	ScopeErrorOutsideWorkspace    = "outside_workspace"
	ScopeErrorUnattendedCrossRoot = "unattended_cross_root"
	ScopeErrorRestrictedSession   = "restricted_session"
	ScopeErrorPathNotFound        = "path_not_found"
	ScopeErrorForbiddenPath       = "forbidden_path"
	ScopeErrorInvalidPath         = "invalid_path"
)

// ScopeIssue describes a single task's workspace scope violation in a machine-
// readable form so desktop UIs can guide users accurately without exposing raw
// Go error strings or relaxing security boundaries.
type ScopeIssue struct {
	Code          string `json:"code"`
	TaskID        string `json:"taskID,omitempty"`
	Path          string `json:"path,omitempty"`
	SuggestedRoot string `json:"suggestedRoot,omitempty"`
	Message       string `json:"message,omitempty"`
}

// ScopeError wraps one or more task scope violations returned by plan creation.
type ScopeError struct {
	Code          string       `json:"code"`
	TaskID        string       `json:"taskID,omitempty"`
	Path          string       `json:"path,omitempty"`
	SuggestedRoot string       `json:"suggestedRoot,omitempty"`
	Issues        []ScopeIssue `json:"issues,omitempty"`
	Err           error        `json:"-"`
}

func (e *ScopeError) Error() string {
	if e == nil {
		return ""
	}
	if len(e.Issues) > 0 && strings.TrimSpace(e.Issues[0].Message) != "" {
		if len(e.Issues) == 1 {
			return e.Issues[0].Message
		}
		return fmt.Sprintf("%s (and %d more scope issue(s))", e.Issues[0].Message, len(e.Issues)-1)
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return "invalid task workspace scope"
}

func (e *ScopeError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// ScopeAccessStatus describes whether cross-root workspace folders are blocked
// by the active approval mode or parent session security boundary.
type ScopeAccessStatus struct {
	BlockedCode string
}

// ExternalPathEvaluation classifies a path outside planDir and its configured
// additional workspace roots.
type ExternalPathEvaluation struct {
	Code          string
	CanonicalPath string
	SuggestedRoot string
}

// WorkspaceScopeInspector is optionally implemented by Sessions (gateway) to
// classify out-of-workspace paths using Hoxi's sensitive/protected path rules
// and session restriction policies.
type WorkspaceScopeInspector interface {
	ScopeAccess(planDir, parentSessionID string) ScopeAccessStatus
	InspectExternalPath(rawPath, planDir string, isTargetPath bool) ExternalPathEvaluation
}

func (s *Service) scopeInspector() WorkspaceScopeInspector {
	if s == nil || s.sessions == nil {
		return nil
	}
	inspector, _ := s.sessions.(WorkspaceScopeInspector)
	return inspector
}

func scopeIssuePriority(code string) int {
	switch code {
	case ScopeErrorForbiddenPath:
		return 60
	case ScopeErrorUnattendedCrossRoot:
		return 50
	case ScopeErrorRestrictedSession:
		return 40
	case ScopeErrorPathNotFound:
		return 30
	case ScopeErrorInvalidPath:
		return 20
	case ScopeErrorOutsideWorkspace:
		return 10
	default:
		return 1
	}
}

func buildScopeError(issues []ScopeIssue, rawErr error) *ScopeError {
	if len(issues) == 0 {
		return &ScopeError{Code: ScopeErrorInvalidPath, Err: rawErr}
	}
	primary := issues[0]
	for _, item := range issues[1:] {
		if scopeIssuePriority(item.Code) > scopeIssuePriority(primary.Code) {
			primary = item
		}
	}
	return &ScopeError{
		Code:          primary.Code,
		TaskID:        primary.TaskID,
		Path:          primary.Path,
		SuggestedRoot: primary.SuggestedRoot,
		Issues:        issues,
		Err:           rawErr,
	}
}

func formatScopeIssueMessage(issue ScopeIssue) string {
	taskLabel := strings.TrimSpace(issue.TaskID)
	pathLabel := strings.TrimSpace(issue.Path)
	prefix := "task"
	if taskLabel != "" {
		prefix = fmt.Sprintf("task %q", taskLabel)
	}
	switch issue.Code {
	case ScopeErrorOutsideWorkspace:
		return fmt.Sprintf("%s targets %q, which is not in the current workspace", prefix, pathLabel)
	case ScopeErrorUnattendedCrossRoot:
		return fmt.Sprintf("%s targets %q, which is blocked in unattended mode", prefix, pathLabel)
	case ScopeErrorRestrictedSession:
		return fmt.Sprintf("%s targets %q, which is blocked in this restricted session", prefix, pathLabel)
	case ScopeErrorPathNotFound:
		return fmt.Sprintf("%s targets %q, which does not exist", prefix, pathLabel)
	case ScopeErrorForbiddenPath:
		if pathLabel != "" {
			return fmt.Sprintf("%s references forbidden or protected path %q", prefix, pathLabel)
		}
		return fmt.Sprintf("%s references a forbidden or protected path", prefix)
	default:
		if pathLabel != "" {
			return fmt.Sprintf("%s has invalid scope path %q", prefix, pathLabel)
		}
		return fmt.Sprintf("%s has invalid workspace scope", prefix)
	}
}

// FindEnclosingGitRoot walks upward from dir to locate the nearest enclosing
// Git repository root, stopping before the user's home directory and the
// filesystem root so broad parent directories are never suggested.
func FindEnclosingGitRoot(dir string) string {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || !filepath.IsAbs(clean) {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != "" {
		clean = filepath.Clean(resolved)
	}
	home := canonicalHomePath()
	cur := clean
	for {
		if cur == "" || filepath.Dir(cur) == cur {
			return ""
		}
		if home != "" && sameWorkspaceRoot(cur, home) {
			return ""
		}
		if _, err := os.Lstat(filepath.Join(cur, ".git")); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

func canonicalHomePath() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	clean := filepath.Clean(home)
	if resolved, rErr := filepath.EvalSymlinks(clean); rErr == nil && resolved != "" {
		return filepath.Clean(resolved)
	}
	return clean
}

// IsForbiddenExternalWorkspaceDir reports whether dir is a filesystem root,
// user home directory, app installation/default dir, or inside a sensitive or
// protected internal directory (.git, .hoxi, .ssh, .aws, etc.).
func IsForbiddenExternalWorkspaceDir(dir string) bool {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return true
	}
	clean := filepath.Clean(trimmed)
	if filepath.Dir(clean) == clean {
		return true
	}
	if home := canonicalHomePath(); home != "" && sameWorkspaceRoot(clean, home) {
		return true
	}
	if hoxiHome := strings.TrimSpace(hoxipaths.Home()); hoxiHome != "" {
		hClean := filepath.Clean(hoxiHome)
		if sameWorkspaceRoot(clean, hClean) || isSubpath(hClean, clean) {
			return true
		}
		if resolved, err := filepath.EvalSymlinks(hClean); err == nil && resolved != "" {
			rClean := filepath.Clean(resolved)
			if sameWorkspaceRoot(clean, rClean) || isSubpath(rClean, clean) {
				return true
			}
		}
	}
	slash := filepath.ToSlash(clean)
	lowerSlash := strings.ToLower(slash)
	if strings.Contains(clean, ".app/Contents") ||
		strings.HasSuffix(lowerSlash, "/.hoxi/workspaces/default") ||
		strings.Contains(lowerSlash, "/.hoxi/workspaces/default/") ||
		strings.Contains(lowerSlash, "/appdata/local/programs/hoxi") ||
		strings.Contains(lowerSlash, "/program files/hoxi") ||
		strings.Contains(lowerSlash, "/program files (x86)/hoxi") ||
		lowerSlash == "c:/windows" ||
		strings.HasPrefix(lowerSlash, "c:/windows/") {
		return true
	}
	for _, seg := range strings.Split(slash, "/") {
		switch strings.ToLower(strings.TrimSpace(seg)) {
		case ".git", ".hoxi", ".opencode", ".claude", ".agents", ".ssh", ".aws", ".gnupg", ".kube":
			return true
		}
	}
	return false
}

func isSubpath(base, target string) bool {
	if base == "" || target == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		b := strings.ToLower(filepath.Clean(base))
		t := strings.ToLower(filepath.Clean(target))
		return strings.HasPrefix(t, b+string(filepath.Separator))
	}
	return strings.HasPrefix(filepath.Clean(target), filepath.Clean(base)+string(filepath.Separator))
}

// DefaultInspectExternalPath classifies an absolute external path using
// filesystem checks and Hoxi's baseline protected-directory rules.
func DefaultInspectExternalPath(rawPath, planDir string, isTargetPath bool) ExternalPathEvaluation {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || len(trimmed) > 1024 || strings.ContainsRune(trimmed, 0) || !filepath.IsAbs(trimmed) {
		return ExternalPathEvaluation{Code: ScopeErrorForbiddenPath, CanonicalPath: trimmed}
	}
	clean := filepath.Clean(trimmed)
	if IsForbiddenExternalWorkspaceDir(clean) {
		return ExternalPathEvaluation{Code: ScopeErrorForbiddenPath, CanonicalPath: clean}
	}
	if isTargetPath && hoxipaths.IsDeniedDocOrSpreadsheetPath(clean) {
		return ExternalPathEvaluation{Code: ScopeErrorForbiddenPath, CanonicalPath: clean}
	}
	if resolvedDeep, ok := hoxipaths.ResolveDeepestSymlink(clean); ok {
		if IsForbiddenExternalWorkspaceDir(resolvedDeep) {
			return ExternalPathEvaluation{Code: ScopeErrorForbiddenPath, CanonicalPath: resolvedDeep}
		}
		if isTargetPath && hoxipaths.IsDeniedDocOrSpreadsheetPath(resolvedDeep) {
			return ExternalPathEvaluation{Code: ScopeErrorForbiddenPath, CanonicalPath: resolvedDeep}
		}
	}

	if !isTargetPath {
		if _, lerr := os.Lstat(clean); lerr != nil {
			if errors.Is(lerr, os.ErrNotExist) {
				return ExternalPathEvaluation{Code: ScopeErrorPathNotFound, CanonicalPath: clean}
			}
			return ExternalPathEvaluation{Code: ScopeErrorForbiddenPath, CanonicalPath: clean}
		}
		resolved, rerr := filepath.EvalSymlinks(clean)
		if rerr != nil || strings.TrimSpace(resolved) == "" {
			return ExternalPathEvaluation{Code: ScopeErrorForbiddenPath, CanonicalPath: clean}
		}
		resolved = filepath.Clean(resolved)
		info, serr := os.Stat(resolved)
		if serr != nil {
			return ExternalPathEvaluation{Code: ScopeErrorPathNotFound, CanonicalPath: clean}
		}
		if !info.IsDir() {
			return ExternalPathEvaluation{Code: ScopeErrorInvalidPath, CanonicalPath: resolved}
		}
		if IsForbiddenExternalWorkspaceDir(resolved) {
			return ExternalPathEvaluation{Code: ScopeErrorForbiddenPath, CanonicalPath: resolved}
		}
		suggested := resolveSuggestedExternalRoot(resolved, planDir)
		return ExternalPathEvaluation{
			Code:          ScopeErrorOutsideWorkspace,
			CanonicalPath: resolved,
			SuggestedRoot: suggested,
		}
	}

	// Target path: may be an existing directory, an existing file, or a new file
	// directly inside an existing directory.
	var dirCandidate string
	canonicalTarget := clean
	if _, lerr := os.Lstat(clean); lerr == nil {
		resolved, rerr := filepath.EvalSymlinks(clean)
		if rerr != nil || strings.TrimSpace(resolved) == "" {
			return ExternalPathEvaluation{Code: ScopeErrorForbiddenPath, CanonicalPath: clean}
		}
		resolved = filepath.Clean(resolved)
		canonicalTarget = resolved
		if IsForbiddenExternalWorkspaceDir(resolved) || hoxipaths.IsDeniedDocOrSpreadsheetPath(resolved) {
			return ExternalPathEvaluation{Code: ScopeErrorForbiddenPath, CanonicalPath: resolved}
		}
		info, serr := os.Stat(resolved)
		if serr != nil {
			return ExternalPathEvaluation{Code: ScopeErrorPathNotFound, CanonicalPath: clean}
		}
		if info.IsDir() {
			dirCandidate = resolved
		} else {
			dirCandidate = filepath.Dir(resolved)
		}
	} else if errors.Is(lerr, os.ErrNotExist) {
		parent := filepath.Dir(clean)
		if _, plerr := os.Lstat(parent); plerr != nil {
			if errors.Is(plerr, os.ErrNotExist) {
				return ExternalPathEvaluation{Code: ScopeErrorPathNotFound, CanonicalPath: clean}
			}
			return ExternalPathEvaluation{Code: ScopeErrorForbiddenPath, CanonicalPath: clean}
		}
		resolvedParent, rerr := filepath.EvalSymlinks(parent)
		if rerr != nil || strings.TrimSpace(resolvedParent) == "" {
			return ExternalPathEvaluation{Code: ScopeErrorForbiddenPath, CanonicalPath: clean}
		}
		resolvedParent = filepath.Clean(resolvedParent)
		info, serr := os.Stat(resolvedParent)
		if serr != nil || !info.IsDir() {
			return ExternalPathEvaluation{Code: ScopeErrorPathNotFound, CanonicalPath: clean}
		}
		dirCandidate = resolvedParent
		canonicalTarget = filepath.Join(resolvedParent, filepath.Base(clean))
	} else {
		return ExternalPathEvaluation{Code: ScopeErrorForbiddenPath, CanonicalPath: clean}
	}

	if IsForbiddenExternalWorkspaceDir(dirCandidate) {
		return ExternalPathEvaluation{Code: ScopeErrorForbiddenPath, CanonicalPath: canonicalTarget}
	}
	suggested := resolveSuggestedExternalRoot(dirCandidate, planDir)
	return ExternalPathEvaluation{
		Code:          ScopeErrorOutsideWorkspace,
		CanonicalPath: canonicalTarget,
		SuggestedRoot: suggested,
	}
}

func resolveSuggestedExternalRoot(resolvedDir, planDir string) string {
	suggested := filepath.Clean(resolvedDir)
	if gitRoot := FindEnclosingGitRoot(suggested); gitRoot != "" &&
		!IsForbiddenExternalWorkspaceDir(gitRoot) &&
		!sameWorkspaceRoot(gitRoot, planDir) &&
		!isSubpath(gitRoot, planDir) {
		suggested = gitRoot
	}
	return suggested
}
