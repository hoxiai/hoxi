//go:build darwin && cgo

package computer

/*
#cgo CFLAGS: -fblocks -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework ApplicationServices

#include <stdint.h>
int  hoxi_computer_killswitch_start(uint64_t token);
void hoxi_computer_killswitch_stop(uint64_t token);
*/
import "C"

import (
	"sync"
	"sync/atomic"
)

var (
	darwinKillSwitchSeq   atomic.Uint64
	darwinKillSwitchMu    sync.Mutex
	darwinKillSwitchHooks = make(map[uint64]func())
)

func (nativeBackend) ArmKillSwitch(onTrigger func()) (func(), bool) {
	if onTrigger == nil {
		return nil, false
	}
	token := darwinKillSwitchSeq.Add(1)
	darwinKillSwitchMu.Lock()
	darwinKillSwitchHooks[token] = onTrigger
	darwinKillSwitchMu.Unlock()

	if C.hoxi_computer_killswitch_start(C.uint64_t(token)) == 0 {
		darwinKillSwitchMu.Lock()
		delete(darwinKillSwitchHooks, token)
		darwinKillSwitchMu.Unlock()
		return nil, false
	}

	var once sync.Once
	disarm := func() {
		once.Do(func() {
			C.hoxi_computer_killswitch_stop(C.uint64_t(token))
			darwinKillSwitchMu.Lock()
			delete(darwinKillSwitchHooks, token)
			darwinKillSwitchMu.Unlock()
		})
	}
	return disarm, true
}

//export hoxiGoComputerKillSwitchTriggered
func hoxiGoComputerKillSwitchTriggered(token C.uint64_t) {
	darwinKillSwitchMu.Lock()
	fn := darwinKillSwitchHooks[uint64(token)]
	darwinKillSwitchMu.Unlock()
	if fn != nil {
		go fn()
	}
}
