package scheduler

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	defaultDataStaleCheckMinutes = 60
	maxFollowupDays              = 365
	maxPendingFireTimes          = 64
)

func triggersEqual(a, b TriggerSpec) bool {
	if a.Kind != b.Kind ||
		a.Cron != b.Cron ||
		a.IntervalMinutes != b.IntervalMinutes ||
		a.Timezone != b.Timezone ||
		a.Misfire != b.Misfire ||
		a.StaleAfterHours != b.StaleAfterHours ||
		a.CheckIntervalMinutes != b.CheckIntervalMinutes ||
		a.EventType != b.EventType {
		return false
	}
	if len(a.FollowupDays) != len(b.FollowupDays) {
		return false
	}
	for i := range a.FollowupDays {
		if a.FollowupDays[i] != b.FollowupDays[i] {
			return false
		}
	}
	return true
}

func validateConditionTrigger(spec TriggerSpec) error {
	switch spec.Kind {
	case TriggerKindDataStale:
		if spec.StaleAfterHours < 1 || spec.StaleAfterHours > 24*90 {
			return fmt.Errorf("staleAfterHours must be between 1 and %d", 24*90)
		}
		if spec.CheckIntervalMinutes != 0 && (spec.CheckIntervalMinutes < MinIntervalMinutes || spec.CheckIntervalMinutes > MaxIntervalMinutes) {
			return fmt.Errorf("checkIntervalMinutes must be between %d and %d", MinIntervalMinutes, MaxIntervalMinutes)
		}
		return nil
	case TriggerKindDelayedEvent:
		if strings.TrimSpace(spec.EventType) == "" {
			return errors.New("eventType is required for delayed_event trigger")
		}
		if len(spec.FollowupDays) == 0 {
			return errors.New("followupDays is required for delayed_event trigger")
		}
		for _, d := range spec.FollowupDays {
			if d < 0 || d > maxFollowupDays {
				return fmt.Errorf("followupDays entries must be between 0 and %d", maxFollowupDays)
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported trigger kind %q", spec.Kind)
	}
}

func nextConditionFireTime(spec TriggerSpec, after time.Time) (time.Time, bool, error) {
	loc, err := resolveLocation(spec.Timezone)
	if err != nil {
		return time.Time{}, false, err
	}
	switch spec.Kind {
	case TriggerKindDataStale:
		staleDur := time.Duration(spec.StaleAfterHours) * time.Hour
		checkMin := spec.CheckIntervalMinutes
		if checkMin <= 0 {
			checkMin = defaultDataStaleCheckMinutes
		}
		checkDur := time.Duration(checkMin) * time.Minute
		if spec.LastDataSyncAt > 0 {
			staleAt := time.UnixMilli(spec.LastDataSyncAt).In(loc).Add(staleDur)
			if staleAt.After(after) {
				return staleAt, true, nil
			}
		}
		return after.In(loc).Truncate(time.Second).Add(checkDur), true, nil

	case TriggerKindDelayedEvent:
		afterMs := after.UnixMilli()
		var earliest int64
		for _, ts := range spec.PendingFireTimes {
			if ts > afterMs && (earliest == 0 || ts < earliest) {
				earliest = ts
			}
		}
		if earliest == 0 {
			return time.Time{}, false, nil
		}
		return time.UnixMilli(earliest).In(loc), true, nil

	default:
		return time.Time{}, false, fmt.Errorf("unsupported trigger kind %q", spec.Kind)
	}
}

// isDataStaleDueNow checks whether a data_stale trigger is genuinely stale at now.
func isDataStaleDueNow(spec TriggerSpec, now time.Time) bool {
	if spec.Kind != TriggerKindDataStale {
		return true
	}
	if spec.LastDataSyncAt <= 0 {
		return true
	}
	staleAt := time.UnixMilli(spec.LastDataSyncAt).Add(time.Duration(spec.StaleAfterHours) * time.Hour)
	return !now.Before(staleAt)
}

func advanceTriggerAfterFire(spec *TriggerSpec, now time.Time) (int64, error) {
	if spec == nil {
		return 0, errors.New("nil trigger")
	}
	switch spec.Kind {
	case TriggerKindDelayedEvent:
		nowMs := now.UnixMilli()
		remaining := make([]int64, 0, len(spec.PendingFireTimes))
		for _, ts := range spec.PendingFireTimes {
			if ts > nowMs {
				remaining = append(remaining, ts)
			}
		}
		sort.Slice(remaining, func(i, j int) bool { return remaining[i] < remaining[j] })
		spec.PendingFireTimes = remaining
		if len(remaining) == 0 {
			return 0, nil
		}
		return remaining[0], nil
	case TriggerKindDataStale:
		checkMin := spec.CheckIntervalMinutes
		if checkMin <= 0 {
			checkMin = defaultDataStaleCheckMinutes
		}
		return now.Truncate(time.Second).Add(time.Duration(checkMin) * time.Minute).UnixMilli(), nil
	default:
		next, err := NextFireTime(*spec, now)
		if err != nil {
			return 0, err
		}
		return next.UnixMilli(), nil
	}
}

// UpsertDeclarative registers or idempotently updates a Work App declarative
// trigger keyed by (appId, storeId, triggerKey). Returns (schedule, created, err).
func (s *Service) UpsertDeclarative(in UpsertInput) (Schedule, bool, error) {
	if s == nil {
		return Schedule{}, false, ErrStorageUnavailable
	}
	appID := strings.TrimSpace(in.AppID)
	storeID := strings.TrimSpace(in.StoreID)
	triggerKey := strings.TrimSpace(in.TriggerKey)
	if appID == "" || storeID == "" || triggerKey == "" {
		return Schedule{}, false, fmt.Errorf("%w: appId, storeId, and triggerKey are required for declarative triggers", ErrInvalidSchedule)
	}
	in.AppID = appID
	in.StoreID = storeID
	in.TriggerKey = triggerKey

	s.mu.Lock()
	if s.loadErr != nil {
		err := s.loadErr
		s.mu.Unlock()
		return Schedule{}, false, fmt.Errorf("%w: %v", ErrStorageUnavailable, err)
	}
	var existingID string
	for id, sch := range s.schedules {
		if sch.AppID == appID && sch.StoreID == storeID && sch.TriggerKey == triggerKey {
			existingID = id
			break
		}
	}
	s.mu.Unlock()

	if existingID == "" {
		created, err := s.Create(in)
		return created, err == nil, err
	}

	// Idempotent update preserving runtime state and pending condition timestamps.
	s.mu.Lock()
	existing, ok := s.schedules[existingID]
	s.mu.Unlock()
	if !ok {
		created, err := s.Create(in)
		return created, err == nil, err
	}

	trig := in.Trigger
	if trig.LastDataSyncAt == 0 && existing.Trigger.LastDataSyncAt > 0 {
		trig.LastDataSyncAt = existing.Trigger.LastDataSyncAt
	}
	if len(trig.PendingFireTimes) == 0 && len(existing.Trigger.PendingFireTimes) > 0 {
		trig.PendingFireTimes = append([]int64(nil), existing.Trigger.PendingFireTimes...)
	}

	name := in.Name
	prompt := in.Prompt
	notifyOn := in.NotifyOn
	notifyMobile := in.NotifyMobile
	exec := in.Execution
	patch := PatchInput{
		Name:                &name,
		Enabled:             in.Enabled,
		Trigger:             &trig,
		Execution:           &exec,
		SkillSelection:      in.SkillSelection,
		Prompt:              &prompt,
		InjectLastSummary:   in.InjectLastSummary,
		NotifyOn:            &notifyOn,
		NotifyMobile:        &notifyMobile,
		MaxConsecutiveFails: in.MaxConsecutiveFails,
		Workflow:            cloneWorkflowTarget(in.Workflow),
	}
	if strings.TrimSpace(in.Directory) != "" {
		dir := in.Directory
		patch.Directory = &dir
	}
	if strings.TrimSpace(in.ProjectID) != "" {
		proj := in.ProjectID
		patch.ProjectID = &proj
	}
	updated, err := s.Update(existingID, patch)
	return updated, false, err
}

// RecordDomainEvent ingests a Work App business event (e.g. data_synced,
// product_modified) and updates matching conditional triggers (resetting
// staleness timers or scheduling delayed follow-up reviews such as +7d / +14d).
func (s *Service) RecordDomainEvent(ev DomainEventInput) ([]Schedule, error) {
	if s == nil {
		return nil, ErrStorageUnavailable
	}
	appID := strings.TrimSpace(ev.AppID)
	storeID := strings.TrimSpace(ev.StoreID)
	eventType := strings.ToLower(strings.TrimSpace(ev.EventType))
	if appID == "" || storeID == "" || eventType == "" {
		return nil, fmt.Errorf("%w: appId, storeId, and eventType are required", ErrInvalidSchedule)
	}
	now := s.now()
	nowMs := now.UnixMilli()
	occurredMs := ev.OccurredAt
	if occurredMs <= 0 {
		occurredMs = nowMs
	}

	var matched []Schedule
	var seq uint64
	var doc storeDoc

	s.mu.Lock()
	if s.loadErr != nil {
		err := s.loadErr
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: %v", ErrStorageUnavailable, err)
	}
	for id, sch := range s.schedules {
		if sch.AppID != appID || sch.StoreID != storeID || !sch.Enabled {
			continue
		}
		changed := false
		switch sch.Trigger.Kind {
		case TriggerKindDataStale:
			if eventType == "data_synced" || (sch.Trigger.EventType != "" && strings.EqualFold(sch.Trigger.EventType, eventType)) {
				sch.Trigger.LastDataSyncAt = occurredMs
				staleAt := time.UnixMilli(occurredMs).Add(time.Duration(sch.Trigger.StaleAfterHours) * time.Hour)
				sch.NextRunAt = staleAt.UnixMilli()
				changed = true
			}
		case TriggerKindDelayedEvent:
			if strings.EqualFold(strings.TrimSpace(sch.Trigger.EventType), eventType) {
				existingSet := make(map[int64]bool, len(sch.Trigger.PendingFireTimes))
				for _, ts := range sch.Trigger.PendingFireTimes {
					if ts >= nowMs {
						existingSet[ts] = true
					}
				}
				base := time.UnixMilli(occurredMs)
				for _, d := range sch.Trigger.FollowupDays {
					targetMs := base.Add(time.Duration(d) * 24 * time.Hour).UnixMilli()
					existingSet[targetMs] = true
				}
				times := make([]int64, 0, len(existingSet))
				for ts := range existingSet {
					times = append(times, ts)
				}
				sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
				if len(times) > maxPendingFireTimes {
					times = times[:maxPendingFireTimes]
				}
				sch.Trigger.PendingFireTimes = times
				if len(times) > 0 {
					sch.NextRunAt = times[0]
				}
				if sch.Workflow != nil {
					if sch.Workflow.Args == nil {
						sch.Workflow.Args = map[string]any{}
					}
					sch.Workflow.Args["lastEventType"] = eventType
					sch.Workflow.Args["lastEventAt"] = occurredMs
					if strings.TrimSpace(ev.EntityID) != "" {
						sch.Workflow.Args["lastEntityId"] = strings.TrimSpace(ev.EntityID)
					}
				}
				changed = true
			}
		}
		if changed {
			sch.UpdatedAt = nowMs
			s.schedules[id] = cloneSchedule(sch)
			matched = append(matched, cloneSchedule(sch))
		}
	}
	if len(matched) > 0 {
		seq, doc = s.snapshotLocked()
	}
	s.mu.Unlock()

	if len(matched) > 0 {
		if err := s.store.saveSnapshot(seq, doc); err != nil {
			return nil, err
		}
		s.signalWakeup()
		if s.host != nil {
			for _, sch := range matched {
				s.host.BroadcastUpdated(sch.ID)
			}
		}
	}
	return matched, nil
}
