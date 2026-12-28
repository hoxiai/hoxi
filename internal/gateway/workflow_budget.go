package gateway

import (
	"sync"
	"time"
)

type workflowExecBudget struct {
	mu          sync.Mutex
	limit       time.Duration
	remaining   time.Duration
	started     bool
	activeSince time.Time
	pausedCount int
	stopped     bool
	expired     bool
	timer       *time.Timer
	onExpire    func()
}

func newWorkflowExecBudget(limit time.Duration, onExpire func()) *workflowExecBudget {
	return &workflowExecBudget{
		limit:     limit,
		remaining: limit,
		onExpire:  onExpire,
	}
}

func (b *workflowExecBudget) Start() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.started || b.stopped {
		return
	}
	b.started = true
	if b.remaining <= 0 {
		b.expireLocked()
		return
	}
	if b.pausedCount == 0 {
		b.activeSince = time.Now()
		b.timer = time.AfterFunc(b.remaining, b.onTimer)
	}
}

func (b *workflowExecBudget) Pause() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		return
	}
	b.pausedCount++
	if b.pausedCount == 1 && b.started {
		if b.timer != nil {
			b.timer.Stop()
			b.timer = nil
		}
		if elapsed := time.Since(b.activeSince); elapsed > 0 {
			b.remaining -= elapsed
			if b.remaining < 0 {
				b.remaining = 0
			}
		}
	}
}

func (b *workflowExecBudget) Resume() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped || b.pausedCount == 0 {
		return
	}
	b.pausedCount--
	if b.pausedCount == 0 && b.started {
		if b.remaining <= 0 {
			b.expireLocked()
			return
		}
		b.activeSince = time.Now()
		b.timer = time.AfterFunc(b.remaining, b.onTimer)
	}
}

func (b *workflowExecBudget) Stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped = true
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
}

func (b *workflowExecBudget) TimedOut() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.expired
}

func (b *workflowExecBudget) onTimer() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped || b.pausedCount > 0 {
		return
	}
	b.expireLocked()
}

func (b *workflowExecBudget) expireLocked() {
	if b.stopped {
		return
	}
	b.stopped = true
	b.expired = true
	b.remaining = 0
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	if b.onExpire != nil {
		go b.onExpire()
	}
}
