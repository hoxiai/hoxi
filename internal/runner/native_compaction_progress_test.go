package runner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type progressNativeEngine struct {
	usageNativeEngine
	resume chan struct{}
}

func (e *progressNativeEngine) RunTurn(ctx context.Context, req NativeTurnRequest) error {
	for _, request := range []int{2, 0} {
		req.Emit(NativeEvent{Kind: NativeEventCompactionProgress, Metadata: map[string]any{"request": request}})
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-e.resume:
		}
	}
	return nil
}

func TestNativeCompactionProgressSnapshotAndClear(t *testing.T) {
	root := t.TempDir()
	svc := NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	defer svc.CloseAll()
	engine := &progressNativeEngine{resume: make(chan struct{}, 2)}
	svc.SetNativeEngine(engine)
	rec := SessionRecord{ID: "ses_nat_compact", Runtime: "native", ProjectDir: root, WorktreePath: root}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	ch, unsub := svc.Subscribe(rec.ID)
	defer unsub()
	if err := svc.startNativeTurn(rec, "build", "model", "", "", "continue",
		MessageInfo{ID: "msg_user", SessionID: rec.ID, Role: "user"}, nil, "msg_assistant"); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	var started, cleared bool
	for {
		select {
		case evt := <-ch:
			if evt.Type == "session.idle" {
				if !cleared || len(svc.compactingSessions()) != 0 {
					t.Fatal("compaction must clear before the turn ends")
				}
				return
			}
			if evt.Type != "session.status" || evt.Properties["turnStartedAt"] == nil {
				continue
			}
			st := evt.Properties["status"].(SessionStatus)
			if st.Type != "busy" || (!started && st.CompactionRequest == 0) {
				continue
			}
			frame := svc.statusSnapshotFrame()
			if !started {
				if st.CompactionRequest != 2 || !strings.Contains(frame, `"compacting":{"ses_nat_compact":2}`) {
					t.Fatalf("missing live compaction: %+v %s", st, frame)
				}
				started = true
			} else {
				if st.CompactionRequest != 0 || !strings.Contains(frame, `"compacting":{}`) {
					t.Fatalf("stale compaction: %+v %s", st, frame)
				}
				cleared = true
			}
			engine.resume <- struct{}{}
		case <-deadline:
			t.Fatal("timed out waiting for progress")
		}
	}
}

type compactionRetryEngine struct {
	usageNativeEngine
	resume chan struct{}
}

func (e *compactionRetryEngine) RunTurn(ctx context.Context, req NativeTurnRequest) error {
	steps := []NativeEvent{
		{Kind: NativeEventCompactionProgress, Metadata: map[string]any{"request": 2}},
		{Kind: NativeEventStepRetryDone},
		{Kind: NativeEventContextCompacted, Text: "summary"},
	}
	for _, ev := range steps {
		req.Emit(ev)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-e.resume:
		}
	}
	return nil
}

func TestNativeCompactionPreservedAcrossRetryDoneAndClearedOnCompacted(t *testing.T) {
	root := t.TempDir()
	svc := NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	defer svc.CloseAll()
	engine := &compactionRetryEngine{resume: make(chan struct{}, 3)}
	svc.SetNativeEngine(engine)
	rec := SessionRecord{ID: "ses_nat_compact_retry", Runtime: "native", ProjectDir: root, WorktreePath: root}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	ch, unsub := svc.Subscribe(rec.ID)
	defer unsub()
	if err := svc.startNativeTurn(rec, "build", "model", "", "", "continue",
		MessageInfo{ID: "msg_user", SessionID: rec.ID, Role: "user"}, nil, "msg_assistant"); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	step := 0
	for {
		select {
		case evt := <-ch:
			if evt.Type == "session.idle" {
				if step != 3 || len(svc.compactingSessions()) != 0 {
					t.Fatalf("unexpected compaction state at idle: step=%d compacting=%v", step, svc.compactingSessions())
				}
				return
			}
			if evt.Type != "session.status" {
				continue
			}
			st, ok := evt.Properties["status"].(SessionStatus)
			if !ok || st.Type != "busy" {
				continue
			}
			switch step {
			case 0:
				if st.CompactionRequest == 2 {
					step = 1
					engine.resume <- struct{}{}
				}
			case 1:
				if evt.Properties["turnStartedAt"] == nil {
					if st.CompactionRequest != 2 {
						t.Fatalf("step retry done cleared live compactionRequest: %+v", st)
					}
					step = 2
					engine.resume <- struct{}{}
				}
			case 2:
				if st.CompactionRequest == 0 && len(svc.compactingSessions()) == 0 {
					step = 3
					engine.resume <- struct{}{}
				}
			}
		case <-deadline:
			t.Fatalf("timed out at step %d", step)
		}
	}
}
