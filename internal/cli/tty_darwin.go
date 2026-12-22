//go:build darwin || freebsd || openbsd || netbsd

package cli

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

func isTTYFile(f *os.File) bool {
	if f == nil {
		return false
	}
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TIOCGETA)
	return err == nil
}

// enterRawTTY switches f to raw input mode while preserving OPOST so normal
// newline rendering on stdout remains intact.
func enterRawTTY(f *os.File) (func(), error) {
	fd := int(f.Fd())
	oldState, err := unix.IoctlGetTermios(fd, unix.TIOCGETA)
	if err != nil {
		return nil, err
	}
	raw := *oldState
	raw.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
	raw.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	raw.Cflag &^= unix.CSIZE | unix.PARENB
	raw.Cflag |= unix.CS8
	raw.Cc[unix.VMIN] = 1
	raw.Cc[unix.VTIME] = 0

	if err := unix.IoctlSetTermios(fd, unix.TIOCSETA, &raw); err != nil {
		return nil, err
	}
	var once sync.Once
	restore := func() {
		once.Do(func() {
			_ = unix.IoctlSetTermios(fd, unix.TIOCSETA, oldState)
		})
	}
	return restore, nil
}

func ttyColumns(f *os.File) int {
	if f == nil {
		return 80
	}
	ws, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	if err == nil && ws != nil && ws.Col > 0 {
		return int(ws.Col)
	}
	return 80
}

// waitFileReadable waits until f has data or EOF ready to read, timeout elapses
// (when timeout > 0), or ctx is canceled — without consuming any bytes from f.
func waitFileReadable(ctx context.Context, f *os.File, timeout time.Duration) (bool, error) {
	if f == nil {
		if ctx != nil && ctx.Err() != nil {
			return false, ctx.Err()
		}
		return true, nil
	}
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	fd := int32(f.Fd())
	for {
		if ctx != nil && ctx.Err() != nil {
			return false, ctx.Err()
		}
		waitMs := 50
		if timeout > 0 {
			rem := time.Until(deadline)
			if rem <= 0 {
				return false, nil
			}
			if remMs := int((rem + time.Millisecond - 1) / time.Millisecond); remMs < waitMs {
				waitMs = remMs
			}
		}
		fds := []unix.PollFd{{Fd: fd, Events: unix.POLLIN}}
		n, err := unix.Poll(fds, waitMs)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return true, nil
		}
		if n > 0 {
			return true, nil
		}
		if timeout > 0 && !time.Now().Before(deadline) {
			return false, nil
		}
	}
}
