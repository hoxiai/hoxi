package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

var (
	homeShellRCFiles = []string{
		".zshrc",
		".zshenv",
		".zprofile",
		".zlogin",
		".zlogout",
		".bashrc",
		".bash_profile",
		".bash_login",
		".bash_logout",
		".profile",
		".shrc",
		".kshrc",
		".cshrc",
		".tcshrc",
		".login",
		".envrc",
		".gitconfig",
		".curlrc",
		".wgetrc",
		".npmrc",
		".pypirc",
		".netrc",
	}

	homeShellRCDirs = []string{
		".ssh",
		".gnupg",
		filepath.Join(".config", "fish"),
	}

	installerGlobalSystemDirs = []string{
		"/System",
		"/Library",
		"/Applications",
		"/usr",
		"/bin",
		"/sbin",
		"/lib",
		"/lib64",
		"/boot",
		"/run",
		"/etc",
		"/private/etc",
		"/opt",
		"/private/var/db",
		"/private/var/root",
	}
)

// WithReadOnlyExecRoots pins a session's already-resolved directories read-only.
// Execution is subject to the original profile: an extension cannot remove an
// explicit denial, even when the denied path is an ancestor of a bundle root.
func WithReadOnlyExecRoots(profile Profile, execRoots ...string) (Profile, error) {
	if len(execRoots) == 0 {
		return Profile{}, errors.New("at least one read-only exec root is required")
	}
	roots, err := validatedWorkRoots()
	if err != nil {
		return Profile{}, err
	}
	var strippedSubtrees []string
	for _, raw := range execRoots {
		resolved, err := validateReadOnlyExecRoot(raw, roots)
		if err != nil {
			return Profile{}, err
		}
		strippedSubtrees = append(strippedSubtrees, resolved)
	}

	out := cloneProfile(profile)
	strippedSubtrees = append(strippedSubtrees, roots.packages, roots.runtimes, roots.toolchains, roots.stores)
	out.Filesystem.AllowWrite = filterRulesOutsideSubtrees(out.Filesystem.AllowWrite, strippedSubtrees, roots.envProfile, roots.credentials, roots.credentialsKey)
	out.Filesystem.NameDenyExemptions = filterRulesOutsideSubtrees(out.Filesystem.NameDenyExemptions, strippedSubtrees, roots.envProfile, roots.credentials, roots.credentialsKey)
	for _, dir := range strippedSubtrees {
		out.Filesystem.DenyWrite = appendUniqueRule(out.Filesystem.DenyWrite, PathRule{Path: dir, Kind: PathSubtree})
	}
	for _, file := range []string{
		roots.envProfile, roots.envProfile + ".lock",
		roots.credentials, roots.credentials + ".lock",
		roots.credentialsKey, roots.credentialsKey + ".lock",
	} {
		out.Filesystem.DenyWrite = appendUniqueRule(out.Filesystem.DenyWrite, PathRule{Path: file, Kind: PathLiteral})
		out.Filesystem.DenyRead = appendUniqueRule(out.Filesystem.DenyRead, PathRule{Path: file, Kind: PathLiteral})
	}
	out.Filesystem.DenyRead = appendUniqueRule(out.Filesystem.DenyRead, PathRule{Path: roots.stores, Kind: PathSubtree})
	out.Filesystem.DenyNames = ensureDenyNames(out.Filesystem.DenyNames, ".git", "hoxi.json")
	return out, nil
}

// InstallerProfile confines a direct executable to caller-selected, existing
// installation roots and one private scratch directory. The caller owns package
// selection. A probe can omit all installation roots to allow scratch only.
func InstallerProfile(network NetworkMode, scratch string, writable ...string) (Profile, error) {
	mode, err := NormalizeNetworkMode(string(network))
	if err != nil {
		return Profile{}, err
	}
	roots, err := validatedWorkRoots()
	if err != nil {
		return Profile{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return Profile{}, errors.New("installer needs a user home directory")
	}
	protected := append(secretReadRules(""), agentCredentialRules()...)
	protected = append(protected, credentialSocketRules()...)
	protected = append(protected, containerDaemonSocketRules()...)
	resolvedHome := resolvePathSymlinks(home)
	homeLibrary := filepath.Join(resolvedHome, "Library")
	var allow []PathRule
	for i, dir := range append([]string{scratch}, writable...) {
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil || !filepath.IsAbs(dir) || resolved != dir || strings.TrimSpace(dir) != dir || strings.ContainsAny(dir, "\x00\r\n") {
			return Profile{}, fmt.Errorf("installer requires a canonical directory: %q", dir)
		}
		if st, err := os.Lstat(dir); err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return Profile{}, fmt.Errorf("invalid installation directory: %q", dir)
		}
		for _, broad := range []string{home, roots.hoxiHome, os.TempDir(), "/tmp", "/private/tmp", "/private/var/folders", "/var/tmp"} {
			if isSameOrSubpath(dir, resolvePathSymlinks(broad)) {
				return Profile{}, fmt.Errorf("overly broad installation directory: %q", dir)
			}
		}
		if isSameOrSubpath(homeLibrary, dir) || isSameOrSubpath(dir, homeLibrary) {
			return Profile{}, fmt.Errorf("installation directory intersects user Library: %q", dir)
		}
		if isSameOrSubpath(roots.hoxiHome, dir) && (i == 0 || !(isSameOrSubpath(roots.toolchains, dir) || isStrictSubpath(roots.runtimes, dir))) {
			return Profile{}, fmt.Errorf("protected installation directory: %q", dir)
		}
		for _, rule := range protected {
			if rule.Kind != PathRegex && (isSameOrSubpath(rule.Path, dir) || isSameOrSubpath(dir, rule.Path)) {
				return Profile{}, fmt.Errorf("installation directory intersects protected state: %q", dir)
			}
		}
		allow = appendUniqueRule(allow, PathRule{Path: dir, Kind: PathSubtree})
	}
	p := buildInstallerProfile(roots, scratch, allow, mode)
	if runtime.GOOS == "linux" {
		// Control files and setup receipts live at the installation root.
		// Only the host creates output directories; scratch remains private.
		for _, dir := range writable {
			entries, err := os.ReadDir(dir)
			if err != nil {
				return Profile{}, err
			}
			var children []string
			for _, entry := range entries {
				if entry.IsDir() && (entry.Name() == ".venv" || !strings.HasPrefix(entry.Name(), ".")) && !strings.EqualFold(entry.Name(), "hoxi.json") {
					children = append(children, entry.Name())
				}
			}
			restrictBwrapRoot(&p, dir, children...)
		}
	}
	return p, nil
}

type resolvedWorkRoots struct {
	hoxiHome       string
	work           string
	packages       string
	toolchains     string
	runtimes       string
	workspace      string
	stores         string
	envProfile     string
	credentials    string
	credentialsKey string
}

// Installers may create missing directories. A link (including a dangling
// one or a sibling alias) must never redirect the installer write grant.
func checkManagedDirectory(dir string) error {
	st, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return fmt.Errorf("invalid managed directory %q", dir)
	}
	return nil
}

func validatedWorkRoots() (resolvedWorkRoots, error) {
	rawHome := strings.TrimSpace(hoxipaths.Home())
	if rawHome == "" {
		return resolvedWorkRoots{}, errors.New("hoxi home directory is unavailable")
	}
	hoxiHome := resolvePathSymlinks(rawHome)
	if !filepath.IsAbs(hoxiHome) || filepath.Dir(hoxiHome) == hoxiHome {
		return resolvedWorkRoots{}, errors.New("invalid hoxi home directory")
	}
	work := resolvePathSymlinks(hoxipaths.WorkDir())
	if !isSamePath(work, filepath.Join(hoxiHome, hoxipaths.WorkDirName)) {
		return resolvedWorkRoots{}, errors.New("hoxi work directory escapes hoxi home")
	}
	if err := checkManagedDirectory(hoxipaths.WorkDir()); err != nil {
		return resolvedWorkRoots{}, err
	}
	packages := resolvePathSymlinks(hoxipaths.WorkPackagesDir())
	toolchains := resolvePathSymlinks(hoxipaths.WorkToolchainsDir())
	runtimes := resolvePathSymlinks(hoxipaths.WorkRuntimesDir())
	workspace := resolvePathSymlinks(hoxipaths.WorkWorkspaceDir())
	stores := resolvePathSymlinks(hoxipaths.WorkStoresDir())
	for name, sub := range map[string]string{
		hoxipaths.WorkPackagesDirName:   packages,
		hoxipaths.WorkToolchainsDirName: toolchains,
		hoxipaths.WorkRuntimesDirName:   runtimes,
		hoxipaths.WorkWorkspaceDirName:  workspace,
		hoxipaths.WorkStoresDirName:     stores,
	} {
		if !isSamePath(sub, filepath.Join(work, name)) {
			return resolvedWorkRoots{}, fmt.Errorf("hoxi work %s directory was redirected", name)
		}
		if err := checkManagedDirectory(filepath.Join(work, name)); err != nil {
			return resolvedWorkRoots{}, err
		}
	}
	envProfile := resolvePathSymlinks(hoxipaths.WorkEnvProfilePath())
	if !isSamePath(envProfile, filepath.Join(work, hoxipaths.WorkEnvProfileFileName)) || !isSamePath(resolvePathSymlinks(envProfile+".lock"), envProfile+".lock") {
		return resolvedWorkRoots{}, errors.New("hoxi work environment profile was redirected")
	}
	credentials := resolvePathSymlinks(hoxipaths.WorkCredentialsPath())
	if !isSamePath(credentials, filepath.Join(work, hoxipaths.WorkCredentialsFileName)) || !isSamePath(resolvePathSymlinks(credentials+".lock"), credentials+".lock") {
		return resolvedWorkRoots{}, errors.New("hoxi work credentials vault was redirected")
	}
	credentialsKey := resolvePathSymlinks(hoxipaths.WorkCredentialsKeyPath())
	if !isSamePath(credentialsKey, filepath.Join(work, hoxipaths.WorkCredentialsKeyFileName)) || !isSamePath(resolvePathSymlinks(credentialsKey+".lock"), credentialsKey+".lock") {
		return resolvedWorkRoots{}, errors.New("hoxi work credentials key was redirected")
	}
	return resolvedWorkRoots{
		hoxiHome:       hoxiHome,
		work:           work,
		packages:       packages,
		toolchains:     toolchains,
		runtimes:       runtimes,
		workspace:      workspace,
		stores:         stores,
		envProfile:     envProfile,
		credentials:    credentials,
		credentialsKey: credentialsKey,
	}, nil
}

func buildInstallerProfile(roots resolvedWorkRoots, scratch string, allow []PathRule, mode NetworkMode) Profile {
	var denyWrite []PathRule
	for _, dir := range []string{
		DefaultRoot(),
		hoxipaths.BinDir(),
		hoxipaths.EngineDataDir(),
		hoxipaths.EngineStateDir(),
		filepath.Join(roots.hoxiHome, "sandbox"),
		filepath.Join(roots.hoxiHome, "browser-profile"),
		filepath.Join(roots.hoxiHome, "workspaces"),
		filepath.Join(roots.hoxiHome, "extensions"),
		roots.packages,
		roots.stores,
		roots.workspace,
	} {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		resolved := resolvePathSymlinks(dir)
		if resolved != "" && resolved != string(filepath.Separator) {
			denyWrite = appendUniqueRule(denyWrite, PathRule{Path: resolved, Kind: PathSubtree})
		}
	}
	for _, file := range []string{
		roots.envProfile, roots.envProfile + ".lock",
		roots.credentials, roots.credentials + ".lock",
		roots.credentialsKey, roots.credentialsKey + ".lock",
	} {
		denyWrite = appendUniqueRule(denyWrite, PathRule{Path: file, Kind: PathLiteral})
	}
	for _, rule := range protectedStateRules() {
		denyWrite = appendUniqueRule(denyWrite, normalizeRulePath(rule))
	}
	for _, rule := range laterExecutionCacheRules() {
		denyWrite = appendUniqueRule(denyWrite, rule)
	}
	for _, rule := range homeShellRCWriteDenyRules() {
		denyWrite = appendUniqueRule(denyWrite, rule)
	}
	for _, sysDir := range installerGlobalSystemDirs {
		denyWrite = appendUniqueRule(denyWrite, PathRule{Path: filepath.Clean(sysDir), Kind: PathSubtree})
	}

	var denyRead []PathRule
	for _, rule := range secretReadRules("") {
		denyRead = appendUniqueRule(denyRead, normalizeRulePath(rule))
	}
	for _, rule := range anywhereSecretFileRules() {
		denyRead = appendUniqueRule(denyRead, rule)
	}
	for _, rule := range agentCredentialRules() {
		denyRead = appendUniqueRule(denyRead, rule)
	}
	denyRead = appendUniqueRule(denyRead, PathRule{Path: roots.stores, Kind: PathSubtree})
	for _, file := range []string{
		roots.envProfile, roots.envProfile + ".lock",
		roots.credentials, roots.credentials + ".lock",
		roots.credentialsKey, roots.credentialsKey + ".lock",
	} {
		denyRead = appendUniqueRule(denyRead, PathRule{Path: file, Kind: PathLiteral})
	}

	sockets := append(credentialSocketRules(), containerDaemonSocketRules()...)
	denyRead = append(denyRead, containerDaemonSocketRules()...)
	denyWrite = append(denyWrite, containerDaemonSocketRules()...)
	return Profile{
		Filesystem: FilesystemProfile{
			AllowWrite:         allow,
			DenyWrite:          denyWrite,
			DenyRead:           denyRead,
			DenyNames:          []string{".git", "hoxi.json"},
			TemporaryDirectory: scratch,
		},
		Network: NetworkProfile{
			Mode:        mode,
			DenySockets: sockets,
		},
	}
}

func homeShellRCWriteDenyRules() []PathRule {
	var homes []string
	if envHome := strings.TrimSpace(os.Getenv("HOME")); filepath.IsAbs(envHome) {
		homes = append(homes, filepath.Clean(envHome), resolvePathSymlinks(envHome))
	}
	if usrHome, err := os.UserHomeDir(); err == nil && strings.TrimSpace(usrHome) != "" {
		homes = append(homes, filepath.Clean(usrHome), resolvePathSymlinks(usrHome))
	}
	var rules []PathRule
	for _, h := range uniquePaths(homes...) {
		if h == "" || h == string(filepath.Separator) {
			continue
		}
		for _, rc := range homeShellRCFiles {
			rules = appendUniqueRule(rules, PathRule{Path: filepath.Join(h, rc), Kind: PathLiteral})
		}
		for _, dir := range homeShellRCDirs {
			rules = appendUniqueRule(rules, PathRule{Path: filepath.Join(h, dir), Kind: PathSubtree})
		}
	}
	return rules
}

func validateReadOnlyExecRoot(raw string, roots resolvedWorkRoots) (string, error) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return "", errors.New("read-only exec root must be a non-empty trimmed path")
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("read-only exec root contains control character: %q", raw)
		}
	}
	if strings.HasPrefix(raw, "~") || !filepath.IsAbs(raw) {
		return "", fmt.Errorf("read-only exec root must be an absolute path: %q", raw)
	}
	for _, seg := range strings.Split(filepath.ToSlash(raw), "/") {
		if seg == ".." || seg == ".git" {
			return "", fmt.Errorf("read-only exec root contains disallowed segment %q", raw)
		}
	}
	st, err := os.Stat(raw)
	if err != nil || !st.IsDir() {
		return "", fmt.Errorf("read-only exec root is not an existing directory: %q", raw)
	}
	resolved, err := filepath.EvalSymlinks(raw)
	if err != nil || filepath.Dir(resolved) == resolved || !isSamePath(raw, resolved) {
		return "", fmt.Errorf("read-only exec root changed or is not canonical: %q", raw)
	}
	for _, tempRoot := range []string{os.TempDir(), "/tmp", "/private/tmp", "/var/tmp", "/private/var/folders"} {
		if strings.TrimSpace(tempRoot) == "" {
			continue
		}
		tr := resolvePathSymlinks(tempRoot)
		// Allow HOXI_HOME under temp in tests when the target is explicitly inside validated work bundle roots.
		if isSameOrSubpath(tr, resolved) && !isStrictSubpath(roots.packages, resolved) && !isStrictSubpath(roots.runtimes, resolved) && !isSameOrSubpath(roots.toolchains, resolved) {
			return "", fmt.Errorf("read-only exec root refuses temporary directory: %q", raw)
		}
	}
	if hoxipaths.IsProtectedWorkStatePath(raw) || hoxipaths.IsProtectedWorkStatePath(resolved) {
		return "", fmt.Errorf("read-only exec root refuses protected work state path: %q", raw)
	}
	if isSameOrSubpath(roots.hoxiHome, resolved) {
		if !isStrictSubpath(roots.packages, resolved) && !isStrictSubpath(roots.runtimes, resolved) && !isSameOrSubpath(roots.toolchains, resolved) {
			return "", fmt.Errorf("read-only exec root under ~/.hoxi must reside in work packages, runtimes, or toolchains: %q", raw)
		}
	}
	if usrHome, err := os.UserHomeDir(); err == nil && strings.TrimSpace(usrHome) != "" {
		uh := resolvePathSymlinks(usrHome)
		if isSameOrSubpath(resolved, uh) {
			return "", fmt.Errorf("read-only exec root refuses user home or ancestor: %q", raw)
		}
		for _, secretDir := range []string{".ssh", ".aws", ".gnupg", ".kube", ".azure", ".codex", ".claude", ".gemini", ".docker", ".cargo"} {
			if isSameOrSubpath(filepath.Join(uh, secretDir), resolved) {
				return "", fmt.Errorf("read-only exec root refuses credential directory: %q", raw)
			}
		}
	}
	return resolved, nil
}

func normalizeRulePath(rule PathRule) PathRule {
	if rule.Kind == PathRegex || strings.TrimSpace(rule.Path) == "" {
		return rule
	}
	return PathRule{Path: resolvePathSymlinks(rule.Path), Kind: rule.Kind}
}

func cloneProfile(p Profile) Profile {
	var writeRestrictions []WriteScopeRestriction
	if len(p.Filesystem.WriteRestrictions) > 0 {
		writeRestrictions = make([]WriteScopeRestriction, len(p.Filesystem.WriteRestrictions))
		for i, r := range p.Filesystem.WriteRestrictions {
			writeRestrictions[i] = WriteScopeRestriction{
				Root:       r.Root,
				AllowWrite: append([]PathRule(nil), r.AllowWrite...),
			}
		}
	}
	return Profile{
		partition: p.partition,
		Filesystem: FilesystemProfile{
			AllowWrite:         append([]PathRule(nil), p.Filesystem.AllowWrite...),
			DenyWrite:          append([]PathRule(nil), p.Filesystem.DenyWrite...),
			DenyRead:           append([]PathRule(nil), p.Filesystem.DenyRead...),
			DenyExec:           append([]PathRule(nil), p.Filesystem.DenyExec...),
			WriteRestrictions:  writeRestrictions,
			DenyNames:          append([]string(nil), p.Filesystem.DenyNames...),
			NameDenyExemptions: append([]PathRule(nil), p.Filesystem.NameDenyExemptions...),
			TemporaryDirectory: p.Filesystem.TemporaryDirectory,
		},
		Network: NetworkProfile{
			Mode:              p.Network.Mode,
			DenySockets:       append([]PathRule(nil), p.Network.DenySockets...),
			DenyLoopbackPorts: append([]int(nil), p.Network.DenyLoopbackPorts...),
			DenyLoopbackTCP:   append([]int(nil), p.Network.DenyLoopbackTCP...),
			DenyLoopbackUDP:   append([]int(nil), p.Network.DenyLoopbackUDP...),
			AllowUnixSockets:  append([]PathRule(nil), p.Network.AllowUnixSockets...),
		},
	}
}

func filterRulesOutsideSubtrees(rules []PathRule, subtrees []string, exactFiles ...string) []PathRule {
	var out []PathRule
	for _, r := range rules {
		if r.Kind != PathRegex {
			rp := resolvePathSymlinks(r.Path)
			blocked := false
			for _, sub := range subtrees {
				if sub != "" && isSameOrSubpath(sub, rp) {
					blocked = true
					break
				}
			}
			if !blocked {
				for _, f := range exactFiles {
					if f != "" && (isSamePath(f, rp) || isSamePath(f+".lock", rp)) {
						blocked = true
						break
					}
				}
			}
			if blocked {
				continue
			}
		}
		out = append(out, r)
	}
	return out
}

func ensureDenyNames(names []string, required ...string) []string {
	seen := make(map[string]bool, len(names)+len(required))
	out := make([]string, 0, len(names)+len(required))
	for _, n := range names {
		if strings.TrimSpace(n) != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, req := range required {
		if !seen[req] {
			seen[req] = true
			out = append(out, req)
		}
	}
	return out
}

func appendUniqueRule(rules []PathRule, candidate PathRule) []PathRule {
	if strings.TrimSpace(candidate.Path) == "" {
		return rules
	}
	for _, existing := range rules {
		if existing.Kind == candidate.Kind && existing.Path == candidate.Path {
			return rules
		}
	}
	return append(rules, candidate)
}

func uniquePaths(paths ...string) []string {
	seen := make(map[string]bool, len(paths))
	var out []string
	for _, p := range paths {
		cleaned := strings.TrimSpace(p)
		if cleaned == "" {
			continue
		}
		cleaned = filepath.Clean(cleaned)
		key := cleaned
		if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if !seen[key] {
			seen[key] = true
			out = append(out, cleaned)
		}
	}
	return out
}

func isSamePath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func isSameOrSubpath(base, target string) bool {
	if base == "" || target == "" {
		return false
	}
	cb, ct := filepath.Clean(base), filepath.Clean(target)
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		cb, ct = strings.ToLower(cb), strings.ToLower(ct)
	}
	rel, err := filepath.Rel(cb, ct)
	if err != nil {
		return false
	}
	slash := filepath.ToSlash(rel)
	return slash == "." || (slash != ".." && !strings.HasPrefix(slash, "../") && !filepath.IsAbs(rel))
}

func isStrictSubpath(base, target string) bool {
	return isSameOrSubpath(base, target) && !isSamePath(base, target)
}
