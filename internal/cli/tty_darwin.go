//go:build darwin || freebsd || openbsd || netbsd

package cli

import (
	"os"
	"sync"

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
