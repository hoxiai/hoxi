package runner

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/agyhook"
	"github.com/hoxiai/hoxi/internal/runner/shellpolicy"
)

// Headless runner CLIs cannot prompt, so their PreToolUse hooks call back
// here and block until the user decides. agy runs `hoxi agy-hook`, where only
// `auto_approve` grants permission (docs/antigravity-approval-hook.md);
// Claude Code posts directly through an HTTP hook (claude_hook_gate.go).

const (
	hookPreToolPath     = "/api/hoxi/runner/hook/pretool"
	runnerPermissionID  = "per_rnr_"
	hookDecisionApprove = "auto_approve"
	hookDecisionDeny    = "deny"

	hookToolRunCommand = "run_command"
)

type hookCredential struct {
	runtime           string
	sessionID         string
	subagentSessionID string
	syntheticChild    bool // subagent origin known before its session exists
	sideChatDenyAll   bool // strictly read-only side-chat subprocess; deny every non-passthrough tool
	messageID         string
	waitLimit         time.Duration // optional caller-specific cap on approval wait duration
	// Shared by hook calls using this turn's token. Protected by approvalGate.mu.
	discoveryReadHints map[[sha256.Size]byte]string
}

// approvalAsk is one shell command a runner CLI wants to run, normalized
// from the runtime-specific hook payload.
type approvalAsk struct {
	command     string
	cwd         string
	description string
	callID      string
	source      string
	onceReason  string
	forceAsk    bool
	category    string
	devGrant    developmentGrant
}

type approvalReply struct {
	Reply      string
	Message    string
	Source     string
	Category   string
	GrantScope string
}

type nativeOnDemandTicket struct {
	command string
	profile string
}

type approvalGate struct {
	mu                 sync.Mutex
	baseURL            string
	autoInstall        bool
	tokens             map[[32]byte]hookCredential
	pending            map[string]*pendingApproval
	desktopClosed      bool
	audioJobs          map[*audioJob]struct{} // live requests only, including session-bound CLI calls
	deletingSessions   map[string]int         // only while removing a session and its execution handles
	byCallKey          map[string]*pendingApproval
	dedupWaiters       map[string]int
	questions          map[string]*pendingQuestion
	questionsByCallKey map[string]*pendingQuestion
	resolvedQuestions  map[string]resolvedQuestion
	resolvedQIDs       resolvedQuestionRegistry
	always             map[string]map[string]ApprovalGrant
	toolAlways         map[string]map[string]ApprovalGrant
	classGrants        map[string]map[string]ApprovalGrant // session -> recoverable class
	openCodeAsks       map[string]openCodeAsk              // OpenCode request ID -> request shown to the user
	onDemandTickets    map[string][]nativeOnDemandTicket   // session -> approved one-shot native on-demand profiles
	sessionCreated     map[string]map[string]bool          // session -> canonical paths newly created by this session
	checkpointPaths    map[string]map[string][]string      // session -> callID -> turn-snapshot revert relPaths
	activeBrowserMCP   map[string]int
	browserMCPTickets  map[string][]browserMCPTicket
	activeMediaMCP     map[string]int
	mediaMCPTickets    map[string][]mediaMCPTicket
	waitLimit          time.Duration
	subagentWait       time.Duration // see agySubagentHookWait
}

func newApprovalGate() *approvalGate {
	return &approvalGate{
		tokens:             make(map[[32]byte]hookCredential),
		pending:            make(map[string]*pendingApproval),
		byCallKey:          make(map[string]*pendingApproval),
		dedupWaiters:       make(map[string]int),
		questions:          make(map[string]*pendingQuestion),
		questionsByCallKey: make(map[string]*pendingQuestion),
		resolvedQuestions:  make(map[string]resolvedQuestion),
		always:             make(map[string]map[string]ApprovalGrant),
		toolAlways:         make(map[string]map[string]ApprovalGrant),
		classGrants:        make(map[string]map[string]ApprovalGrant),
		openCodeAsks:       make(map[string]openCodeAsk),
		onDemandTickets:    make(map[string][]nativeOnDemandTicket),
		waitLimit:          agyhook.ClientTimeout - 5*time.Second,
		subagentWait:       agySubagentHookWait,
	}
}

type hookPayload struct {
	ConversationID string   `json:"conversationId"`
	StepIdx        int      `json:"stepIdx"`
	WorkspacePaths []string `json:"workspacePaths"`
	ToolCall       struct {
		Name string                 `json:"name"`
		Args map[string]interface{} `json:"args"`
	} `json:"toolCall"`
}

// SetHookBaseURL records the loopback HTTP origin agy hooks call back to.
func (s *Service) SetHookBaseURL(base string) {
	s.gate.mu.Lock()
	s.gate.baseURL = strings.TrimRight(strings.TrimSpace(base), "/")
	s.gate.mu.Unlock()
}

func (s *Service) hookBaseURL() string {
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()
	return s.gate.baseURL
}

// issueHookCredential mints a per-process credential for one runner turn.
// With no base URL the CLI falls back to its own policy, matching pre-gate
// behavior.
func (s *Service) issueHookCredential(runtime, sessionID, messageID string) (string, string, func()) {
	return s.issueHookCredentialWithOptions(runtime, sessionID, messageID, false)
}

func (s *Service) issueSideChatHookCredential(runtime, sessionID, messageID string) (string, string, func()) {
	return s.issueHookCredentialWithOptions(runtime, sessionID, messageID, true)
}

func (s *Service) issueHookCredentialWithOptions(runtime, sessionID, messageID string, sideChatDenyAll bool) (string, string, func()) {
	g := s.gate
	g.mu.Lock()
	base := g.baseURL
	g.mu.Unlock()
	token := randomHex(32)
	if base == "" || token == "" {
		return "", "", func() {}
	}
	key := sha256.Sum256([]byte(token))
	g.mu.Lock()
	cred := hookCredential{
		runtime:         runtime,
		sessionID:       sessionID,
		messageID:       messageID,
		sideChatDenyAll: sideChatDenyAll,
	}
	if runtime == string(RuntimeAntigravity) && !sideChatDenyAll {
		cred.discoveryReadHints = make(map[[sha256.Size]byte]string)
	}
	g.tokens[key] = cred
	g.mu.Unlock()
	return base, token, func() {
		g.mu.Lock()
		delete(g.tokens, key)
		g.mu.Unlock()
	}
}

// issueHookEnv returns the environment `hoxi agy-hook` reads for one agy turn.
func (s *Service) issueHookEnv(sessionID, messageID string) ([]string, func()) {
	return s.issueHookEnvWithOptions(sessionID, messageID, false)
}

func (s *Service) issueSideChatAgyHookEnv(sessionID, messageID string) ([]string, func()) {
	return s.issueHookEnvWithOptions(sessionID, messageID, true)
}

func (s *Service) issueHookEnvWithOptions(sessionID, messageID string, sideChatDenyAll bool) ([]string, func()) {
	base, token, revoke := s.issueHookCredentialWithOptions(string(RuntimeAntigravity), sessionID, messageID, sideChatDenyAll)
	if base == "" {
		return nil, revoke
	}
	hookBin := ""
	if exe, err := currentHookExecutable(); err == nil && !looksLikeGoTestBinary(exe) {
		hookBin = exe
	}
	return []string{
		agyhook.EnvSessionID + "=" + sessionID,
		agyhook.EnvHookURL + "=" + base + hookPreToolPath,
		agyhook.EnvHookToken + "=" + token,
		agyhook.EnvHookBin + "=" + hookBin,
	}, revoke
}

func (g *approvalGate) lookup(token string) (hookCredential, bool) {
	if token == "" {
		return hookCredential{}, false
	}
	key := sha256.Sum256([]byte(token))
	g.mu.Lock()
	defer g.mu.Unlock()
	cred, ok := g.tokens[key]
	return cred, ok
}

func (s *Service) cancelSessionApprovals(sessionID, reason string) {
	s.cancelApprovals(sessionID, reason, true, true)
}

// A UI review belongs to the session, not to a concurrent CLI/native turn.
// A turn that initiated a review owns its caller context instead.
func (s *Service) finishTurnApprovals(sessionID, reason string) {
	s.cancelApprovals(sessionID, reason, true, false)
}

func (s *Service) cancelPendingSessionApprovals(sessionID, reason string) {
	s.cancelApprovals(sessionID, reason, false, false)
}

func (s *Service) cancelApprovals(sessionID, reason string, clearTickets, includeDesktop bool) {
	s.gate.mu.Lock()
	if includeDesktop {
		s.gate.cancelAudioLocked(sessionID)
	}
	if clearTickets {
		delete(s.gate.onDemandTickets, sessionID)
		delete(s.gate.checkpointPaths, sessionID)
		delete(s.gate.browserMCPTickets, sessionID)
		delete(s.gate.mediaMCPTickets, sessionID)
	}
	for _, p := range s.gate.pending {
		if p.sid == sessionID && (includeDesktop || !p.desktopOnce) {
			p.tryReplyLocked(approvalReply{Reply: "reject", Message: reason, Source: "system"})
		}
	}
	s.gate.cancelSessionQuestionsLocked(sessionID, reason)
	s.gate.mu.Unlock()
}

// authorizeHook checks a hook callback's loopback origin and credential.
func (s *Service) authorizeHook(w http.ResponseWriter, r *http.Request, runtime string) (hookCredential, bool) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return hookCredential{}, false
	}
	if !isLoopbackRemote(r.RemoteAddr) {
		writeJSONError(w, http.StatusForbidden, "loopback only")
		return hookCredential{}, false
	}
	cred, ok := s.gate.lookup(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if !ok || cred.runtime != runtime || cred.sessionID != strings.TrimSpace(r.Header.Get(agyhook.HeaderSession)) {
		writeJSONError(w, http.StatusUnauthorized, "invalid hook credential")
		return hookCredential{}, false
	}
	if cred.sideChatDenyAll && runtime == string(RuntimeGeminiCLI) {
		writeHookDecision(w, hookDecisionDeny, sideChatToolDeniedReason)
		return hookCredential{}, false
	}
	// Hooks can precede (or outlive a missing) stdout tool event. Once
	// observed, this turn can only resume, never replay the original prompt.
	s.mu.Lock()
	if ap := s.procs[cred.sessionID]; ap != nil && ap.cliMessageID != "" && ap.cliMessageID == cred.messageID {
		ap.hookObserved.Store(true)
	}
	s.mu.Unlock()
	return cred, true
}

func (s *Service) handleHookPreTool(w http.ResponseWriter, r *http.Request) {
	cred, ok := s.authorizeHook(w, r, string(RuntimeAntigravity))
	if !ok {
		return
	}
	// Step zero is valid. An omitted (or null) index has no stable tool call
	// identity for retries or approval coalescing.
	payload := hookPayload{StepIdx: -1}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&payload); err != nil {
		writeHookDecision(w, hookDecisionDeny, "Hoxi could not parse the tool call")
		return
	}
	decision, reason := s.decideHookCall(r, cred, payload)
	writeHookDecision(w, decision, reason)
}

func (s *Service) decideHookCall(r *http.Request, cred hookCredential, p hookPayload) (decision, reason string) {
	if cred.sideChatDenyAll {
		if hookToolAction(p.ToolCall.Name) == hookActionPassthrough {
			return hookDecisionApprove, ""
		}
		return hookDecisionDeny, sideChatToolDeniedReason
	}
	rec, ok := s.store.Meta(cred.sessionID)
	if !ok {
		return hookDecisionDeny, "Hoxi session no longer exists"
	}
	if eff, eOK := s.effectiveSessionRecord(cred.sessionID); eOK {
		applyEffectiveSessionPolicy(&rec, eff)
	}
	if reason, denied := sessionDeniedToolReason(rec, p.ToolCall.Name, p.ToolCall.Args); denied {
		return hookDecisionDeny, reason
	}
	origin, ok := s.resolveAgyHookOrigin(r, rec, p.ConversationID)
	if !ok {
		return hookDecisionDeny, "Antigravity conversation does not belong to this Hoxi session"
	}
	if origin.childID == "" {
		defer func() { s.recordParentAgyHookDecision(cred, p.StepIdx, decision) }()
	}
	cred.subagentSessionID = origin.subagentSessionID()
	cred.syntheticChild = origin.synthetic
	args, _ := json.Marshal(p.ToolCall.Args)
	var callID string
	if p.StepIdx >= 0 {
		callID = origin.callID(cred.messageID, p.StepIdx)
	}
	action := hookToolActionWithArgs(p.ToolCall.Name, p.ToolCall.Args)
	guardKey := origin.guardKey(cred.sessionID)
	activeConvID := origin.convID
	if action == hookActionRead || action == hookActionEdit {
		if reason := agyHookSandboxMCPConfigDenyReason(rec.WorktreePath, p.ToolCall.Args); reason != "" {
			return hookDecisionDeny, reason
		}
		if reason := agyHookForeignBrainReason(cred.sessionID, rec.WorktreePath, activeConvID, p.ToolCall.Args); reason != "" {
			return hookDecisionDeny, reason
		}
	}
	if action == hookActionRead {
		if reason := agyHookGitReadReason(rec.WorktreePath, p.ToolCall.Name, p.ToolCall.Args); reason != "" {
			return hookDecisionDeny, reason
		}
	}
	if reason, denied := sessionToolWriteViolation(rec, rec.WorktreePath, p.ToolCall.Name, p.ToolCall.Args); denied {
		return hookDecisionDeny, reason
	}
	if isBuiltInHoxiQuestionMCPCall(p.ToolCall.Name, p.ToolCall.Args) {
		return hookDecisionApprove, ""
	}
	if handled, approved, reason := s.gateExternalBuiltInMCPHookCall(r, cred, rec, p.ToolCall.Name, p.ToolCall.Args, callID, guardKey); handled {
		if approved {
			return hookDecisionApprove, ""
		}
		return hookDecisionDeny, reason
	}
	_, _, destructive, _ := s.inspectHookToolRisk(cred.sessionID, p.ToolCall.Name, p.ToolCall.Args)
	if !destructive &&
		s.ApprovalPolicy().Mode != ApprovalModeUnattended &&
		!isHoxiBrowserUploadCall(p.ToolCall.Name, p.ToolCall.Args) &&
		action != hookActionCommand &&
		action != hookActionQuestion &&
		s.gate.hasToolAlways(cred.sessionID, hookToolGrantKey(p.ToolCall.Name, p.ToolCall.Args)) {
		return hookDecisionApprove, ""
	}
	var ask approvalAsk
	if action == hookActionCommand {
		command, _ := p.ToolCall.Args["CommandLine"].(string)
		cwd, _ := p.ToolCall.Args["Cwd"].(string)
		summary, _ := p.ToolCall.Args["toolSummary"].(string)
		ask = approvalAsk{command: command, cwd: cwd, description: summary, callID: callID, source: string(RuntimeAntigravity)}
		// A refused discovery call never runs. Its redeliveries should receive
		// the same hint without counting as repeated executions.
		if hint := s.discoveryReadHint(cred, rec, ask, guardKey); hint != "" {
			return hookDecisionDeny, hint
		}
	}
	if ok, reason := s.gateDoomLoopKeyed(r, cred, guardKey, p.ToolCall.Name, args, callID); !ok {
		return hookDecisionDeny, reason
	}

	switch action {
	case hookActionQuestion:
		return s.gateQuestion(r, cred, rec, p.ToolCall.Name, p.ToolCall.Args, callID)
	case hookActionRead:
		readRoots, _ := s.sessionWorkspaceRoots(rec)
		if isReadToolAllowedInRoots(rec.WorktreePath, readRoots, p.ToolCall.Name, p.ToolCall.Args) ||
			(!destructive && allPathsInSessionSharedSandbox(cred.sessionID, rec.WorktreePath, p.ToolCall.Args)) ||
			(!destructive && isReadToolAllowedInAgyOwnBrain(rec.WorktreePath, activeConvID, p.ToolCall.Name, p.ToolCall.Args)) ||
			(!destructive && s.hasActiveBrowserMCP(cred.sessionID) && isReadToolAllowedInAgyOwnMCPCache(rec.WorktreePath, p.ToolCall.Name, p.ToolCall.Args)) {
			return hookDecisionApprove, ""
		}
		approved, reason := s.gateToolCall(r, cred, p.ToolCall.Name, p.ToolCall.Args, callID)
		if approved {
			return hookDecisionApprove, ""
		}
		return hookDecisionDeny, reason
	case hookActionEdit:
		path := resolveHookToolPath(rec.WorktreePath, p.ToolCall.Args)
		if path == "" {
			approved, reason := s.gateToolCall(r, cred, p.ToolCall.Name, p.ToolCall.Args, callID)
			if approved {
				return hookDecisionApprove, ""
			}
			return hookDecisionDeny, reason
		}
		leaseSessionID := origin.leaseKey(cred.sessionID)
		if s.hookEditAutoApproved(cred, rec, rec.WorktreePath, p.ToolCall.Name, p.ToolCall.Args, path, string(RuntimeAntigravity)) ||
			allPathsInSessionSharedSandbox(cred.sessionID, rec.WorktreePath, p.ToolCall.Args) {
			if ok, reason := s.acquireHookFileLease(r.Context(), leaseSessionID, path); !ok {
				return hookDecisionDeny, reason
			}
			return hookDecisionApprove, ""
		}
		// Outside the worktree, protected paths, and edits the policy wants
		// confirmed all go through the same gate as every other runtime.
		approved, reason := s.gateToolCall(r, cred, p.ToolCall.Name, p.ToolCall.Args, callID)
		if approved {
			if ok, reason := s.acquireHookFileLease(r.Context(), leaseSessionID, path); !ok {
				return hookDecisionDeny, reason
			}
			return hookDecisionApprove, ""
		}
		return hookDecisionDeny, reason
	case hookActionAsk:
		approved, reason := s.gateToolCall(r, cred, p.ToolCall.Name, p.ToolCall.Args, callID)
		if approved {
			return hookDecisionApprove, ""
		}
		return hookDecisionDeny, reason
	case hookActionCommand:
		approved, reason := s.gateCommand(r, cred, rec, ask)
		if approved {
			return hookDecisionApprove, ""
		}
		return hookDecisionDeny, reason
	case hookActionPassthrough:
		return "allow", ""
	}
	// Unknown tools are gated instead of passed through: agy's headless mode
	// soft-denies any tool that needs permission, which ends the turn without
	// giving the user a chance to approve it.
	approved, reason := s.gateToolCall(r, cred, p.ToolCall.Name, p.ToolCall.Args, callID)
	if approved {
		return hookDecisionApprove, ""
	}
	return hookDecisionDeny, reason
}

// gateCommand applies the shared command policy and, when needed, blocks on
// the user's decision. It reports whether the command may run.
func (s *Service) gateCommand(r *http.Request, cred hookCredential, rec SessionRecord, ask approvalAsk) (bool, string) {
	if strings.TrimSpace(ask.command) == "" {
		return false, "empty command"
	}
	if ask.cwd != "" && !pathWithin(rec.WorktreePath, ask.cwd) {
		return false, "command working directory is outside this session's directory"
	}
	effectiveRoot := rec.WorktreePath
	ask.cwd = firstNonEmptyStr(ask.cwd, effectiveRoot)
	if eff, ok := s.effectiveSessionRecord(cred.sessionID); ok && eff.HasPathScope() {
		applyEffectiveSessionPolicy(&rec, eff)
	}
	item := map[string]interface{}{
		"permission": "bash",
		"patterns":   []string{ask.command},
		"metadata":   map[string]interface{}{"command": ask.command, "source": ask.source},
	}
	stampSubagentOrigin(item, cred.subagentSessionID)
	var references []string
	if rec.WorktreeWritesOnly {
		references = s.configuredIsolatedSiblingRoots(rec)
	}
	if scopeAction, scopeReason := sessionShellPolicyCheck(rec, effectiveRoot, ask.command, references...); scopeAction == "deny" {
		item["id"] = runnerPermissionID + randomHex(12)
		s.recordRunnerApprovalAudit(cred, item, "reject", approvalReply{Reply: "reject", Message: scopeReason, Source: approvalSourcePathScope})
		return false, scopeReason
	} else if scopeAction == "require_approval" {
		if s.ApprovalPolicy().Mode == ApprovalModeUnattended {
			s.recordUnattendedDeny(cred, item, unattendedCategoryTool)
			return false, scopeReason
		}
		if strings.TrimSpace(ask.description) == "" {
			ask.description = scopeReason
		}
		ask.onceReason = approvalSourcePathScope
		return s.awaitApproval(r, cred, ask)
	}
	// The hard-refuse classes come before any session grant: a command allowed
	// for the session in another mode is still refused while unattended.
	if s.ApprovalPolicy().Mode == ApprovalModeUnattended {
		if allow, category := unattendedDecision(item, effectiveRoot); !allow && category != "" {
			s.recordUnattendedDeny(cred, item, category)
			return false, unattendedDenyReason(category)
		}
		if ask.forceAsk {
			itemMetadata(item)["explicitAsk"] = true
			s.recordUnattendedDeny(cred, item, unattendedCategoryTool)
			return false, unattendedDenyReason(unattendedCategoryTool)
		}
	}
	if shellpolicy.CrossesWorkWorkspace(item, effectiveRoot) {
		ask.onceReason = approvalSourcePathScope
		return s.awaitApproval(r, cred, ask)
	}
	if ask.forceAsk {
		return s.awaitApproval(r, cred, ask)
	}
	if s.gate.hasAlways(cred.sessionID, ask.cwd, ask.command) {
		item["id"] = runnerPermissionID + randomHex(12)
		itemMetadata(item)["cwd"] = ask.cwd
		s.recordRunnerApprovalAudit(cred, item, "once", approvalReply{Reply: "once", Source: grantSourceSession})
		return true, ""
	}
	// Verified kills of the session's own processes are masked for the
	// policy; the audit records the command as it was asked.
	judged, maskedOwnKill := s.ownedProcessJudgedItem(item, cred.sessionID)
	if s.ApprovalPolicy().Mode == ApprovalModeUnattended && unattendedIsolated(rec) && s.policyApprovesIsolated(judged, effectiveRoot, true) {
		s.recordCommandPolicyApproval(cred, item, ask.command, effectiveRoot, maskedOwnKill, false, nil)
		s.noteTurn(cred.sessionID, "allow")
		return true, ""
	}
	if approved, viaExemption, cats := s.policyApprovesDetail(judged, effectiveRoot); approved {
		s.recordCommandPolicyApproval(cred, item, ask.command, effectiveRoot, maskedOwnKill, viaExemption, cats)
		return true, ""
	}
	if s.classGrantApproves(item, cred.sessionID, effectiveRoot) {
		item["id"] = runnerPermissionID + randomHex(12)
		s.recordRunnerApprovalAudit(cred, item, "once", approvalReply{Reply: "once", Source: grantSourceSession})
		return true, ""
	}
	if cred.runtime == string(RuntimeNative) {
		if checkpointRel, ok := s.nativeCheckpointRecoverable(rec, ask, effectiveRoot); ok {
			if len(checkpointRel) > 0 {
				s.gate.stashNativeCheckpointPaths(cred.sessionID, ask.callID, checkpointRel)
			}
			item["id"] = runnerPermissionID + randomHex(12)
			s.recordRunnerApprovalAudit(cred, item, "once", approvalReply{Reply: "once", Source: approvalSourceCheckpoint})
			return true, ""
		}
		if profile := s.nativeOnDemandSandboxProfile(cred.sessionID, effectiveRoot, ask.command); profile != "" {
			s.gate.stashNativeOnDemand(cred.sessionID, ask.command, profile)
			item["id"] = runnerPermissionID + randomHex(12)
			s.recordRunnerApprovalAudit(cred, item, "once", approvalReply{Reply: "once", Source: approvalSourceSandbox})
			return true, ""
		}
	}
	ask.category, ask.devGrant = s.developmentOffer(cred.sessionID, ask.cwd, ask.command)
	if cred.syntheticChild || cred.subagentSessionID != "" || rec.HasPathScope() || rec.WorktreeWritesOnly || rec.WorktreePath != ask.cwd {
		ask.devGrant = developmentGrant{}
	}
	if source := s.developmentGrantSource(cred.sessionID, ask.devGrant); source != "" && r.Context().Err() == nil {
		item["id"] = runnerPermissionID + randomHex(12)
		if ok, reason := s.verifyApprovedDevelopment(r, cred.sessionID, ask); !ok {
			s.recordRunnerApprovalAudit(cred, item, "reject", approvalReply{Reply: "reject", Source: "system", Category: ask.category, Message: reason})
			return false, reason
		}
		s.recordRunnerApprovalAudit(cred, item, "once", approvalReply{Reply: "once", Source: source, Category: ask.category})
		if ok, reason := s.verifyApprovedDevelopment(r, cred.sessionID, ask); !ok {
			s.recordRunnerApprovalAudit(cred, item, "reject", approvalReply{Reply: "reject", Source: "system", Category: ask.category, Message: reason})
			return false, reason
		}
		return true, ""
	}
	return s.awaitApproval(r, cred, ask)
}

func (s *Service) awaitApproval(r *http.Request, cred hookCredential, ask approvalAsk) (bool, string) {
	id := runnerPermissionID + randomHex(12)
	command := ask.command
	grantKey := shellGrantKey(ask.cwd, strings.TrimSpace(command))
	meta := map[string]interface{}{"command": command, "source": ask.source}
	if ask.cwd != "" {
		meta["cwd"] = ask.cwd
	}
	if ask.onceReason != "" {
		meta[approvalOnceReasonKey] = ask.onceReason
	}
	if ask.forceAsk {
		meta["explicitAsk"] = true
		meta["explicitAskOnceOnly"] = true
		ask.category = "explicit_project_rule"
	}
	if ask.devGrant.ID != "" {
		meta[devOfferKey] = ask.devGrant
	}
	if ask.category != "" {
		meta["hoxiApprovalReason"] = ask.category
	}
	if desc := strings.TrimSpace(ask.description); desc != "" {
		meta["description"] = desc
	}
	alwaysPatterns := []string{command}
	if ask.forceAsk {
		alwaysPatterns = []string{}
	}
	req := map[string]interface{}{
		"id":         id,
		"sessionID":  cred.sessionID,
		"permission": "bash",
		"patterns":   []string{command},
		"metadata":   meta,
		"always":     alwaysPatterns,
		"tool": map[string]interface{}{
			"messageID": cred.messageID,
			"callID":    ask.callID,
		},
	}
	if !ask.forceAsk {
		annotateGrantClasses(req, s.sessionWorktree(cred.sessionID))
	}
	answer := s.awaitReply(r, cred, id, req)
	switch answer.Reply {
	case "always":
		if !ask.forceAsk && ask.onceReason == "" && s.gate.addAlways(cred.sessionID, grantKey, command, answer.Source) {
			go s.reconcilePendingApprovals()
		}
		return true, ""
	case "once":
		if ask.devGrant.ID != "" && (answer.GrantScope != "" || answer.Source == projectGrantSource || answer.Source == grantSourceSession) {
			if ok, reason := s.verifyApprovedDevelopment(r, cred.sessionID, ask); !ok {
				s.recordRunnerApprovalAudit(cred, req, "reject", approvalReply{Reply: "reject", Source: "system", Category: ask.category, Message: reason})
				return false, reason
			}
		}
		return true, ""
	}
	reason := "The user rejected this command in Hoxi"
	if msg := strings.TrimSpace(answer.Message); msg != "" {
		reason += ": " + msg
	}
	return false, reason
}

// Session "always" grants live in Hoxi only, never in agy's global settings,
// and only cover what sessionGrantRefusal accepts (AGENTS.md rule 6).
func (g *approvalGate) addAlways(sessionID, key, command, source string) bool {
	trimmed := strings.TrimSpace(command)
	if key == "" || sessionGrantRefusal(trimmed) != "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.always[sessionID] == nil {
		g.always[sessionID] = make(map[string]ApprovalGrant)
	}
	g.always[sessionID][key] = ApprovalGrant{
		ID:        makeGrantID(sessionID, "bash", key),
		SessionID: sessionID,
		Kind:      "bash",
		Tool:      "bash",
		Key:       key,
		Pattern:   redactApprovalText(trimmed, 240),
		Scope:     "session_memory",
		Source:    firstNonEmptyStr(source, "desktop"),
		CreatedAt: time.Now().UnixMilli(),
	}
	return true
}

func (g *approvalGate) hasAlways(sessionID, cwd, command string) bool {
	g.mu.Lock()
	possible := len(g.always[sessionID]) > 0
	g.mu.Unlock()
	if !possible {
		return false
	}
	trimmed := strings.TrimSpace(command)
	key := shellGrantKey(cwd, trimmed)
	if key == "" {
		return false
	}
	g.mu.Lock()
	_, ok := g.always[sessionID][key]
	g.mu.Unlock()
	return ok && sessionGrantRefusal(trimmed) == ""
}

// Tool "always" grants are keyed by tool + exact args, so allowing one MCP
// call never blanket-approves a different one.
func (g *approvalGate) addToolAlways(sessionID, key, tool, pattern, source string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.toolAlways[sessionID] == nil {
		g.toolAlways[sessionID] = make(map[string]ApprovalGrant)
	}
	g.toolAlways[sessionID][key] = ApprovalGrant{
		ID:        makeGrantID(sessionID, "tool", key),
		SessionID: sessionID,
		Kind:      "tool",
		Tool:      firstNonEmptyStr(strings.TrimSpace(tool), "tool"),
		Key:       key,
		Pattern:   firstNonEmptyStr(strings.TrimSpace(pattern), tool, key),
		Scope:     "session_memory",
		Source:    firstNonEmptyStr(source, "desktop"),
		CreatedAt: time.Now().UnixMilli(),
	}
}

func (g *approvalGate) hasToolAlways(sessionID, key string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, ok := g.toolAlways[sessionID][key]
	return ok
}

func (g *approvalGate) stashNativeOnDemand(sessionID, command, profile string) {
	sid := strings.TrimSpace(sessionID)
	cmd := strings.TrimSpace(command)
	prof := strings.TrimSpace(profile)
	if g == nil || sid == "" || cmd == "" || prof == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.onDemandTickets == nil {
		g.onDemandTickets = make(map[string][]nativeOnDemandTicket)
	}
	list := g.onDemandTickets[sid]
	if len(list) >= 64 {
		list = list[len(list)-63:]
	}
	g.onDemandTickets[sid] = append(list, nativeOnDemandTicket{command: cmd, profile: prof})
}

func (g *approvalGate) consumeNativeOnDemand(sessionID, command string) string {
	sid := strings.TrimSpace(sessionID)
	cmd := strings.TrimSpace(command)
	if g == nil || sid == "" || cmd == "" {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	list := g.onDemandTickets[sid]
	for i, t := range list {
		if t.command == cmd {
			list = append(list[:i], list[i+1:]...)
			if len(list) == 0 {
				delete(g.onDemandTickets, sid)
			} else {
				g.onDemandTickets[sid] = list
			}
			return t.profile
		}
	}
	return ""
}

func (g *approvalGate) forgetSession(sessionID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.forgetSessionLocked(sessionID)
}

func (g *approvalGate) forgetSessionLocked(sessionID string) {
	g.cancelDesktopApprovalsLocked(sessionID)
	delete(g.always, sessionID)
	delete(g.toolAlways, sessionID)
	delete(g.classGrants, sessionID)
	delete(g.onDemandTickets, sessionID)
	delete(g.sessionCreated, sessionID)
	delete(g.checkpointPaths, sessionID)
	delete(g.activeBrowserMCP, sessionID)
	delete(g.browserMCPTickets, sessionID)
	delete(g.activeMediaMCP, sessionID)
	delete(g.mediaMCPTickets, sessionID)
	prefix := sessionID + "\x00"
	for k := range g.resolvedQuestions {
		if strings.HasPrefix(k, prefix) {
			delete(g.resolvedQuestions, k)
		}
	}
	g.resolvedQIDs.forgetSession(sessionID)
}

func writeHookDecision(w http.ResponseWriter, decision, reason string) {
	writeJSON(w, http.StatusOK, agyhook.Decision{Decision: decision, Reason: reason})
}

func isLoopbackRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return ""
	}
	return hex.EncodeToString(buf)
}
