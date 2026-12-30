//go:build windows

package gateway

import "os/exec"

func configureWorkflowCommandProcessGroup(cmd *exec.Cmd, resultPath string, _ func() bool, _ <-chan struct{}) {
	configureWorkflowCancelMarker(cmd, resultPath)
}
