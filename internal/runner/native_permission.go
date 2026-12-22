package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func (s *Service) nativePermissionHook(rec SessionRecord, asstMsgID string) func(context.Context, NativePermissionRequest) error {
	return func(ctx context.Context, req NativePermissionRequest) error {
		fakeHTTP, _ := http.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
		cred := hookCredential{
			runtime:           string(RuntimeNative),
			sessionID:         rec.ID,
			subagentSessionID: strings.TrimSpace(req.SubagentSessionID),
			messageID:         asstMsgID,
		}
		lowerTool := strings.ToLower(strings.TrimSpace(req.ToolName))

		if !(req.ForceAsk && lowerTool == "task") {
			doomKey := doomLoopScopedKey(rec.ID, cred.subagentSessionID)
			threshold := doomLoopThreshold
			if req.IsRead && isNativeEngineLoopGuardedReadTool(lowerTool) {
				// Let hoxi-agent's stepLoopGuard warn on the 3rd identical read and
				// auto-block on the 4th before interrupting the user with a modal gate.
				threshold = doomLoopThreshold + 1
			}
			if ok, reason := s.gateDoomLoopKeyedWithThreshold(fakeHTTP, cred, doomKey, req.ToolName, req.Input, req.CallID, threshold); !ok {
				return fmt.Errorf("%s", reason)
			}
		}

		args, err := decodeNativePermissionArgs(req.Input)
		if err != nil {
			return err
		}

		effRec := rec
		if latest, ok := s.effectiveSessionRecord(rec.ID); ok {
			effRec = latest
		}
		if reason, denied := sessionDeniedToolReason(effRec, req.ToolName, args); denied {
			return fmt.Errorf("%s", reason)
		}
		if lowerTool == "apply_patch" {
			return s.gateNativePatch(fakeHTTP, cred, effRec, req)
		}
		if reason, denied := sessionToolWriteViolation(effRec, effRec.WorktreePath, req.ToolName, args); denied {
			return fmt.Errorf("%s", reason)
		}
		if lowerTool == "video_read" {
			approved, reason := s.gateExplicitAskToolCall(fakeHTTP, cred, req.ToolName, args, req.CallID)
			if !approved {
				return fmt.Errorf("%s", reason)
			}
			return nil
		}

		if isQuestionToolName(lowerTool) || lowerTool == "todowrite" || lowerTool == "todoread" ||
			lowerTool == "skill" || lowerTool == "goal_report" || lowerTool == "hoxi_computer" {
			if !req.ForceAsk {
				return nil
			}
			approved, reason := s.gateExplicitAskToolCall(fakeHTTP, cred, req.ToolName, args, req.CallID)
			if !approved {
				return fmt.Errorf("%s", reason)
			}
			return nil
		}
		if lowerTool == "hoxi_browser" {
			act := strings.ToLower(strings.TrimSpace(foldedStringArg(args, "action")))
			if !req.ForceAsk && (act == "snapshot" || act == "screenshot" || act == "diagnostics" || act == "wait" ||
				((act == "scroll" || act == "hover" || act == "tab_select") && s.ApprovalPolicy().Mode != ApprovalModeManual)) {
				return nil
			}
			approved, reason := s.gateToolOrExplicitAsk(fakeHTTP, cred, req.ToolName, args, req.CallID, req.ForceAsk || act == "upload")
			if !approved {
				return fmt.Errorf("%s", reason)
			}
			return nil
		}
		if lowerTool == "hoxi_tools" {
			act := strings.ToLower(strings.TrimSpace(foldedStringArg(args, "action")))
			if !req.ForceAsk && (act == "discover" || act == "inspect") {
				return nil
			}
			approved, reason := s.gateToolOrExplicitAsk(fakeHTTP, cred, req.ToolName, args, req.CallID, req.ForceAsk)
			if !approved {
				return fmt.Errorf("%s", reason)
			}
			return nil
		}
		if lowerTool == "hoxi_schedule" {
			act := strings.ToLower(strings.TrimSpace(foldedStringArg(args, "action")))
			if act == "list" || act == "get" {
				if !req.ForceAsk && s.ApprovalPolicy().Mode != ApprovalModeManual {
					return nil
				}
				approved, reason := s.gateToolOrExplicitAsk(fakeHTTP, cred, req.ToolName, args, req.CallID, req.ForceAsk)
				if !approved {
					return fmt.Errorf("%s", reason)
				}
				return nil
			}
			if strings.TrimSpace(rec.ScheduleID) != "" || s.isScheduledTurnActive(rec.ID) {
				return fmt.Errorf("scheduled runs cannot create, modify, or delete scheduled tasks")
			}
			if s.ApprovalPolicy().Mode == ApprovalModeUnattended {
				return fmt.Errorf("scheduled task changes require desktop confirmation and are unavailable in unattended mode")
			}
			approved, reason := s.gateScheduleMutation(fakeHTTP, cred, effRec, args, req.CallID)
			if !approved {
				return fmt.Errorf("%s", reason)
			}
			return nil
		}
		if lowerTool == "hoxi_remote" || lowerTool == "hoxi_data" {
			allowed, forceAsk := s.evaluateDataOrRemoteToolCall(lowerTool, args, req.ForceAsk)
			if allowed {
				return nil
			}
			approved, reason := s.gateToolOrExplicitAsk(fakeHTTP, cred, req.ToolName, args, req.CallID, forceAsk)
			if !approved {
				return fmt.Errorf("%s", reason)
			}
			return nil
		}
		if lowerTool == "hoxi_music" || lowerTool == "hoxi_sound" {
			// As with computer use, execution has its own mandatory desktop
			// gate, after the host resolves the actual model and price.
			cloud, _ := foldedArg(args, "cloud")
			return s.CheckAudioSession(rec.ID, effRec.WorktreePath, lowerTool, foldedStringArg(args, "outputPath"), cloud == true)
		}
		if lowerTool == "hoxi_image" || lowerTool == "hoxi_video" || lowerTool == "hoxi_speech" {
			if !req.ForceAsk && s.nativeImageCallAutoAllowed(effRec, args) {
				return nil
			}
			approved, reason := s.gateToolOrExplicitAsk(fakeHTTP, cred, req.ToolName, args, req.CallID, req.ForceAsk)
			if !approved {
				return fmt.Errorf("%s", reason)
			}
			return nil
		}
		if lowerTool == "mcp_list_tools" {
			if !req.ForceAsk && s.ApprovalPolicy().Mode != ApprovalModeManual {
				return nil
			}
			approved, reason := s.gateToolOrExplicitAsk(fakeHTTP, cred, req.ToolName, args, req.CallID, req.ForceAsk)
			if !approved {
				return fmt.Errorf("%s", reason)
			}
			return nil
		}
		if lowerTool == "webfetch" || lowerTool == "websearch" || lowerTool == "mcp_call_tool" {
			if lowerTool == "mcp_call_tool" {
				if blocked, reason := s.checkMCPGuard(foldedStringArg(args, "server"), foldedStringArg(args, "tool")); blocked {
					return fmt.Errorf("%s", reason)
				}
			}
			approved, reason := s.gateToolOrExplicitAsk(fakeHTTP, cred, req.ToolName, args, req.CallID, req.ForceAsk)
			if !approved {
				return fmt.Errorf("%s", reason)
			}
			return nil
		}
		if lowerTool == "bash" {
			act := ""
			if rawAct, exists := foldedArg(args, "action"); exists && rawAct != nil {
				sAct, ok := rawAct.(string)
				if !ok {
					return fmt.Errorf("invalid bash action type")
				}
				act = strings.ToLower(strings.TrimSpace(sAct))
			}
			switch act {
			case "", "run":
				cmd := ""
				if rawCmd, exists := foldedArg(args, "command"); exists && rawCmd != nil {
					sCmd, ok := rawCmd.(string)
					if !ok {
						return fmt.Errorf("invalid bash command type")
					}
					cmd = sCmd
				}
				cwd := strings.TrimSpace(firstNonEmptyStr(foldedStringArg(args, "workdir", "cwd"), effRec.WorktreePath))
				approved, reason := s.gateCommand(fakeHTTP, cred, effRec, approvalAsk{
					command: cmd, cwd: cwd, callID: req.CallID, source: string(RuntimeNative), forceAsk: req.ForceAsk,
				})
				if !approved {
					return fmt.Errorf("%s", reason)
				}
				return nil
			case "output", "list":
				if !req.ForceAsk {
					return nil
				}
				approved, reason := s.gateExplicitAskToolCall(fakeHTTP, cred, req.ToolName, args, req.CallID)
				if !approved {
					return fmt.Errorf("%s", reason)
				}
				return nil
			case "stop":
				procID := strings.TrimSpace(foldedStringArg(args, "procId"))
				pol, _ := s.policy.get()
				if !req.ForceAsk && pol.Mode != ApprovalModeManual && s.bgProcs != nil && s.bgProcs.owns(rec.ID, procID) {
					s.recordRunnerApprovalAudit(cred, map[string]interface{}{
						"permission": "bash",
						"metadata":   map[string]interface{}{"tool": "bash", "command": "stop " + procID, "cwd": effRec.WorktreePath},
					}, "once", approvalReply{Reply: "once", Source: approvalSourceOwnProcess})
					return nil
				}
				approved, reason := s.gateExplicitAskToolCall(fakeHTTP, cred, req.ToolName, args, req.CallID)
				if !approved {
					return fmt.Errorf("%s", reason)
				}
				return nil
			default:
				return fmt.Errorf("unsupported bash action %q", act)
			}
		}
		if req.ForceAsk && !isNativeEditToolName(lowerTool) {
			approved, reason := s.gateExplicitAskToolCall(fakeHTTP, cred, req.ToolName, args, req.CallID)
			if !approved {
				return fmt.Errorf("%s", reason)
			}
			return nil
		}
		readRoots, writeRoots, _ := s.sessionWorkspaceRootsWithGrants(effRec)
		matchedToolRoot := effRec.WorktreePath
		if req.IsRead && !req.ForceAsk {
			scope := resolveReadToolScope(effRec.WorktreePath, readRoots, lowerTool, args)
			if scope.inReadRoot {
				matchedToolRoot = scope.matchedRoot
			}
			protectedCodeIdx := lowerTool == "hoxi_code_index" && scope.target != "" && (!scope.inReadRoot || isProtectedWorktreePath(scope.matchedRoot, scope.target))
			if !protectedCodeIdx && isSafeReadScope(scope) {
				return nil
			}
		} else if isNativeEditToolName(lowerTool) {
			if target := resolveHookToolPath(effRec.WorktreePath, args); target != "" {
				if root, inWriteRoot := matchSessionRoot(writeRoots, target); inWriteRoot {
					matchedToolRoot = root
				}
				if !req.ForceAsk && s.hookEditAutoApproved(cred, effRec, effRec.WorktreePath, req.ToolName, args, target, string(RuntimeNative)) {
					leasePaths := resolveAllHookToolPaths(effRec.WorktreePath, req.ToolName, args, target)
					if ok, leaseReason := s.acquireNativeSubagentFileLeases(ctx, rec.ID, cred.subagentSessionID, leasePaths); !ok {
						return fmt.Errorf("%s", leaseReason)
					}
					return nil
				}
			}
		}
		approved, reason := s.gateNativeToolCall(fakeHTTP, cred, effRec, req.ToolName, args, req.CallID, matchedToolRoot, req.ForceAsk)
		if !approved {
			return fmt.Errorf("%s", reason)
		}
		if !req.IsRead && isNativeEditToolName(lowerTool) {
			if target := resolveHookToolPath(effRec.WorktreePath, args); target != "" {
				leasePaths := resolveAllHookToolPaths(effRec.WorktreePath, req.ToolName, args, target)
				if ok, leaseReason := s.acquireNativeSubagentFileLeases(ctx, rec.ID, cred.subagentSessionID, leasePaths); !ok {
					return fmt.Errorf("%s", leaseReason)
				}
			}
		}
		return nil
	}
}

func resolveAllHookToolPaths(baseDir, tool string, args map[string]interface{}, primary string) []string {
	seen := make(map[string]struct{}, 4)
	out := make([]string, 0, 4)
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if _, ok := seen[p]; ok {
			return
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	add(primary)
	for _, raw := range allHookToolPathsForTool(tool, args) {
		add(resolveHookToolPath(baseDir, map[string]interface{}{"path": raw}))
	}
	return out
}

func isNativeEditToolName(lowerTool string) bool {
	return lowerTool == "write" || lowerTool == "edit" || lowerTool == "multiedit" || lowerTool == "multi_edit" || editToolNames[lowerTool]
}

func (s *Service) gateToolOrExplicitAsk(r *http.Request, cred hookCredential, tool string, args map[string]interface{}, callID string, forceAsk bool) (bool, string) {
	if forceAsk {
		return s.gateExplicitAskToolCall(r, cred, tool, args, callID)
	}
	return s.gateToolCall(r, cred, tool, args, callID)
}

func (s *Service) gateNativeToolCall(
	r *http.Request,
	cred hookCredential,
	rec SessionRecord,
	tool string,
	args map[string]interface{},
	callID, matchedRoot string,
	forceAsk bool,
) (bool, string) {
	baseRoot := firstNonEmptyStr(strings.TrimSpace(matchedRoot), rec.WorktreePath)
	key := hookToolGrantKey(tool, args)
	targetPath, _, destructive, externalDir := s.inspectHookToolRiskIn(cred.sessionID, tool, baseRoot, args)
	if targetPath != "" {
		readRoots, writeRoots := s.sessionWorkspaceRoots(rec)
		roots := writeRoots
		lowerTool := strings.ToLower(strings.TrimSpace(tool))
		if readToolNames[lowerTool] && !editToolNames[lowerTool] {
			roots = readRoots
		}
		if root, ok := matchSessionRoot(roots, targetPath); ok {
			baseRoot = root
			if allHookToolPathsInRoots(baseRoot, roots, tool, args) {
				externalDir = false
			}
			if editToolNames[lowerTool] && isProtectedWorktreePath(root, targetPath) {
				destructive = true
			}
		}
	}
	if !forceAsk && !destructive && s.gate.hasToolAlways(cred.sessionID, key) {
		return true, ""
	}
	id := runnerPermissionID + randomHex(12)
	pretty, _ := json.MarshalIndent(args, "", "  ")
	meta := map[string]interface{}{
		"tool":   tool,
		"args":   string(pretty),
		"source": string(RuntimeNative),
	}
	if forceAsk {
		meta["explicitAsk"] = true
		meta["explicitAskOnceOnly"] = true
	}
	if baseRoot != "" {
		meta["cwd"] = baseRoot
	}
	if targetPath != "" {
		meta["filepath"] = targetPath
	}
	if destructive {
		meta["destructive"] = true
	}
	if externalDir {
		meta["externalDirectory"] = true
	}
	if desc := firstNonEmptyStr(firstString(args["toolSummary"], args["description"], args["Action"]), summarizeHookToolAction(tool, args)); desc != "" {
		meta["description"] = desc
	}
	alwaysPatterns := []string{tool}
	if forceAsk {
		alwaysPatterns = []string{}
	}
	permReq := map[string]interface{}{
		"id":         id,
		"sessionID":  cred.sessionID,
		"permission": "tool",
		"patterns":   []string{tool},
		"metadata":   meta,
		"always":     alwaysPatterns,
		"tool": map[string]interface{}{
			"messageID": cred.messageID,
			"callID":    callID,
		},
	}
	stampSubagentOrigin(permReq, cred.subagentSessionID)
	if s.ApprovalPolicy().Mode == ApprovalModeUnattended {
		if allow, category := unattendedDecision(permReq, baseRoot); !allow && category != "" {
			s.recordUnattendedDeny(cred, permReq, category)
			return false, unattendedDenyReason(category)
		}
		if forceAsk {
			s.recordUnattendedDeny(cred, permReq, unattendedCategoryTool)
			return false, unattendedDenyReason(unattendedCategoryTool)
		}
		if unattendedIsolated(rec) && s.policyApprovesIsolated(permReq, baseRoot, true) {
			s.recordPolicyApproval(cred, permReq)
			s.noteTurn(cred.sessionID, "allow")
			return true, ""
		}
	}
	lowerToolName := strings.ToLower(strings.TrimSpace(tool))
	isTrustedTempEdit := !forceAsk && s.ApprovalPolicy().Mode == ApprovalModeTrusted && !destructive &&
		!isIsolatedWorktree(rec.WorktreePath) && rec.SandboxModeValue() != "worktree" &&
		isTempPathArg(targetPath)
	isExternalEdit := externalDir && editToolNames[lowerToolName] && !isTrustedTempEdit
	if isExternalEdit {
		extScope, sibRoot := s.externalEditScopeMetadata(rec, targetPath, stringList(args["paths"]))
		meta["externalEditScope"] = extScope
		if sibRoot != "" {
			meta["workspaceFolderRoot"] = sibRoot
		}
	}
	if !forceAsk && !isExternalEdit {
		if approved, viaExemption, cats := s.policyApprovesDetail(permReq, baseRoot); approved {
			s.recordPolicyDecisionApproval(cred, permReq, viaExemption, cats)
			return true, ""
		}
	}
	if !forceAsk && (s.classGrantApproves(permReq, cred.sessionID, baseRoot) || s.workspaceDirGrantApproves(rec, permReq)) {
		s.recordRunnerApprovalAudit(cred, permReq, "once", approvalReply{Reply: "once", Source: grantSourceSession})
		return true, ""
	}
	s.annotateSessionGrantClasses(permReq, baseRoot)
	s.annotateWorkspaceWriteGrantClasses(rec, permReq)
	answer := s.awaitReply(r, cred, id, permReq)
	switch answer.Reply {
	case "always":
		if !forceAsk && !destructive && firstString(meta["externalEditScope"]) == "" {
			s.gate.addToolAlways(cred.sessionID, key, tool, summarizeToolGrantPattern(tool, args), answer.Source)
		}
		return true, ""
	case "once":
		return true, ""
	}
	reason := "The user rejected the " + tool + " call in Hoxi"
	if msg := strings.TrimSpace(answer.Message); msg != "" {
		reason += ": " + msg
	}
	return false, reason
}

func (s *Service) gateScheduleMutation(
	r *http.Request,
	cred hookCredential,
	rec SessionRecord,
	args map[string]interface{},
	callID string,
) (bool, string) {
	id := runnerPermissionID + randomHex(12)
	pretty, _ := json.MarshalIndent(args, "", "  ")
	act := strings.ToLower(strings.TrimSpace(foldedStringArg(args, "action")))
	if act == "" {
		act = "mutate"
	}
	name := strings.TrimSpace(foldedStringArg(args, "name", "id"))
	summary := "hoxi_schedule " + act
	if name != "" {
		summary += ": " + name
	}
	if cronExpr := strings.TrimSpace(foldedStringArg(args, "cron")); cronExpr != "" {
		summary += " (" + cronExpr + ")"
	} else if rawIV, ok := foldedArg(args, "intervalMinutes"); ok {
		if iv, ok := rawIV.(float64); ok && iv > 0 {
			summary += fmt.Sprintf(" (every %dm)", int(iv))
		}
	}
	meta := map[string]interface{}{
		"tool":        "hoxi_schedule",
		"action":      act,
		"args":        string(pretty),
		"source":      string(RuntimeNative),
		"destructive": true,
		"desktopOnly": true,
		"description": summary,
	}
	if rec.WorktreePath != "" {
		meta["cwd"] = rec.WorktreePath
	}
	permReq := map[string]interface{}{
		"id":         id,
		"sessionID":  cred.sessionID,
		"permission": "hoxi_schedule",
		"patterns":   []string{summary},
		"always":     []string{},
		"metadata":   meta,
		"tool": map[string]interface{}{
			"messageID": cred.messageID,
			"callID":    callID,
		},
	}
	answer := s.awaitReply(r, cred, id, permReq)
	if answer.Reply == "once" {
		return true, ""
	}
	reason := "The user rejected the scheduled task change in Hoxi"
	if msg := strings.TrimSpace(answer.Message); msg != "" {
		reason += ": " + msg
	}
	return false, reason
}

// gateExplicitAskToolCall enforces an explicit per-tool or per-agent "ask"
// policy (such as permission.task=ask) so general smart/auto/trusted modes
// cannot silently auto-approve it without user confirmation.
func (s *Service) gateExplicitAskToolCall(r *http.Request, cred hookCredential, tool string, args map[string]interface{}, callID string) (bool, string) {
	key := hookToolGrantKey(tool, args)
	isVideoRead := strings.EqualFold(tool, "video_read")
	isProdSSH := s.isProductionSSHDataCall(tool, args)
	isBrowserUpload := isHoxiBrowserUploadCall(tool, args)
	oneShot := isVideoRead || isProdSSH || isBrowserUpload
	targetPath, worktree, destructive, externalDir := s.inspectHookToolRiskIn(cred.sessionID, tool, "", args)
	if !oneShot && !destructive && !externalDir && s.gate.hasToolAlways(cred.sessionID, key) {
		return true, ""
	}
	id := runnerPermissionID + randomHex(12)
	pretty, _ := json.MarshalIndent(args, "", "  ")
	meta := map[string]interface{}{
		"tool":        tool,
		"args":        string(pretty),
		"source":      firstNonEmptyStr(cred.runtime, string(RuntimeNative)),
		"explicitAsk": true,
	}
	if worktree != "" {
		meta["cwd"] = worktree
	}
	if targetPath != "" {
		meta["filepath"] = targetPath
	}
	if destructive {
		meta["destructive"] = true
	}
	if externalDir {
		meta["externalDirectory"] = true
	}
	if desc := firstNonEmptyStr(firstString(args["toolSummary"], args["description"], args["Action"]), summarizeHookToolAction(tool, args)); desc != "" {
		meta["description"] = desc
	}
	if rec, ok := s.store.Meta(cred.sessionID); ok && strings.TrimSpace(rec.ExternalID) != "" {
		meta["externalID"] = rec.ExternalID
	}
	permReq := map[string]interface{}{
		"id":         id,
		"sessionID":  cred.sessionID,
		"permission": "tool",
		"patterns":   []string{tool},
		"metadata":   meta,
		"always":     []string{tool},
		"tool": map[string]interface{}{
			"messageID": cred.messageID,
			"callID":    callID,
		},
	}
	if isVideoRead {
		permReq["permission"] = "video_read"
		permReq["always"] = []string{}
		meta["desktopOnly"] = true
	} else if isProdSSH {
		permReq["always"] = []string{}
		meta["productionSSH"] = true
	} else if isBrowserUpload {
		permReq["always"] = []string{}
	}
	stampSubagentOrigin(permReq, cred.subagentSessionID)
	if s.ApprovalPolicy().Mode == ApprovalModeUnattended {
		s.recordUnattendedDeny(cred, permReq, unattendedCategoryTool)
		return false, unattendedDenyReason(unattendedCategoryTool)
	}
	answer := s.awaitReply(r, cred, id, permReq)
	switch answer.Reply {
	case "always":
		if isVideoRead {
			return false, "video read requires one-time approval"
		}
		if isProdSSH {
			return false, "production SSH calls require one-time approval"
		}
		if isBrowserUpload {
			return false, "browser file upload requires one-time approval"
		}
		if !destructive && !externalDir && !isDestructivePermissionRequest(permReq) {
			s.gate.addToolAlways(cred.sessionID, key, tool, summarizeToolGrantPattern(tool, args), answer.Source)
		}
		return true, ""
	case "once":
		if isVideoRead && answer.Source != "desktop" {
			return false, "video read requires desktop confirmation"
		}
		return true, ""
	}
	reason := "The user rejected the " + tool + " call in Hoxi"
	if msg := strings.TrimSpace(answer.Message); msg != "" {
		reason += ": " + msg
	}
	return false, reason
}

// sessionWorkspaceRoots returns the directories a session may read and write
// without an external-directory boundary. In local mode all folders configured
// on the workspace project are writable; in isolated worktree mode writes stay
// strictly inside rec.WorktreePath (plus any sibling workspace folder explicitly
// granted via workspace-dir:<root> for this session) while sibling workspace
// folders remain readable.
func (s *Service) sessionWorkspaceRoots(rec SessionRecord) (readRoots, writeRoots []string) {
	readRoots, writeRoots, _ = s.sessionWorkspaceRootsWithGrants(rec)
	return readRoots, writeRoots
}

func (s *Service) sessionWorkspaceRootsWithGrants(rec SessionRecord) (readRoots, writeRoots, grantedWriteRoots []string) {
	seenRead := make(map[string]bool)
	seenWrite := make(map[string]bool)
	addRead := func(dir string) {
		dir = filepath.Clean(strings.TrimSpace(dir))
		if dir == "" || dir == "." {
			return
		}
		key := normalizeComparePath(dir)
		if key == "" || seenRead[key] {
			return
		}
		seenRead[key] = true
		readRoots = append(readRoots, dir)
	}
	addWrite := func(dir string) {
		dir = filepath.Clean(strings.TrimSpace(dir))
		if dir == "" || dir == "." {
			return
		}
		key := normalizeComparePath(dir)
		if key == "" || seenWrite[key] {
			return
		}
		seenWrite[key] = true
		writeRoots = append(writeRoots, dir)
		addRead(dir)
	}

	if strings.TrimSpace(rec.WorktreePath) != "" {
		addWrite(rec.WorktreePath)
	}
	if s != nil && strings.TrimSpace(rec.ID) != "" {
		if bundle, bErr := s.ResolveSessionBundle(rec.ID, rec.WorktreePath); bErr == nil {
			for _, dir := range bundle.ReadOnlyExecRoots {
				addRead(dir)
			}
			for _, dir := range bundle.ExtraSkillDirs {
				addRead(dir)
			}
		}
	}
	if s == nil || s.projectResolver == nil || strings.TrimSpace(rec.ProjectID) == "" {
		return readRoots, writeRoots, grantedWriteRoots
	}
	if rec.WorktreeWritesOnly {
		for _, root := range s.configuredIsolatedSiblingRoots(rec) {
			addRead(root)
		}
		return readRoots, writeRoots, grantedWriteRoots
	}
	projID := strings.TrimSpace(rec.ProjectID)
	if live, ok := s.canonicalProjectID(projID); ok && live != "" {
		projID = live
	}
	isolated := isIsolatedSessionRecord(rec)
	projDirKey := normalizeComparePath(rec.ProjectDir)
	for _, rawRoot := range s.projectResolver.ProjectRoots(projID) {
		root := strings.TrimSpace(rawRoot)
		if root == "" {
			continue
		}
		st, err := os.Stat(root)
		if err != nil || !st.IsDir() {
			continue
		}
		if isolated {
			if projDirKey != "" && normalizeComparePath(root) == projDirKey {
				continue
			}
			addRead(root)
		} else {
			addWrite(root)
		}
	}
	if isolated {
		for _, grantedRoot := range s.sessionGrantedSiblingRoots(rec) {
			addWrite(grantedRoot)
			grantedWriteRoots = append(grantedWriteRoots, grantedRoot)
		}
	}
	return readRoots, writeRoots, grantedWriteRoots
}

func matchSessionRoot(roots []string, target string) (string, bool) {
	if strings.TrimSpace(target) == "" {
		return "", false
	}
	best := ""
	for _, root := range roots {
		if pathWithin(root, target) && len(root) > len(best) {
			best = root
		}
	}
	return best, best != ""
}

func (s *Service) policyApprovesRootEdit(rootDir, absTarget string) bool {
	target := absTarget
	if rootDir != "" {
		if rel, ok := relWithinBase(rootDir, absTarget); ok {
			target = rel
		} else if realRoot, okR := resolvePathWithSymlinks(rootDir, 0); okR {
			if realTarget, okT := resolvePathWithSymlinks(absTarget, 0); okT {
				if rel, ok := relWithinBase(realRoot, realTarget); ok {
					target = rel
				}
			}
		}
	}
	return s.policyApproves(map[string]interface{}{"permission": "edit", "patterns": []string{target}}, rootDir)
}

// grantableRunnerToolEditFiles enables "本会话内允许改此文件" (file:<abs>) on
// runner/native structured edit requests targeting grantable protected files
// (such as .agents/skills/*, .hoxi/skills/*, .vscode/settings.json) while
// refusing secrets, .git, .opencode, .claude, .gemini, hoxi.json, hooks, and /etc.
func grantableRunnerToolEditFiles(item map[string]interface{}, dir string) []string {
	dir = filepath.Clean(strings.TrimSpace(dir))
	if !filepath.IsAbs(dir) || permissionName(item) != "tool" {
		return nil
	}
	meta := itemMetadata(item)
	if explicit, _ := meta["explicitAsk"].(bool); explicit {
		return nil
	}
	if ext, _ := meta["externalDirectory"].(bool); ext {
		return nil
	}
	toolObj, _ := item["tool"].(map[string]interface{})
	toolName := strings.ToLower(strings.TrimSpace(firstString(meta["tool"], toolObj["name"])))
	if !editToolNames[toolName] || !isDestructivePermissionRequest(item) {
		return nil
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
		if toolName == "apply_patch" {
			for _, t := range extractNativePatchTargets(dir, parsedArgs) {
				raw = append(raw, t)
			}
		}
	}
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	hasProtected := false
	for _, p := range raw {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" || strings.HasPrefix(trimmed, "~") || strings.ContainsAny(trimmed, "*?[\x00\n") {
			return nil
		}
		joined := trimmed
		if !filepath.IsAbs(joined) {
			joined = filepath.Join(dir, joined)
		}
		joined = filepath.Clean(joined)
		resolved, ok := resolvePathWithSymlinks(joined, 0)
		if !ok || !filepath.IsAbs(resolved) || !pathWithin(dir, resolved) {
			return nil
		}
		for _, cand := range []string{trimmed, joined, resolved} {
			if fileGrantRefused(cand) {
				return nil
			}
		}
		if isProtectedWorktreePath(dir, resolved) {
			hasProtected = true
		}
		if cls := fileGrantPrefix + resolved; !seen[cls] {
			seen[cls] = true
			out = append(out, cls)
		}
	}
	if !hasProtected {
		return nil
	}
	sort.Strings(out)
	return out
}
