// Command tokenaudit inspects persisted Hoxi session logs (~/.hoxi/sessions)
// and summarizes real token consumption, prefix cache hit rates, cache-drop
// causes, compaction counts, and per-tool failure rates grouped by
// (runtime, provider, model). It is strictly read-only and never reads
// credentials, provider configs, or prompt bodies.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	defaultMaxLineBytes = 16 << 20
	maxMetaFileBytes    = 4 << 20
)

type auditOptions struct {
	Dir       string
	Model     string
	Runtime   string
	Provider  string
	Since     string
	MinTools  int
	MaxTools  int
	JSON      bool
	TopTools  int
	sinceTime time.Time
	runtimes  map[string]bool
}

type sessionMeta struct {
	ID         string `json:"id"`
	Runtime    string `json:"runtime"`
	ProviderID string `json:"providerID"`
	ModelID    string `json:"modelID"`
	CreatedAt  int64  `json:"createdAt"`
	UpdatedAt  int64  `json:"updatedAt"`
}

type cacheDropInfo struct {
	Cause  string `json:"cause,omitempty"`
	Before int    `json:"before,omitempty"`
	After  int    `json:"after,omitempty"`
}

type summaryTokens struct {
	Input     int `json:"input"`
	Output    int `json:"output"`
	Reasoning int `json:"reasoning"`
}

type turnTokens struct {
	ReportedCacheInput int64          `json:"reportedCacheInput,omitempty"`
	Input              int            `json:"input"`
	Output             int            `json:"output"`
	Reasoning          int            `json:"reasoning"`
	Context            int            `json:"context"`
	Total              int            `json:"total"`
	CacheDrop          *cacheDropInfo `json:"cacheDrop,omitempty"`
	Summary            *summaryTokens `json:"summary,omitempty"`
	Cache              struct {
		Read  int `json:"read"`
		Write int `json:"write"`
	} `json:"cache"`
}

type turnTime struct {
	Created   int64 `json:"created"`
	Completed int64 `json:"completed"`
}

type turnInfo struct {
	ID         string      `json:"id"`
	Role       string      `json:"role"`
	ProviderID string      `json:"providerID"`
	ModelID    string      `json:"modelID"`
	Time       turnTime    `json:"time"`
	Tokens     *turnTokens `json:"tokens,omitempty"`
}

type toolPart struct {
	ID        string `json:"id"`
	MessageID string `json:"messageID"`
	Type      string `json:"type"`
	Tool      string `json:"tool"`
	State     *struct {
		Status string `json:"status"`
	} `json:"state,omitempty"`
}

type turnLogLine struct {
	Info *turnInfo `json:"info,omitempty"`
	Part *toolPart `json:"part,omitempty"`
}

type usageCacheDoc struct {
	Turns []struct {
		ID              string      `json:"id"`
		Role            string      `json:"role"`
		ProviderID      string      `json:"providerID"`
		ModelID         string      `json:"modelID"`
		Created         int64       `json:"created"`
		Completed       int64       `json:"completed"`
		Tokens          *turnTokens `json:"tokens,omitempty"`
		ToolCallsTotal  int         `json:"toolCallsTotal"`
		ToolCallsFailed int         `json:"toolCallsFailed"`
	} `json:"turns"`
}

type bucketKey struct {
	Runtime  string `json:"runtime"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

type BucketStats struct {
	Runtime            string   `json:"runtime"`
	Provider           string   `json:"provider"`
	Model              string   `json:"model"`
	Sessions           int      `json:"sessions"`
	Turns              int      `json:"turns"`
	ToolsTotal         int      `json:"toolsTotal"`
	ToolsFailed        int      `json:"toolsFailed"`
	ToolErrRatePct     float64  `json:"toolErrRatePct"`
	InputTokens        int64    `json:"inputTokens"`
	CacheReadTokens    int64    `json:"cacheReadTokens"`
	CacheWriteTokens   int64    `json:"cacheWriteTokens"`
	OutputTokens       int64    `json:"outputTokens"`
	ReportedCacheInput int64    `json:"reportedCacheInput"`
	CacheHitPct        *float64 `json:"cacheHitPct"`
	UncachedInPerTool  float64  `json:"uncachedInPerTool"`
	CacheReadPerTool   float64  `json:"cacheReadPerTool"`
	OutputPerTool      float64  `json:"outputPerTool"`
	Equiv10PerTool     float64  `json:"equiv10PerTool"`
	Equiv25PerTool     float64  `json:"equiv25PerTool"`
	PeakContextP50     int      `json:"peakContextP50"`
	PeakContextMax     int      `json:"peakContextMax"`
	CompactionTurns    int      `json:"compactionTurns"`
	CacheDropTotal     int      `json:"cacheDropTotal"`
	CacheDropMutated   int      `json:"cacheDropMutated"`
	CacheDropUnchanged int      `json:"cacheDropUnchanged"`
	CacheDropOther     int      `json:"cacheDropOther"`
	sessionSet         map[string]bool
	contexts           []int
}

type ToolStats struct {
	Runtime    string  `json:"runtime"`
	Tool       string  `json:"tool"`
	Calls      int     `json:"calls"`
	Failed     int     `json:"failed"`
	ErrRatePct float64 `json:"errRatePct"`
}

type CacheDropCauseStats struct {
	Runtime   string `json:"runtime"`
	Cause     string `json:"cause"`
	Count     int    `json:"count"`
	AvgBefore int    `json:"avgBefore"`
	AvgAfter  int    `json:"avgAfter"`
	sumBefore int64
	sumAfter  int64
}

type AuditReport struct {
	SessionsDir     string                `json:"sessionsDir"`
	ScannedSessions int                   `json:"scannedSessions"`
	MatchedTurns    int                   `json:"matchedTurns"`
	Buckets         []BucketStats         `json:"buckets"`
	Tools           []ToolStats           `json:"tools"`
	CacheDrops      []CacheDropCauseStats `json:"cacheDrops,omitempty"`
}

func defaultSessionsDir() string {
	if hoxiHome := strings.TrimSpace(os.Getenv("HOXI_HOME")); hoxiHome != "" {
		return filepath.Join(hoxiHome, "sessions")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".hoxi", "sessions")
	}
	return ""
}

func parseSince(raw string, now time.Time) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	if strings.HasSuffix(raw, "d") {
		days, err := strconv.Atoi(strings.TrimSuffix(raw, "d"))
		if err != nil || days < 0 {
			return time.Time{}, fmt.Errorf("invalid -since duration %q", raw)
		}
		return now.Add(-time.Duration(days) * 24 * time.Hour), nil
	}
	if d, err := time.ParseDuration(raw); err == nil {
		if d < 0 {
			return time.Time{}, fmt.Errorf("negative -since duration %q", raw)
		}
		return now.Add(-d), nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if ts, err := time.Parse(layout, raw); err == nil {
			return ts, nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported -since format %q (use e.g. 24h, 7d, 2026-12-01)", raw)
}

func normalizeTimestamp(ts int64) time.Time {
	if ts <= 0 {
		return time.Time{}
	}
	if ts > 1_000_000_000_000 {
		return time.UnixMilli(ts)
	}
	return time.Unix(ts, 0)
}

func classifyCacheDropCause(cause string) string {
	c := strings.TrimSpace(cause)
	switch {
	case strings.HasPrefix(c, "history_mutated"):
		return "history_mutated"
	case c == "local_prefix_unchanged":
		return "local_prefix_unchanged"
	case c == "":
		return "unknown"
	default:
		return c
	}
}

func medianInt(vals []int) int {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]int(nil), vals...)
	sort.Ints(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 1 {
		return cp[mid]
	}
	return (cp[mid-1] + cp[mid]) / 2
}

func round1(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*10) / 10
}

type extractedTurn struct {
	Runtime     string
	Provider    string
	Model       string
	Timestamp   time.Time
	Tokens      *turnTokens
	ToolsTotal  int
	ToolsFailed int
	ToolCounts  map[string][2]int // tool -> [total, failed]
}

func readSessionMeta(path string) (sessionMeta, error) {
	f, err := os.Open(path)
	if err != nil {
		return sessionMeta{}, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxMetaFileBytes))
	if err != nil {
		return sessionMeta{}, err
	}
	var meta sessionMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return sessionMeta{}, err
	}
	return meta, nil
}

func readSessionTurns(sessionDir string, meta sessionMeta) ([]extractedTurn, error) {
	jsonlPath := filepath.Join(sessionDir, "turns.jsonl")
	if f, err := os.Open(jsonlPath); err == nil {
		defer f.Close()
		return parseTurnsJSONL(f, meta)
	}
	usagePath := filepath.Join(sessionDir, "turns.usage.json")
	f, err := os.Open(usagePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxMetaFileBytes))
	if err != nil {
		return nil, err
	}
	var doc usageCacheDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	out := make([]extractedTurn, 0, len(doc.Turns))
	for _, t := range doc.Turns {
		if t.Role != "assistant" || t.Tokens == nil {
			continue
		}
		prov := strings.TrimSpace(t.ProviderID)
		if prov == "" {
			prov = strings.TrimSpace(meta.ProviderID)
		}
		model := strings.TrimSpace(t.ModelID)
		if model == "" {
			model = strings.TrimSpace(meta.ModelID)
		}
		ts := normalizeTimestamp(t.Completed)
		if ts.IsZero() {
			ts = normalizeTimestamp(t.Created)
		}
		if ts.IsZero() {
			ts = normalizeTimestamp(meta.UpdatedAt)
		}
		out = append(out, extractedTurn{
			Runtime:     meta.Runtime,
			Provider:    prov,
			Model:       model,
			Timestamp:   ts,
			Tokens:      t.Tokens,
			ToolsTotal:  t.ToolCallsTotal,
			ToolsFailed: t.ToolCallsFailed,
		})
	}
	return out, nil
}

func parseTurnsJSONL(r io.Reader, meta sessionMeta) ([]extractedTurn, error) {
	infoKey := []byte(`"info"`)
	toolKey := []byte(`"tool"`)

	infos := make(map[string]turnInfo)
	order := make([]string, 0, 16)
	type partSummary struct {
		tool   string
		failed bool
	}
	partsByMsg := make(map[string]map[string]partSummary)

	br := bufio.NewReaderSize(r, 64*1024)
	for {
		raw, err := br.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		line := bytes.TrimSpace(raw)
		if len(line) > 0 && len(line) <= defaultMaxLineBytes && (bytes.Contains(line, infoKey) || bytes.Contains(line, toolKey)) {
			var entry turnLogLine
			if json.Unmarshal(line, &entry) == nil {
				switch {
				case entry.Info != nil && entry.Info.ID != "":
					if _, exists := infos[entry.Info.ID]; !exists {
						order = append(order, entry.Info.ID)
					}
					infos[entry.Info.ID] = *entry.Info
				case entry.Part != nil && entry.Part.ID != "" && entry.Part.MessageID != "":
					if entry.Part.Type == "tool" {
						if partsByMsg[entry.Part.MessageID] == nil {
							partsByMsg[entry.Part.MessageID] = make(map[string]partSummary)
						}
						name := strings.TrimSpace(entry.Part.Tool)
						if name == "" {
							name = "unknown"
						}
						failed := entry.Part.State != nil && entry.Part.State.Status == "error"
						partsByMsg[entry.Part.MessageID][entry.Part.ID] = partSummary{tool: name, failed: failed}
					} else if m := partsByMsg[entry.Part.MessageID]; m != nil {
						delete(m, entry.Part.ID)
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}

	out := make([]extractedTurn, 0, len(order))
	for _, id := range order {
		info := infos[id]
		if info.Role != "assistant" || info.Tokens == nil {
			continue
		}
		prov := strings.TrimSpace(info.ProviderID)
		if prov == "" {
			prov = strings.TrimSpace(meta.ProviderID)
		}
		model := strings.TrimSpace(info.ModelID)
		if model == "" {
			model = strings.TrimSpace(meta.ModelID)
		}
		ts := normalizeTimestamp(info.Time.Completed)
		if ts.IsZero() {
			ts = normalizeTimestamp(info.Time.Created)
		}
		if ts.IsZero() {
			ts = normalizeTimestamp(meta.UpdatedAt)
		}
		var toolsTotal, toolsFailed int
		counts := make(map[string][2]int)
		for _, ps := range partsByMsg[id] {
			toolsTotal++
			c := counts[ps.tool]
			c[0]++
			if ps.failed {
				toolsFailed++
				c[1]++
			}
			counts[ps.tool] = c
		}
		out = append(out, extractedTurn{
			Runtime:     meta.Runtime,
			Provider:    prov,
			Model:       model,
			Timestamp:   ts,
			Tokens:      info.Tokens,
			ToolsTotal:  toolsTotal,
			ToolsFailed: toolsFailed,
			ToolCounts:  counts,
		})
	}
	return out, nil
}

func runAudit(opts auditOptions) (AuditReport, error) {
	entries, err := os.ReadDir(opts.Dir)
	if err != nil {
		return AuditReport{}, err
	}

	modelFilter := strings.ToLower(strings.TrimSpace(opts.Model))
	provFilter := strings.ToLower(strings.TrimSpace(opts.Provider))

	buckets := make(map[bucketKey]*BucketStats)
	type toolKey struct{ runtime, tool string }
	toolMap := make(map[toolKey]*ToolStats)
	type dropKey struct{ runtime, cause string }
	dropMap := make(map[dropKey]*CacheDropCauseStats)

	report := AuditReport{SessionsDir: opts.Dir}

	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		sessDir := filepath.Join(opts.Dir, ent.Name())
		meta, err := readSessionMeta(filepath.Join(sessDir, "session.json"))
		if err != nil {
			continue
		}
		report.ScannedSessions++
		if meta.Runtime == "" {
			meta.Runtime = "unknown"
		}
		if len(opts.runtimes) > 0 && !opts.runtimes[strings.ToLower(meta.Runtime)] {
			continue
		}
		turns, err := readSessionTurns(sessDir, meta)
		if err != nil {
			continue
		}
		for _, tr := range turns {
			if tr.Tokens == nil {
				continue
			}
			if !opts.sinceTime.IsZero() && !tr.Timestamp.IsZero() && tr.Timestamp.Before(opts.sinceTime) {
				continue
			}
			if tr.ToolsTotal < opts.MinTools {
				continue
			}
			if opts.MaxTools > 0 && tr.ToolsTotal > opts.MaxTools {
				continue
			}
			if modelFilter != "" && !strings.Contains(strings.ToLower(tr.Model), modelFilter) {
				continue
			}
			if provFilter != "" && !strings.Contains(strings.ToLower(tr.Provider), provFilter) {
				continue
			}
			if tr.Tokens.Input == 0 && tr.Tokens.Cache.Read == 0 && tr.Tokens.Cache.Write == 0 && tr.Tokens.Output == 0 && tr.Tokens.Reasoning == 0 {
				continue
			}

			report.MatchedTurns++
			bk := bucketKey{
				Runtime:  tr.Runtime,
				Provider: nonEmpty(tr.Provider, "(none)"),
				Model:    nonEmpty(tr.Model, "(unknown)"),
			}
			st := buckets[bk]
			if st == nil {
				st = &BucketStats{
					Runtime:    bk.Runtime,
					Provider:   bk.Provider,
					Model:      bk.Model,
					sessionSet: make(map[string]bool),
				}
				buckets[bk] = st
			}
			st.sessionSet[meta.ID] = true
			st.Turns++
			st.ToolsTotal += tr.ToolsTotal
			st.ToolsFailed += tr.ToolsFailed
			st.InputTokens += int64(tr.Tokens.Input)
			st.CacheReadTokens += int64(tr.Tokens.Cache.Read)
			st.CacheWriteTokens += int64(tr.Tokens.Cache.Write)
			st.ReportedCacheInput += tr.Tokens.ReportedCacheInput
			st.OutputTokens += int64(tr.Tokens.Output + tr.Tokens.Reasoning)
			if tr.Tokens.Context > 0 {
				st.contexts = append(st.contexts, tr.Tokens.Context)
				if tr.Tokens.Context > st.PeakContextMax {
					st.PeakContextMax = tr.Tokens.Context
				}
			}
			if tr.Tokens.Summary != nil && (tr.Tokens.Summary.Input > 0 || tr.Tokens.Summary.Output > 0) {
				st.CompactionTurns++
			}
			if tr.Tokens.CacheDrop != nil {
				st.CacheDropTotal++
				normCause := classifyCacheDropCause(tr.Tokens.CacheDrop.Cause)
				switch normCause {
				case "history_mutated":
					st.CacheDropMutated++
				case "local_prefix_unchanged":
					st.CacheDropUnchanged++
				default:
					st.CacheDropOther++
				}
				dk := dropKey{runtime: tr.Runtime, cause: normCause}
				ds := dropMap[dk]
				if ds == nil {
					ds = &CacheDropCauseStats{Runtime: tr.Runtime, Cause: normCause}
					dropMap[dk] = ds
				}
				ds.Count++
				ds.sumBefore += int64(tr.Tokens.CacheDrop.Before)
				ds.sumAfter += int64(tr.Tokens.CacheDrop.After)
			}
			for toolName, c := range tr.ToolCounts {
				tk := toolKey{runtime: tr.Runtime, tool: toolName}
				ts := toolMap[tk]
				if ts == nil {
					ts = &ToolStats{Runtime: tr.Runtime, Tool: toolName}
					toolMap[tk] = ts
				}
				ts.Calls += c[0]
				ts.Failed += c[1]
			}
		}
	}

	report.Buckets = make([]BucketStats, 0, len(buckets))
	for _, st := range buckets {
		st.Sessions = len(st.sessionSet)
		st.PeakContextP50 = medianInt(st.contexts)
		if st.ToolsTotal > 0 {
			st.ToolErrRatePct = round1(float64(st.ToolsFailed) * 100 / float64(st.ToolsTotal))
		}
		if totalIn := st.InputTokens + st.CacheReadTokens + st.CacheWriteTokens; totalIn > 0 && st.ReportedCacheInput == totalIn {
			rate := round1(float64(st.CacheReadTokens) * 100 / float64(totalIn))
			st.CacheHitPct = &rate
		}
		denom := float64(st.ToolsTotal)
		if denom == 0 {
			denom = float64(st.Turns)
		}
		if denom > 0 {
			st.UncachedInPerTool = round1(float64(st.InputTokens) / denom)
			st.CacheReadPerTool = round1(float64(st.CacheReadTokens) / denom)
			st.OutputPerTool = round1(float64(st.OutputTokens) / denom)
			st.Equiv10PerTool = round1((float64(st.InputTokens) + 0.10*float64(st.CacheReadTokens) + 6.0*float64(st.OutputTokens)) / denom)
			st.Equiv25PerTool = round1((float64(st.InputTokens) + 0.25*float64(st.CacheReadTokens) + 6.0*float64(st.OutputTokens)) / denom)
		}
		report.Buckets = append(report.Buckets, *st)
	}
	sort.Slice(report.Buckets, func(i, j int) bool {
		if report.Buckets[i].Turns != report.Buckets[j].Turns {
			return report.Buckets[i].Turns > report.Buckets[j].Turns
		}
		if report.Buckets[i].Runtime != report.Buckets[j].Runtime {
			return report.Buckets[i].Runtime < report.Buckets[j].Runtime
		}
		return report.Buckets[i].Model < report.Buckets[j].Model
	})

	report.Tools = make([]ToolStats, 0, len(toolMap))
	for _, ts := range toolMap {
		if ts.Calls > 0 {
			ts.ErrRatePct = round1(float64(ts.Failed) * 100 / float64(ts.Calls))
		}
		report.Tools = append(report.Tools, *ts)
	}
	sort.Slice(report.Tools, func(i, j int) bool {
		if report.Tools[i].Calls != report.Tools[j].Calls {
			return report.Tools[i].Calls > report.Tools[j].Calls
		}
		if report.Tools[i].Runtime != report.Tools[j].Runtime {
			return report.Tools[i].Runtime < report.Tools[j].Runtime
		}
		return report.Tools[i].Tool < report.Tools[j].Tool
	})
	if opts.TopTools > 0 && len(report.Tools) > opts.TopTools {
		report.Tools = report.Tools[:opts.TopTools]
	}

	report.CacheDrops = make([]CacheDropCauseStats, 0, len(dropMap))
	for _, ds := range dropMap {
		if ds.Count > 0 {
			ds.AvgBefore = int(ds.sumBefore / int64(ds.Count))
			ds.AvgAfter = int(ds.sumAfter / int64(ds.Count))
		}
		report.CacheDrops = append(report.CacheDrops, *ds)
	}
	sort.Slice(report.CacheDrops, func(i, j int) bool {
		if report.CacheDrops[i].Count != report.CacheDrops[j].Count {
			return report.CacheDrops[i].Count > report.CacheDrops[j].Count
		}
		return report.CacheDrops[i].Cause < report.CacheDrops[j].Cause
	})

	return report, nil
}

func nonEmpty(v, fallback string) string {
	if t := strings.TrimSpace(v); t != "" {
		return t
	}
	return fallback
}

func renderMarkdown(w io.Writer, r AuditReport) {
	fmt.Fprintf(w, "# Hoxi Token Audit\n\n")
	fmt.Fprintf(w, "- Sessions dir: `%s`\n- Scanned sessions: **%d** | Matched assistant turns: **%d**\n\n", r.SessionsDir, r.ScannedSessions, r.MatchedTurns)
	if len(r.Buckets) == 0 {
		fmt.Fprintln(w, "_No matching assistant turns found._")
		return
	}
	fmt.Fprintln(w, "## Token Efficiency by (Runtime, Provider, Model)")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "| Runtime | Provider | Model | Turns | Tools | Err% | CacheHit% | UncachedIn/Tool | CacheRead/Tool | Out/Tool | Equiv10/Tool | Equiv25/Tool | PeakCtx P50/Max | Compacts | Drops (Mut/Unch) |")
	fmt.Fprintln(w, "| :--- | :--- | :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
	for _, b := range r.Buckets {
		cacheHit := "n/a"
		if b.CacheHitPct != nil {
			cacheHit = fmt.Sprintf("%.1f%%", *b.CacheHitPct)
		}
		fmt.Fprintf(w, "| %s | %s | %s | %d | %d | %.1f%% | %s | %.0f | %.0f | %.0f | %.0f | %.0f | %d / %d | %d | %d (%d/%d) |\n",
			b.Runtime, b.Provider, b.Model, b.Turns, b.ToolsTotal, b.ToolErrRatePct, cacheHit,
			b.UncachedInPerTool, b.CacheReadPerTool, b.OutputPerTool, b.Equiv10PerTool, b.Equiv25PerTool,
			b.PeakContextP50, b.PeakContextMax, b.CompactionTurns, b.CacheDropTotal, b.CacheDropMutated, b.CacheDropUnchanged)
	}
	if len(r.Tools) > 0 {
		fmt.Fprintln(w, "\n## Top Tool Call & Error Rates")
		fmt.Fprintln(w, "")
		fmt.Fprintln(w, "| Runtime | Tool | Calls | Failed | Err% |")
		fmt.Fprintln(w, "| :--- | :--- | ---: | ---: | ---: |")
		for _, t := range r.Tools {
			fmt.Fprintf(w, "| %s | `%s` | %d | %d | %.1f%% |\n", t.Runtime, t.Tool, t.Calls, t.Failed, t.ErrRatePct)
		}
	}
	if len(r.CacheDrops) > 0 {
		fmt.Fprintln(w, "\n## Prefix Cache Drop Breakdown")
		fmt.Fprintln(w, "")
		fmt.Fprintln(w, "| Runtime | Cause | Count | Avg Before | Avg After |")
		fmt.Fprintln(w, "| :--- | :--- | ---: | ---: | ---: |")
		for _, d := range r.CacheDrops {
			fmt.Fprintf(w, "| %s | `%s` | %d | %d | %d |\n", d.Runtime, d.Cause, d.Count, d.AvgBefore, d.AvgAfter)
		}
	}
}

func main() {
	var opts auditOptions
	flag.StringVar(&opts.Dir, "dir", defaultSessionsDir(), "Hoxi sessions directory (default: $HOXI_HOME/sessions or ~/.hoxi/sessions)")
	flag.StringVar(&opts.Model, "model", "", "Case-insensitive modelID substring filter (e.g. neon)")
	flag.StringVar(&opts.Runtime, "runtime", "", "Comma-separated runtime filter (e.g. native,antigravity)")
	flag.StringVar(&opts.Provider, "provider", "", "Case-insensitive providerID substring filter")
	flag.StringVar(&opts.Since, "since", "", "Only include turns since duration or date (e.g. 24h, 7d, 2026-12-01)")
	flag.IntVar(&opts.MinTools, "min-tools", 0, "Minimum tool calls per assistant turn")
	flag.IntVar(&opts.MaxTools, "max-tools", 0, "Maximum tool calls per assistant turn (0 = unbounded)")
	flag.IntVar(&opts.TopTools, "top-tools", 20, "Maximum rows in tool breakdown table (0 = all)")
	flag.BoolVar(&opts.JSON, "json", false, "Emit JSON report instead of Markdown")
	flag.Parse()

	if strings.TrimSpace(opts.Dir) == "" {
		fmt.Fprintln(os.Stderr, "tokenaudit: -dir is required when home directory cannot be resolved")
		os.Exit(1)
	}
	sinceTime, err := parseSince(opts.Since, time.Now())
	if err != nil {
		fmt.Fprintf(os.Stderr, "tokenaudit: %v\n", err)
		os.Exit(1)
	}
	opts.sinceTime = sinceTime
	if strings.TrimSpace(opts.Runtime) != "" {
		opts.runtimes = make(map[string]bool)
		for _, part := range strings.Split(opts.Runtime, ",") {
			if rt := strings.ToLower(strings.TrimSpace(part)); rt != "" {
				opts.runtimes[rt] = true
			}
		}
	}

	report, err := runAudit(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tokenaudit: %v\n", err)
		os.Exit(1)
	}
	if opts.JSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(os.Stderr, "tokenaudit: %v\n", err)
			os.Exit(1)
		}
		return
	}
	renderMarkdown(os.Stdout, report)
}
