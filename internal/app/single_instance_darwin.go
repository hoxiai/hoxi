//go:build darwin && cgo

package app

/*
#cgo LDFLAGS: -framework Foundation

#include <stdlib.h>

char* hoxi_darwin_native_temp_dir(void);
void hoxi_darwin_send_second_instance(const char* uniqueID, const char* payload);
void hoxi_darwin_schedule_instance_ready(void);
*/
import "C"

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"
)

var (
	darwinLockMu        sync.Mutex
	darwinRetainedLocks []*os.File
	darwinReadyUniqueID string
	darwinReadyAcquired bool
)

// retainDarwinLock keeps flock file descriptors alive for the lifetime of the
// primary process so Go's GC finalizer on *os.File never closes them.
func retainDarwinLock(f *os.File) {
	darwinLockMu.Lock()
	darwinRetainedLocks = append(darwinRetainedLocks, f)
	darwinLockMu.Unlock()
}

func darwinNativeTempDir() string {
	raw := C.hoxi_darwin_native_temp_dir()
	if raw == nil {
		return os.TempDir()
	}
	defer C.free(unsafe.Pointer(raw))
	dir := C.GoString(raw)
	if dir == "" {
		return os.TempDir()
	}
	return dir
}

func sendDarwinSecondInstanceNotification(uniqueID, payload string) {
	cID := C.CString(uniqueID)
	defer C.free(unsafe.Pointer(cID))
	cPayload := C.CString(payload)
	defer C.free(unsafe.Pointer(cPayload))
	C.hoxi_darwin_send_second_instance(cID, cPayload)
}

// markInstanceReady schedules acquisition of the Hoxi-owned ready lock on the
// Cocoa main queue, which runs after Wails' SetupSingleInstance and
// applicationDidFinishLaunching: have registered the distributed notification
// observer. Secondary instances poll this lock instead of Wails' lock file so
// they never race with Wails' single-shot LOCK_EX|LOCK_NB during primary boot.
func markInstanceReady(uniqueID string) {
	if uniqueID == "" {
		return
	}
	darwinLockMu.Lock()
	darwinReadyUniqueID = uniqueID
	darwinLockMu.Unlock()
	C.hoxi_darwin_schedule_instance_ready()
}

//export hoxiGoDarwinInstanceReady
func hoxiGoDarwinInstanceReady() {
	darwinLockMu.Lock()
	uniqueID := darwinReadyUniqueID
	already := darwinReadyAcquired
	darwinLockMu.Unlock()
	if uniqueID == "" || already {
		return
	}
	readyPath := filepath.Join(darwinNativeTempDir(), launchReadyName(uniqueID)+".lock")
	f, err := acquireExclusiveLockFile(readyPath)
	if err != nil {
		return
	}
	darwinLockMu.Lock()
	if darwinReadyAcquired {
		darwinLockMu.Unlock()
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		return
	}
	darwinReadyAcquired = true
	darwinRetainedLocks = append(darwinRetainedLocks, f)
	darwinLockMu.Unlock()
}

type darwinInstanceProbe struct {
	uniqueID      string
	wailsLockPath string
	claimLockPath string
	readyLockPath string
	sendFunc      func(uniqueID, payload string)
	retainGlobal  bool

	mu        sync.Mutex
	claimFile *os.File
	readyFile *os.File
}

func newInstanceProbe(uniqueID string) instanceProbe {
	return newDarwinInstanceProbe(uniqueID, darwinNativeTempDir(), sendDarwinSecondInstanceNotification, true)
}

func newDarwinInstanceProbe(uniqueID, tempDir string, sendFunc func(uniqueID, payload string), retainGlobal bool) *darwinInstanceProbe {
	return &darwinInstanceProbe{
		uniqueID:      uniqueID,
		wailsLockPath: filepath.Join(tempDir, uniqueID+".lock"),
		claimLockPath: filepath.Join(tempDir, launchClaimName(uniqueID)+".lock"),
		readyLockPath: filepath.Join(tempDir, launchReadyName(uniqueID)+".lock"),
		sendFunc:      sendFunc,
		retainGlobal:  retainGlobal,
	}
}

func isFlockContention(err error) bool {
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
}

func acquireExclusiveLockFile(lockPath string) (*os.File, error) {
	f, err := os.OpenFile(lockPath, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// isLockHeldShared probes a lock file with LOCK_SH|LOCK_NB. Shared locks never
// conflict with concurrent secondary probes, while a live holder with LOCK_EX
// causes immediate EWOULDBLOCK.
func isLockHeldShared(lockPath string) bool {
	f, err := os.Open(lockPath)
	if err != nil {
		return false
	}
	defer f.Close()

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return isFlockContention(err)
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

func (p *darwinInstanceProbe) claim() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.claimFile != nil {
		return true
	}

	f, err := acquireExclusiveLockFile(p.claimLockPath)
	if err != nil {
		if isFlockContention(err) {
			return false
		}
		// Fail open to Wails' own lock if the temp directory is unwritable.
		return true
	}
	p.claimFile = f
	if p.retainGlobal {
		retainDarwinLock(f)
	}
	return true
}

func (p *darwinInstanceProbe) markReady() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.readyFile != nil {
		return true
	}
	f, err := acquireExclusiveLockFile(p.readyLockPath)
	if err != nil {
		return false
	}
	p.readyFile = f
	if p.retainGlobal {
		retainDarwinLock(f)
	}
	return true
}

func (p *darwinInstanceProbe) forward(payload string) (bool, error) {
	// Prefer Hoxi's ready lock: it is only held after Wails' SetupSingleInstance
	// and NSDistributedNotificationCenter observer registration complete.
	if isLockHeldShared(p.readyLockPath) {
		if p.sendFunc != nil {
			p.sendFunc(p.uniqueID, payload)
		}
		return true, nil
	}
	// If a new-build primary is currently booting (holds claimLockPath, not yet
	// ready), never probe wailsLockPath — doing so could collide with Wails'
	// single-shot LOCK_EX|LOCK_NB in SetupSingleInstance.
	if isLockHeldShared(p.claimLockPath) {
		return false, nil
	}
	// Legacy fallback: detect an already-running older build that predates
	// Hoxi's claim/ready locks by probing Wails' lock file.
	if !isLockHeldShared(p.wailsLockPath) {
		return false, nil
	}
	if p.sendFunc != nil {
		p.sendFunc(p.uniqueID, payload)
	}
	return true, nil
}

func (p *darwinInstanceProbe) release() {
	p.mu.Lock()
	claim := p.claimFile
	ready := p.readyFile
	p.claimFile = nil
	p.readyFile = nil
	p.mu.Unlock()
	if ready != nil {
		_ = syscall.Flock(int(ready.Fd()), syscall.LOCK_UN)
		_ = ready.Close()
	}
	if claim != nil {
		_ = syscall.Flock(int(claim.Fd()), syscall.LOCK_UN)
		_ = claim.Close()
	}
}
