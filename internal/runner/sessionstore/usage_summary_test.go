package sessionstore

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVisitUsageTurnsCachesSummaryAndRebuildsOnChangeOrCorruption(t *testing.T) {
	dir := t.TempDir()
	s1 := NewStore(dir)
	now := time.Now().UnixMilli()

	rec := SessionRecord{
		ID:         "ses_usage_1",
		Runtime:    string(RuntimeAntigravity),
		ProjectDir: "/repo",
		CreatedAt:  now - 5000,
		UpdatedAt:  now,
		Turns: []MessageTurn{
			{
				Info:  MessageInfo{ID: "msg_u1", SessionID: "ses_usage_1", Role: "user", Time: MessageTime{Created: now - 4000}},
				Parts: []MessagePart{{ID: "prt_u1", MessageID: "msg_u1", Type: "text", Text: "hello"}},
			},
			{
				Info: MessageInfo{
					ID: "msg_a1", SessionID: "ses_usage_1", Role: "assistant",
					ProviderID: "google", ModelID: "gemini-4-argon",
					Time:   MessageTime{Created: now - 3000, Completed: now - 1500},
					Tokens: &MessageTokens{Input: 1000, Output: 200, Reasoning: 50},
				},
				Parts: []MessagePart{
					{ID: "prt_t1", MessageID: "msg_a1", Type: "text", Text: strings.Repeat("large text ", 100)},
					{ID: "prt_tool1", MessageID: "msg_a1", Type: "tool", State: &ToolState{Status: "completed", Output: "ok"}},
					{ID: "prt_tool2", MessageID: "msg_a1", Type: "tool", State: &ToolState{Status: "error", Output: "fail"}},
				},
			},
		},
	}
	if err := s1.Put(rec); err != nil {
		t.Fatalf("Put: %v", err)
	}

	usagePath := filepath.Join(dir, rec.ID, UsageSummaryFile)
	if _, err := os.Stat(usagePath); err != nil {
		t.Fatalf("expected %s written on rewriteTurns: %v", UsageSummaryFile, err)
	}

	// Remove the sidecar to force cold scan of turns.jsonl on a fresh Store.
	if err := os.Remove(usagePath); err != nil {
		t.Fatal(err)
	}
	s2 := NewStore(dir)
	var got []TurnUsageSummary
	if err := s2.VisitUsageTurns(rec.ID, func(_ SessionRecord, turns []TurnUsageSummary) {
		got = append([]TurnUsageSummary(nil), turns...)
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1 assistant turn: %+v", len(got), got)
	}
	if got[0].ID != "msg_a1" || got[0].Tokens == nil || got[0].Tokens.Input != 1000 || got[0].Tokens.Output != 200 {
		t.Fatalf("unexpected usage summary: %+v", got[0])
	}
	if got[0].ToolCallsTotal != 2 || got[0].ToolCallsFailed != 1 {
		t.Fatalf("tools = %d/%d, want 2/1", got[0].ToolCallsTotal, got[0].ToolCallsFailed)
	}
	if _, err := os.Stat(usagePath); err != nil {
		t.Fatalf("expected %s recreated after cold scan: %v", UsageSummaryFile, err)
	}
	if s2.IsTurnsLoaded(rec.ID) {
		t.Fatal("VisitUsageTurns must not hydrate full transcript into LRU cache")
	}

	// Corrupt the sidecar; a fresh store must back it up and rebuild cleanly.
	if err := os.WriteFile(usagePath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	s3 := NewStore(dir)
	got = nil
	if err := s3.VisitUsageTurns(rec.ID, func(_ SessionRecord, turns []TurnUsageSummary) {
		got = append([]TurnUsageSummary(nil), turns...)
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ToolCallsTotal != 2 || got[0].ToolCallsFailed != 1 {
		t.Fatalf("unexpected rebuilt summary: %+v", got)
	}
	entries, err := os.ReadDir(filepath.Join(dir, rec.ID))
	if err != nil {
		t.Fatal(err)
	}
	backedUp := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), UsageSummaryFile+".corrupt-") {
			backedUp = true
			break
		}
	}
	if !backedUp {
		t.Fatalf("expected corrupt %s backup file in %v", UsageSummaryFile, entries)
	}
}

func TestVisitUsageTurnsPreservesImportedAndUpgradesV1WithoutCorruptBackup(t *testing.T) {
	dir := t.TempDir()
	s1 := NewStore(dir)
	now := time.Now().UnixMilli()
	rec := SessionRecord{
		ID:         "ses_usage_imp",
		Runtime:    string(RuntimeNative),
		ProjectDir: "/repo",
		CreatedAt:  now - 5000,
		UpdatedAt:  now,
		Turns: []MessageTurn{
			{
				Info: MessageInfo{
					ID: "msg_old_imp", SessionID: "ses_usage_imp", Role: "assistant",
					Imported: true,
					Time:     MessageTime{Created: now - 3000, Completed: now - 2500},
					Tokens:   &MessageTokens{Input: 9000, Output: 500},
				},
			},
			{
				Info: MessageInfo{
					ID: "msg_a_new", SessionID: "ses_usage_imp", Role: "assistant",
					Time:   MessageTime{Created: now - 1000, Completed: now - 500},
					Tokens: &MessageTokens{Input: 120, Output: 30},
				},
			},
		},
	}
	if err := s1.Put(rec); err != nil {
		t.Fatal(err)
	}

	// Simulate a legacy v1 turns.usage.json lacking the Imported field.
	usagePath := filepath.Join(dir, rec.ID, UsageSummaryFile)
	turnsPath := filepath.Join(dir, rec.ID, sessionTurnsFile)
	turnsInfo, err := os.Stat(turnsPath)
	if err != nil {
		t.Fatal(err)
	}
	v1Raw := []byte(`{"version":1,"size":` + stringInt64(turnsInfo.Size()) + `,"modTime":` + stringInt64(turnsInfo.ModTime().UnixNano()) + `,"turns":[{"id":"msg_old_imp","role":"assistant"}]}`)
	if err := os.WriteFile(usagePath, v1Raw, 0o600); err != nil {
		t.Fatal(err)
	}

	s2 := NewStore(dir)
	var got []TurnUsageSummary
	if err := s2.VisitUsageTurns(rec.ID, func(_ SessionRecord, turns []TurnUsageSummary) {
		got = append([]TurnUsageSummary(nil), turns...)
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got[0].Imported || got[1].Imported {
		t.Fatalf("expected [imported=true, imported=false] after v1 upgrade, got %+v", got)
	}
	entries, err := os.ReadDir(filepath.Join(dir, rec.ID))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), UsageSummaryFile+".corrupt-") {
			t.Fatalf("v1 sidecar upgrade must not create corrupt backup: %s", e.Name())
		}
	}
}

func stringInt64(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func TestUsageSummaryUpdatedOnFlushAndIdleMaintenance(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	ctx, cancel := context.WithCancel(context.Background())
	s.StartPersistence(ctx)
	t.Cleanup(func() {
		cancel()
		s.ClosePersistence()
	})

	now := time.Now().UnixMilli()
	rec := SessionRecord{
		ID:         "ses_agy_usage_flush",
		Runtime:    string(RuntimeAntigravity),
		ProjectDir: "/repo",
		CreatedAt:  now - 5000,
		UpdatedAt:  now - 5000,
	}
	// Initial empty session creates a size=0, turns=null turns.usage.json.
	if err := s.Put(rec); err != nil {
		t.Fatalf("Put: %v", err)
	}
	usagePath := filepath.Join(dir, rec.ID, UsageSummaryFile)
	turnsPath := filepath.Join(dir, rec.ID, sessionTurnsFile)

	readUsageCache := func() usageSummaryCache {
		t.Helper()
		raw, err := os.ReadFile(usagePath)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", usagePath, err)
		}
		var cache usageSummaryCache
		if err := json.Unmarshal(raw, &cache); err != nil {
			t.Fatalf("Unmarshal(%s): %v (raw=%s)", usagePath, err, string(raw))
		}
		return cache
	}

	initCache := readUsageCache()
	if initCache.Size != 0 || len(initCache.Turns) != 0 {
		t.Fatalf("expected initial empty usage cache, got %+v", initCache)
	}

	// Simulate an Antigravity turn streaming via async upserts without triggering compaction.
	s.SetActive(rec.ID, true)
	s.UpsertTurnInfoAsync(rec.ID, MessageInfo{
		ID:        "msg_u1",
		SessionID: rec.ID,
		Role:      "user",
		Time:      MessageTime{Created: now - 3000},
	})
	s.UpsertTurnPartAsync(rec.ID, MessagePart{
		ID: "prt_u1", SessionID: rec.ID, MessageID: "msg_u1", Type: "text", Text: "run audit",
	})
	s.UpsertTurnInfoAsync(rec.ID, MessageInfo{
		ID:         "msg_a1",
		SessionID:  rec.ID,
		Role:       "assistant",
		ProviderID: "google",
		ModelID:    "gemini-neon",
		Time:       MessageTime{Created: now - 2000, Completed: now - 500},
		Tokens:     &MessageTokens{Input: 2400, Output: 350, Reasoning: 80, Total: 2830},
	})
	s.UpsertTurnPartAsync(rec.ID, MessagePart{
		ID: "prt_tool_1", SessionID: rec.ID, MessageID: "msg_a1", Type: "tool",
		State: &ToolState{Status: "completed", Output: "ok"},
	})
	s.UpsertTurnPartAsync(rec.ID, MessagePart{
		ID: "prt_tool_2", SessionID: rec.ID, MessageID: "msg_a1", Type: "tool",
		State: &ToolState{Status: "error", Output: "err"},
	})

	// FlushSession on turn completion must update turns.usage.json atomically to match turns.jsonl.
	s.FlushSession(rec.ID)
	s.SetActive(rec.ID, false)

	turnsInfo, err := os.Stat(turnsPath)
	if err != nil {
		t.Fatalf("Stat(%s): %v", turnsPath, err)
	}
	afterFlush := readUsageCache()
	if afterFlush.Size != turnsInfo.Size() || afterFlush.Size <= 0 {
		t.Fatalf("turns.usage.json size = %d, want turns.jsonl size %d", afterFlush.Size, turnsInfo.Size())
	}
	if len(afterFlush.Turns) != 1 {
		t.Fatalf("expected 1 assistant turn in turns.usage.json after FlushSession, got %+v", afterFlush.Turns)
	}
	got := afterFlush.Turns[0]
	if got.ID != "msg_a1" || got.Tokens == nil || got.Tokens.Input != 2400 || got.Tokens.Output != 350 || got.ToolCallsTotal != 2 || got.ToolCallsFailed != 1 {
		t.Fatalf("unexpected usage summary after FlushSession: %+v", got)
	}

	// Second turn updated via async persistence + ScheduleIdleMaintenance (without calling FlushSession).
	s.UpsertTurnInfoAsync(rec.ID, MessageInfo{
		ID:         "msg_a2",
		SessionID:  rec.ID,
		Role:       "assistant",
		ProviderID: "google",
		ModelID:    "gemini-neon",
		Time:       MessageTime{Created: now, Completed: now + 500},
		Tokens:     &MessageTokens{Input: 500, Output: 120, Total: 620},
	})
	s.ScheduleIdleMaintenance(rec.ID)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c := readUsageCache()
		if len(c.Turns) == 2 {
			if c.Turns[1].ID != "msg_a2" || c.Turns[1].Tokens == nil || c.Turns[1].Tokens.Input != 500 {
				t.Fatalf("unexpected 2nd turn usage summary: %+v", c.Turns[1])
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for ScheduleIdleMaintenance to refresh turns.usage.json; got %+v", readUsageCache())
}
