//go:build !windows

package gateway

import (
	"os/exec"
	"syscall"
	"time"
)

var workflowGracefulShutdownWait = 500 * time.Millisecond

// configureWorkflowCommandProcessGroup puts the Python workflow in its own
// process group and uses a graceful SIGTERM window before SIGKILL so the
// harness can flush logs and partial results to HOXI_WF_RESULT_PATH on timeout.
func configureWorkflowCommandProcessGroup(cmd *exec.Cmd, _ string, isReaped func() bool, waitDone <-chan struct{}) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.WaitDelay = workflowGracefulShutdownWait + 500*time.Millisecond
	cmd.Cancel = func() error {
		if cmd.Process == nil || cmd.Process.Pid <= 0 {
			return nil
		}
		pid := cmd.Process.Pid
		if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
			_ = cmd.Process.Signal(syscall.SIGTERM)
		}
		go func(targetPID int) {
			timer := time.NewTimer(workflowGracefulShutdownWait)
			defer timer.Stop()
			select {
			case <-waitDone:
				return
			case <-timer.C:
				if isReaped != nil && isReaped() {
					return
				}
				_ = syscall.Kill(-targetPID, syscall.SIGKILL)
			}
		}(pid)
		return nil
	}
}
