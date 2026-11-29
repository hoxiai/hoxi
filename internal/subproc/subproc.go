// Package subproc delegates child-process creation and cross-platform UTF-8 /
// Windows console-hiding helpers to github.com/hoxiai/hoxi-agent/subproc.
package subproc

import (
	"context"
	"os/exec"

	agentsubproc "github.com/hoxiai/hoxi-agent/subproc"
)

// Command is exec.Command with HideWindow applied.
func Command(name string, args ...string) *exec.Cmd {
	return agentsubproc.Command(name, args...)
}

// CommandContext is exec.CommandContext with HideWindow applied.
func CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	return agentsubproc.CommandContext(ctx, name, args...)
}

// HideWindow keeps cmd from opening a console window on Windows.
func HideWindow(cmd *exec.Cmd) {
	agentsubproc.HideWindow(cmd)
}

// StartTied starts cmd tied to the parent process lifetime where supported.
func StartTied(cmd *exec.Cmd, onUntied func(error)) error {
	return agentsubproc.StartTied(cmd, onUntied)
}

// IsWindowsWSLStubBash reports whether p points to Windows's WSL stub bash.exe.
func IsWindowsWSLStubBash(p string) bool {
	return agentsubproc.IsWindowsWSLStubBash(p)
}

// ResolveWindowsBash resolves Git Bash or MSYS2 bash on Windows.
func ResolveWindowsBash(allowShFallback bool) string {
	return agentsubproc.ResolveWindowsBash(allowShFallback)
}

// ResolveWindowsBashWith resolves Windows bash using injectable environment hooks.
func ResolveWindowsBashWith(
	allowShFallback bool,
	getenv func(string) string,
	fileExists func(string) bool,
	lookPath func(string) (string, error),
) string {
	return agentsubproc.ResolveWindowsBashWith(allowShFallback, getenv, fileExists, lookPath)
}

// WindowsBashEnvScriptPath returns the path to the UTF-8 bash init script on Windows.
func WindowsBashEnvScriptPath() string {
	return agentsubproc.WindowsBashEnvScriptPath()
}

// WithUTF8Env ensures UTF-8 locale environment variables are configured.
func WithUTF8Env(env []string) []string {
	return agentsubproc.WithUTF8Env(env)
}

// TruncateUTF8Tail truncates b to at most maxBytes from the end on a rune boundary.
func TruncateUTF8Tail(b []byte, maxBytes int) []byte {
	return agentsubproc.TruncateUTF8Tail(b, maxBytes)
}

// DecodeOutputBytes decodes subprocess output bytes into valid UTF-8.
func DecodeOutputBytes(b []byte) string {
	return agentsubproc.DecodeOutputBytes(b)
}

// RepairUTF8Mojibake repairs common GBK/UTF-8 mojibake in subprocess output.
func RepairUTF8Mojibake(s string) string {
	return agentsubproc.RepairUTF8Mojibake(s)
}
