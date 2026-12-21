//go:build windows

package computer

import (
	"sync"
	"sync/atomic"
	"time"
)

const (
	winVKEscape        = 0x1B
	winDoubleEscWindow = 600 * time.Millisecond
	winKillPollStep    = 40 * time.Millisecond
)

var (
	winGetAsyncKeyState     = desktopUser.NewProc("GetAsyncKeyState")
	winSyntheticEscapeUntil atomic.Int64
)

func markWindowsSyntheticEscape() {
	winSyntheticEscapeUntil.Store(time.Now().Add(syntheticEscapeGuardTTL).UnixNano())
}

// ArmKillSwitch monitors physical double-Escape presses while computer grants
// are active without installing a global keyboard hook DLL.
func (nativeBackend) ArmKillSwitch(onTrigger func()) (func(), bool) {
	if onTrigger == nil {
		return nil, false
	}
	stopCh := make(chan struct{})
	go func() {
		ticker := time.NewTicker(winKillPollStep)
		defer ticker.Stop()
		prevDown := false
		var lastEsc time.Time
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				state, _, _ := winGetAsyncKeyState.Call(uintptr(winVKEscape))
				down := (uint16(state) & 0x8000) != 0
				if down && !prevDown {
					now := time.Now()
					if now.UnixNano() > winSyntheticEscapeUntil.Load() {
						if !lastEsc.IsZero() && now.Sub(lastEsc) <= winDoubleEscWindow {
							lastEsc = time.Time{}
							go onTrigger()
						} else {
							lastEsc = now
						}
					}
				}
				prevDown = down
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(stopCh) })
	}, true
}
