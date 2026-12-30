package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/scheduler"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/workflow"
	"github.com/hoxiai/hoxi/internal/worktree"
)

type scheduledStoreFixture struct {
	stubDerivedExt
	runner *runner.Service
}

func (s *scheduledStoreFixture) PrepareScheduledSession(app, store, dir, id string, fresh bool) error {
	if app != "1688" || store != "store-1688-sched" {
		return scheduler.ErrInvalidSchedule
	}
	if fresh {
		return s.runner.BindSessionAutonomyScope(id, runner.AutonomySessionScope{AppID: app, StoreID: store})
	}
	return nil
}

func TestGatewaySchedulerDeclarativeTriggerRunsDurableWorkflowWithStoreLock(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)
	ws := t.TempDir()

	runnerSvc := runner.NewService(ws, worktree.NewManager(ws), statusbar.NewTracker(), filepath.Join(home, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)

	gw := NewExtensionTestGateway(ws, runnerSvc, nil)
	gw.AttachExtension(&scheduledStoreFixture{runner: runnerSvc})
	gw.SetWSBaseURL("ws://127.0.0.1:5491")
	gw.SetGatewayToken("tok_sched_wf")
	gw.initDurableWorkflows()
	t.Cleanup(gw.closeDurableWorkflows)
	gw.scheduler = newGatewaySchedulerService(gw)
	t.Cleanup(gw.StopScheduler)
	gw.scheduler.RegisterRoutes(gw.mux, isRemoteRequest)

	// 1. Register declarative trigger via HTTP endpoint.
	declBody, _ := json.Marshal(scheduler.UpsertInput{
		Name:         "Daily 1688 Store Health Check",
		Directory:    ws,
		AppID:        "1688",
		StoreID:      "store-1688-sched",
		TriggerKey:   "daily_health_check",
		NotifyMobile: true,
		Trigger: scheduler.TriggerSpec{
			Kind:         scheduler.TriggerKindDelayedEvent,
			EventType:    "product_modified",
			FollowupDays: []int{7, 14},
		},
		Workflow: &scheduler.WorkflowTargetSpec{
			Script: `result = {"checked": True, "entity": args.get("lastEntityId", "")}`,
		},
	})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5491/api/hoxi/schedules/declarative", strings.NewReader(string(declBody)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	gw.mux.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("declarative register HTTP %d: %s", w.Code, w.Body.String())
	}
	var declResp struct {
		OK       bool               `json:"ok"`
		Created  bool               `json:"created"`
		Schedule scheduler.Schedule `json:"schedule"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &declResp); err != nil || !declResp.OK || declResp.Schedule.ID == "" {
		t.Fatalf("invalid declarative response: %s", w.Body.String())
	}

	// 2. Post product_modified domain event -> updates workflow args & schedules +7d/+14d.
	evBody, _ := json.Marshal(scheduler.DomainEventInput{
		AppID:     "1688",
		StoreID:   "store-1688-sched",
		EventType: "product_modified",
		EntityID:  "offer-888",
	})
	evReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5491/api/hoxi/schedules/events", strings.NewReader(string(evBody)))
	evReq.Header.Set("Content-Type", "application/json")
	evW := httptest.NewRecorder()
	gw.mux.ServeHTTP(evW, evReq)
	if evW.Code != http.StatusOK || !strings.Contains(evW.Body.String(), `"matched":1`) {
		t.Fatalf("domain event HTTP %d: %s", evW.Code, evW.Body.String())
	}

	// 3. Verify Store Lock contention skips cleanly when foreground holds the store profile lock!
	fgLock, err := gw.StoreLockManager().Acquire(context.Background(), "1688", "store-1688-sched", "fg_chat", "foreground", "user session")
	if err != nil {
		t.Fatalf("Acquire fg lock: %v", err)
	}
	shortCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	host := &gatewaySchedulerHost{g: gw}
	busyRes, busyErr := host.RunDurableWorkflow(shortCtx, scheduler.DurableWorkflowInput{
		ScheduleID: declResp.Schedule.ID,
		Directory:  ws,
		AppID:      "1688",
		StoreID:    "store-1688-sched",
		Script:     `result = {"checked": True}`,
	})
	cancel()
	if busyErr != nil || busyRes.Status != scheduler.StatusSkippedBusy {
		t.Fatalf("expected StatusSkippedBusy under store lock contention, got res=%+v err=%v", busyRes, busyErr)
	}
	if run, ok := gw.DurableWorkflowStore().Get(busyRes.RunID); !ok || !run.Status.IsTerminal() || run.CompletedAt == 0 {
		t.Errorf("skipped workflow left resumable: %s", run.Status)
	}
	if plan := gw.DurableWorkflowStore().PlanStartupRecovery(); len(plan.ResumableRunIDs) != 0 {
		t.Errorf("skipped workflow in startup plan: %v", plan.ResumableRunIDs)
	}
	stopped, stop := context.WithCancel(t.Context())
	stop()
	interrupted, err := host.RunDurableWorkflow(stopped, scheduler.DurableWorkflowInput{
		ScheduleID: declResp.Schedule.ID, SessionID: busyRes.SessionID, Directory: ws,
		AppID: "1688", StoreID: "store-1688-sched", Script: `result = False`,
	})
	if err != nil || interrupted.Status != scheduler.StatusInterrupted {
		t.Errorf("stop should not count as failure: %+v %v", interrupted, err)
	}
	fgLock.Release()

	// 4. Trigger RunNow via scheduler -> runs Durable Workflow to completion!
	if _, err := gw.scheduler.RunNow(declResp.Schedule.ID); err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	deadline := time.Now().Add(8 * time.Second)
	var finalSch scheduler.Schedule
	for time.Now().Before(deadline) {
		if latest, ok := gw.scheduler.Get(declResp.Schedule.ID); ok && !latest.Running && latest.LastOutcome != "" {
			finalSch = latest
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if finalSch.LastOutcome != scheduler.StatusOK {
		t.Fatalf("expected declarative workflow trigger outcome=ok, got %+v", finalSch)
	}
	if !strings.Contains(finalSch.LastSummary, "offer-888") {
		t.Fatalf("expected domain event entityId offer-888 propagated into workflow result, got %q", finalSch.LastSummary)
	}
	if finalSch.LastSessionID == "" {
		t.Fatalf("expected created sessionID recorded on schedule.LastSessionID, got empty")
	}
	runs, err := gw.scheduler.History(declResp.Schedule.ID)
	if err != nil || len(runs) == 0 || runs[0].SessionID != finalSch.LastSessionID {
		t.Fatalf("expected RunRecord.SessionID=%q recorded in history, got %+v (err=%v)", finalSch.LastSessionID, runs, err)
	}

	// 5. Verify Execution.Mode ("plan") is forwarded into RunDurableWorkflow and created session.
	planRes, planErr := host.RunDurableWorkflow(context.Background(), scheduler.DurableWorkflowInput{
		ScheduleID: declResp.Schedule.ID,
		Directory:  ws,
		Mode:       "plan",
		AppID:      "1688",
		StoreID:    "store-1688-sched",
		Script:     `result = {"modeCheck": True}`,
	})
	if planErr != nil || planRes.Status != scheduler.StatusOK || planRes.SessionID == "" {
		t.Fatalf("expected plan-mode durable workflow to succeed with SessionID, got res=%+v err=%v", planRes, planErr)
	}
	planSess, ok := runnerSvc.Store().Meta(planRes.SessionID)
	if !ok || planSess.Mode != "plan" {
		t.Fatalf("expected created session mode='plan', got ok=%v meta=%+v", ok, planSess)
	}
	if scope, ok := runnerSvc.SessionAutonomyScope(planRes.SessionID); !ok || scope.StoreID != "store-1688-sched" {
		t.Errorf("new workflow session not bound: %+v", scope)
	}
	// Recovery must revalidate the persisted target, not silently take the
	// session's new store after locking the old one.
	queued, err := gw.createDurableWorkflow(workflow.CreateRunInput{
		ScheduleID: declResp.Schedule.ID, SessionID: planRes.SessionID, Directory: ws,
		AppID: "1688", StoreID: "store-1688-sched", Script: `result = 'wrong store'`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := runnerSvc.BindSessionAutonomyScope(planRes.SessionID, runner.AutonomySessionScope{AppID: "1688", StoreID: "other"}); err != nil {
		t.Fatal(err)
	}
	resumed, err := gw.ResumeDurableWorkflow(t.Context(), queued.ID, true)
	if err != nil || resumed.Status != workflow.StatusFailed || resumed.Result != nil {
		t.Fatalf("rebound session executed: %+v %v", resumed, err)
	}
}
