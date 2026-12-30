package runner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/attachment"
	"github.com/hoxiai/hoxi/internal/diagnostics"
	"github.com/hoxiai/hoxi/internal/llm"
	"github.com/hoxiai/hoxi/internal/opencode/ocapi"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

// openCodeBridgeState holds OpenCode daemon client state, session mappings,
// and auto-reply concurrency tracking.
type openCodeBridgeState struct {
	openCode               *ocapi.Client
	managedOpenCode        syncMap[string, bool]
	openCodeChildParent    syncMap[string, string] // openCode child session ID -> hoxi session ID
	openCodeAutoReplies    syncMap[string, any]    // request ID -> openCodeAutoReply* state or openCodeSettledMark
	cleanIdlePermDirs      syncMap[string, int64]  // normalized worktree dir -> max UpdatedAt stamp when verified empty & idle
	cleanIdleQuestionDirs  syncMap[string, int64]  // normalized worktree dir -> max UpdatedAt stamp when verified empty & idle
	openCodeReplySem       chan struct{}
	openCodeTimeoutRetries []time.Duration
	ocMigrateMu            sync.Mutex
	lastOCMigration        *OpenCodeMigrationReport
	ocJournalBatch         *ocMigrationJournalBatch // guarded by ocMigrateMu
	ocMigrateRunMu         sync.Mutex               // serializes whole migration passes
	ocMigrateStop          atomic.Bool              // set by CloseAll to end a background pass between rows
	ocMigrateWG            sync.WaitGroup           // tracks the startup background pass
}

// turnLedgerState holds bounded per-session / per-turn ephemera cleaned up on
// turn completion or session deletion.
type turnLedgerState struct {
	ledger                       *taskLedgerStore
	pendingResumes               syncMap[string, InflightTurnEntry] // sessionID -> graceful-restart entry awaiting boot resume
	resumingFlights              syncMap[string, *resumeFlight]     // sessionID -> active singleflight boot-resume coordinator
	userSkillByMsg               syncMap[string, userSkillOverride]
	userSubagentByMsg            syncMap[string, userSubagentOverride]
	stoppedTools                 syncMap[string, bool] // sessionID\x00(part|call):id -> bool
	turnStats                    syncMap[string, *turnCounts]
	promptReceipts               syncMap[string, cachedPromptReceipt] // sessionID\x00clientRequestID -> cachedPromptReceipt
	cliSystemDelivered           syncMap[string, string]              // sessionID\x00runtime -> last delivered caller system prompt
	cliSystemDigests             syncMap[string, []string]            // sessionID\x00runtime -> delivered system block digests
	appSkillCursors              syncMap[string, AppSkillCursor]      // sessionID\x00runtime -> injected <primary_skill> cursor
	trustedReadOnlyScripts       *trustedReadOnlyScriptStore
	turnRetryDelays              []time.Duration
	knownAgyModelCheck           func(string) bool
	agyModelCatalogSlowThreshold time.Duration
	agyNoServerProbe             func(string) bool
}

type Service struct {
	rootDir       string
	store         *Store
	attachments   *attachment.Store
	worktrees     *worktree.Manager
	status        *statusbar.Tracker
	gate          *approvalGate
	audit         *approvalAuditStore
	deferred      *deferredStore
	policy        *approvalPolicyStore
	projectGrants *projectGrantStore
	ownedProcs    *ownedProcessLedger
	bgProcs       *nativeBgRegistry
	doomLoop      *doomLoopGuard
	fileCoord     *fileEditCoordinator
	subFileCoord  *fileEditCoordinator
	stall         stallPolicy

	mu                     sync.Mutex
	turnMu                 sessionTurnLocks
	procs                  map[string]*activeProcess
	childBusy              map[string]bool
	subPeerMods            map[string]map[string]bool
	subs                   map[chan SSEEvent]string
	sseReplay              sseReplayRing
	seqSeed                int64
	nativeEngine           NativeEngine
	llmClient              llm.Client
	sideChatBinResolver    sideChatBinaryResolver
	streamClient           llm.StreamClient
	imageClient            llm.ImageClient
	videoClient            llm.VideoClient
	audioClient            llm.AudioClient
	skillResolver          func(ctx context.Context, directory, sessionID string, sel SkillSelection) (ResolvedSkill, error)
	sessionHooks           sessionHooks
	projectResolver        ProjectResolver
	permissionRules        func() map[string]interface{}
	dataProfileChecker     DataProfileSafetyChecker
	dataProfileTierChecker DataProfileTierChecker
	mcpGuardChecker        MCPGuardChecker
	mcpGuardGateCheck      MCPGuardGateChecker
	mcpGuardAccept         MCPGuardAccepter
	onPolicySaved          func()
	onSummary              func(sessionID, body string)
	onDeleted              func(sessionID string)
	onScopeChanged         func(sessionID string)
	onSessionLifecycle     func(sessionID, eventType string)
	scheduledTurnActive    func(sessionID string) bool
	lspDiagFn              func(ctx context.Context, dir, filePath string) (string, bool)
	sessionLSPDiagFn       func(ctx context.Context, sessionID, dir, filePath string) (string, bool)

	openCodeBridgeState
	sessionDiffState
	prewarmState
	turnLedgerState
	autonomyState
	sessionMCPGC sessionMCPGCState
}

// SetScheduledTurnChecker injects a callback reporting whether a session is
// currently executing a turn triggered by the scheduler.
func (s *Service) SetScheduledTurnChecker(fn func(sessionID string) bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.scheduledTurnActive = fn
	s.mu.Unlock()
}

func (s *Service) isScheduledTurnActive(sessionID string) bool {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return false
	}
	s.mu.Lock()
	fn := s.scheduledTurnActive
	s.mu.Unlock()
	if fn == nil {
		return false
	}
	return fn(sessionID)
}

// SetSummaryNotifier receives the end-of-turn count line. The body contains
// counts only, never a command, path or session title.
func (s *Service) SetSummaryNotifier(fn func(sessionID, body string)) {
	if s != nil {
		s.onSummary = fn
	}
}

// SetSessionDeletedHook is called once for each deleted conversation and each
// subagent child removed with it, after its transcript is gone, so other
// domains can drop per-session state such as browser profiles.
func (s *Service) SetSessionDeletedHook(fn func(sessionID string)) {
	if s != nil {
		s.onDeleted = fn
	}
}

// SetSessionScopeChangedHook is called when a session's path scope, sandbox
// mode, or worktree root changes so long-lived scoped processes (such as
// confined LSP servers) are shut down and restarted under the new boundaries.
func (s *Service) SetSessionScopeChangedHook(fn func(sessionID string)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.onScopeChanged = fn
	s.mu.Unlock()
}

func (s *Service) notifySessionScopeChanged(id string) {
	trimmed := strings.TrimSpace(id)
	if s == nil || trimmed == "" {
		return
	}
	s.mu.Lock()
	fn := s.onScopeChanged
	s.mu.Unlock()
	if fn != nil {
		fn(trimmed)
	}
}

func (s *Service) notifySessionDeleted(id string) {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return
	}
	if s.fileCoord != nil {
		s.fileCoord.ForgetSession(trimmed)
	}
	if s.subFileCoord != nil {
		s.subFileCoord.ForgetSession(trimmed)
		s.releaseSubagentLeasesForRoot(trimmed)
	}
	if s.bgProcs != nil {
		s.bgProcs.stopSession(trimmed)
	}
	cleanupSessionTSCCache(trimmed)
	clearDiagCooldownForSession(trimmed)
	s.ClearSessionAutonomyScope(trimmed)
	s.mu.Lock()
	eng := s.nativeEngine
	s.mu.Unlock()
	if cleaner, ok := eng.(interface{ ForgetSession(string) }); ok {
		cleaner.ForgetSession(trimmed)
	}
	if s.onDeleted != nil {
		s.onDeleted(trimmed)
	}
}

func NewService(rootDir string, worktrees *worktree.Manager, status *statusbar.Tracker, customStorePath string) *Service {
	if worktrees == nil {
		worktrees = worktree.NewManager(rootDir)
	}
	attDir := ""
	if strings.TrimSpace(customStorePath) != "" {
		attDir = filepath.Join(filepath.Dir(customStorePath), "attachments")
	}
	svc := &Service{
		rootDir:       rootDir,
		store:         NewStore(customStorePath),
		attachments:   attachment.NewStore(attDir),
		worktrees:     worktrees,
		status:        status,
		gate:          newApprovalGate(),
		audit:         newApprovalAuditStore(customStorePath),
		deferred:      newDeferredStore(customStorePath),
		policy:        newApprovalPolicyStore(customStorePath),
		projectGrants: newProjectGrantStore(customStorePath),
		ownedProcs:    newOwnedProcessLedger(),
		bgProcs:       newNativeBgRegistry(),
		doomLoop:      newDoomLoopGuard(),
		stall:         stallPolicyFromEnv(),
		procs:         make(map[string]*activeProcess),
		childBusy:     make(map[string]bool),
		subs:          make(map[chan SSEEvent]string),
	}
	svc.fileCoord = newFileEditCoordinator(svc.isLeaseOwnerActive)
	svc.fileCoord.describeOwner = svc.describeLeaseOwner
	svc.subFileCoord = newFileEditCoordinator(svc.isSubagentLeaseActive)
	svc.subFileCoord.sharesLeaseWith = svc.sharesSubagentLease
	svc.subFileCoord.trackReleaseMutations = true
	svc.ledger = newTaskLedgerStore(customStorePath)
	svc.initAutonomy(customStorePath)
	svc.hydrateReceiptsFromLedger()
	svc.openCodeReplySem = make(chan struct{}, maxConcurrentOpenCodeAutoReplies)
	for _, info := range svc.store.List("") {
		rec, _ := svc.store.Meta(info.ID)
		svc.restoreOpenCodeSessionMappings(rec)
		if rec.Subagent || validateSessionDirectory(rec) != nil {
			continue
		}
		if info.SandboxMode == "local" {
			if _, err := existingDirectory(rec.ProjectDir); err == nil {
				_ = svc.worktrees.ForDirectory(rec.ProjectDir).UseLocalDirectory(info.ID)
			}
		} else {
			_ = svc.worktrees.ForDirectory(rec.ProjectDir).RestoreSession(rec.ID, rec.WorktreePath, rec.Branch, rec.BaseCommit)
		}
	}
	svc.settleStartupLedger()
	svc.worktrees.SetApplyGuard(svc.guardWorktreeApply)
	svc.worktrees.SetPruneHooks(svc.IsSessionBusy, svc.syncPrunedSandboxes)
	svc.worktrees.SetCommitLedger(svc)
	if strings.TrimSpace(customStorePath) == "" {
		svc.startSessionMCPGC()
	}
	return svc
}

func (s *Service) Store() *Store {
	return s.store
}

func (s *Service) Attachments() *attachment.Store {
	if s == nil {
		return nil
	}
	return s.attachments
}

func (s *Service) CloseAll() {
	if s.gate != nil {
		s.gate.mu.Lock()
		s.gate.desktopClosed = true
		s.gate.cancelDesktopApprovalsLocked("")
		s.gate.mu.Unlock()
	}
	if s.store != nil {
		defer s.store.Flush()
	}
	s.stopBackgroundOpenCodeMigration()
	s.stopSessionMCPGC()
	if s.bgProcs != nil {
		// Prevent any new background jobs or promotions while active turns tear down.
		s.bgProcs.markClosing()
		defer s.bgProcs.stopAll()
	}
	var flights []*resumeFlight
	s.resumingFlights.Range(func(sid string, f *resumeFlight) bool {
		s.pendingResumes.Delete(sid)
		if f != nil {
			f.aborted.Store(true)
			if f.cancel != nil {
				f.cancel()
			}
			flights = append(flights, f)
		}
		return true
	})
	s.mu.Lock()
	active := make([]*activeProcess, 0, len(s.procs))
	for _, p := range s.procs {
		if p != nil {
			active = append(active, p)
		}
	}
	s.mu.Unlock()
	if len(active) == 0 && len(flights) == 0 {
		return
	}
	for _, p := range active {
		p.Abort()
	}
	// OpenCode turns and boot-resume flights have no OS process for Abort to
	// wait on. Let their teardown finish before the host exits or removes the
	// store, with a shared deadline so shutdown remains bounded.
	timer := time.NewTimer(abortSettleTimeout)
	defer timer.Stop()
	for _, f := range flights {
		if f.done == nil {
			continue
		}
		select {
		case <-f.done:
		case <-timer.C:
			return
		}
	}
	for _, p := range active {
		if p.done == nil {
			continue
		}
		select {
		case <-p.done:
		case <-timer.C:
			return
		}
	}
}

func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	if s.attachments != nil {
		s.attachments.RegisterRoutes(mux)
	}
	mux.HandleFunc("/api/hoxi/runner/antigravity/models", s.handleAntigravityModels)
	mux.HandleFunc("/api/hoxi/runner/claude-code/models", s.handleClaudeModels)
	mux.HandleFunc("/api/hoxi/runner/gemini-cli/models", s.handleGeminiModels)
	mux.HandleFunc("/api/hoxi/runner/codebuddy/models", s.handleCodeBuddyModels)
	mux.HandleFunc("/api/hoxi/runner/qoder/models", s.handleQoderModels)
	mux.HandleFunc("/api/hoxi/runner/codex/models", s.handleCodexModels)
	mux.HandleFunc("/api/hoxi/runner/opencode/models", s.handleOpenCodeCLIModels)
	mux.HandleFunc("/api/hoxi/runner/opencode/migration", s.handleOpenCodeMigration)
	mux.HandleFunc("/api/hoxi/runner/antigravity/hook", s.handleAgyHookInstall)
	mux.HandleFunc(hookPreToolPath, s.handleHookPreTool)
	mux.HandleFunc(claudeHookPreToolPath, s.handleClaudeHookPreTool)
	mux.HandleFunc(geminiHookPreToolPath, s.handleGeminiHookPreTool)
	mux.HandleFunc(sandboxRoutePath, s.handleSandboxRoute)
	mux.HandleFunc("/api/hoxi/requests/", s.handleInspectRequest)
	mux.HandleFunc("/api/hoxi/permission", s.handleUnifiedPermissionRoutes)
	mux.HandleFunc("/api/hoxi/permission/", s.handleUnifiedPermissionRoutes)
	s.registerAutonomyRoutes(mux)
	mux.HandleFunc("/api/hoxi/question", s.handleUnifiedQuestionRoutes)
	mux.HandleFunc("/api/hoxi/question/", s.handleUnifiedQuestionRoutes)
	mux.HandleFunc("/api/hoxi/runner/permission", s.handlePermissionRoutes)
	mux.HandleFunc("/api/hoxi/runner/permission/", s.handlePermissionRoutes)
	mux.HandleFunc("/api/hoxi/event", s.handleUnifiedSSE)
	mux.HandleFunc("/api/hoxi/runner/event", s.handleGlobalSSE)
	mux.HandleFunc("/api/hoxi/sessions", s.handleConversationsRoot)
	mux.HandleFunc("/api/hoxi/sessions/status", s.handleConversationStatuses)
	mux.HandleFunc("/api/hoxi/runner/sessions", s.handleSessionsRoot)
	mux.HandleFunc("/api/hoxi/runner/sessions/", s.handleSessionSubroutes)
}

func (s *Service) Subscribe(sessionID string) (chan SSEEvent, func()) {
	return s.SubscribeSince(sessionID, 0)
}

func (s *Service) broadcast(sessionID string, evts ...SSEEvent) {
	for _, evt := range evts {
		s.decorateStoppedToolEvent(sessionID, &evt)
		s.decorateQuestionToolEvent(sessionID, &evt)
		s.noteRuntimeShellEvent(sessionID, evt)
		if evt.Type == "session.error" {
			if entry := sessionErrorDiagnostic(sessionID, evt.Properties["error"]); entry != nil {
				if rec, ok := s.store.Meta(sessionID); ok {
					entry.ProviderID, entry.ModelID = rec.ProviderID, rec.ModelID
				}
				diagnostics.Record(*entry)
			}
		}
		var updatedInfo *SessionInfo
		s.persistEventToStore(sessionID, evt)
		if evt.Type == "session.idle" {
			if info, changed := s.evaluateAwaitingReplyLockedState(sessionID); changed {
				updatedInfo = &info
			}
		} else if evt.Type == "session.error" {
			if info, changed := s.clearAwaitingReplyState(sessionID); changed {
				updatedInfo = &info
			}
		}
		s.mu.Lock()
		evt = s.sseReplay.append(sessionID, evt)
		for ch, filterSid := range s.subs {
			if filterSid == "" || filterSid == sessionID {
				enqueueStreamEvent(ch, evt)
			}
		}
		s.mu.Unlock()
		if updatedInfo != nil {
			s.broadcast(sessionID, SSEEvent{
				Type:       "session.updated",
				Properties: map[string]interface{}{"info": *updatedInfo},
			})
		}
		s.notifySessionLifecycle(sessionID, evt.Type)
	}
}

func (s *Service) persistEventToStore(sessionID string, evt SSEEvent) {
	switch evt.Type {
	case "message.updated":
		if info, ok := evt.Properties["info"].(MessageInfo); ok {
			s.store.UpsertTurnInfoAsync(sessionID, info)
		}
	case "message.part.updated":
		if part, ok := evt.Properties["part"].(MessagePart); ok {
			s.store.UpsertTurnPartAsync(sessionID, part)
		}
	case "message.part.delta":
		msgID, _ := evt.Properties["messageID"].(string)
		partID, _ := evt.Properties["partID"].(string)
		delta, _ := evt.Properties["delta"].(string)
		if msgID != "" && partID != "" && delta != "" {
			s.store.AppendPartDelta(sessionID, msgID, partID, delta)
		}
	case "session.status":
		if status, ok := evt.Properties["status"].(SessionStatus); ok {
			active := status.Type == "busy" || status.Type == "retry"
			if !active {
				s.store.FlushSession(sessionID)
			}
			s.store.SetActive(sessionID, active)
			if !active {
				s.store.ScheduleIdleMaintenance(sessionID)
			}
		}
	case "session.idle", "session.error":
		s.store.FlushSession(sessionID)
		s.store.SetActive(sessionID, false)
		s.store.ScheduleIdleMaintenance(sessionID)
		s.doomLoop.resetTurn(sessionID)
		// Subagent hook calls keep their repeat counters under the child.
		childIDs, _ := s.store.ChildSessionIDs(sessionID)
		for _, id := range childIDs {
			s.doomLoop.resetTurn(id)
		}
		s.finishTurnSummary(sessionID, evt.Type)
	}
}

func (s *Service) handleAntigravityModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	forceRefresh := r.URL.Query().Get("refresh") == "1" || r.URL.Query().Get("refresh") == "true"
	bin := ResolveAgyBinary()
	models, _, _ := DiscoverAgyModelsWithRefresh(forceRefresh)
	defaultModel := ""
	if len(models) > 0 {
		defaultModel = models[0].ID
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"installed":  bin != "",
		"available":  bin != "",
		"binaryPath": bin,
		"default":    defaultModel,
		"models":     models,
	})
}

func writeSimpleCLIModels(w http.ResponseWriter, bin string, models []agentcli.ModelItem) {
	defaultModel := ""
	if len(models) > 0 {
		defaultModel = models[0].ID
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"installed":  bin != "",
		"available":  bin != "",
		"binaryPath": bin,
		"default":    defaultModel,
		"models":     models,
	})
}

func (s *Service) handleClaudeModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	writeSimpleCLIModels(w, ResolveClaudeBinary(), DiscoverClaudeModels())
}

func (s *Service) handleGeminiModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	forceRefresh := r.URL.Query().Get("refresh") == "1" || r.URL.Query().Get("refresh") == "true"
	writeSimpleCLIModels(w, ResolveGeminiBinary(), DiscoverGeminiModelsWithRefresh(forceRefresh))
}

func (s *Service) handleCodeBuddyModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	forceRefresh := r.URL.Query().Get("refresh") == "1" || r.URL.Query().Get("refresh") == "true"
	writeSimpleCLIModels(w, agentcli.ResolveCodeBuddyBinary(), agentcli.DiscoverCodeBuddyModelsWithRefresh(forceRefresh))
}

func (s *Service) handleQoderModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	forceRefresh := r.URL.Query().Get("refresh") == "1" || r.URL.Query().Get("refresh") == "true"
	bin := agentcli.ResolveQoderBinary()
	models, authenticated := agentcli.DiscoverQoderStatusWithRefresh(forceRefresh)
	defaultModel := ""
	if len(models) > 0 {
		defaultModel = models[0].ID
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"installed":     bin != "",
		"authenticated": authenticated,
		"available":     bin != "" && authenticated,
		"binaryPath":    bin,
		"default":       defaultModel,
		"models":        models,
	})
}

func (s *Service) handleSessionsRoot(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		dir := r.URL.Query().Get("directory")
		records := s.store.ListProjectRecords("", dir)
		items := make([]SessionInfo, len(records))
		for i := range records {
			items[i] = s.sessionInfo(records[i])
		}
		writeJSON(w, http.StatusOK, items)
	case http.MethodPost:
		s.handleCreateSession(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Service) handleSessionSubroutes(w http.ResponseWriter, r *http.Request) {
	sub := strings.TrimPrefix(r.URL.Path, "/api/hoxi/runner/sessions/")
	if sub == "status" && r.Method == http.MethodGet {
		res := make(map[string]SessionStatus)
		for _, sid := range s.busySessionIDs() {
			res[sid] = SessionStatus{Type: "busy"}
		}
		writeJSON(w, http.StatusOK, res)
		return
	}

	parts := strings.SplitN(sub, "/", 2)
	sessionID := strings.TrimSpace(parts[0])
	action := ""
	if len(parts) > 1 {
		action = strings.TrimSpace(parts[1])
	}
	if sessionID == "" {
		writeJSONError(w, http.StatusBadRequest, "session id required")
		return
	}
	s.HealSessionDirectory(sessionID)

	switch action {
	case "":
		s.handleSingleSession(w, r, sessionID)
	case "message":
		seqAtRead := s.CurrentEventSeq()
		raw, ok := s.store.MarshalTurnsPage(sessionID, parseHistoryPage(r.URL.Query()))
		if !ok {
			writeJSONError(w, http.StatusNotFound, "runner session not found")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Hoxi-Event-Seq", strconv.FormatUint(seqAtRead, 10))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(SanitizeOpenCodeToolJSON(raw))
	case "history":
		s.handleSessionHistory(w, r, sessionID)
	case "side-chat":
		s.handleSessionSideChat(w, r, sessionID)
	case "prompt", "prompt_async":
		s.handleSessionPrompt(w, r, sessionID)
	case "runtime":
		s.handleRuntimeSwitch(w, r, sessionID)
	case "abort":
		s.handleSessionAbort(w, r, sessionID)
	case "stop-tool":
		s.handleSessionStopTool(w, r, sessionID)
	case "recall-steer":
		s.handleSessionRecallSteer(w, r, sessionID)
	case "summarize":
		s.handleSessionSummarize(w, r, sessionID)
	case "revert":
		s.handleSessionRevert(w, r, sessionID)
	case "unrevert":
		s.handleSessionUnrevert(w, r, sessionID)
	case "turn-undo-preview":
		s.handleSessionTurnUndoPreview(w, r, sessionID)
	case "turn-undo":
		s.handleSessionTurnUndo(w, r, sessionID)
	case "fork":
		s.handleSessionFork(w, r, sessionID)
	case "diff":
		s.handleSessionDiff(w, r, sessionID)
	case "event":
		s.serveSSE(w, r, sessionID)
	default:
		writeJSONError(w, http.StatusNotFound, "unknown runner endpoint")
	}
}

func (s *Service) handleSingleSession(w http.ResponseWriter, r *http.Request, sessionID string) {
	switch r.Method {
	case http.MethodGet:
		rec, ok := s.store.Meta(sessionID)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "runner session not found")
			return
		}
		rec, _ = s.fillDerivedSessionTitle(rec)
		writeJSON(w, http.StatusOK, s.sessionInfo(rec))

	case http.MethodPatch:
		var body struct {
			Title          string  `json:"title"`
			AwaitingReply  *bool   `json:"awaitingReply"`
			SandboxMode    *string `json:"sandboxMode"`
			CommandSandbox *bool   `json:"commandSandbox"`
			Force          bool    `json:"force"`
			KeepBranch     *bool   `json:"keepBranch"`
			Time           *struct {
				Archived *int64 `json:"archived"`
			} `json:"time"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid session update")
			return
		}
		if body.SandboxMode != nil {
			keepBranch := true
			if body.KeepBranch != nil {
				keepBranch = *body.KeepBranch
			}
			info, err := s.changeSessionSandboxWithOptions(sessionID, *body.SandboxMode, body.Force, keepBranch)
			if err != nil {
				writeJSONError(w, http.StatusConflict, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, info)
			return
		}
		if body.CommandSandbox != nil {
			info, err := s.setCommandSandbox(sessionID, *body.CommandSandbox)
			if err != nil {
				writeJSONError(w, http.StatusConflict, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, info)
			return
		}
		var (
			updated SessionRecord
			ok      bool
			err     error
		)
		if body.AwaitingReply != nil && strings.TrimSpace(body.Title) == "" && (body.Time == nil || body.Time.Archived == nil) {
			updated, ok, _, err = s.store.SetAwaitingReply(sessionID, *body.AwaitingReply)
		} else {
			updated, ok, err = s.store.UpdateMetadata(sessionID, func(rec *SessionMetadata) {
				if nextTitle := strings.TrimSpace(body.Title); nextTitle != "" {
					rec.Title = nextTitle
					now := time.Now().UnixMilli()
					if now <= rec.TitleUpdatedAt {
						now = rec.TitleUpdatedAt + 1
					}
					rec.TitleUpdatedAt = now
				}
				if body.AwaitingReply != nil {
					rec.AwaitingReply = *body.AwaitingReply
				}
				if body.Time != nil && body.Time.Archived != nil {
					rec.ArchivedAt = *body.Time.Archived
					rec.AutoArchived = false
					if *body.Time.Archived > 0 {
						rec.AwaitingReply = false
					} else {
						rec.UnarchivedAt = time.Now().UnixMilli()
					}
				}
			})
		}
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if !ok {
			writeJSONError(w, http.StatusNotFound, "runner session not found")
			return
		}
		if body.Time != nil && body.Time.Archived != nil && *body.Time.Archived > 0 {
			s.clearInflightTurn(sessionID)
			s.gate.forgetSession(sessionID)
			s.abortActiveProcess(sessionID)
			if s.bgProcs != nil {
				s.bgProcs.stopSession(sessionID)
			}
			if s.ownedProcs != nil {
				s.ownedProcs.Forget(sessionID)
			}
			cleanupSessionTSCCache(sessionID)
			clearDiagCooldownForSession(sessionID)
			if updated.Runtime == "opencode" || len(updated.OpenCodeIDs) > 0 {
				s.rejectOpenCodeSessionPermissions(r.Context(), updated)
			}
			s.store.EvictSession(sessionID)
		}
		info := s.sessionInfo(updated)
		s.broadcast(sessionID, SSEEvent{Type: "session.updated", Properties: map[string]interface{}{"info": info}})
		writeJSON(w, http.StatusOK, info)

	case http.MethodDelete:
		if err := s.DeleteConversation(r.Context(), sessionID); err != nil {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Service) handleSessionPrompt(w http.ResponseWriter, r *http.Request, sessionID string) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body PromptRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<20)).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(body.ClientRequestID) == "" {
		body.ClientRequestID = strings.TrimSpace(r.Header.Get("X-Idempotency-Key"))
	}
	if !body.Forwarded {
		s.resumeAutoArchivedSession(sessionID)
	}
	receiptStatus, receipt, err := s.startPromptWithReceipt(r.Context(), sessionID, r.URL.Query().Get("directory"), body)
	if err != nil {
		writeRunnerRequestError(w, receiptStatus, err)
		return
	}
	if receipt.Deduplicated {
		w.Header().Set("X-Hoxi-Deduplicated", "true")
	}
	writeJSON(w, http.StatusOK, receipt)
}
