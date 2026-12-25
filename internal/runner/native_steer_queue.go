package runner

import (
	"context"
	"fmt"
	"strings"
	"sync"
)

const (
	SteerModeInterrupt = "interrupt"
	SteerModeAppend    = "append"
)

func normalizeSteerMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", SteerModeInterrupt:
		return "", nil
	case SteerModeAppend:
		return SteerModeAppend, nil
	default:
		return "", fmt.Errorf("unsupported steerMode %q (expected %q or %q)", raw, SteerModeInterrupt, SteerModeAppend)
	}
}

var closedSteerNotifyCh = func() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

// NativeSteerItem represents one queued user steering turn (text + optional media
// and optional live mode/model/effort overrides) delivered to the running
// in-process NativeEngine at the next safe interruption boundary.
type NativeSteerItem struct {
	UserMsgID       string
	Prompt          string
	Blocks          []NativeContentBlock
	NonInterrupting bool
	Mode            string
	ProviderID      string
	ModelID         string
	Effort          string
	ExplicitMode    bool
	ExplicitModel   bool
	PrevMode        string
	PrevProviderID  string
	PrevModelID     string
	PrevLedger      *InflightTurnEntry
}

type steerRecallResult struct {
	Removed       NativeSteerItem
	Remaining     []string
	WasTail       bool
	Found         bool
	RollbackMode  bool
	RollbackModel bool
}

type nativeSteerQueue struct {
	mu              sync.Mutex
	emitMu          sync.Mutex
	items           []NativeSteerItem
	notify          chan struct{}
	closed          bool
	inFlightPushes  int
	pushDoneCh      chan struct{}
	droppedUserIDs  []string
	needsClearEmit  bool
	pendingMode     string
	pendingProvider string
	pendingModel    string
	pendingEffort   string
}

func cloneLedgerEntryPtr(src *InflightTurnEntry) *InflightTurnEntry {
	if src == nil {
		return nil
	}
	cp := *src
	return &cp
}

func (q *nativeSteerQueue) Push(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	return q.PushItem(NativeSteerItem{
		Prompt: trimmed,
		Blocks: []NativeContentBlock{{Type: "text", Text: trimmed}},
	})
}

func (q *nativeSteerQueue) hasInterruptLocked() bool {
	for _, it := range q.items {
		if !it.NonInterrupting {
			return true
		}
	}
	return false
}

func (q *nativeSteerQueue) PushItem(item NativeSteerItem) bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return false
	}
	q.items = append(q.items, item)
	if !item.NonInterrupting && q.notify != nil {
		close(q.notify)
		q.notify = nil
	}
	q.mu.Unlock()
	return true
}

// HasPending reports whether any preemptive (interrupting) steer item is queued.
// Non-interrupting append items intentionally return false here so active LLM
// streams, running tools, and subagents finish their current step cleanly before
// draining at the next step boundary.
func (q *nativeSteerQueue) HasPending() bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.hasInterruptLocked()
}

// HasAnyPending reports whether any steer or non-interrupting append item is waiting.
func (q *nativeSteerQueue) HasAnyPending() bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items) > 0
}

func (q *nativeSteerQueue) NotifyCh() <-chan struct{} {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.hasInterruptLocked() {
		return closedSteerNotifyCh
	}
	if q.notify == nil {
		q.notify = make(chan struct{})
	}
	return q.notify
}

func (q *nativeSteerQueue) DrainItems() []NativeSteerItem {
	q.mu.Lock()
	out := q.items
	q.items = nil
	for _, it := range out {
		if m := strings.TrimSpace(it.Mode); m != "" {
			q.pendingMode = m
		}
		if p := strings.TrimSpace(it.ProviderID); p != "" {
			q.pendingProvider = p
		}
		if m := strings.TrimSpace(it.ModelID); m != "" {
			q.pendingModel = m
		}
		if e := strings.TrimSpace(it.Effort); e != "" {
			q.pendingEffort = e
		}
	}
	q.mu.Unlock()
	return out
}

func (q *nativeSteerQueue) TakeConfig() (mode, providerID, modelID, effort string) {
	if q == nil {
		return "", "", "", ""
	}
	q.mu.Lock()
	mode, providerID, modelID, effort = q.pendingMode, q.pendingProvider, q.pendingModel, q.pendingEffort
	q.pendingMode, q.pendingProvider, q.pendingModel, q.pendingEffort = "", "", "", ""
	q.mu.Unlock()
	return mode, providerID, modelID, effort
}

func (q *nativeSteerQueue) Drain() []string {
	return nativeSteerTexts(q.DrainItems())
}

func nativeSteerTexts(items []NativeSteerItem) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if strings.TrimSpace(it.Prompt) != "" {
			out = append(out, strings.TrimSpace(it.Prompt))
		}
	}
	return out
}

func (q *nativeSteerQueue) pendingMessageIDsLocked() []string {
	if len(q.items) == 0 {
		return nil
	}
	out := make([]string, 0, len(q.items))
	for _, it := range q.items {
		if id := strings.TrimSpace(it.UserMsgID); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// PendingMessageIDs returns a snapshot of user message IDs still waiting in the
// steer queue (not yet consumed by the running engine).
func (q *nativeSteerQueue) PendingMessageIDs() []string {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.pendingMessageIDsLocked()
}

// RemoveByMsgIDDetailed atomically removes a still-pending steer item by user
// message ID. Because DrainItems pops q.items under the same mutex, recall is
// strictly serialized against engine consumption: either recall wins before
// drain, or drain wins and Found is false.
//
// When a non-tail steer item is recalled, its rollback metadata is spliced onto
// subsequent items: any following items that did not explicitly set mode or
// model have their inherited mode/model rolled back to the recalled item's
// pre-steer values, and RollbackMode/RollbackModel report whether session
// metadata/ledger must also roll back.
func (q *nativeSteerQueue) RemoveByMsgIDDetailed(msgID string) steerRecallResult {
	if q == nil {
		return steerRecallResult{}
	}
	target := strings.TrimSpace(msgID)
	if target == "" {
		return steerRecallResult{Remaining: q.PendingMessageIDs()}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	idx := -1
	for i := range q.items {
		if strings.TrimSpace(q.items[i].UserMsgID) == target {
			idx = i
			break
		}
	}
	if idx < 0 {
		return steerRecallResult{Remaining: q.pendingMessageIDsLocked()}
	}
	removed := q.items[idx]
	wasTail := idx == len(q.items)-1
	rollbackMode := wasTail && removed.ExplicitMode
	rollbackModel := wasTail
	if !wasTail {
		q.items[idx+1].PrevLedger = removed.PrevLedger

		if removed.ExplicitMode {
			modeOverriddenLater := false
			for i := idx + 1; i < len(q.items); i++ {
				if q.items[i].ExplicitMode {
					q.items[i].PrevMode = removed.PrevMode
					modeOverriddenLater = true
					break
				}
				q.items[i].Mode = removed.PrevMode
				q.items[i].PrevMode = removed.PrevMode
				if i+1 < len(q.items) && q.items[i+1].PrevLedger != nil {
					cp := cloneLedgerEntryPtr(q.items[i+1].PrevLedger)
					if removed.PrevMode != "" {
						cp.Mode = removed.PrevMode
					}
					q.items[i+1].PrevLedger = cp
				}
			}
			rollbackMode = !modeOverriddenLater
		} else {
			rollbackMode = false
		}

		modelOverriddenLater := false
		for i := idx + 1; i < len(q.items); i++ {
			if q.items[i].ExplicitModel {
				q.items[i].PrevProviderID = removed.PrevProviderID
				q.items[i].PrevModelID = removed.PrevModelID
				modelOverriddenLater = true
				break
			}
			q.items[i].ProviderID = removed.PrevProviderID
			q.items[i].ModelID = removed.PrevModelID
			q.items[i].PrevProviderID = removed.PrevProviderID
			q.items[i].PrevModelID = removed.PrevModelID
			if i+1 < len(q.items) && q.items[i+1].PrevLedger != nil {
				cp := cloneLedgerEntryPtr(q.items[i+1].PrevLedger)
				cp.ProviderID = removed.PrevProviderID
				cp.ModelID = removed.PrevModelID
				q.items[i+1].PrevLedger = cp
			}
		}
		rollbackModel = !modelOverriddenLater
	}
	q.items = append(q.items[:idx], q.items[idx+1:]...)
	return steerRecallResult{
		Removed:       removed,
		Remaining:     q.pendingMessageIDsLocked(),
		WasTail:       wasTail,
		Found:         true,
		RollbackMode:  rollbackMode,
		RollbackModel: rollbackModel,
	}
}

// RemoveByMsgID is a convenience wrapper around RemoveByMsgIDDetailed.
func (q *nativeSteerQueue) RemoveByMsgID(msgID string) (removed NativeSteerItem, remaining []string, wasTail bool, ok bool) {
	res := q.RemoveByMsgIDDetailed(msgID)
	return res.Removed, res.Remaining, res.WasTail, res.Found
}

// ClearPending closes the queue and drops any unconsumed steer items.
func (q *nativeSteerQueue) ClearPending() bool {
	return q.CloseAndClear()
}

func (q *nativeSteerQueue) IsClosed() bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	closed := q.closed
	q.mu.Unlock()
	return closed
}

// BeginPush reserves an in-flight steer submission slot before mutating store
// or ledger state. Returns false if the turn has already closed its steer queue
// for completion so the caller falls through to launching a fresh turn.
func (q *nativeSteerQueue) BeginPush() bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return false
	}
	q.inFlightPushes++
	q.mu.Unlock()
	return true
}

func (q *nativeSteerQueue) EndPush() {
	if q == nil {
		return
	}
	q.mu.Lock()
	if q.inFlightPushes > 0 {
		q.inFlightPushes--
		if q.inFlightPushes == 0 && q.pushDoneCh != nil {
			close(q.pushDoneCh)
			q.pushDoneCh = nil
		}
	}
	q.mu.Unlock()
}

// CommitPush enqueues item and releases the caller's BeginPush reservation.
func (q *nativeSteerQueue) CommitPush(item NativeSteerItem) bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	accepted := !q.closed
	if accepted {
		q.items = append(q.items, item)
		if !item.NonInterrupting && q.notify != nil {
			close(q.notify)
			q.notify = nil
		}
	}
	if q.inFlightPushes > 0 {
		q.inFlightPushes--
		if q.inFlightPushes == 0 && q.pushDoneCh != nil {
			close(q.pushDoneCh)
			q.pushDoneCh = nil
		}
	}
	q.mu.Unlock()
	return accepted
}

// TryCloseForFinish waits for any in-flight steer submissions to settle, then
// atomically closes the queue if empty. Returns false when pending items exist
// so the turn continues and executes them instead of dropping them at finish.
func (q *nativeSteerQueue) TryCloseForFinish(ctx context.Context) bool {
	if q == nil {
		return true
	}
	for {
		q.mu.Lock()
		if q.closed {
			q.mu.Unlock()
			return true
		}
		if len(q.items) > 0 {
			q.mu.Unlock()
			return false
		}
		if q.inFlightPushes > 0 {
			if q.pushDoneCh == nil {
				q.pushDoneCh = make(chan struct{})
			}
			ch := q.pushDoneCh
			q.mu.Unlock()
			select {
			case <-ch:
			case <-ctx.Done():
				q.CloseAndClear()
				return true
			}
			continue
		}
		q.closed = true
		q.mu.Unlock()
		return true
	}
}

// CloseAndClear immediately closes the queue and drops any unconsumed steer
// items (used on turn abort, error, or final defer cleanup), recording dropped
// user message IDs so turn teardown can clear their task-ledger entries.
func (q *nativeSteerQueue) CloseAndClear() bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	q.closed = true
	had := len(q.items) > 0
	if had {
		q.needsClearEmit = true
	}
	for _, it := range q.items {
		if id := strings.TrimSpace(it.UserMsgID); id != "" {
			q.droppedUserIDs = append(q.droppedUserIDs, id)
		}
	}
	q.items = nil
	if q.pushDoneCh != nil {
		close(q.pushDoneCh)
		q.pushDoneCh = nil
	}
	q.mu.Unlock()
	return had
}

func (q *nativeSteerQueue) snapshotPendingIDsForEmit() []string {
	if q == nil {
		return []string{}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		q.needsClearEmit = false
		return []string{}
	}
	out := make([]string, 0, len(q.items))
	for _, it := range q.items {
		if id := strings.TrimSpace(it.UserMsgID); id != "" {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		q.needsClearEmit = false
	}
	return out
}

func (q *nativeSteerQueue) consumeClearEmit() bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.needsClearEmit || len(q.items) > 0 {
		return false
	}
	q.needsClearEmit = false
	return true
}

// DroppedUserMsgIDs returns a copy of user message IDs dropped by CloseAndClear.
func (q *nativeSteerQueue) DroppedUserMsgIDs() []string {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.droppedUserIDs) == 0 {
		return nil
	}
	out := make([]string, len(q.droppedUserIDs))
	copy(out, q.droppedUserIDs)
	return out
}
