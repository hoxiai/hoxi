package shellpolicy

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hoxiai/hoxi/internal/sandbox"
)

// HighRiskClassification lists every exemptable high-risk category matched by a
// permission request, plus whether any non-exemptable structural floor matched.
// When NonExemptable is true, no combination of HighRiskExemptions may auto-allow
// the request (execution-controlling configs, Hoxi's own state/policy files,
// doom_loop, computer control, obfuscated evasions, unparseable shell, etc.).
//
// Keep aligned with web/src/policy/high-risk-exemptions.js and
// testdata/high-risk-exemptions.cases.json.
type HighRiskClassification struct {
	Categories    []string
	NonExemptable bool
}

type highRiskAccumulator struct {
	cats          map[string]bool
	nonExemptable bool
	floorReason   string
}

func (a *highRiskAccumulator) floor(reason string) {
	a.nonExemptable = true
	if a.floorReason == "" {
		a.floorReason = reason
	}
}

func (a *highRiskAccumulator) add(cat string) {
	if a.cats == nil {
		a.cats = make(map[string]bool, 4)
	}
	a.cats[cat] = true
}

func (a *highRiskAccumulator) finish() HighRiskClassification {
	var ordered []string
	for _, id := range canonicalHighRiskExemptions {
		if a.cats[id] {
			ordered = append(ordered, id)
		}
	}
	return HighRiskClassification{
		Categories:    ordered,
		NonExemptable: a.nonExemptable,
	}
}

var (
	exDestructiveDeleteCmdRe = regexp.MustCompile(`(?i)(?:^|[\s;&|()<>\x60'"=:/{},$])(?:(?:rm|rmdir|unlink|shred|truncate|srm)(?:\.(?:exe|cmd|bat))?)(?:$|[\s;&|()<>\x60'"\\{},$])`)
	exFindDeleteRe           = regexp.MustCompile(`(?i)\bfind\b[^\n;&|]*\s-delete\b`)
	exFindExecRe             = regexp.MustCompile(`(?i)\bfind\b[^\n;&|]*\s-(?:exec\w*|ok\w*|fprint\w*|fls)\b`)
	exGitDiscardRe           = regexp.MustCompile(`\bgit\b[^\n;&|]*?\b(?:reset\b[^\n;&|]*\s--h(?:a\S*)?(?:[=\s]|$)|checkout\b[^\n;&|]*(?:\s--(?:\s|$)|\s-[a-zA-Z]*f[a-zA-Z]*(?:\s|$)|\s\.(?:[;&|]|\s|/|$))|stash\s+(?:drop|clear)\b|switch\b[^\n;&|]*(?:\s-[a-zA-Z]*f[a-zA-Z]*(?:\s|$)|\s--f(?:o(?:r\S*)?)?(?:[=\s]|$)|\s--di(?:s(?:c\S*)?)?(?:[=\s]|$)))`)
	exGitForcePushRe         = regexp.MustCompile(`\bgit\b[^\n;&|]*?\b(?:branch\b[^\n;&|]*(?:\s--(?:delete|force)(?:[=\s]|$)|\s-[a-zA-Z]*[dDf][a-zA-Z]*(?:\s|$))|worktree\s+(?:remove|prune)\b|push\b[^\n;&|]*(?:\s--f(?:o(?:r\S*)?)?(?:[=\s]|$)|\s--d(?:e(?:l\S*)?)?(?:[=\s]|$)|\s--mi\S*|\s--pru\S*|\s-[a-zA-Z]*[fd][a-zA-Z]*(?:\s|$)|\s\+\S|\s:\S))`)
	exPrivilegeCmdRe         = regexp.MustCompile(`(?i)(?:^|[\s;&|()<>\x60'"=:/{},$])(?:mkfs(?:\.[a-z0-9]+)?|(?:sudo|chmod|chown|dd|diskutil|reboot|shutdown)(?:\.(?:exe|cmd|bat))?)(?:$|[\s;&|()<>\x60'"\\{},$])`)
	exProcessControlCmdRe    = regexp.MustCompile(`(?i)(?:^|[\s;&|()<>\x60'"=:/{},$])killall(?:\.(?:exe|cmd|bat))?(?:$|[\s;&|()<>\x60'"\\{},$])|\bkill\s+(?:(?:(?:-0\s+)*(?:-(?:[1-9a-mo-rt-z][a-z0-9]*|[sn][a-z0-9]+|0[a-z0-9]+|-)\s+|-[sn]\s+(?:[1-9a-z][a-z0-9]*|0[a-z0-9]+)\s+))+[-?\d%]|(?:-[1-9]\d*|[1-9?%]|0(?:\s|$)))|\bpkill\b`)
	exEnvFileCmdRe           = regexp.MustCompile(`(?i)` + envFilePattern)
	exSystemCredentialCmdRe  = regexp.MustCompile(`(?i)` + strings.Join([]string{
		`(?:^|[\s'"=(@<>:,])(?:[^\s;&|]*/)?\.(?:ssh|aws|gnupg|kube|azure|codex)(?:$|[\s;&|)'"/*?:,])`,
		`(?:^|[\s'"=(@<>:,])(?:[^\s;&|]*/)?(?:\.config/(?:gh|gcloud|opencode)|\.local/share/opencode)(?:/|$|[\s;&|)'"*?])`,
		`(?:^|[\s'"=(@<>:,])(?:[^\s;&|]*/)?library/keychains(?:/|$|[\s;&|)'"*?])`,
		`(?:^|[\s'"=(@<>:,])(?:[^\s;&|]*/)?\.(?:netrc|npmrc|pypirc|git-credentials|credentials\.json|claude\.json)(?:$|[\s;&|)'"*?])`,
		`\.claude/\.credentials\.json`,
		`\.docker/config\.json`,
		`(?:^|[\s'"=(<>:,])(?:~|\$HOME|\$\{HOME\})/\.cargo/credentials`,
		keyFilePattern,
	}, "|"))
	exPublishDeployCmdRe = regexp.MustCompile(`(?i)` + strings.Join([]string{
		`\b(?:npm|pnpm|yarn|bun|cargo)\s+(?:-r\s+|--recursive\s+)?publish\b`,
		`\bgh\s+(?:release\s+create|pr\s+merge)\b`,
		`\btwine\s+upload\b`,
		`\bgem\s+push\b`,
		`\bdocker\s+(?:push|system\s+prune|rm|rmi)\b`,
		`\bterraform\s+(?:destroy|apply)\b`,
		`\bkubectl\s+(?:apply|delete)\b`,
		`\bhelm\s+(?:install|upgrade)\b`,
		`(?:\./)?scripts/ai-release\.sh\b`,
	}, "|"))
	exPipeToShellRe = regexp.MustCompile(`(?i)\b(curl|wget)\b[^\n|]*\|\s*(?:(?:sudo|su|doas|nohup|time|exec|command)\s+)*(?:sh|bash|zsh)\b`)

	// Non-exemptable structural floor patterns: execution-controlling writes,
	// .envrc, Hoxi state/policy files, Hoxi control APIs, BASH_ENV injection.
	exNonExemptableShellRe = regexp.MustCompile(`(?i)` + strings.Join([]string{
		`[>|]\s*(?:/etc/|(?:\~|\$HOME|\$\{HOME\})/\.(?:zshrc|zshenv|zprofile|bashrc|bash_profile|profile|ssh\b|gnupg\b|netrc\b|npmrc\b))`,
		`(?:>>?|\b(?:cp|mv|install|ln|rsync|tee)\b[^\n;&|]*|\bsed\b[^\n;&|]*[ \t]-[a-z0-9]*i[^\n;&|]*)[ \t]*(?:[^\s;&|]*/)?\.(?:git/(?:hooks/|config\b)|opencode/|claude/|agents/|hoxi/(?:skills|commands|agents|hooks|memory)/|vscode/settings\.json\b|gemini/(?:settings|config/hooks)\.json\b)`,
		`(?:>>?|\b(?:cp|mv|install|ln|rsync|tee)\b[^\n;&|]*|\bsed\b[^\n;&|]*[ \t]-[a-z0-9]*i[^\n;&|]*)[ \t]*(?:[^\s;&|]*/)?hoxi\.json(?:$|[\s;&|)'"*?])`,
		envrcFilePattern,
		backgroundControlPattern,
		`\.hoxi/(?:models|media-roles|intake|collab(?:-(?:joined|ops))?|schedules|auth|tunnel(?:-dev)?|node-relay(?:-dev)?|cloudflared|pairing|relay-keys|work-apps|dataprofiles|approval-policy|hoxi)\.(?:json|db)`,
		`(?:^|[\s'"=(@<>:,])(?:~|\$HOME|\$\{HOME\})/\.hoxi(?:/[*?]|/?(?:$|[\s;&|)'"]))`,
		`/api/hoxi/(?:tools/run|dataprofiles\b|intake\b|collab\b|ops\b|work/joined-collabs\b|schedules\b|computer/(?:action|grant|pause|stop))\b`,
		`(?:^|[\s;&|(])(?:export\s+|env(?:\s+-\S+)*\s+)?BASH_ENV=`,
	}, "|"))

	exWrappedPrivRe    = regexp.MustCompile(`(?i)\b(?:sudo|su|doas)\b`)
	exWrappedPublishRe = regexp.MustCompile(`(?i)\b(?:gh\s+(?:release\s+create|pr\s+merge)|(?:npm|pnpm|yarn|bun)\s+(?:-r\s+|--recursive\s+)?publish|cargo\s+publish|twine\s+upload|gem\s+push|docker\s+push|terraform\s+(?:apply|destroy)|kubectl\s+(?:apply|delete)|helm\s+(?:install|upgrade)|(?:\./)?scripts/ai-release\.sh)\b`)

	exDestructiveTargetTools        = setOf("rm", "rmdir", "unlink", "shred", "truncate", "srm", "chmod", "chown", "mv", "cp")
	exDynamicTargetDestructiveTools = setOf("rm", "rmdir", "unlink", "shred", "truncate", "srm", "chmod", "chown")
	exSystemRootPrefixes            = []string{
		"/etc/", "/private/etc/", "/root/", "/var/root/", "/private/var/root/",
		"/system/", "/usr/", "/bin/", "/sbin/", "/library/launchagents/", "/library/launchdaemons/", "/library/startupitems/",
	}
	exSystemCredFragments = []string{
		"/.config/opencode/", "/.local/share/opencode/", "/.config/gh/", "/.config/gcloud/",
		"/.codex/", "/.ssh/", "/.aws/", "/.gnupg/", "/.kube/", "/.docker/", "/.azure/",
		"/library/keychains/",
	}
	exSystemCredBasenames = setOf(
		".git-credentials", ".netrc", ".npmrc", ".pypirc", ".curlrc", ".wgetrc",
		"authorized_keys", "id_rsa", "id_ed25519", "id_ecdsa", "id_dsa",
		".credentials.json", ".claude.json", "oauth_creds.json", "jetski-standalone-oauth-token",
	)
	exShellDotfiles = setOf(
		".zshrc", ".zshenv", ".zprofile", ".zlogin",
		".bashrc", ".bash_profile", ".bash_login", ".profile",
		".gitconfig", ".envrc",
	)
	exNonExemptableHoxiFragments = []string{
		"/.hoxi/", "/.config/hoxi/", "/.config/claude/",
		"/library/launchagents/", "/library/launchdaemons/", "/library/startupitems/",
	}
)

// ApprovalDecisionIsolatedWithScope evaluates whether item auto-approves under
// pol and reports whether user HighRiskExemptions were used (plus which
// high-risk categories were exempted, for audit logging).
func ApprovalDecisionIsolatedWithScope(item map[string]interface{}, pol ApprovalPolicy, rules map[string]interface{}, worktree string, isolated bool, scope sandbox.PathScope) (approved bool, viaExemption bool, categories []string) {
	return approvalDecisionIsolatedWithScope(item, pol, rules, worktree, isolated, scope)
}

// ClassifyHighRiskRequest classifies a permission request into exemptable
// high-risk categories and/or non-exemptable structural floors.
func ClassifyHighRiskRequest(item map[string]interface{}, worktree string) HighRiskClassification {
	return classifyHighRiskRequest(item, worktree)
}

func approvalDecisionIsolatedWithScope(item map[string]interface{}, pol ApprovalPolicy, rules map[string]interface{}, worktree string, isolated bool, scope sandbox.PathScope) (bool, bool, []string) {
	// Fast baseline: evaluate without high-risk exemptions first so baseline
	// auto-approvals remain untouched and keep audit source "policy".
	baseline := pol
	baseline.HighRiskExemptions = nil
	if approvalAutoApprovesBaseline(item, baseline, rules, worktree, isolated, scope) {
		return true, false, nil
	}
	exemptSet := pol.ExemptionSet()
	if len(exemptSet) == 0 {
		return false, false, nil
	}
	req := parsePermissionRequest(item)
	if req.isComputerUse() || isMutatingHoxiSchedule(item) {
		return false, false, nil
	}
	cls := classifyHighRiskRequest(item, worktree)
	if cls.NonExemptable || len(cls.Categories) == 0 {
		return false, false, nil
	}
	for _, cat := range cls.Categories {
		if !exemptSet[cat] {
			return false, false, nil
		}
	}
	// In auto mode, non-exempted opacity must still hold (e.g. checking only
	// env_secrets must not skip opacity for an unrelated opaque python script).
	if pol.Mode != ApprovalModeTrusted &&
		isOpaquePermissionRequestWith(item, worktree, scriptTrustFor(pol.Mode)) &&
		!sandboxCoversOpacityWithScope(item, pol.Mode, worktree, scope) &&
		!opacityCoveredByExemptions(item, worktree, cls.Categories, exemptSet) {
		return false, false, nil
	}
	if !approvalAutoApprovesPostRisk(item, pol, rules, worktree) {
		return false, false, nil
	}
	return true, true, cls.Categories
}

func classifyHighRiskRequest(item map[string]interface{}, worktree string) HighRiskClassification {
	var acc highRiskAccumulator
	req := parsePermissionRequest(item)
	perm := req.permission
	meta := req.meta
	worktree = req.resolveWorktree(worktree)

	if req.isComputerUse() || perm == "doom_loop" {
		acc.nonExemptable = true
		return acc.finish()
	}
	if isHoxiTools, action := hoxiToolsAction(item); isHoxiTools {
		if action != "discover" && action != "inspect" {
			acc.nonExemptable = true
		}
		return acc.finish()
	}
	if isMutatingHoxiData(item) || isMutatingHoxiSchedule(item) || hasNonCanonicalClaudeSkillPath(item) {
		acc.nonExemptable = true
		return acc.finish()
	}

	if perm == "external_directory" {
		targets := externalDirectoryTargets(item)
		if len(targets) == 0 {
			acc.nonExemptable = true
			return acc.finish()
		}
		for _, target := range targets {
			if !isSensitiveExternalPath(target) || isOwnSessionRecordRead(item, target) ||
				isClaudeSkillReadRequest(item, target) || isAttributionPreferenceReadRequest(item, target) {
				continue
			}
			classifySecretReadPath(&acc, target)
		}
		return acc.finish()
	}

	if readPermissions[perm] {
		if perm != "read" {
			return acc.finish()
		}
		for _, p := range readTargets(item) {
			if isSecretFilePath(p) && !isOwnSessionRecordRead(item, p) && !isAttributionPreferenceReadRequest(item, p) {
				classifySecretReadPath(&acc, p)
			}
		}
		return acc.finish()
	}

	isBash := permissionCategory(item) == permissionCategoryBash || req.hasCommandField
	if editPermissions[perm] || (perm == "tool" && !isBash) {
		tool := strings.ToLower(strings.TrimSpace(firstString(meta["tool"], req.firstPattern)))
		if tool == "unsandboxed" {
			acc.add(HighRiskExemptionDynamicExec)
			return acc.finish()
		}
		readOnlyTool := perm == "tool" && !editToolNames[tool] && (readToolNames[tool] || isReadOnlyTaskStatusItem(item))
		if !readOnlyTool {
			// Edits/writes to secret/protected paths and unknown destructive
			// tools are never exempted by the high-risk checklist.
			if isDestructivePermissionRequest(item) {
				acc.nonExemptable = true
			}
			return acc.finish()
		}
		args := parseToolArgs(meta["args"])
		if HasRiskySearchSelector(tool, args) {
			acc.nonExemptable = true
			return acc.finish()
		}
		var paths []string
		for _, key := range []string{"filepath", "filePath", "path", "target"} {
			paths = append(paths, stringList(meta[key])...)
		}
		paths = append(paths, metadataFilePaths(meta)...)
		paths = append(paths, toolArgPathsForTool(permissionToolNameForArgs(item), meta["args"])...)
		for _, p := range paths {
			if t := strings.TrimSpace(p); strings.HasPrefix(t, "~") && t != "~" && !strings.HasPrefix(t, "~/") && !strings.HasPrefix(t, "~\\") {
				acc.nonExemptable = true
				return acc.finish()
			}
		}
		if len(paths) == 0 {
			if req.destructive || req.externalDir {
				acc.nonExemptable = true
			}
			return acc.finish()
		}
		matchedAny := false
		for _, p := range paths {
			if isOwnSessionRecordRead(item, p) || isAttributionPreferenceReadRequest(item, p) || isClaudeSkillReadRequest(item, p) {
				continue
			}
			if isSecretFilePath(p) || isSensitiveExternalReadPath(p) {
				matchedAny = true
				classifySecretReadPath(&acc, p)
			}
		}
		if !matchedAny && (req.destructive || (req.externalDir && !externalDirectoryTargetsAreRoutine(item))) {
			acc.nonExemptable = true
		}
		return acc.finish()
	}

	if isBash {
		if req.destructive {
			acc.nonExemptable = true
			return acc.finish()
		}
		if req.externalDir && !externalDirectoryTargetsAreRoutine(item) {
			acc.nonExemptable = true
			return acc.finish()
		}
		classifyBashHighRiskItem(&acc, item, worktree)
		// Fail closed: if either baseline high-risk check fired but nothing was
		// classified, never allow exemptions to bypass an unknown trigger.
		if !acc.nonExemptable && len(acc.cats) == 0 && (isDestructivePermissionRequest(item) || isTrustedExplicitHighRisk(item, worktree)) {
			acc.nonExemptable = true
		}
		return acc.finish()
	}

	if isDestructivePermissionRequest(item) {
		acc.nonExemptable = true
	}
	return acc.finish()
}

func classifySecretReadPath(acc *highRiskAccumulator, rawPath string) {
	classifySecretReadPathLexical(acc, rawPath)
	cleaned := filepath.Clean(strings.TrimSpace(rawPath))
	if filepath.IsAbs(cleaned) {
		if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && resolved != "" && resolved != cleaned {
			classifySecretReadPathLexical(acc, resolved)
		} else if resolved, ok := resolvePathWithSymlinks(cleaned, 0); ok && resolved != "" && resolved != cleaned {
			classifySecretReadPathLexical(acc, resolved)
		}
	}
}

func classifySecretReadPathLexical(acc *highRiskAccumulator, rawPath string) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		acc.nonExemptable = true
		return
	}
	cand := strings.TrimRight(strings.TrimRight(trimmed, "*"), "/")
	if cand == "" {
		cand = trimmed
	}
	rawSlash := strings.TrimRight(strings.ToLower(filepath.ToSlash(cand)), "/")
	slash := strings.TrimRight(stripWorktreePrefix(rawSlash), "/")
	if slash == "" {
		acc.nonExemptable = true
		return
	}
	slashDir := slash + "/"
	normDir := "/" + strings.TrimLeft(slashDir, "/")
	base := slash[strings.LastIndex(slash, "/")+1:]

	if isAttributionPreferenceTarget(rawPath) || exShellDotfiles[base] {
		acc.nonExemptable = true
		return
	}
	if slash == "hoxi.json" || strings.HasSuffix(slash, "/hoxi.json") ||
		slash == ".vscode/settings.json" || strings.HasSuffix(slash, "/.vscode/settings.json") ||
		slash == ".gemini/settings.json" || strings.HasSuffix(slash, "/.gemini/settings.json") ||
		slash == ".gemini/config/hooks.json" || strings.HasSuffix(slash, "/.gemini/config/hooks.json") {
		acc.nonExemptable = true
		return
	}
	for _, prefix := range sensitiveExternalPrefixes {
		if strings.HasPrefix(slashDir, prefix) {
			acc.nonExemptable = true
			return
		}
	}
	if sensitiveWindowsSystemPathRe.MatchString(slashDir) || strings.Contains(slashDir, sensitiveWindowsStartupFragment) {
		acc.nonExemptable = true
		return
	}
	for _, frag := range exNonExemptableHoxiFragments {
		if strings.Contains(normDir, frag) && !isRoutineHoxiSubpath(slash) &&
			!(frag == "/.hoxi/" && (isProjectHoxiScratchPath(rawPath) || isProjectHoxiBareDir(rawPath) || isProjectHoxiScratchReadPath(rawPath) || isProjectHoxiMemorySessionReadPath(rawPath))) {
			acc.nonExemptable = true
			return
		}
	}
	// .claude/.credentials.json is a credential file; other .claude/ files
	// (settings, hooks) stay non-exemptable except verified read-only project docs/skills.
	if strings.Contains(normDir, "/.claude/") && base != ".credentials.json" && !isClaudeSkillReadPath(rawPath, false) && !isProjectClaudeConfigReadPath(rawPath) {
		acc.nonExemptable = true
		return
	}
	if strings.Contains(normDir, "/.git/") || base == ".git" {
		acc.nonExemptable = true
		return
	}

	matched := false
	if sensitiveEnvBasenameRe.MatchString(base) {
		acc.add(HighRiskExemptionEnvSecrets)
		matched = true
	}
	if exSystemCredBasenames[base] || sensitiveKeyBasenameRe.MatchString(base) || strings.HasSuffix(slash, "/.cargo/credentials") {
		acc.add(HighRiskExemptionSystemCredentials)
		matched = true
	}
	for _, frag := range exSystemCredFragments {
		if strings.Contains(normDir, frag) {
			acc.add(HighRiskExemptionSystemCredentials)
			matched = true
			break
		}
	}
	if !matched {
		acc.nonExemptable = true
	}
}

func classifyBashHighRiskItem(acc *highRiskAccumulator, item map[string]interface{}, worktree string) {
	candidates := trustedBashCandidates(item)
	if len(candidates) == 0 {
		acc.nonExemptable = true
		return
	}
	for _, cmd := range candidates {
		classifyBashHighRiskCommand(acc, cmd, worktree)
	}
	for _, cmd := range opacityCandidates(item) {
		classifyTrustedDynamicRisk(acc, cmd, 0)
	}
}

func classifyBashHighRiskCommand(acc *highRiskAccumulator, cmd, worktree string) {
	raw := strings.TrimSpace(unwrapSandboxCommand(cmd))
	if raw == "" {
		acc.nonExemptable = true
		return
	}
	if optsOutOfOnDemandSandbox(raw) {
		acc.add(HighRiskExemptionDynamicExec)
	}
	rawForBashEnv := raw
	if strings.Contains(rawForBashEnv, "<<") {
		if stripped, ok := stripSafeInterpreterHeredocs(rawForBashEnv); ok {
			rawForBashEnv = stripped
		}
	}
	if trustedBashEnvRe.MatchString(maskCommandDataArguments(rawForBashEnv)) {
		acc.nonExemptable = true
	}

	forms := destructiveScanForms(cmd)
	for _, form := range forms {
		classifyBashFormText(acc, form, worktree)
		if deob := deobfuscator.Replace(form); deob != form {
			classifyBashDeobForm(acc, deob, worktree)
		}
	}
	shellForms := shellSyntaxScanForms(cmd)
	seenShell := make(map[string]bool, len(shellForms))
	for _, shellForm := range shellForms {
		seenShell[shellForm] = true
		if hasBraceObfuscatedRisk(shellForm) {
			acc.nonExemptable = true
		}
		classifyBashSegments(acc, shellForm, worktree, 0, true)
	}
	for _, form := range forms {
		if !seenShell[form] {
			classifyBashSegments(acc, form, worktree, 0, false)
		}
	}
}

func classifyBashForm(acc *highRiskAccumulator, form, worktree string) {
	classifyBashFormText(acc, form, worktree)
	if hasBraceObfuscatedRisk(form) {
		acc.nonExemptable = true
	}
	classifyBashSegments(acc, form, worktree, 0, true)
}

func applyExecFlagRisk(acc *highRiskAccumulator, form, worktree string) {
	ef := classifyExecFlagOrEnvRisk(form)
	if ef.nonExemptable {
		acc.nonExemptable = true
	}
	if ef.dynamicExec {
		acc.add(HighRiskExemptionDynamicExec)
	}
	if ef.deleteFlag {
		acc.add(HighRiskExemptionDestructiveDelete)
		for _, tok := range ef.deleteTargets {
			if isRootOrHomeDestructiveTarget(tok) || isNonExemptableDestructiveTarget(tok, worktree, false) {
				acc.nonExemptable = true
				break
			}
		}
	}
}

func classifyBashFormText(acc *highRiskAccumulator, form, worktree string) {
	applyExecFlagRisk(acc, form, worktree)
	if hasProtectedGitOutput(form) || hasProtectedHoxiShellWrite(form) || hasUnsafeClaudeSkillShellAccess(form) ||
		hasMutatingHoxiScheduleCommand(form) || exNonExemptableShellRe.MatchString(form) {
		acc.floor("protected_control")
	}
	if exDestructiveDeleteCmdRe.MatchString(form) || exFindDeleteRe.MatchString(form) ||
		exGitDiscardRe.MatchString(form) || hasDestructiveGitCleanOrRestore(form) {
		acc.add(HighRiskExemptionDestructiveDelete)
	}
	if exGitForcePushRe.MatchString(form) {
		acc.add(HighRiskExemptionGitForcePush)
	}
	if exPrivilegeCmdRe.MatchString(form) || unattendedSudoRe.MatchString(form) {
		acc.add(HighRiskExemptionPrivilegeSystem)
	}
	if exProcessControlCmdRe.MatchString(form) {
		acc.add(HighRiskExemptionProcessControl)
	}
	if exEnvFileCmdRe.MatchString(form) || hasTrustedDotEnvGlob(form) || referencesCredentialEnvVar(form) {
		acc.add(HighRiskExemptionEnvSecrets)
	}
	if exSystemCredentialCmdRe.MatchString(form) || trustedXDGSecretRe.MatchString(form) || trustedBrowserSecretRe.MatchString(form) {
		acc.add(HighRiskExemptionSystemCredentials)
	}
	if unattendedEgressRe.MatchString(form) {
		acc.add(HighRiskExemptionCredentialEgress)
	}
	if exPublishDeployCmdRe.MatchString(form) || trustedPublishRe.MatchString(form) {
		acc.add(HighRiskExemptionPublishDeploy)
	}
	if exPipeToShellRe.MatchString(form) || exFindExecRe.MatchString(form) ||
		(trustedDownloaderRe.MatchString(form) && runsScriptNamedElsewhere(form)) {
		acc.add(HighRiskExemptionDynamicExec)
	}
	if trustedWrappedHighRiskRe.MatchString(form) {
		if exWrappedPrivRe.MatchString(form) {
			acc.add(HighRiskExemptionPrivilegeSystem)
		}
		if exWrappedPublishRe.MatchString(form) {
			acc.add(HighRiskExemptionPublishDeploy)
		}
	}
}

func classifyBashDeobForm(acc *highRiskAccumulator, deob, worktree string) {
	applyExecFlagRisk(acc, deob, worktree)
	if hasProtectedGitOutput(deob) || hasProtectedHoxiShellWrite(deob) || hasUnsafeClaudeSkillShellAccess(deob) ||
		hasMutatingHoxiScheduleCommand(deob) || exNonExemptableShellRe.MatchString(deob) {
		acc.nonExemptable = true
	}
	if exDestructiveDeleteCmdRe.MatchString(deob) || exFindDeleteRe.MatchString(deob) ||
		exGitDiscardRe.MatchString(deob) || hasDestructiveGitCleanOrRestore(deob) {
		acc.add(HighRiskExemptionDestructiveDelete)
	}
	if exGitForcePushRe.MatchString(deob) {
		acc.add(HighRiskExemptionGitForcePush)
	}
	if exPrivilegeCmdRe.MatchString(deob) || unattendedSudoRe.MatchString(deob) {
		acc.add(HighRiskExemptionPrivilegeSystem)
	}
	if exProcessControlCmdRe.MatchString(deob) {
		acc.add(HighRiskExemptionProcessControl)
	}
	if exEnvFileCmdRe.MatchString(deob) || hasTrustedDotEnvGlob(deob) {
		acc.add(HighRiskExemptionEnvSecrets)
	}
	if exSystemCredentialCmdRe.MatchString(deob) || trustedXDGSecretRe.MatchString(deob) || trustedBrowserSecretRe.MatchString(deob) {
		acc.add(HighRiskExemptionSystemCredentials)
	}
	if unattendedEgressRe.MatchString(deob) {
		acc.add(HighRiskExemptionCredentialEgress)
	}
	if exPublishDeployCmdRe.MatchString(deob) || trustedPublishRe.MatchString(deob) {
		acc.add(HighRiskExemptionPublishDeploy)
	}
	if exPipeToShellRe.MatchString(deob) || exFindExecRe.MatchString(deob) {
		acc.add(HighRiskExemptionDynamicExec)
	}
}

func classifyBashSegments(acc *highRiskAccumulator, command, worktree string, depth int, checkSyntax bool) {
	if depth > 4 {
		return
	}
	joined := joinLineContinuations(command)
	if spans, ok := findSubshellSpans(joined); ok && len(spans) > 0 {
		var realSpans [][2]int
		for _, sp := range spans {
			if isSubshellBoundary(joined, sp[0]) {
				realSpans = append(realSpans, sp)
			}
		}
		if len(realSpans) > 0 {
			for _, sp := range realSpans {
				classifyBashSegments(acc, joined[sp[0]+1:sp[1]], worktree, depth+1, checkSyntax)
			}
			var b strings.Builder
			prev := 0
			for _, sp := range realSpans {
				b.WriteString(joined[prev:sp[0]])
				b.WriteByte(':')
				prev = sp[1] + 1
			}
			b.WriteString(joined[prev:])
			joined = b.String()
		}
	}
	cwd := worktree
	segments := splitTrustedCommandSegments(joined)
	for _, seg := range segments {
		words := stripShellKeywords(shellWords(seg))
		for len(words) > 0 && envVarAssignmentWordRe.MatchString(words[0]) {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		words, _, ok := unwrapCommandPrefixes(words)
		if !ok || len(words) == 0 {
			continue
		}
		if checkSyntax && isGlobCommandWord(words[0]) {
			acc.nonExemptable = true
			continue
		}
		base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(strings.ReplaceAll(words[0], "\\", ""))))
		switch cat := unattendedArgvCategory(words); cat {
		case unattendedCategoryPriv:
			acc.add(HighRiskExemptionPrivilegeSystem)
		case unattendedCategoryEgress:
			acc.add(HighRiskExemptionCredentialEgress)
		case unattendedCategoryPublish:
			if base != "git" {
				acc.add(HighRiskExemptionPublishDeploy)
			}
		case unattendedCategorySecret:
			acc.add(HighRiskExemptionSystemCredentials)
		}
		// Unwrap sudo/doas so inner destructive/glob/protected commands (e.g.
		// `sudo rm -rf /`, `sudo rm -rf .git`, `sudo /bin/r*`) hit all floors.
		if base == "sudo" || base == "doas" {
			words = unwrapPrivilegePrefix(words)
			if len(words) == 0 {
				continue
			}
			if checkSyntax && isGlobCommandWord(words[0]) {
				acc.nonExemptable = true
				continue
			}
			base = strings.ToLower(filepath.Base(normalizeAbsoluteTool(strings.ReplaceAll(words[0], "\\", ""))))
		}
		if exDestructiveTargetTools[base] {
			checkDestructiveTargetFloor(acc, base, words[1:], cwd)
		}
		switch base {
		case "cd":
			nextCWD, dangerous := checkTrustedCD(words[1:], cwd)
			if dangerous {
				classifyCDTarget(acc, words[1:], cwd)
			}
			cwd = nextCWD
		case "pushd", "popd":
			cwd = ""
		case "sh", "bash", "zsh", "dash":
			if isTrustedDangerousShellScript(words[1:]) {
				acc.nonExemptable = true
			}
			if inner := extractShellCScriptArg(words[1:]); inner != "" {
				classifyBashSegments(acc, inner, cwd, depth+1, true)
			}
		case "su":
			if inner := extractSuCScriptArg(words[1:]); inner != "" {
				classifyBashSegments(acc, inner, cwd, depth+1, true)
			}
		case "eval":
			if len(words) > 1 {
				classifyBashSegments(acc, strings.Join(words[1:], " "), cwd, depth+1, true)
			}
		case "ssh", "scp":
			if hasTrustedUnsafeSSHExecOpt(words[1:]) {
				acc.add(HighRiskExemptionDynamicExec)
			}
		}
	}
}

func checkDestructiveTargetFloor(acc *highRiskAccumulator, base string, args []string, cwd string) {
	allowScratchConst := base == "cp" || base == "mv"
	for _, raw := range args {
		tok := strings.TrimSpace(raw)
		if tok == "" || strings.HasPrefix(tok, "-") {
			continue
		}
		if exDynamicTargetDestructiveTools[base] && (strings.Contains(tok, "$(") || strings.Contains(tok, "`") || strings.Contains(tok, cmdSubstVar)) {
			acc.add(HighRiskExemptionDynamicExec)
		}
		if isRootOrHomeDestructiveTarget(tok) || isNonExemptableDestructiveTarget(tok, cwd, allowScratchConst) {
			acc.nonExemptable = true
			return
		}
	}
}

func isRootOrHomeDestructiveTarget(tok string) bool {
	raw := filepath.ToSlash(strings.TrimSpace(tok))
	cleaned := strings.TrimRight(raw, "/")
	if cleaned == "" || cleaned == "/*" || cleaned == "~" || cleaned == "~/*" ||
		cleaned == "$HOME" || cleaned == "${HOME}" || cleaned == "$HOME/*" || cleaned == "${HOME}/*" {
		return true
	}
	if isWindowsDriveRoot(cleaned) {
		return true
	}
	if !strings.ContainsAny(raw, "$`*") && strings.HasPrefix(raw, "/") {
		norm := filepath.ToSlash(filepath.Clean(raw))
		if norm == "/" || isWindowsDriveRoot(norm) {
			return true
		}
	}
	return false
}

func isNonExemptableDestructiveTarget(tok, cwd string, allowScratchConst bool) bool {
	check := func(p string) bool {
		raw := strings.TrimSpace(p)
		if raw == "" {
			return false
		}
		if !strings.ContainsAny(raw, "$`*") {
			raw = filepath.Clean(raw)
		}
		slash := strings.TrimRight(strings.ToLower(filepath.ToSlash(raw)), "/")
		if slash == "" {
			return false
		}
		stripped := strings.TrimRight(stripWorktreePrefix(slash), "/")
		slashDir := stripped + "/"
		normDir := "/" + strings.TrimLeft(slashDir, "/")
		base := stripped[strings.LastIndex(stripped, "/")+1:]
		if allowScratchConst && isProjectHoxiScratchConstPath(raw) {
			return false
		}
		if isProtectedRelPath(raw) || exShellDotfiles[base] {
			return true
		}
		for _, prefix := range exSystemRootPrefixes {
			if strings.HasPrefix(slashDir, prefix) {
				return true
			}
		}
		if sensitiveWindowsSystemPathRe.MatchString(slashDir) || strings.Contains(slashDir, sensitiveWindowsStartupFragment) {
			return true
		}
		for _, frag := range exNonExemptableHoxiFragments {
			if strings.Contains(normDir, frag) && !isRoutineHoxiSubpath(stripped) &&
				!(frag == "/.hoxi/" && (isProjectHoxiScratchPath(raw) || (allowScratchConst && isProjectHoxiScratchConstPath(raw)))) {
				return true
			}
		}
		return false
	}
	if check(tok) {
		return true
	}
	if cwd != "" && !filepath.IsAbs(tok) && !strings.HasPrefix(tok, "~") && !strings.ContainsAny(tok, "$`") {
		if check(filepath.Join(cwd, tok)) {
			return true
		}
	}
	return false
}

func classifyCDTarget(acc *highRiskAccumulator, args []string, cwd string) {
	target := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 < len(args) {
				target = args[i+1]
			}
			break
		}
		if a == "-L" || a == "-P" || a == "-e" || a == "-@" {
			continue
		}
		target = a
		break
	}
	if target == "" {
		acc.nonExemptable = true
		return
	}
	classifySecretReadPathLexical(acc, target)
	if cwd != "" && !filepath.IsAbs(target) && !strings.HasPrefix(target, "~") && !strings.ContainsAny(target, "$`") {
		classifySecretReadPathLexical(acc, filepath.Join(cwd, target))
	}
}
