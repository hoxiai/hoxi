package browser

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

type metricResponseWriter struct {
	http.ResponseWriter
	status int
	errMsg string
}

func (w *metricResponseWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *metricResponseWriter) Write(p []byte) (int, error) {
	if w.errMsg == "" {
		var body struct {
			Error string `json:"error"`
			Batch *struct {
				OK            *bool  `json:"ok"`
				FailedError   string `json:"failedError"`
				StoppedReason string `json:"stoppedReason"`
			} `json:"batch"`
		}
		if json.Unmarshal(p, &body) == nil {
			if w.status >= 400 && body.Error != "" {
				w.errMsg = body.Error
			} else if body.Batch != nil && body.Batch.OK != nil && !*body.Batch.OK {
				if msg := strings.TrimSpace(body.Batch.FailedError); msg != "" {
					w.errMsg = msg
				} else if reason := strings.TrimSpace(body.Batch.StoppedReason); reason != "" {
					w.errMsg = "batch_" + reason
				} else {
					w.errMsg = "batch_failed"
				}
			}
		}
	}
	return w.ResponseWriter.Write(p)
}

const maxMetricLatenciesPerAction = 200

type actionMetricBucket struct {
	Calls       int64
	Succeeded   int64
	Failed      int64
	latenciesMs []int64
}

type browserMetrics struct {
	mu           sync.Mutex
	startedAt    int64
	totalCalls   int64
	totalFailed  int64
	byAction     map[string]*actionMetricBucket
	byMode       map[string]int64
	byErrorClass map[string]int64
}

func newBrowserMetrics() *browserMetrics {
	return &browserMetrics{
		startedAt:    time.Now().UnixMilli(),
		byAction:     make(map[string]*actionMetricBucket),
		byMode:       make(map[string]int64),
		byErrorClass: make(map[string]int64),
	}
}

func classifyBrowserError(status int, errMsg string) string {
	ml := strings.ToLower(strings.TrimSpace(errMsg))
	switch {
	case status == http.StatusBadRequest || strings.Contains(ml, "is only valid for") || strings.Contains(ml, "must be between") || strings.Contains(ml, "unknown browser action"):
		return "validation"
	case strings.Contains(ml, "invalid selector"):
		return "selector_invalid"
	case strings.Contains(ml, "is stale") || strings.Contains(ml, "expired; call snapshot"):
		return "stale_ref"
	case strings.Contains(ml, "is disabled"):
		return "disabled"
	case strings.Contains(ml, "is obscured"):
		return "obscured"
	case strings.Contains(ml, "not found") || strings.Contains(ml, "not visible"):
		return "not_found"
	case strings.Contains(ml, "manual control"):
		return "manual_control"
	case strings.Contains(ml, "timed out") || strings.Contains(ml, "deadline exceeded"):
		return "timeout"
	case strings.Contains(ml, "page navigated while") || strings.Contains(ml, "-32000"):
		return "cdp_transient"
	case strings.Contains(ml, "net::err_") || strings.Contains(ml, "page load error") || strings.Contains(ml, "navigation failed"):
		return "network_load"
	case strings.Contains(ml, "grounding") || strings.Contains(ml, "secure_field_requires_manual_input"):
		return "grounding"
	case strings.Contains(ml, "protected or sensitive") || strings.Contains(ml, "cannot close a browser"):
		return "policy"
	case strings.Contains(ml, "context canceled"):
		return "canceled"
	default:
		return "other"
	}
}

func (m *browserMetrics) record(action, mode string, dur time.Duration, status int, errMsg string) {
	if m == nil {
		return
	}
	act := strings.ToLower(strings.TrimSpace(action))
	if act == "" {
		act = "unknown"
	}
	failed := status >= 400 || strings.TrimSpace(errMsg) != ""
	ms := max(int64(0), dur.Milliseconds())

	m.mu.Lock()
	defer m.mu.Unlock()
	m.totalCalls++
	if failed {
		m.totalFailed++
		cls := classifyBrowserError(status, errMsg)
		m.byErrorClass[cls]++
	}
	if mode != "" {
		m.byMode[mode]++
	}
	b := m.byAction[act]
	if b == nil {
		b = &actionMetricBucket{}
		m.byAction[act] = b
	}
	b.Calls++
	if failed {
		b.Failed++
	} else {
		b.Succeeded++
	}
	if len(b.latenciesMs) >= maxMetricLatenciesPerAction {
		copy(b.latenciesMs, b.latenciesMs[1:])
		b.latenciesMs[len(b.latenciesMs)-1] = ms
	} else {
		b.latenciesMs = append(b.latenciesMs, ms)
	}
}

func percentileMs(samples []int64, p float64) int64 {
	if len(samples) == 0 {
		return 0
	}
	cp := append([]int64(nil), samples...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	idx := int(math.Ceil(p*float64(len(cp)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

// MetricsSnapshot returns privacy-safe aggregate browser accuracy and latency
// metrics (no URLs, selectors, or page content).
func (m *browserMetrics) snapshot(reset bool) map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()

	okRate := 100.0
	if m.totalCalls > 0 {
		okRate = math.Round(float64(m.totalCalls-m.totalFailed)/float64(m.totalCalls)*10000) / 100
	}
	actions := make(map[string]map[string]any, len(m.byAction))
	for act, b := range m.byAction {
		rate := 100.0
		if b.Calls > 0 {
			rate = math.Round(float64(b.Succeeded)/float64(b.Calls)*10000) / 100
		}
		actions[act] = map[string]any{
			"calls":     b.Calls,
			"succeeded": b.Succeeded,
			"failed":    b.Failed,
			"okRate":    rate,
			"p50Ms":     percentileMs(b.latenciesMs, 0.50),
			"p95Ms":     percentileMs(b.latenciesMs, 0.95),
		}
	}
	modes := make(map[string]int64, len(m.byMode))
	for k, v := range m.byMode {
		modes[k] = v
	}
	errClasses := make(map[string]int64, len(m.byErrorClass))
	for k, v := range m.byErrorClass {
		errClasses[k] = v
	}
	out := map[string]any{
		"startedAt":    m.startedAt,
		"totalCalls":   m.totalCalls,
		"totalFailed":  m.totalFailed,
		"okRate":       okRate,
		"byAction":     actions,
		"byMode":       modes,
		"byErrorClass": errClasses,
	}
	if reset {
		m.startedAt = time.Now().UnixMilli()
		m.totalCalls = 0
		m.totalFailed = 0
		m.byAction = make(map[string]*actionMetricBucket)
		m.byMode = make(map[string]int64)
		m.byErrorClass = make(map[string]int64)
	}
	return out
}

// MetricsSnapshot exposes a read-only aggregate browser accuracy scorecard.
func (s *Service) MetricsSnapshot() map[string]any {
	if s == nil || s.metrics == nil {
		return map[string]any{"totalCalls": 0, "totalFailed": 0, "okRate": 100.0}
	}
	return s.metrics.snapshot(false)
}

func (s *Service) serveMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	agent, err := s.authenticate(r)
	if err != nil || agent {
		fail(w, 403, errors.New("only UI may inspect browser metrics"))
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		fail(w, 405, errors.New("GET or POST required"))
		return
	}
	if s.metrics == nil {
		writeJSON(w, 200, map[string]any{"totalCalls": 0, "totalFailed": 0, "okRate": 100.0})
		return
	}
	writeJSON(w, 200, s.metrics.snapshot(r.Method == http.MethodPost))
}
