// Package hoxipaths is the single source of truth for Hoxi's per-user state
// locations under ~/.hoxi and the private OpenCode engine directories.
//
// It is a foundation package: it depends only on the standard library and
// must never import a business domain package.
//
// Environment overrides, highest priority first:
//
//	Engine database (hoxi.db): OPENCODE_DB > HOXI_DB_PATH > ~/.hoxi/hoxi.db
//	Engine data dir:           HOXI_ENGINE_DATA_DIR > ~/.hoxi/engine-data
//	Engine state dir:          HOXI_ENGINE_DATA_DIR/state > ~/.hoxi/engine-state
//
// OPENCODE_DB wins because the supervised `opencode serve` child inherits it
// verbatim; Hoxi only injects its own path when the variable is unset.
package hoxipaths

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const (
	// DefaultServerBaseURL is the canonical international Hoxi cloud endpoint when HOXI_SERVER_URL is unset.
	DefaultServerBaseURL = "https://hoxi.ai"
	// DefaultCNServerBaseURL is the canonical Chinese-region Hoxi cloud endpoint.
	DefaultCNServerBaseURL = "https://hoxi.work"
	// DefaultDevServerBaseURL is the local hoxi.ai dev server endpoint on 127.0.0.1:5400
	// preferred by Hoxi Dev when running locally.
	DefaultDevServerBaseURL = "http://127.0.0.1:5400"
	// DefaultDevServerHostPort is the loopback host:port of the local hoxi.ai dev server.
	DefaultDevServerHostPort = "127.0.0.1:5400"
	// DefaultReleaseBridgeAddr is the default loopback gateway address for release builds.
	DefaultReleaseBridgeAddr = "127.0.0.1:5410"
	// DefaultDevBridgeAddr is the default loopback gateway address for dev builds.
	DefaultDevBridgeAddr = "127.0.0.1:5420"
	// GrokCLIBridgePath is the OpenAI-compatible Grok CLI bridge every Hoxi
	// gateway serves. ~/.hoxi/models.json is shared by all Hoxi processes, so it
	// stores this path on the release address only; each process points its own
	// OpenCode and internal LLM calls at its own gateway at runtime.
	GrokCLIBridgePath = "/api/hoxi/bridge/grok-cli/v1"
	// DefaultLANPairingPort is the LAN port the mobile app pairs over when it
	// scans the desktop's local-network QR code. The desktop listens on it,
	// gated by the pairing token and restricted to local-network sources.
	DefaultLANPairingPort = 5417
	// DefaultRemoteIngressAddr is the loopback address a local reverse proxy
	// (for example cloudflared for a Cloudflare Tunnel) forwards remote requests
	// to. It must stay on loopback: the pairing token still gates every request.
	DefaultRemoteIngressAddr = "127.0.0.1:5418"
)

var (
	// DefaultServerRegion optionally pins a packaged build to a regional cloud
	// endpoint (e.g. "cn" -> https://hoxi.work) via -ldflags -X.
	DefaultServerRegion = ""
	// DefaultAuthBaseURL optionally pins a packaged build to a dedicated account
	// auth origin (e.g. "https://hoxi.ai") while public site/update/catalog
	// traffic uses ServerBaseURL(). Ignored when HOXI_SERVER_URL overrides host.
	DefaultAuthBaseURL = ""
)

var protectedStateFiles = []string{
	"models.json",
	"auto-pools.json",
	"workspaces.json",
	"auth.json",
	"device-id",
	"telemetry.json",
	"tunnel.json",
	"tunnel-dev.json",
	"node-relay.json",
	"node-relay-dev.json",
	"pairing.json",
	"cloudflared.json",
	"approval-audit.json",
	"approval-policy.json",
	"approval-project-grants.json",
	"relay-keys.json",
	"app-grants.json",
	"app-grants.json.lock",
	"runtime-endpoint.json",
	"runtime-endpoint.json.lock",
	"git-attribution.json",
	"browser-settings.json",
	"agy-strict-proxy",
	"computer-background-only",
	"window-state.json",
	"overlay-state.json",
	"work-apps.json",
	"dataprofiles.json",
	"dataprofiles.json.lock",
	"mcp-tool-baselines.json",
	"host-daemon.json",
	"remote-hosts.json",
	"remote-hosts.json.lock",
	"intake.json",
	"intake.json.lock",
	"collab.json",
	"collab.json.lock",
	"collab-joined.json",
	"collab-joined.json.lock",
	"collab-ops.json",
	"collab-ops.json.lock",
	"schedules.json",
	"schedules.json.lock",
	"media-roles.json",
	"media-roles.json.lock",
	// The reclaim ledger tells the next Hoxi start which processes to signal
	// and which directories to delete; it must not be writable by agents.
	"reclaim.json",
	"reclaim.json.lock",
	// The task ledger records in-flight turns and idempotency receipts across
	// restarts; agents must not forge or overwrite resume entries.
	"task-ledger.json",
	"task-ledger.json.lock",
}

// Home returns ~/.hoxi (or $HOXI_HOME when set), or "" when the user home directory is unknown.
func Home() string {
	if custom := env("HOXI_HOME"); custom != "" {
		return filepath.Clean(custom)
	}
	if home := env("HOME"); filepath.IsAbs(home) {
		return filepath.Join(filepath.Clean(home), ".hoxi")
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".hoxi")
}

// Join returns filepath.Join(Home(), elem...), or "" when Home() is unknown.
func Join(elem ...string) string {
	return join(Home(), elem...)
}

func resolveRegionServerBaseURL(region string) string {
	switch strings.ToLower(strings.TrimSpace(region)) {
	case "cn", "zh", "zh-cn", "zh_cn", "china":
		return DefaultCNServerBaseURL
	case "global", "intl", "en", "en-us", "en_us":
		return DefaultServerBaseURL
	default:
		return ""
	}
}

// ServerBaseURL returns the configured Hoxi site/cloud server base URL without
// a trailing slash. Precedence: HOXI_SERVER_URL > HOXI_REGION > build default > https://hoxi.ai.
func ServerBaseURL() string {
	if custom := strings.TrimRight(env("HOXI_SERVER_URL"), "/"); custom != "" {
		return custom
	}
	if byEnvRegion := resolveRegionServerBaseURL(env("HOXI_REGION")); byEnvRegion != "" {
		return byEnvRegion
	}
	if byBuildRegion := resolveRegionServerBaseURL(DefaultServerRegion); byBuildRegion != "" {
		return byBuildRegion
	}
	return DefaultServerBaseURL
}

// AuthBaseURL returns the configured Hoxi account/auth/cloud API base URL without
// a trailing slash. Precedence:
//  1. Explicit HOXI_AUTH_URL override
//  2. Explicit HOXI_SERVER_URL override (keeps local dev / custom self-hosted co-located)
//  3. Build-time DefaultAuthBaseURL override
//  4. Canonical official auth origin (https://hoxi.ai), even when HOXI_REGION=cn
//     routes regional website/downloads/updates/telemetry to https://hoxi.work.
func AuthBaseURL() string {
	if custom := strings.TrimRight(env("HOXI_AUTH_URL"), "/"); custom != "" {
		return custom
	}
	if customServer := strings.TrimRight(env("HOXI_SERVER_URL"), "/"); customServer != "" {
		return customServer
	}
	if buildAuth := strings.TrimRight(strings.TrimSpace(DefaultAuthBaseURL), "/"); buildAuth != "" {
		return buildAuth
	}
	return DefaultServerBaseURL
}

// OfficialServerBaseURLs returns the canonical official Hoxi origins that share
// the unified Hoxi account system.
func OfficialServerBaseURLs() []string {
	return []string{DefaultServerBaseURL, DefaultCNServerBaseURL}
}

// IsOfficialServerBaseURL reports whether raw is a clean HTTPS origin for an
// official Hoxi domain (hoxi.ai / www.hoxi.ai / hoxi.work / www.hoxi.work).
func IsOfficialServerBaseURL(raw string) bool {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if port := u.Port(); port != "" && port != "443" {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "hoxi.ai", "www.hoxi.ai", "hoxi.work", "www.hoxi.work":
		return true
	default:
		return false
	}
}

// NormalizedPlatform maps runtime.GOOS values to Hoxi API platform names.
func NormalizedPlatform(goos string) string {
	if goos == "darwin" {
		return "mac"
	}
	return goos
}

// NormalizedArch maps runtime.GOARCH values to Hoxi API architecture names.
func NormalizedArch(goarch string) string {
	if goarch == "amd64" {
		return "x64"
	}
	return goarch
}

// ProtectedStateFiles returns the filenames under ~/.hoxi that sandboxed child
// processes and untrusted file readers must not overwrite or exfiltrate.
func ProtectedStateFiles() []string {
	out := make([]string, len(protectedStateFiles))
	copy(out, protectedStateFiles)
	return out
}

// IsProtectedStateFile reports whether baseName is a protected ~/.hoxi state file.
func IsProtectedStateFile(baseName string) bool {
	lower := strings.ToLower(strings.TrimSpace(baseName))
	if strings.HasPrefix(lower, "app-grants.json.corrupt-") {
		return true
	}
	for _, f := range protectedStateFiles {
		if lower == f {
			return true
		}
	}
	return false
}

// IsDeniedDocOrSpreadsheetPath reports whether p points to a credential file,
// secret key, environment file, or protected internal directory (.git, .ssh,
// .aws, .gnupg, .kube, .claude, .opencode, .agents, or .hoxi outside of
// .hoxi/attachments/* and .hoxi/worktrees/<id>/*). Used as the single source
// of truth across CLI document commands and Gateway spreadsheet/file writes.
func IsDeniedDocOrSpreadsheetPath(p string) bool {
	slash := filepath.ToSlash(filepath.Clean(p))
	lowerSlash := strings.ToLower(slash)
	base := strings.ToLower(filepath.Base(slash))

	if base == ".env" || strings.HasPrefix(base, ".env.") || base == ".envrc" {
		return true
	}
	if lowerSlash == ".vscode/settings.json" || strings.HasSuffix(lowerSlash, "/.vscode/settings.json") {
		return true
	}
	for _, suffix := range []string{".pem", ".key", ".p12", ".pfx", ".keystore", ".tfstate", ".tfvars", ".tfvars.json"} {
		if strings.HasSuffix(base, suffix) {
			return true
		}
	}

	segs := strings.Split(slash, "/")
	for i := 0; i < len(segs); i++ {
		seg := strings.ToLower(strings.TrimSpace(segs[i]))
		if seg == "" {
			continue
		}
		switch seg {
		case ".git", ".ssh", ".aws", ".gnupg", ".kube", ".claude", ".opencode", ".agents":
			return true
		case ".hoxi":
			// Allow .hoxi/attachments/* and .hoxi/worktrees/<id>/*
			if i+1 < len(segs) {
				next := strings.ToLower(strings.TrimSpace(segs[i+1]))
				if next == "attachments" && i+2 < len(segs) {
					continue
				}
				if next == "worktrees" && i+2 < len(segs) && strings.TrimSpace(segs[i+2]) != "" {
					continue
				}
			}
			return true
		}
	}
	return false
}

// TunnelConfigPath returns the GoPanel tunnel credential file. Dev and release
// builds pair separately so both can run without evicting each other's tunnel.
func TunnelConfigPath(variant string) string {
	if variant == "dev" {
		return Join("tunnel-dev.json")
	}
	return Join("tunnel.json")
}

// NodeRelayConfigPath returns the account-bound reverse relay credential file.
// Dev and release builds stay separate so both can run side by side without
// evicting each other's device registration. Written 0600.
func NodeRelayConfigPath(variant string) string {
	if variant == "dev" {
		return Join("node-relay-dev.json")
	}
	return Join("node-relay.json")
}

// PairingTokenPath returns ~/.hoxi/pairing.json, the stable token encoded in
// the desktop's LAN pairing QR code. It is written 0600 and never leaves the
// machine except inside the QR the user chooses to display.
func PairingTokenPath() string {
	return Join("pairing.json")
}

// ReclaimLedgerPath returns ~/.hoxi/reclaim.json, the shared record of the
// headless Chrome processes, profiles and plugin overlays each running Hoxi
// process owns, so the next start can clean up after a crash.
func ReclaimLedgerPath() string {
	return Join("reclaim.json")
}

// TaskLedgerPath returns ~/.hoxi/task-ledger.json, the cross-restart ledger of
// in-flight agent turns and idempotency receipts.
func TaskLedgerPath() string {
	return Join("task-ledger.json")
}

// DataProfilesPath returns ~/.hoxi/dataprofiles.json, storing credential-isolated
// API endpoint handle profiles invoked via hoxi_data. Written 0600.
func DataProfilesPath() string {
	return Join("dataprofiles.json")
}

// MCPToolBaselinesPath returns ~/.hoxi/mcp-tool-baselines.json, storing pinned
// SHA-256 fingerprints of observed MCP tool descriptions and input schemas.
func MCPToolBaselinesPath() string {
	return Join("mcp-tool-baselines.json")
}

// HostDaemonPath returns ~/.hoxi/host-daemon.json, storing the persistent
// headless dev host token and listen metadata for `hoxi host`. Written 0600.
func HostDaemonPath() string {
	return Join("host-daemon.json")
}

// RemoteHostsPath returns ~/.hoxi/remote-hosts.json, storing mounted remote
// headless development hosts on Hoxi Desktop. Written 0600.
func RemoteHostsPath() string {
	return Join("remote-hosts.json")
}

// BrowserProfileDir returns ~/.hoxi/browser-profile, the persistent Chrome user
// data directory used when Hoxi launches a visible desktop Chrome window so sign-ins,
// cookies and extensions survive across sessions and restarts.
func BrowserProfileDir() string {
	return Join("browser-profile")
}

// BrowserSettingsPath returns ~/.hoxi/browser-settings.json, storing user-configured
// built-in Chrome lifecycle preferences such as the idle auto-close timeout.
func BrowserSettingsPath() string {
	return Join("browser-settings.json")
}

// WindowStatePath returns ~/.hoxi/window-state.json, storing user-adjusted
// desktop window geometry across launches. Written 0600.
func WindowStatePath() string {
	return Join("window-state.json")
}

// OverlayStatePath returns ~/.hoxi/overlay-state.json, storing user-adjusted
// desktop floating overlay bounds across launches. Written 0600.
func OverlayStatePath() string {
	return Join("overlay-state.json")
}

// CloudflaredConfigPath returns ~/.hoxi/cloudflared.json, the Cloudflare Tunnel
// connector settings (enabled flag, connector token, hostname). Written 0600;
// the token is never returned by the HTTP API.
func CloudflaredConfigPath() string {
	return Join("cloudflared.json")
}

// ApprovalPolicyPath returns ~/.hoxi/approval-policy.json, the approval mode
// and per-tool overrides every runtime's approval gate reads.
func ApprovalPolicyPath() string {
	return Join("approval-policy.json")
}

// AppGrantsPath returns ~/.hoxi/app-grants.json, storing hashed hoxi-app/v1
// external application capability tokens and scopes. Written 0600.
func AppGrantsPath() string {
	return Join("app-grants.json")
}

// RuntimeEndpointPath returns ~/.hoxi/runtime-endpoint.json, the non-secret
// loopback discovery file advertising the active gateway and Host MCP URLs.
func RuntimeEndpointPath() string {
	return Join("runtime-endpoint.json")
}

// IntakeStorePath returns ~/.hoxi/intake.json, storing project-scoped tester
// intake links and staged QA tasks. Written 0600.
func IntakeStorePath() string {
	return Join("intake.json")
}

// CollabStorePath returns ~/.hoxi/collab.json, storing project-scoped product
// co-development links and PM requirement items. Written 0600.
func CollabStorePath() string {
	return Join("collab.json")
}

// CollabJoinedStorePath returns ~/.hoxi/collab-joined.json, storing remote
// collaboration spaces joined by this desktop client (with scoped tokens).
// Written 0600 and protected from agent reads or writes.
func CollabJoinedStorePath() string {
	return Join("collab-joined.json")
}

// CollabOpsStorePath returns ~/.hoxi/collab-ops.json, storing scoped
// operations collaboration links and tasks. Written 0600 and protected from
// agent reads or writes.
func CollabOpsStorePath() string {
	return Join("collab-ops.json")
}

// SchedulesPath returns ~/.hoxi/schedules.json, storing desktop/host scheduled
// conversation tasks. Written 0600 and protected from agent modification.
func SchedulesPath() string {
	return Join("schedules.json")
}

// ScheduleRunsDir returns ~/.hoxi/schedules, storing bounded per-schedule run
// history records.
func ScheduleRunsDir() string {
	return Join("schedules")
}

// BinDir returns ~/.hoxi/bin, where Hoxi installs its managed binaries.
func BinDir() string {
	return join(Home(), "bin")
}

// DefaultWorkspaceDir returns ~/.hoxi/workspaces/default, the fallback local
// workspace directory used when a session does not target a specific repository.
func DefaultWorkspaceDir() string {
	return join(Home(), "workspaces", "default")
}

// EnsureDefaultWorkspaceDir creates DefaultWorkspaceDir (plus starter
// subdirectories and README.md when absent) if needed and returns it.
func EnsureDefaultWorkspaceDir() string {
	dir := DefaultWorkspaceDir()
	if dir == "" {
		return ""
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ""
	}
	for _, sub := range []string{"notes", "scripts", "docs", "outputs"} {
		_ = os.MkdirAll(filepath.Join(dir, sub), 0o755)
	}
	readmePath := filepath.Join(dir, "README.md")
	if _, err := os.Stat(readmePath); os.IsNotExist(err) {
		_ = os.WriteFile(readmePath, []byte(defaultWorkspaceReadme), 0o644)
	}
	return dir
}

const defaultWorkspaceReadme = `# Hoxi Default Workspace

This directory (~/.hoxi/workspaces/default) is Hoxi's built-in scratch workspace
for general coding tasks, scripts, research notes, and generated artifacts when
no Git repository is selected.

## Default Folders

- notes/   - Architecture notes, debugging logs, and research summaries
- scripts/ - Standalone utility scripts and quick prototypes
- docs/    - Draft documentation and specifications
- outputs/ - Generated reports, spreadsheets, and exported files
`

// DBPath returns the SQLite database the managed OpenCode engine writes to.
func DBPath() string {
	if custom := env("OPENCODE_DB"); custom != "" {
		return filepath.Clean(custom)
	}
	if custom := env("HOXI_DB_PATH"); custom != "" {
		return filepath.Clean(custom)
	}
	return join(Home(), "hoxi.db")
}

// DBFiles returns the database path plus its SQLite sidecar files.
func DBFiles() []string {
	db := DBPath()
	if db == "" {
		return nil
	}
	return []string{db, db + "-wal", db + "-shm", db + "-journal"}
}

// EngineDataDir returns the XDG data home Hoxi hands to the managed engine.
func EngineDataDir() string {
	if custom := env("HOXI_ENGINE_DATA_DIR"); custom != "" {
		return filepath.Clean(custom)
	}
	return join(Home(), "engine-data")
}

// EngineStateDir returns the XDG state home Hoxi hands to the managed engine.
func EngineStateDir() string {
	if custom := env("HOXI_ENGINE_DATA_DIR"); custom != "" {
		return filepath.Join(filepath.Clean(custom), "state")
	}
	return join(Home(), "engine-state")
}

// Per-project memory lives in the project's own .hoxi directory, never in the
// upstream .opencode config directory. Creating .opencode/ in a project makes
// OpenCode treat it as a config root and install @opencode-ai/plugin into it,
// which is why Hoxi keeps its state under .hoxi/ and only reads the legacy
// .opencode/memory location for sessions created before the move.
const (
	// ProjectMemoryDirName is the project-level Hoxi state directory.
	ProjectMemoryDirName = ".hoxi"
	// ProjectMemoryDataDirName is the memory subdirectory under ProjectMemoryDirName.
	ProjectMemoryDataDirName = "memory"
	// LegacyOpenCodeDirName is the upstream OpenCode config directory name.
	LegacyOpenCodeDirName = ".opencode"
)

// ProjectMemoryDir returns <projectRoot>/.hoxi/memory.
func ProjectMemoryDir(projectRoot string) string {
	if strings.TrimSpace(projectRoot) == "" {
		return ""
	}
	return filepath.Join(projectRoot, ProjectMemoryDirName, ProjectMemoryDataDirName)
}

// LegacyProjectMemoryDir returns <projectRoot>/.opencode/memory, the location
// Hoxi used before memory moved under .hoxi. Read-only compatibility only.
func LegacyProjectMemoryDir(projectRoot string) string {
	if strings.TrimSpace(projectRoot) == "" {
		return ""
	}
	return filepath.Join(projectRoot, LegacyOpenCodeDirName, ProjectMemoryDataDirName)
}

// ProjectMemoryDirs returns the memory roots to consult for a project, current
// location first and the legacy one second.
func ProjectMemoryDirs(projectRoot string) []string {
	current := ProjectMemoryDir(projectRoot)
	legacy := LegacyProjectMemoryDir(projectRoot)
	if current == "" {
		return nil
	}
	return []string{current, legacy}
}

// ProjectMemoryFile returns the project-level memory file for projectRoot.
func ProjectMemoryFile(projectRoot string) string {
	return join(ProjectMemoryDir(projectRoot), "project.md")
}

// LegacyProjectMemoryFile returns the legacy project-level memory file.
func LegacyProjectMemoryFile(projectRoot string) string {
	return join(LegacyProjectMemoryDir(projectRoot), "project.md")
}

// ProjectSessionMemoryFile returns the session memory file for sessionID.
func ProjectSessionMemoryFile(projectRoot, sessionID string) string {
	return join(ProjectMemoryDir(projectRoot), "sessions", sessionID+".md")
}

// LegacyProjectSessionMemoryFile returns the legacy session memory file.
func LegacyProjectSessionMemoryFile(projectRoot, sessionID string) string {
	return join(LegacyProjectMemoryDir(projectRoot), "sessions", sessionID+".md")
}

// ProjectMemoryRelPath returns the current, project-relative memory directory.
func ProjectMemoryRelPath() string {
	return filepath.Join(ProjectMemoryDirName, ProjectMemoryDataDirName)
}

// ProjectRootForWorktree returns the project root owning an isolated session
// worktree (<root>/.hoxi/worktrees/<session-id>), or "" when dir is not one.
// Memory and other per-project state must be addressed at the project root so
// removing a worktree never discards them.
func ProjectRootForWorktree(dir string) string {
	cleaned := filepath.Clean(strings.TrimSpace(dir))
	if cleaned == "" || !filepath.IsAbs(cleaned) {
		return ""
	}
	slash := filepath.ToSlash(cleaned)
	marker := "/" + filepath.ToSlash(ProjectMemoryDirName) + "/worktrees/"
	idx := strings.LastIndex(slash, marker)
	if idx < 0 {
		return ""
	}
	rest := slash[idx+len(marker):]
	if rest == "" || strings.Contains(rest, "/") {
		return ""
	}
	return filepath.FromSlash(slash[:idx])
}

// EngineOpenCodeDir returns the engine's OpenCode data directory, which holds
// the engine-scoped auth.json.
func EngineOpenCodeDir() string {
	return join(EngineDataDir(), "opencode")
}

// EngineAuthPath returns the engine-scoped OpenCode auth.json.
func EngineAuthPath() string {
	return join(EngineOpenCodeDir(), "auth.json")
}

// EngineLegacyDBPath is the engine database from before hoxi.db existed.
func EngineLegacyDBPath() string {
	return join(EngineOpenCodeDir(), "opencode.db")
}

func env(name string) string {
	return strings.TrimSpace(os.Getenv(name))
}

func join(base string, elem ...string) string {
	if base == "" {
		return ""
	}
	return filepath.Join(append([]string{base}, elem...)...)
}
