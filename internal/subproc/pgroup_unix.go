//go:build !windows

package subproc

import (
	"os"
	"os/exec"
	"syscall"
)

// SetProcessGroup places cmd in its own POSIX process group so terminating it
// reaches grandchild processes (e.g. language server child trees).
func SetProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// SignalProcessGroup delivers sig to the process group led by cmd.
func SignalProcessGroup(cmd *exec.Cmd, sig os.Signal) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	pid := cmd.Process.Pid
	if pid <= 0 {
		return nil
	}
	if s, ok := sig.(syscall.Signal); ok {
		if err := syscall.Kill(-pid, s); err == nil {
			return nil
		}
	}
	return cmd.Process.Signal(sig)
}

// KillProcessGroup forcefully terminates the process group led by cmd.
func KillProcessGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	pid := cmd.Process.Pid
	if pid > 0 {
		if err := syscall.Kill(-pid, syscall.SIGKILL); err == nil {
			return nil
		}
	}
	return cmd.Process.Kill()
}
