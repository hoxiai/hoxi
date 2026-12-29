package scheduler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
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
func (h *triggerWorkflowHost) SessionExists(string) (bool, string)               { return false, "" }
func (h *triggerWorkflowHost) IsSessionBusy(string) bool                         { return false }
func (h *triggerWorkflowHost) CreateSession(context.Context, CreateSessionInput) (string, error) {
	return "ses_wf", nil
}
func (h *triggerWorkflowHost) RunTurn(context.Context, string, RunTurnInput) (string, error) {
	return "OK", nil
}
func (h *triggerWorkflowHost) AbortSession(string)       {}
func (h *triggerWorkflowHost) Notify(string, string, string) {}
func (h *triggerWorkflowHost) BroadcastUpdated(string)   {}

func (h *triggerWorkflowHost) RunDurableWorkflow(_ context.Context, req DurableWorkflowInput) (DurableWorkflowResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.wfCalls = append(h.wfCalls, req)
	st := h.wfStatus
	if st == "" {
		st = StatusOK
	}
	return DurableWorkflowResult{
		RunID:   "wfr_test_1",
		Status:  st,
		Summary: firstNonEmpty(h.wfSummary, "synced 12 offers"),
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
