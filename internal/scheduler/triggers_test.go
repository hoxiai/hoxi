package scheduler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type triggerWorkflowHost struct {
	mu           sync.Mutex
	wfCalls      []DurableWorkflowInput
	mobilePushes []string
	wfStatus     string
	wfSummary    string
}

func (h *triggerWorkflowHost) ResolveWorkspaceDirectory(projectID, directory string) (string, string, error) {
	return projectID, directory, nil
}
func (h *triggerWorkflowHost) SessionExists(string) (bool, string) { return false, "" }
func (h *triggerWorkflowHost) IsSessionBusy(string) bool           { return false }
func (h *triggerWorkflowHost) CreateSession(context.Context, CreateSessionInput) (string, error) {
	return "ses_wf", nil
}
func (h *triggerWorkflowHost) RunTurn(context.Context, string, RunTurnInput) (string, error) {
	return "OK", nil
}
func (h *triggerWorkflowHost) AbortSession(string)           {}
func (h *triggerWorkflowHost) Notify(string, string, string) {}
func (h *triggerWorkflowHost) BroadcastUpdated(string)       {}

func (h *triggerWorkflowHost) RunDurableWorkflow(_ context.Context, req DurableWorkflowInput) (DurableWorkflowResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.wfCalls = append(h.wfCalls, req)
	st := h.wfStatus
	if st == "" {
		st = StatusOK
	}
	return DurableWorkflowResult{
		RunID:     "wfr_test_1",
		SessionID: firstNonEmpty(req.SessionID, "ses_wf_created"),
		Status:    st,
		Summary:   firstNonEmpty(h.wfSummary, "synced 12 offers"),
	}, nil
}

func (h *triggerWorkflowHost) NotifyMobileSummary(sessionID, scheduleID, status string) {
	h.mu.Lock()
	h.mobilePushes = append(h.mobilePushes, scheduleID+":"+status)
	h.mu.Unlock()
}

func TestDeclarativeTriggersDataStaleDelayedEventAndDurableWorkflow(t *testing.T) {
	dir := t.TempDir()
	baseNow := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	currentNow := baseNow

	host := &triggerWorkflowHost{}
	svc := NewService(filepath.Join(dir, "schedules.json"), filepath.Join(dir, "runs"), host)
	svc.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return currentNow
	}
	defer svc.Stop()

	// 1. Declarative idempotent upsert for data_stale (>24h incremental sync) backed by Durable Workflow (no LLM model needed!).
	staleIn := UpsertInput{
		Name:         "1688 Stale Data Incremental Sync",
		Directory:    dir,
		AppID:        "1688",
		StoreID:      "store-1688-default",
		TriggerKey:   "stale_sync_24h",
		NotifyMobile: true,
		Trigger: TriggerSpec{
			Kind:                 TriggerKindDataStale,
			StaleAfterHours:      24,
			CheckIntervalMinutes: 30,
			LastDataSyncAt:       baseNow.UnixMilli(),
		},
		Workflow: &WorkflowTargetSpec{
			Script: `result = call_tool("1688_sync_incremental")`,
		},
	}
	sch1, created, err := svc.UpsertDeclarative(staleIn)
	if err != nil || !created {
		t.Fatalf("UpsertDeclarative(1) created=%v err=%v", created, err)
	}
	// Calling again with same (appId, storeId, triggerKey) MUST update idempotently without creating duplicate!
	staleIn.Name = "1688 Stale Sync v2"
	sch1b, created2, err := svc.UpsertDeclarative(staleIn)
	if err != nil || created2 || sch1b.ID != sch1.ID {
		t.Fatalf("expected idempotent update of %s, got id=%s created=%v err=%v", sch1.ID, sch1b.ID, created2, err)
	}

	// Before 24h elapses, tickOnce MUST NOT fire stale trigger.
	clockMu.Lock()
	currentNow = baseNow.Add(12 * time.Hour)
	clockMu.Unlock()
	svc.tickOnce(context.Background())
	host.mu.Lock()
	if len(host.wfCalls) != 0 {
		t.Fatalf("data_stale fired prematurely at +12h: %+v", host.wfCalls)
	}
	host.mu.Unlock()

	// After >24h elapses, tickOnce MUST trigger the Durable Workflow AND push sanitized mobile summary!
	clockMu.Lock()
	currentNow = baseNow.Add(25 * time.Hour)
	clockMu.Unlock()
	svc.tickOnce(context.Background())

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		host.mu.Lock()
		n := len(host.wfCalls)
		p := len(host.mobilePushes)
		host.mu.Unlock()
		if n >= 1 && p >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	host.mu.Lock()
	if len(host.wfCalls) != 1 || host.wfCalls[0].AppID != "1688" || host.wfCalls[0].StoreID != "store-1688-default" {
		t.Fatalf("expected 1 durable workflow call for stale trigger, got %+v", host.wfCalls)
	}
	if len(host.mobilePushes) != 1 || !strings.HasSuffix(host.mobilePushes[0], ":ok") {
		t.Fatalf("expected sanitized mobile summary push, got %+v", host.mobilePushes)
	}
	host.mu.Unlock()

	// 2. Register delayed_event trigger (+7d and +14d after product_modified)!
	followupSch, created, err := svc.UpsertDeclarative(UpsertInput{
		Name:         "1688 Offer Post-Edit Review (7d/14d)",
		Directory:    dir,
		AppID:        "1688",
		StoreID:      "store-1688-default",
		TriggerKey:   "offer_edit_review",
		NotifyMobile: true,
		Trigger: TriggerSpec{
			Kind:         TriggerKindDelayedEvent,
			EventType:    "product_modified",
			FollowupDays: []int{7, 14},
		},
		Workflow: &WorkflowTargetSpec{
			Script: `result = call_tool("1688_review_conversion")`,
		},
	})
	if err != nil || !created {
		t.Fatalf("UpsertDeclarative(delayed_event): created=%v err=%v", created, err)
	}
	if followupSch.NextRunAt != 0 {
		t.Fatalf("expected NextRunAt=0 before any event arrives, got %d", followupSch.NextRunAt)
	}

	// Record product_modified event at currentNow -> schedules +7d and +14d!
	editTime := currentNow
	matched, err := svc.RecordDomainEvent(DomainEventInput{
		AppID:      "1688",
		StoreID:    "store-1688-default",
		EventType:  "product_modified",
		EntityID:   "offer-777",
		OccurredAt: editTime.UnixMilli(),
	})
	if err != nil || len(matched) != 1 {
		t.Fatalf("RecordDomainEvent: matched=%d err=%v", len(matched), err)
	}
	if len(matched[0].Trigger.PendingFireTimes) != 2 {
		t.Fatalf("expected 2 pending fire times (+7d, +14d), got %+v", matched[0].Trigger.PendingFireTimes)
	}

	// Advance clock to +7d and verify the +7d review fires AND +14d remains queued!
	clockMu.Lock()
	currentNow = editTime.Add(7*24*time.Hour + time.Minute)
	clockMu.Unlock()
	svc.tickOnce(context.Background())

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		host.mu.Lock()
		n := len(host.wfCalls)
		host.mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	gotFollowup, _ := svc.Get(followupSch.ID)
	if len(gotFollowup.Trigger.PendingFireTimes) != 1 {
		t.Fatalf("expected 1 remaining pending fire time (+14d) after +7d fired, got %+v", gotFollowup.Trigger.PendingFireTimes)
	}
	if gotFollowup.NextRunAt != editTime.Add(14*24*time.Hour).UnixMilli() {
		t.Fatalf("expected NextRunAt set to +14d, got %d", gotFollowup.NextRunAt)
	}

	// 3. Verify HTTP routes reject remote callers with 403.
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux, func(r *http.Request) bool { return r.Header.Get("X-Remote") == "1" })
	for _, path := range []string{"/api/hoxi/schedules/declarative", "/api/hoxi/schedules/events"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		req.Header.Set("X-Remote", "1")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for remote %s, got %d", path, w.Code)
		}
	}
}

func TestPreviewNextRunsBreaksOnZeroNextTime(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	emptyDelayed := TriggerSpec{
		Kind:         TriggerKindDelayedEvent,
		EventType:    "product_modified",
		FollowupDays: []int{7},
	}
	resEmpty := PreviewNextRuns(emptyDelayed, now, 5)
	if !resEmpty.Valid || len(resEmpty.NextRuns) != 0 {
		t.Fatalf("expected valid empty NextRuns for delayed_event without pending times, got %+v", resEmpty)
	}

	t1 := now.Add(24 * time.Hour).UnixMilli()
	t2 := now.Add(48 * time.Hour).UnixMilli()
	twoDelayed := TriggerSpec{
		Kind:             TriggerKindDelayedEvent,
		EventType:        "product_modified",
		FollowupDays:     []int{1, 2},
		PendingFireTimes: []int64{t1, t2},
	}
	resTwo := PreviewNextRuns(twoDelayed, now, 5)
	if !resTwo.Valid || len(resTwo.NextRuns) != 2 || resTwo.NextRuns[0] != t1 || resTwo.NextRuns[1] != t2 {
		t.Fatalf("expected exactly 2 NextRuns [%d, %d], got %+v", t1, t2, resTwo)
	}
}

func TestUpsertDeclarativeConcurrentNoDuplicatesAndRecordDomainEventRollback(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "schedules.json")
	host := &triggerWorkflowHost{}
	svc := NewService(storePath, filepath.Join(dir, "runs"), host)
	defer svc.Stop()

	// 1. 10 concurrent UpsertDeclarative calls for same (appId, storeId, triggerKey) produce 1 schedule.
	var createdCount atomic.Int32
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, created, err := svc.UpsertDeclarative(UpsertInput{
				Name:       "Concurrent Trigger",
				Directory:  dir,
				AppID:      "demo",
				StoreID:    "store-conc",
				TriggerKey: "unique_key",
				Execution:  ExecutionSpec{Mode: "plan"},
				Trigger: TriggerSpec{
					Kind:         TriggerKindDelayedEvent,
					EventType:    "item_changed",
					FollowupDays: []int{7},
				},
				Workflow: &WorkflowTargetSpec{Script: `result = {"ok": True}`},
			})
			if err != nil {
				t.Errorf("UpsertDeclarative(%d): %v", idx, err)
				return
			}
			if created {
				createdCount.Add(1)
			}
		}(i)
	}
	wg.Wait()

	all := svc.List("", "")
	if len(all) != 1 || createdCount.Load() != 1 {
		t.Fatalf("expected exactly 1 schedule and 1 created=true, got schedules=%d created=%d", len(all), createdCount.Load())
	}

	// 2. Verify Mode="plan" propagates to DurableWorkflowInput and SessionID is recorded on RunRecord & Schedule.
	if _, err := svc.RunNow(all[0].ID); err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if latest, ok := svc.Get(all[0].ID); ok && !latest.Running && latest.LastOutcome != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	host.mu.Lock()
	if len(host.wfCalls) != 1 || host.wfCalls[0].Mode != "plan" {
		t.Fatalf("expected DurableWorkflowInput.Mode='plan', got %+v", host.wfCalls)
	}
	host.mu.Unlock()
	gotSch, _ := svc.Get(all[0].ID)
	if gotSch.LastSessionID != "ses_wf_created" {
		t.Fatalf("expected Schedule.LastSessionID='ses_wf_created', got %q", gotSch.LastSessionID)
	}
	runs, _ := svc.History(all[0].ID)
	if len(runs) == 0 || runs[0].SessionID != "ses_wf_created" {
		t.Fatalf("expected RunRecord.SessionID='ses_wf_created', got %+v", runs)
	}

	// 3. RecordDomainEvent rolls back in-memory mutations when saveSnapshot fails!
	_ = os.Remove(storePath)
	if err := os.Mkdir(storePath, 0o700); err != nil {
		t.Fatal(err)
	}
	before, _ := svc.Get(all[0].ID)
	if _, err := svc.RecordDomainEvent(DomainEventInput{
		AppID: "demo", StoreID: "store-conc", EventType: "item_changed", EntityID: "ent_fail",
	}); err == nil {
		t.Fatal("expected persist error from RecordDomainEvent when store path is a directory")
	}
	after, _ := svc.Get(all[0].ID)
	if len(after.Trigger.PendingFireTimes) != len(before.Trigger.PendingFireTimes) || after.NextRunAt != before.NextRunAt {
		t.Fatalf("expected RecordDomainEvent rollback on persist error: before=%+v after=%+v", before.Trigger, after.Trigger)
	}
}
