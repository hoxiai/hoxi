//go:build darwin && cgo

package app

import (
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestDarwinInstanceProbeClaimsAndHandsOffOnceReady(t *testing.T) {
	tempDir := t.TempDir()
	const uniqueID = "ai.hoxi.desktop.test"

	primary := newDarwinInstanceProbe(uniqueID, tempDir, nil, false)
	defer primary.release()

	// No running instance yet: forward returns false, claim succeeds.
	if found, err := primary.forward("payload-1"); err != nil || found {
		t.Fatalf("forward before primary = (%v, %v), want (false, nil)", found, err)
	}
	if !primary.claim() {
		t.Fatal("primary claim should succeed")
	}

	// Simulate Wails' own SetupSingleInstance acquiring LOCK_EX on <uniqueID>.lock
	// alongside Hoxi's claim lock: both must succeed without self-deadlock.
	wailsLockPath := filepath.Join(tempDir, uniqueID+".lock")
	wailsLockFile, err := os.OpenFile(wailsLockPath, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer wailsLockFile.Close()
	if err := syscall.Flock(int(wailsLockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("Wails lock should not conflict with launch claim lock: %v", err)
	}

	// While primary holds claimLockPath but has not marked ready yet, secondary
	// must NOT prematurely forward (observer may not be registered yet) and must
	// not contend on wailsLockPath.
	var secondForwarded []string
	secondary := newDarwinInstanceProbe(uniqueID, tempDir, func(id, payload string) {
		secondForwarded = append(secondForwarded, id+":"+payload)
	}, false)
	defer secondary.release()

	if found, err := secondary.forward("too-early"); err != nil || found {
		t.Fatalf("forward before ready = (%v, %v), want (false, nil)", found, err)
	}

	// Once primary acquires readyLockPath (after Cocoa launch), handOffLaunch forwards immediately.
	if !primary.markReady() {
		t.Fatal("primary markReady should succeed")
	}
	outcome, err := handOffLaunch(secondary, `{"Args":["hoxi://open"]}`, time.Second, 10*time.Millisecond, time.Sleep)
	if err != nil || outcome != launchForwarded {
		t.Fatalf("handOffLaunch = (%v, %v), want (launchForwarded, nil)", outcome, err)
	}
	if len(secondForwarded) != 1 || secondForwarded[0] != uniqueID+`:{"Args":["hoxi://open"]}` {
		t.Fatalf("forwarded payloads = %v", secondForwarded)
	}
}

func TestDarwinInstanceProbeWaitsForStartingPrimary(t *testing.T) {
	tempDir := t.TempDir()
	const uniqueID = "ai.hoxi.desktop.starting"

	primary := newDarwinInstanceProbe(uniqueID, tempDir, nil, false)
	defer primary.release()
	if !primary.claim() {
		t.Fatal("primary claim should succeed")
	}

	var forwarded []string
	secondary := newDarwinInstanceProbe(uniqueID, tempDir, func(id, payload string) {
		forwarded = append(forwarded, payload)
	}, false)
	defer secondary.release()

	// Primary has claimed launch, but has not finished startup/markReady yet.
	ticks := 0
	outcome, err := handOffLaunch(secondary, `{"Args":[]}`, time.Second, 10*time.Millisecond, func(time.Duration) {
		ticks++
		if ticks == 2 {
			if !primary.markReady() {
				t.Errorf("primary markReady failed")
			}
		}
	})
	if err != nil || outcome != launchForwarded {
		t.Fatalf("handOffLaunch = (%v, %v), want (launchForwarded, nil)", outcome, err)
	}
	if ticks != 2 || len(forwarded) != 1 {
		t.Fatalf("ticks=%d forwarded=%v, want ticks=2 len=1", ticks, forwarded)
	}
}

func TestDarwinInstanceProbeLegacyWailsLockFallback(t *testing.T) {
	tempDir := t.TempDir()
	const uniqueID = "ai.hoxi.desktop.legacy"

	// Older Hoxi build holding only Wails' <uniqueID>.lock (no claim/ready lock).
	wailsLockFile, err := os.OpenFile(filepath.Join(tempDir, uniqueID+".lock"), os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer wailsLockFile.Close()
	if err := syscall.Flock(int(wailsLockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}

	var forwarded []string
	secondary := newDarwinInstanceProbe(uniqueID, tempDir, func(id, payload string) {
		forwarded = append(forwarded, id+":"+payload)
	}, false)
	defer secondary.release()

	outcome, err := handOffLaunch(secondary, `{"Args":["legacy"]}`, time.Second, 10*time.Millisecond, time.Sleep)
	if err != nil || outcome != launchForwarded {
		t.Fatalf("legacy handOffLaunch = (%v, %v), want (launchForwarded, nil)", outcome, err)
	}
	if len(forwarded) != 1 {
		t.Fatalf("forwarded = %v, want 1", forwarded)
	}
}

func TestDarwinInstanceProbeIgnoresStaleLockConcurrently(t *testing.T) {
	tempDir := t.TempDir()
	const uniqueID = "ai.hoxi.desktop.stale"

	// Leave unlocked stale lock files on disk.
	for _, name := range []string{uniqueID + ".lock", launchReadyName(uniqueID) + ".lock"} {
		if err := os.WriteFile(filepath.Join(tempDir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Concurrent forward() calls use LOCK_SH|LOCK_NB and must never mistake
	// each other for a live instance.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			probe := newDarwinInstanceProbe(uniqueID, tempDir, nil, false)
			for j := 0; j < 20; j++ {
				if found, err := probe.forward("payload"); err != nil || found {
					t.Errorf("stale lock reported running: (%v, %v)", found, err)
					return
				}
			}
		}()
	}
	wg.Wait()

	// Primary must still claim cleanly when only stale locks exist.
	primary := newDarwinInstanceProbe(uniqueID, tempDir, nil, false)
	defer primary.release()
	if !primary.claim() {
		t.Fatal("primary claim should succeed despite stale lock files")
	}
}

func TestDarwinNativeTempDirNonEmpty(t *testing.T) {
	dir := darwinNativeTempDir()
	if dir == "" {
		t.Fatal("darwinNativeTempDir returned empty string")
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("darwinNativeTempDir %q is not a directory: %v", dir, err)
	}
}
