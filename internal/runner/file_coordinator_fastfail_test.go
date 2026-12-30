package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFileCoordinatorFastFailsRepeatTimeoutsOnSameHolderAndReportsOwner(t *testing.T) {
	repo := initTestGitRepo(t)
	fileA := filepath.Join(repo, "a.go")
	fileB := filepath.Join(repo, "b.go")
	for _, p := range []string{fileA, fileB} {
		if err := os.WriteFile(p, []byte("package main\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	svc := NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	s1, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime: "antigravity", Directory: repo, SandboxMode: "local", Title: "Holder Build Task", ModelID: "gemini-3.8-flash-low",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}
	s2, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime: "antigravity", Directory: repo, SandboxMode: "local", Title: "Waiter Task", ModelID: "gemini-3.8-flash-low",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}

	svc.fileCoord.mu.Lock()
	svc.fileCoord.maxWait = 120 * time.Millisecond
	svc.fileCoord.hookMaxWait = 120 * time.Millisecond
	svc.fileCoord.mu.Unlock()

	ap1 := &activeProcess{sessionID: s1.ID, runtime: "antigravity", done: make(chan struct{}), abortCh: make(chan struct{})}
	ap2 := &activeProcess{sessionID: s2.ID, runtime: "antigravity", done: make(chan struct{}), abortCh: make(chan struct{})}
	svc.mu.Lock()
	svc.procs[s1.ID] = ap1
	svc.procs[s2.ID] = ap2
	svc.mu.Unlock()
	svc.beginSessionFileTurn(s1.ID)
	svc.beginSessionFileTurn(s2.ID)

	if ok, reason := svc.acquireHookFileLease(context.Background(), s1.ID, fileA); !ok {
		t.Fatalf("s1 claim fileA failed: %s", reason)
	}
	if ok, reason := svc.acquireHookFileLease(context.Background(), s1.ID, fileB); !ok {
		t.Fatalf("s1 claim fileB failed: %s", reason)
	}

	// First conflicting edit waits up to hookMaxWait and reports the holder title + ID.
	t0 := time.Now()
	ok1, reason1 := svc.acquireHookFileLease(context.Background(), s2.ID, fileA)
	d1 := time.Since(t0)
	if ok1 {
		t.Fatal("expected first conflicting edit to time out")
	}
	if d1 < 80*time.Millisecond {
		t.Fatalf("expected first edit to wait near hookMaxWait, took %v", d1)
	}
	if !strings.Contains(reason1, "Holder Build Task") || !strings.Contains(reason1, s1.ID) {
		t.Fatalf("expected timeout error to identify holder session, got %q", reason1)
	}

	// Second conflicting edit against the SAME still-active holder must fail fast (no N*timeout freeze).
	t1 := time.Now()
	ok2, reason2 := svc.acquireHookFileLease(context.Background(), s2.ID, fileB)
	d2 := time.Since(t1)
	if ok2 {
		t.Fatal("expected second conflicting edit against same holder to fail fast")
	}
	if d2 >= 80*time.Millisecond {
		t.Fatalf("expected fast-fail on second file held by same timed-out session, took %v", d2)
	}
	if !strings.Contains(reason2, "Holder Build Task") || !strings.Contains(reason2, "still holding workspace file leases") {
		t.Fatalf("unexpected fast-fail error message: %q", reason2)
	}

	// Once s1 finishes its turn, fast-fail marker is cleared and s2 acquires fileB cleanly.
	svc.releaseActiveProcess(s1.ID, ap1)
	close(ap1.done)
	if ok3, reason3 := svc.acquireHookFileLease(context.Background(), s2.ID, fileB); !ok3 {
		t.Fatalf("expected s2 to acquire fileB after s1 released its turn, got %q", reason3)
	}
	svc.releaseActiveProcess(s2.ID, ap2)
	close(ap2.done)

	svc.fileCoord.mu.Lock()
	leakedTimedOut := len(svc.fileCoord.timedOutOn)
	svc.fileCoord.mu.Unlock()
	if leakedTimedOut != 0 {
		t.Fatalf("expected zero leaked timedOutOn entries, got %d", leakedTimedOut)
	}
}
