package runner

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/runner/shellpolicy"
)

// A native patch is one atomic edit. An ordinary first file must not hide a
// later protected file, a move destination or a target in another checkout.
func (s *Service) gateNativePatch(r *http.Request, cred hookCredential, rec SessionRecord, req NativePermissionRequest) error {
	if req.PatchBody == "" || len(req.PatchTargets) == 0 || len(req.PatchRealTargets) != len(req.PatchTargets) || rec.WorktreePath == "" {
		return fmt.Errorf("apply_patch has no verified patch body or workspace targets")
	}
	pol := s.ApprovalPolicy()
	realWorktree, _ := resolvePathWithSymlinks(rec.WorktreePath, 0)
	tempWorktreeParent := ""
	if realWorktree != "" {
		if parent := filepath.Dir(realWorktree); isTempPathArg(parent) {
			tempWorktreeParent = parent
		}
	}
	allowTrustedTemp := pol.Mode == ApprovalModeTrusted &&
		!isIsolatedSessionRecord(rec) && !rec.HasPathScope() && !rec.CommandSandbox && !req.ForceAsk
	_, roots, grantedWriteRoots := s.sessionWorkspaceRootsWithGrants(rec)
	var external, protected, secret, policy string
	grantableProtected := true
	usedGrantedSibling := false
	resolved := make([]string, len(req.PatchTargets))
	for i, target := range req.PatchTargets {
		real, ok := resolvePathWithSymlinks(target, 0)
		if !ok || !filepath.IsAbs(target) || !filepath.IsAbs(real) || real != req.PatchRealTargets[i] {
			return fmt.Errorf("apply_patch target could not be resolved: %q", target)
		}
		resolved[i] = real
		if why, denied := sessionWriteTargetViolation(rec, rec.WorktreePath, target); denied {
			return fmt.Errorf("%s", why)
		}
		root, inRoot := matchSessionRoot(roots, target)
		// Check the captured destination itself, not just a second lookup of
		// the user-facing path, which may be a mutable alias.
		realRoot := ""
		if inRoot {
			realRoot, ok = resolvePathWithSymlinks(root, 0)
			_, inside := relWithinBase(realRoot, real)
			inRoot = ok && inside
		}
		lexUnderRoot := false
		if !inRoot {
			for _, candidateRoot := range roots {
				if _, okLex := relWithinBase(candidateRoot, target); okLex {
					lexUnderRoot = true
					break
				}
				if resolvedRoot, okR := resolvePathWithSymlinks(candidateRoot, 0); okR {
					if _, okLex := relWithinBase(resolvedRoot, target); okLex {
						lexUnderRoot = true
						break
					}
				}
			}
		}
		isTrustedTemp := !inRoot && !lexUnderRoot && allowTrustedTemp &&
			!strings.ContainsAny(target, "*?") && !strings.ContainsAny(real, "*?") &&
			isTempPathArg(target) && isTempPathArg(real) &&
			(tempWorktreeParent == "" || !pathWithin(tempWorktreeParent, real))
		if !inRoot && !isTrustedTemp {
			external = target
		} else if inRoot {
			if _, viaGrant := matchSessionRoot(grantedWriteRoots, real); viaGrant {
				usedGrantedSibling = true
			}
		}
		switch {
		case isSecretFilePath(target) || isSecretFilePath(real):
			secret = target
		case isSensitiveExternalPath(target) || isSensitiveExternalPath(real) ||
			(inRoot && isProtectedWorktreePath(root, target)) ||
			(isTrustedTemp && (isProtectedRelPath(target) || isProtectedRelPath(real))):
			protected = target
			grantableProtected = grantableProtected && inRoot && isProtectedWorktreePath(root, target) && !isSensitiveExternalReadPath(real) && !fileGrantRefused(real)
		case inRoot:
			if !s.policyApprovesRootEdit(realRoot, real) {
				policy = target
			} else if _, okLex := relWithinBase(root, target); okLex && !s.policyApprovesRootEdit(root, target) {
				policy = target
			}
		case isTrustedTemp:
			if !s.policyApprovesRootEdit(filepath.Dir(real), real) {
				policy = target
			}
		}
	}
	exemptsPatchRemove := pol.ExemptsHighRisk(shellpolicy.HighRiskExemptionDestructiveDelete)
	unattendedInWorktreeRemove := pol.Mode == ApprovalModeUnattended && unattendedIsolated(rec)
	usedExemptionRemove := false
	reason, blocked := "", ""
	switch {
	case secret != "":
		reason, blocked = "patch_secret", secret
	case protected != "":
		reason, blocked = "patch_protected", protected
	case external != "":
		reason, blocked = "patch_external", external
	case req.PatchRemoves && ((pol.Mode != ApprovalModeTrusted && !exemptsPatchRemove && !unattendedInWorktreeRemove) || req.ForceAsk || policy != ""):
		reason = "patch_remove"
	case req.ForceAsk || policy != "":
		reason, blocked = "patch_policy", policy
	default:
		if req.PatchRemoves && pol.Mode != ApprovalModeTrusted && !unattendedInWorktreeRemove && exemptsPatchRemove {
			usedExemptionRemove = true
		}
		if ok, leaseReason := s.acquireNativeSubagentFileLeases(r.Context(), rec.ID, cred.subagentSessionID, req.PatchTargets); !ok {
			return fmt.Errorf("%s", leaseReason)
		}
		if usedExemptionRemove {
			s.recordPolicyDecisionApproval(cred, map[string]interface{}{
				"id":         runnerPermissionID + randomHex(12),
				"permission": "edit",
				"patterns":   req.PatchTargets,
				"metadata": map[string]interface{}{
					"source": string(RuntimeNative),
					"tool":   "apply_patch",
					"cwd":    rec.WorktreePath,
				},
			}, true, []string{shellpolicy.HighRiskExemptionDestructiveDelete})
		} else if usedGrantedSibling {
			s.recordRunnerApprovalAudit(cred, map[string]interface{}{
				"id":         runnerPermissionID + randomHex(12),
				"permission": "edit",
				"patterns":   req.PatchTargets,
				"metadata": map[string]interface{}{
					"source": string(RuntimeNative),
					"tool":   "apply_patch",
					"cwd":    rec.WorktreePath,
				},
			}, "once", approvalReply{Reply: "once", Source: grantSourceSession})
		}
		return nil
	}
	meta := map[string]interface{}{
		"source": string(RuntimeNative), "tool": "apply_patch", "cwd": rec.WorktreePath,
		"nativePatchReason": reason, "filepath": blocked, "args": map[string]interface{}{"patch": req.PatchBody},
		"patchRemoves": req.PatchRemoves,
	}
	id := runnerPermissionID + randomHex(12)
	item := map[string]interface{}{
		"id": id, "sessionID": rec.ID, "permission": "edit", "metadata": meta,
		"patterns": req.PatchTargets, "always": []string{}, "hoxiCategory": reason,
		"tool": map[string]interface{}{"messageID": cred.messageID, "callID": req.CallID},
	}
	stampSubagentOrigin(item, cred.subagentSessionID)
	// Only protected-file edits may reuse existing exact-file grants. All other
	// reasons require a fresh reply. Never turn a patch body into a wildcard.
	fileGrant := reason == "patch_protected" && grantableProtected && external == "" && policy == "" && !req.ForceAsk && !req.PatchRemoves
	meta["destructive"] = req.PatchRemoves || secret != "" || (protected != "" && !fileGrant)
	if external != "" {
		meta["externalDirectory"] = true
		if reason == "patch_external" {
			if isIsolatedSessionRecord(rec) {
				meta["patchWorkspace"] = "isolated"
				extScope, sibRoot := s.externalEditScopeMetadata(rec, "", req.PatchTargets)
				meta["externalEditScope"] = extScope
				if sibRoot != "" {
					meta["workspaceFolderRoot"] = sibRoot
				}
			} else if !rec.HasPathScope() {
				meta["patchWorkspace"] = "local"
				meta["externalEditScope"] = "local"
			}
		}
	}
	if s.ApprovalPolicy().Mode == ApprovalModeUnattended {
		category := unattendedCategoryTool
		if external != "" {
			_, category = unattendedDecision(item, rec.WorktreePath)
			if category == "" {
				category = unattendedCategoryTool
			}
		}
		if secret != "" {
			category = shellpolicy.UnattendedCategorySecret
		}
		s.recordUnattendedDeny(cred, item, category)
		return fmt.Errorf("%s", unattendedDenyReason(category))
	}
	if fileGrant {
		if s.classGrantApproves(item, rec.ID, rec.WorktreePath) {
			if ok, leaseReason := s.acquireNativeSubagentFileLeases(r.Context(), rec.ID, cred.subagentSessionID, req.PatchTargets); !ok {
				return fmt.Errorf("%s", leaseReason)
			}
			s.recordRunnerApprovalAudit(cred, item, "once", approvalReply{Reply: "once", Source: grantSourceSession})
			return nil
		}
		annotateGrantClasses(item, rec.WorktreePath)
	} else if reason == "patch_external" && !req.ForceAsk && secret == "" && protected == "" {
		s.annotateWorkspaceWriteGrantClasses(rec, item)
	}
	answer := s.awaitReply(r, cred, id, item)
	if answer.Reply != "once" && answer.Reply != "always" {
		return fmt.Errorf("apply_patch was not approved: %s", answer.Message)
	}
	for i, target := range req.PatchTargets {
		if real, ok := resolvePathWithSymlinks(target, 0); !ok || real != resolved[i] {
			return fmt.Errorf("apply_patch target changed while awaiting approval: %q", target)
		}
	}
	if latest, ok := s.effectiveSessionRecord(rec.ID); ok {
		if why, denied := sessionDeniedToolReason(latest, "apply_patch", nil); denied {
			return fmt.Errorf("%s", why)
		}
		for _, target := range req.PatchTargets {
			if why, denied := sessionWriteTargetViolation(latest, latest.WorktreePath, target); denied {
				return fmt.Errorf("%s", why)
			}
		}
	}
	if ok, leaseReason := s.acquireNativeSubagentFileLeases(r.Context(), rec.ID, cred.subagentSessionID, req.PatchTargets); !ok {
		return fmt.Errorf("%s", leaseReason)
	}
	return nil
}
