package runner

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// BuiltInComputerMCPServerName is the dynamic per-turn MCP server identifier
	// exposed by Hoxi to external CLI runtimes for session-scoped desktop control.
	BuiltInComputerMCPServerName = "hoxi-computer"
	// BuiltInComputerMCPToolName is the single tool exported by hoxi-computer MCP.
	BuiltInComputerMCPToolName = "hoxi_computer"

	computerMCPTicketTTL            = 60 * time.Second
	maxComputerMCPTicketsPerSession = 64
)

// ComputerMCPProvider mints a per-turn loopback MCP server entry for Hoxi's
// built-in desktop control tool and returns a cleanup callback that revokes its
// bearer credential when the turn finishes.
type ComputerMCPProvider func(rec SessionRecord, mode, messageID string) (entry map[string]any, cleanup func())

type computerMCPTicket struct {
	digest    [sha256.Size]byte
	expiresAt time.Time
}

// builtInMCPState holds per-session active counters and one-shot PreToolUse
// tickets for Hoxi's built-in loopback MCP servers. Guarded by approvalGate.mu.
type builtInMCPState struct {
	activeBrowserMCP   map[string]int
	browserMCPTickets  map[string][]browserMCPTicket
	activeComputerMCP  map[string]int
	computerMCPTickets map[string][]computerMCPTicket
	activeMediaMCP     map[string]int
	mediaMCPTickets    map[string][]mediaMCPTicket
}

func (b *builtInMCPState) clearBuiltInMCPTicketsLocked(sessionID string) {
	delete(b.browserMCPTickets, sessionID)
	delete(b.computerMCPTickets, sessionID)
	delete(b.mediaMCPTickets, sessionID)
}

func (b *builtInMCPState) forgetBuiltInMCPSessionLocked(sessionID string) {
	delete(b.activeBrowserMCP, sessionID)
	delete(b.browserMCPTickets, sessionID)
	delete(b.activeComputerMCP, sessionID)
	delete(b.computerMCPTickets, sessionID)
	delete(b.activeMediaMCP, sessionID)
	delete(b.mediaMCPTickets, sessionID)
}

// SetComputerMCPProvider wires the gateway's per-turn loopback hoxi-computer MCP
// issuer so external CLI runtimes (Antigravity, Claude Code, Gemini CLI, Codex,
// CodeBuddy, Qoder) can drive authorized desktop apps through Hoxi's desktop gate.
func (s *Service) SetComputerMCPProvider(fn ComputerMCPProvider) {
	if s == nil {
		return
	}
	s.sessionHooks.mu.Lock()
	s.sessionHooks.computerMCP = fn
	s.sessionHooks.mu.Unlock()
}

func supportsBuiltInComputerMCP(runtimeName string) bool {
	return supportsBuiltInBrowserMCP(runtimeName)
}

func (s *Service) resolveComputerMCPEntry(rec SessionRecord, mode, messageID string) (map[string]any, func()) {
	noop := func() {}
	if s == nil || strings.TrimSpace(rec.ID) == "" || !supportsBuiltInComputerMCP(rec.Runtime) {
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
	provider, policy := s.sessionHooks.computerMCP, s.sessionHooks.policy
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
	// Action-specific rules (including :write) are enforced at invocation time.
	for _, rule := range effRec.DeniedTools {
		if strings.EqualFold(strings.TrimSpace(rule), BuiltInComputerMCPToolName) {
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
	s.gate.activateComputerMCP(rec.ID)
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			s.gate.deactivateComputerMCP(rec.ID)
			if revoke != nil {
				revoke()
			}
		})
	}
	return entry, cleanup
}

func (g *approvalGate) activateComputerMCP(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if g == nil || sid == "" {
		return
	}
	g.mu.Lock()
	if g.activeComputerMCP == nil {
		g.activeComputerMCP = make(map[string]int)
	}
	g.activeComputerMCP[sid]++
	g.mu.Unlock()
}

func (g *approvalGate) deactivateComputerMCP(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if g == nil || sid == "" {
		return
	}
	g.mu.Lock()
	if n := g.activeComputerMCP[sid]; n <= 1 {
		delete(g.activeComputerMCP, sid)
		delete(g.computerMCPTickets, sid)
	} else {
		g.activeComputerMCP[sid] = n - 1
	}
	g.mu.Unlock()
}

func (s *Service) hasActiveComputerMCP(sessionID string) bool {
	sid := strings.TrimSpace(sessionID)
	if s == nil || s.gate == nil || sid == "" {
		return false
	}
	s.gate.mu.Lock()
	active := s.gate.activeComputerMCP[sid] > 0
	s.gate.mu.Unlock()
	return active
}

func (s *Service) hasActiveBuiltInMCP(sessionID string) bool {
	return s.hasActiveBrowserMCP(sessionID) || s.hasActiveComputerMCP(sessionID) || s.hasActiveMediaMCP(sessionID)
}

func (g *approvalGate) stashComputerMCPTicket(sessionID string, digest [sha256.Size]byte) {
	sid := strings.TrimSpace(sessionID)
	if g == nil || sid == "" {
		return
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.computerMCPTickets == nil {
		g.computerMCPTickets = make(map[string][]computerMCPTicket)
	}
	kept := g.computerMCPTickets[sid][:0]
	for _, t := range g.computerMCPTickets[sid] {
		if now.Before(t.expiresAt) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= maxComputerMCPTicketsPerSession {
		kept = kept[len(kept)-(maxComputerMCPTicketsPerSession-1):]
	}
	kept = append(kept, computerMCPTicket{digest: digest, expiresAt: now.Add(computerMCPTicketTTL)})
	g.computerMCPTickets[sid] = kept
}

func (g *approvalGate) consumeComputerMCPTicket(sessionID string, digest [sha256.Size]byte) bool {
	sid := strings.TrimSpace(sessionID)
	if g == nil || sid == "" {
		return false
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	list := g.computerMCPTickets[sid]
	if len(list) == 0 {
		return false
	}
	matched := false
	kept := make([]computerMCPTicket, 0, len(list))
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
		delete(g.computerMCPTickets, sid)
	} else {
		g.computerMCPTickets[sid] = kept
	}
	return matched
}

func isBuiltInComputerMCPToolAlias(lowerTool string) bool {
	switch lowerTool {
	case BuiltInComputerMCPToolName,
		"mcp__" + BuiltInComputerMCPServerName + "__" + BuiltInComputerMCPToolName,
		"mcp_" + BuiltInComputerMCPServerName + "_" + BuiltInComputerMCPToolName,
		BuiltInComputerMCPServerName + "__" + BuiltInComputerMCPToolName:
		return true
	default:
		return false
	}
}

// unwrapHoxiComputerMCPCall recognizes a tool invocation targeting Hoxi's
// built-in hoxi-computer MCP server across Antigravity (call_mcp_tool),
// Claude Code (mcp__hoxi-computer__hoxi_computer), and Gemini CLI.
// Returns (computerArgs, matched, valid). When matched is true and valid is
// false, callers must fail closed.
func unwrapHoxiComputerMCPCall(tool string, args map[string]interface{}) (map[string]interface{}, bool, bool) {
	lower := strings.ToLower(strings.TrimSpace(tool))
	if lower == "call_mcp_tool" {
		serverKeys := []string{"ServerName", "server", "server_name"}
		toolKeys := []string{"ToolName", "tool", "tool_name", "name"}
		argKeys := []string{"Arguments", "args"}
		if hasAnyAliasCollision(args, serverKeys...) || hasAnyAliasCollision(args, toolKeys...) || hasAnyAliasCollision(args, argKeys...) {
			if anyFoldedValueEquals(args, BuiltInComputerMCPServerName, serverKeys...) ||
				anyFoldedValueEquals(args, BuiltInComputerMCPToolName, toolKeys...) {
				return nil, true, false
			}
			return nil, false, false
		}
		srv := strings.ToLower(strings.TrimSpace(foldedStringArg(args, serverKeys...)))
		tn := strings.ToLower(strings.TrimSpace(foldedStringArg(args, toolKeys...)))
		if srv != BuiltInComputerMCPServerName || tn != BuiltInComputerMCPToolName {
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
			if hasFoldedKeyCollision(v, "action") || hasFoldedKeyCollision(v, "app") || hasFoldedKeyCollision(v, "menupath") {
				return nil, true, false
			}
			return v, true, true
		case string:
			parsed, err := decodeNativePermissionArgs(json.RawMessage(v))
			if err != nil {
				return nil, true, false
			}
			if hasFoldedKeyCollision(parsed, "action") || hasFoldedKeyCollision(parsed, "app") || hasFoldedKeyCollision(parsed, "menupath") {
				return nil, true, false
			}
			return parsed, true, true
		default:
			return nil, true, false
		}
	}
	if !isBuiltInComputerMCPToolAlias(lower) {
		return nil, false, false
	}
	if args == nil || hasFoldedKeyCollision(args, "action") || hasFoldedKeyCollision(args, "app") || hasFoldedKeyCollision(args, "menupath") {
		return nil, true, false
	}
	return args, true, true
}

func isReadOnlyComputerAction(action string, args map[string]interface{}) bool {
	if hasFoldedKeyCollision(args, "action") || hasFoldedKeyCollision(args, "app") || hasFoldedKeyCollision(args, "menupath") {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "status", "apps", "wait", "locate":
		return true
	case "state", "screenshot":
		// Passing app requests a native app switch/authorization dialog.
		if rawApp, exists := foldedArg(args, "app"); exists && rawApp != nil {
			s, ok := rawApp.(string)
			if !ok || strings.TrimSpace(s) != "" {
				return false
			}
		}
		return true
	case "menu":
		rawPath, exists := foldedArg(args, "menuPath")
		if !exists || rawPath == nil {
			return true
		}
		switch v := rawPath.(type) {
		case []string:
			return len(v) == 0
		case []interface{}:
			return len(v) == 0
		default:
			return false
		}
	default:
		return false
	}
}

func canonicalComputerActionDigest(args map[string]interface{}) ([sha256.Size]byte, bool) {
	var zero [sha256.Size]byte
	if args == nil || hasFoldedKeyCollision(args, "action") || hasFoldedKeyCollision(args, "app") || hasFoldedKeyCollision(args, "menupath") {
		return zero, false
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return zero, false
	}
	return sha256.Sum256(raw), true
}

// gateExternalComputerMCPHookCall handles PreToolUse hooks for Hoxi's dynamic
// hoxi-computer MCP server across Antigravity, Claude Code, and Gemini CLI.
// Just like the native runtime, PreToolUse enforces session tool denials,
// read-only mode, and doom-loop protection, then delegates interactive app
// authorization and desktop-only input approval to /api/hoxi/computer/action so
// continuous input (autoApprove) and native confirmation dialogs are never
// double-prompted or bypassed.
func (s *Service) gateExternalComputerMCPHookCall(
	r *http.Request,
	cred hookCredential,
	rec SessionRecord,
	tool string,
	args map[string]interface{},
	callID, doomKey string,
) (handled, approved bool, reason string) {
	if !s.hasActiveComputerMCP(cred.sessionID) {
		return false, false, ""
	}
	computerArgs, matched, valid := unwrapHoxiComputerMCPCall(tool, args)
	if !matched {
		return false, false, ""
	}
	if !valid {
		return true, false, "invalid hoxi_computer arguments"
	}
	if isReadOnlyMode(rec.Mode) {
		return true, false, "hoxi_computer is disabled in read-only mode"
	}
	if denyReason, denied := sessionDeniedToolReason(rec, BuiltInComputerMCPToolName, computerArgs); denied {
		return true, false, denyReason
	}
	encodedArgs, _ := json.Marshal(computerArgs)
	if ok, doomReason := s.gateDoomLoopKeyed(r, cred, doomKey, BuiltInComputerMCPToolName, encodedArgs, callID); !ok {
		return true, false, doomReason
	}
	if digest, dOK := canonicalComputerActionDigest(computerArgs); dOK {
		s.gate.stashComputerMCPTicket(cred.sessionID, digest)
	}
	return true, true, ""
}

// GateComputerMCPAction enforces session policy and doom-loop gating on
// /api/hoxi/computer/mcp before forwarding the action to /api/hoxi/computer/action
// (which enforces desktop-only native confirmation dialogs, blocked apps,
// unattended restrictions, and mandatory desktop approval for input).
func (s *Service) GateComputerMCPAction(
	ctx context.Context,
	sessionID, runtimeName, mode, messageID string,
	rawInput json.RawMessage,
) error {
	if s == nil {
		return errors.New("runner service unavailable")
	}
	if isReadOnlyMode(mode) {
		return errors.New("hoxi_computer is disabled in read-only mode")
	}
	args, err := decodeNativePermissionArgs(rawInput)
	if err != nil {
		return err
	}
	if hasFoldedKeyCollision(args, "action") || hasFoldedKeyCollision(args, "app") || hasFoldedKeyCollision(args, "menupath") {
		return errors.New("invalid hoxi_computer arguments")
	}
	sid := strings.TrimSpace(sessionID)
	effRec, ok := s.effectiveSessionRecord(sid)
	if !ok {
		effRec, ok = s.store.Meta(sid)
	}
	if !ok {
		return errors.New("Hoxi session no longer exists")
	}
	if reason, denied := sessionDeniedToolReason(effRec, BuiltInComputerMCPToolName, args); denied {
		return fmt.Errorf("%s", reason)
	}
	// Non-hook CLIs may produce no stdout tool event. Record the call before
	// execution so a crash mid-turn resumes rather than replaying the prompt.
	messageID = strings.TrimSpace(messageID)
	s.mu.Lock()
	if ap := s.procs[sid]; ap != nil && messageID != "" && ap.cliMessageID == messageID {
		ap.computerMCPSeen.Store(true)
	}
	s.mu.Unlock()
	if digest, dOK := canonicalComputerActionDigest(args); dOK && s.gate.consumeComputerMCPTicket(sid, digest) {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/api/hoxi/computer/mcp", nil)
	if err != nil {
		return err
	}
	cred := hookCredential{
		runtime:   firstNonEmptyStr(strings.TrimSpace(runtimeName), strings.TrimSpace(effRec.Runtime)),
		sessionID: sid,
		messageID: messageID,
	}
	encodedArgs, _ := json.Marshal(args)
	if ok, doomReason := s.gateDoomLoopKeyed(req, cred, sid, BuiltInComputerMCPToolName, encodedArgs, ""); !ok {
		return errors.New(doomReason)
	}
	return nil
}
