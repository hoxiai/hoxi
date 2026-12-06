package main

// Advanced multi-package, concurrency, and cross-module tasks exercising LSP
// type resolution, cross-file refactoring, multiline search, and race checks.

func taskGoMultiPkgInterfaceRefactor() Task {
	return Task{
		ID:          "go_multipkg_refactor",
		Language:    "go",
		Category:    "multi-pkg-refactor",
		Description: "Refactor a Store interface signature across 4 Go packages (domain, store, service, api)",
		RequireTool: "go",
		VerifyCmd:   []string{"go", "test", "-race", "-count=1", "./..."},
		Prompt: `Refactor the cross-package Store interface in this Go module:
1. Update pkg/domain.Store.Save(ctx context.Context, rec Record) to return (string, error) where the string is the persisted record ID.
2. Update all Store implementations (pkg/store.MemoryStore and pkg/store.PrefixStore) so Save validates non-empty rec.Key, assigns an ID when rec.ID == "", persists the record, and returns (id, nil).
3. Update all callers in pkg/service and pkg/api to propagate the returned ID.
4. Run 'go test -race ./...' across all packages until every test passes without modifying acceptance tests.`,
		Files: map[string]string{
			"go.mod": "module evalmultipkg\n\ngo 1.22\n",
			"pkg/domain/store.go": `package domain

import "context"

type Record struct {
	ID    string
	Key   string
	Value string
}

type Store interface {
	Save(ctx context.Context, rec Record) error
	Get(ctx context.Context, id string) (Record, bool)
}
`,
			"pkg/store/memory.go": `package store

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"evalmultipkg/pkg/domain"
)

type MemoryStore struct {
	mu   sync.RWMutex
	seq  int
	rows map[string]domain.Record
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{rows: make(map[string]domain.Record)}
}

func (m *MemoryStore) Save(ctx context.Context, rec domain.Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if rec.Key == "" {
		return errors.New("key required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec.ID == "" {
		m.seq++
		rec.ID = fmt.Sprintf("rec_%d", m.seq)
	}
	m.rows[rec.ID] = rec
	return nil
}

func (m *MemoryStore) Get(_ context.Context, id string) (domain.Record, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.rows[id]
	return r, ok
}
`,
			"pkg/store/prefix.go": `package store

import (
	"context"

	"evalmultipkg/pkg/domain"
)

type PrefixStore struct {
	Prefix string
	Inner  domain.Store
}

func (p *PrefixStore) Save(ctx context.Context, rec domain.Record) error {
	if p.Prefix != "" && rec.Key != "" {
		rec.Key = p.Prefix + ":" + rec.Key
	}
	return p.Inner.Save(ctx, rec)
}

func (p *PrefixStore) Get(ctx context.Context, id string) (domain.Record, bool) {
	return p.Inner.Get(ctx, id)
}
`,
			"pkg/service/ingest.go": `package service

import (
	"context"
	"strings"

	"evalmultipkg/pkg/domain"
)

type IngestService struct {
	Store domain.Store
}

func (s *IngestService) Put(ctx context.Context, key, val string) (string, error) {
	rec := domain.Record{Key: strings.TrimSpace(key), Value: val}
	if err := s.Store.Save(ctx, rec); err != nil {
		return "", err
	}
	return rec.ID, nil
}
`,
			"pkg/api/handler.go": `package api

import (
	"context"

	"evalmultipkg/pkg/service"
)

type Response struct {
	ID string
}

type Handler struct {
	Svc *service.IngestService
}

func (h *Handler) Create(ctx context.Context, key, val string) (Response, error) {
	id, err := h.Svc.Put(ctx, key, val)
	if err != nil {
		return Response{}, err
	}
	return Response{ID: id}, nil
}
`,
		},
		AcceptanceTests: map[string]string{
			"pkg/api/handler_test.go": `package api

import (
	"context"
	"testing"

	"evalmultipkg/pkg/domain"
	"evalmultipkg/pkg/service"
	"evalmultipkg/pkg/store"
)

func TestHandlerCreatePropagatesGeneratedIDThroughPrefixStore(t *testing.T) {
	var _ domain.Store = (*store.MemoryStore)(nil)
	var _ domain.Store = (*store.PrefixStore)(nil)

	mem := store.NewMemoryStore()
	pref := &store.PrefixStore{Prefix: "tenantA", Inner: mem}
	h := &Handler{Svc: &service.IngestService{Store: pref}}

	resp, err := h.Create(context.Background(), "  alpha ", "42")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if resp.ID == "" {
		t.Fatal("expected generated ID to be returned through Store.Save -> Service.Put -> Handler.Create")
	}
	got, ok := pref.Get(context.Background(), resp.ID)
	if !ok {
		t.Fatalf("expected stored record for ID %q", resp.ID)
	}
	if got.Key != "tenantA:alpha" || got.Value != "42" {
		t.Fatalf("unexpected record: %+v", got)
	}
	if _, err := h.Create(context.Background(), "   ", "bad"); err == nil {
		t.Fatal("expected empty key to fail validation")
	}
}
`,
		},
	}
}

func taskGoConcurrentWorkerPool() Task {
	return Task{
		ID:          "go_worker_pool",
		Language:    "go",
		Category:    "concurrency",
		Description: "Fix data race, cancellation deadlock, and panic recovery in a bounded Go worker pool",
		RequireTool: "go",
		VerifyCmd:   []string{"go", "test", "-race", "-count=2", "./..."},
		Prompt: `Fix all bugs in pool.go so that all tests in pool_test.go pass under 'go test -race -count=2 ./...'.
Do not weaken or modify pool_test.go.`,
		Files: map[string]string{
			"go.mod": "module evalpool\n\ngo 1.22\n",
			"pool.go": `package evalpool

import (
	"context"
)

// Map runs fn over items using at most concurrency workers, preserving input
// order in the returned slice. If fn panics, convert the panic into an error.
// Stop promptly when ctx is canceled and return ctx.Err().
func Map[T any, R any](ctx context.Context, concurrency int, items []T, fn func(context.Context, T) (R, error)) ([]R, error) {
	if concurrency < 1 {
		concurrency = 1
	}
	out := make([]R, len(items))
	var firstErr error
	ch := make(chan int)
	done := make(chan struct{})
	for w := 0; w < concurrency; w++ {
		go func() {
			for idx := range ch {
				res, err := fn(ctx, items[idx])
				if err != nil && firstErr == nil {
					firstErr = err
				}
				out[idx] = res
			}
			done <- struct{}{}
		}()
	}
	for i := range items {
		ch <- i
	}
	close(ch)
	for w := 0; w < concurrency; w++ {
		<-done
	}
	return out, firstErr
}
`,
		},
		AcceptanceTests: map[string]string{
			"pool_test.go": `package evalpool

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMapPreservesOrderAndRespectsConcurrency(t *testing.T) {
	items := []int{1, 2, 3, 4, 5, 6, 7, 8}
	var active, peak atomic.Int32
	got, err := Map(context.Background(), 3, items, func(_ context.Context, v int) (int, error) {
		cur := active.Add(1)
		for {
			old := peak.Load()
			if cur <= old || peak.CompareAndSwap(old, cur) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
		active.Add(-1)
		return v * 10, nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if peak.Load() > 3 {
		t.Fatalf("exceeded concurrency limit 3: peak=%d", peak.Load())
	}
	for i, v := range items {
		if got[i] != v*10 {
			t.Fatalf("order mismatch at %d: got %d want %d", i, got[i], v*10)
		}
	}
}

func TestMapHandlesErrorsAndPanicsRaceFree(t *testing.T) {
	items := []int{1, 2, 3, 4, 5, 6}
	_, err := Map(context.Background(), 4, items, func(_ context.Context, v int) (int, error) {
		if v == 3 {
			panic("boom-worker")
		}
		if v == 4 {
			return 0, errors.New("plain-err")
		}
		return v, nil
	})
	if err == nil {
		t.Fatal("expected error from panic/error worker")
	}
	if !strings.Contains(err.Error(), "boom-worker") && !strings.Contains(err.Error(), "plain-err") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMapStopsPromptlyOnCancelWithoutLeakingGoroutines(t *testing.T) {
	before := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(context.Background())
	items := make([]int, 50)
	var started atomic.Int32
	_, err := Map(ctx, 4, items, func(c context.Context, v int) (int, error) {
		if started.Add(1) == 2 {
			cancel()
		}
		select {
		case <-c.Done():
			return 0, c.Err()
		case <-time.After(200 * time.Millisecond):
			return v, nil
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	time.Sleep(30 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before+4 {
		t.Fatalf("goroutine leak detected: before=%d after=%d", before, after)
	}
}
`,
		},
	}
}

func taskJSMultiModulePipeline() Task {
	return Task{
		ID:          "js_esm_pipeline",
		Language:    "javascript",
		Category:    "multi-file-refactor",
		Description: "Fix cross-module schema normalization and deterministic aggregation across 4 ESM modules",
		RequireTool: "node",
		VerifyCmd:   []string{"node", "--test", "pipeline.test.mjs"},
		Prompt: `Fix the cross-module bugs across parser.mjs, normalizer.mjs, aggregator.mjs, and index.mjs so 'node --test pipeline.test.mjs' passes.
Inspect all modules first and do not modify pipeline.test.mjs.`,
		Files: map[string]string{
			"parser.mjs": `export function parseLines(raw) {
  return raw
    .split("\n")
    .map(l => l.trim())
    .filter(Boolean)
    .map(line => {
      const [service, ms] = line.split(",");
      return { service, latencyMs: Number(ms) };
    });
}
`,
			"normalizer.mjs": `export function normalizeEvent(evt) {
  return {
    service: evt.service.toLowerCase(),
    latencyMs: evt.latencyMs,
  };
}
`,
			"aggregator.mjs": `export function summarize(events) {
  const map = new Map();
  for (const e of events) {
    const cur = map.get(e.service) || { count: 0, total: 0, max: 0 };
    cur.count += 1;
    cur.total += e.latencyMs;
    if (e.latencyMs > cur.max) cur.max = e.latencyMs;
    map.set(e.service, cur);
  }
  return Object.fromEntries(map.entries());
}
`,
			"index.mjs": `import { parseLines } from "./parser.mjs";
import { normalizeEvent } from "./normalizer.mjs";
import { summarize } from "./aggregator.mjs";

export function runPipeline(raw) {
  const parsed = parseLines(raw);
  const normalized = parsed.map(normalizeEvent);
  return summarize(normalized);
}
`,
		},
		AcceptanceTests: map[string]string{
			"pipeline.test.mjs": `import test from "node:test";
import assert from "node:assert/strict";
import { runPipeline } from "./index.mjs";

test("ignores comments/invalid rows, trims service names, computes avg & sorted keys", () => {
  const raw = [
    "# header comment",
    " Auth , 100 , ok ",
    "billing, not-a-number, ok",
    "AUTH, 200, err",
    "  , 50, ok",
    "billing, 40, ok",
    "billing, -5, ok",
  ].join("\n");

  const out = runPipeline(raw);
  assert.deepEqual(Object.keys(out), ["auth", "billing"]);
  assert.deepEqual(out.auth, { count: 2, errors: 1, total: 300, avg: 150, max: 200 });
  assert.deepEqual(out.billing, { count: 1, errors: 0, total: 40, avg: 40, max: 40 });
});
`,
		},
	}
}

func taskPyDependencyGraph() Task {
	return Task{
		ID:          "py_dep_graph",
		Language:    "python",
		Category:    "algorithm-refactor",
		Description: "Implement deterministic topological order and cycle detection across a multi-file Python package",
		RequireTool: "python3",
		VerifyCmd:   []string{"python3", "-m", "unittest", "discover", "-s", ".", "-p", "test_*.py"},
		Prompt: `Fix the multi-file Python task scheduler in models.py, graph.py, and scheduler.py so that 'python3 -m unittest discover -s . -p test_*.py' passes.
Inspect all files first and do not modify test_scheduler.py.`,
		Files: map[string]string{
			"models.py": `from dataclasses import dataclass, field
from typing import List


@dataclass
class TaskSpec:
    id: str
    depends_on: List[str] = field(default_factory=list)


class CycleError(ValueError):
    def __init__(self, cycle: List[str]):
        self.cycle = cycle
        super().__init__("dependency cycle: " + " -> ".join(cycle))
`,
			"graph.py": `from typing import Dict, List
from models import TaskSpec


class DependencyGraph:
    def __init__(self, specs: List[TaskSpec]):
        self.specs: Dict[str, TaskSpec] = {s.id: s for s in specs}

    def topo_order(self) -> List[str]:
        return list(self.specs.keys())
`,
			"scheduler.py": `from typing import List
from graph import DependencyGraph
from models import TaskSpec


class PlanScheduler:
    def __init__(self, specs: List[TaskSpec]):
        self.graph = DependencyGraph(specs)

    def build_plan(self) -> List[str]:
        return self.graph.topo_order()
`,
		},
		AcceptanceTests: map[string]string{
			"test_scheduler.py": `import unittest
from models import CycleError, TaskSpec
from scheduler import PlanScheduler


class TestPlanScheduler(unittest.TestCase):
    def test_deterministic_lexical_topological_order(self):
        specs = [
            TaskSpec("deploy", ["build", "migrate"]),
            TaskSpec("migrate", ["lint"]),
            TaskSpec("build", ["lint"]),
            TaskSpec("lint", []),
            TaskSpec("audit", []),
        ]
        plan = PlanScheduler(specs).build_plan()
        self.assertEqual(plan, ["audit", "lint", "build", "migrate", "deploy"])

    def test_unknown_dependency_raises_key_error(self):
        with self.assertRaises(KeyError):
            PlanScheduler([TaskSpec("a", ["missing"])]).build_plan()

    def test_cycle_raises_cycle_error_with_loop(self):
        specs = [
            TaskSpec("a", ["c"]),
            TaskSpec("b", ["a"]),
            TaskSpec("c", ["b"]),
        ]
        with self.assertRaises(CycleError) as ctx:
            PlanScheduler(specs).build_plan()
        cycle = ctx.exception.cycle
        self.assertGreaterEqual(len(cycle), 4)
        self.assertEqual(cycle[0], cycle[-1])
        self.assertEqual(set(cycle), {"a", "b", "c"})


if __name__ == "__main__":
    unittest.main()
`,
		},
	}
}
