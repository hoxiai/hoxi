package sessionstore

import (
	"testing"
	"time"
)

func TestEvictIdleTranscriptsDropsColdBodiesAndSummariesAndReloadsCleanly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Unix(1_700_000_000, 0)
	s := NewStore(dir)
	s.nowFn = func() time.Time { return now }

	for _, id := range []string{"ses_nat_cold", "ses_nat_active", "ses_nat_fresh"} {
		if err := s.Put(SessionRecord{
			ID:        id,
			Runtime:   string(RuntimeNative),
			UpdatedAt: now.UnixMilli(),
			Turns:     performanceTurns(4),
		}); err != nil {
			t.Fatal(err)
		}
	}
	s.SetActive("ses_nat_active", true)

	// Advance 25 hours and touch only ses_nat_fresh so ses_nat_cold exceeds 24h
	// while total resident sessions (3) remain well under cacheMaxSessions (12).
	now = now.Add(25 * time.Hour)
	if _, ok := s.Get("ses_nat_fresh"); !ok {
		t.Fatal("expected ses_nat_fresh")
	}

	evicted := s.EvictIdleTranscripts(DefaultColdTranscriptIdle)
	if evicted != 1 {
		t.Fatalf("EvictIdleTranscripts = %d, want 1", evicted)
	}
	if s.LastAccessAt("ses_nat_cold") != 0 {
		t.Fatalf("cold session LastAccessAt = %d, want 0", s.LastAccessAt("ses_nat_cold"))
	}

	ssCold := s.lockSession("ses_nat_cold", false)
	coldCleared := !ssCold.turnsLoaded && ssCold.rec.Turns == nil && ssCold.summaryTurns == nil && !ssCold.usageCached
	ssCold.mu.Unlock()
	if !coldCleared {
		t.Fatal("expected cold session body and summary cache to be dropped")
	}

	ssActive := s.lockSession("ses_nat_active", false)
	activeLoaded := ssActive.turnsLoaded
	ssActive.mu.Unlock()
	if !activeLoaded {
		t.Fatal("active session must stay resident")
	}

	ssFresh := s.lockSession("ses_nat_fresh", false)
	freshLoaded := ssFresh.turnsLoaded
	ssFresh.mu.Unlock()
	if !freshLoaded {
		t.Fatal("recently accessed session must stay resident")
	}

	// Opening the cold session again transparently reloads its turns from disk.
	reloaded, ok := s.Get("ses_nat_cold")
	if !ok || len(reloaded.Turns) != 4 {
		t.Fatalf("reloaded cold session turns = %d (ok=%v), want 4", len(reloaded.Turns), ok)
	}
}

func TestSetAutoArchivedPreservesUpdatedAtAndOnlyRestoresAutoArchived(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := NewStore(dir)
	const oldUpdated = int64(1_700_000_000_000)

	if err := s.Put(SessionRecord{
		ID:        "ses_nat_auto",
		Runtime:   string(RuntimeNative),
		UpdatedAt: oldUpdated,
		Turns:     performanceTurns(3),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(SessionRecord{
		ID:         "ses_nat_manual",
		Runtime:    string(RuntimeNative),
		UpdatedAt:  oldUpdated,
		ArchivedAt: oldUpdated + 1000,
		Turns:      performanceTurns(2),
	}); err != nil {
		t.Fatal(err)
	}

	archivedAt := oldUpdated + 9*24*int64(time.Hour/time.Millisecond)
	rec, ok, changed, err := s.SetAutoArchived("ses_nat_auto", archivedAt)
	if err != nil || !ok || !changed {
		t.Fatalf("SetAutoArchived(archive) = ok:%v changed:%v err:%v", ok, changed, err)
	}
	if rec.ArchivedAt != archivedAt || !rec.AutoArchived || rec.UpdatedAt != oldUpdated {
		t.Fatalf("unexpected auto-archived record: %+v", rec)
	}
	ss := s.lockSession("ses_nat_auto", false)
	bodyDropped := !ss.turnsLoaded && ss.summaryTurns == nil && !ss.usageCached
	ss.mu.Unlock()
	if !bodyDropped {
		t.Fatal("auto-archiving should drop in-memory body and summary cache")
	}

	// Restoring reverses auto-archived sessions without bumping UpdatedAt.
	restored, ok, changed, err := s.SetAutoArchived("ses_nat_auto", 0)
	if err != nil || !ok || !changed {
		t.Fatalf("SetAutoArchived(restore) = ok:%v changed:%v err:%v", ok, changed, err)
	}
	if restored.ArchivedAt != 0 || restored.AutoArchived || restored.UpdatedAt != oldUpdated {
		t.Fatalf("unexpected restored record: %+v", restored)
	}

	// Manually archived sessions must never be restored by auto-archive reversal.
	manual, ok, changed, err := s.SetAutoArchived("ses_nat_manual", 0)
	if err != nil || !ok || changed || manual.ArchivedAt == 0 {
		t.Fatalf("manual archive must stay archived: ok=%v changed=%v rec=%+v err=%v", ok, changed, manual, err)
	}
}
