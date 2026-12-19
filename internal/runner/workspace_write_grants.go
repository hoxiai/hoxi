package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Session workspace-folder write grants ("workspace-dir:<real-root>") let the
// user approve writes to an explicitly configured sibling workspace folder once
// per isolated worktree session, instead of confirming every file edit while
// preserving branch-sandbox safety boundaries:
//   - Only live sibling folders configured on rec.ProjectID qualify.
//   - The isolated worktree's own primary base checkout (rec.ProjectDir) and
//     any overlapping parent/child folder are NEVER grantable.
//   - Unconfigured external directories, symlinks escaping the folder, secrets,
//     and protected paths (.git, .hoxi, .claude, .agents, hoxi.json, etc.)
//     always keep asking.
//   - Unattended mode, explicit PathScope sessions, CommandSandbox sessions,
//     Manual mode / edit=ask/deny rules, and remote tunnel replies are refused.

const (
	workspaceDirGrantPrefix = "workspace-dir:"
	grantKindWorkspaceDir   = "workspace_dir"
)

func isWorkspaceDirGrantClass(class string) bool {
	return workspaceDirGrantRoot(class) != ""
}

func workspaceDirGrantRoot(class string) string {
	if !strings.HasPrefix(class, workspaceDirGrantPrefix) {
		return ""
	}
	raw := strings.TrimSpace(strings.TrimPrefix(class, workspaceDirGrantPrefix))
	if raw == "" || strings.HasPrefix(raw, "~") || strings.ContainsAny(raw, "*?[\x00\r\n") {
		return ""
	}
	cleaned := filepath.Clean(raw)
	if !filepath.IsAbs(cleaned) || filepath.Dir(cleaned) == cleaned {
		return ""
	}
	return cleaned
}

func isIsolatedSessionRecord(rec SessionRecord) bool {
	return rec.SandboxModeValue() == "worktree" || isIsolatedWorktree(rec.WorktreePath)
}

func isSafeSiblingWorkspaceRoot(realRoot string) bool {
	cleaned := filepath.Clean(strings.TrimSpace(realRoot))
	if cleaned == "" || !filepath.IsAbs(cleaned) || filepath.Dir(cleaned) == cleaned {
		return false
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		if realHome, ok := resolvePathWithSymlinks(home, 0); ok && normalizeComparePath(realHome) == normalizeComparePath(cleaned) {
			return false
		}
		if normalizeComparePath(home) == normalizeComparePath(cleaned) {
			return false
		}
	}
	return !isSensitiveExternalPath(cleaned) && !isSecretFilePath(cleaned)
}

func rootsOverlap(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	if normalizeComparePath(a) == normalizeComparePath(b) {
		return true
	}
	return pathWithin(a, b) || pathWithin(b, a)
}

// configuredIsolatedSiblingRoots returns live, non-overlapping sibling folders
// configured on rec.ProjectID for an isolated worktree session (excluding the
// primary checkout rec.ProjectDir and rec.WorktreePath).
func (s *Service) configuredIsolatedSiblingRoots(rec SessionRecord) []string {
	if s == nil || s.projectResolver == nil || strings.TrimSpace(rec.ProjectID) == "" || !isIsolatedSessionRecord(rec) {
		return nil
	}
	projID := strings.TrimSpace(rec.ProjectID)
	if live, ok := s.canonicalProjectID(projID); ok && live != "" {
		projID = live
	}
	realProjDir := ""
	if strings.TrimSpace(rec.ProjectDir) != "" {
		if rp, ok := resolvePathWithSymlinks(rec.ProjectDir, 0); ok {
			realProjDir = rp
		}
	}
	realWorktree := ""
	if strings.TrimSpace(rec.WorktreePath) != "" {
		if rw, ok := resolvePathWithSymlinks(rec.WorktreePath, 0); ok {
			realWorktree = rw
		}
	}
	seen := make(map[string]bool)
	baseIncluded := false
	var out []string
	for _, rawRoot := range s.projectResolver.ProjectRoots(projID) {
		root := strings.TrimSpace(rawRoot)
		if root == "" {
			continue
		}
		st, err := os.Stat(root)
		if err != nil || !st.IsDir() {
			continue
		}
		realRoot, ok := resolvePathWithSymlinks(root, 0)
		if !ok {
			continue
		}
		if realProjDir != "" && normalizeComparePath(realRoot) == normalizeComparePath(realProjDir) {
			baseIncluded = true
			continue
		}
		if !isSafeSiblingWorkspaceRoot(realRoot) || isIsolatedWorktree(realRoot) {
			continue
		}
		if rootsOverlap(realRoot, rec.ProjectDir) || rootsOverlap(realRoot, realProjDir) ||
			rootsOverlap(realRoot, rec.WorktreePath) || rootsOverlap(realRoot, realWorktree) {
			continue
		}
		key := normalizeComparePath(realRoot)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, realRoot)
	}
	if !baseIncluded {
		return nil // A stale ID must not borrow another repository's attached folders.
	}
	return out
}

// sessionGrantableSiblingRoots returns sibling workspace roots eligible for a
// session-scoped write grant. Unattended, path-scoped, and command-sandboxed
// sessions strictly stay inside rec.WorktreePath.
func (s *Service) sessionGrantableSiblingRoots(rec SessionRecord) []string {
	if s == nil || rec.HasPathScope() || rec.CommandSandbox || s.ApprovalPolicy().Mode == ApprovalModeUnattended {
		return nil
	}
	return s.configuredIsolatedSiblingRoots(rec)
}

func (s *Service) sessionGrantedSiblingRoots(rec SessionRecord) []string {
	if s == nil || s.gate == nil || strings.TrimSpace(rec.ID) == "" {
		return nil
	}
	eligible := s.sessionGrantableSiblingRoots(rec)
	if len(eligible) == 0 {
		return nil
	}
	var granted []string
	for _, root := range eligible {
		if s.gate.hasClassGrants(rec.ID, []string{workspaceDirGrantPrefix + root}) {
			granted = append(granted, root)
		}
	}
	return granted
}

// GrantedSiblingWorkspaceRoots returns the configured sibling workspace roots
// that currently have an active session-scoped write grant for sessionID.
// Returns nil for non-isolated, manual, unattended, path-scoped, or
// command-sandboxed sessions.
func (s *Service) GrantedSiblingWorkspaceRoots(sessionID string) []string {
	if s == nil || s.store == nil || s.ApprovalPolicy().Mode == ApprovalModeManual {
		return nil
	}
	rec, ok := s.effectiveSessionRecord(strings.TrimSpace(sessionID))
	if !ok {
		return nil
	}
	return s.sessionGrantedSiblingRoots(rec)
}

// externalEditScopeMetadata classifies an external edit target for approval card
// explanations ("isolated_workspace_folder", "isolated", or "local") and returns
// the matched configured sibling workspace root when applicable.
func (s *Service) externalEditScopeMetadata(rec SessionRecord, targetPath string, extraPaths []string) (scope, siblingRoot string) {
	if !isIsolatedSessionRecord(rec) {
		return "local", ""
	}
	siblings := s.configuredIsolatedSiblingRoots(rec)
	if len(siblings) == 0 {
		return "isolated", ""
	}
	candidates := make([]string, 0, 1+len(extraPaths))
	if strings.TrimSpace(targetPath) != "" {
		candidates = append(candidates, targetPath)
	}
	candidates = append(candidates, extraPaths...)
	if len(candidates) == 0 {
		return "isolated", ""
	}
	matchedSibling := ""
	matchedAnySibling := false
	for _, raw := range candidates {
		resolved := resolveHookToolPath(rec.WorktreePath, map[string]interface{}{"path": raw})
		if resolved == "" {
			return "isolated", ""
		}
		if rec.WorktreePath != "" && pathWithin(rec.WorktreePath, resolved) {
			continue
		}
		root, ok := matchSessionRoot(siblings, resolved)
		if !ok {
			return "isolated", ""
		}
		if !matchedAnySibling {
			matchedAnySibling = true
			matchedSibling = root
		} else if normalizeComparePath(matchedSibling) != normalizeComparePath(root) {
			matchedSibling = ""
		}
	}
	if !matchedAnySibling {
		return "isolated", ""
	}
	return "isolated_workspace_folder", matchedSibling
}

func isExternalEditPermissionItem(item map[string]interface{}) bool {
	if item == nil {
		return false
	}
	meta := itemMetadata(item)
	if firstString(meta["externalEditScope"]) != "" {
		return true
	}
	ext, _ := meta["externalDirectory"].(bool)
	if !ext {
		return false
	}
	perm := permissionName(item)
	if editPermissions[perm] {
		return true
	}
	if perm == "tool" {
		toolObj, _ := item["tool"].(map[string]interface{})
		toolName := strings.ToLower(strings.TrimSpace(firstString(meta["tool"], toolObj["name"])))
		return editToolNames[toolName]
	}
	return false
}

func extractWorkspaceEditTargets(item map[string]interface{}) (targets []string, isPatch bool, ok bool) {
	meta := itemMetadata(item)
	if patchReason := firstString(meta["nativePatchReason"]); patchReason != "" {
		if patchReason != "patch_external" {
			return nil, true, false
		}
		pats := stringList(item["patterns"])
		if len(pats) == 0 {
			return nil, true, false
		}
		return pats, true, true
	}
	if permissionName(item) != "tool" {
		return nil, false, false
	}
	if ext, _ := meta["externalDirectory"].(bool); !ext {
		return nil, false, false
	}
	toolObj, _ := item["tool"].(map[string]interface{})
	toolName := strings.ToLower(strings.TrimSpace(firstString(meta["tool"], toolObj["name"])))
	if !editToolNames[toolName] || toolName == "apply_patch" {
		return nil, false, false
	}
	var raw []string
	for _, key := range []string{"filepath", "filePath", "path", "target"} {
		raw = append(raw, stringList(meta[key])...)
	}
	var parsedArgs map[string]interface{}
	switch a := meta["args"].(type) {
	case string:
		_ = json.Unmarshal([]byte(a), &parsedArgs)
	case map[string]interface{}:
		parsedArgs = a
	}
	if parsedArgs != nil {
		if p := rawHookToolPath(parsedArgs); p != "" {
			raw = append(raw, p)
		}
		raw = append(raw, stringList(parsedArgs["paths"])...)
	}
	if len(raw) == 0 {
		return nil, false, false
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, p := range raw {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" || strings.ContainsAny(trimmed, "*?[\x00\r\n") {
			return nil, false, false
		}
		if !seen[trimmed] {
			seen[trimmed] = true
			out = append(out, trimmed)
		}
	}
	return out, false, true
}

// grantableWorkspaceWriteClasses returns the sorted workspace-dir:<real-root>
// grant classes that would cover an isolated worktree session's edit or patch
// targeting explicitly configured sibling workspace folders.
func (s *Service) grantableWorkspaceWriteClasses(rec SessionRecord, item map[string]interface{}) []string {
	if s == nil || item == nil {
		return nil
	}
	eligible := s.sessionGrantableSiblingRoots(rec)
	if len(eligible) == 0 {
		return nil
	}
	meta := itemMetadata(item)
	if explicit, _ := meta["explicitAsk"].(bool); explicit {
		return nil
	}
	if firstString(meta[approvalOnceReasonKey]) == approvalSourcePathScope {
		return nil
	}
	if destructive, _ := meta["destructive"].(bool); destructive {
		return nil
	}
	if isDestructivePermissionRequest(item) {
		return nil
	}
	targets, isPatch, ok := extractWorkspaceEditTargets(item)
	if !ok || len(targets) == 0 {
		return nil
	}
	if isPatch {
		if removes, _ := meta["patchRemoves"].(bool); removes && s.ApprovalPolicy().Mode != ApprovalModeTrusted {
			return nil
		}
	}
	realWorktree := ""
	if strings.TrimSpace(rec.WorktreePath) != "" {
		if rw, okRW := resolvePathWithSymlinks(rec.WorktreePath, 0); okRW {
			realWorktree = rw
		}
	}
	seen := make(map[string]bool)
	var classes []string
	for _, rawTarget := range targets {
		trimmed := strings.TrimSpace(rawTarget)
		if trimmed == "" || strings.HasPrefix(trimmed, "~") || strings.ContainsAny(trimmed, "*?[\x00\r\n") {
			return nil
		}
		joined := trimmed
		if !isAbsOrRootedPath(joined) {
			if isPatch || strings.TrimSpace(rec.WorktreePath) == "" {
				return nil
			}
			joined = filepath.Join(rec.WorktreePath, joined)
		}
		joined = filepath.Clean(joined)
		if !filepath.IsAbs(joined) {
			return nil
		}
		resolved, okRes := resolvePathWithSymlinks(joined, 0)
		if !okRes || !filepath.IsAbs(resolved) {
			return nil
		}
		if isSecretFilePath(trimmed) || isSecretFilePath(joined) || isSecretFilePath(resolved) {
			return nil
		}
		if isSensitiveExternalPath(trimmed) || isSensitiveExternalPath(joined) || isSensitiveExternalPath(resolved) {
			return nil
		}
		if realWorktree != "" && pathWithin(rec.WorktreePath, joined) && pathWithin(realWorktree, resolved) {
			if isProtectedWorktreePath(rec.WorktreePath, joined) || isProtectedWorktreePath(realWorktree, resolved) {
				return nil
			}
			if !s.policyApprovesRootEdit(realWorktree, resolved) {
				return nil
			}
			if _, okLex := relWithinBase(rec.WorktreePath, joined); okLex && !s.policyApprovesRootEdit(rec.WorktreePath, joined) {
				return nil
			}
			continue
		}
		sibRoot, inSib := matchSessionRoot(eligible, joined)
		if !inSib || !pathWithin(sibRoot, resolved) {
			return nil
		}
		if isProtectedWorktreePath(sibRoot, joined) || isProtectedWorktreePath(sibRoot, resolved) {
			return nil
		}
		if !s.policyApprovesRootEdit(sibRoot, resolved) {
			return nil
		}
		if _, okLex := relWithinBase(sibRoot, joined); okLex && !s.policyApprovesRootEdit(sibRoot, joined) {
			return nil
		}
		cls := workspaceDirGrantPrefix + sibRoot
		if !seen[cls] {
			seen[cls] = true
			classes = append(classes, cls)
		}
	}
	if len(classes) == 0 {
		return nil
	}
	sort.Strings(classes)
	return classes
}

func (s *Service) annotateWorkspaceWriteGrantClasses(rec SessionRecord, item map[string]interface{}) []string {
	if item == nil {
		return nil
	}
	meta := itemMetadata(item)
	if len(stringList(meta[grantClassesMetaKey])) > 0 {
		return nil
	}
	classes := s.grantableWorkspaceWriteClasses(rec, item)
	if len(classes) == 0 {
		return nil
	}
	rawMeta, _ := item["metadata"].(map[string]interface{})
	if rawMeta == nil {
		rawMeta = map[string]interface{}{}
		item["metadata"] = rawMeta
	}
	rawMeta[grantClassesMetaKey] = classes
	return classes
}

func (s *Service) workspaceDirGrantApproves(rec SessionRecord, item map[string]interface{}) bool {
	if s == nil || s.gate == nil || strings.TrimSpace(rec.ID) == "" {
		return false
	}
	classes := s.grantableWorkspaceWriteClasses(rec, item)
	return len(classes) > 0 && s.gate.hasClassGrants(rec.ID, classes)
}
