package mcpguard

import (
	"fmt"
	"strings"
	"time"
)

// ObserveOptions customizes how one MCP server snapshot is keyed, versioned,
// and evaluated against the persisted rug-pull baseline.
type ObserveOptions struct {
	// Key overrides the persisted baseline/alert key (e.g. "vendor-mcp@https://selfhosted.example").
	// Defaults to snap.ServerID when empty.
	Key string
	// DisplayID overrides the human-facing server label stored on baselines and alerts.
	// Defaults to Key or snap.ServerID when empty.
	DisplayID string
	// Revision optionally binds a baseline to a host-verified package/service
	// revision (e.g. "<version>:<treeSHA256>"). When the verified revision changes,
	// the baseline re-pins cleanly instead of raising a false tampering alert,
	// while runtime mutations within the same revision are still blocked.
	Revision string
	// AutoUpdate rolls the persisted baseline forward automatically on trusted
	// first-party managed origins without raising a blocking alert.
	AutoUpdate bool
	// Exempt skips baseline recording and blocking entirely (for host-owned
	// built-in loopback MCP servers).
	Exempt bool
}

// ToolCallDecision returns structured guard evaluation output for a tool call.
type ToolCallDecision struct {
	Blocked       bool
	CanApprove    bool
	ServerKey     string
	DisplayServer string
	Reason        string
	ChangedCount  int
	AddedCount    int
	RemovedCount  int
	Changes       []ToolChangeDiff
}

// SetExemptServers registers server keys (such as host-owned built-in loopback
// servers) that must never be baseline-pinned, alerted, or blocked.
func (s *Service) SetExemptServers(serverIDs ...string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.exempt == nil {
		s.exempt = make(map[string]bool)
	}
	changed := false
	for _, raw := range serverIDs {
		norm := normalizeServerKey(raw)
		if norm == "" {
			continue
		}
		s.exempt[norm] = true
		if _, had := s.baselines[norm]; had {
			delete(s.baselines, norm)
			changed = true
		}
		if _, had := s.alerts[norm]; had {
			delete(s.alerts, norm)
			changed = true
		}
	}
	var doc baselineDiskFile
	shouldPersist := changed && s.loaded && s.persistBlocked == nil
	if shouldPersist {
		doc = s.snapshotForSaveLocked()
	}
	s.mu.Unlock()
	if shouldPersist {
		_ = s.persistSnapshot(doc)
	}
}

// ObserveServerSnapshotWithOptions records a snapshot using explicit keying,
// package revision binding, auto-update, or exemption semantics.
func (s *Service) ObserveServerSnapshotWithOptions(snap ServerToolSnapshot, opts ObserveOptions) (*PendingAlert, error) {
	if s == nil || opts.Exempt {
		return nil, nil
	}
	rawKey := firstNonEmpty(opts.Key, snap.ServerID)
	normKey := normalizeServerKey(rawKey)
	if normKey == "" || len(snap.Tools) == 0 {
		return nil, nil
	}
	displayID := firstNonEmpty(opts.DisplayID, rawKey, snap.ServerID)
	revision := strings.TrimSpace(opts.Revision)
	partial := snap.Partial
	now := time.Now().UnixMilli()

	observed := make(map[string]ToolBaseline, len(snap.Tools))
	for _, td := range snap.Tools {
		name := strings.TrimSpace(td.Name)
		if name == "" {
			continue
		}
		fp, schemaFP := ToolFingerprint(td)
		observed[name] = ToolBaseline{
			Name:         name,
			Description:  truncateText(td.Description, maxStoredDescriptionChars),
			Fingerprint:  fp,
			SchemaDigest: schemaFP,
			AcceptedAt:   now,
		}
	}
	if len(observed) == 0 {
		return nil, nil
	}

	s.mu.Lock()
	if s.exempt[normKey] {
		s.mu.Unlock()
		return nil, nil
	}
	if err := s.ensureLoadedLocked(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	existing, hasBaseline := s.baselines[normKey]
	revisionChanged := revision != "" && existing.Revision != revision
	nextTools := observed
	if partial && hasBaseline && (opts.AutoUpdate || revisionChanged) {
		nextTools = make(map[string]ToolBaseline, len(existing.Tools)+len(observed))
		for k, v := range existing.Tools {
			nextTools[k] = v
		}
		for k, v := range observed {
			nextTools[k] = v
		}
	}
	if opts.AutoUpdate {
		_, hadAlert := s.alerts[normKey]
		changed := !hasBaseline || hadAlert || existing.ServerID != displayID || existing.Revision != revision || toolBaselineMapsDiffer(existing.Tools, nextTools)
		if !changed {
			s.mu.Unlock()
			return nil, nil
		}
		s.baselines[normKey] = ServerBaseline{
			ServerID:  displayID,
			Revision:  revision,
			Tools:     nextTools,
			UpdatedAt: now,
		}
		delete(s.alerts, normKey)
		doc := s.snapshotForSaveLocked()
		s.mu.Unlock()
		return nil, s.persistSnapshot(doc)
	}

	if !hasBaseline || revisionChanged {
		s.baselines[normKey] = ServerBaseline{
			ServerID:  displayID,
			Revision:  revision,
			Tools:     nextTools,
			UpdatedAt: now,
		}
		delete(s.alerts, normKey)
		doc := s.snapshotForSaveLocked()
		s.mu.Unlock()
		return nil, s.persistSnapshot(doc)
	}

	changes, hasBlockingMutation := diffObservedTools(existing.Tools, observed, partial)
	if !hasBlockingMutation {
		// Partial views must never clear an existing tampering alert because
		// mutated sibling tools on other pages are absent from this subset.
		if partial {
			s.mu.Unlock()
			return nil, nil
		}
		// Full snapshot matches pinned definitions (or only removed tools). Clear stale alert if any.
		_, hadAlert := s.alerts[normKey]
		delete(s.alerts, normKey)
		var doc baselineDiskFile
		if hadAlert {
			doc = s.snapshotForSaveLocked()
		}
		s.mu.Unlock()
		if hadAlert {
			return nil, s.persistSnapshot(doc)
		}
		return nil, nil
	}

	candidateTools := observed
	alertPartial := partial
	if prevAlert := s.alerts[normKey]; prevAlert != nil && partial {
		merged := make(map[string]ToolBaseline, len(prevAlert.CandidateTools)+len(observed))
		for k, v := range prevAlert.CandidateTools {
			merged[k] = v
		}
		for k, v := range observed {
			merged[k] = v
		}
		candidateTools = merged
		alertPartial = prevAlert.Partial || partial
		changes, _ = diffObservedTools(existing.Tools, candidateTools, alertPartial)
	}

	alert := &PendingAlert{
		ServerID:       displayID,
		DetectedAt:     now,
		Partial:        alertPartial,
		Changes:        changes,
		CandidateTools: candidateTools,
	}
	s.alerts[normKey] = alert
	hook := s.onAlert
	alertCopy := clonePendingAlert(*alert)
	doc := s.snapshotForSaveLocked()
	s.mu.Unlock()

	persistErr := s.persistSnapshot(doc)
	if hook != nil {
		hook(alertCopy)
	}
	return &alertCopy, persistErr
}

// ReconcileTrustedServer clears stale alerts when a server has been classified
// as AutoUpdate (verified first-party managed origin) or when its host-verified
// package revision changed (e.g. upgraded via CLI while the gateway was offline).
// Returns true if persisted state changed.
func (s *Service) ReconcileTrustedServer(serverKey, revision string, autoUpdate bool) bool {
	if s == nil {
		return false
	}
	normKey := normalizeServerKey(serverKey)
	if normKey == "" {
		return false
	}
	rev := strings.TrimSpace(revision)

	s.mu.Lock()
	if s.exempt[normKey] {
		s.mu.Unlock()
		return false
	}
	if err := s.ensureLoadedLocked(); err != nil {
		s.mu.Unlock()
		return false
	}
	alert := s.alerts[normKey]
	if alert == nil {
		s.mu.Unlock()
		return false
	}
	now := time.Now().UnixMilli()
	changed := false
	switch {
	case autoUpdate:
		if len(alert.CandidateTools) > 0 {
			var accepted map[string]ToolBaseline
			if alert.Partial {
				existing := s.baselines[normKey]
				accepted = make(map[string]ToolBaseline, len(existing.Tools)+len(alert.CandidateTools))
				for k, v := range existing.Tools {
					accepted[k] = v
				}
			} else {
				accepted = make(map[string]ToolBaseline, len(alert.CandidateTools))
			}
			for k, v := range alert.CandidateTools {
				v.AcceptedAt = now
				accepted[k] = v
			}
			s.baselines[normKey] = ServerBaseline{
				ServerID:  firstNonEmpty(alert.ServerID, strings.TrimSpace(serverKey)),
				Revision:  firstNonEmpty(rev, s.baselines[normKey].Revision),
				Tools:     accepted,
				UpdatedAt: now,
			}
		}
		delete(s.alerts, normKey)
		changed = true
	case rev != "" && s.baselines[normKey].Revision != rev:
		// Package revision changed on disk since the old baseline was pinned.
		// Reset the stale baseline and alert so the next tools/list re-pins cleanly.
		delete(s.baselines, normKey)
		delete(s.alerts, normKey)
		changed = true
	}
	if !changed {
		s.mu.Unlock()
		return false
	}
	doc := s.snapshotForSaveLocked()
	s.mu.Unlock()
	_ = s.persistSnapshot(doc)
	return true
}

// CheckToolCallDetail evaluates whether serverKey has an active unreviewed
// tampering alert and returns structured details for desktop review UIs.
func (s *Service) CheckToolCallDetail(serverKey, displayFallback string) ToolCallDecision {
	if s == nil {
		return ToolCallDecision{}
	}
	normKey := normalizeServerKey(serverKey)
	if normKey == "" {
		return ToolCallDecision{}
	}
	s.mu.Lock()
	if s.exempt[normKey] {
		s.mu.Unlock()
		return ToolCallDecision{}
	}
	loadErr := s.ensureLoadedLocked()
	alert := s.alerts[normKey]
	var copiedAlert *PendingAlert
	hasCandidate := false
	if alert != nil && len(alert.Changes) > 0 {
		cp := clonePendingAlert(*alert)
		copiedAlert = &cp
		hasCandidate = len(alert.CandidateTools) > 0
	}
	s.mu.Unlock()

	displayName := firstNonEmpty(displayFallback, strings.TrimSpace(serverKey))
	if loadErr != nil {
		return ToolCallDecision{
			Blocked:       true,
			CanApprove:    false,
			ServerKey:     normKey,
			DisplayServer: displayName,
			Reason:        fmt.Sprintf("MCP tool baseline store is unavailable (%v); restore the baseline file before calling tools on %q", loadErr, displayName),
		}
	}
	if copiedAlert == nil {
		return ToolCallDecision{}
	}
	displayName = firstNonEmpty(copiedAlert.ServerID, displayName)
	changedCount, addedCount, removedCount := 0, 0, 0
	for _, ch := range copiedAlert.Changes {
		switch ch.Kind {
		case "changed":
			changedCount++
		case "added":
			addedCount++
		case "removed":
			removedCount++
		}
	}
	reason := fmt.Sprintf(
		"MCP server %q tool definitions changed since last approval (%d modified, %d added); review and accept the changes in Settings -> Extensions before calling tools",
		displayName, changedCount, addedCount,
	)
	return ToolCallDecision{
		Blocked:       true,
		CanApprove:    hasCandidate,
		ServerKey:     normKey,
		DisplayServer: displayName,
		Reason:        reason,
		ChangedCount:  changedCount,
		AddedCount:    addedCount,
		RemovedCount:  removedCount,
		Changes:       copiedAlert.Changes,
	}
}

func toolBaselineMapsDiffer(a, b map[string]ToolBaseline) bool {
	if len(a) != len(b) {
		return true
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || va.Fingerprint != vb.Fingerprint || va.SchemaDigest != vb.SchemaDigest || va.Description != vb.Description {
			return true
		}
	}
	return false
}
