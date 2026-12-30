package workflow

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestDurableWorkflowStoreCheckpointPersistenceAndRestartRecovery(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "durable-workflows.json")
	st1 := NewStore(storePath)

	// 1. Create a run, record step 1 + checkpoint, then suspend for approval.
	runA, err := st1.Create(CreateRunInput{
		SessionID:    "ses_1",
		Directory:    "/tmp/ws",
		AppID:        "1688",
		StoreID:      "store-1688-default",
		Script:       `call_tool("read"); call_tool("write")`,
		ResumePolicy: ResumePolicyAuto,
	})
	if err != nil {
		t.Fatalf("Create runA: %v", err)
	}
	if _, err := st1.RecordStep(runA.ID, StepRecord{
		Seq: 1, Key: "step:1:read", Tool: "read", Status: "completed", Result: map[string]any{"items": 5},
	}); err != nil {
		t.Fatalf("RecordStep: %v", err)
	}
	if _, err := st1.SetCheckpoint(runA.ID, "cursor", "page_2"); err != nil {
		t.Fatalf("SetCheckpoint: %v", err)
	}
	if _, err := st1.Suspend(runA.ID, SuspensionInfo{
		Kind:       "approval",
		StepKey:    "step:2:write",
		Tool:       "1688_catalog_publish",
		ApprovalID: "per_hoxi_wf_123",
		Reason:     "over quota",
	}); err != nil {
		t.Fatalf("Suspend: %v", err)
	}

	// 2. Create a second running run with ResumePolicyAuto and a third with ResumePolicyConfirm.
	runAuto, err := st1.Create(CreateRunInput{
		SessionID:    "ses_2",
		Directory:    "/tmp/ws",
		AppID:        "1688",
		StoreID:      "store-1688-default",
		Script:       `result = "ok"`,
		ResumePolicy: ResumePolicyAuto,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st1.Update(runAuto.ID, func(r *RunRecord) error { r.Status = StatusRunning; return nil })

	runConfirm, err := st1.Create(CreateRunInput{
		SessionID:    "ses_3",
		Directory:    "/tmp/ws",
		AppID:        "1688",
		StoreID:      "store-1688-default",
		Script:       `result = "confirm"`,
		ResumePolicy: ResumePolicyConfirm,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st1.Update(runConfirm.ID, func(r *RunRecord) error { r.Status = StatusRunning; return nil })

	// 3. Simulate full process restart by loading a fresh Store from disk!
	st2 := NewStore(storePath)
	if st2.LoadErr() != nil {
		t.Fatalf("unexpected load error after restart: %v", st2.LoadErr())
	}
	reloadedA, ok := st2.Get(runA.ID)
	if !ok {
		t.Fatalf("runA missing after restart")
	}
	if reloadedA.Checkpoint["cursor"] != "page_2" || reloadedA.StepCache["step:1:read"].Tool != "read" {
		t.Fatalf("checkpoint/stepCache lost after restart: %+v", reloadedA)
	}

	plan := st2.PlanStartupRecovery()
	if len(plan.PendingApproval) != 1 || plan.PendingApproval[0].ID != runA.ID {
		t.Fatalf("expected runA in PendingApproval, got %+v", plan.PendingApproval)
	}
	if len(plan.AutoResume) != 1 || plan.AutoResume[0].ID != runAuto.ID || plan.AutoResume[0].RestartCount != 1 {
		t.Fatalf("expected runAuto in AutoResume with RestartCount=1, got %+v", plan.AutoResume)
	}
	if len(plan.NeedsConfirm) != 1 || plan.NeedsConfirm[0].ID != runConfirm.ID || plan.NeedsConfirm[0].Suspension == nil || plan.NeedsConfirm[0].Suspension.Kind != "restart_confirm" {
		t.Fatalf("expected runConfirm in NeedsConfirm, got %+v", plan.NeedsConfirm)
	}

	// 4. Approve runA after restart -> marks step approved and transitions back to pending.
	resumedA, found, err := st2.MarkApprovalResolved("per_hoxi_wf_123", true, "")
	if err != nil || !found {
		t.Fatalf("MarkApprovalResolved: found=%v err=%v", found, err)
	}
	if resumedA.Status != StatusPending || !resumedA.ApprovedSteps["step:2:write"] {
		t.Fatalf("expected runA pending with step:2:write approved, got %+v", resumedA)
	}

	// 5. Kill switch cancels all non-terminal runs for the store.
	cancelled := st2.CancelByStore(false, "1688", "store-1688-default", "emergency stop")
	if len(cancelled) != 3 {
		t.Fatalf("expected 3 runs cancelled by store kill switch, got %d", len(cancelled))
	}
}

func TestStoreLockManagerMutualExclusionAndWait(t *testing.T) {
	mgr := NewStoreLockManager()

	// Acquire lock for (1688, store-a).
	lease1, holder, ok := mgr.TryAcquire("1688", "store-a", "sched_1", "schedule", "daily inspection")
	if !ok || lease1 == nil || holder != nil {
		t.Fatalf("expected first TryAcquire to succeed, ok=%v holder=%+v", ok, holder)
	}

	// Concurrent caller on same (1688, store-a) is rejected by TryAcquire with holder metadata.
	lease2, holder2, ok2 := mgr.TryAcquire("1688", "store-a", "chat_1", "chat", "foreground edit")
	if ok2 || lease2 != nil || holder2 == nil || holder2.OwnerID != "sched_1" {
		t.Fatalf("expected contention with holder sched_1, got ok=%v holder=%+v", ok2, holder2)
	}

	// Different store (1688, store-b) succeeds concurrently!
	leaseOther, _, okOther := mgr.TryAcquire("1688", "store-b", "chat_2", "chat", "other store")
	if !okOther || leaseOther == nil {
		t.Fatal("expected different store lock to acquire concurrently")
	}
	defer leaseOther.Release()

	// Blocking Acquire waits until lease1 releases.
	waitCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	acquiredCh := make(chan *StoreLockLease, 1)
	go func() {
		l, err := mgr.Acquire(waitCtx, "1688", "store-a", "chat_1", "chat", "foreground edit")
		if err == nil {
			acquiredCh <- l
		}
	}()
	time.Sleep(40 * time.Millisecond)
	select {
	case <-acquiredCh:
		t.Fatal("Acquire should not succeed before lease1 releases")
	default:
	}
	lease1.Release()
	select {
	case l := <-acquiredCh:
		if l == nil {
			t.Fatal("expected non-nil acquired lease")
		}
		h, held := mgr.Holder("1688", "store-a")
		if !held || h.OwnerID != "chat_1" {
			t.Fatalf("expected chat_1 as new holder, got held=%v holder=%+v", held, h)
		}
		l.Release()
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for Acquire after lease1 release")
	}
}

func TestDurableWorkflowStoreDeepCloneAndConcurrentUpdatesNoRace(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "durable-workflows.json")
	st := NewStore(storePath)

	nested := map[string]any{
		"nested": map[string]any{"k": "v1"},
		"list":   []any{map[string]any{"a": 1}},
	}
	run, err := st.Create(CreateRunInput{
		SessionID:  "ses_clone",
		Directory:  "/tmp/ws",
		Script:     `result = {"ok": True}`,
		Args:       nested,
		Checkpoint: nested,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Mutate caller's original nested maps/slices AND returned RunRecord's nested values.
	nested["nested"].(map[string]any)["k"] = "mutated_input"
	nested["list"].([]any)[0].(map[string]any)["a"] = 999
	run.Args["nested"].(map[string]any)["k"] = "mutated_returned"

	got, ok := st.Get(run.ID)
	if !ok {
		t.Fatal("expected run in store")
	}
	if got.Args["nested"].(map[string]any)["k"] != "v1" || got.Checkpoint["list"].([]any)[0].(map[string]any)["a"] != 1 {
		t.Fatalf("deep clone failed; caller mutation leaked into store: %+v", got)
	}

	// Concurrent checkpoints, step records, and reads under -race must never data-race or drop writes.
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, err := st.SetCheckpoint(run.ID, "nested", map[string]any{"idx": idx, "arr": []any{idx, idx + 1}})
			if err != nil {
				t.Errorf("SetCheckpoint(%d): %v", idx, err)
			}
			_, _ = st.Get(run.ID)
			_ = st.List(RunFilter{SessionID: "ses_clone"})
		}(i)
	}
	wg.Wait()

	// Persist failure must roll back cleanly without corrupting memory.
	_ = os.Remove(storePath)
	if err := os.Mkdir(storePath, 0o700); err != nil {
		t.Fatal(err)
	}
	beforeFail, _ := st.Get(run.ID)
	if _, err := st.SetCheckpoint(run.ID, "should_rollback", "bad"); err == nil {
		t.Fatal("expected persist error when store path is a directory")
	}
	afterFail, _ := st.Get(run.ID)
	if _, exists := afterFail.Checkpoint["should_rollback"]; exists {
		t.Fatalf("expected failed Update to roll back in-memory state, got %+v", afterFail.Checkpoint)
	}
	if afterFail.UpdatedAt != beforeFail.UpdatedAt {
		t.Fatalf("expected UpdatedAt rolled back to %d, got %d", beforeFail.UpdatedAt, afterFail.UpdatedAt)
	}
}

func TestDurableWorkflowRecoveryMetadataExposesResumableRunIDs(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "durable-workflows.json")
	st := NewStore(storePath)

	rAuto, err := st.Create(CreateRunInput{
		SessionID:    "ses_rec_a",
		Directory:    "/tmp/ws",
		Script:       `result = {"ok": True}`,
		ResumePolicy: ResumePolicyAuto,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.Update(rAuto.ID, func(r *RunRecord) error {
		r.Status = StatusRunning
		return nil
	})

	rConfirm, err := st.Create(CreateRunInput{
		SessionID:    "ses_rec_a",
		Directory:    "/tmp/ws",
		Script:       `result = {"ok": True}`,
		ResumePolicy: ResumePolicyConfirm,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.Update(rConfirm.ID, func(r *RunRecord) error {
		r.Status = StatusRunning
		return nil
	})

	rDone, err := st.Create(CreateRunInput{
		SessionID: "ses_rec_a",
		Directory: "/tmp/ws",
		Script:    `result = {"ok": True}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.Update(rDone.ID, func(r *RunRecord) error {
		r.Status = StatusCompleted
		return nil
	})

	rOther, err := st.Create(CreateRunInput{
		SessionID: "ses_rec_b",
		Directory: "/tmp/ws",
		Script:    `result = {"ok": True}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.Suspend(rOther.ID, SuspensionInfo{Kind: "handoff", HandoffID: "bhf_1"})

	// Simulated restart: re-open store from disk.
	st2 := NewStore(storePath)
	plan := st2.PlanStartupRecovery()
	if len(plan.ResumableRunIDs) != 3 {
		t.Fatalf("expected 3 resumable run IDs (excluding completed), got %+v", plan.ResumableRunIDs)
	}

	metaA := st2.RecoveryMetadata("ses_rec_a")
	if metaA.RecoveredAt <= 0 || len(metaA.ResumableRunIDs) != 2 {
		t.Fatalf("unexpected recovery metadata for ses_rec_a: %+v", metaA)
	}
	if len(metaA.AutoResumedIDs) != 1 || metaA.AutoResumedIDs[0] != rAuto.ID {
		t.Fatalf("expected AutoResumedIDs=[%s], got %+v", rAuto.ID, metaA.AutoResumedIDs)
	}
	if len(metaA.NeedsConfirmIDs) != 1 || metaA.NeedsConfirmIDs[0] != rConfirm.ID {
		t.Fatalf("expected NeedsConfirmIDs=[%s], got %+v", rConfirm.ID, metaA.NeedsConfirmIDs)
	}

	bySession := st2.ResumableRunIDsBySession()
	if len(bySession["ses_rec_a"]) != 2 || len(bySession["ses_rec_b"]) != 1 || bySession["ses_rec_b"][0] != rOther.ID {
		t.Fatalf("unexpected ResumableRunIDsBySession: %+v", bySession)
	}
}
