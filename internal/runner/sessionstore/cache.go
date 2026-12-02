package sessionstore

import (
	"sort"
	"strings"
	"time"
)

type transcriptCacheEntry struct {
	loaded, active bool
	bytes          int64
	access         uint64
	lastAccessAt   int64
	stamp          int64
}

// The registry lock is released before waiting for an individual conversation.
// Recheck identity after locking to handle concurrent Delete/Put safely.
func (s *Store) lockSession(id string, create bool) *storedSession {
	id = strings.TrimSpace(id)
	for {
		s.mu.RLock()
		ss := s.records[id]
		s.mu.RUnlock()
		if ss == nil && create {
			s.mu.Lock()
			ss = s.records[id]
			if ss == nil {
				ss = &storedSession{rec: SessionRecord{ID: id}}
				s.records[id] = ss
			}
			s.mu.Unlock()
		}
		if ss == nil {
			return nil
		}
		ss.mu.Lock()
		s.mu.RLock()
		current := s.records[id] == ss
		s.mu.RUnlock()
		if current {
			return ss
		}
		ss.mu.Unlock()
	}
}

func metadataOnly(rec SessionRecord) SessionRecord {
	rec.Turns, rec.RevertedTurns = nil, nil
	return cloneRecord(rec)
}

func (s *Store) publishSessionLocked(ss *storedSession) {
	s.publishSessionAccountingLocked(ss, true)
}

func (s *Store) publishSessionAccountingLocked(ss *storedSession, refreshMeta bool) {
	if ss.turnsLoaded {
		ss.liveLines = len(ss.index.messages) + len(ss.index.parts)
	}
	var meta SessionRecord
	if refreshMeta || ss.meta.ID == "" {
		meta = metadataOnly(ss.rec)
		refreshMeta = true
	}
	s.mu.Lock()
	if s.records[ss.rec.ID] == ss {
		if ss.cache.loaded {
			s.cachedSessions--
			s.cachedBytes -= ss.cache.bytes
		}
		if ss.turnsLoaded {
			s.cachedSessions++
			s.cachedBytes += ss.bodyBytes
		}
		s.accountSummaryLocked(ss)
		s.clock++
		if refreshMeta {
			ss.meta = meta
		}
		lastAccessAt := ss.cache.lastAccessAt
		if ss.turnsLoaded {
			lastAccessAt = s.now().UnixMilli()
		} else if ss.summaryTurns == nil && !ss.usageCached {
			lastAccessAt = 0
		} else if lastAccessAt == 0 {
			lastAccessAt = s.now().UnixMilli()
		}
		ss.cache = transcriptCacheEntry{loaded: ss.turnsLoaded, active: ss.active,
			bytes: ss.bodyBytes, access: s.clock, lastAccessAt: lastAccessAt, stamp: ss.rev}
	}
	s.mu.Unlock()
}

// LastAccessAt returns the last UnixMilli time this session's transcript or
// summary cache was actively accessed in memory, or 0 when completely cold.
func (s *Store) LastAccessAt(id string) int64 {
	id = strings.TrimSpace(id)
	if id == "" {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if ss := s.records[id]; ss != nil {
		return ss.cache.lastAccessAt
	}
	return 0
}

func (s *Store) dropSessionMemoryLocked(ss *storedSession, dropSummary bool) {
	if dropSummary {
		ss.summaryTurns = nil
		ss.usageTurns, ss.usageCached = nil, false
	} else if ss.turnsLoaded {
		ss.summaryTurns = compactSummaryTurns(ss.rec.Turns)
		ss.usageTurns = summarizeTurnsUsage(ss.rec.Turns)
		ss.usageCached = true
	}
	ss.rec.Turns, ss.rec.RevertedTurns = nil, nil
	ss.turnsLoaded, ss.bodyBytes = false, 0
	ss.deltas = nil
	ss.index = transcriptIndex{}
	ss.edits = nil
}

// EvictSession flushes and drops an idle session's in-memory transcript and
// cold summary cache immediately (for example after archiving).
func (s *Store) EvictSession(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	s.mu.RLock()
	ss := s.records[id]
	s.mu.RUnlock()
	if ss == nil || !ss.mu.TryLock() {
		return false
	}
	defer ss.mu.Unlock()
	s.mu.RLock()
	current := s.records[id] == ss
	s.mu.RUnlock()
	if !current || ss.active {
		return false
	}
	if !ss.turnsLoaded && ss.summaryTurns == nil && !ss.usageCached {
		return false
	}
	if ss.turnsLoaded && !s.flushSessionLocked(ss) {
		return false
	}
	s.dropSessionMemoryLocked(ss, true)
	s.publishSessionLocked(ss)
	return true
}

// EvictIdleTranscripts flushes and drops non-active transcripts and cold
// summaries that have not been accessed for at least maxIdle, even while total
// cache occupancy is still below the 12-session / 32 MiB LRU ceiling.
func (s *Store) EvictIdleTranscripts(maxIdle time.Duration) int {
	if maxIdle <= 0 {
		return 0
	}
	if !s.cacheMu.TryLock() {
		return 0
	}
	defer s.cacheMu.Unlock()
	cutoff := s.now().UnixMilli() - maxIdle.Milliseconds()
	type candidate struct {
		ss     *storedSession
		access uint64
	}
	var candidates []candidate
	s.mu.RLock()
	for _, ss := range s.records {
		if ss.cache.active || ss.cache.lastAccessAt <= 0 || ss.cache.lastAccessAt > cutoff {
			continue
		}
		if !ss.cache.loaded && ss.summaryAccess == 0 {
			continue
		}
		candidates = append(candidates, candidate{ss: ss, access: ss.cache.access})
	}
	s.mu.RUnlock()
	evicted := 0
	for _, c := range candidates {
		ss := c.ss
		if !ss.mu.TryLock() {
			continue
		}
		s.mu.RLock()
		current := s.records[ss.rec.ID] == ss
		unchanged := ss.cache.access == c.access && ss.cache.lastAccessAt > 0 && ss.cache.lastAccessAt <= cutoff
		s.mu.RUnlock()
		if !current || !unchanged || ss.active {
			ss.mu.Unlock()
			continue
		}
		if !ss.turnsLoaded && ss.summaryTurns == nil && !ss.usageCached {
			ss.mu.Unlock()
			continue
		}
		if ss.turnsLoaded && !s.flushSessionLocked(ss) {
			ss.mu.Unlock()
			continue
		}
		s.dropSessionMemoryLocked(ss, true)
		s.publishSessionLocked(ss)
		ss.mu.Unlock()
		evicted++
	}
	return evicted
}

func (s *Store) finishSession(ss *storedSession) {
	s.publishSessionLocked(ss)
	maintain := !ss.active
	ss.mu.Unlock()
	if maintain {
		s.trimCache()
	}
}

func (s *Store) finishDeltaSession(ss *storedSession) {
	s.publishSessionAccountingLocked(ss, false)
	maintain := !ss.active
	ss.mu.Unlock()
	if maintain {
		s.trimCache()
	}
}

// SetActive protects live runtime/subagent transcripts from cache eviction.
func (s *Store) SetActive(id string, active bool) {
	ss := s.lockSession(id, false)
	if ss == nil {
		return
	}
	defer s.finishSession(ss)
	ss.active = active
	if !active {
		compactPartDeltaBuildersLocked(ss)
	}
}

// Idle transcripts are a bounded LRU cache, not durable state. Persist before
// dropping references; failed writes and in-use records stay resident. TryLock
// means cache maintenance never waits for another conversation's disk I/O.
func (s *Store) trimCache() {
	s.mu.RLock()
	overBudget := s.cachedSessions > s.cacheMaxSessions || s.cachedBytes > s.cacheMaxBytes
	s.mu.RUnlock()
	if !overBudget {
		return
	}
	if !s.cacheMu.TryLock() {
		return
	}
	defer s.cacheMu.Unlock()
	type candidate struct {
		ss     *storedSession
		access uint64
	}
	var candidates []candidate
	var bytes int64
	count := 0
	s.mu.RLock()
	for _, ss := range s.records {
		if !ss.cache.loaded {
			continue
		}
		count++
		bytes += ss.cache.bytes
		if !ss.cache.active {
			candidates = append(candidates, candidate{ss, ss.cache.access})
		}
	}
	s.mu.RUnlock()
	if count <= s.cacheMaxSessions && bytes <= s.cacheMaxBytes {
		return
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].access < candidates[j].access })
	for _, c := range candidates {
		if count <= s.cacheMaxSessions && bytes <= s.cacheMaxBytes {
			break
		}
		ss := c.ss
		if !ss.mu.TryLock() {
			continue
		}
		s.mu.RLock()
		current := s.records[ss.rec.ID] == ss
		// A newly touched or newly pinned candidate must be reconsidered on
		// the next pass, rather than evicting it using an obsolete LRU order.
		unchanged := ss.cache.access == c.access
		s.mu.RUnlock()
		if !current || !unchanged || ss.active || !ss.turnsLoaded || !s.flushSessionLocked(ss) {
			ss.mu.Unlock()
			continue
		}
		bytes -= ss.bodyBytes
		count--
		s.dropSessionMemoryLocked(ss, false)
		s.publishSessionLocked(ss)
		ss.mu.Unlock()
	}
	s.trimSummaryCacheLocked()
}

// Both cold representations share one LRU slot. Caller holds ss.mu and s.mu.
func (s *Store) accountSummaryLocked(ss *storedSession) {
	if !ss.turnsLoaded && (ss.summaryTurns != nil || ss.usageCached) {
		if ss.summaryAccess == 0 {
			s.summarySessions++
		}
		s.clock++
		ss.summaryAccess = s.clock
	} else if ss.summaryAccess != 0 {
		ss.summaryAccess = 0
		s.summarySessions--
	}
}

func (s *Store) trimSummaryCache() {
	s.mu.RLock()
	over := s.summaryMaxSessions > 0 && s.summarySessions > s.summaryMaxSessions
	s.mu.RUnlock()
	if !over {
		return
	}
	if !s.cacheMu.TryLock() {
		return
	}
	defer s.cacheMu.Unlock()
	s.trimSummaryCacheLocked()
}

func (s *Store) trimSummaryCacheLocked() {
	s.mu.RLock()
	limit := s.summaryMaxSessions
	if limit <= 0 || s.summarySessions <= limit {
		s.mu.RUnlock()
		return
	}
	type candidate struct {
		ss     *storedSession
		access uint64
	}
	candidates := make([]candidate, 0, s.summarySessions)
	for _, ss := range s.records {
		if ss.summaryAccess > 0 {
			candidates = append(candidates, candidate{ss: ss, access: ss.summaryAccess})
		}
	}
	count := len(candidates)
	s.mu.RUnlock()
	if count <= limit {
		return
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].access < candidates[j].access })
	for _, c := range candidates {
		if count <= limit {
			break
		}
		ss := c.ss
		if !ss.mu.TryLock() {
			continue
		}
		s.mu.Lock()
		evict := s.records[ss.rec.ID] == ss && ss.summaryAccess == c.access && s.summarySessions > limit
		if evict {
			ss.summaryAccess = 0
			s.summarySessions--
		}
		count = s.summarySessions
		s.mu.Unlock()
		if evict {
			ss.summaryTurns = nil
			ss.usageTurns, ss.usageCached = nil, false
		}
		ss.mu.Unlock()
	}
}

// Estimate retained payloads incrementally; this budget is deliberately below
// total heap usage because objects, indexes and reactive views add overhead.
func estimatePartBytes(part MessagePart) int64 {
	n := int64(256 + len(part.Text) + len(part.URL))
	n += estimateValueBytes(part.Metadata, 0)
	if part.State != nil {
		n += int64(len(part.State.Output))
		n += estimateValueBytes(part.State.Input, 0) + estimateValueBytes(part.State.Metadata, 0)
	}
	return n
}

func estimateValueBytes(value interface{}, depth int) int64 {
	if depth > 16 {
		return 0
	}
	var n int64
	switch v := value.(type) {
	case string:
		return int64(len(v))
	case map[string]interface{}:
		for key, item := range v {
			n += int64(32+len(key)) + estimateValueBytes(item, depth+1)
		}
	case []interface{}:
		for _, item := range v {
			n += 16 + estimateValueBytes(item, depth+1)
		}
	case []string:
		for _, item := range v {
			n += int64(16 + len(item))
		}
	}
	return n
}

func estimateTurnsBytes(turns []MessageTurn) int64 {
	n := int64(len(turns)) * 256
	for _, turn := range turns {
		for _, part := range turn.Parts {
			n += estimatePartBytes(part)
		}
	}
	return n
}
