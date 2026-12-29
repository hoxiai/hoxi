package hoxipaths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

const (
	// WorkDirName is the vendor-neutral per-user work runtime root under ~/.hoxi.
	WorkDirName = "work"
	// WorkPackagesDirName holds immutable installed app package bundles.
	WorkPackagesDirName = "packages"
	// WorkToolchainsDirName holds shared managed toolchains (e.g. Python, Node, uv).
	WorkToolchainsDirName = "toolchains"
	// WorkRuntimesDirName holds per-app isolated runtime environments (venvs, node_modules).
	WorkRuntimesDirName = "runtimes"
	// WorkWorkspaceDirName holds default scratch workspace state for work sessions.
	WorkWorkspaceDirName = "workspace"
	// WorkStoresDirName holds sensitive work store profiles and state.
	WorkStoresDirName = "stores"
	// WorkEnvProfileFileName is the managed work environment profile under ~/.hoxi/work.
	WorkEnvProfileFileName = "env-profile.json"
	// WorkCredentialsFileName is the single-source-of-truth encrypted credential vault under ~/.hoxi/work.
	WorkCredentialsFileName = "credentials.json"
	// WorkCredentialsKeyFileName is the 0600 fallback vault key under ~/.hoxi/work when OS keychain is unavailable.
	WorkCredentialsKeyFileName = "credentials.key"
	// WorkAppRegistryFileName is the installed work app registry under ~/.hoxi.
	WorkAppRegistryFileName = "work-apps.json"
)

var (
	workIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

	workProtectedStateEntries = []string{
		"work-apps.json",
		"work-apps.json.lock",
		"env-profile.json",
		"env-profile.json.lock",
		"work/env-profile.json",
		"work/env-profile.json.lock",
		"credentials.json",
		"credentials.json.lock",
		"credentials.key",
		"credentials.key.lock",
		"work/credentials.json",
		"work/credentials.json.lock",
		"work/credentials.key",
		"work/credentials.key.lock",
		"work-stores.json",
		"work-stores.json.lock",
		"work/stores.json",
		"work/stores.json.lock",
		"work/packages.json",
		"work/packages.json.lock",
	}
)

func init() {
	existing := make(map[string]bool, len(protectedStateFiles))
	for _, entry := range protectedStateFiles {
		existing[strings.ToLower(entry)] = true
	}
	for _, entry := range workProtectedStateEntries {
		lower := strings.ToLower(entry)
		if !existing[lower] {
			protectedStateFiles = append(protectedStateFiles, lower)
			existing[lower] = true
		}
	}
}

// WorkDir returns ~/.hoxi/work (or $HOXI_HOME/work), or "" when Home() is unknown.
func WorkDir() string {
	return Join(WorkDirName)
}

// WorkPackagesDir returns ~/.hoxi/work/packages, or "" when Home() is unknown.
func WorkPackagesDir() string {
	return Join(WorkDirName, WorkPackagesDirName)
}

// WorkToolchainsDir returns ~/.hoxi/work/toolchains, or "" when Home() is unknown.
func WorkToolchainsDir() string {
	return Join(WorkDirName, WorkToolchainsDirName)
}

// WorkRuntimesDir returns ~/.hoxi/work/runtimes, or "" when Home() is unknown.
func WorkRuntimesDir() string {
	return Join(WorkDirName, WorkRuntimesDirName)
}

// WorkWorkspaceDir returns ~/.hoxi/work/workspace, or "" when Home() is unknown.
func WorkWorkspaceDir() string {
	return Join(WorkDirName, WorkWorkspaceDirName)
}

// WorkStoresDir returns ~/.hoxi/work/stores, or "" when Home() is unknown.
func WorkStoresDir() string {
	return Join(WorkDirName, WorkStoresDirName)
}

// WorkEnvProfilePath returns ~/.hoxi/work/env-profile.json, or "" when Home() is unknown.
func WorkEnvProfilePath() string {
	return Join(WorkDirName, WorkEnvProfileFileName)
}

// WorkCredentialsPath returns ~/.hoxi/work/credentials.json, or "" when Home() is unknown.
func WorkCredentialsPath() string {
	return Join(WorkDirName, WorkCredentialsFileName)
}

// WorkCredentialsKeyPath returns ~/.hoxi/work/credentials.key, or "" when Home() is unknown.
func WorkCredentialsKeyPath() string {
	return Join(WorkDirName, WorkCredentialsKeyFileName)
}

// WorkAppRegistryPath returns ~/.hoxi/work-apps.json, or "" when Home() is unknown.
func WorkAppRegistryPath() string {
	return Join(WorkAppRegistryFileName)
}

// ValidateWorkSegment validates a single path segment (such as a version or
// toolchain identifier) without silently trimming or normalizing unsafe input.
func ValidateWorkSegment(seg string) (string, error) {
	if seg == "" {
		return "", errors.New("work identifier is required")
	}
	if strings.TrimSpace(seg) != seg {
		return "", fmt.Errorf("work identifier %q must not have leading or trailing whitespace", seg)
	}
	if strings.Contains(seg, "..") || strings.ContainsAny(seg, `/\`) {
		return "", fmt.Errorf("work identifier %q must be a single safe path segment", seg)
	}
	if !workIDPattern.MatchString(seg) {
		return "", fmt.Errorf("invalid work identifier %q", seg)
	}
	lower := strings.ToLower(seg)
	if lower == "hoxi.json" || IsProtectedStateFile(lower) {
		return "", fmt.Errorf("reserved work identifier %q", seg)
	}
	return seg, nil
}

// ValidateWorkAppID validates an app/package identifier used under
// ~/.hoxi/work/{packages,runtimes}/<appId>.
func ValidateWorkAppID(appID string) (string, error) {
	id, err := ValidateWorkSegment(appID)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(id) {
	case "current", "versions":
		return "", fmt.Errorf("reserved work app id %q", appID)
	}
	return id, nil
}

// ProtectedWorkStatePaths returns the concrete sensitive work state files and
// directories under Home() that confined sessions and untrusted tools must not read or mutate.
func ProtectedWorkStatePaths() []string {
	if Home() == "" {
		return nil
	}
	return []string{
		WorkAppRegistryPath(),
		WorkAppRegistryPath() + ".lock",
		WorkEnvProfilePath(),
		WorkEnvProfilePath() + ".lock",
		WorkCredentialsPath(),
		WorkCredentialsPath() + ".lock",
		WorkCredentialsKeyPath(),
		WorkCredentialsKeyPath() + ".lock",
		WorkStoresDir(),
		Join(WorkDirName, "stores.json"),
		Join(WorkDirName, "stores.json.lock"),
		Join(WorkDirName, "packages.json"),
		Join(WorkDirName, "packages.json.lock"),
	}
}

// IsProtectedWorkStatePath reports whether p points to or lies inside sensitive
// work state (such as ~/.hoxi/work-apps.json, ~/.hoxi/work/env-profile.json, or
// ~/.hoxi/work/stores/**).
func IsProtectedWorkStatePath(p string) bool {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return false
	}
	cleaned := filepath.Clean(trimmed)
	if home := Home(); home != "" {
		for _, protected := range ProtectedWorkStatePaths() {
			if protected == "" {
				continue
			}
			if sameOrSubpath(protected, cleaned) {
				return true
			}
		}
	}
	slash := strings.ToLower(filepath.ToSlash(cleaned))
	for _, token := range []string{
		"/.hoxi/work-apps.json",
		"/.hoxi/work-apps.json.lock",
		"/.hoxi/work-stores.json",
		"/.hoxi/work-stores.json.lock",
		"/.hoxi/work/env-profile.json",
		"/.hoxi/work/env-profile.json.lock",
		"/.hoxi/work/credentials.json",
		"/.hoxi/work/credentials.json.lock",
		"/.hoxi/work/credentials.key",
		"/.hoxi/work/credentials.key.lock",
		"/.hoxi/work/stores.json",
		"/.hoxi/work/stores.json.lock",
		"/.hoxi/work/packages.json",
		"/.hoxi/work/packages.json.lock",
	} {
		if strings.HasSuffix(slash, token) || slash == strings.TrimPrefix(token, "/") {
			return true
		}
	}
	if strings.HasSuffix(slash, "/.hoxi/work/stores") ||
		strings.Contains(slash, "/.hoxi/work/stores/") ||
		slash == ".hoxi/work/stores" ||
		strings.HasPrefix(slash, ".hoxi/work/stores/") {
		return true
	}
	return false
}

func sameOrSubpath(base, target string) bool {
	baseClean := filepath.Clean(base)
	targetClean := filepath.Clean(target)
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		baseClean = strings.ToLower(baseClean)
		targetClean = strings.ToLower(targetClean)
	}
	rel, err := filepath.Rel(baseClean, targetClean)
	if err != nil {
		return false
	}
	slashRel := filepath.ToSlash(rel)
	return slashRel == "." || (slashRel != ".." && !strings.HasPrefix(slashRel, "../") && !filepath.IsAbs(rel))
}

// IsDeniedDocOrSpreadsheetPath reports whether p points to a credential file,
// secret key, environment file, or protected internal directory (.git, .ssh,
// .aws, .gnupg, .kube, .claude, .opencode, .agents, or .hoxi outside of
// .hoxi/attachments/*, .hoxi/worktrees/<id>/*, and global Work workspaces
// ~/.hoxi/workspaces/<scope>/...). Used as the single source of truth across
// CLI document commands and Gateway spreadsheet/file writes.
func IsDeniedDocOrSpreadsheetPath(p string) bool {
	if strings.ContainsAny(p, "\x00\r\n") {
		return true
	}
	if IsProtectedWorkStatePath(p) {
		return true
	}

	inspectPath := p
	if rel, ok := stripGlobalWorkWorkspacePrefix(p); ok {
		inspectPath = rel
	} else if isDirectHoxiHomeProtectedPath(p) {
		return true
	}

	slash := filepath.ToSlash(filepath.Clean(inspectPath))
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

func isValidWorkWorkspaceScope(seg string) bool {
	if seg == "" || len(seg) > 64 {
		return false
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func isValidWorkWorkspaceStoreSeg(seg string) bool {
	if seg == "" || seg == "." || seg == ".." || len(seg) > 257 || strings.Contains(seg, "..") {
		return false
	}
	if strings.HasPrefix(seg, "~") {
		hexPart := seg[1:]
		if len(hexPart) < 2 || len(hexPart)%2 != 0 {
			return false
		}
		for i := 0; i < len(hexPart); i++ {
			c := hexPart[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func hasRawParentTraversal(raw string) bool {
	for _, seg := range strings.FieldsFunc(raw, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return true
		}
	}
	return false
}

func globalHoxiHomeRoots() []string {
	var roots []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		s := strings.TrimRight(strings.ToLower(filepath.ToSlash(filepath.Clean(p))), "/")
		if s == "" || s == "/" {
			return
		}
		// Never treat system or root-owned homes as user Hoxi workspace roots.
		for _, blocked := range []string{"/etc/", "/root/", "/var/root/", "/proc/", "/sys/"} {
			if strings.HasPrefix(s+"/", blocked) {
				return
			}
		}
		for _, existing := range roots {
			if existing == s {
				return
			}
		}
		roots = append(roots, s)
	}
	if h := Home(); h != "" {
		add(h)
		if resolved, err := filepath.EvalSymlinks(h); err == nil {
			add(resolved)
		}
	}
	if userHome, err := os.UserHomeDir(); err == nil && strings.TrimSpace(userHome) != "" {
		hoxiDir := filepath.Join(filepath.Clean(userHome), ".hoxi")
		add(hoxiDir)
		if resolved, err := filepath.EvalSymlinks(hoxiDir); err == nil {
			add(resolved)
		}
	}
	return roots
}

func matchGlobalHoxiHomeRemainder(rawSlash string) (rest string, ok bool) {
	lower := strings.ToLower(rawSlash)
	for _, prefix := range []string{"~/.hoxi/", "$home/.hoxi/", "${home}/.hoxi/"} {
		if strings.HasPrefix(lower, prefix) {
			return rawSlash[len(prefix):], true
		}
	}
	for _, root := range globalHoxiHomeRoots() {
		if strings.HasPrefix(lower, root+"/") {
			return rawSlash[len(root)+1:], true
		}
	}
	isSafeUserSeg := func(u string) bool {
		return u != "" && u != "." && u != ".." && !strings.ContainsAny(u, "*?[]{}$`\\")
	}
	rawParts := strings.Split(strings.TrimLeft(rawSlash, "/"), "/")
	lowerParts := strings.Split(strings.TrimLeft(lower, "/"), "/")
	if strings.HasPrefix(rawSlash, "/") {
		if len(lowerParts) >= 4 && (lowerParts[0] == "users" || lowerParts[0] == "home") && isSafeUserSeg(lowerParts[1]) && lowerParts[2] == ".hoxi" {
			return strings.Join(rawParts[3:], "/"), true
		}
		if len(lowerParts) >= 5 && lowerParts[0] == "private" && (lowerParts[1] == "users" || lowerParts[1] == "home") && isSafeUserSeg(lowerParts[2]) && lowerParts[3] == ".hoxi" {
			return strings.Join(rawParts[4:], "/"), true
		}
	} else if len(lowerParts) >= 5 && len(lowerParts[0]) == 2 && lowerParts[0][1] == ':' && lowerParts[1] == "users" && isSafeUserSeg(lowerParts[2]) && lowerParts[3] == ".hoxi" {
		return strings.Join(rawParts[4:], "/"), true
	}
	return "", false
}

// stripGlobalWorkWorkspacePrefix recognizes a valid global Work workspace path
// (~/.hoxi/workspaces/<scope>/... with zero ".." segments) and returns the
// inner path relative to the workspace so all workspace-internal security rules
// (.hoxi, .git, .env, *.key, etc.) still apply strictly.
func stripGlobalWorkWorkspacePrefix(rawPath string) (string, bool) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || hasRawParentTraversal(trimmed) {
		return "", false
	}
	rawSlash := strings.TrimRight(strings.ReplaceAll(trimmed, `\`, "/"), "/")
	rest, matched := matchGlobalHoxiHomeRemainder(rawSlash)
	if !matched || rest == "" {
		return "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 3 || !strings.EqualFold(parts[0], "workspaces") {
		return "", false
	}
	scope := strings.ToLower(parts[1])
	if !isValidWorkWorkspaceScope(scope) {
		return "", false
	}
	if scope == "default" {
		// Default workspace allows ~/.hoxi/workspaces/default/<rel...> as well as
		// Work app/store paths ~/.hoxi/workspaces/default/<appId>/<storeId>/<rel...>.
		// Reject bare protected state filenames placed directly at the root.
		if len(parts) == 3 && IsProtectedStateFile(parts[2]) {
			return "", false
		}
		return strings.Join(parts[2:], "/"), true
	}
	// Non-default scopes must conform to <scope>/<appId>/<storeId>(/<rel...>).
	if len(parts) < 4 {
		return "", false
	}
	if _, err := ValidateWorkAppID(parts[2]); err != nil {
		return "", false
	}
	if !isValidWorkWorkspaceStoreSeg(strings.ToLower(parts[3])) {
		return "", false
	}
	if len(parts) == 4 {
		if IsProtectedStateFile(parts[3]) {
			return "", false
		}
		return parts[3], true
	}
	return strings.Join(parts[4:], "/"), true
}

func isDirectHoxiHomeProtectedPath(p string) bool {
	cleaned := filepath.Clean(strings.TrimSpace(p))
	if cleaned == "" {
		return false
	}
	lowerSlash := strings.ToLower(filepath.ToSlash(cleaned))
	for _, root := range globalHoxiHomeRoots() {
		if !strings.HasPrefix(lowerSlash, root+"/") {
			continue
		}
		rel := strings.TrimPrefix(lowerSlash, root+"/")
		if rel == "" {
			return true
		}
		firstSeg := strings.SplitN(rel, "/", 2)[0]
		if firstSeg == "workspaces" || firstSeg == "attachments" || firstSeg == "worktrees" {
			return false
		}
		if IsProtectedStateFile(rel) || IsProtectedStateFile(firstSeg) ||
			strings.HasPrefix(firstSeg, "hoxi.db") ||
			strings.HasPrefix(firstSeg, "credentials") ||
			strings.HasPrefix(rel, "work/stores") ||
			strings.HasPrefix(rel, "work/credentials") {
			return true
		}
	}
	return false
}
