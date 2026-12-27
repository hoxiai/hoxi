package scheduler

import (
	"context"
	"time"
)

// PrepareForRestart pauses new scheduled triggers, waits briefly (bounded by
// ctx, up to 3s) for any active scheduled run to finish cleanly, and persists
// any still-running schedule as interrupted with its NextRunAt intact so the
// next Hoxi boot recovers smoothly.
func (s *Service) PrepareForRestart(ctx context.Context) {
	if s == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.loopMu.Lock()
	cancel := s.loopCancel
	done := s.loopDone
	s.loopCancel = nil
	s.loopDone = nil
	s.loopMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
	if done != nil {
		<-done
	}

	waitDone := make(chan struct{})
	go func() {
		s.execWG.Wait()
		close(waitDone)
	}()

	grace := 3 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem < grace {
			grace = rem
		}
	}
	if grace > 0 {
		select {
		case <-waitDone:
			return
		case <-ctx.Done():
		case <-time.After(grace):
		}
	}

	now := s.now()
	nowMs := now.UnixMilli()
	s.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.running))
	for _, fn := range s.running {
		if fn != nil {
			cancels = append(cancels, fn)
		}
	}
	changed := false
	for id, sch := range s.schedules {
		if sch.Running {
			sch.Running = false
			sch.LastOutcome = StatusInterrupted
			sch.LastError = "interrupted by graceful restart"
			sch.UpdatedAt = nowMs
			if sch.Enabled && sch.NextRunAt <= 0 {
				if next, err := NextFireTime(sch.Trigger, now); err == nil {
					sch.NextRunAt = next.UnixMilli()
				}
			}
			s.schedules[id] = sch
			changed = true
		}
	}
	var seq uint64
	var doc storeDoc
	if changed {
		seq, doc = s.snapshotLocked()
	}
	s.mu.Unlock()

	if changed && s.store != nil {
		_ = s.store.saveSnapshot(seq, doc)
	}
	for _, fn := range cancels {
		fn()
	}
}
