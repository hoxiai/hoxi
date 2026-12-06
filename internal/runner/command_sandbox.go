package runner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/sandbox"
)

var errIsolatedTaskNeedsCommandSandbox = errors.New("subprocesses in this intake task require a supported command sandbox; use Hoxi Native file tools if one is unavailable")

// confineRuntimeCommand wraps a runtime subprocess in the OS sandbox.
// The runtime itself still needs outbound network access for model calls, so
// only the filesystem boundary is enforced here.
func (s *Service) confineRuntimeCommand(rec SessionRecord, bin string, args []string) (string, []string, error) {
	if rec.WorktreeWritesOnly && (!rec.CommandSandbox || !sandbox.CanApply()) {
		return "", nil, errIsolatedTaskNeedsCommandSandbox
	}
	if !rec.CommandSandbox {
		return bin, args, nil
	}
	if !sandbox.Available() {
		return "", nil, errors.New(sandbox.UnavailableReason())
	}
	profile, err := s.runtimeCommandProfile(rec)
	if err != nil {
		return "", nil, err
	}
	return sandbox.WrapExec(profile, bin, args)
}

func (s *Service) runtimeCommandProfile(rec SessionRecord) (sandbox.Profile, error) {
	var extraWritable []string
	if rec.WorktreeWritesOnly {
		if err := validateTaskWorktree(rec); err != nil {
			return sandbox.Profile{}, err
		}
	} else {
		extraWritable = append(extraWritable, writableGitDir(rec.ProjectDir))
	}
	if rec.Runtime == string(RuntimeGeminiCLI) {
		extraWritable = append(extraWritable, geminiSandboxWritableDirs()...)
	}
	profile, err := sandbox.DefaultProfile(rec.WorktreePath, sandbox.NetworkAllow, extraWritable...)
	if err != nil {
		return sandbox.Profile{}, err
	}
	if bundle, bErr := s.ResolveSessionBundle(rec.ID, rec.WorktreePath); bErr == nil {
		if len(bundle.AppIDs) > 0 {
			if withApps, aErr := sandbox.WithWorkAppPackageAccess(profile, bundle.AppIDs...); aErr == nil {
				profile = withApps
			}
		}
		if len(bundle.ReadOnlyExecRoots) > 0 {
			if withRoots, rErr := sandbox.WithReadOnlyExecRoots(profile, bundle.ReadOnlyExecRoots...); rErr == nil {
				profile = withRoots
			}
		}
	}
	if scope := sessionPathScope(rec); !scope.IsEmpty() {
		profile, err = sandbox.ApplyPathScope(profile, rec.WorktreePath, scope, rec.ProjectDir)
		if err != nil {
			return sandbox.Profile{}, err
		}
	}
	if rec.WorktreeWritesOnly {
		// An explicit writable-path allowlist already covers both checkouts.
		// Otherwise pin the primary repository read-only, even if it is under
		// a default writable temp/cache path. Only this worktree may be edited.
		if len(rec.WritablePaths) == 0 {
			repo, err := filepath.EvalSymlinks(rec.ProjectDir)
			if err != nil {
				return sandbox.Profile{}, err
			}
			worktree, err := filepath.EvalSymlinks(rec.WorktreePath)
			if err != nil {
				return sandbox.Profile{}, err
			}
			profile.Filesystem.WriteRestrictions = append(profile.Filesystem.WriteRestrictions, sandbox.WriteScopeRestriction{
				Root:       sandbox.PathRule{Path: repo, Kind: sandbox.PathSubtree},
				AllowWrite: []sandbox.PathRule{{Path: worktree, Kind: sandbox.PathSubtree}},
			})
		}
		// A reference under a normally writable cache/temp root must still stay read-only.
		for _, root := range s.configuredIsolatedSiblingRoots(rec) {
			rule := sandbox.PathRule{Path: root, Kind: sandbox.PathSubtree}
			profile.Filesystem.DenyWrite = append(profile.Filesystem.DenyWrite, rule)
			profile.Filesystem.DenyExec = append(profile.Filesystem.DenyExec, rule)
		}
	}
	return profile, nil
}

// confineNativeCommandWithOnDemand wraps one native bash command in an approved
// on-demand Seatbelt profile when present (replacing any session-wide profile
// so Seatbelt is never nested), or falls back to confineRuntimeCommand.
func (s *Service) confineNativeCommandWithOnDemand(rec SessionRecord, onDemandProfile, bin string, args []string) (string, []string, error) {
	return s.confineNativeCommandWithOnDemandIn(rec, rec.WorktreePath, onDemandProfile, bin, args)
}

func (s *Service) confineNativeCommandWithOnDemandIn(rec SessionRecord, rootDir, onDemandProfile, bin string, args []string) (string, []string, error) {
	// A ticket offered before this session was upgraded to an isolated task
	// cannot replace the profile that protects the current reference roots.
	if !rec.WorktreeWritesOnly && strings.TrimSpace(onDemandProfile) != "" {
		if !sandbox.Available() {
			return "", nil, errors.New(sandbox.UnavailableReason())
		}
		trustedRoot := firstNonEmptyStr(strings.TrimSpace(rootDir), rec.WorktreePath)
		if !sandbox.NewManager("").OnDemandTrustedWithScope(onDemandProfile, trustedRoot, sessionPathScope(rec)) {
			return "", nil, errors.New("on-demand sandbox profile is not trusted for this workspace")
		}
		return sandbox.WrapProfileFile(onDemandProfile, bin, args)
	}
	return s.confineRuntimeCommand(rec, bin, args)
}

func geminiSandboxWritableDirs() []string {
	var dirs []string
	if hoxi := strings.TrimSpace(hoxipaths.Home()); hoxi != "" {
		sandboxDir := filepath.Join(hoxi, "sandbox")
		_ = os.MkdirAll(sandboxDir, 0o700)
		dirs = append(dirs, sandboxDir)
	}
	if gRoot := strings.TrimSpace(geminiHomeDir()); gRoot != "" {
		_ = os.MkdirAll(gRoot, 0o700)
		dirs = append(dirs, gRoot)
		for _, sub := range []string{"tmp", "history"} {
			p := filepath.Join(gRoot, sub)
			_ = os.MkdirAll(p, 0o700)
			dirs = append(dirs, p)
		}
	}
	return dirs
}

// syncOpenCodeCommandSandbox publishes the session's sandbox choice to the
// OpenCode sandbox plugin, which looks policies up by the daemon's own session
// ID rather than Hoxi's conversation ID.
func syncOpenCodeCommandSandbox(rec SessionRecord) error {
	if rec.ExternalID == "" {
		return nil
	}
	manager := sandbox.NewManager("")
	if !rec.CommandSandbox {
		return manager.Remove(rec.ExternalID)
	}
	if !sandbox.Available() {
		return errors.New(sandbox.UnavailableReason())
	}
	if sandbox.BackendName() != "seatbelt" {
		return errors.New("OpenCode command sandbox plugin currently requires macOS Seatbelt")
	}
	_, err := manager.SetWithScope(rec.ExternalID, rec.WorktreePath, true, sandbox.NetworkAllow, sessionPathScope(rec))
	return err
}

// writableGitDir keeps git metadata writable for worktree sessions, whose
// actual git directory lives under the main project instead of the worktree.
func writableGitDir(projectDir string) string {
	dir := filepath.Join(projectDir, ".git")
	if st, err := os.Stat(dir); err == nil && st.IsDir() {
		return dir
	}
	return ""
}
