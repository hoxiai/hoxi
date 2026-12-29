//go:build windows

package gateway

import "os/exec"

func configureWorkflowCommandProcessGroup(_ *exec.Cmd, _ func() bool, _ <-chan struct{}) {}
