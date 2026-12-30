package runner

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/agyhook"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/sandbox"
)

const (
	geminiHookPreToolPath   = "/api/hoxi/runner/hook/gemini-pretool"
	geminiCLIHomeEnv        = "GEMINI_CLI_HOME"
	geminiTrustWorkspaceEnv = "GEMINI_CLI_TRUST_WORKSPACE"
)

type geminiHookPayload struct {
	SessionID     string          `json:"session_id"`
	Cwd           string          `json:"cwd"`
	HookEventName string          `json:"hook_event_name"`
	ToolName      string          `json:"tool_name"`
	ToolUseID     string          `json:"tool_use_id"`
	ToolID        string          `json:"tool_id"`
	ToolInput     json.RawMessage `json:"tool_input"`
}

func geminiHookSettings(exe string) []byte {
	return geminiHookSettingsWithMCP(exe, true, nil)
}

func isGeminiMCPSuppressed(raw any) bool {
	if raw == nil {
		return true
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	if enabled, ok := m["enabled"].(bool); ok && !enabled {
		return true
	}
	if disabled, ok := m["disabled"].(bool); ok && disabled {
		return true
	}
	return false
}

func geminiHookSettingsWithMCP(exe string, includeHooks bool, extraMCP map[string]any) []byte {
	doc := map[string]interface{}{}
	if gRoot := agentcli.GeminiHomeDir(); gRoot != "" {
		if raw, err := os.ReadFile(filepath.Join(gRoot, "settings.json")); err == nil {
			var userDoc map[string]interface{}
			if json.Unmarshal(raw, &userDoc) == nil {
				for _, k := range []string{"security", "env", "model", "general", "mcpServers", "context", "ide", "selectedAuthType"} {
					if v, ok := userDoc[k]; ok {
						doc[k] = v
					}
				}
			}
		}
	}
	if len(extraMCP) > 0 {
		merged := map[string]interface{}{}
		if existing, ok := doc["mcpServers"].(map[string]interface{}); ok {
			for k, v := range existing {
				merged[k] = v
			}
		}
		for k, v := range extraMCP {
			if isGeminiMCPSuppressed(v) {
				delete(merged, k)
				continue
			}
			merged[k] = v
		}
		doc["mcpServers"] = merged
	}
	secMap, _ := doc["security"].(map[string]interface{})
	if secMap == nil {
		secMap = map[string]interface{}{}
	}
	secMap["folderTrust"] = map[string]interface{}{
		"enabled": false,
	}
	doc["security"] = secMap
	if includeHooks && strings.TrimSpace(exe) != "" {
		doc["hooksConfig"] = map[string]interface{}{
			"enabled":       true,
			"notifications": false,
		}
		toolsMap, _ := doc["tools"].(map[string]interface{})
		if toolsMap == nil {
			toolsMap = map[string]interface{}{}
		}
		toolsMap["enableHooks"] = true
		doc["tools"] = toolsMap
		doc["hooks"] = map[string]interface{}{
			"BeforeTool": []interface{}{map[string]interface{}{
				"matcher": ".*",
				"hooks": []interface{}{map[string]interface{}{
					"name":    agyHookName,
					"type":    "command",
					"command": agyHookCommand(exe),
					"timeout": agyhook.TimeoutSeconds * 1000,
				}},
			}},
		}
	}
	return marshalJSON(doc, true)
}

func geminiTurnHome(baseDir, sessionID, messageID string) string {
	return filepath.Join(baseDir, fmt.Sprintf("gemini-home-%s-%s", sessionID, messageID))
}

// Linux seals the Hoxi state tree. Bind only the current hook's private
// state.json, never the settings, the user's state symlink or a sibling turn.
func (s *Service) bindGeminiTurnState(p *sandbox.Profile, sessionID string, env []string) error {
	var token, dir string
	for _, kv := range env {
		key, value, _ := strings.Cut(kv, "=")
		switch key {
		case agyhook.EnvHookToken:
			token = value
		case geminiCLIHomeEnv:
			dir = value
		}
	}
	if token == "" || dir == "" {
		return nil
	}
	cred, ok := s.gate.lookup(token)
	root := resolveExistingAncestors(hoxipaths.Home())
	if !ok || cred.runtime != string(RuntimeGeminiCLI) || cred.sessionID != sessionID ||
		!validStoreID(sessionID) || !validStoreID(cred.messageID) || !filepath.IsAbs(root) {
		return fmt.Errorf("invalid Gemini sandbox turn")
	}
	expected := geminiTurnHome(filepath.Join(root, "sandbox"), sessionID, cred.messageID)
	dot := filepath.Join(expected, ".gemini")
	if actual, err := filepath.EvalSymlinks(filepath.Join(dir, ".gemini")); err != nil || actual != dot {
		return fmt.Errorf("invalid Gemini sandbox home")
	}
	state := filepath.Join(dot, "state.json")
	for i := range p.Filesystem.WriteRestrictions {
		r := &p.Filesystem.WriteRestrictions[i]
		if r.Root.Path == root {
			if err := snapshotGeminiState(state); err != nil {
				return err
			}
			r.AllowWrite = append(r.AllowWrite, sandbox.PathRule{Path: state, Kind: sandbox.PathLiteral})
			return nil
		}
	}
	return fmt.Errorf("missing Gemini sandbox home restriction")
}

func snapshotGeminiState(state string) error {
	data := []byte("{}\n")
	if st, err := os.Lstat(state); err == nil {
		src := state
		if st.Mode()&os.ModeSymlink != 0 {
			src = filepath.Join(geminiHomeDir(), "state.json")
			if link, err := os.Readlink(state); err != nil || link != src {
				return fmt.Errorf("invalid Gemini state link")
			}
		}
		const limit = 4 << 20
		if info, err := os.Lstat(src); err != nil || !info.Mode().IsRegular() || info.Size() > limit {
			return fmt.Errorf("invalid Gemini state file")
		}
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		data, err = io.ReadAll(io.LimitReader(f, limit+1))
		_ = f.Close()
		if err != nil || len(data) > limit {
			return fmt.Errorf("cannot snapshot Gemini state")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	// Atomic replacement also breaks hard links before granting file access.
	return writeFileAtomic(state, data)
}

func writeGeminiHookHome(sessionID, messageID, exe string) (string, string, error) {
	return writeGeminiHookHomeWithMCP(sessionID, messageID, exe, true, nil)
}

func writeGeminiHookHomeWithMCP(sessionID, messageID, exe string, includeHooks bool, extraMCP map[string]any) (string, string, error) {
	baseDir := filepath.Join(hoxipaths.Home(), "sandbox")
	if strings.TrimSpace(hoxipaths.Home()) == "" {
		baseDir = os.TempDir()
	}
	homeDir := geminiTurnHome(baseDir, sessionID, messageID)
	dotGemini := filepath.Join(homeDir, ".gemini")
	if err := os.MkdirAll(dotGemini, 0o700); err != nil {
		return "", "", err
	}
	if gRoot := agentcli.GeminiHomeDir(); gRoot != "" {
		if err := os.MkdirAll(gRoot, 0o700); err == nil {
			for _, subDir := range []string{"tmp", "history"} {
				_ = os.MkdirAll(filepath.Join(gRoot, subDir), 0o700)
			}
			for _, entry := range []string{
				"oauth_creds.json",
				"google_accounts.json",
				"mcp-oauth-tokens-v2.json",
				"mcp-oauth-tokens.json",
				"state.json",
				"projects.json",
				"trustedFolders.json",
				"installation_id",
				"user_id",
				"tmp",
				"history",
			} {
				src := filepath.Join(gRoot, entry)
				if _, err := os.Stat(src); err == nil {
					linkOrCopyGeminiEntry(src, filepath.Join(dotGemini, entry))
				}
			}
		}
	}
	data := append(geminiHookSettingsWithMCP(exe, includeHooks, extraMCP), '\n')
	settingsPath := filepath.Join(dotGemini, "settings.json")
	if err := os.WriteFile(settingsPath, data, 0o600); err != nil {
		_ = os.RemoveAll(homeDir)
		return "", "", err
	}
	_ = os.WriteFile(filepath.Join(homeDir, "settings.json"), data, 0o600)
	return homeDir, settingsPath, nil
}

// linkOrCopyGeminiEntry prefers a symlink, falling back to an NTFS/POSIX hard
// link or a 0600 file copy when the OS denies unprivileged symlinks (Windows
// without Developer Mode).
func linkOrCopyGeminiEntry(src, dst string) {
	if os.Symlink(src, dst) == nil {
		return
	}
	info, err := os.Stat(src)
	if err != nil {
		return
	}
	if info.IsDir() {
		_ = os.MkdirAll(dst, 0o700)
		return
	}
	if os.Link(src, dst) == nil {
		return
	}
	if raw, err := os.ReadFile(src); err == nil {
		_ = os.WriteFile(dst, raw, 0o600)
	}
}

// issueGeminiHook prepares a per-turn GEMINI_CLI_HOME directory wiring Gemini
// CLI's BeforeTool hook to `hoxi agy-hook` (without triggering the root-uid
// check on GEMINI_CLI_SYSTEM_SETTINGS_PATH or executing broken third-party
// hooks from ~/.gemini/settings.json) and returns the environment variables
// and cleanup function. Read-only modes rely on `--approval-mode plan` and get no hook.
func (s *Service) issueGeminiHook(mode, sessionID, messageID string) ([]string, func()) {
	return s.issueGeminiHookWithMCP(mode, sessionID, messageID, nil)
}

func (s *Service) issueGeminiHookWithMCP(mode, sessionID, messageID string, extraMCP map[string]any) ([]string, func()) {
	if isReadOnlyMode(mode) {
		if len(extraMCP) == 0 {
			return nil, func() {}
		}
		homeDir, _, err := writeGeminiHookHomeWithMCP(sessionID, messageID, "", false, extraMCP)
		if err != nil {
			return nil, func() {}
		}
		env := withLoopbackNoProxy([]string{
			geminiCLIHomeEnv + "=" + homeDir,
			geminiTrustWorkspaceEnv + "=true",
		})
		return env, func() { _ = os.RemoveAll(homeDir) }
	}
	base, token, revoke := s.issueHookCredential(string(RuntimeGeminiCLI), sessionID, messageID)
	if base == "" {
		if len(extraMCP) == 0 {
			return nil, revoke
		}
		homeDir, _, err := writeGeminiHookHomeWithMCP(sessionID, messageID, "", false, extraMCP)
		if err != nil {
			return nil, revoke
		}
		env := withLoopbackNoProxy([]string{
			geminiCLIHomeEnv + "=" + homeDir,
			geminiTrustWorkspaceEnv + "=true",
		})
		return env, func() {
			revoke()
			_ = os.RemoveAll(homeDir)
		}
	}
	exe, err := currentHookExecutable()
	if err != nil || strings.TrimSpace(exe) == "" {
		revoke()
		return nil, func() {}
	}
	homeDir, _, err := writeGeminiHookHomeWithMCP(sessionID, messageID, exe, true, extraMCP)
	if err != nil {
		revoke()
		return nil, func() {}
	}
	hookBin := exe
	if looksLikeGoTestBinary(exe) {
		hookBin = ""
	}
	env := withLoopbackNoProxy([]string{
		geminiCLIHomeEnv + "=" + homeDir,
		geminiTrustWorkspaceEnv + "=true",
		agyhook.EnvSessionID + "=" + sessionID,
		agyhook.EnvHookURL + "=" + base + geminiHookPreToolPath,
		agyhook.EnvHookToken + "=" + token,
		agyhook.EnvHookBin + "=" + hookBin,
	})
	cleanup := func() {
		revoke()
		_ = os.RemoveAll(homeDir)
	}
	return env, cleanup
}

func (s *Service) handleGeminiHookPreTool(w http.ResponseWriter, r *http.Request) {
	cred, ok := s.authorizeHook(w, r, string(RuntimeGeminiCLI))
	if !ok {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	var payload geminiHookPayload
	if err != nil || json.Unmarshal(body, &payload) != nil {
		writeHookDecision(w, "deny", "Hoxi could not parse the tool call")
		return
	}
	decision, reason := s.decideGeminiHookCall(r, cred, payload)
	writeHookDecision(w, decision, reason)
}

func (s *Service) decideGeminiHookCall(r *http.Request, cred hookCredential, p geminiHookPayload) (string, string) {
	rec, ok := s.store.Meta(cred.sessionID)
	if !ok {
		return "deny", "Hoxi session no longer exists"
	}
	if eff, eOK := s.effectiveSessionRecord(cred.sessionID); eOK {
		applyEffectiveSessionPolicy(&rec, eff)
	}
	if p.SessionID != "" && rec.ExternalID != "" && p.SessionID != rec.ExternalID {
		return "deny", "Gemini CLI session does not belong to this Hoxi session"
	}
	var argsMap map[string]interface{}
	if len(p.ToolInput) > 0 {
		_ = json.Unmarshal(p.ToolInput, &argsMap)
	}
	if reason, denied := sessionDeniedToolReason(rec, p.ToolName, argsMap); denied {
		return "deny", reason
	}
	callID := firstNonEmptyStr(p.ToolUseID, p.ToolID)
	if handled, approved, reason := s.gateExternalBuiltInMCPHookCall(r, cred, rec, p.ToolName, argsMap, callID, cred.sessionID); handled {
		if approved {
			return "allow", ""
		}
		return "deny", reason
	}
	if ok, reason := s.gateDoomLoop(r, cred, p.ToolName, p.ToolInput, callID); !ok {
		return "deny", reason
	}

	lowerTool := strings.ToLower(strings.TrimSpace(p.ToolName))
	if isBuiltInHoxiQuestionMCPCall(p.ToolName, argsMap) ||
		isBuiltInHoxiPolicyStatusMCPCall(p.ToolName, argsMap) {
		return "allow", ""
	}
	if isQuestionToolName(lowerTool) {
		return s.gateQuestion(r, cred, rec, p.ToolName, argsMap, callID)
	}
	baseDir := firstNonEmptyStr(strings.TrimSpace(p.Cwd), rec.WorktreePath)
	if reason, denied := sessionToolWriteViolation(rec, baseDir, p.ToolName, argsMap); denied {
		return "deny", reason
	}

	if lowerTool == "run_shell_command" || lowerTool == "bash" || lowerTool == "shell" || lowerTool == "run_command" {
		cmd := firstString(argsMap["command"], argsMap["cmd"], argsMap["CommandLine"])
		desc := firstString(argsMap["description"], argsMap["toolSummary"])
		dir := firstNonEmptyStr(
			resolveHookToolPath(baseDir, map[string]interface{}{
				"dir_path":  argsMap["dir_path"],
				"dirPath":   argsMap["dirPath"],
				"directory": argsMap["directory"],
			}),
			p.Cwd,
		)
		approved, reason := s.gateCommand(r, cred, rec, approvalAsk{
			command:     cmd,
			cwd:         dir,
			description: desc,
			callID:      callID,
			source:      string(RuntimeGeminiCLI),
		})
		if approved {
			return "allow", ""
		}
		return "deny", reason
	}

	switch {
	case lowerTool == "write_file" || lowerTool == "replace" || lowerTool == "edit" || lowerTool == "write":
		path := resolveHookToolPath(baseDir, argsMap)
		if s.hookEditAutoApproved(cred, rec, baseDir, p.ToolName, argsMap, path, string(RuntimeGeminiCLI)) {
			if ok, reason := s.acquireHookFileLease(r.Context(), cred.sessionID, path); !ok {
				return "deny", reason
			}
			return "allow", ""
		}
		if approved, reason := s.gateToolCallIn(r, cred, p.ToolName, argsMap, callID, p.Cwd); approved {
			if path != "" {
				if ok, reason := s.acquireHookFileLease(r.Context(), cred.sessionID, path); !ok {
					return "deny", reason
				}
			}
			return "allow", ""
		} else {
			return "deny", reason
		}

	case lowerTool == "read_file" || lowerTool == "read_many_files":
		readRoots, _ := s.sessionWorkspaceRoots(rec)
		if allReadPathsSafeInRoots(baseDir, readRoots, argsMap, true) ||
			s.isReadToolAllowedInBoundWorkStoreTmp(rec, baseDir, readRoots, p.ToolName, argsMap) {
			return "allow", ""
		}
		if approved, reason := s.gateToolCallIn(r, cred, p.ToolName, argsMap, callID, p.Cwd); approved {
			return "allow", ""
		} else {
			return "deny", reason
		}

	case lowerTool == "list_directory" || lowerTool == "glob" || lowerTool == "search_file_content" || lowerTool == "grep_search" || lowerTool == "grep" || lowerTool == "ls":
		readRoots, _ := s.sessionWorkspaceRoots(rec)
		scope := resolveReadToolScope(baseDir, readRoots, lowerTool, argsMap)
		if isSafeReadCwd(readRoots, p.Cwd) && isSafeReadScope(scope) {
			return "allow", ""
		}
		if approved, reason := s.gateToolCallIn(r, cred, p.ToolName, argsMap, callID, p.Cwd); approved {
			return "allow", ""
		} else {
			return "deny", reason
		}

	case isClaudePassthroughTool(lowerTool):
		return "allow", ""
	}

	if approved, reason := s.gateToolCallIn(r, cred, p.ToolName, argsMap, callID, p.Cwd); approved {
		return "allow", ""
	} else {
		return "deny", reason
	}
}
