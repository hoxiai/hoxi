package orchestration

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

// maxPlanFileSize caps how much of a persisted plan file is read. Plan prompts
// are already limited to 120k characters, so a plan that exceeds this is
// corrupt rather than legitimate.
const maxPlanFileSize = 2 << 20

// Store persists convoy plans as one atomic JSON file per plan. Plans contain
// prompts and session references, so the directory is private to the user.
type Store struct {
	dir string
	mu  sync.Mutex
	seq map[string]uint64
}

func NewStore(dir string) *Store {
	return &Store{dir: strings.TrimSpace(dir), seq: make(map[string]uint64)}
}

func (s *Store) Save(plan Plan) error {
	return s.SaveSeq(plan, 0)
}

func (s *Store) SaveSeq(plan Plan, seq uint64) error {
	if s == nil || s.dir == "" {
		return errors.New("orchestration store is not configured")
	}
	if !validID(plan.ID) {
		return errors.New("invalid plan id")
	}
	data, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if seq > 0 && seq <= s.seq[plan.ID] {
		return nil
	}
	if err := hoxipaths.WriteFileAtomic(s.path(plan.ID), data, 0o600); err != nil {
		return err
	}
	if s.seq == nil {
		s.seq = make(map[string]uint64)
	}
	if seq > s.seq[plan.ID] {
		s.seq[plan.ID] = seq
	}
	return nil
}

func (s *Store) Load() ([]Plan, error) {
	if s == nil || s.dir == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	plans := make([]Plan, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		fullPath := filepath.Join(s.dir, entry.Name())
		file, err := os.Open(fullPath)
		if err != nil {
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(file, maxPlanFileSize+1))
		_ = file.Close()
		if readErr != nil || len(data) > maxPlanFileSize {
			continue
		}
		var plan Plan
		if json.Unmarshal(data, &plan) != nil || !validID(plan.ID) {
			_ = os.Rename(fullPath, fullPath+".corrupt-"+strconv.FormatInt(time.Now().UnixMilli(), 10))
			continue
		}
		plans = append(plans, plan)
	}
	return plans, nil
}

func (s *Store) Delete(id string) error {
	if s == nil || s.dir == "" || !validID(id) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.seq, id)
	err := os.Remove(s.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (s *Store) path(id string) string {
	return filepath.Join(s.dir, id+".json")
}

const maxPersistedPlansPerDirectory = 50

// pruneLocked keeps recent history bounded without ever dropping an active
// plan or a plan from another workspace.
func (s *Service) pruneLocked(directory string) []string {
	if s.store == nil {
		return nil
	}
	var finished []*planRun
	for _, run := range s.plans {
		if run.plan.Directory == directory &&
			terminal(run.plan.Status) &&
			run.commitDone == nil &&
			run.plan.FinalizeStatus != FinalizePending &&
			run.plan.FinalizeTurnStatus != FinalizeTurnRunning {
			finished = append(finished, run)
		}
	}
	if len(finished) <= maxPersistedPlansPerDirectory {
		return nil
	}
	sort.Slice(finished, func(i, j int) bool {
		return finished[i].plan.CreatedAt < finished[j].plan.CreatedAt
	})
	evicted := make([]string, 0, len(finished)-maxPersistedPlansPerDirectory)
	for _, run := range finished[:len(finished)-maxPersistedPlansPerDirectory] {
		delete(s.plans, run.plan.ID)
		evicted = append(evicted, run.plan.ID)
	}
	return evicted
}
