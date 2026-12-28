// Package sandbox implements Hoxi's OS-level confinement policy. macOS runs
// commands through Seatbelt profiles (/usr/bin/sandbox-exec), Linux runs
// commands through bubblewrap (/usr/bin/bwrap) mount/PID/network namespaces,
// and unsupported platforms report unavailability instead of silently running
// unconfined.
package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

type PathKind string

const (
	PathLiteral PathKind = "literal"
	PathSubtree PathKind = "subtree"
	// PathRegex is a Seatbelt regular expression over the resolved path.
	PathRegex PathKind = "regex"
)

type PathRule struct {
	Path string
	Kind PathKind
}

type WriteScopeRestriction struct {
	Root       PathRule
	AllowWrite []PathRule
}

type FilesystemProfile struct {
	AllowWrite []PathRule
	DenyWrite  []PathRule
	DenyRead   []PathRule
	DenyExec   []PathRule
	// WriteRestrictions narrow writes inside Root solely to AllowWrite,
	// even when an ancestor of Root (such as /private/tmp or /private/var/folders)
	// is present in AllowWrite.
	WriteRestrictions []WriteScopeRestriction
	DenyNames         []string
	// NameDenyExemptions lists explicitly granted roots where DenyNames do not
	// apply, e.g. the repository's .git directory for a worktree session.
	NameDenyExemptions []PathRule
	TemporaryDirectory string
}

type NetworkMode string

const (
	NetworkAllow NetworkMode = "allow"
	NetworkDeny  NetworkMode = "deny"
	// NetworkLocal allows loopback and Unix sockets only. It is used by the
	// on-demand profile and is not a session setting.
	NetworkLocal NetworkMode = "local"
)

type NetworkProfile struct {
	Mode NetworkMode
	// DenySockets are Unix sockets a confined command may not connect to,
	// even when outbound network access is allowed.
	DenySockets []PathRule
	// DenyLoopbackPorts are local ports a confined command may not reach over
	// any protocol, such as Hoxi's and OpenCode's control APIs and proxies.
	DenyLoopbackPorts []int
	// DenyLoopbackTCP and DenyLoopbackUDP deny one protocol only: the ports
	// already in use when an on-demand profile is written.
	DenyLoopbackTCP []int
	DenyLoopbackUDP []int
	// AllowLoopbackTCPPorts permits connecting ONLY to the listed localhost
	// TCP ports under NetworkDeny (e.g. a per-run authenticated workflow
	// callback listener). Ignored in other modes.
	AllowLoopbackTCPPorts []int
	// AllowUnixSockets are where NetworkLocal lets a command connect to Unix
	// sockets; every other socket is denied. Other modes ignore it.
	AllowUnixSockets []PathRule
}

type Profile struct {
	Filesystem FilesystemProfile
	Network    NetworkProfile
	partition  *partitionView
}

func NormalizeNetworkMode(mode string) (NetworkMode, error) {
	switch strings.TrimSpace(strings.ToLower(mode)) {
	case "", string(NetworkDeny):
		return NetworkDeny, nil
	case string(NetworkAllow):
		return NetworkAllow, nil
	default:
		return "", errors.New("sandbox network mode must be allow or deny")
	}
}

// DefaultProfile mirrors Kilo Code's writable roots: the session workspace plus
// Hoxi state and the toolchain caches that CLIs need to run.
func DefaultProfile(workspace string, network NetworkMode, extraWritable ...string) (Profile, error) {
	workspace, err := canonicalDirectory(workspace)
	if err != nil {
		return Profile{}, err
	}
	if network == "" {
		network = NetworkDeny
	}
	roots := []string{workspace}
	roots = append(roots, extraWritable...)
	var nameDenyExemptions []PathRule
	var deny []PathRule
	for _, root := range extraWritable {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		canonical, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(canonical); err == nil {
			canonical = resolved
		}
		nameDenyExemptions = append(nameDenyExemptions, PathRule{Path: canonical, Kind: PathSubtree})
		if filepath.Base(canonical) == ".git" {
			deny = append(deny,
				PathRule{Path: filepath.Join(canonical, "hooks"), Kind: PathSubtree},
				PathRule{Path: filepath.Join(canonical, "info"), Kind: PathSubtree},
				PathRule{Path: filepath.Join(canonical, "config"), Kind: PathLiteral},
				PathRule{Path: filepath.Join(canonical, "config.lock"), Kind: PathLiteral},
			)
		}
	}
	for _, dir := range []string{
		hoxipaths.Home(),
		filepath.Join(hoxipaths.Home(), "sandbox"),
		filepath.Join(hoxipaths.Home(), "runtime"),
		os.TempDir(),
		"/private/tmp",
		"/private/var/folders",
	} {
		if dir != "" {
			roots = append(roots, dir)
		}
	}
	roots = append(roots, runtimeStateDirs()...)
	var allow []PathRule
	seen := make(map[string]bool)
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		canonical, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(canonical); err == nil {
			canonical = resolved
		}
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
		allow = append(allow, PathRule{Path: canonical, Kind: PathSubtree})
	}
	allow = append(allow, PathRule{Path: "/dev", Kind: PathSubtree})
	for _, dir := range []string{
		DefaultRoot(),
		hoxipaths.BinDir(),
		hoxipaths.EngineDataDir(),
		hoxipaths.EngineStateDir(),
	} {
		if dir != "" && dir != string(filepath.Separator) {
			deny = append(deny, PathRule{Path: dir, Kind: PathSubtree})
		}
	}
	deny = append(deny, protectedStateRules()...)
	// These zones outlive any particular extension or session. Even a plain
	// local session with a writable Hoxi home must not modify installed code.
	for _, dir := range []string{hoxipaths.WorkPackagesDir(), hoxipaths.WorkRuntimesDir(), hoxipaths.WorkToolchainsDir(), hoxipaths.WorkStoresDir()} {
		if dir != "" {
			deny = append(deny, PathRule{Path: resolvePathSymlinks(dir), Kind: PathSubtree})
		}
	}
	deny = append(deny, containerDaemonSocketRules()...)
	denyRead := append(secretReadRules(workspace), containerDaemonSocketRules()...)
	denySockets := append(credentialSocketRules(), containerDaemonSocketRules()...)
	p := Profile{
		Filesystem: FilesystemProfile{
			AllowWrite:         allow,
			DenyWrite:          deny,
			DenyRead:           denyRead,
			DenyNames:          []string{".git", "hoxi.json"},
			NameDenyExemptions: nameDenyExemptions,
			TemporaryDirectory: defaultTempDir(),
		},
		Network: NetworkProfile{Mode: network, DenySockets: denySockets},
	}
	if runtime.GOOS == "linux" {
		restrictBwrapRoot(&p, hoxipaths.Home(), "attachments", "runtime")
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			restrictBwrapRoot(&p, filepath.Join(home, ".gemini"), "tmp", "history", "antigravity")
			restrictBwrapRoot(&p, filepath.Join(home, ".claude"), "projects", "todos", "debug", "file-history")
		}
		for _, exempt := range nameDenyExemptions {
			if filepath.Base(exempt.Path) == ".git" {
				restrictBwrapRoot(&p, exempt.Path, "objects", "refs", "logs")
			}
		}
	}
	return p, nil
}

func defaultTempDir() string {
	if runtime.GOOS == "darwin" {
		return "/private/tmp"
	}
	if dir := strings.TrimSpace(os.TempDir()); dir != "" {
		return resolvePathSymlinks(dir)
	}
	return "/tmp"
}

// credentialSocketRules are the Unix sockets that hand out credentials
// without reading a file: SSH agents (launchd's default agent, 1Password,
// Secretive, gpg-agent's ssh socket, the current SSH_AUTH_SOCK) and ssh
// ControlMaster connections under ~/.ssh. The runtime environment drops
// SSH_AUTH_SOCK, but the default socket path is discoverable, so the profile
// refuses the connection itself.
func credentialSocketRules() []PathRule {
	rules := []PathRule{{Path: `^/private/tmp/com\.apple\.launchd\.[^/]+/Listeners$`, Kind: PathRegex}}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if resolved, err := filepath.EvalSymlinks(home); err == nil {
			home = resolved
		}
		for _, dir := range []string{
			".ssh",
			".gnupg",
			filepath.Join("Library", "Group Containers", "2BUA8C4S2C.com.1password"),
			filepath.Join("Library", "Containers", "com.maxgoedjen.Secretive.SecretAgent"),
		} {
			rules = append(rules, PathRule{Path: filepath.Join(home, dir), Kind: PathSubtree})
		}
	}
	if sock := strings.TrimSpace(os.Getenv("SSH_AUTH_SOCK")); filepath.IsAbs(sock) {
		if resolved, err := filepath.EvalSymlinks(sock); err == nil {
			sock = resolved
		}
		rules = append(rules, PathRule{Path: sock, Kind: PathLiteral})
	}
	if runtime.GOOS == "linux" {
		if xdgRuntime := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); filepath.IsAbs(xdgRuntime) {
			xdgRuntime = resolvePathSymlinks(xdgRuntime)
			for _, sub := range []string{
				"keyring",
				"gnupg",
				"gcr",
				"openssh_agent",
				"ssh-agent.socket",
			} {
				rules = append(rules, PathRule{Path: filepath.Join(xdgRuntime, sub), Kind: PathSubtree})
			}
		}
	}
	return rules
}

// containerDaemonSocketRules block Docker, Podman, containerd, Colima,
// OrbStack, and Rancher Desktop daemon sockets so confined commands cannot
// bind-mount the host filesystem via a host container daemon to escape sandbox
// confinement.
func containerDaemonSocketRules() []PathRule {
	rules := []PathRule{
		{Path: "/var/run/docker.sock", Kind: PathLiteral},
		{Path: "/var/run/docker.sock.raw", Kind: PathLiteral},
		{Path: "/private/var/run/docker.sock", Kind: PathLiteral},
		{Path: "/private/var/run/docker.sock.raw", Kind: PathLiteral},
		{Path: "/var/run/docker", Kind: PathSubtree},
		{Path: "/private/var/run/docker", Kind: PathSubtree},
		{Path: "/Users/Shared/.docker", Kind: PathSubtree},
	}
	if runtime.GOOS == "linux" {
		rules = append(rules,
			PathRule{Path: "/run/docker.sock", Kind: PathLiteral},
			PathRule{Path: "/run/docker", Kind: PathSubtree},
			PathRule{Path: "/run/containerd/containerd.sock", Kind: PathLiteral},
			PathRule{Path: "/var/run/containerd/containerd.sock", Kind: PathLiteral},
			PathRule{Path: "/run/podman/podman.sock", Kind: PathLiteral},
			PathRule{Path: "/var/run/podman/podman.sock", Kind: PathLiteral},
		)
		if xdgRuntime := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); filepath.IsAbs(xdgRuntime) {
			xdgRuntime = resolvePathSymlinks(xdgRuntime)
			rules = append(rules,
				PathRule{Path: filepath.Join(xdgRuntime, "docker.sock"), Kind: PathLiteral},
				PathRule{Path: filepath.Join(xdgRuntime, "podman"), Kind: PathSubtree},
			)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if resolved, err := filepath.EvalSymlinks(home); err == nil {
			home = resolved
		}
		for _, dir := range []string{
			filepath.Join(".docker", "run"),
			filepath.Join(".docker", "desktop"),
			".colima",
			filepath.Join(".orbstack", "run"),
			".rd",
		} {
			rules = append(rules, PathRule{Path: filepath.Join(home, dir), Kind: PathSubtree})
		}
	}
	return rules
}

// protectedStateRules keeps confined commands from rewriting Hoxi's session
// store, provider config and engine database, or the approval hooks and
// settings that gate the runtimes, even though their parent directories stay
// writable for the CLIs' own session state.
func protectedStateRules() []PathRule {
	var rules []PathRule
	if hoxi := hoxipaths.Home(); hoxi != "" {
		hoxi = resolvePathSymlinks(hoxi)
		rules = append(rules, PathRule{Path: filepath.Join(hoxi, "sessions"), Kind: PathSubtree})
		rules = append(rules, PathRule{Path: filepath.Join(hoxi, "browser-profile-background"), Kind: PathSubtree})
		for _, name := range hoxipaths.ProtectedStateFiles() {
			rules = append(rules, PathRule{Path: filepath.Join(hoxi, name), Kind: PathLiteral})
		}
		sandboxDir := resolvePathSymlinks(filepath.Join(hoxi, "sandbox"))
		rules = append(rules,
			PathRule{
				Path: `^` + escapeRegex(sandboxDir) + `/gemini-home-[^/]+/(settings\.json|\.gemini/(settings\.json|config(/.*)?))$`,
				Kind: PathRegex,
			},
			PathRule{
				Path: `^` + escapeRegex(sandboxDir) + `/gemini-settings-.*\.json$`,
				Kind: PathRegex,
			},
			PathRule{
				Path: `^` + escapeRegex(sandboxDir) + `/session-mcp-[^/]+(/.*)?$`,
				Kind: PathRegex,
			},
		)
	}
	for _, file := range hoxipaths.DBFiles() {
		rules = append(rules, PathRule{Path: file, Kind: PathLiteral})
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return rules
	}
	for _, file := range []string{
		filepath.Join(home, ".claude", "settings.json"),
		filepath.Join(home, ".claude", "settings.local.json"),
		filepath.Join(home, ".gemini", "config", "hooks.json"),
		filepath.Join(home, ".gemini", "settings.json"),
	} {
		rules = append(rules, PathRule{Path: file, Kind: PathLiteral})
	}
	return rules
}

// resolvePathSymlinks resolves symlinks along the longest existing ancestor
// prefix of p so Seatbelt regex/literal rules match the canonical path even
// when leaf directories (such as ~/.hoxi/sandbox) have not been created yet.
func resolvePathSymlinks(p string) string {
	cleaned := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return resolved
	}
	cur := cleaned
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleaned
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved
		}
	}
}

// secretReadRules are credential directories and files a sandboxed command
// must not read. Paths are under the real home directory, never a hard-coded
// username. Worktree .env files are denied at any depth (worktreeEnvRules);
// `.env.example` stays readable.
func secretReadRules(workspace string) []PathRule {
	var rules []PathRule
	if stores := hoxipaths.WorkStoresDir(); stores != "" {
		rules = append(rules, PathRule{Path: resolvePathSymlinks(stores), Kind: PathSubtree})
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return rules
	}
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	for _, dir := range []string{".ssh", ".aws", ".gnupg", ".kube", ".azure", filepath.Join(".config", "gh"), filepath.Join(".config", "gcloud"), filepath.Join(".config", "op")} {
		rules = append(rules, PathRule{Path: filepath.Join(home, dir), Kind: PathSubtree})
	}
	for _, file := range []string{
		filepath.Join(".docker", "config.json"),
		filepath.Join(".config", "git", "credentials"),
		".netrc", ".npmrc", ".pypirc", ".git-credentials",
	} {
		rules = append(rules, PathRule{Path: filepath.Join(home, file), Kind: PathLiteral})
	}
	if xdgConfig := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); filepath.IsAbs(xdgConfig) {
		xdgConfig = resolvePathSymlinks(xdgConfig)
		defaultXDG := filepath.Join(home, ".config")
		if xdgConfig != defaultXDG {
			for _, dir := range []string{"gh", "gcloud", "op"} {
				rules = append(rules, PathRule{Path: filepath.Join(xdgConfig, dir), Kind: PathSubtree})
			}
			rules = append(rules, PathRule{Path: filepath.Join(xdgConfig, "git", "credentials"), Kind: PathLiteral})
		}
	}
	rules = append(rules, PathRule{Path: filepath.Join(home, ".cargo"), Kind: PathSubtree})
	// Keep ~/Library/Keychains readable at the Seatbelt vnode layer: confined
	// native CLIs (agy, claude) read their OAuth tokens via Security.framework /
	// /usr/bin/security from login.keychain-db on every turn. Tool and shell
	// reads of ~/Library/Keychains remain blocked by the approval plane.
	if hoxi := hoxipaths.Home(); hoxi != "" {
		hoxi = resolvePathSymlinks(hoxi)
		rules = append(rules, PathRule{Path: filepath.Join(hoxi, "browser-profile-background"), Kind: PathSubtree})
		for _, name := range hoxipaths.ProtectedStateFiles() {
			rules = append(rules, PathRule{Path: filepath.Join(hoxi, name), Kind: PathLiteral})
		}
		for _, file := range hoxipaths.DBFiles() {
			rules = append(rules, PathRule{Path: file, Kind: PathLiteral})
		}
	}
	rules = append(rules, worktreeEnvRules(workspace)...)
	return rules
}

// worktreeEnvRules deny the workspace's .env files at any depth (`apps/web/.env`,
// `plugins/app/one/.env.production`). The regex ends at the name, so
// `.env.example` and files inside a directory named `.env` stay readable. A
// workspace path that cannot sit in a profile regex falls back to the root
// and the web/client/server subdirectories.
func worktreeEnvRules(workspace string) []PathRule {
	if strings.TrimSpace(workspace) == "" {
		return nil
	}
	if !strings.ContainsAny(workspace, "\"\n\r\x00") {
		return []PathRule{{Path: "^" + regexp.QuoteMeta(workspace) + `/(.*/)?\.env(\.(local|production|development))?$`, Kind: PathRegex}}
	}
	names := []string{".env", ".env.local", ".env.production", ".env.development"}
	dirs := []string{workspace, filepath.Join(workspace, "web"), filepath.Join(workspace, "client"), filepath.Join(workspace, "server")}
	var rules []PathRule
	for _, dir := range dirs {
		for _, name := range names {
			rules = append(rules, PathRule{Path: filepath.Join(dir, name), Kind: PathLiteral})
		}
	}
	return rules
}

// GitMetadataDir returns the git directory that commands in workspace must be
// able to write: the repository's own .git, or for a linked worktree the main
// repository's common .git directory.
func GitMetadataDir(workspace string) string {
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return ""
	}
	dotGit := filepath.Join(workspace, ".git")
	st, err := os.Stat(dotGit)
	if err != nil {
		return ""
	}
	if st.IsDir() {
		return dotGit
	}
	raw, err := os.ReadFile(dotGit)
	if err != nil {
		return ""
	}
	gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir:")
	if !ok {
		return ""
	}
	gitDir = strings.TrimSpace(gitDir)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(workspace, gitDir)
	}
	common := filepath.Clean(gitDir)
	if commonRaw, err := os.ReadFile(filepath.Join(common, "commondir")); err == nil {
		dir := strings.TrimSpace(string(commonRaw))
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(common, dir)
		}
		common = filepath.Clean(dir)
	}
	if st, err := os.Stat(common); err != nil || !st.IsDir() {
		return ""
	}
	return common
}

func runtimeStateDirs() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	candidates := []string{
		filepath.Join(home, ".claude"),
		filepath.Join(home, ".claude.json"),
		filepath.Join(home, ".codex"),
		filepath.Join(home, ".codebuddy"),
		filepath.Join(home, ".qoder"),
		filepath.Join(home, ".gemini"),
		filepath.Join(home, ".antigravity"),
	}
	candidates = append(candidates, buildCacheDirs()...)
	var dirs []string
	for _, dir := range candidates {
		if strings.HasSuffix(dir, ".json") {
			if _, err := os.Stat(dir); err == nil {
				dirs = append(dirs, dir)
			}
			continue
		}
		// Runtime CLIs create these lazily; allow and pre-create them so the
		// sandbox can write its own session state on a fresh install.
		_ = os.MkdirAll(dir, 0o700)
		dirs = append(dirs, dir)
	}
	return dirs
}

func canonicalDirectory(directory string) (string, error) {
	directory = strings.TrimSpace(directory)
	if directory == "" {
		return "", errors.New("sandbox workspace is required")
	}
	if strings.HasPrefix(directory, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		directory = filepath.Join(home, strings.TrimPrefix(directory, "~"))
	}
	abs, err := filepath.Abs(directory)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", fmt.Errorf("sandbox workspace is not a directory: %s", abs)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return abs, nil
}

func DefaultRoot() string {
	base := hoxipaths.Home()
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "sandbox-policy")
}
