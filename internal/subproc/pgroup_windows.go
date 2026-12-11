//go:build windows

package subproc

import (
	"os"
	"os/exec"
)

// SetProcessGroup is a no-op on Windows (job object tying handles tree cleanup).
func SetProcessGroup(cmd *exec.Cmd) {}

// SignalProcessGroup delivers sig to cmd.Process on Windows.
func SignalProcessGroup(cmd *exec.Cmd, sig os.Signal) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return cmd.Process.Signal(sig)
}

// KillProcessGroup forcefully terminates cmd.Process on Windows.
func KillProcessGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
