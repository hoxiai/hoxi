package runner

import (
	"slices"
	"sort"
	"strings"
	"time"
)

// Session class grants back the approval card's "本会话内此类都允许" button.
// Go decides what "this kind" means: the recoverable classes of
// approval_trusted.go that a session may grant (sessionGrantableClasses).
// A destructive request outside them (secret reads, sudo, force pushes,
// process control, git reset/clean, wiping the session root, anything that
// cannot be parsed) gets no grant and keeps asking once per request.
// A protected-file edit gets the same button for that exact file instead
// (approval_file_grants.go).
// Grants live in memory for one session, are listed and revocable with the
// other session grants, and every use is audited with source "grant".

const (
	grantSourceSession = "grant"
	grantKindClass     = "class"
	// grantClassesMetaKey carries the classes a docked request could grant,
	// so the card only offers the button when Go would honour it.
	grantClassesMetaKey   = "hoxiGrantClasses"
	approvalOnceReasonKey = "hoxiApprovalOnceReason"
	maxOpenCodeAsks       = 512
)

// openCodeAsk is an OpenCode request shown to the user, kept so a grant reply
// is judged against the exact request instead of anything the client sends.
type openCodeAsk struct {
	item      map[string]interface{}
	sessionID string
	dir       string
	at        time.Time
}

func isShellPermissionItem(item map[string]interface{}) bool {
	perm := permissionName(item)
	if perm == "bash" {
		return true
	}
	return perm == "tool" && bashToolNames[strings.ToLower(firstString(itemMetadata(item)["tool"]))]
}

// grantableRequestClasses returns the sorted classes a destructive shell
// request needs within dir, or nil when any part of it falls outside the
// grantable classes.
func grantableRequestClasses(item map[string]interface{}, dir string) []string {
	if firstString(itemMetadata(item)[approvalOnceReasonKey]) == approvalSourcePathScope {
		return nil
	}
	if editPermissions[permissionName(item)] {
		return grantableEditFiles(item, dir)
	}
	if classes := grantableRunnerToolEditFiles(item, dir); len(classes) > 0 {
		return classes
	}
	if classes := grantableSSHRequestClasses(item, dir); len(classes) > 0 {
		return classes
	}
	if strings.TrimSpace(dir) == "" || !isShellPermissionItem(item) {
		return nil
	}
	meta := itemMetadata(item)
	if destructive, _ := meta["destructive"].(bool); destructive {
		return nil
	}
	if external, _ := meta["externalDirectory"].(bool); external {
		return nil
	}
	if grantableInlineScriptRequest(item, dir) {
		return []string{recoverClassInlineScript}
	}
	candidates, ok := recoverableCandidates(item, dir)
	if !ok {
		return nil
	}
	classes := map[string]bool{}
	for _, cmd := range candidates {
		if !recoverableCommandClasses(cmd, dir, classes) {
			return nil
		}
	}
	if len(classes) == 0 {
		return nil
	}
	out := make([]string, 0, len(classes))
	for class := range classes {
		if !sessionGrantableClasses[class] {
			return nil
		}
		out = append(out, class)
	}
	sort.Strings(out)
	return out
}

// annotateGrantClasses tells the approval card which classes a grant reply
// would cover; requests outside them carry no annotation and no button.
func annotateGrantClasses(item map[string]interface{}, dir string) {
	classes := grantableRequestClasses(item, dir)
	if len(classes) == 0 {
		return
	}
	meta, _ := item["metadata"].(map[string]interface{})
	if meta == nil {
		meta = map[string]interface{}{}
		item["metadata"] = meta
	}
	meta[grantClassesMetaKey] = classes
}

// classGrantApproves reports whether earlier session grants cover every class
// this request needs.
func (s *Service) classGrantApproves(item map[string]interface{}, sessionID, dir string) bool {
	if strings.TrimSpace(sessionID) == "" {
		return false
	}
	classes := grantableRequestClasses(item, dir)
	return len(classes) > 0 && s.gate.hasClassGrants(sessionID, classes)
}

func (g *approvalGate) addClassGrants(sessionID string, classes []string, source string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.addClassGrantsLocked(sessionID, classes, source)
}

// deliverReplyWithClassGrants atomically delivers reply to pa and persists any
// granted session classes under g.mu so the woken tool goroutine immediately
// observes the new grants on its very next call.
func (g *approvalGate) deliverReplyWithClassGrants(id string, pa *pendingApproval, reply approvalReply, granted []string, source string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pending[id] != pa {
		return false
	}
	if pa.desktopOnce {
		if g.desktopClosed || g.deletingSessions[pa.sid] > 0 || !time.Now().Before(pa.expiresAt) || source != "desktop" ||
			len(granted) != 0 || (reply.Reply != "once" && reply.Reply != "reject") {
			return false
		}
		select {
		case <-pa.callerDone:
			return false
		default:
		}
	}
	if !pa.tryReplyLocked(reply) {
		return false
	}
	if len(granted) > 0 {
		g.addClassGrantsLocked(pa.sid, granted, source)
	}
	return true
}

func (g *approvalGate) addClassGrantsLocked(sessionID string, classes []string, source string) {
	if g.classGrants[sessionID] == nil {
		g.classGrants[sessionID] = make(map[string]ApprovalGrant)
	}
	now := time.Now().UnixMilli()
	for _, class := range classes {
		kind, tool, pattern := grantKindClass, "bash", class
		if isFileGrantClass(class) {
			kind, tool, pattern = grantKindFile, "edit", strings.TrimPrefix(class, fileGrantPrefix)
		} else if isWorkspaceDirGrantClass(class) {
			kind, tool, pattern = grantKindWorkspaceDir, "edit", workspaceDirGrantRoot(class)
		} else if sshKind, target, ok := sshGrantTarget(class); ok {
			kind, tool, pattern = grantKindSSH, "ssh", target
			if sshKind == "profile" {
				tool = "hoxi_data"
			}
		} else if !sessionGrantableClasses[class] {
			continue
		}
		g.classGrants[sessionID][class] = ApprovalGrant{
			ID:        makeGrantID(sessionID, kind, class),
			SessionID: sessionID,
			Kind:      kind,
			Tool:      tool,
			Key:       class,
			Pattern:   pattern,
			Scope:     "session_memory",
			Source:    firstNonEmptyStr(source, "desktop"),
			CreatedAt: now,
		}
	}
}

func (g *approvalGate) hasClassGrants(sessionID string, classes []string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	granted := g.classGrants[sessionID]
	for _, class := range classes {
		if _, ok := granted[class]; !ok {
			return false
		}
	}
	return len(classes) > 0
}

func (g *approvalGate) rememberOpenCodeAsk(id string, ask openCodeAsk) (added bool, evictedID string) {
	if id == "" {
		return false, ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	_, exists := g.openCodeAsks[id]
	if !exists && len(g.openCodeAsks) >= maxOpenCodeAsks {
		oldestID, oldest := "", time.Time{}
		for k, v := range g.openCodeAsks {
			if oldestID == "" || v.at.Before(oldest) {
				oldestID, oldest = k, v.at
			}
		}
		delete(g.openCodeAsks, oldestID)
		evictedID = oldestID
	}
	ask.at = time.Now()
	g.openCodeAsks[id] = ask
	return !exists, evictedID
}

func (g *approvalGate) openCodeAskFor(id string) (openCodeAsk, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ask, ok := g.openCodeAsks[id]
	return ask, ok
}

func (g *approvalGate) forgetOpenCodeAsk(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.openCodeAsks, id)
}

func (g *approvalGate) forgetOpenCodeSessionAsks(sessionIDs map[string]bool) []string {
	if len(sessionIDs) == 0 {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var removed []string
	for id, ask := range g.openCodeAsks {
		if sessionIDs[ask.sessionID] {
			delete(g.openCodeAsks, id)
			removed = append(removed, id)
		}
	}
	return removed
}

// grantClassesForReply validates a grant reply: only the desktop may grant,
// only together with a one-time approval, and only for a request whose
// classes are all grantable. It returns the classes to grant.
func grantClassesForReply(source, reply string, item map[string]interface{}, dir string) ([]string, string) {
	if isRemoteApprovalSource(source) {
		return nil, "session grants are not allowed over a remote connection"
	}
	if reply != "once" {
		return nil, "a session grant must accompany reply \"once\""
	}
	classes := grantableRequestClasses(item, dir)
	if len(classes) == 0 {
		return nil, "this request cannot be allowed for the whole session"
	}
	meta := itemMetadata(item)
	if firstString(meta["nativePatchReason"]) != "" && !slices.Equal(classes, stringList(meta[grantClassesMetaKey])) {
		return nil, "patch file grant no longer matches the targets offered for approval"
	}
	return classes, ""
}

// grantClassesForSessionReply extends grantClassesForReply with session-aware
// workspace-folder write grants for isolated worktree sessions.
func (s *Service) grantClassesForSessionReply(source, reply string, item map[string]interface{}, sessionID, dir string) ([]string, string) {
	if isRemoteApprovalSource(source) {
		return nil, "session grants are not allowed over a remote connection"
	}
	if reply != "once" {
		return nil, "a session grant must accompany reply \"once\""
	}
	classes := grantableRequestClasses(item, dir)
	if len(classes) == 0 && s != nil && strings.TrimSpace(sessionID) != "" {
		if rec, ok := s.effectiveSessionRecord(sessionID); ok {
			classes = s.grantableWorkspaceWriteClasses(rec, item)
		}
	}
	if len(classes) == 0 {
		return nil, "this request cannot be allowed for the whole session"
	}
	meta := itemMetadata(item)
	if firstString(meta["nativePatchReason"]) != "" && !slices.Equal(classes, stringList(meta[grantClassesMetaKey])) {
		return nil, "patch grant no longer matches the targets offered for approval"
	}
	return classes, ""
}
