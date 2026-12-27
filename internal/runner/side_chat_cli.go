package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/agyhook"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/llm"
	"github.com/hoxiai/hoxi/internal/sandbox"
	"github.com/hoxiai/hoxi/internal/subproc"
)

const (
	sideChatToolDeniedReason   = "Side chat is strictly read-only and has no tools; answer directly from the provided session snapshot."
	maxSideChatCLIStdoutBytes  = 8 << 20
	maxSideChatCLIStderrBytes  = 64 << 10
	sideChatQoderDisallowedAll = "Edit,Write,MultiEdit,Bash,WebFetch,WebSearch,Read,Glob,Grep"
)

type sideChatBinaryResolver func(cliRuntime, modelID string) (binPath string, geminiUsesAgy bool, missingMsg string)

func isDedicatedLocalCLIRuntime(rt string) bool {
	switch strings.TrimSpace(rt) {
	case string(RuntimeAntigravity),
		string(RuntimeClaudeCode),
		string(RuntimeGeminiCLI),
		string(RuntimeCodeBuddy),
		string(RuntimeQoder),
		string(RuntimeCodex):
		return true
	default:
		return false
	}
}

func defaultResolveSideChatCLIBinary(cliRuntime, modelID string) (string, bool, string) {
	switch strings.TrimSpace(cliRuntime) {
	case string(RuntimeAntigravity):
		return ResolveAgyBinary(), false, "Antigravity CLI (agy) binary not found in ~/.gemini/bin/agy or PATH"
	case string(RuntimeClaudeCode):
		return ResolveClaudeBinary(), false, "Claude Code CLI (claude) binary not found in ~/.local/bin/claude or PATH"
	case string(RuntimeGeminiCLI):
		bin, usesAgy := ResolveGeminiTurnBinary(modelID)
		return bin, usesAgy, "Gemini CLI (gemini / agy) binary not found in ~/.gemini/bin or PATH"
	case string(RuntimeCodeBuddy):
		return agentcli.ResolveCodeBuddyBinary(), false, "CodeBuddy CLI (codebuddy) binary not found in PATH"
	case string(RuntimeQoder):
		bin, _ := agentcli.ResolveQoderBinaryForModel(modelID)
		return bin, false, "Qoder CLI (qodercli / qoderclicn) binary not found in PATH"
	case string(RuntimeCodex):
		return agentcli.ResolveCodexBinary(), false, "Codex CLI (codex) binary not found in PATH"
	case string(RuntimeOpenCode):
		return agentcli.ResolveOpenCodeBinary(), false, "OpenCode CLI (opencode) binary not found in ~/.hoxi/bin/opencode or PATH"
	default:
		return "", false, fmt.Sprintf("unsupported local CLI runtime for side chat: %s", cliRuntime)
	}
}

func (s *Service) resolveSideChatCLIBinary(cliRuntime, modelID string) (string, bool, string) {
	s.mu.Lock()
	resolver := s.sideChatBinResolver
	s.mu.Unlock()
	if resolver != nil {
		return resolver(cliRuntime, modelID)
	}
	return defaultResolveSideChatCLIBinary(cliRuntime, modelID)
}

func sideChatAgyEffort(modelID string) string {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	for _, suf := range []string{"-xhigh", "-medium", "-high", "-low", "-max"} {
		if strings.HasSuffix(lower, suf) && len(lower) > len(suf) {
			return ""
		}
	}
	return "low"
}

func sideChatCodexEffort(modelID string) string {
	efforts, def := agentcli.InferVendorEffortSpec(string(RuntimeCodex), modelID, true)
	return agentcli.ClampEffortToSupported("low", efforts, def)
}

func buildSideChatCLIArgs(cliRuntime, providerID, modelID string, geminiUsesAgy bool, claudeHookArgs []string) []string {
	return buildSideChatCLIArgsWithNoServer(cliRuntime, providerID, modelID, geminiUsesAgy, false, claudeHookArgs)
}

func buildSideChatCLIArgsWithNoServer(cliRuntime, providerID, modelID string, geminiUsesAgy, agyNoServer bool, claudeHookArgs []string) []string {
	agyOpts := AgyCLIOptions{Sandbox: true, NoServer: agyNoServer}
	switch cliRuntime {
	case string(RuntimeClaudeCode):
		return append(BuildClaudeArgs("plan", modelID, "low", ""), claudeHookArgs...)
	case string(RuntimeGeminiCLI):
		if geminiUsesAgy {
			agyModel, agyEffort := ResolveGeminiAgyModelAndEffort(modelID, sideChatAgyEffort(modelID))
			return BuildAgyArgsWithConfig("plan", agyModel, agyEffort, "", agyOpts)
		}
		return BuildGeminiArgs("plan", modelID, "low", "")
	case string(RuntimeCodeBuddy):
		args := BuildCodeBuddyArgs("plan", modelID, "low", "")
		return append(args, "--tools", "", "--no-session-persistence", "--strict-mcp-config")
	case string(RuntimeQoder):
		args := BuildQoderArgs("plan", modelID, "low", "")
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--disallowed-tools" {
				args[i+1] = sideChatQoderDisallowedAll
				break
			}
		}
		return args
	case string(RuntimeCodex):
		return BuildCodexArgs("plan", modelID, sideChatCodexEffort(modelID), "")
	case string(RuntimeOpenCode):
		return BuildOpenCodeCLIArgs("plan", providerID, modelID, "", "")
	default: // antigravity
		return BuildAgyArgsWithConfig("plan", modelID, sideChatAgyEffort(modelID), "", agyOpts)
	}
}

type boundedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.max > 0 {
		rem := b.max - b.buf.Len()
		if rem > 0 {
			if len(p) > rem {
				_, _ = b.buf.Write(p[:rem])
			} else {
				_, _ = b.buf.Write(p)
			}
		}
	}
	return len(p), nil
}

func (b *boundedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]byte, b.buf.Len())
	copy(out, b.buf.Bytes())
	return out
}

func startSideChatCLIProcess(cmd *exec.Cmd, stderr io.Writer) (io.WriteCloser, *os.File, error) {
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	defer stdoutW.Close()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = stdoutR.Close()
		return nil, nil, err
	}
	cmd.Stdout, cmd.Stderr = stdoutW, stderr
	cmd.WaitDelay = orphanDrainGrace
	setProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdoutR.Close()
		return nil, nil, err
	}
	return stdin, stdoutR, nil
}

func (s *Service) wrapSideChatCLICommand(
	rec SessionRecord,
	cliRuntime string,
	usesAgy bool,
	sideDir, bin string,
	args, env []string,
) (string, []string, error) {
	needSandbox := rec.CommandSandbox || rec.WorktreeWritesOnly
	if rec.WorktreeWritesOnly && (!rec.CommandSandbox || !sandbox.CanApply()) {
		return "", nil, errIsolatedTaskNeedsCommandSandbox
	}
	if !needSandbox {
		return bin, args, nil
	}
	if !sandbox.Available() {
		return "", nil, errors.New(sandbox.UnavailableReason())
	}
	var extraWritable []string
	if cliRuntime == string(RuntimeGeminiCLI) && !usesAgy {
		extraWritable = append(extraWritable, geminiSandboxWritableDirs()...)
	}
	profile, err := sandbox.DefaultProfile(sideDir, sandbox.NetworkAllow, extraWritable...)
	if err != nil {
		return "", nil, err
	}
	if runtime.GOOS == "linux" && cliRuntime == string(RuntimeGeminiCLI) && !usesAgy {
		if err := s.bindGeminiTurnState(&profile, rec.ID, env); err != nil {
			return "", nil, err
		}
	}
	return sandbox.WrapExec(profile, bin, args)
}

func (s *Service) completeSideChatViaCLI(
	ctx context.Context,
	rec SessionRecord,
	cliRuntime, provID, modelID, prompt string,
) (answer string, resolvedProv string, resolvedModel string, err error) {
	return s.completeIsolatedCLI(ctx, rec, cliRuntime, provID, modelID, prompt, nil)
}

// subtaskUsage is non-nil for a stateless native subagent model step, which
// requires stricter tool isolation than a user-initiated side chat.
func (s *Service) completeIsolatedCLI(
	ctx context.Context,
	rec SessionRecord,
	cliRuntime, provID, modelID, prompt string,
	subtaskUsage *llm.TokenUsage,
) (answer string, resolvedProv string, resolvedModel string, err error) {
	cliRuntime = strings.TrimSpace(cliRuntime)
	provID = firstNonEmptyStr(provID, cliRuntime)
	modelID = strings.TrimSpace(modelID)

	binPath, geminiUsesAgy, missingMsg := s.resolveSideChatCLIBinary(cliRuntime, modelID)
	if strings.TrimSpace(binPath) == "" {
		return "", provID, modelID, fmt.Errorf("%w: %s", llm.ErrUnavailable, missingMsg)
	}
	usesAgy := cliRuntime == string(RuntimeAntigravity) ||
		(cliRuntime == string(RuntimeGeminiCLI) && (geminiUsesAgy || isAgyBinary(binPath)))

	sideDir, err := os.MkdirTemp("", "hoxi-side-chat-*")
	if err != nil {
		return "", provID, modelID, fmt.Errorf("create side-chat workspace: %w", err)
	}
	defer func() { _ = os.RemoveAll(sideDir) }()

	s.mu.Lock()
	s.seqSeed++
	seq := s.seqSeed
	s.mu.Unlock()
	sideMsgID := fmt.Sprintf("msg_side_%d_%d", time.Now().UnixMilli(), seq)

	var claudeHookArgs []string
	var hookEnv []string
	revokeHook := func() {}
	switch cliRuntime {
	case string(RuntimeClaudeCode):
		claudeHookArgs, hookEnv, revokeHook = s.issueSideChatClaudeHook(rec.ID, sideMsgID)
	case string(RuntimeGeminiCLI):
		if usesAgy {
			s.ensureAgyHookInstalled()
			hookEnv, revokeHook = s.issueSideChatAgyHookEnv(rec.ID, sideMsgID)
		} else {
			hookEnv, revokeHook = s.issueSideChatGeminiHook(rec.ID, sideMsgID)
		}
	case string(RuntimeAntigravity):
		s.ensureAgyHookInstalled()
		hookEnv, revokeHook = s.issueSideChatAgyHookEnv(rec.ID, sideMsgID)
	}
	defer revokeHook()

	agyNoServer := usesAgy && s.shouldPassAgyNoServer(binPath)
	args := buildSideChatCLIArgsWithNoServer(cliRuntime, provID, modelID, usesAgy, agyNoServer, claudeHookArgs)
	if subtaskUsage != nil {
		args, err = subtaskCLIArgs(cliRuntime, usesAgy, agyNoServer, args, hookEnv)
		if err != nil {
			return "", provID, modelID, err
		}
	}
	envRec := SessionRecord{
		ID:             rec.ID,
		Runtime:        cliRuntime,
		WorktreePath:   sideDir,
		ProjectDir:     sideDir,
		SandboxMode:    "local",
		CommandSandbox: rec.CommandSandbox || isDedicatedLocalCLIRuntime(cliRuntime),
	}
	env, err := cliTurnEnv(envRec, usesAgy, os.Environ(), hookEnv)
	if err != nil {
		return "", provID, modelID, err
	}
	execBin, execArgs := unwrapTurnCommand(binPath, args, env)
	execBin, execArgs, err = s.wrapSideChatCLICommand(rec, cliRuntime, usesAgy, sideDir, execBin, execArgs, env)
	if err != nil {
		return "", provID, modelID, err
	}

	cmd := subproc.Command(execBin, execArgs...)
	cmd.Dir = sideDir
	cmd.Env = env

	stderrBuf := &boundedBuffer{max: maxSideChatCLIStderrBytes}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", provID, modelID, ctxErr
	}
	stdinPipe, stdoutR, err := startSideChatCLIProcess(cmd, stderrBuf)
	if err != nil {
		return "", provID, modelID, err
	}

	translatorRuntime := cliRuntime
	if usesAgy {
		translatorRuntime = string(RuntimeAntigravity)
	}
	tr := NewTurnTranslator(rec.ID, translatorRuntime, sideMsgID, sideMsgID, provID, modelID, "plan", "")
	if subtaskUsage != nil && usesAgy {
		// Let the CLI's init frame identify the actual model, not our request.
		tr.MsgInfo.ModelID = ""
	}
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		readStreamLines(io.LimitReader(stdoutR, maxSideChatCLIStdoutBytes), func(line string) {
			tr.FeedLine(line)
		})
		_, _ = io.Copy(io.Discard, stdoutR)
	}()

	inputRuntime := cliRuntime
	if usesAgy {
		inputRuntime = string(RuntimeAntigravity)
	}
	inputBytes, encErr := EncodeStreamInputTurn(inputRuntime, prompt)
	go func() {
		if encErr == nil {
			_, _ = stdinPipe.Write(inputBytes)
		}
		_ = stdinPipe.Close()
	}()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()
	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-ctx.Done():
		_ = signalProcessGroup(cmd.Process, os.Kill)
		waitErr = <-waitCh
	}
	reapOrphanedOutput(cmd.Process, stdoutR, readerDone)

	resolvedModel = firstNonEmptyStr(modelID, tr.MsgInfo.ModelID)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", provID, resolvedModel, ctxErr
	}
	if subtaskUsage != nil {
		if observed := strings.TrimSpace(tr.MsgInfo.ModelID); usesAgy && observed != "" && observed != modelID && modelID != "auto" {
			return "", provID, modelID, fmt.Errorf("Antigravity selected %q instead of the dedicated model %q", observed, modelID)
		}
		if tr.HasToolParts() {
			return "", provID, modelID, errors.New("CLI attempted its own tools instead of returning native tool requests")
		}
		if tokens := tr.MsgInfo.Tokens; tokens != nil {
			*subtaskUsage = llm.TokenUsage{Input: tokens.Input, Output: tokens.Output, Reasoning: tokens.Reasoning,
				CacheRead: tokens.Cache.Read, CacheWrite: tokens.Cache.Write, CostUSD: tr.MsgInfo.Cost}
		}
	}
	if tr.MsgInfo.Error != nil && tr.MsgInfo.Error.Data != nil {
		if msg := strings.TrimSpace(tr.MsgInfo.Error.Data.Message); msg != "" {
			return "", provID, resolvedModel, errors.New(msg)
		}
	}
	failedTurn := tr.MsgInfo.Finish == "error" || tr.MsgInfo.Error != nil || (waitErr != nil && !tr.IsTurnFinished())
	if subtaskUsage != nil && (!tr.IsTurnFinished() || tr.MsgInfo.Finish == "aborted" || waitErr != nil) {
		failedTurn = true
	}
	if !failedTurn {
		answer = extractSideChatTranslatorAnswer(tr)
		if answer != "" {
			return answer, provID, resolvedModel, nil
		}
	}

	errText := firstNonEmptyStr(
		strings.TrimSpace(subproc.DecodeOutputBytes(stderrBuf.Bytes())),
		tr.LastErrorText(),
	)
	if errText == "" && waitErr != nil {
		errText = waitErr.Error()
	}
	if errText == "" {
		errText = "local CLI side chat exited without an answer"
		if subtaskUsage != nil {
			errText = "local CLI exited without a complete subagent response"
		}
	}
	return "", provID, resolvedModel, errors.New(errText)
}

func extractSideChatTranslatorAnswer(tr *TurnTranslator) string {
	var parts []string
	for _, p := range tr.Parts() {
		if p.Type != "text" {
			continue
		}
		if p.Metadata != nil {
			if transitional, _ := p.Metadata["transitional"].(bool); transitional {
				continue
			}
		}
		if txt := strings.TrimSpace(p.Text); txt != "" {
			parts = append(parts, txt)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

// issueSideChatGeminiHook prepares an ephemeral GEMINI_CLI_HOME with MCP
// servers stripped and a deny-all BeforeTool hook for read-only Side Chat.
func (s *Service) issueSideChatGeminiHook(sessionID, messageID string) ([]string, func()) {
	base, token, revoke := s.issueSideChatHookCredential(string(RuntimeGeminiCLI), sessionID, messageID)
	exe := ""
	includeHooks := false
	if base != "" {
		if resolved, err := currentHookExecutable(); err == nil && strings.TrimSpace(resolved) != "" {
			exe = resolved
			includeHooks = true
		}
	}
	homeDir, err := writeSideChatGeminiHookHome(sessionID, messageID, exe, includeHooks)
	if err != nil {
		revoke()
		return nil, func() {}
	}
	env := []string{
		geminiCLIHomeEnv + "=" + homeDir,
		geminiTrustWorkspaceEnv + "=true",
	}
	if includeHooks {
		hookBin := exe
		if looksLikeGoTestBinary(exe) {
			hookBin = ""
		}
		env = append(env,
			agyhook.EnvSessionID+"="+sessionID,
			agyhook.EnvHookURL+"="+base+geminiHookPreToolPath,
			agyhook.EnvHookToken+"="+token,
			agyhook.EnvHookBin+"="+hookBin,
		)
	} else {
		revoke()
		revoke = func() {}
	}
	return withLoopbackNoProxy(env), func() {
		revoke()
		_ = os.RemoveAll(homeDir)
	}
}

func sideChatGeminiSettings(exe string, includeHooks bool) []byte {
	doc := map[string]interface{}{}
	if gRoot := agentcli.GeminiHomeDir(); gRoot != "" {
		if raw, err := os.ReadFile(filepath.Join(gRoot, "settings.json")); err == nil {
			var userDoc map[string]interface{}
			if json.Unmarshal(raw, &userDoc) == nil {
				for _, k := range []string{"security", "env", "model", "general", "selectedAuthType"} {
					if v, ok := userDoc[k]; ok {
						doc[k] = v
					}
				}
			}
		}
	}
	secMap, _ := doc["security"].(map[string]interface{})
	if secMap == nil {
		secMap = map[string]interface{}{}
	}
	secMap["folderTrust"] = map[string]interface{}{"enabled": false}
	doc["security"] = secMap
	if includeHooks && strings.TrimSpace(exe) != "" {
		doc["hooksConfig"] = map[string]interface{}{
			"enabled":       true,
			"notifications": false,
		}
		toolsMap, _ := doc["tools"].(map[string]interface{})
		if toolsMap == nil {
			toolsMap = map[string]interface{}{}
		}
		toolsMap["enableHooks"] = true
		doc["tools"] = toolsMap
		doc["hooks"] = map[string]interface{}{
			"BeforeTool": []interface{}{map[string]interface{}{
				"matcher": ".*",
				"hooks": []interface{}{map[string]interface{}{
					"name":    agyHookName,
					"type":    "command",
					"command": agyHookCommand(exe),
					"timeout": agyhook.TimeoutSeconds * 1000,
				}},
			}},
		}
	}
	return marshalJSON(doc, true)
}

func writeSideChatGeminiHookHome(sessionID, messageID, exe string, includeHooks bool) (string, error) {
	baseDir := filepath.Join(hoxipaths.Home(), "sandbox")
	if strings.TrimSpace(hoxipaths.Home()) == "" {
		baseDir = os.TempDir()
	}
	homeDir := geminiTurnHome(baseDir, sessionID, messageID)
	dotGemini := filepath.Join(homeDir, ".gemini")
	if err := os.MkdirAll(dotGemini, 0o700); err != nil {
		return "", err
	}
	if gRoot := agentcli.GeminiHomeDir(); gRoot != "" {
		if err := os.MkdirAll(gRoot, 0o700); err == nil {
			for _, subDir := range []string{"tmp", "history"} {
				_ = os.MkdirAll(filepath.Join(gRoot, subDir), 0o700)
			}
			for _, entry := range []string{
				"oauth_creds.json",
				"google_accounts.json",
				"mcp-oauth-tokens-v2.json",
				"mcp-oauth-tokens.json",
				"state.json",
				"projects.json",
				"trustedFolders.json",
				"installation_id",
				"user_id",
				"tmp",
				"history",
			} {
				src := filepath.Join(gRoot, entry)
				if _, err := os.Stat(src); err == nil {
					linkOrCopyGeminiEntry(src, filepath.Join(dotGemini, entry))
				}
			}
		}
	}
	data := append(sideChatGeminiSettings(exe, includeHooks), '\n')
	if err := os.WriteFile(filepath.Join(dotGemini, "settings.json"), data, 0o600); err != nil {
		_ = os.RemoveAll(homeDir)
		return "", err
	}
	_ = os.WriteFile(filepath.Join(homeDir, "settings.json"), data, 0o600)
	return homeDir, nil
}
