package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const (
	lspEnvScanMaxDepth   = 6
	lspEnvScanMaxEntries = 4000
)

// LSPOptions constrains a persistent language server beyond the default
// read-only workspace and network-denied confinement.
type LSPOptions struct {
	// ExtraReadOnlyRoots are additional repository or sibling roots that must
	// remain read-only (e.g. the main repository checkout of an isolated worktree).
	ExtraReadOnlyRoots []string
	// DenyExecRoots are subtrees from which the confined LSP server must not
	// execute binaries (e.g. session ReadOnlyPaths or isolated sibling roots).
	DenyExecRoots []string
}

// LSPProfile builds a strict OS sandbox profile for a session-scoped persistent
// language server:
//   - Network is completely denied (NetworkDeny) and credential/container sockets
//     are blocked so the language server cannot exfiltrate code or reach local
//     control APIs.
//   - Only scratchDir (dedicated per-server temp/cache directory) and /dev are
//     writable; the workspace, extra repository roots, and Hoxi state stay
//     strictly read-only.
//   - Host credential directories, Hoxi private session/policy state, container
//     sockets, and workspace .env files are denied for reading.
func LSPProfile(workspace, scratchDir string, opts LSPOptions) (Profile, error) {
	canonWS, err := canonicalDirectory(workspace)
	if err != nil {
		return Profile{}, fmt.Errorf("lsp sandbox workspace: %w", err)
	}
	canonScratch, err := canonicalDirectory(scratchDir)
	if err != nil {
		return Profile{}, fmt.Errorf("lsp sandbox scratch dir: %w", err)
	}
	if isPathWithinDir(canonWS, canonScratch) || isPathWithinDir(canonScratch, canonWS) {
		return Profile{}, errors.New("lsp sandbox scratch dir must be outside the workspace")
	}

	hoxiHome := ""
	if h := strings.TrimSpace(hoxipaths.Home()); h != "" {
		hoxiHome = resolvePathSymlinks(h)
		if isPathWithinDir(hoxiHome, canonScratch) || isPathWithinDir(canonScratch, hoxiHome) {
			return Profile{}, errors.New("lsp sandbox scratch dir must be outside Hoxi home")
		}
	}

	allowWrite := []PathRule{
		{Path: canonScratch, Kind: PathSubtree},
		{Path: "/dev", Kind: PathSubtree},
	}

	denyWrite := []PathRule{
		{Path: canonWS, Kind: PathSubtree},
	}
	writeRestrictions := []WriteScopeRestriction{
		{Root: PathRule{Path: canonWS, Kind: PathSubtree}},
	}
	if hoxiHome != "" && hoxiHome != string(filepath.Separator) {
		denyWrite = appendUniqueRule(denyWrite, PathRule{Path: hoxiHome, Kind: PathSubtree})
	}
	for _, dir := range []string{
		DefaultRoot(),
		hoxipaths.BinDir(),
		hoxipaths.EngineDataDir(),
		hoxipaths.EngineStateDir(),
		hoxipaths.WorkPackagesDir(),
		hoxipaths.WorkRuntimesDir(),
		hoxipaths.WorkToolchainsDir(),
		hoxipaths.WorkStoresDir(),
	} {
		if strings.TrimSpace(dir) != "" && dir != string(filepath.Separator) {
			denyWrite = appendUniqueRule(denyWrite, PathRule{Path: resolvePathSymlinks(dir), Kind: PathSubtree})
		}
	}
	denyWrite = append(denyWrite, protectedStateRules()...)
	denyWrite = append(denyWrite, containerDaemonSocketRules()...)

	denyRead := append(secretReadRules(canonWS), containerDaemonSocketRules()...)
	if hoxiHome != "" && hoxiHome != string(filepath.Separator) {
		for _, sub := range []string{"sessions", "sandbox"} {
			denyRead = appendUniqueRule(denyRead, PathRule{Path: filepath.Join(hoxiHome, sub), Kind: PathSubtree})
		}
	}
	if defRoot := strings.TrimSpace(DefaultRoot()); defRoot != "" && defRoot != string(filepath.Separator) {
		denyRead = appendUniqueRule(denyRead, PathRule{Path: resolvePathSymlinks(defRoot), Kind: PathSubtree})
	}
	for _, envPath := range discoverWorkspaceEnvFiles(canonWS) {
		denyRead = appendUniqueRule(denyRead, PathRule{Path: envPath, Kind: PathLiteral})
	}

	for _, rawRoot := range opts.ExtraReadOnlyRoots {
		if strings.TrimSpace(rawRoot) == "" {
			continue
		}
		canonRoot, rErr := canonicalDirectory(rawRoot)
		if rErr != nil {
			continue
		}
		if isPathWithinDir(canonRoot, canonScratch) || isPathWithinDir(canonScratch, canonRoot) {
			return Profile{}, errors.New("lsp sandbox scratch dir must be outside repository roots")
		}
		denyWrite = appendUniqueRule(denyWrite, PathRule{Path: canonRoot, Kind: PathSubtree})
		if canonRoot != canonWS {
			writeRestrictions = append(writeRestrictions, WriteScopeRestriction{
				Root: PathRule{Path: canonRoot, Kind: PathSubtree},
			})
			denyRead = append(denyRead, worktreeEnvRules(canonRoot)...)
			for _, envPath := range discoverWorkspaceEnvFiles(canonRoot) {
				denyRead = appendUniqueRule(denyRead, PathRule{Path: envPath, Kind: PathLiteral})
			}
		}
	}

	var denyExec []PathRule
	for _, rawExec := range opts.DenyExecRoots {
		trimmed := strings.TrimSpace(rawExec)
		if trimmed == "" {
			continue
		}
		resolved := resolvePathSymlinks(trimmed)
		denyExec = appendUniqueRule(denyExec, PathRule{Path: resolved, Kind: PathSubtree})
		denyWrite = appendUniqueRule(denyWrite, PathRule{Path: resolved, Kind: PathSubtree})
	}

	denySockets := append(credentialSocketRules(), containerDaemonSocketRules()...)
	return Profile{
		Filesystem: FilesystemProfile{
			AllowWrite:         allowWrite,
			DenyWrite:          denyWrite,
			DenyRead:           denyRead,
			DenyExec:           denyExec,
			WriteRestrictions:  writeRestrictions,
			DenyNames:          []string{".git", "hoxi.json"},
			TemporaryDirectory: canonScratch,
		},
		Network: NetworkProfile{
			Mode:        NetworkDeny,
			DenySockets: denySockets,
		},
	}, nil
}

func isWorkspaceSecretEnvFile(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case ".env", ".env.local", ".env.production", ".env.development":
		return true
	default:
		return false
	}
}

// discoverWorkspaceEnvFiles returns concrete paths of existing secret .env
// files inside root (bounded depth & entries) so mount-namespace backends like
// Linux bwrap mask them even when root itself is mounted read-only.
func discoverWorkspaceEnvFiles(root string) []string {
	var found []string
	entries := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		entries++
		if entries > lspEnvScanMaxEntries {
			return filepath.SkipAll
		}
		if p == root {
			return nil
		}
		rel, rErr := filepath.Rel(root, p)
		if rErr != nil {
			return nil
		}
		depth := strings.Count(filepath.ToSlash(rel), "/") + 1
		if d.IsDir() {
			name := d.Name()
			if depth > lspEnvScanMaxDepth || name == ".git" || name == ".hoxi" || bwrapSkipWalkDirs[name] {
				return filepath.SkipDir
			}
			return nil
		}
		if isWorkspaceSecretEnvFile(d.Name()) {
			found = append(found, resolvePathSymlinks(p))
		}
		return nil
	})
	return found
}
