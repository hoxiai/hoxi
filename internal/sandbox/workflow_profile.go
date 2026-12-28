package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

// WorkflowProfile confines a hoxi_run_workflow Python subprocess:
//   - Network: NetworkDeny with ONLY the host's per-run authenticated loopback
//     callbackPort reachable over localhost TCP (no outbound internet, no other
//     localhost services, no credential/container Unix sockets).
//   - Reads: blocks secret/credential directories, .env* and private key files
//     anywhere, other agents' tokens, container sockets, and global ~/.hoxi
//     sensitive state (sessions, work, sandbox, browser-profile*, auth/models).
//   - Writes: restricted to the per-run scratchDir (and workspace when
//     !readOnly), denying .git, hoxi.json, .envrc, and global ~/.hoxi state.
func WorkflowProfile(workspace, scratchDir string, callbackPort int, readOnly bool) (Profile, error) {
	if callbackPort <= 0 || callbackPort > 65535 {
		return Profile{}, fmt.Errorf("workflow sandbox requires valid callback port, got %d", callbackPort)
	}
	wsDir, err := canonicalDirectory(workspace)
	if err != nil {
		return Profile{}, err
	}
	scratch, err := canonicalDirectory(scratchDir)
	if err != nil {
		return Profile{}, err
	}
	if err := checkWorkflowWritableRoot(scratch); err != nil {
		return Profile{}, err
	}

	allow := []PathRule{
		{Path: scratch, Kind: PathSubtree},
		{Path: "/dev", Kind: PathSubtree},
	}
	if !readOnly {
		if err := checkWorkflowWritableRoot(wsDir); err != nil {
			return Profile{}, err
		}
		allow = appendUniqueRule(allow, PathRule{Path: wsDir, Kind: PathSubtree})
	}

	var denyWrite []PathRule
	var writeRestrictions []WriteScopeRestriction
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
		if dir != "" && dir != string(filepath.Separator) {
			denyWrite = appendUniqueRule(denyWrite, PathRule{Path: resolvePathSymlinks(dir), Kind: PathSubtree})
		}
	}
	denyWrite = append(denyWrite, protectedStateRules()...)
	denyWrite = append(denyWrite, laterExecutionCacheRules()...)
	denyWrite = append(denyWrite, containerDaemonSocketRules()...)

	hoxiHome := strings.TrimSpace(hoxipaths.Home())
	wsInsideHoxiHome := false
	if hoxiHome != "" && hoxiHome != string(filepath.Separator) {
		resolvedHoxi := resolvePathSymlinks(hoxiHome)
		wsInsideHoxiHome = isStrictSubpath(resolvedHoxi, wsDir)
		if wsInsideHoxiHome && !readOnly {
			// Work App isolated store workspace (~/.hoxi/workspaces/<scope>/<app>/<store>):
			// restrict all writes under ~/.hoxi strictly to this single workspace.
			writeRestrictions = append(writeRestrictions, WriteScopeRestriction{
				Root:       PathRule{Path: resolvedHoxi, Kind: PathSubtree},
				AllowWrite: []PathRule{{Path: wsDir, Kind: PathSubtree}},
			})
		} else {
			denyWrite = appendUniqueRule(denyWrite, PathRule{Path: resolvedHoxi, Kind: PathSubtree})
		}
	}

	denyRead := append(secretReadRules(wsDir), anywhereSecretFileRules()...)
	denyRead = append(denyRead, agentCredentialRules()...)
	denyRead = append(denyRead, containerDaemonSocketRules()...)
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		resolvedHome := resolvePathSymlinks(home)
		denyRead = appendUniqueRule(denyRead, PathRule{
			Path: filepath.Join(resolvedHome, "Library", "Keychains"),
			Kind: PathSubtree,
		})
	}
	if hoxiHome != "" && hoxiHome != string(filepath.Separator) {
		resolvedHoxi := resolvePathSymlinks(hoxiHome)
		for _, sub := range []string{
			"sessions",
			"work",
			"sandbox",
			"apple-signing",
			"browser-profile",
			"browser-profile-sessions",
			"browser-profile-stores",
			"browser-profile-background",
			"orchestration",
			"engine-data",
			"engine-state",
			"bin",
			"code-index",
		} {
			denyRead = appendUniqueRule(denyRead, PathRule{Path: filepath.Join(resolvedHoxi, sub), Kind: PathSubtree})
		}
		if !wsInsideHoxiHome {
			denyRead = appendUniqueRule(denyRead, PathRule{Path: filepath.Join(resolvedHoxi, "workspaces"), Kind: PathSubtree})
		}
	}

	denySockets := append(credentialSocketRules(), containerDaemonSocketRules()...)
	return Profile{
		Filesystem: FilesystemProfile{
			AllowWrite:         allow,
			DenyWrite:          denyWrite,
			DenyRead:           denyRead,
			WriteRestrictions:  writeRestrictions,
			DenyNames:          []string{".git", "hoxi.json", ".envrc"},
			TemporaryDirectory: scratch,
		},
		Network: NetworkProfile{
			Mode:                  NetworkDeny,
			AllowLoopbackTCPPorts: []int{callbackPort},
			DenySockets:           denySockets,
		},
	}, nil
}

func checkWorkflowWritableRoot(dir string) error {
	if dir == "" || dir == string(filepath.Separator) {
		return errors.New("workflow sandbox refuses the filesystem root")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		resolvedHome := resolvePathSymlinks(home)
		if rel, err := filepath.Rel(dir, resolvedHome); err == nil && (rel == "." || !strings.HasPrefix(rel, "..")) {
			return errors.New("workflow sandbox refuses the home directory or its ancestors")
		}
	}
	return nil
}
