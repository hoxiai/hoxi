package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/buildinfo"
	"github.com/hoxiai/hoxi/internal/runner"
)

// HeadlessBootFunc starts an in-process headless Hoxi gateway rooted at rootDir
// and returns its loopback HTTP base URL (e.g. "http://127.0.0.1:54123") and a
// cleanup function.
type HeadlessBootFunc func(ctx context.Context, rootDir string) (baseURL string, cleanup func(), err error)

// Options configures a CLI invocation.
type Options struct {
	Runtime     string
	ModelID     string
	ProviderID  string
	Mode        string
	SandboxMode string
	SessionID   string
	Directory   string
	BridgeAddr  string
	TUI         bool
}

var knownSubcommands = map[string]bool{
	"run":           true,
	"chat":          true,
	"tui":           true,
	"open":          true,
	"models":        true,
	"host":          true,
	"handoff":       true,
	"worktree":      true,
	"code-index":    true,
	"codeindex":     true,
	"doc":           true,
	"image":         true,
	"video":         true,
	"speech":        true,
	"sessions":      true,
	"schedule":      true,
	"status":        true,
	"install-cli":   true,
	"uninstall-cli": true,
	"help":          true,
	"--help":        true,
	"-h":            true,
}

// IsServeCommand reports whether args invokes `hoxi serve [...]` and rewrites
// it into `--no-desktop` flags for the headless daemon entrypoint.
func IsServeCommand(args []string) ([]string, bool) {
	if len(args) > 1 && strings.TrimSpace(args[1]) == "serve" {
		rewritten := make([]string, 0, len(args))
		rewritten = append(rewritten, args[0], "--no-desktop")
		rewritten = append(rewritten, args[2:]...)
		return rewritten, true
	}
	return args, false
}

// ShouldHandle decides whether the current process invocation should run the
// terminal CLI rather than launching the Wails desktop GUI.
func ShouldHandle(args []string, getenv func(string) string) bool {
	if len(args) == 0 {
		return false
	}
	if getenv != nil {
		if strings.TrimSpace(getenv("devserver")) != "" || strings.TrimSpace(getenv("HOXI_DESKTOP")) == "1" {
			return false
		}
		if strings.TrimSpace(getenv("HOXI_NO_DESKTOP")) == "1" {
			return false
		}
	}
	var nonEmpty []string
	for _, raw := range args[1:] {
		a := strings.TrimSpace(raw)
		if a == "" {
			continue
		}
		lower := strings.ToLower(a)
		// Windows opens a hoxi:// link as `Hoxi.exe "hoxi://…"`. The link belongs
		// to the desktop app (login callback, session link) and must never be sent
		// to a model as a prompt.
		if strings.HasPrefix(lower, "hoxi://") {
			return false
		}
		if a == "--no-desktop" || a == "-no-desktop" || a == "--version" || a == "-version" {
			return false
		}
		if a == "--app" || a == "-app" || a == "--app-tab" || a == "-app-tab" ||
			strings.HasPrefix(lower, "--app=") || strings.HasPrefix(lower, "-app=") ||
			strings.HasPrefix(lower, "--app-tab=") || strings.HasPrefix(lower, "-app-tab=") {
			return false
		}
		// macOS LaunchServices passes -psn_0_...; Windows installers/shells may pass --squirrel-*.
		if strings.HasPrefix(a, "-psn_") || strings.HasPrefix(lower, "--squirrel-") {
			return false
		}
		nonEmpty = append(nonEmpty, a)
	}

	exeArg := strings.ReplaceAll(strings.TrimSpace(args[0]), "\\", "/")
	base := path.Base(exeArg)
	isDesktopExe := isDesktopExecutableArg(exeArg, base)

	if len(nonEmpty) > 0 {
		first := nonEmpty[0]
		if knownSubcommands[first] || isRegisteredSubcommand(first) {
			return true
		}
		for _, a := range nonEmpty {
			switch a {
			case "-r", "--runtime", "-m", "--model", "-w", "--worktree", "-s", "--session", "-p", "--prompt", "--tui":
				return true
			}
		}
		// Windows Explorer/shortcuts/installers may launch Hoxi.exe with OS-level
		// switches (/S, /minimized, /prefetch:1) or a dropped Windows path
		// (C:\..., \\server\...). Never send those as a one-shot AI prompt.
		if isDesktopExe && len(nonEmpty) == 1 && (isWindowsShellSwitch(first) || isWindowsFilesystemPath(first)) {
			return false
		}
		// Any positional prompt enters CLI mode.
		if !strings.HasPrefix(first, "-") {
			return true
		}
	}

	// Bare invocation (`hoxi` with no arguments):
	// When launched by macOS Finder/Dock or Windows desktop install path,
	// start the Wails desktop GUI. When invoked as `hoxi` in a terminal (e.g., via
	// /usr/local/bin/hoxi symlink or `cmd/hoxi`), enter the interactive terminal CLI.
	if isDesktopExe {
		return false
	}
	return base == "hoxi" || base == "hoxi.exe"
}

func isDesktopExecutableArg(exeArg, base string) bool {
	if strings.Contains(exeArg, ".app/Contents/MacOS/") {
		return true
	}
	if base == "Hoxi.exe" {
		return true
	}
	lower := strings.ToLower(exeArg)
	return strings.Contains(lower, "/programs/hoxi/") ||
		strings.Contains(lower, "/program files/hoxi/") ||
		strings.Contains(lower, "/program files (x86)/hoxi/")
}

func isWindowsShellSwitch(arg string) bool {
	if len(arg) < 2 || arg[0] != '/' {
		return false
	}
	for i := 1; i < len(arg); i++ {
		c := arg[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == ':' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func isWindowsFilesystemPath(arg string) bool {
	if len(arg) >= 3 && ((arg[0] >= 'A' && arg[0] <= 'Z') || (arg[0] >= 'a' && arg[0] <= 'z')) && arg[1] == ':' && (arg[2] == '\\' || arg[2] == '/') {
		return true
	}
	return strings.HasPrefix(arg, `\\`)
}

func isCatalogRuntime(rt string) bool {
	return rt == string(runner.RuntimeNative) || rt == "opencode"
}

// NormalizeRuntime maps shorthand runtime aliases ("native", "claude", "agy", "oc")
// to canonical Hoxi runtime identifiers, defaulting to the built-in Go native engine.
func NormalizeRuntime(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "native", "hoxi":
		return string(runner.RuntimeNative)
	case "opencode", "oc":
		return "opencode"
	case "claude", "claude-code", "claudecode":
		return string(runner.RuntimeClaudeCode)
	case "agy", "antigravity", "gemini":
		return string(runner.RuntimeAntigravity)
	case "gemini-cli", "geminicli":
		return string(runner.RuntimeGeminiCLI)
	case "qoder", "qodercli":
		return string(runner.RuntimeQoder)
	case "codebuddy", "cb":
		return string(runner.RuntimeCodeBuddy)
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

// Run executes the Hoxi terminal CLI and returns a process exit code.
func Run(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout, stderr io.Writer,
	defaultBridgeAddr string,
	bootHeadless HeadlessBootFunc,
) int {
	cwd, _ := os.Getwd()
	if len(args) > 1 {
		first := strings.TrimSpace(args[1])
		if handler, ok := lookupRegisteredSubcommand(first); ok {
			sigCtx, stopSig := signal.NotifyContext(ctx, os.Interrupt)
			defer stopSig()
			return handler(sigCtx, SubcommandContext{
				Args:              args[2:],
				Cwd:               cwd,
				DefaultBridgeAddr: defaultBridgeAddr,
				BootHeadless:      bootHeadless,
				Stdin:             stdin,
				Stdout:            stdout,
				Stderr:            stderr,
			})
		}
		if first == "help" || first == "-h" || first == "--help" {
			printHelp(stdout)
			return 0
		}
		switch first {
		case "code-index", "codeindex":
			return runCodeIndexCommand(args[2:], cwd, stdout, stderr)
		case "doc":
			return runDocCommand(args[2:], cwd, stdin, stdout, stderr)
		case "install-cli":
			return runInstallCLICommand(args[2:], stdout, stderr)
		case "uninstall-cli":
			return runInstallCLICommand(append([]string{"--uninstall"}, args[2:]...), stdout, stderr)
		case "tui":
			// TUI manages SIGINT internally inside the interactive terminal child;
			// do not cancel its lifecycle context on the first Ctrl+C.
			return runNativeOpenCodeTUI(ctx, args[2:], cwd, defaultBridgeAddr, bootHeadless, stdin, stdout, stderr)
		}
		sigCtx, stopSig := signal.NotifyContext(ctx, os.Interrupt)
		switch first {
		case "open":
			defer stopSig()
			return runOpenCommand(sigCtx, args[2:], cwd, defaultBridgeAddr, stdout, stderr)
		case "models":
			defer stopSig()
			return runModelsCommand(sigCtx, args[2:], cwd, defaultBridgeAddr, bootHeadless, stdout, stderr)
		case "sessions":
			defer stopSig()
			return runSessionsCommand(sigCtx, args[2:], cwd, defaultBridgeAddr, bootHeadless, stdout, stderr)
		case "schedule":
			defer stopSig()
			return runScheduleCommand(sigCtx, args[2:], cwd, defaultBridgeAddr, bootHeadless, stdout, stderr)
		case "worktree":
			defer stopSig()
			return runWorktreeCommand(sigCtx, args[2:], cwd, defaultBridgeAddr, bootHeadless, stdout, stderr)
		case "image":
			defer stopSig()
			return runImageCommand(sigCtx, args[2:], cwd, defaultBridgeAddr, bootHeadless, stdout, stderr)
		case "video":
			defer stopSig()
			return runVideoCommand(sigCtx, args[2:], cwd, defaultBridgeAddr, bootHeadless, stdout, stderr)
		case "speech":
			defer stopSig()
			return runSpeechCommand(sigCtx, args[2:], cwd, defaultBridgeAddr, bootHeadless, stdout, stderr)
		case "host":
			defer stopSig()
			return runHostCommand(sigCtx, args[2:], cwd, stdout, stderr)
		case "handoff":
			defer stopSig()
			return runHandoffCommand(sigCtx, args[2:], cwd, defaultBridgeAddr, bootHeadless, stdout, stderr)
		case "status":
			defer stopSig()
			return runStatusCommand(sigCtx, cwd, defaultBridgeAddr, stdout, stderr)
		default:
			stopSig()
		}
	}

	subcmd := "chat"
	flagArgs := args[1:]
	if len(args) > 1 {
		first := strings.TrimSpace(args[1])
		if first == "run" || first == "chat" {
			subcmd = first
			flagArgs = args[2:]
		}
	}

	fs := flag.NewFlagSet("hoxi", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		opts       Options
		worktreeOn bool
		promptFlag string
		showHelp   bool
	)
	fs.StringVar(&opts.Runtime, "runtime", string(runner.RuntimeNative), "agent runtime: native | opencode | claude | agy | gemini-cli | qoder | codebuddy")
	fs.StringVar(&opts.Runtime, "r", string(runner.RuntimeNative), "shorthand for --runtime")
	fs.StringVar(&opts.ModelID, "model", "", "model ID override")
	fs.StringVar(&opts.ModelID, "m", "", "shorthand for --model")
	fs.StringVar(&opts.ProviderID, "provider", "", "provider ID override")
	fs.StringVar(&opts.Mode, "mode", "build", "agent mode (build | plan | ask)")
	fs.BoolVar(&worktreeOn, "worktree", false, "run session inside an isolated Git worktree (.hoxi/worktrees/<id>)")
	fs.BoolVar(&worktreeOn, "w", false, "shorthand for --worktree")
	fs.StringVar(&opts.SessionID, "session", "", "existing session ID to resume")
	fs.StringVar(&opts.SessionID, "s", "", "shorthand for --session")
	fs.StringVar(&opts.Directory, "dir", cwd, "workspace directory")
	fs.StringVar(&opts.BridgeAddr, "address", defaultBridgeAddr, "Hoxi gateway loopback address")
	fs.StringVar(&promptFlag, "prompt", "", "prompt to execute")
	fs.StringVar(&promptFlag, "p", "", "shorthand for --prompt")
	fs.BoolVar(&opts.TUI, "tui", false, "launch interactive terminal UI")
	fs.BoolVar(&showHelp, "help", false, "show help")
	fs.BoolVar(&showHelp, "h", false, "show help")

	posArgs, err := parseFlagsInterspersed(fs, flagArgs)
	if err != nil {
		return 2
	}
	if showHelp {
		printHelp(stdout)
		return 0
	}

	opts.Runtime = NormalizeRuntime(opts.Runtime)
	if opts.Runtime != "opencode" && !runner.IsValidRuntime(opts.Runtime) {
		fmt.Fprintf(stderr, "Error: unsupported runtime %q (supported: native, opencode, claude, agy, gemini-cli, qoder, codebuddy)\n", opts.Runtime)
		return 2
	}
	opts.SandboxMode = "local"
	if worktreeOn {
		opts.SandboxMode = "worktree"
	}
	if absDir, err := filepath.Abs(opts.Directory); err == nil {
		opts.Directory = absDir
	}

	if opts.TUI {
		return runNativeOpenCodeTUI(ctx, posArgs, opts.Directory, opts.BridgeAddr, bootHeadless, stdin, stdout, stderr)
	}

	prompt := strings.TrimSpace(promptFlag)
	if prompt == "" && len(posArgs) > 0 {
		prompt = strings.TrimSpace(strings.Join(posArgs, " "))
	}

	isSingleTurn := subcmd == "run" || (prompt != "" && subcmd == "chat" && !isInteractiveFlagSet(args))
	if isSingleTurn {
		if prompt == "" {
			fmt.Fprintln(stderr, "Error: prompt text is required for `hoxi run`")
			return 2
		}
		sigCtx, stopSig := signal.NotifyContext(ctx, os.Interrupt)
		defer stopSig()
		client, cleanup, err := ConnectOrSpawn(sigCtx, opts.BridgeAddr, opts.Directory, bootHeadless)
		if err != nil {
			if sigCtx.Err() != nil && ctx.Err() == nil {
				fmt.Fprintln(stderr, "\nInterrupted.")
				return 130
			}
			fmt.Fprintf(stderr, "Error starting Hoxi engine: %v\n", err)
			return 1
		}
		defer cleanup()
		return executeSingleTurn(sigCtx, client, opts, prompt, stdin, stdout, stderr)
	}

	client, cleanup, err := ConnectOrSpawn(ctx, opts.BridgeAddr, opts.Directory, bootHeadless)
	if err != nil {
		fmt.Fprintf(stderr, "Error starting Hoxi engine: %v\n", err)
		return 1
	}
	defer cleanup()

	return RunREPL(ctx, client, opts, prompt, stdin, stdout, stderr)
}

// parseFlagsInterspersed accepts options before or after positional arguments.
// Keep quoted argument contents, option values and everything after -- intact;
// in particular, a trailing --help must never become an accidental model prompt.
func parseFlagsInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var flagPart, posPart []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			posPart = append(posPart, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "—") || strings.HasPrefix(a, "–") {
			err := fmt.Errorf("invalid option %q: use ASCII '-' for options", a)
			fmt.Fprintln(fs.Output(), err)
			return nil, err
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flagPart = append(flagPart, a)
			if !strings.Contains(a, "=") && i+1 < len(args) {
				if f := fs.Lookup(strings.TrimLeft(a, "-")); f != nil {
					if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); !ok || !bf.IsBoolFlag() {
						i++
						flagPart = append(flagPart, args[i])
					}
				}
			}
		} else {
			posPart = append(posPart, a)
		}
	}
	if err := fs.Parse(flagPart); err != nil {
		return nil, err
	}
	return append(posPart, fs.Args()...), nil
}

func isInteractiveFlagSet(args []string) bool {
	return len(args) > 1 && strings.TrimSpace(args[1]) == "chat"
}

func printHelp(w io.Writer) {
	fmt.Fprintf(w, `Hoxi CLI (%s) — Multi-Runtime Agentic Engineering Terminal

Usage:
  hoxi [flags]                        Start interactive terminal agent in current directory
  hoxi "<prompt>" [flags]             Execute a prompt directly in the terminal
  hoxi -- <literal prompt...>         Treat remaining arguments as prompt text, including options
  hoxi run "<prompt>" [flags]         Run a one-shot task and exit
  hoxi open [directory]               Open or focus the Hoxi desktop workspace window
  hoxi models [-r <runtime>]          List configured models for a runtime
  hoxi sessions                       List sessions in the current directory
  hoxi handoff [list|import]          Inspect or import sessions across Claude/Codex/AGY/OpenCode
  hoxi worktree [list|diff|apply]     Manage isolated Git worktree sandboxes
  hoxi code-index <action> [flags]    Navigate code via worktree index (map|context|search|inspect|callers|callees|impact|refresh|status)
  hoxi doc <action> [flags]           Inspect and read documents and spreadsheets (see 'hoxi doc help' for available actions)
  hoxi image <generate|models>        Generate or edit images via configured image models
  hoxi video <generate|models>        Generate videos via configured video models
  hoxi speech <generate|models>       Synthesize speech via configured TTS models
  hoxi schedule <action> [flags]      Manage scheduled and conditional workflows
  hoxi tui                            Launch native OpenCode TUI with Hoxi plugins
  hoxi host <start|status|token|pair-uri> Manage cross-platform headless development host
  hoxi serve                          Run headless Hoxi daemon for mobile/remote control
  hoxi install-cli                    Install 'hoxi' command into /usr/local/bin or ~/.local/bin

Flags:
  -r, --runtime <name>   Agent runtime: native (default) | opencode | claude | agy | gemini-cli | qoder | codebuddy
  -m, --model <id>       Model ID override (e.g. provider/model or model-id)
  -w, --worktree         Isolate session in a Git worktree (.hoxi/worktrees/<session-id>)
  -s, --session <id>     Resume an existing Hoxi session ID
      --mode <mode>      Agent mode: build (default) | plan
      --dir <path>       Target project directory (defaults to current working directory)
      --tui              Attach full-screen OpenCode TUI
  -h, --help             Show help locally without starting a session

Interactive Slash Commands:
  /runtime <name>        Switch runtime mid-session (opencode, claude, agy, gemini-cli, qoder, codebuddy)
  /model [id]            List available models or switch active model
  /worktree [on|off]     Toggle Git worktree sandbox isolation
  /diff                  Show current session's Git diff summary
  /lsp                   Show language server status for this workspace
  /open                  Wake up Hoxi Desktop App focused on the current session
  /handoff               Import an external CLI session into the current conversation
  /sessions              List recent sessions in this workspace
  /new                   Start a fresh session
  /exit                  Exit Hoxi CLI
`, buildinfo.Version)
	if extra := registeredHelpLines(); len(extra) > 0 {
		fmt.Fprintln(w, "\nExtension Commands:")
		for _, line := range extra {
			fmt.Fprintln(w, line)
		}
	}
}

// runTUIWithInterruptDrain ignores SIGINT/CTRL_C_EVENT in the parent hoxi
// process while an attached interactive TUI child runs, so Ctrl+C is handled
// solely by the child without terminating the parent wrapper.
func runTUIWithInterruptDrain(cmd *exec.Cmd) error {
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt)
	defer signal.Stop(sigCh)
	return cmd.Run()
}
