package orchestration

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRetryRejectsDuringActiveMergeAndOnAlreadySucceededPlan(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sessions := newFakeSessions(true)
	svc := NewService(sessions)
	plan, err := svc.Create(PlanRequest{
		Directory:    dir,
		AutoFinalize: boolPtr(false),
		Tasks:        []TaskSpec{{ID: "a", Prompt: "do a"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	settled := waitTerminal(t, svc, plan.ID)
	if settled.Status != StatusSucceeded {
		t.Fatalf("expected succeeded plan, got %s", settled.Status)
	}

	// 1. Retrying an already-succeeded plan must return ErrPlanAlreadySucceeded (no double merge).
	if _, err := svc.Retry(plan.ID); !errors.Is(err, ErrPlanAlreadySucceeded) {
		t.Fatalf("expected ErrPlanAlreadySucceeded on succeeded plan retry, got %v", err)
	}

	// 2. Retrying a failed plan while merging is active must return ErrPlanMergeInProgress.
	svc.mu.Lock()
	run := svc.plans[plan.ID]
	run.plan.Status = StatusFailed
	run.merging = true
	svc.mu.Unlock()

	if _, err := svc.Retry(plan.ID); !errors.Is(err, ErrPlanMergeInProgress) {
		t.Fatalf("expected ErrPlanMergeInProgress when run.merging is true, got %v", err)
	}
}

func TestStoreLoadBacksUpCorruptPlanFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	corruptPath := filepath.Join(dir, "plan_broken.json")
	if err := os.WriteFile(corruptPath, []byte("{broken json"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewStore(dir)
	plans, err := store.Load()
	if err != nil {
		t.Fatalf("Load returned unexpected error: %v", err)
	}
	if len(plans) != 0 {
		t.Fatalf("expected 0 valid plans, got %d", len(plans))
	}
	if _, err := os.Stat(corruptPath); !os.IsNotExist(err) {
		t.Fatalf("expected corrupt file to be renamed away, stat err=%v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	backedUp := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "plan_broken.json.corrupt-") {
			backedUp = true
		}
	}
	if !backedUp {
		t.Fatalf("expected corrupt backup file in %s, entries=%v", dir, entries)
	}
}
