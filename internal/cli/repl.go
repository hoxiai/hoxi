package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/hoxiai/hoxi/internal/buildinfo"
	"github.com/hoxiai/hoxi/internal/handoff"
	"github.com/hoxiai/hoxi/internal/llm"
	"github.com/hoxiai/hoxi/internal/runner"
)

var builtinREPLSlashCommands = []string{
	"/build",
	"/diff",
	"/exit",
	"/handoff",
	"/help",
	"/lsp",
	"/mode",
	"/model",
	"/new",
	"/open",
	"/plan",
	"/runtime",
	"/session",
	"/sessions",
	"/tui",
	"/worktree",
}

type interruptSubscriber func(ch chan<- os.Signal) (stop func())

func subscribeOSInterrupt(ch chan<- os.Signal) func() {
	signal.Notify(ch, os.Interrupt)
	return func() { signal.Stop(ch) }
}

func executeSingleTurn(
	ctx context.Context,
	client *Client,
	opts Options,
	prompt string,
	stdin io.Reader,
	stdout, stderr io.Writer,
) int {
	session, err := resolveOrCreateSession(ctx, client, opts, prompt)
	if err != nil {
		if ctx.Err() != nil {
			fmt.Fprintln(stderr, "\nInterrupted.")
			return 130
		}
		fmt.Fprintf(stderr, "Error creating session: %v\n", err)
		return 1
	}

	renderer := NewTurnRenderer(stdin, stdout, stderr, client, session.Directory)
	err = client.StreamTurn(ctx, session, prompt, opts.Mode, opts.ModelID, opts.ProviderID, func(evt runner.SSEEvent) {
		renderer.HandleEvent(ctx, evt)
	})
	renderer.Finish()
	if err != nil {
		if ctx.Err() != nil {
			fmt.Fprintf(stderr, "\n%sInterrupted.%s\n", ansiYellow, ansiReset)
			return 130
		}
		fmt.Fprintf(stderr, "%sError: %v%s\n", ansiRed, err, ansiReset)
		return 1
	}
	return 0
}

// RunREPL runs the interactive Hoxi terminal coding agent loop.
func RunREPL(
	ctx context.Context,
	client *Client,
	opts Options,
	initialPrompt string,
	stdin io.Reader,
	stdout, stderr io.Writer,
) int {
	return runREPL(ctx, client, opts, initialPrompt, stdin, stdout, stderr, subscribeOSInterrupt)
}

func runREPL(
	ctx context.Context,
	client *Client,
	opts Options,
	initialPrompt string,
	stdin io.Reader,
	stdout, stderr io.Writer,
	subscribeInterrupt interruptSubscriber,
) int {
	replCtx, cancelREPL := context.WithCancel(ctx)
	defer cancelREPL()

	var session *runner.SessionInfo

	completer := func(prefix string) []string {
		lower := strings.ToLower(prefix)
		seen := make(map[string]bool)
		var out []string
		for _, c := range builtinREPLSlashCommands {
			if strings.HasPrefix(c, lower) {
				seen[c] = true
				out = append(out, c)
			}
		}
		targetDir := opts.Directory
		if session != nil && session.Directory != "" {
			targetDir = session.Directory
		}
		for _, spec := range llm.LoadCommands(targetDir, nil) {
			if strings.EqualFold(spec.Name, "compact") || strings.TrimSpace(spec.Template) == "" {
				continue
			}
			c := "/" + strings.ToLower(spec.Name)
			if !seen[c] && strings.HasPrefix(c, lower) {
				seen[c] = true
				out = append(out, c)
			}
		}
		return out
	}

	editor := newLineEditor(stdin, stdout, completer)
	defer editor.RestoreTerminal()

	// Ensure terminal state is restored cleanly if SIGTERM cancels ctx mid-prompt.
	watchDone := make(chan struct{})
	defer close(watchDone)
	go func() {
		select {
		case <-replCtx.Done():
			editor.RestoreTerminal()
		case <-watchDone:
		}
	}()

	var (
		activeMu        sync.Mutex
		activeCancel    context.CancelFunc
		turnInterrupted atomic.Bool
	)
	setActiveCancel := func(fn context.CancelFunc) {
		activeMu.Lock()
		activeCancel = fn
		activeMu.Unlock()
	}

	if subscribeInterrupt != nil {
		intCh := make(chan os.Signal, 2)
		stopInt := subscribeInterrupt(intCh)
		defer stopInt()
		go func() {
			for {
				select {
				case <-intCh:
					activeMu.Lock()
					fn := activeCancel
					activeMu.Unlock()
					if fn != nil {
						turnInterrupted.Store(true)
						fn()
					} else if !editor.IsInteractiveTTY() {
						cancelREPL()
					}
				case <-watchDone:
					return
				}
			}
		}()
	}

	startupCtx, startupCancel := context.WithCancel(replCtx)
	setActiveCancel(startupCancel)
	if strings.TrimSpace(opts.SessionID) != "" {
		s, err := client.GetSession(startupCtx, opts.SessionID, opts.Directory)
		if err != nil {
			setActiveCancel(nil)
			startupCancel()
			if turnInterrupted.Load() && replCtx.Err() == nil {
				fmt.Fprintf(stderr, "\n%sInterrupted.%s\n", ansiYellow, ansiReset)
				return 130
			}
			fmt.Fprintf(stderr, "Error loading session %s: %v\n", opts.SessionID, err)
			return 1
		}
		session = s
		if s.Runtime != "" {
			opts.Runtime = s.Runtime
		}
		if s.SandboxMode != "" {
			opts.SandboxMode = s.SandboxMode
		}
		if s.ModelID != "" && opts.ModelID == "" {
			opts.ModelID = s.ModelID
		}
		if s.ProviderID != "" && opts.ProviderID == "" {
			opts.ProviderID = s.ProviderID
		}
	}
	opts.ProviderID, opts.ModelID = client.ResolveModel(startupCtx, opts.Directory, opts.Runtime, opts.ProviderID, opts.ModelID)
	setActiveCancel(nil)
	startupCancel()
	if turnInterrupted.Load() && replCtx.Err() == nil {
		fmt.Fprintf(stderr, "\n%sInterrupted.%s\n", ansiYellow, ansiReset)
		return 130
	}

	printREPLBanner(stdout, client, opts, session)

	ensureSession := func(callCtx context.Context, promptText string) (*runner.SessionInfo, error) {
		if session != nil {
			return session, nil
		}
		s, err := client.CreateSession(callCtx, opts, cliSessionTitleFromPrompt(promptText))
		if err != nil {
			return nil, err
		}
		session = s
		return session, nil
	}

	runPrompt := func(promptText string) {
		turnCtx, turnCancel := context.WithCancel(replCtx)
		turnInterrupted.Store(false)
		setActiveCancel(turnCancel)
		defer func() {
			setActiveCancel(nil)
			turnCancel()
		}()

		s, err := ensureSession(turnCtx, promptText)
		if err != nil {
			if turnInterrupted.Load() && replCtx.Err() == nil {
				fmt.Fprintf(stderr, "\n%sInterrupted.%s\n", ansiYellow, ansiReset)
				editor.ResetInterruptHint()
				return
			}
			fmt.Fprintf(stderr, "%sError creating session: %v%s\n", ansiRed, err, ansiReset)
			return
		}
		renderer := NewTurnRenderer(editor.TurnInputReader(), stdout, stderr, client, s.Directory)
		err = client.StreamTurn(turnCtx, s, promptText, opts.Mode, opts.ModelID, opts.ProviderID, func(evt runner.SSEEvent) {
			renderer.HandleEvent(turnCtx, evt)
		})
		renderer.Finish()
		if err != nil {
			if turnInterrupted.Load() && replCtx.Err() == nil {
				fmt.Fprintf(stderr, "\n%sInterrupted.%s\n", ansiYellow, ansiReset)
				editor.ResetInterruptHint()
				return
			}
			fmt.Fprintf(stderr, "%sError: %v%s\n", ansiRed, err, ansiReset)
		}
		fmt.Fprintln(stdout)
	}

	if strings.TrimSpace(initialPrompt) != "" {
		editor.AddHistory(strings.TrimSpace(initialPrompt))
		runPrompt(strings.TrimSpace(initialPrompt))
	}

	for {
		if replCtx.Err() != nil {
			return 0
		}
		sandboxBadge := opts.SandboxMode
		if session != nil && session.Branch != "" && opts.SandboxMode == "worktree" {
			sandboxBadge = "wt:" + session.Branch
		}
		promptPrefix := fmt.Sprintf("%s%s[%s|%s]%s %s❯%s ",
			ansiDim,
			opts.Runtime,
			opts.Mode,
			sandboxBadge,
			ansiReset,
			ansiCyan+ansiBold,
			ansiReset,
		)

		line, readErr := editor.ReadPromptContext(replCtx, promptPrefix)
		if readErr != nil && line == "" {
			if !editor.IsInteractiveTTY() && replCtx.Err() == nil {
				fmt.Fprintln(stdout)
			}
			return 0
		}
		if strings.TrimSpace(line) == "" {
			if readErr != nil {
				if !editor.IsInteractiveTTY() {
					fmt.Fprintln(stdout)
				}
				return 0
			}
			continue
		}

		if strings.HasPrefix(line, "/") && !strings.Contains(line, "\n") {
			cmdCtx, cmdCancel := context.WithCancel(replCtx)
			turnInterrupted.Store(false)
			setActiveCancel(cmdCancel)
			done := handleSlashCommand(cmdCtx, line, client, &opts, &session, func() (*runner.SessionInfo, error) {
				return ensureSession(cmdCtx, "")
			}, runPrompt, stdout, stderr)
			setActiveCancel(nil)
			cmdCancel()
			if turnInterrupted.Load() && replCtx.Err() == nil {
				editor.ResetInterruptHint()
			}
			if done {
				return 0
			}
			continue
		}

		runPrompt(line)
	}
}

func formatModelLabel(runtime, providerID, modelID string) string {
	if modelID == "" {
		return "(default)"
	}
	if isCatalogRuntime(NormalizeRuntime(runtime)) && providerID != "" {
		return providerID + "/" + modelID
	}
	return modelID
}

func printREPLBanner(w io.Writer, client *Client, opts Options, session *runner.SessionInfo) {
	connMode := "spawned headless engine"
	if client.IsAttached() {
		connMode = "attached to live Hoxi gateway (" + client.BaseURL() + ")"
	}
	fmt.Fprintf(w, "%sHoxi Terminal%s %s(%s)%s — %s%s%s\n",
		ansiBold, ansiReset,
		ansiDim, buildinfo.Version, ansiReset,
		ansiCyan, connMode, ansiReset,
	)
	fmt.Fprintf(w, "  Workspace : %s\n", opts.Directory)
	fmt.Fprintf(w, "  Runtime   : %s (model: %s, sandbox: %s, mode: %s)\n",
		opts.Runtime,
		formatModelLabel(opts.Runtime, opts.ProviderID, opts.ModelID),
		opts.SandboxMode,
		opts.Mode,
	)
	if session != nil {
		fmt.Fprintf(w, "  Session   : %s (%s)\n", session.ID, firstNonEmpty(session.Title, "Untitled"))
	}
	fmt.Fprintf(w, "  %sTip: /help for commands, Tab completes /, Shift/Alt+Enter or Ctrl+J for newline, Ctrl+C aborts active turn%s\n\n", ansiDim, ansiReset)
}

func handleSlashCommand(
	ctx context.Context,
	line string,
	client *Client,
	opts *Options,
	session **runner.SessionInfo,
	ensureSession func() (*runner.SessionInfo, error),
	runPrompt func(string),
	stdout, stderr io.Writer,
) bool {
	fields := strings.Fields(line)
	cmd := strings.ToLower(fields[0])
	arg := ""
	if len(fields) > 1 {
		arg = strings.TrimSpace(strings.Join(fields[1:], " "))
	}

	switch cmd {
	case "/exit", "/quit", "/q":
		return true

	case "/help", "/?":
		fmt.Fprintln(stdout, `Slash Commands:
  /runtime <opencode|claude|agy|gemini-cli|qoder|codebuddy>  Switch active agent runtime
  /model [provider/model | model-id]              List or switch active model
  /mode <build|plan>                              Switch agent mode
  /plan [prompt] / /build [prompt]                Switch mode (and optionally send prompt)
  /worktree [on|off|status|diff|apply]            Manage Git worktree isolation
  /diff                                           Show modified files in current session
  /lsp                                            Show language server status for this workspace
  /sessions                                       List recent sessions in this workspace
  /session <session-id>                           Switch to an existing session
  /handoff [source]                               List or import external CLI sessions
  /open                                           Open current session in Hoxi Desktop GUI
  /tui                                            Launch full-screen OpenCode TUI
  /new                                            Start a fresh session
  /exit                                           Exit Hoxi CLI`)
		targetDir := opts.Directory
		if *session != nil && (*session).Directory != "" {
			targetDir = (*session).Directory
		}
		if promptCmds := llm.LoadCommands(targetDir, nil); len(promptCmds) > 0 {
			var lines []string
			for _, spec := range promptCmds {
				if strings.EqualFold(spec.Name, "compact") || strings.TrimSpace(spec.Template) == "" {
					continue
				}
				label := "/" + spec.Name
				if len(spec.Hints) > 0 {
					label += " " + strings.Join(spec.Hints, " ")
				}
				lines = append(lines, fmt.Sprintf("  %-47s %s", label, spec.Description))
			}
			if len(lines) > 0 {
				fmt.Fprintln(stdout, "\nPrompt Commands:")
				for _, l := range lines {
					fmt.Fprintln(stdout, l)
				}
			}
		}

	case "/new", "/clear":
		*session = nil
		opts.SessionID = ""
		fmt.Fprintf(stdout, "%s✓ Started a new session context.%s\n", ansiGreen, ansiReset)

	case "/runtime", "/r":
		if arg == "" {
			fmt.Fprintf(stdout, "Current runtime: %s (available: native, opencode, claude, agy, gemini-cli, qoder, codebuddy)\n", opts.Runtime)
			return false
		}
		rt := NormalizeRuntime(arg)
		if rt != "opencode" && !runner.IsValidRuntime(rt) {
			fmt.Fprintf(stderr, "Unsupported runtime %q (use: native, opencode, claude, agy, gemini-cli, qoder, codebuddy)\n", arg)
			return false
		}
		newProv, newMod := client.ResolveModel(ctx, opts.Directory, rt, "", "")
		if *session != nil {
			updated, err := client.SwitchRuntime(ctx, (*session).ID, rt, newMod, newProv)
			if err != nil {
				fmt.Fprintf(stderr, "Failed to switch runtime: %v\n", err)
				return false
			}
			*session = updated
		}
		opts.Runtime = rt
		opts.ProviderID = newProv
		opts.ModelID = newMod
		fmt.Fprintf(stdout, "%s✓ Switched runtime to %s (model: %s)%s\n",
			ansiGreen, rt, formatModelLabel(rt, newProv, newMod), ansiReset)

	case "/model", "/models", "/m":
		if arg == "" {
			fmt.Fprintf(stdout, "Current model: %s\n", formatModelLabel(opts.Runtime, opts.ProviderID, opts.ModelID))
			printModelList(ctx, client, opts.Directory, opts.Runtime, opts.ProviderID, opts.ModelID, stdout, stderr)
			return false
		}
		provID, modID := client.ResolveModel(ctx, opts.Directory, opts.Runtime, "", arg)
		opts.ProviderID = provID
		opts.ModelID = modID
		if *session != nil {
			(*session).ProviderID = provID
			(*session).ModelID = modID
		}
		fmt.Fprintf(stdout, "%s✓ Model set to %s%s\n", ansiGreen, formatModelLabel(opts.Runtime, provID, modID), ansiReset)

	case "/mode":
		if arg == "" {
			fmt.Fprintf(stdout, "Current mode: %s\n", opts.Mode)
			return false
		}
		opts.Mode = arg
		fmt.Fprintf(stdout, "%s✓ Mode set to %s%s\n", ansiGreen, arg, ansiReset)

	case "/plan", "/build":
		targetDir := opts.Directory
		if *session != nil && (*session).Directory != "" {
			targetDir = (*session).Directory
		}
		if _, hasCustom := llm.ExpandSlashCommand(line, targetDir, nil); hasCustom {
			runPrompt(line)
			return false
		}
		targetMode := strings.TrimPrefix(cmd, "/")
		opts.Mode = targetMode
		if arg == "" {
			fmt.Fprintf(stdout, "%s✓ Mode set to %s%s\n", ansiGreen, targetMode, ansiReset)
			return false
		}
		rawRest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), fields[0]))
		runPrompt(rawRest)

	case "/worktree", "/wt":
		switch strings.ToLower(arg) {
		case "on", "worktree":
			opts.SandboxMode = "worktree"
			if *session != nil {
				if updated, err := client.SwitchSandbox(ctx, (*session).ID, "worktree", false); err == nil {
					*session = updated
				} else {
					fmt.Fprintf(stderr, "Worktree switch failed: %v\n", err)
					return false
				}
			}
			fmt.Fprintf(stdout, "%s✓ Git worktree sandbox enabled.%s\n", ansiGreen, ansiReset)
		case "off", "local":
			opts.SandboxMode = "local"
			if *session != nil {
				if updated, err := client.SwitchSandbox(ctx, (*session).ID, "local", false); err == nil {
					*session = updated
				} else {
					fmt.Fprintf(stderr, "Local sandbox switch failed: %v\n", err)
					return false
				}
			}
			fmt.Fprintf(stdout, "%s✓ Switched to local directory mode.%s\n", ansiGreen, ansiReset)
		case "apply":
			if *session == nil {
				fmt.Fprintln(stderr, "No active session to apply.")
				return false
			}
			if err := client.WorktreeApply(ctx, (*session).ID, opts.Directory, "merge"); err != nil {
				fmt.Fprintf(stderr, "Failed to apply worktree: %v\n", err)
			} else {
				fmt.Fprintf(stdout, "%s✓ Applied worktree changes to base branch.%s\n", ansiGreen, ansiReset)
			}
		case "diff":
			printSessionDiff(ctx, client, *session, opts.Directory, stdout, stderr)
		default:
			if *session == nil {
				fmt.Fprintf(stdout, "Sandbox mode: %s (no active session yet)\n", opts.SandboxMode)
				return false
			}
			st, err := client.WorktreeStatus(ctx, (*session).ID, opts.Directory)
			if err != nil {
				fmt.Fprintf(stderr, "Failed to query worktree status: %v\n", err)
				return false
			}
			fmt.Fprintf(stdout, "Session %s | Branch: %s | Path: %s | Changed files: %d (+%d -%d)\n",
				st.SessionID, firstNonEmpty(st.Branch, "local"), st.Directory, st.ChangedFiles, st.Additions, st.Deletions)
		}

	case "/diff":
		printSessionDiff(ctx, client, *session, opts.Directory, stdout, stderr)

	case "/lsp":
		targetDir := opts.Directory
		if *session != nil && (*session).Directory != "" {
			targetDir = (*session).Directory
		}
		servers, err := client.ListLSPServers(ctx, targetDir)
		if err != nil {
			fmt.Fprintf(stderr, "Error querying LSP status: %v\n", err)
			return false
		}
		if len(servers) == 0 {
			fmt.Fprintln(stdout, "No persistent language servers active or available for this workspace (CLI diagnostics fallback active).")
			return false
		}
		for _, srv := range servers {
			state := srv.Status
			if srv.Active {
				state = fmt.Sprintf("active (%d open)", srv.OpenDoc)
			}
			fmt.Fprintf(stdout, "  %-28s  %-18s  %s\n", srv.Name, state, srv.Root)
		}

	case "/sessions":
		list, err := client.ListSessions(ctx, opts.Directory)
		if err != nil {
			fmt.Fprintf(stderr, "Error listing sessions: %v\n", err)
			return false
		}
		printSessionList(stdout, list, *session)

	case "/session":
		if arg == "" {
			if *session == nil {
				fmt.Fprintln(stdout, "No active session yet.")
			} else {
				fmt.Fprintf(stdout, "Active session: %s (%s)\n", (*session).ID, (*session).Title)
			}
			return false
		}
		s, err := client.GetSession(ctx, arg, opts.Directory)
		if err != nil {
			fmt.Fprintf(stderr, "Error loading session %s: %v\n", arg, err)
			return false
		}
		*session = s
		opts.SessionID = s.ID
		if s.Runtime != "" {
			opts.Runtime = s.Runtime
		}
		if s.SandboxMode != "" {
			opts.SandboxMode = s.SandboxMode
		}
		fmt.Fprintf(stdout, "%s✓ Switched to session %s (%s)%s\n", ansiGreen, s.ID, s.Title, ansiReset)

	case "/handoff":
		normSource := handoff.NormalizeExternalSource(arg)
		if normSource != "" && !handoff.IsValidExternalSource(normSource) {
			fmt.Fprintf(stderr, "Unsupported handoff source %q (supported: claude, codex, gemini, agy, opencode, qoder, codebuddy, grok, trae)\n", arg)
			return false
		}
		res, err := client.ListHandoffSessions(ctx, opts.Directory, string(normSource), true)
		if err != nil {
			fmt.Fprintf(stderr, "Error scanning external CLI sessions: %v\n", err)
			return false
		}
		if len(res.Sessions) == 0 {
			fmt.Fprintln(stdout, "No matching external CLI sessions found for this directory.")
			return false
		}
		top := res.Sessions[0]
		imp, err := client.ImportHandoffSession(ctx, handoff.HandoffImportRequest{
			Source:          top.Source,
			SessionID:       top.ID,
			SourceCWD:       top.CWD,
			TargetDirectory: opts.Directory,
		})
		if err != nil {
			fmt.Fprintf(stderr, "Handoff import failed: %v\n", err)
			return false
		}
		importedID := extractImportedSessionID(imp)
		if importedID != "" {
			if s, err := client.GetSession(ctx, importedID, opts.Directory); err == nil {
				*session = s
				opts.SessionID = s.ID
			}
		}
		fmt.Fprintf(stdout, "%s✓ Imported %s session %q -> %s%s\n", ansiGreen, top.Source, top.Title, importedID, ansiReset)

	case "/open":
		sid := ""
		if *session != nil {
			sid = (*session).ID
		}
		openDesktopWindow(ctx, client, opts.Directory, sid, stdout, stderr)

	case "/tui":
		s, err := ensureSession()
		targetDir := opts.Directory
		if err == nil && s != nil && s.Directory != "" {
			targetDir = s.Directory
		}
		if hasOpenCodeBinary() {
			_ = runNativeOpenCodeTUI(ctx, nil, targetDir, opts.BridgeAddr, nil, nil, stdout, stderr)
		} else {
			fmt.Fprintln(stdout, "Already running Hoxi Native interactive terminal (opencode binary is not installed).")
		}

	default:
		targetDir := opts.Directory
		if *session != nil && (*session).Directory != "" {
			targetDir = (*session).Directory
		}
		if _, ok := llm.ExpandSlashCommand(line, targetDir, nil); ok {
			runPrompt(line)
			return false
		}
		fmt.Fprintf(stderr, "Unknown command %q (type /help for available commands)\n", cmd)
	}
	return false
}

func cliSessionTitleFromPrompt(prompt string) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(prompt)), " ")
	if clean == "" {
		return ""
	}
	runes := []rune(clean)
	if len(runes) > 48 {
		return string(runes[:48]) + "…"
	}
	return clean
}

func resolveOrCreateSession(ctx context.Context, client *Client, opts Options, prompt string) (*runner.SessionInfo, error) {
	if strings.TrimSpace(opts.SessionID) != "" {
		return client.GetSession(ctx, opts.SessionID, opts.Directory)
	}
	return client.CreateSession(ctx, opts, cliSessionTitleFromPrompt(prompt))
}

func printSessionDiff(ctx context.Context, client *Client, session *runner.SessionInfo, directory string, stdout, stderr io.Writer) {
	if session == nil {
		fmt.Fprintln(stderr, "No active session yet.")
		return
	}
	diffs, err := client.SessionDiff(ctx, session.ID, directory)
	if err != nil {
		fmt.Fprintf(stderr, "Error fetching session diff: %v\n", err)
		return
	}
	if len(diffs) == 0 {
		fmt.Fprintln(stdout, "No uncommitted file changes in this session.")
		return
	}
	for _, d := range diffs {
		fmt.Fprintf(stdout, "  %s%-7s%s %s %s(+%d -%d)%s\n",
			ansiCyan, d.Status, ansiReset,
			filepath.Clean(d.File),
			ansiDim, d.Additions, d.Deletions, ansiReset,
		)
	}
}
