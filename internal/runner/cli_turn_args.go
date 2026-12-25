package runner

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/agentcli"
)

// shouldPassAgyNoServer reports whether Hoxi should pass `--no-server` to `agy`
// so headless turns run with an embedded server and keep Hoxi's per-turn hook
// environment variables instead of attaching to a shared `agy server` process.
func (s *Service) shouldPassAgyNoServer(binPath string) bool {
	if s == nil {
		return false
	}
	if fn := s.agyNoServerProbe; fn != nil {
		return fn(binPath)
	}
	// Probing `--help` spawns the target executable; only probe when the host
	// opted into Antigravity hook management so synthetic test stubs stay untouched.
	if !s.agyHookAutoInstallEnabled() {
		return false
	}
	return agentcli.AgySupportsNoServerFlag(binPath)
}

// shouldEnableAgySandbox reports whether an Antigravity turn should pass
// `--sandbox` to `agy`. It fails closed (returns true) unless the session is
// an unconfined local build turn running under desktop `trusted` mode with
// `bash=allow` AND Hoxi's own PreToolUse approval gate is installed and active
// for the turn. In that mode Hoxi's PreToolUse hook still enforces the full
// trusted denylist, protected-path guards, and hard floors—matching Native,
// OpenCode, Claude Code, and Gemini CLI—without triggering agy's sandbox
// first-try failure + BypassSandbox retry loop on routine skill scripts or SSH.
func (s *Service) shouldEnableAgySandbox(rec SessionRecord, mode string, hookActive bool) bool {
	if s == nil || !hookActive || isReadOnlyMode(mode) {
		return true
	}
	eff := rec
	if strings.TrimSpace(rec.ID) != "" {
		if resolved, ok := s.effectiveSessionRecord(rec.ID); ok {
			applyEffectiveSessionPolicy(&eff, resolved)
		}
	}
	if eff.CommandSandbox || eff.WorktreeWritesOnly || eff.HasPathScope() || isIsolatedSessionRecord(eff) {
		return true
	}
	policy := s.ApprovalPolicy()
	if policy.Mode != ApprovalModeTrusted || policy.EffectiveRule(permissionCategoryBash) != "allow" {
		return true
	}
	if strings.TrimSpace(s.hookBaseURL()) == "" || !AgyApprovalHookStatus().Current {
		return true
	}
	return false
}

// sessionExtraWorkspaceDirs returns additional writable workspace directories
// authorized for this session beyond rec.WorktreePath (which is already the
// subprocess CWD), so external CLIs with built-in workspace sandboxes (such as
// `agy --add-dir` and fresh `codex exec --add-dir`) grant access to configured
// multi-folder workspaces instead of rejecting them with Operation not permitted.
//
// Security boundaries:
//   - Confined sessions (`CommandSandbox`, `WorktreeWritesOnly`, `HasPathScope`)
//     and `unattended` mode receive no cross-root directories.
//   - Isolated worktree sessions only include explicitly session-granted
//     sibling roots (`workspace-dir:<root>`), never un-granted siblings or any
//     path overlapping the isolated primary checkout (`rec.ProjectDir`).
//   - Subdirectories already contained inside `rec.WorktreePath` are skipped.
func (s *Service) sessionExtraWorkspaceDirs(rec SessionRecord) []string {
	if s == nil {
		return nil
	}
	eff := rec
	if strings.TrimSpace(rec.ID) != "" {
		if resolved, ok := s.effectiveSessionRecord(rec.ID); ok {
			applyEffectiveSessionPolicy(&eff, resolved)
		}
	}
	if eff.CommandSandbox || eff.WorktreeWritesOnly || eff.HasPathScope() {
		return nil
	}
	if s.ApprovalPolicy().Mode == ApprovalModeUnattended {
		return nil
	}
	_, writeRoots, _ := s.sessionWorkspaceRootsWithGrants(eff)
	if len(writeRoots) == 0 {
		return nil
	}

	isolated := isIsolatedSessionRecord(eff)
	realWorktree := ""
	if strings.TrimSpace(eff.WorktreePath) != "" {
		if rw, ok := resolvePathWithSymlinks(eff.WorktreePath, 0); ok {
			realWorktree = rw
		} else {
			realWorktree = filepath.Clean(eff.WorktreePath)
		}
	}
	realProjDir := ""
	if isolated && strings.TrimSpace(eff.ProjectDir) != "" {
		if rp, ok := resolvePathWithSymlinks(eff.ProjectDir, 0); ok {
			realProjDir = rp
		} else {
			realProjDir = filepath.Clean(eff.ProjectDir)
		}
	}

	seen := make(map[string]bool, len(writeRoots))
	if realWorktree != "" {
		seen[normalizeComparePath(realWorktree)] = true
	}
	var out []string
	for _, raw := range writeRoots {
		dir := filepath.Clean(strings.TrimSpace(raw))
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		st, err := os.Stat(dir)
		if err != nil || !st.IsDir() {
			continue
		}
		realDir, ok := resolvePathWithSymlinks(dir, 0)
		if !ok || !isSafeSiblingWorkspaceRoot(realDir) {
			continue
		}
		if realWorktree != "" && pathWithin(realWorktree, realDir) {
			continue
		}
		if isolated && realProjDir != "" && rootsOverlap(realDir, realProjDir) {
			continue
		}
		key := normalizeComparePath(realDir)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, realDir)
	}
	return out
}

func runtimeExtraWorkspaceDirArgs(runtime string, geminiUsesAgy bool, mode, externalID string, codexAllowWrite bool, dirs []string) []string {
	if len(dirs) == 0 {
		return nil
	}
	switch {
	case runtime == string(RuntimeAntigravity) || (runtime == string(RuntimeGeminiCLI) && geminiUsesAgy):
		args := make([]string, 0, len(dirs)*2)
		for _, dir := range dirs {
			args = append(args, "--add-dir", dir)
		}
		return args
	case runtime == string(RuntimeCodex):
		// `codex exec` supports `--add-dir` alongside `-s workspace-write`, while
		// `codex exec resume` does not accept `--add-dir` and read-only mode
		// uses `-s read-only`. Because Codex has no PreToolUse hook, only pass
		// writable sibling directories when edit policy allows writes.
		if strings.TrimSpace(externalID) != "" || isReadOnlyMode(mode) || !codexAllowWrite {
			return nil
		}
		args := make([]string, 0, len(dirs)*2)
		for _, dir := range dirs {
			args = append(args, "--add-dir", dir)
		}
		return args
	default:
		return nil
	}
}

func buildTurnCLIArgs(runtime, mode, providerID, modelID, effort, externalID string, geminiUsesAgy bool, claudeHookArgs []string) []string {
	return buildTurnCLIArgsWithOptions(runtime, mode, providerID, modelID, effort, externalID, geminiUsesAgy, false, true, claudeHookArgs)
}

func buildTurnCLIArgsWithFast(runtime, mode, providerID, modelID, effort, externalID string, geminiUsesAgy, fastMode bool, claudeHookArgs []string) []string {
	return buildTurnCLIArgsWithOptions(runtime, mode, providerID, modelID, effort, externalID, geminiUsesAgy, fastMode, true, claudeHookArgs)
}

func buildTurnCLIArgsWithOptions(runtime, mode, providerID, modelID, effort, externalID string, geminiUsesAgy, fastMode, agySandbox bool, claudeHookArgs []string) []string {
	return buildTurnCLIArgsWithAgyConfig(runtime, mode, providerID, modelID, effort, externalID, geminiUsesAgy, fastMode, AgyCLIOptions{Sandbox: agySandbox}, claudeHookArgs)
}

func buildTurnCLIArgsWithAgyConfig(runtime, mode, providerID, modelID, effort, externalID string, geminiUsesAgy, fastMode bool, agyOpts AgyCLIOptions, claudeHookArgs []string) []string {
	switch runtime {
	case string(RuntimeClaudeCode):
		return append(BuildClaudeArgs(mode, modelID, effort, externalID), claudeHookArgs...)
	case string(RuntimeGeminiCLI):
		if geminiUsesAgy {
			agyModel, agyEffort := ResolveGeminiAgyModelAndEffort(modelID, effort)
			return BuildAgyArgsWithConfig(mode, agyModel, agyEffort, externalID, agyOpts)
		}
		return BuildGeminiArgs(mode, modelID, effort, externalID)
	case string(RuntimeCodeBuddy):
		return BuildCodeBuddyArgs(mode, modelID, effort, externalID)
	case string(RuntimeQoder):
		return BuildQoderArgs(mode, modelID, effort, externalID)
	case string(RuntimeCodex):
		return BuildCodexArgsWithFast(mode, modelID, effort, externalID, fastMode)
	case string(RuntimeOpenCode):
		return BuildOpenCodeCLIArgs(mode, providerID, modelID, effort, externalID)
	default:
		return BuildAgyArgsWithConfig(mode, modelID, effort, externalID, agyOpts)
	}
}

func (s *Service) codexAllowsExtraWorkspaceDirWrites() bool {
	if s == nil {
		return false
	}
	policy := s.ApprovalPolicy()
	return policy.Mode != ApprovalModeManual &&
		policy.Mode != ApprovalModeUnattended &&
		policy.EffectiveRule(permissionCategoryEdit) == "allow"
}

func buildTurnCLIArgsForSession(
	runtime, mode, providerID, modelID, effort, externalID string,
	geminiUsesAgy, fastMode, agySandbox, codexAllowWrite bool,
	claudeHookArgs, extraWorkspaceDirs, mcpArgs []string,
) []string {
	return buildTurnCLIArgsForSessionWithAgyConfig(
		runtime, mode, providerID, modelID, effort, externalID,
		geminiUsesAgy, fastMode, AgyCLIOptions{Sandbox: agySandbox}, codexAllowWrite,
		claudeHookArgs, extraWorkspaceDirs, mcpArgs,
	)
}

func buildTurnCLIArgsForSessionWithAgyConfig(
	runtime, mode, providerID, modelID, effort, externalID string,
	geminiUsesAgy, fastMode bool,
	agyOpts AgyCLIOptions,
	codexAllowWrite bool,
	claudeHookArgs, extraWorkspaceDirs, mcpArgs []string,
) []string {
	base := buildTurnCLIArgsWithAgyConfig(runtime, mode, providerID, modelID, effort, externalID, geminiUsesAgy, fastMode, agyOpts, claudeHookArgs)
	dirArgs := runtimeExtraWorkspaceDirArgs(runtime, geminiUsesAgy, mode, externalID, codexAllowWrite, extraWorkspaceDirs)
	if len(dirArgs) == 0 && len(mcpArgs) == 0 {
		return base
	}
	extra := make([]string, 0, len(dirArgs)+len(mcpArgs))
	extra = append(extra, dirArgs...)
	extra = append(extra, mcpArgs...)
	return mergeRuntimeMCPArgs(runtime, geminiUsesAgy, base, extra)
}
