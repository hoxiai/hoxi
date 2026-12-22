//go:build windows

package cli

import (
	"context"
	"encoding/binary"
	"os"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32DLL           = windows.NewLazySystemDLL("kernel32.dll")
	procPeekConsoleInputW = kernel32DLL.NewProc("PeekConsoleInputW")
	procReadConsoleInputW = kernel32DLL.NewProc("ReadConsoleInputW")
	procPeekNamedPipe     = kernel32DLL.NewProc("PeekNamedPipe")
)

const winConsoleKeyEvent = 0x0001

// winInputRecord mirrors Win32 INPUT_RECORD (20 bytes).
type winInputRecord struct {
	EventType uint16
	_         uint16
	Event     [16]byte
}

func isTTYFile(f *os.File) bool {
	if f == nil {
		return false
	}
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(f.Fd()), &mode) == nil
}

// enterRawTTY enables VT input and disables line buffering/echo/Ctrl+C signal
// handling as well as mouse/resize records on the Windows console input handle.
func enterRawTTY(f *os.File) (func(), error) {
	inHandle := windows.Handle(f.Fd())
	var oldIn uint32
	if err := windows.GetConsoleMode(inHandle, &oldIn); err != nil {
		return nil, err
	}
	rawIn := oldIn
	rawIn &^= windows.ENABLE_ECHO_INPUT | windows.ENABLE_PROCESSED_INPUT | windows.ENABLE_LINE_INPUT | windows.ENABLE_WINDOW_INPUT | windows.ENABLE_MOUSE_INPUT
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

func isConsoleCharKeyDown(rec winInputRecord) bool {
	if rec.EventType != winConsoleKeyEvent {
		return false
	}
	// KEY_EVENT_RECORD layout inside Event[16]:
	// [0..3] bKeyDown (BOOL), [4..5] wRepeatCount, [6..7] wVirtualKeyCode,
	// [8..9] wVirtualScanCode, [10..11] uChar (WCHAR), [12..15] dwControlKeyState.
	keyDown := binary.LittleEndian.Uint32(rec.Event[0:4])
	uChar := binary.LittleEndian.Uint16(rec.Event[10:12])
	return keyDown != 0 && uChar != 0
}

func waitConsoleReadable(ctx context.Context, h windows.Handle, timeout time.Duration) (bool, error) {
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	var recs [16]winInputRecord
	for {
		if ctx != nil && ctx.Err() != nil {
			return false, ctx.Err()
		}
		waitMs := uint32(50)
		if timeout > 0 {
			rem := time.Until(deadline)
			if rem <= 0 {
				return false, nil
			}
			if remMs := uint32((rem + time.Millisecond - 1) / time.Millisecond); remMs < waitMs {
				waitMs = remMs
			}
		}
		ev, err := windows.WaitForSingleObject(h, waitMs)
		if err != nil {
			return true, nil
		}
		if ev == uint32(windows.WAIT_TIMEOUT) {
			if timeout > 0 && !time.Now().Before(deadline) {
				return false, nil
			}
			continue
		}
		if ev != windows.WAIT_OBJECT_0 {
			return true, nil
		}

		// Inspect queued records so KeyUp / focus / resize / mouse records
		// never trick Read() into blocking past timeout or ctx cancellation.
		var count uint32
		r1, _, _ := procPeekConsoleInputW.Call(
			uintptr(h),
			uintptr(unsafe.Pointer(&recs[0])),
			uintptr(len(recs)),
			uintptr(unsafe.Pointer(&count)),
		)
		if r1 == 0 {
			return true, nil
		}
		if count == 0 {
			if timeout > 0 && !time.Now().Before(deadline) {
				return false, nil
			}
			continue
		}
		noise := uint32(0)
		for i := uint32(0); i < count; i++ {
			if isConsoleCharKeyDown(recs[i]) {
				break
			}
			noise++
		}
		if noise > 0 {
			var drained uint32
			_, _, _ = procReadConsoleInputW.Call(
				uintptr(h),
				uintptr(unsafe.Pointer(&recs[0])),
				uintptr(noise),
				uintptr(unsafe.Pointer(&drained)),
			)
		}
		if noise < count {
			return true, nil
		}
		if timeout > 0 && !time.Now().Before(deadline) {
			return false, nil
		}
	}
}

func waitPipeReadable(ctx context.Context, h windows.Handle, timeout time.Duration) (bool, error) {
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	for {
		if ctx != nil && ctx.Err() != nil {
			return false, ctx.Err()
		}
		var avail uint32
		r1, _, callErr := procPeekNamedPipe.Call(
			uintptr(h),
			0,
			0,
			0,
			uintptr(unsafe.Pointer(&avail)),
			0,
		)
		if r1 == 0 {
			// Broken pipe means EOF is ready; non-pipe (regular file) is immediately readable.
			_ = callErr
			return true, nil
		}
		if avail > 0 {
			return true, nil
		}
		sleep := 25 * time.Millisecond
		if timeout > 0 {
			rem := time.Until(deadline)
			if rem <= 0 {
				return false, nil
			}
			if rem < sleep {
				sleep = rem
			}
		}
		timer := time.NewTimer(sleep)
		if ctx != nil && ctx.Done() != nil {
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return false, ctx.Err()
			}
		} else {
			<-timer.C
		}
	}
}

// waitFileReadable waits until f has actual readable input/EOF, timeout
// elapses (when timeout > 0), or ctx is canceled — without consuming char bytes.
func waitFileReadable(ctx context.Context, f *os.File, timeout time.Duration) (bool, error) {
	if f == nil {
		if ctx != nil && ctx.Err() != nil {
			return false, ctx.Err()
		}
		return true, nil
	}
	h := windows.Handle(f.Fd())
	if isTTYFile(f) {
		return waitConsoleReadable(ctx, h, timeout)
	}
	return waitPipeReadable(ctx, h, timeout)
}
