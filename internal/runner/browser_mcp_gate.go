package runner

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// BuiltInBrowserMCPServerName is the dynamic per-turn MCP server identifier
	// exposed by Hoxi to external CLI runtimes for session-scoped browser access.
	BuiltInBrowserMCPServerName = "hoxi-browser"
	// BuiltInBrowserMCPToolName is the single tool exported by hoxi-browser MCP.
	BuiltInBrowserMCPToolName = "hoxi_browser"

	browserMCPTicketTTL            = 60 * time.Second
	maxBrowserMCPTicketsPerSession = 64
)

// BrowserMCPProvider mints a per-turn loopback MCP server entry for Hoxi's
// built-in browser workspace and returns a cleanup callback that revokes its
// bearer credential when the turn finishes.
type BrowserMCPProvider func(rec SessionRecord, mode, messageID string) (entry map[string]any, cleanup func())

type browserMCPTicket struct {
	digest    [sha256.Size]byte
	expiresAt time.Time
}

// SetBrowserMCPProvider wires the gateway's per-turn loopback hoxi-browser MCP
// issuer so external CLI runtimes (Antigravity, Claude Code, Gemini CLI, Codex,
// CodeBuddy, Qoder) can drive the session browser through Hoxi's unified gate.
func (s *Service) SetBrowserMCPProvider(fn BrowserMCPProvider) {
	if s == nil {
		return
	}
	s.sessionHooks.mu.Lock()
	s.sessionHooks.browserMCP = fn
	s.sessionHooks.mu.Unlock()
}

func supportsBuiltInBrowserMCP(runtimeName string) bool {
	switch strings.TrimSpace(runtimeName) {
	case string(RuntimeAntigravity),
		string(RuntimeClaudeCode),
		string(RuntimeGeminiCLI),
		string(RuntimeCodex),
		string(RuntimeCodeBuddy),
		string(RuntimeQoder):
		return true
	default:
		return false
	}
}

func (s *Service) resolveBrowserMCPEntry(rec SessionRecord, mode, messageID string) (map[string]any, func()) {
	noop := func() {}
	if s == nil || strings.TrimSpace(rec.ID) == "" || !supportsBuiltInBrowserMCP(rec.Runtime) {
		return nil, noop
	}
	effMode := strings.TrimSpace(mode)
	if effMode == "" {
		effMode = strings.TrimSpace(rec.Mode)
	}
	if isReadOnlyMode(effMode) {
		return nil, noop
	}
	s.sessionHooks.mu.RLock()
	provider, policy := s.sessionHooks.browserMCP, s.sessionHooks.policy
	s.sessionHooks.mu.RUnlock()
	if provider == nil {
		return nil, noop
	}
	if s.isRuntimeIsolated(rec.ID, policy) || (policy.IsolateRuntime != nil && policy.IsolateRuntime(effMode)) {
		return nil, noop
	}
	effRec := rec
	if resolved, ok := s.effectiveSessionRecord(rec.ID); ok {
		applyEffectiveSessionPolicy(&effRec, resolved)
	}
	// Action-specific rules (including :snapshot and :write) are checked at
	// invocation time. No individual action represents the entire server.
	for _, rule := range effRec.DeniedTools {
		if strings.EqualFold(strings.TrimSpace(rule), BuiltInBrowserMCPToolName) {
			return nil, noop
		}
	}
	entry, revoke := provider(effRec, effMode, messageID)
	if len(entry) == 0 {
		if revoke != nil {
			revoke()
		}
		return nil, noop
	}
	s.gate.activateBrowserMCP(rec.ID)
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			s.gate.deactivateBrowserMCP(rec.ID)
			if revoke != nil {
				revoke()
			}
		})
	}
	return entry, cleanup
}

func (g *approvalGate) activateBrowserMCP(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if g == nil || sid == "" {
		return
	}
	g.mu.Lock()
	if g.activeBrowserMCP == nil {
		g.activeBrowserMCP = make(map[string]int)
	}
	g.activeBrowserMCP[sid]++
	g.mu.Unlock()
}

func (g *approvalGate) deactivateBrowserMCP(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if g == nil || sid == "" {
		return
	}
	g.mu.Lock()
	if n := g.activeBrowserMCP[sid]; n <= 1 {
		delete(g.activeBrowserMCP, sid)
		delete(g.browserMCPTickets, sid)
	} else {
		g.activeBrowserMCP[sid] = n - 1
	}
	g.mu.Unlock()
}

func (s *Service) hasActiveBrowserMCP(sessionID string) bool {
	sid := strings.TrimSpace(sessionID)
	if s == nil || s.gate == nil || sid == "" {
		return false
	}
	s.gate.mu.Lock()
	active := s.gate.activeBrowserMCP[sid] > 0
	s.gate.mu.Unlock()
	return active
}

func (g *approvalGate) stashBrowserMCPTicket(sessionID string, digest [sha256.Size]byte) {
	sid := strings.TrimSpace(sessionID)
	if g == nil || sid == "" {
		return
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.browserMCPTickets == nil {
		g.browserMCPTickets = make(map[string][]browserMCPTicket)
	}
	kept := g.browserMCPTickets[sid][:0]
	for _, t := range g.browserMCPTickets[sid] {
		if now.Before(t.expiresAt) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= maxBrowserMCPTicketsPerSession {
		kept = kept[len(kept)-(maxBrowserMCPTicketsPerSession-1):]
	}
	kept = append(kept, browserMCPTicket{digest: digest, expiresAt: now.Add(browserMCPTicketTTL)})
	g.browserMCPTickets[sid] = kept
}

func (g *approvalGate) consumeBrowserMCPTicket(sessionID string, digest [sha256.Size]byte) bool {
	sid := strings.TrimSpace(sessionID)
	if g == nil || sid == "" {
		return false
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	list := g.browserMCPTickets[sid]
	if len(list) == 0 {
		return false
	}
	matched := false
	kept := make([]browserMCPTicket, 0, len(list))
	for _, t := range list {
		if !now.Before(t.expiresAt) {
			continue
		}
		if !matched && t.digest == digest {
			matched = true
			continue
		}
		kept = append(kept, t)
	}
	if len(kept) == 0 {
		delete(g.browserMCPTickets, sid)
	} else {
		g.browserMCPTickets[sid] = kept
	}
	return matched
}

func agyMCPCacheRoots() []string {
	brainRoots := agyBrainRoots()
	if len(brainRoots) == 0 {
		return nil
	}
	out := make([]string, 0, len(brainRoots))
	for _, br := range brainRoots {
		out = append(out, filepath.Join(filepath.Dir(br), "mcp"))
	}
	return out
}

// isReadToolAllowedInAgyOwnMCPCache allows Antigravity's automatic schema read
// of ~/.gemini/antigravity-cli/mcp/hoxi-browser/hoxi_browser.json before it
// invokes call_mcp_tool, without opening any other external directory or file.
func isReadToolAllowedInAgyOwnMCPCache(worktree, tool string, args map[string]interface{}) bool {
	lower := strings.ToLower(strings.TrimSpace(tool))
	if lower != "read_file" && lower != "view_file" {
		return false
	}
	if hasRiskySearchSelector(tool, args) || len(stringList(args["paths"])) > 0 {
		return false
	}
	rawPath := rawHookToolPath(args)
	if rawPath == "" {
		return false
	}
	resolved := resolveHookToolPath(worktree, args)
	if resolved == "" || isSecretFilePath(resolved) {
		return false
	}
	realTarget, okTarget := resolvePathWithSymlinks(resolved, 0)
	if !okTarget || realTarget == "" {
		return false
	}
	for _, root := range agyMCPCacheRoots() {
		realRoot, okRoot := resolvePathWithSymlinks(root, 0)
		if !okRoot || realRoot == "" {
			continue
		}
		if !pathWithin(realRoot, realTarget) {
			continue
		}
		normTarget := normalizeComparePath(realTarget)
		allowed := []string{
			filepath.Join(realRoot, BuiltInBrowserMCPServerName, BuiltInBrowserMCPToolName+".json"),
			filepath.Join(realRoot, BuiltInComputerMCPServerName, BuiltInComputerMCPToolName+".json"),
			filepath.Join(realRoot, BuiltInWorkflowMCPServerName, BuiltInWorkflowMCPToolName+".json"),
			filepath.Join(realRoot, BuiltInWorkflowMCPServerName, BuiltInQuestionMCPToolName+".json"),
			filepath.Join(realRoot, BuiltInWorkflowMCPServerName, BuiltInPolicyStatusMCPToolName+".json"),
			filepath.Join(realRoot, BuiltInMediaMCPServerName, BuiltInMediaImageToolName+".json"),
			filepath.Join(realRoot, BuiltInMediaMCPServerName, BuiltInMediaVideoToolName+".json"),
			filepath.Join(realRoot, BuiltInMediaMCPServerName, BuiltInMediaSpeechToolName+".json"),
			filepath.Join(realRoot, BuiltInMediaMCPServerName, BuiltInMediaModelsToolName+".json"),
		}
		for _, expected := range allowed {
			if normTarget == normalizeComparePath(expected) {
				return true
			}
		}
	}
	return false
}

func isBuiltInBrowserMCPToolAlias(lowerTool string) bool {
	switch lowerTool {
	case BuiltInBrowserMCPToolName,
		"mcp__" + BuiltInBrowserMCPServerName + "__" + BuiltInBrowserMCPToolName,
		"mcp_" + BuiltInBrowserMCPServerName + "_" + BuiltInBrowserMCPToolName,
		BuiltInBrowserMCPServerName + "__" + BuiltInBrowserMCPToolName:
		return true
	default:
		return false
	}
}

func anyFoldedValueEquals(args map[string]interface{}, want string, keys ...string) bool {
	for k, v := range args {
		matchedKey := false
		for _, candidate := range keys {
			if strings.EqualFold(strings.TrimSpace(k), candidate) {
				matchedKey = true
				break
			}
		}
		if matchedKey && strings.EqualFold(strings.TrimSpace(firstString(v)), want) {
			return true
		}
	}
	return false
}

func hasAnyAliasCollision(args map[string]interface{}, keys ...string) bool {
	matches := 0
	for k := range args {
		for _, candidate := range keys {
			if strings.EqualFold(strings.TrimSpace(k), candidate) {
				matches++
				if matches > 1 {
					return true
				}
				break
			}
		}
	}
	return false
}

// unwrapHoxiBrowserMCPCall recognizes a tool invocation targeting Hoxi's
// built-in hoxi-browser MCP server across Antigravity (call_mcp_tool),
// Claude Code (mcp__hoxi-browser__hoxi_browser), and Gemini CLI.
// Returns (browserArgs, matched, valid). When matched is true and valid is
// false, callers must fail closed.
func unwrapHoxiBrowserMCPCall(tool string, args map[string]interface{}) (map[string]interface{}, bool, bool) {
	lower := strings.ToLower(strings.TrimSpace(tool))
	if lower == "call_mcp_tool" {
		serverKeys := []string{"ServerName", "server", "server_name"}
		toolKeys := []string{"ToolName", "tool", "tool_name", "name"}
		argKeys := []string{"Arguments", "args"}
		if hasAnyAliasCollision(args, serverKeys...) || hasAnyAliasCollision(args, toolKeys...) || hasAnyAliasCollision(args, argKeys...) {
			if anyFoldedValueEquals(args, BuiltInBrowserMCPServerName, serverKeys...) ||
				anyFoldedValueEquals(args, BuiltInBrowserMCPToolName, toolKeys...) {
				return nil, true, false
			}
			return nil, false, false
		}
		srv := strings.ToLower(strings.TrimSpace(foldedStringArg(args, serverKeys...)))
		tn := strings.ToLower(strings.TrimSpace(foldedStringArg(args, toolKeys...)))
		if srv != BuiltInBrowserMCPServerName || tn != BuiltInBrowserMCPToolName {
			return nil, false, false
		}
		rawArgs, ok := foldedArg(args, "Arguments")
		if !ok {
			rawArgs, ok = foldedArg(args, "args")
		}
		if !ok || rawArgs == nil {
			return nil, true, false
		}
		switch v := rawArgs.(type) {
		case map[string]interface{}:
			if hasFoldedKeyCollision(v, "action") {
				return nil, true, false
			}
			return v, true, true
		case string:
			parsed, err := decodeNativePermissionArgs(json.RawMessage(v))
			if err != nil {
				return nil, true, false
			}
			return parsed, true, true
		default:
			return nil, true, false
		}
	}
	if !isBuiltInBrowserMCPToolAlias(lower) {
		return nil, false, false
	}
	if args == nil || hasFoldedKeyCollision(args, "action") {
		return nil, true, false
	}
	return args, true, true
}

func canonicalBrowserActionDigest(args map[string]interface{}) ([sha256.Size]byte, bool) {
	var zero [sha256.Size]byte
	if args == nil || hasFoldedKeyCollision(args, "action") {
		return zero, false
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return zero, false
	}
	return sha256.Sum256(raw), true
}

func (s *Service) gateHoxiBrowserToolCall(
	r *http.Request,
	cred hookCredential,
	args map[string]interface{},
	callID string,
	forceAsk bool,
) (bool, string) {
	if hasFoldedKeyCollision(args, "action") {
		return s.gateExplicitAskToolCall(r, cred, BuiltInBrowserMCPToolName, args, callID)
	}
	act := strings.ToLower(strings.TrimSpace(foldedStringArg(args, "action")))
	if !forceAsk && (act == "snapshot" || act == "screenshot" || act == "diagnostics" || act == "wait" ||
		act == "locate" || act == "network" || act == "downloads" ||
		((act == "scroll" || act == "hover" || act == "tab_select") && s.ApprovalPolicy().Mode != ApprovalModeManual)) {
		return true, ""
	}
	// Check signed Scoped Autonomy Policy Lease for this session's bound
	// (appId, storeId) before prompting (covers browser.click/type/upload/etc.
	// strictly within allowedDomains, quotas, and non-secret workspace files).
	if !forceAsk && s.ApprovalPolicy().Mode != ApprovalModeUnattended {
		if scope, hasScope := s.SessionAutonomyScope(cred.sessionID); hasScope {
			dir := s.sessionWorktree(cred.sessionID)
			traceID := firstNonEmptyStr(strings.TrimSpace(callID), "trc_"+randomHex(6))
			dec := s.EvaluateAutonomyAction(AutonomyActionRequest{
				SessionID:    cred.sessionID,
				Directory:    dir,
				RunID:        "session:" + cred.sessionID,
				TraceID:      traceID,
				AppID:        scope.AppID,
				StoreID:      scope.StoreID,
				LeaseID:      scope.LeaseID,
				Tool:         BuiltInBrowserMCPToolName,
				Arguments:    args,
				ConsumeQuota: true,
			})
			if dec.Allowed {
				s.RecordAutonomyAudit(AutonomyAuditEntry{
					TraceID:     traceID,
					RunID:       "session:" + cred.sessionID,
					SessionID:   cred.sessionID,
					AppID:       scope.AppID,
					StoreID:     scope.StoreID,
					Domain:      dec.Domain,
					Tool:        BuiltInBrowserMCPToolName,
					Action:      dec.Action,
					ArgsSummary: SummarizeAutonomyArgs(args),
					LeaseID:     dec.LeaseID,
					Decision:    "lease_allow",
				})
				return true, ""
			}
			if dec.RedlineReason == "kill_switch_active" {
				s.RecordAutonomyAudit(AutonomyAuditEntry{
					TraceID:     traceID,
					SessionID:   cred.sessionID,
					AppID:       scope.AppID,
					StoreID:     scope.StoreID,
					Domain:      dec.Domain,
					Tool:        BuiltInBrowserMCPToolName,
					Action:      dec.Action,
					ArgsSummary: SummarizeAutonomyArgs(args),
					LeaseID:     dec.LeaseID,
					Decision:    "denied",
					Reason:      dec.Reason,
				})
				return false, dec.Reason
			}
			if dec.RedlineReason != "" {
				s.RecordAutonomyAudit(AutonomyAuditEntry{
					TraceID:     traceID,
					SessionID:   cred.sessionID,
					AppID:       scope.AppID,
					StoreID:     scope.StoreID,
					Domain:      dec.Domain,
					Tool:        BuiltInBrowserMCPToolName,
					Action:      dec.Action,
					ArgsSummary: SummarizeAutonomyArgs(args),
					LeaseID:     dec.LeaseID,
					Decision:    "approval_required",
					Reason:      dec.Reason,
				})
			}
		}
	}
	return s.gateToolOrExplicitAsk(r, cred, BuiltInBrowserMCPToolName, args, callID, forceAsk || act == "upload")
}

// gateExternalBrowserMCPHookCall handles PreToolUse hooks for Hoxi's dynamic
// hoxi-browser MCP server across Antigravity, Claude Code, and Gemini CLI.
// Approved calls receive a short-lived one-shot ticket consumed by
// /api/hoxi/browser/mcp so the user is never prompted twice.
func (s *Service) gateExternalBrowserMCPHookCall(
	r *http.Request,
	cred hookCredential,
	rec SessionRecord,
	tool string,
	args map[string]interface{},
	callID, doomKey string,
) (handled, approved bool, reason string) {
	if !s.hasActiveBrowserMCP(cred.sessionID) {
		return false, false, ""
	}
	browserArgs, matched, valid := unwrapHoxiBrowserMCPCall(tool, args)
	if !matched {
		return false, false, ""
	}
	if !valid {
		return true, false, "invalid hoxi_browser arguments"
	}
	if denyReason, denied := sessionDeniedToolReason(rec, BuiltInBrowserMCPToolName, browserArgs); denied {
		return true, false, denyReason
	}
	encodedArgs, _ := json.Marshal(browserArgs)
	if ok, doomReason := s.gateDoomLoopKeyed(r, cred, doomKey, BuiltInBrowserMCPToolName, encodedArgs, callID); !ok {
		return true, false, doomReason
	}
	ok, gateReason := s.gateHoxiBrowserToolCall(r, cred, browserArgs, callID, false)
	if !ok {
		return true, false, gateReason
	}
	if digest, dOK := canonicalBrowserActionDigest(browserArgs); dOK {
		s.gate.stashBrowserMCPTicket(cred.sessionID, digest)
	}
	return true, true, ""
}

// GateBrowserMCPAction enforces Hoxi's unified hoxi_browser approval gate on
// /api/hoxi/browser/mcp. Hook-backed runtimes (Antigravity, Claude Code, Gemini
// CLI) consume their one-shot PreToolUse ticket here without double-prompting;
// non-hook runtimes (Codex, CodeBuddy, Qoder) are gated directly server-side.
func (s *Service) GateBrowserMCPAction(
	ctx context.Context,
	sessionID, runtimeName, mode, messageID string,
	rawInput json.RawMessage,
) error {
	if s == nil {
		return errors.New("runner service unavailable")
	}
	if isReadOnlyMode(mode) {
		return errors.New("hoxi_browser is disabled in read-only mode")
	}
	args, err := decodeNativePermissionArgs(rawInput)
	if err != nil {
		return err
	}
	sid := strings.TrimSpace(sessionID)
	effRec, ok := s.effectiveSessionRecord(sid)
	if !ok {
		effRec, ok = s.store.Meta(sid)
	}
	if !ok {
		return errors.New("Hoxi session no longer exists")
	}
	if reason, denied := sessionDeniedToolReason(effRec, BuiltInBrowserMCPToolName, args); denied {
		return fmt.Errorf("%s", reason)
	}
	// Non-hook CLIs may produce no stdout tool event. Record the call before
	// either the one-shot ticket or the direct approval path can allow execution.
	messageID = strings.TrimSpace(messageID)
	s.mu.Lock()
	if ap := s.procs[sid]; ap != nil && messageID != "" && ap.cliMessageID == messageID {
		ap.browserMCPSeen.Store(true)
	}
	s.mu.Unlock()
	if digest, dOK := canonicalBrowserActionDigest(args); dOK && s.gate.consumeBrowserMCPTicket(sid, digest) {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/api/hoxi/browser/mcp", nil)
	if err != nil {
		return err
	}
	cred := hookCredential{
		runtime:   firstNonEmptyStr(strings.TrimSpace(runtimeName), strings.TrimSpace(effRec.Runtime)),
		sessionID: sid,
		messageID: messageID,
	}
	encodedArgs, _ := json.Marshal(args)
	if ok, doomReason := s.gateDoomLoopKeyed(req, cred, sid, BuiltInBrowserMCPToolName, encodedArgs, ""); !ok {
		return errors.New(doomReason)
	}
	approved, reason := s.gateHoxiBrowserToolCall(req, cred, args, "", false)
	if !approved {
		return errors.New(firstNonEmptyStr(reason, "The user rejected the hoxi_browser call in Hoxi"))
	}
	return nil
}
