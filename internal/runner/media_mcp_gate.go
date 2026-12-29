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
	// BuiltInMediaMCPServerName is the dynamic per-turn MCP server identifier
	// exposed by Hoxi to external CLI runtimes for unified image/video/speech access.
	BuiltInMediaMCPServerName  = "hoxi-media"
	BuiltInMediaImageToolName  = "hoxi_image"
	BuiltInMediaVideoToolName  = "hoxi_video"
	BuiltInMediaSpeechToolName = "hoxi_speech"
	BuiltInMediaModelsToolName = "hoxi_media_models"

	mediaMCPTicketTTL            = 60 * time.Second
	maxMediaMCPTicketsPerSession = 64
)

// MediaMCPProvider mints a per-turn loopback MCP server entry for Hoxi's
// built-in media tools (hoxi_image, hoxi_video, hoxi_speech, hoxi_media_models)
// and returns a cleanup callback revoking its bearer credential on turn end.
type MediaMCPProvider func(rec SessionRecord, mode, messageID string) (entry map[string]any, cleanup func())

type mediaMCPTicket struct {
	digest    [sha256.Size]byte
	expiresAt time.Time
}

// SetMediaMCPProvider wires the gateway's per-turn loopback hoxi-media MCP
// issuer so external CLI runtimes (Antigravity, Claude Code, Gemini CLI, Codex,
// CodeBuddy, Qoder, OpenCode) can invoke hoxi_image/hoxi_video/hoxi_speech directly.
func (s *Service) SetMediaMCPProvider(fn MediaMCPProvider) {
	if s == nil {
		return
	}
	s.sessionHooks.mu.Lock()
	s.sessionHooks.mediaMCP = fn
	s.sessionHooks.mu.Unlock()
}

// IsBuiltInMediaMCPToolName reports whether name is one of the tools exposed by hoxi-media.
func IsBuiltInMediaMCPToolName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case BuiltInMediaImageToolName, BuiltInMediaVideoToolName, BuiltInMediaSpeechToolName, BuiltInMediaModelsToolName:
		return true
	default:
		return false
	}
}

func supportsBuiltInMediaMCP(runtimeName string) bool {
	switch strings.TrimSpace(runtimeName) {
	case string(RuntimeAntigravity),
		string(RuntimeClaudeCode),
		string(RuntimeGeminiCLI),
		string(RuntimeCodex),
		string(RuntimeCodeBuddy),
		string(RuntimeQoder),
		string(RuntimeOpenCode):
		return true
	default:
		return false
	}
}

func (s *Service) resolveMediaMCPEntry(rec SessionRecord, mode, messageID string) (map[string]any, func()) {
	noop := func() {}
	if s == nil || strings.TrimSpace(rec.ID) == "" || !supportsBuiltInMediaMCP(rec.Runtime) {
		return nil, noop
	}
	effMode := strings.TrimSpace(mode)
	if effMode == "" {
		effMode = strings.TrimSpace(rec.Mode)
	}
	s.sessionHooks.mu.RLock()
	provider, policy := s.sessionHooks.mediaMCP, s.sessionHooks.policy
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
	entry, revoke := provider(effRec, effMode, messageID)
	if len(entry) == 0 {
		if revoke != nil {
			revoke()
		}
		return nil, noop
	}
	s.gate.activateMediaMCP(rec.ID)
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			s.gate.deactivateMediaMCP(rec.ID)
			if revoke != nil {
				revoke()
			}
		})
	}
	return entry, cleanup
}

func (g *approvalGate) activateMediaMCP(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if g == nil || sid == "" {
		return
	}
	g.mu.Lock()
	if g.activeMediaMCP == nil {
		g.activeMediaMCP = make(map[string]int)
	}
	g.activeMediaMCP[sid]++
	g.mu.Unlock()
}

func (g *approvalGate) deactivateMediaMCP(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if g == nil || sid == "" {
		return
	}
	g.mu.Lock()
	if n := g.activeMediaMCP[sid]; n <= 1 {
		delete(g.activeMediaMCP, sid)
		delete(g.mediaMCPTickets, sid)
	} else {
		g.activeMediaMCP[sid] = n - 1
	}
	g.mu.Unlock()
}

func (s *Service) hasActiveMediaMCP(sessionID string) bool {
	sid := strings.TrimSpace(sessionID)
	if s == nil || s.gate == nil || sid == "" {
		return false
	}
	s.gate.mu.Lock()
	active := s.gate.activeMediaMCP[sid] > 0
	s.gate.mu.Unlock()
	return active
}

func canonicalMediaActionDigest(toolName string, args map[string]interface{}) ([sha256.Size]byte, bool) {
	raw, err := json.Marshal(map[string]any{
		"tool": strings.ToLower(strings.TrimSpace(toolName)),
		"args": args,
	})
	if err != nil {
		return [sha256.Size]byte{}, false
	}
	return sha256.Sum256(raw), true
}

func (g *approvalGate) stashMediaMCPTicket(sessionID string, digest [sha256.Size]byte) {
	sid := strings.TrimSpace(sessionID)
	if g == nil || sid == "" {
		return
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.mediaMCPTickets == nil {
		g.mediaMCPTickets = make(map[string][]mediaMCPTicket)
	}
	kept := g.mediaMCPTickets[sid][:0]
	for _, t := range g.mediaMCPTickets[sid] {
		if now.Before(t.expiresAt) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= maxMediaMCPTicketsPerSession {
		kept = kept[len(kept)-(maxMediaMCPTicketsPerSession-1):]
	}
	kept = append(kept, mediaMCPTicket{digest: digest, expiresAt: now.Add(mediaMCPTicketTTL)})
	g.mediaMCPTickets[sid] = kept
}

func (g *approvalGate) consumeMediaMCPTicket(sessionID string, digest [sha256.Size]byte) bool {
	sid := strings.TrimSpace(sessionID)
	if g == nil || sid == "" {
		return false
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	list := g.mediaMCPTickets[sid]
	if len(list) == 0 {
		return false
	}
	matched := false
	kept := make([]mediaMCPTicket, 0, len(list))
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
		delete(g.mediaMCPTickets, sid)
	} else {
		g.mediaMCPTickets[sid] = kept
	}
	return matched
}

func resolveBuiltInMediaMCPToolAlias(lowerTool string) (string, bool) {
	for _, canonical := range []string{
		BuiltInMediaImageToolName,
		BuiltInMediaVideoToolName,
		BuiltInMediaSpeechToolName,
		BuiltInMediaModelsToolName,
	} {
		switch lowerTool {
		case canonical,
			"mcp__" + BuiltInMediaMCPServerName + "__" + canonical,
			"mcp_" + BuiltInMediaMCPServerName + "_" + canonical,
			BuiltInMediaMCPServerName + "__" + canonical:
			return canonical, true
		}
	}
	return "", false
}

func unwrapHoxiMediaMCPCall(tool string, args map[string]interface{}) (string, map[string]interface{}, bool, bool) {
	lower := strings.ToLower(strings.TrimSpace(tool))
	if lower == "call_mcp_tool" {
		serverKeys := []string{"ServerName", "server", "server_name"}
		toolKeys := []string{"ToolName", "tool", "tool_name", "name"}
		argKeys := []string{"Arguments", "args"}
		if hasAnyAliasCollision(args, serverKeys...) || hasAnyAliasCollision(args, toolKeys...) || hasAnyAliasCollision(args, argKeys...) {
			if anyFoldedValueEquals(args, BuiltInMediaMCPServerName, serverKeys...) {
				return "", nil, true, false
			}
			return "", nil, false, false
		}
		srv := strings.ToLower(strings.TrimSpace(foldedStringArg(args, serverKeys...)))
		tn := strings.ToLower(strings.TrimSpace(foldedStringArg(args, toolKeys...)))
		if srv != BuiltInMediaMCPServerName {
			return "", nil, false, false
		}
		if !IsBuiltInMediaMCPToolName(tn) {
			return "", nil, true, false
		}
		rawArgs, ok := foldedArg(args, "Arguments")
		if !ok {
			rawArgs, ok = foldedArg(args, "args")
		}
		if !ok || rawArgs == nil {
			if tn == BuiltInMediaModelsToolName {
				return tn, map[string]interface{}{}, true, true
			}
			return tn, nil, true, false
		}
		switch v := rawArgs.(type) {
		case map[string]interface{}:
			return tn, v, true, true
		case string:
			parsed, err := decodeNativePermissionArgs(json.RawMessage(v))
			if err != nil {
				return tn, nil, true, false
			}
			return tn, parsed, true, true
		default:
			return tn, nil, true, false
		}
	}
	canonical, ok := resolveBuiltInMediaMCPToolAlias(lower)
	if !ok {
		return "", nil, false, false
	}
	if args == nil {
		args = map[string]interface{}{}
	}
	return canonical, args, true, true
}

func (s *Service) gateHoxiMediaToolCall(
	r *http.Request,
	cred hookCredential,
	rec SessionRecord,
	toolName string,
	args map[string]interface{},
	callID string,
) (bool, string) {
	if toolName == BuiltInMediaModelsToolName {
		return true, ""
	}
	if isReadOnlyMode(rec.Mode) {
		return false, toolName + " is disabled in read-only mode"
	}
	if s.nativeImageCallAutoAllowed(rec, args) {
		return true, ""
	}
	return s.gateToolOrExplicitAsk(r, cred, toolName, args, callID, true)
}

func (s *Service) gateExternalMediaMCPHookCall(
	r *http.Request,
	cred hookCredential,
	rec SessionRecord,
	tool string,
	args map[string]interface{},
	callID, doomKey string,
) (handled, approved bool, reason string) {
	if !s.hasActiveMediaMCP(cred.sessionID) {
		return false, false, ""
	}
	mediaTool, mediaArgs, matched, valid := unwrapHoxiMediaMCPCall(tool, args)
	if !matched {
		return false, false, ""
	}
	if !valid {
		return true, false, "invalid hoxi-media arguments"
	}
	if denyReason, denied := sessionDeniedToolReason(rec, mediaTool, mediaArgs); denied {
		return true, false, denyReason
	}
	encodedArgs, _ := json.Marshal(mediaArgs)
	if ok, doomReason := s.gateDoomLoopKeyed(r, cred, doomKey, mediaTool, encodedArgs, callID); !ok {
		return true, false, doomReason
	}
	ok, gateReason := s.gateHoxiMediaToolCall(r, cred, rec, mediaTool, mediaArgs, callID)
	if !ok {
		return true, false, gateReason
	}
	if digest, dOK := canonicalMediaActionDigest(mediaTool, mediaArgs); dOK {
		s.gate.stashMediaMCPTicket(cred.sessionID, digest)
	}
	return true, true, ""
}

// gateExternalBuiltInMCPHookCall routes PreToolUse hook calls targeting Hoxi's
// built-in dynamic MCP servers (hoxi-browser, hoxi-computer, and hoxi-media) cleanly.
func (s *Service) gateExternalBuiltInMCPHookCall(
	r *http.Request,
	cred hookCredential,
	rec SessionRecord,
	tool string,
	args map[string]interface{},
	callID, doomKey string,
) (handled, approved bool, reason string) {
	if handled, approved, reason = s.gateExternalBrowserMCPHookCall(r, cred, rec, tool, args, callID, doomKey); handled {
		return handled, approved, reason
	}
	if handled, approved, reason = s.gateExternalComputerMCPHookCall(r, cred, rec, tool, args, callID, doomKey); handled {
		return handled, approved, reason
	}
	return s.gateExternalMediaMCPHookCall(r, cred, rec, tool, args, callID, doomKey)
}

// GateMediaMCPAction enforces Hoxi's unified media tool approval gate on
// /api/hoxi/media/mcp across hook-backed and non-hook external CLI runtimes.
func (s *Service) GateMediaMCPAction(
	ctx context.Context,
	sessionID, runtimeName, mode, messageID, toolName string,
	rawInput json.RawMessage,
) error {
	if s == nil {
		return errors.New("runner service unavailable")
	}
	canonical := strings.ToLower(strings.TrimSpace(toolName))
	if !IsBuiltInMediaMCPToolName(canonical) {
		return fmt.Errorf("unknown media tool %q", toolName)
	}
	var args map[string]interface{}
	if len(strings.TrimSpace(string(rawInput))) > 0 {
		var err error
		args, err = decodeNativePermissionArgs(rawInput)
		if err != nil {
			return err
		}
	} else {
		args = map[string]interface{}{}
	}
	sid := strings.TrimSpace(sessionID)
	effRec, ok := s.effectiveSessionRecord(sid)
	if !ok {
		effRec, ok = s.store.Meta(sid)
	}
	if !ok {
		return errors.New("Hoxi session no longer exists")
	}
	if strings.TrimSpace(mode) != "" {
		effRec.Mode = strings.TrimSpace(mode)
	}
	if reason, denied := sessionDeniedToolReason(effRec, canonical, args); denied {
		return fmt.Errorf("%s", reason)
	}
	if canonical == BuiltInMediaModelsToolName {
		return nil
	}
	if isReadOnlyMode(effRec.Mode) {
		return fmt.Errorf("%s is disabled in read-only mode", canonical)
	}
	if digest, dOK := canonicalMediaActionDigest(canonical, args); dOK && s.gate.consumeMediaMCPTicket(sid, digest) {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/api/hoxi/media/mcp", nil)
	if err != nil {
		return err
	}
	cred := hookCredential{
		runtime:   firstNonEmptyStr(strings.TrimSpace(runtimeName), strings.TrimSpace(effRec.Runtime)),
		sessionID: sid,
		messageID: strings.TrimSpace(messageID),
	}
	encodedArgs, _ := json.Marshal(args)
	if ok, doomReason := s.gateDoomLoopKeyed(req, cred, sid, canonical, encodedArgs, ""); !ok {
		return errors.New(doomReason)
	}
	approved, reason := s.gateHoxiMediaToolCall(req, cred, effRec, canonical, args, "")
	if !approved {
		return errors.New(firstNonEmptyStr(reason, "The user rejected the "+canonical+" call in Hoxi"))
	}
	return nil
}
