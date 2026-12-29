package runner

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

// SessionMCPResolver returns dynamic per-session MCP server definitions
// (keyed by server name, matching native MCP config entries) contributed by
// optional host extensions.
type SessionMCPResolver func(sessionID, directory string) map[string]any

var sessionMCPServerNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
var sessionMCPPathSegRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

type sessionMCPServer struct {
	Name             string
	Type             string // "remote" or "local"
	URL              string
	Headers          map[string]string
	Command          []string
	Env              map[string]string
	StartupTimeoutMs int
}

// SetSessionMCPResolver registers an optional per-session MCP server resolver
// used to mount dynamic session-scoped servers on external CLI runtimes.
func (s *Service) SetSessionMCPResolver(fn SessionMCPResolver) {
	if s == nil {
		return
	}
	s.sessionHooks.mu.Lock()
	s.sessionHooks.mcp = fn
	s.sessionHooks.mu.Unlock()
}

func (s *Service) resolveSessionMCPServers(sessionID, directory string) map[string]any {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	s.sessionHooks.mu.RLock()
	fn, policy := s.sessionHooks.mcp, s.sessionHooks.policy
	s.sessionHooks.mu.RUnlock()
	if fn == nil || s.isRuntimeIsolated(sessionID, policy) {
		return nil
	}
	return fn(sessionID, directory)
}

func parseSessionMCPServers(raw map[string]any) []sessionMCPServer {
	servers, _ := parseSessionMCPDirectives(raw)
	return servers
}

func parseSessionMCPDirectives(raw map[string]any) ([]sessionMCPServer, []string) {
	if len(raw) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(raw))
	for name := range raw {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]sessionMCPServer, 0, len(names))
	var suppressed []string
	for _, rawName := range names {
		name := strings.TrimSpace(rawName)
		if name == "" || !sessionMCPServerNameRe.MatchString(name) {
			continue
		}
		if raw[rawName] == nil {
			suppressed = append(suppressed, name)
			continue
		}
		cfg, ok := raw[rawName].(map[string]any)
		if !ok || len(cfg) == 0 {
			continue
		}
		if enabled, ok := cfg["enabled"].(bool); ok && !enabled {
			suppressed = append(suppressed, name)
			continue
		}
		if disabled, ok := cfg["disabled"].(bool); ok && disabled {
			suppressed = append(suppressed, name)
			continue
		}

		srv := sessionMCPServer{
			Name:             name,
			Headers:          extractStringMap(cfg["headers"]),
			Env:              extractStringMap(cfg["environment"]),
			StartupTimeoutMs: extractPositiveInt(cfg["startupTimeoutMs"]),
		}
		if len(srv.Env) == 0 {
			srv.Env = extractStringMap(cfg["env"])
		}
		if srv.StartupTimeoutMs <= 0 {
			srv.StartupTimeoutMs = extractPositiveInt(cfg["startupBudgetMs"])
		}
		if rawURL, ok := cfg["url"].(string); ok {
			srv.URL = strings.TrimSpace(rawURL)
		}
		srv.Command = extractCommandSlice(cfg["command"], cfg["args"])

		typ, _ := cfg["type"].(string)
		typ = strings.ToLower(strings.TrimSpace(typ))
		switch {
		case typ == "remote" || (srv.URL != "" && len(srv.Command) == 0):
			if srv.URL == "" {
				continue
			}
			srv.Type = "remote"
			out = append(out, srv)
		case typ == "local" || typ == "stdio" || len(srv.Command) > 0:
			if len(srv.Command) == 0 {
				continue
			}
			srv.Type = "local"
			out = append(out, srv)
		}
	}
	return out, suppressed
}

func extractStringMap(raw any) map[string]string {
	switch m := raw.(type) {
	case map[string]string:
		if len(m) == 0 {
			return nil
		}
		out := make(map[string]string, len(m))
		for k, v := range m {
			if strings.TrimSpace(k) != "" {
				out[k] = v
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case map[string]any:
		if len(m) == 0 {
			return nil
		}
		out := make(map[string]string, len(m))
		for k, v := range m {
			if strings.TrimSpace(k) == "" {
				continue
			}
			if sv, ok := v.(string); ok {
				out[k] = sv
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	default:
		return nil
	}
}

func extractCommandSlice(cmdRaw, argsRaw any) []string {
	var out []string
	switch c := cmdRaw.(type) {
	case string:
		if trimmed := strings.TrimSpace(c); trimmed != "" {
			out = append(out, trimmed)
		}
	case []string:
		for _, s := range c {
			if strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
	case []any:
		for _, item := range c {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
	}
	switch a := argsRaw.(type) {
	case []string:
		out = append(out, a...)
	case []any:
		for _, item := range a {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func extractPositiveInt(raw any) int {
	switch v := raw.(type) {
	case int:
		if v > 0 {
			return v
		}
	case int64:
		if v > 0 {
			return int(v)
		}
	case float64:
		if v > 0 {
			return int(v)
		}
	}
	return 0
}

func hasLoopbackMCPServer(servers []sessionMCPServer) bool {
	for _, srv := range servers {
		if srv.Type != "remote" || srv.URL == "" {
			continue
		}
		u, err := url.Parse(srv.URL)
		if err != nil {
			continue
		}
		host := strings.ToLower(strings.TrimSpace(u.Hostname()))
		if host == "127.0.0.1" || host == "localhost" || host == "::1" {
			return true
		}
	}
	return false
}

func sanitizeSessionMCPPathToken(raw, fallback string) string {
	cleaned := sessionMCPPathSegRe.ReplaceAllString(strings.TrimSpace(raw), "_")
	cleaned = strings.Trim(cleaned, "._-")
	if cleaned == "" {
		return fallback
	}
	if len(cleaned) > 64 {
		return cleaned[:64]
	}
	return cleaned
}

func sessionMCPSandboxBaseDir() string {
	if strings.TrimSpace(hoxipaths.Home()) != "" {
		return filepath.Join(hoxipaths.Home(), "sandbox")
	}
	return os.TempDir()
}

// sessionMCPCanonicalDir returns the single stable sandbox directory mounted
// via --add-dir for an Antigravity session so multi-turn conversations never
// accumulate duplicate timestamped session-mcp-* entries in Active Workspaces.
func sessionMCPCanonicalDir(sessionID string) string {
	token := sanitizeSessionMCPPathToken(sessionID, "session")
	return filepath.Join(sessionMCPSandboxBaseDir(), "session-mcp-"+token)
}

// sessionSharedScratchDir returns the parent/subagent shared scratch directory
// inside a session's canonical MCP sandbox.
func sessionSharedScratchDir(sessionID string) string {
	return filepath.Join(sessionMCPCanonicalDir(sessionID), "shared")
}

// sweepLegacySessionMCPDirs removes stale per-turn session-mcp-<sessionID>-*
// directories created before canonical per-session sandboxes were introduced.
func sweepLegacySessionMCPDirs(sessionID string) {
	baseDir := sessionMCPSandboxBaseDir()
	legacyPrefix := "session-mcp-" + sanitizeSessionMCPPathToken(sessionID, "session") + "-"
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), legacyPrefix) {
			_ = os.RemoveAll(filepath.Join(baseDir, entry.Name()))
		}
	}
}

// ensureCanonicalAgySessionMCPDir creates (or reuses) the single canonical
// sandbox directory for sessionID, prepares its shared/ scratch folder, and
// sweeps any legacy duplicate per-turn directories for the same session.
func ensureCanonicalAgySessionMCPDir(sessionID string) (string, error) {
	baseDir := sessionMCPSandboxBaseDir()
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return "", err
	}
	sweepLegacySessionMCPDirs(sessionID)
	dir := sessionMCPCanonicalDir(sessionID)
	if err := os.MkdirAll(filepath.Join(dir, "shared"), 0o700); err != nil {
		return "", err
	}
	_ = os.Chmod(dir, 0o700)
	_ = os.Chmod(filepath.Join(dir, "shared"), 0o700)
	return dir, nil
}

// cleanupSessionMCPDirs deletes canonical and legacy session-mcp sandbox
// directories when sessions are permanently removed.
func cleanupSessionMCPDirs(seen map[string]bool) {
	for sid := range seen {
		if strings.TrimSpace(sid) == "" {
			continue
		}
		_ = os.RemoveAll(sessionMCPCanonicalDir(sid))
		sweepLegacySessionMCPDirs(sid)
	}
}

func createSessionMCPDir(sessionID, messageID string) (string, error) {
	baseDir := sessionMCPSandboxBaseDir()
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return "", err
	}
	prefix := fmt.Sprintf("session-mcp-%s-%s-",
		sanitizeSessionMCPPathToken(sessionID, "session"),
		sanitizeSessionMCPPathToken(messageID, "turn"),
	)
	dir, err := os.MkdirTemp(baseDir, prefix)
	if err != nil {
		return "", err
	}
	_ = os.Chmod(dir, 0o700)
	return dir, nil
}

// prepareSessionMCPForTurn materializes dynamic per-session MCP server configs
// in the format each external CLI runtime understands, returning extra CLI flags,
// environment variables, optional Gemini settings.json entries, and a cleanup callback.
func (s *Service) prepareSessionMCPForTurn(
	rec SessionRecord,
	asstMsgID string,
	geminiUsesAgy bool,
) ([]string, []string, map[string]any, func()) {
	return s.prepareSessionMCPForTurnWithMode(rec, rec.Mode, asstMsgID, geminiUsesAgy)
}

func (s *Service) prepareSessionMCPForTurnWithMode(
	rec SessionRecord,
	mode, asstMsgID string,
	geminiUsesAgy bool,
) ([]string, []string, map[string]any, func()) {
	noop := func() {}
	extRaw := s.resolveSessionMCPServers(rec.ID, rec.WorktreePath)
	browserEntry, cleanupBrowser := s.resolveBrowserMCPEntry(rec, mode, asstMsgID)
	computerEntry, cleanupComputer := s.resolveComputerMCPEntry(rec, mode, asstMsgID)
	workflowEntry, cleanupWorkflow := s.resolveWorkflowMCPEntry(rec, mode, asstMsgID)
	mediaEntry, cleanupMedia := s.resolveMediaMCPEntry(rec, mode, asstMsgID)

	var raw map[string]any
	if len(extRaw) > 0 || len(browserEntry) > 0 || len(computerEntry) > 0 || len(workflowEntry) > 0 || len(mediaEntry) > 0 {
		raw = make(map[string]any, len(extRaw)+4)
		for k, v := range extRaw {
			raw[k] = v
		}
		if len(browserEntry) > 0 {
			raw[BuiltInBrowserMCPServerName] = browserEntry
		}
		if len(computerEntry) > 0 {
			raw[BuiltInComputerMCPServerName] = computerEntry
		}
		if len(workflowEntry) > 0 {
			raw[BuiltInWorkflowMCPServerName] = workflowEntry
		}
		if len(mediaEntry) > 0 {
			raw[BuiltInMediaMCPServerName] = mediaEntry
		}
	}

	cleanupBuiltins := func() {
		cleanupMedia()
		cleanupWorkflow()
		cleanupComputer()
		cleanupBrowser()
	}

	servers, suppressed := parseSessionMCPDirectives(raw)
	if len(servers) == 0 && len(suppressed) == 0 {
		cleanupBuiltins()
		return nil, nil, nil, noop
	}
	chainCleanup := func(inner func()) func() {
		return func() {
			if inner != nil {
				inner()
			}
			cleanupBuiltins()
		}
	}

	var extraEnv []string
	if hasLoopbackMCPServer(servers) {
		extraEnv = withLoopbackNoProxy(extraEnv)
	}

	switch {
	case rec.Runtime == string(RuntimeAntigravity) || (rec.Runtime == string(RuntimeGeminiCLI) && geminiUsesAgy):
		if len(servers) == 0 {
			cleanupBuiltins()
			return nil, nil, nil, noop
		}
		args, cleanup, err := writeAgySessionMCPConfig(rec.ID, asstMsgID, servers)
		if err != nil {
			cleanupBuiltins()
			return nil, nil, nil, noop
		}
		return args, extraEnv, nil, chainCleanup(cleanup)

	case rec.Runtime == string(RuntimeClaudeCode),
		rec.Runtime == string(RuntimeCodeBuddy),
		rec.Runtime == string(RuntimeQoder):
		if len(servers) == 0 {
			cleanupBuiltins()
			return nil, nil, nil, noop
		}
		args, cleanup, err := writeClaudeSessionMCPConfig(rec.ID, asstMsgID, servers)
		if err != nil {
			cleanupBuiltins()
			return nil, nil, nil, noop
		}
		return args, extraEnv, nil, chainCleanup(cleanup)

	case rec.Runtime == string(RuntimeGeminiCLI):
		return nil, extraEnv, buildGeminiSessionMCPMapWithSuppressions(servers, suppressed), chainCleanup(nil)

	case rec.Runtime == string(RuntimeCodex):
		args, env := buildCodexSessionMCPArgsAndEnvWithSuppressions(servers, suppressed)
		extraEnv = append(extraEnv, env...)
		return args, extraEnv, nil, chainCleanup(nil)

	case rec.Runtime == string(RuntimeOpenCode):
		ocEnv, err := buildOpenCodeSessionMCPEnv(os.Getenv("OPENCODE_CONFIG_CONTENT"), servers, suppressed)
		if err != nil || len(ocEnv) == 0 {
			cleanupBuiltins()
			return nil, nil, nil, noop
		}
		extraEnv = append(extraEnv, ocEnv...)
		return nil, extraEnv, nil, chainCleanup(nil)

	default:
		cleanupBuiltins()
		return nil, nil, nil, noop
	}
}

func writeAgySessionMCPConfig(sessionID, _ string, servers []sessionMCPServer) ([]string, func(), error) {
	dir, err := ensureCanonicalAgySessionMCPDir(sessionID)
	if err != nil {
		return nil, func() {}, err
	}
	agentsDir := filepath.Join(dir, ".agents")
	if err := os.MkdirAll(agentsDir, 0o700); err != nil {
		return nil, func() {}, err
	}
	mcpMap := make(map[string]any, len(servers))
	for _, srv := range servers {
		entry := map[string]any{}
		timeoutSec := 180
		if srv.StartupTimeoutMs > 0 {
			if sec := int(math.Ceil(float64(srv.StartupTimeoutMs) / 1000.0)); sec > timeoutSec {
				timeoutSec = sec
			}
		}
		entry["timeoutSeconds"] = timeoutSec
		if srv.Type == "remote" {
			entry["serverUrl"] = srv.URL
			if len(srv.Headers) > 0 {
				entry["headers"] = srv.Headers
			}
		} else {
			entry["command"] = srv.Command[0]
			if len(srv.Command) > 1 {
				entry["args"] = srv.Command[1:]
			}
			if len(srv.Env) > 0 {
				entry["env"] = srv.Env
			}
		}
		mcpMap[srv.Name] = entry
	}
	data := append(marshalJSON(map[string]any{"mcpServers": mcpMap}, true), '\n')
	cfgPath := filepath.Join(agentsDir, "mcp_config.json")
	if err := hoxipaths.WriteFileAtomic(cfgPath, data, 0o600); err != nil {
		return nil, func() {}, err
	}
	// Scrub per-turn bearer tokens on turn end while preserving the canonical
	// sandbox and its shared/ scratch directory across turns until session deletion.
	cleanup := func() {
		_ = os.Remove(cfgPath)
		_ = os.Remove(agentsDir)
	}
	return []string{"--add-dir", dir}, cleanup, nil
}

func writeClaudeSessionMCPConfig(sessionID, messageID string, servers []sessionMCPServer) ([]string, func(), error) {
	dir, err := createSessionMCPDir(sessionID, messageID)
	if err != nil {
		return nil, func() {}, err
	}
	mcpMap := make(map[string]any, len(servers))
	for _, srv := range servers {
		if srv.Type == "remote" {
			entry := map[string]any{
				"type": "http",
				"url":  srv.URL,
			}
			if len(srv.Headers) > 0 {
				entry["headers"] = srv.Headers
			}
			mcpMap[srv.Name] = entry
		} else {
			entry := map[string]any{
				"type":    "stdio",
				"command": srv.Command[0],
			}
			if len(srv.Command) > 1 {
				entry["args"] = srv.Command[1:]
			}
			if len(srv.Env) > 0 {
				entry["env"] = srv.Env
			}
			mcpMap[srv.Name] = entry
		}
	}
	data := append(marshalJSON(map[string]any{"mcpServers": mcpMap}, true), '\n')
	cfgPath := filepath.Join(dir, "mcp-config.json")
	if err := os.WriteFile(cfgPath, data, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return nil, func() {}, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	return []string{"--mcp-config", cfgPath}, cleanup, nil
}

func buildGeminiSessionMCPMap(servers []sessionMCPServer) map[string]any {
	return buildGeminiSessionMCPMapWithSuppressions(servers, nil)
}

func buildGeminiSessionMCPMapWithSuppressions(servers []sessionMCPServer, suppressed []string) map[string]any {
	mcpMap := make(map[string]any, len(servers)+len(suppressed))
	for _, srv := range servers {
		entry := map[string]any{}
		if srv.StartupTimeoutMs > 0 {
			entry["timeout"] = srv.StartupTimeoutMs
		}
		if srv.Type == "remote" {
			entry["httpUrl"] = srv.URL
			if len(srv.Headers) > 0 {
				entry["headers"] = srv.Headers
			}
		} else {
			entry["command"] = srv.Command[0]
			if len(srv.Command) > 1 {
				entry["args"] = srv.Command[1:]
			}
			if len(srv.Env) > 0 {
				entry["env"] = srv.Env
			}
		}
		mcpMap[srv.Name] = entry
	}
	for _, name := range suppressed {
		if _, exists := mcpMap[name]; !exists {
			mcpMap[name] = map[string]any{"enabled": false}
		}
	}
	return mcpMap
}

func buildCodexSessionMCPArgsAndEnv(servers []sessionMCPServer) ([]string, []string) {
	return buildCodexSessionMCPArgsAndEnvWithSuppressions(servers, nil)
}

func buildCodexSessionMCPArgsAndEnvWithSuppressions(servers []sessionMCPServer, suppressed []string) ([]string, []string) {
	var args []string
	var env []string
	enabledNames := make(map[string]bool, len(servers))
	for idx, srv := range servers {
		enabledNames[srv.Name] = true
		prefix := "mcp_servers." + strconv.Quote(srv.Name)
		if srv.Type == "remote" {
			args = append(args, "-c", prefix+".url="+strconv.Quote(srv.URL))
			if srv.StartupTimeoutMs > 0 {
				sec := int(math.Ceil(float64(srv.StartupTimeoutMs) / 1000.0))
				args = append(args, "-c", prefix+".startup_timeout_sec="+strconv.Itoa(sec))
			}
			if len(srv.Headers) > 0 {
				keys := make([]string, 0, len(srv.Headers))
				for k := range srv.Headers {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				hdrIdx := 0
				for _, k := range keys {
					val := srv.Headers[k]
					if strings.EqualFold(strings.TrimSpace(k), "Authorization") {
						trimmed := strings.TrimSpace(val)
						if len(trimmed) > 7 && strings.EqualFold(trimmed[:7], "Bearer ") {
							tok := strings.TrimSpace(trimmed[7:])
							if tok != "" {
								envName := fmt.Sprintf("HOXI_SESSION_MCP_BEARER_%d", idx)
								env = append(env, envName+"="+tok)
								args = append(args, "-c", prefix+".bearer_token_env_var="+strconv.Quote(envName))
								continue
							}
						}
					}
					envName := fmt.Sprintf("HOXI_SESSION_MCP_HDR_%d_%d", idx, hdrIdx)
					hdrIdx++
					env = append(env, envName+"="+val)
					args = append(args, "-c", prefix+".env_http_headers."+strconv.Quote(k)+"="+strconv.Quote(envName))
				}
			}
			continue
		}
		args = append(args, "-c", prefix+".command="+strconv.Quote(srv.Command[0]))
		if len(srv.Command) > 1 {
			quoted := make([]string, len(srv.Command)-1)
			for i, a := range srv.Command[1:] {
				quoted[i] = strconv.Quote(a)
			}
			args = append(args, "-c", prefix+".args=["+strings.Join(quoted, ",")+"]")
		}
		if srv.StartupTimeoutMs > 0 {
			sec := int(math.Ceil(float64(srv.StartupTimeoutMs) / 1000.0))
			args = append(args, "-c", prefix+".startup_timeout_sec="+strconv.Itoa(sec))
		}
		if len(srv.Env) > 0 {
			keys := make([]string, 0, len(srv.Env))
			for k := range srv.Env {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				args = append(args, "-c", prefix+".env."+strconv.Quote(k)+"="+strconv.Quote(srv.Env[k]))
			}
		}
	}
	for _, name := range suppressed {
		if enabledNames[name] {
			continue
		}
		prefix := "mcp_servers." + strconv.Quote(name)
		args = append(args, "-c", prefix+".enabled=false")
	}
	return args, env
}

func buildOpenCodeSessionMCPEnv(existingRaw string, servers []sessionMCPServer, suppressed []string) ([]string, error) {
	if len(servers) == 0 && len(suppressed) == 0 {
		return nil, nil
	}
	doc := map[string]any{}
	if trimmed := strings.TrimSpace(existingRaw); trimmed != "" {
		if err := json.Unmarshal([]byte(trimmed), &doc); err != nil || doc == nil {
			doc = map[string]any{}
		}
	}
	mcpMap, _ := doc["mcp"].(map[string]any)
	if mcpMap == nil {
		mcpMap = map[string]any{}
	}
	enabledNames := make(map[string]bool, len(servers))
	for _, srv := range servers {
		enabledNames[srv.Name] = true
		if srv.Type == "remote" {
			entry := map[string]any{
				"type":    "remote",
				"url":     srv.URL,
				"enabled": true,
			}
			if len(srv.Headers) > 0 {
				entry["headers"] = srv.Headers
			}
			if srv.StartupTimeoutMs > 0 {
				entry["timeout"] = srv.StartupTimeoutMs
			}
			mcpMap[srv.Name] = entry
		} else {
			entry := map[string]any{
				"type":    "local",
				"command": srv.Command,
				"enabled": true,
			}
			if len(srv.Env) > 0 {
				entry["environment"] = srv.Env
			}
			if srv.StartupTimeoutMs > 0 {
				entry["timeout"] = srv.StartupTimeoutMs
			}
			mcpMap[srv.Name] = entry
		}
	}
	for _, name := range suppressed {
		if enabledNames[name] {
			continue
		}
		mcpMap[name] = map[string]any{"enabled": false}
	}
	doc["mcp"] = mcpMap
	encoded, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return []string{"OPENCODE_CONFIG_CONTENT=" + string(encoded)}, nil
}

// mergeRuntimeMCPArgs places runtime-specific MCP flags where each CLI expects
// them (before trailing "-p=" for agy and before trailing "-" for codex).
func mergeRuntimeMCPArgs(runtime string, geminiUsesAgy bool, args, mcpArgs []string) []string {
	if len(mcpArgs) == 0 {
		return args
	}
	out := make([]string, 0, len(args)+len(mcpArgs))
	switch {
	case runtime == string(RuntimeAntigravity) || (runtime == string(RuntimeGeminiCLI) && geminiUsesAgy):
		if n := len(args); n > 0 && args[n-1] == "-p=" {
			out = append(out, args[:n-1]...)
			out = append(out, mcpArgs...)
			out = append(out, args[n-1])
			return out
		}
	case runtime == string(RuntimeCodex):
		if n := len(args); n > 0 && args[n-1] == "-" {
			out = append(out, args[:n-1]...)
			out = append(out, mcpArgs...)
			out = append(out, args[n-1])
			return out
		}
	}
	out = append(out, args...)
	out = append(out, mcpArgs...)
	return out
}
