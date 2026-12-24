package gateway

import (
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/orchestration"
	"github.com/hoxiai/hoxi/internal/runner"
)

// ScopeAccess reports whether the active approval policy or parent session
// prohibits executing convoy tasks in additional workspace folders.
func (c convoySessions) ScopeAccess(_, parentSessionID string) orchestration.ScopeAccessStatus {
	if c.runner != nil && c.runner.ApprovalPolicy().Mode == runner.ApprovalModeUnattended {
		return orchestration.ScopeAccessStatus{
			BlockedCode: orchestration.ScopeErrorUnattendedCrossRoot,
		}
	}
	if sid := strings.TrimSpace(parentSessionID); sid != "" && c.runner != nil {
		if parent, ok := c.runner.Store().Get(sid); ok && c.isRestrictedCrossRootSession(parent) {
			return orchestration.ScopeAccessStatus{
				BlockedCode: orchestration.ScopeErrorRestrictedSession,
			}
		}
	}
	return orchestration.ScopeAccessStatus{}
}

// InspectExternalPath classifies an external task path using Hoxi's gateway
// sensitive-credential and protected-directory rules so UI recovery never
// suggests adding a forbidden or sensitive folder to the workspace.
func (c convoySessions) InspectExternalPath(rawPath, planDir string, isTargetPath bool) orchestration.ExternalPathEvaluation {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed != "" && filepath.IsAbs(trimmed) {
		clean := filepath.Clean(trimmed)
		if isSensitiveCredentialPath(clean) || (!isTargetPath && isProtectedPickedDirectory(clean)) {
			return orchestration.ExternalPathEvaluation{
				Code:          orchestration.ScopeErrorForbiddenPath,
				CanonicalPath: clean,
			}
		}
		if resolved, err := filepath.EvalSymlinks(clean); err == nil && strings.TrimSpace(resolved) != "" {
			rClean := filepath.Clean(resolved)
			if isSensitiveCredentialPath(rClean) || (!isTargetPath && isProtectedPickedDirectory(rClean)) {
				return orchestration.ExternalPathEvaluation{
					Code:          orchestration.ScopeErrorForbiddenPath,
					CanonicalPath: rClean,
				}
			}
		}
	}

	eval := orchestration.DefaultInspectExternalPath(rawPath, planDir, isTargetPath)
	if eval.Code != orchestration.ScopeErrorOutsideWorkspace {
		return eval
	}
	if eval.CanonicalPath != "" &&
		(isSensitiveCredentialPath(eval.CanonicalPath) ||
			(!isTargetPath && isProtectedPickedDirectory(eval.CanonicalPath)) ||
			hasProtectedInternalDirSegment(eval.CanonicalPath, planDir)) {
		return orchestration.ExternalPathEvaluation{
			Code:          orchestration.ScopeErrorForbiddenPath,
			CanonicalPath: eval.CanonicalPath,
		}
	}
	if eval.SuggestedRoot != "" &&
		(isSensitiveCredentialPath(eval.SuggestedRoot) ||
			isProtectedPickedDirectory(eval.SuggestedRoot) ||
			hasProtectedInternalDirSegment(eval.SuggestedRoot, planDir)) {
		// Fall back to the canonical directory itself only if it is safe and distinct;
		// otherwise fail closed as forbidden_path.
		fallback := eval.CanonicalPath
		if isTargetPath && fallback != "" {
			fallback = filepath.Dir(fallback)
		}
		if fallback == "" ||
			orchestration.IsForbiddenExternalWorkspaceDir(fallback) ||
			isSensitiveCredentialPath(fallback) ||
			isProtectedPickedDirectory(fallback) ||
			hasProtectedInternalDirSegment(fallback, planDir) {
			return orchestration.ExternalPathEvaluation{
				Code:          orchestration.ScopeErrorForbiddenPath,
				CanonicalPath: eval.CanonicalPath,
			}
		}
		eval.SuggestedRoot = fallback
	}
	return eval
}
