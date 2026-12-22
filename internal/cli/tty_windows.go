//go:build windows

package cli

import (
	"os"
	"sync"

	"golang.org/x/sys/windows"
)

func isTTYFile(f *os.File) bool {
	if f == nil {
		return false
	}
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(f.Fd()), &mode) == nil
}

// enterRawTTY enables VT input and disables line buffering/echo/Ctrl+C signal
// handling on the Windows console input handle.
func enterRawTTY(f *os.File) (func(), error) {
	inHandle := windows.Handle(f.Fd())
	var oldIn uint32
	if err := windows.GetConsoleMode(inHandle, &oldIn); err != nil {
		return nil, err
	}
	rawIn := oldIn
	rawIn &^= windows.ENABLE_ECHO_INPUT | windows.ENABLE_PROCESSED_INPUT | windows.ENABLE_LINE_INPUT
	rawIn |= windows.ENABLE_VIRTUAL_TERMINAL_INPUT
	if err := windows.SetConsoleMode(inHandle, rawIn); err != nil {
		return nil, err
	}

	var (
		outHandle   windows.Handle
		oldOut      uint32
		restoredOut bool
	)
	if h, err := windows.GetStdHandle(windows.STD_OUTPUT_HANDLE); err == nil && h != 0 && h != windows.InvalidHandle {
		if windows.GetConsoleMode(h, &oldOut) == nil {
			if (oldOut & windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == 0 {
				if windows.SetConsoleMode(h, oldOut|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil {
					outHandle = h
					restoredOut = true
				}
			}
		}
	}

	var once sync.Once
	restore := func() {
		once.Do(func() {
			_ = windows.SetConsoleMode(inHandle, oldIn)
			if restoredOut {
				_ = windows.SetConsoleMode(outHandle, oldOut)
			}
		})
	}
	return restore, nil
}

func ttyColumns(f *os.File) int {
	h := windows.Handle(0)
	if f != nil {
		h = windows.Handle(f.Fd())
	} else if std, err := windows.GetStdHandle(windows.STD_OUTPUT_HANDLE); err == nil {
		h = std
	}
	if h == 0 || h == windows.InvalidHandle {
		return 80
	}
	var info windows.ConsoleScreenBufferInfo
	if err := windows.GetConsoleScreenBufferInfo(h, &info); err == nil {
		cols := int(info.Window.Right - info.Window.Left + 1)
		if cols > 0 {
			return cols
		}
	}
	return 80
}
