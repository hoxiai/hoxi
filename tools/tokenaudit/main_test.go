package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFixtureSession(t *testing.T, root, id string, meta sessionMeta, lines []string) {
	t.Helper()
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rawMeta, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session.json"), rawMeta, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "turns.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRunAuditAggregatesTokensCacheDropsAndToolErrors(t *testing.T) {
	root := t.TempDir()
	now := time.Now().UnixMilli()

	writeFixtureSession(t, root, "ses_native_1", sessionMeta{
		ID:         "ses_native_1",
		Runtime:    "native",
		ProviderID: "ainode-pro",
		ModelID:    "gemini-4-neon-xhigh",
		CreatedAt:  now,
		UpdatedAt:  now,
	}, []string{
		`{"info":{"id":"msg_u1","role":"user"}}`,
		`{"info":{"id":"msg_a1","role":"assistant","providerID":"ainode-pro","modelID":"gemini-4-neon-xhigh","time":{"created":` + jsonInt(now) + `,"completed":` + jsonInt(now) + `},"tokens":{"reportedCacheInput":40000,"input":4000,"output":300,"reasoning":200,"context":120000,"cache":{"read":36000,"write":0},"cacheDrop":{"cause":"history_mutated_at=4","before":140000,"after":18000},"summary":{"input":500,"output":100}}}}`,
		`{"part":{"id":"prt_1","messageID":"msg_a1","type":"tool","tool":"apply_patch","state":{"status":"running"}}}`,
		`{"part":{"id":"prt_1","messageID":"msg_a1","type":"tool","tool":"apply_patch","state":{"status":"error"}}}`,
		`{"part":{"id":"prt_2","messageID":"msg_a1","type":"tool","tool":"edit","state":{"status":"completed"}}}`,
		`{"part":{"id":"prt_3","messageID":"msg_a1","type":"tool","tool":"read","state":{"status":"completed"}}}`,
		`{"part":{"id":"prt_4","messageID":"msg_a1","type":"tool","tool":"read","state":{"status":"completed"}}}`,
		`{truncated trailing crash line`,
	})

	writeFixtureSession(t, root, "ses_agy_1", sessionMeta{
		ID:         "ses_agy_1",
		Runtime:    "antigravity",
		ProviderID: "antigravity",
		ModelID:    "gemini-4-neon",
		CreatedAt:  now,
		UpdatedAt:  now,
	}, []string{
		`{"info":{"id":"msg_a2","role":"assistant","time":{"created":` + jsonInt(now) + `,"completed":` + jsonInt(now) + `},"tokens":{"input":3000,"output":400,"reasoning":0,"context":80000,"cache":{"read":27000,"write":0}}}}`,
		`{"part":{"id":"prt_10","messageID":"msg_a2","type":"tool","tool":"read","state":{"status":"completed"}}}`,
		`{"part":{"id":"prt_11","messageID":"msg_a2","type":"tool","tool":"edit","state":{"status":"completed"}}}`,
	})

	// Usage-only fallback session (no turns.jsonl).
	usageDir := filepath.Join(root, "ses_usage_only")
	if err := os.MkdirAll(usageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(usageDir, "session.json"), []byte(`{"id":"ses_usage_only","runtime":"native","providerID":"openai","modelID":"gpt-5.4"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(usageDir, "turns.usage.json"), []byte(`{"version":2,"turns":[{"id":"m1","role":"assistant","tokens":{"input":1000,"output":100,"cache":{"read":9000}},"toolCallsTotal":2,"toolCallsFailed":0}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	report, err := runAudit(auditOptions{
		Dir:      root,
		Model:    "neon",
		MinTools: 2,
		TopTools: 10,
	})
	if err != nil {
		t.Fatalf("runAudit failed: %v", err)
	}
	if report.ScannedSessions != 3 || report.MatchedTurns != 2 {
		t.Fatalf("unexpected counts: scanned=%d matched=%d", report.ScannedSessions, report.MatchedTurns)
	}
	if len(report.Buckets) != 2 {
		t.Fatalf("expected 2 neon buckets, got %+v", report.Buckets)
	}

	var nat, agy *BucketStats
	for i := range report.Buckets {
		switch report.Buckets[i].Runtime {
		case "native":
			nat = &report.Buckets[i]
		case "antigravity":
			agy = &report.Buckets[i]
		}
	}
	if nat == nil || agy == nil {
		t.Fatalf("missing expected runtime buckets: %+v", report.Buckets)
	}
	if nat.ToolsTotal != 4 || nat.ToolsFailed != 1 || nat.ToolErrRatePct != 25.0 {
		t.Fatalf("native tool stats mismatch: %+v", nat)
	}
	if nat.CacheHitPct == nil || *nat.CacheHitPct != 90.0 || nat.UncachedInPerTool != 1000.0 || nat.OutputPerTool != 125.0 {
		t.Fatalf("native token stats mismatch: %+v", nat)
	}
	if nat.CompactionTurns != 1 || nat.CacheDropTotal != 1 || nat.CacheDropMutated != 1 {
		t.Fatalf("native compaction/drop stats mismatch: %+v", nat)
	}
	if len(report.CacheDrops) != 1 || report.CacheDrops[0].Cause != "history_mutated" || report.CacheDrops[0].AvgBefore != 140000 {
		t.Fatalf("unexpected cache drop breakdown: %+v", report.CacheDrops)
	}

	var buf bytes.Buffer
	renderMarkdown(&buf, report)
	md := buf.String()
	for _, want := range []string{"gemini-4-neon-xhigh", "apply_patch", "history_mutated", "Equiv10/Tool"} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown report missing %q:\n%s", want, md)
		}
	}
}

func TestParseSinceAndRejectsInvalid(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	if ts, err := parseSince("7d", now); err != nil || !ts.Equal(now.Add(-7*24*time.Hour)) {
		t.Fatalf("7d: ts=%v err=%v", ts, err)
	}
	if ts, err := parseSince("24h", now); err != nil || !ts.Equal(now.Add(-24*time.Hour)) {
		t.Fatalf("24h: ts=%v err=%v", ts, err)
	}
	if ts, err := parseSince("2026-12-01", now); err != nil || ts.Year() != 2026 || ts.Month() != 12 || ts.Day() != 1 {
		t.Fatalf("date: ts=%v err=%v", ts, err)
	}
	if _, err := parseSince("-5d", now); err == nil {
		t.Fatal("expected negative duration to be rejected")
	}
	if _, err := parseSince("not-a-date", now); err == nil {
		t.Fatal("expected invalid since to be rejected")
	}
}

func jsonInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestCacheAccountingRequiresCompleteCoverage(t *testing.T) {
	root := t.TempDir()
	add := func(model, id string, input, read, write, covered int) {
		meta := sessionMeta{ID: id, Runtime: "native", ModelID: model}
		line := fmt.Sprintf(`{"info":{"id":"t","role":"assistant","tokens":{"input":%d,"cache":{"read":%d,"write":%d},"reportedCacheInput":%d}}}`, input, read, write, covered)
		writeFixtureSession(t, root, id, meta, []string{line})
	}
	add("full", "a", 100, 900, 9000, 10000)
	add("cold", "b", 0, 0, 1000, 1000)
	add("missing", "c", 1000, 0, 0, 0)
	add("mixed", "d", 0, 1000, 0, 1000)
	add("mixed", "e", 20, 0, 0, 0)
	rep, err := runAudit(auditOptions{Dir: root})
	if err != nil {
		t.Fatal(err)
	}
	if rep.MatchedTurns != 5 || len(rep.Buckets) != 4 {
		t.Fatalf("lost usage: %+v", rep)
	}
	for _, b := range rep.Buckets {
		switch b.Model {
		case "full", "cold":
			want := 0.0
			if b.Model == "full" {
				want = 9.0
			}
			if b.CacheHitPct == nil || *b.CacheHitPct != want {
				t.Errorf("%s: want %.1f%%, got %+v", b.Model, want, b)
			}
		default:
			if b.CacheHitPct != nil {
				t.Errorf("%s: incomplete coverage reported as %v", b.Model, *b.CacheHitPct)
			}
		}
	}
	var buf bytes.Buffer
	renderMarkdown(&buf, rep)
	if strings.Count(buf.String(), "n/a") != 2 {
		t.Errorf("missing unknown rates: %s", buf.String())
	}
}
