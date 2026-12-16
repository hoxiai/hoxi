package runner

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"time"
)

// Publish ownership before proxy discovery and MCP preparation. Stop can now
// cancel a turn even while there is no child process to signal yet.
func (s *Service) reserveCLIProcess(rec SessionRecord, messageID, requestID string) *activeProcess {
	ap := &activeProcess{
		sessionID: rec.ID, runtime: rec.Runtime, cliMessageID: messageID, cliRequestID: requestID,
		done: make(chan struct{}), abortCh: make(chan struct{}),
	}
	ap.stall.touch(time.Now())
	s.mu.Lock()
	s.procs[rec.ID] = ap
	s.mu.Unlock()
	return ap
}

func (ap *activeProcess) startCLI(cmd *exec.Cmd, stderr *bytes.Buffer) (io.WriteCloser, *os.File, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if ap.aborted {
		return nil, nil, context.Canceled
	}
	stdin, stdout, err := startCLIProcess(cmd, stderr)
	if err == nil {
		ap.cmd, ap.stdin = cmd, stdin
	}
	return stdin, stdout, err
}
