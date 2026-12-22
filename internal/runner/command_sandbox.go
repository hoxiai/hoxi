package runner

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/sandbox"
	"github.com/hoxiai/hoxi/internal/subproc"
)

var errIsolatedTaskNeedsCommandSandbox = errors.New("subprocesses in this intake task require a supported command sandbox; use Hoxi Native file tools if one is unavailable")

// SessionLSPSpec describes a live session's validated workspace roots and
// confinement boundaries for launching a session-confined language server.
type SessionLSPSpec struct {
	SessionID          string
	WorktreePath       string
	ProjectDir         string
	AllowedRoots       []string
	ExtraReadOnlyRoots []string
	DenyExecRoots      []string
	ExtraPathDirs      []string
	WorktreeWritesOnly bool
}

// SessionLSPSpec resolves the effective confinement scope for sessionID.
// Returns false when the session does not exist or its bundle fails validation.
func (s *Service) SessionLSPSpec(sessionID string) (SessionLSPSpec, bool) {
	sid := strings.TrimSpace(sessionID)
	if s == nil || sid == "" {
		return SessionLSPSpec{}, false
	}
	rec, ok := s.effectiveSessionRecord(sid)
	if !ok || strings.TrimSpace(rec.WorktreePath) == "" {
		return SessionLSPSpec{}, false
	}
	bundle, err := s.commandBundle(rec)
	if err != nil {
		return SessionLSPSpec{}, false
	}
	readRoots, _, _ := s.sessionWorkspaceRootsWithGrants(rec)
	allowedRoots := make([]string, 0, len(readRoots)+1)
	seenAllowed := make(map[string]bool, len(readRoots)+1)
	addAllowed := func(dir string) {
		trimmed := strings.TrimSpace(dir)
		if trimmed == "" {
			return
		}
		clean := filepath.Clean(trimmed)
		if !seenAllowed[clean] {
			seenAllowed[clean] = true
			allowedRoots = append(allowedRoots, clean)
		}
	}
	addAllowed(rec.WorktreePath)
	for _, r := range readRoots {
		addAllowed(r)
	}

	var extraRO []string
	seenRO := make(map[string]bool)
	addRO := func(dir string) {
		trimmed := strings.TrimSpace(dir)
		if trimmed == "" {
			return
		}
		clean := filepath.Clean(trimmed)
		if !seenRO[clean] {
			seenRO[clean] = true
			extraRO = append(extraRO, clean)
		}
	}
	if strings.TrimSpace(rec.ProjectDir) != "" {
		addRO(rec.ProjectDir)
	}
	for _, r := range allowedRoots {
		addRO(r)
	}
	for _, r := range bundle.ReadOnlyExecRoots {
		addRO(r)
	}

	var denyExec []string
	seenExec := make(map[string]bool)
	addDenyExec := func(dir string) {
		trimmed := strings.TrimSpace(dir)
		if trimmed == "" {
			return
		}
		clean := filepath.Clean(trimmed)
		if !seenExec[clean] {
			seenExec[clean] = true
			denyExec = append(denyExec, clean)
		}
	}
	if scope := sessionPathScope(rec); len(scope.ReadOnlyPaths) > 0 {
		for _, base := range []string{rec.WorktreePath, rec.ProjectDir} {
			if strings.TrimSpace(base) == "" {
				continue
			}
			for _, rel := range scope.ReadOnlyPaths {
				addDenyExec(filepath.Join(base, filepath.FromSlash(rel)))
			}
		}
	}
	if rec.WorktreeWritesOnly {
		for _, root := range s.configuredIsolatedSiblingRoots(rec) {
			addDenyExec(root)
		}
	}

	return SessionLSPSpec{
		SessionID:          rec.ID,
		WorktreePath:       filepath.Clean(rec.WorktreePath),
		ProjectDir:         strings.TrimSpace(rec.ProjectDir),
		AllowedRoots:       allowedRoots,
		ExtraReadOnlyRoots: extraRO,
		DenyExecRoots:      denyExec,
		ExtraPathDirs:      append([]string(nil), bundle.ExtraPathDirs...),
		WorktreeWritesOnly: rec.WorktreeWritesOnly,
	}, true
}

// confineRuntimeCommand wraps a runtime subprocess in the OS sandbox.
// The runtime itself still needs outbound network access for model calls, so
// only the filesystem boundary is enforced here.
func (s *Service) confineRuntimeCommand(rec SessionRecord, bin string, args []string) (string, []string, error) {
	return s.confineNativeCommandWithOnDemand(rec, "", bin, args)
}

// The environment and sandbox of a single process must use the same resolver
// snapshot. A CLI retry also reuses the original prompt, hooks and MCP config:
// never silently combine them with a different bundle.
func (s *Service) prepareCLICommand(rec SessionRecord, bin string, args, baseEnv []string, retry *SessionBundleSpec) (*exec.Cmd, SessionBundleSpec, error) {
	b, err := s.commandBundle(rec)
	if err != nil {
		return nil, SessionBundleSpec{}, err
	}
	if retry != nil && (!slices.Equal(b.ReadOnlyExecRoots, retry.ReadOnlyExecRoots) ||
		!slices.Equal(b.ExtraPathDirs, retry.ExtraPathDirs) || !slices.Equal(b.ExtraSkillDirs, retry.ExtraSkillDirs) ||
		!maps.Equal(b.ExtraEnv, retry.ExtraEnv)) {
		return nil, SessionBundleSpec{}, errors.New("session bundle changed before retry")
	}
	env := baseEnv
	if !b.IsEmpty() {
		env = b.ApplyEnv(env)
	}
	bin, args = unwrapTurnCommand(bin, args, env)
	bin, args, err = s.wrapRuntimeCommand(rec, bin, args, b.ReadOnlyExecRoots, env)
	if err != nil {
		return nil, SessionBundleSpec{}, err
	}
	cmd := subproc.Command(bin, args...)
	cmd.Dir, cmd.Env = rec.WorktreePath, env
	return cmd, b, nil
}

func (s *Service) wrapRuntimeCommand(rec SessionRecord, bin string, args, roots, env []string) (string, []string, error) {
	if rec.WorktreeWritesOnly && (!rec.CommandSandbox || !sandbox.CanApply()) {
		return "", nil, errIsolatedTaskNeedsCommandSandbox
	}
	if !rec.CommandSandbox {
		return bin, args, nil
	}
	if !sandbox.Available() {
		return "", nil, errors.New(sandbox.UnavailableReason())
	}
	profile, err := s.commandProfileWithRoots(rec, roots)
	if err != nil {
		return "", nil, err
	}
	if runtime.GOOS == "linux" && rec.Runtime == string(RuntimeGeminiCLI) {
		if err := s.bindGeminiTurnState(&profile, rec.ID, env); err != nil {
			return "", nil, err
		}
	}
	return sandbox.WrapExec(profile, bin, args)
}

func (s *Service) runtimeCommandProfile(rec SessionRecord) (sandbox.Profile, error) {
	bundle, err := s.commandBundle(rec)
	if err != nil {
		return sandbox.Profile{}, err
	}
	return s.commandProfileWithRoots(rec, bundle.ReadOnlyExecRoots)
}

func (s *Service) commandProfileWithRoots(rec SessionRecord, roots []string) (sandbox.Profile, error) {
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
	if len(roots) > 0 {
		profile, err = sandbox.WithReadOnlyExecRoots(profile, roots...)
		if err != nil {
			return sandbox.Profile{}, err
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
// so Seatbelt is never nested), or applies the session profile.
func (s *Service) confineNativeCommandWithOnDemand(rec SessionRecord, onDemandProfile, bin string, args []string) (string, []string, error) {
	bundle, err := s.commandBundle(rec)
	if err != nil {
		return "", nil, err
	}
	return s.wrapNativeCommand(rec, onDemandProfile, bin, args, bundle.ReadOnlyExecRoots)
}

func (s *Service) prepareNativeCommand(rec SessionRecord, onDemandProfile, bin string, args []string) (*exec.Cmd, error) {
	bundle, err := s.commandBundle(rec)
	if err != nil {
		return nil, err
	}
	bin, args, err = s.wrapNativeCommand(rec, onDemandProfile, bin, args, bundle.ReadOnlyExecRoots)
	if err != nil {
		return nil, err
	}
	cmd := subproc.Command(bin, args...)
	cmd.Env = nativeSubprocessEnv(rec)
	if !bundle.IsEmpty() {
		cmd.Env = bundle.ApplyEnv(cmd.Env)
	}
	return cmd, nil
}

func (s *Service) wrapNativeCommand(rec SessionRecord, onDemandProfile, bin string, args, roots []string) (string, []string, error) {
	// A ticket offered before this session was upgraded to an isolated task
	// cannot replace the profile that protects the current reference roots.
	if !rec.WorktreeWritesOnly && strings.TrimSpace(onDemandProfile) != "" {
		if !sandbox.Available() {
			return "", nil, errors.New(sandbox.UnavailableReason())
		}
		if !sandbox.NewManager("").OnDemandTrustedWithScope(onDemandProfile, rec.WorktreePath, sessionPathScope(rec)) {
			return "", nil, errors.New("on-demand sandbox profile is not trusted for this workspace")
		}
		// The ticket already denies writes to Hoxi home. It cannot be amended
		// to cover an arbitrary extra root under a writable workspace or cache.
		if len(roots) != 0 {
			home := resolveExistingAncestors(hoxipaths.Home())
			for _, root := range roots {
				if !isBundleStrictSubpath(home, root) {
					return "", nil, errors.New("on-demand sandbox does not cover this execution root")
				}
			}
		}
		return sandbox.WrapProfileFile(onDemandProfile, bin, args)
	}
	return s.wrapRuntimeCommand(rec, bin, args, roots, nil)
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
