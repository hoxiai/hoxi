package runner

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/hoxiai/hoxi/internal/agyhook"
)

// `claude -p --permission-prompts none` denies every tool that would prompt,
// so Claude Code turns get a PreToolUse HTTP hook through `--settings`.
// The hook is per process: nothing is written to ~/.claude, and a Claude
// Code session started outside Hoxi never sees it. An `allow` reply grants
// the call in headless mode, `deny` blocks it and the reason reaches the
// model. If the gate is unreachable or replies with something else, Claude
// falls back to its own policy, which denies the call (fail-closed).
// docs/claude-code-approval-hook.md records the probe results.

const (
	claudeHookPreToolPath = "/api/hoxi/runner/hook/claude-pretool"
	claudeHookTokenEnv    = "HOXI_HOOK_TOKEN"
	claudeHookSessionEnv  = "HOXI_RUNNER_SESSION_ID"
)

type claudeHookPayload struct {
	SessionID      string `json:"session_id"`
	AgentID        string `json:"agent_id"`
	Cwd            string `json:"cwd"`
	PermissionMode string `json:"permission_mode"`
	HookEventName  string `json:"hook_event_name"`
	ToolName       string `json:"tool_name"`
	ToolUseID      string `json:"tool_use_id"`
	ToolInput      struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	} `json:"tool_input"`
	// rawInput is tool_input verbatim, for repeat detection.
	rawInput json.RawMessage
}

type claudeHookOutput struct {
	HookSpecificOutput *claudeHookDecision `json:"hookSpecificOutput,omitempty"`
}

type claudeHookDecision struct {
	HookEventName            string `json:"hookEventName"`
	PermissionDecision       string `json:"permissionDecision"`
	PermissionDecisionReason string `json:"permissionDecisionReason,omitempty"`
}

// claudeHookSettings is the inline `--settings` document. Claude Code
// expands the header variables from its own environment, so the token never
// appears in argv.
func claudeHookSettings(hookURL string) string {
	return claudeHookSettingsWithFast(hookURL, false)
}

func claudeHookSettingsWithFast(hookURL string, fastMode bool) string {
	doc := map[string]interface{}{}
	if fastMode {
		doc["fastMode"] = true
	}
	if strings.TrimSpace(hookURL) != "" {
		doc["hooks"] = map[string]interface{}{
			"PreToolUse": []interface{}{map[string]interface{}{
				// Every tool is seen for doom-loop detection; only Bash is gated.
				"matcher": "*",
				"hooks": []interface{}{map[string]interface{}{
					"type":    "http",
					"url":     hookURL,
					"timeout": agyhook.TimeoutSeconds,
					"headers": map[string]string{
						"Authorization":       "Bearer $" + claudeHookTokenEnv,
						agyhook.HeaderSession: "$" + claudeHookSessionEnv,
					},
					"allowedEnvVars": []string{claudeHookTokenEnv, claudeHookSessionEnv},
				}},
			}},
		}
	}
	return string(marshalJSON(doc, false))
}

func supportsClaudeCLIFastMode(modelID string) bool {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	if lower == "" || lower == "default" || lower == "auto" {
		return true
	}
	if strings.Contains(lower, "haiku") || strings.Contains(lower, "sonnet") {
		return false
	}
	return strings.Contains(lower, "opus") ||
		strings.Contains(lower, "fable") ||
		strings.Contains(lower, "mythos")
}

// issueClaudeHook returns the extra argv and environment for one Claude Code
// turn. Read-only modes (plan, ask) keep Claude's own read-only policy, so they
// get no hook.
func (s *Service) issueClaudeHook(mode, sessionID, messageID string) ([]string, []string, func()) {
	return s.issueClaudeTurnSettings(mode, "", sessionID, messageID, false)
}

func (s *Service) issueClaudeTurnSettings(mode, modelID, sessionID, messageID string, fastMode bool) ([]string, []string, func()) {
	enableFast := fastMode && supportsClaudeCLIFastMode(modelID)
	if isReadOnlyMode(mode) {
		if enableFast {
			return []string{"--settings", claudeHookSettingsWithFast("", true)}, nil, func() {}
		}
		return nil, nil, func() {}
	}
	base, token, revoke := s.issueHookCredential(string(RuntimeClaudeCode), sessionID, messageID)
	if base == "" {
		if enableFast {
			return []string{"--settings", claudeHookSettingsWithFast("", true)}, nil, revoke
		}
		return nil, nil, revoke
	}
	args := []string{"--settings", claudeHookSettingsWithFast(base+claudeHookPreToolPath, enableFast)}
	env := withLoopbackNoProxy([]string{
		claudeHookTokenEnv + "=" + token,
		claudeHookSessionEnv + "=" + sessionID,
	})
	return args, env, revoke
}

func (s *Service) issueSideChatClaudeHook(sessionID, messageID string) ([]string, []string, func()) {
	base, token, revoke := s.issueSideChatHookCredential(string(RuntimeClaudeCode), sessionID, messageID)
	if base == "" {
		return nil, nil, revoke
	}
	args := []string{"--settings", claudeHookSettings(base + claudeHookPreToolPath)}
	env := withLoopbackNoProxy([]string{
		claudeHookTokenEnv + "=" + token,
		claudeHookSessionEnv + "=" + sessionID,
	})
	return args, env, revoke
}

// withLoopbackNoProxy keeps a user's HTTP(S)_PROXY from routing the hook
// callback away from 127.0.0.1, which would deny every gated command.
func withLoopbackNoProxy(env []string) []string {
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		cur := os.Getenv(key)
		if cur != "" {
			cur += ","
		}
		env = append(env, key+"="+cur+"127.0.0.1,localhost,::1")
	}
	return env
}

func (s *Service) handleClaudeHookPreTool(w http.ResponseWriter, r *http.Request) {
	cred, ok := s.authorizeHook(w, r, string(RuntimeClaudeCode))
	if !ok {
		return
	}
	var payload claudeHookPayload
	var raw struct {
		ToolInput json.RawMessage `json:"tool_input"`
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err == nil {
		err = json.Unmarshal(body, &payload)
	}
	if err != nil || json.Unmarshal(body, &raw) != nil {
		writeClaudeHookDecision(w, "deny", "Hoxi could not parse the tool call")
		return
	}
	payload.rawInput = raw.ToolInput
	decision, reason := s.decideClaudeHookCall(r, cred, payload)
	writeClaudeHookDecision(w, decision, reason)
}

// decideClaudeHookCall returns "allow", "deny", or "" to leave the call to
// Claude Code's own permission mode.
func (s *Service) decideClaudeHookCall(r *http.Request, cred hookCredential, p claudeHookPayload) (string, string) {
	if cred.sideChatDenyAll {
		return "deny", sideChatToolDeniedReason
	}
	rec, ok := s.store.Meta(cred.sessionID)
	if !ok {
		return "deny", "Hoxi session no longer exists"
	}
	if eff, eOK := s.effectiveSessionRecord(cred.sessionID); eOK {
		applyEffectiveSessionPolicy(&rec, eff)
	}
	if p.SessionID != "" && rec.ExternalID != "" && p.SessionID != rec.ExternalID {
		return "deny", "Claude Code session does not belong to this Hoxi session"
	}
	var argsMap map[string]interface{}
	if len(p.rawInput) > 0 {
		_ = json.Unmarshal(p.rawInput, &argsMap)
	}
	if reason, denied := sessionDeniedToolReason(rec, p.ToolName, argsMap); denied {
		return "deny", reason
	}
	cred.subagentSessionID = s.resolveClaudeHookSubagentID(cred.sessionID, p.AgentID, p.ToolUseID)
	earlySubKey := ""
	if cred.subagentSessionID == "" && strings.TrimSpace(p.AgentID) != "" {
		cred.syntheticChild = true
		earlySubKey = subagentSyntheticLeaseKey(cred.sessionID, "claude", p.AgentID)
	}
	doomKey := doomLoopScopedKey(cred.sessionID, firstNonEmptyStr(cred.subagentSessionID, earlySubKey))
	if !strings.EqualFold(p.PermissionMode, "plan") {
		if handled, approved, reason := s.gateExternalBuiltInMCPHookCall(r, cred, rec, p.ToolName, argsMap, p.ToolUseID, doomKey); handled {
			if approved {
				return "allow", ""
			}
			return "deny", reason
		}
	}
	if ok, reason := s.gateDoomLoopKeyed(r, cred, doomKey, p.ToolName, p.rawInput, p.ToolUseID); !ok {
		return "deny", reason
	}
	if strings.EqualFold(p.PermissionMode, "plan") {
		return "", ""
	}
	lowerTool := strings.ToLower(strings.TrimSpace(p.ToolName))
	// Monitor runs its `command` in a background shell, so it takes the same
	// command policy as Bash instead of the generic tool gate.
	if lowerTool == "bash" || lowerTool == "monitor" {
		approved, reason := s.gateCommand(r, cred, rec, approvalAsk{
			command:     p.ToolInput.Command,
			cwd:         p.Cwd,
			description: p.ToolInput.Description,
			callID:      p.ToolUseID,
			source:      string(RuntimeClaudeCode),
		})
		if approved {
			return "allow", ""
		}
		return "deny", reason
	}

	if isBuiltInHoxiQuestionMCPCall(p.ToolName, argsMap) ||
		isBuiltInHoxiPolicyStatusMCPCall(p.ToolName, argsMap) {
		return "allow", ""
	}
	if isQuestionToolName(lowerTool) {
		return s.gateQuestion(r, cred, rec, p.ToolName, argsMap, p.ToolUseID)
	}
	baseDir := firstNonEmptyStr(strings.TrimSpace(p.Cwd), rec.WorktreePath)
	if reason, denied := sessionToolWriteViolation(rec, baseDir, p.ToolName, argsMap); denied {
		return "deny", reason
	}

	switch {
	case lowerTool == "edit" || lowerTool == "multiedit" || lowerTool == "write" || lowerTool == "notebookedit":
		path := resolveHookToolPath(baseDir, argsMap)
		leaseSessionID := firstNonEmptyStr(cred.subagentSessionID, earlySubKey, cred.sessionID)
		if s.hookEditAutoApproved(cred, rec, baseDir, p.ToolName, argsMap, path, string(RuntimeClaudeCode)) {
			if ok, reason := s.acquireHookFileLease(r.Context(), leaseSessionID, path); !ok {
				return "deny", reason
			}
			return "", ""
		}
		if approved, reason := s.gateToolCallIn(r, cred, p.ToolName, argsMap, p.ToolUseID, p.Cwd); approved {
			if path != "" {
				if ok, reason := s.acquireHookFileLease(r.Context(), leaseSessionID, path); !ok {
					return "deny", reason
				}
			}
			return "allow", ""
		} else {
			return "deny", reason
		}

	case lowerTool == "read" || lowerTool == "notebookread":
		readRoots, _ := s.sessionWorkspaceRoots(rec)
		if allReadPathsSafeInRoots(baseDir, readRoots, argsMap, true) ||
			s.isReadToolAllowedInBoundWorkStoreTmp(rec, baseDir, readRoots, p.ToolName, argsMap) {
			return "", ""
		}
		if approved, reason := s.gateToolCallIn(r, cred, p.ToolName, argsMap, p.ToolUseID, p.Cwd); approved {
			return "allow", ""
		} else {
			return "deny", reason
		}

	case lowerTool == "glob" || lowerTool == "grep" || lowerTool == "ls":
		readRoots, _ := s.sessionWorkspaceRoots(rec)
		scope := resolveReadToolScope(baseDir, readRoots, lowerTool, argsMap)
		if isSafeReadCwd(readRoots, p.Cwd) && isSafeReadScope(scope) {
			return "", ""
		}
		if approved, reason := s.gateToolCallIn(r, cred, p.ToolName, argsMap, p.ToolUseID, p.Cwd); approved {
			return "allow", ""
		} else {
			return "deny", reason
		}

	case isClaudePassthroughTool(lowerTool):
		return "", ""
	}

	// Unknown and external/network/MCP tools are never passed through: the
	// approval policy decides them like every other runtime's requests.
	if approved, reason := s.gateToolCallIn(r, cred, p.ToolName, argsMap, p.ToolUseID, p.Cwd); approved {
		return "allow", ""
	} else {
		return "deny", reason
	}
}

var claudePassthroughTools = map[string]bool{
	"todowrite":     true,
	"todoread":      true,
	"write_todos":   true, // Gemini CLI's todo list
	"task":          true,
	"agent":         true,
	"exitplanmode":  true,
	"enterplanmode": true,
	"skill":         true,
	"slashcommand":  true,
	"toolsearch":    true,
	"taskoutput":    true,
	"taskstop":      true,
}

func (s *Service) resolveClaudeHookSubagentID(parentSessionID, agentID, toolUseID string) string {
	aid := strings.TrimSpace(agentID)
	cid := strings.TrimSpace(toolUseID)
	if aid == "" && cid == "" {
		return ""
	}
	s.mu.Lock()
	ap := s.procs[parentSessionID]
	s.mu.Unlock()
	if ap != nil {
		if subID := strings.TrimSpace(ap.lookupSubagentSessionID(aid, cid)); subID != "" {
			return subID
		}
	}
	if aid != "" && s.store != nil {
		for _, info := range s.store.List("") {
			if info.ParentID != parentSessionID {
				continue
			}
			if child, ok := s.store.Meta(info.ID); ok && child.Subagent && strings.TrimSpace(child.ExternalID) == aid {
				return child.ID
			}
		}
	}
	return ""
}

func isClaudePassthroughTool(lowerTool string) bool {
	return claudePassthroughTools[lowerTool]
}

func writeClaudeHookDecision(w http.ResponseWriter, decision, reason string) {
	out := claudeHookOutput{}
	if decision != "" {
		out.HookSpecificOutput = &claudeHookDecision{
			HookEventName:            "PreToolUse",
			PermissionDecision:       decision,
			PermissionDecisionReason: reason,
		}
	}
	writeJSON(w, http.StatusOK, out)
}
