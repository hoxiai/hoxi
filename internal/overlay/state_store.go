package overlay

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const maxPersistedOverlayBounds = 64

type persistedOverlayEntry struct {
	Bounds    Rect  `json:"bounds"`
	UpdatedAt int64 `json:"updatedAt"`
}

type persistedOverlayFile struct {
	Version int                              `json:"version"`
	Entries map[string]persistedOverlayEntry `json:"entries"`
}

type boundsStore struct {
	mu         sync.Mutex
	path       string
	loaded     bool
	entries    map[string]persistedOverlayEntry
	writeSeq   uint64
	writeMu    sync.Mutex
	writtenSeq uint64
}

func newBoundsStore(filePath string) *boundsStore {
	return &boundsStore{
		path:    filePath,
		entries: make(map[string]persistedOverlayEntry),
	}
}

func (s *boundsStore) loadLocked() {
	if s.loaded {
		return
	}
	s.loaded = true
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil || len(raw) == 0 {
		return
	}
	var parsed persistedOverlayFile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		// Preserve corrupt file before resetting per Hoxi persistence guardrails.
		_ = os.Rename(s.path, fmt.Sprintf("%s.corrupt.%d.bak", s.path, time.Now().Unix()))
		return
	}
	for k, v := range parsed.Entries {
		if ValidateKey(k) != nil || v.Bounds.Width <= 0 || v.Bounds.Height <= 0 {
			continue
		}
		s.entries[k] = v
	}
}

func (s *boundsStore) Get(key string) *Rect {
	if s == nil || s.path == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	entry, ok := s.entries[key]
	if !ok {
		return nil
	}
	cp := entry.Bounds
	return &cp
}

func (s *boundsStore) Save(key string, bounds Rect) {
	if s == nil || s.path == "" || ValidateKey(key) != nil || bounds.Width <= 0 || bounds.Height <= 0 {
		return
	}
	s.mu.Lock()
	s.loadLocked()
	s.entries[key] = persistedOverlayEntry{
		Bounds:    bounds,
		UpdatedAt: time.Now().UnixMilli(),
	}
	if len(s.entries) > maxPersistedOverlayBounds {
		s.evictOldestLocked()
	}
	s.writeSeq++
	seq := s.writeSeq
	snapshot := make(map[string]persistedOverlayEntry, len(s.entries))
	for k, v := range s.entries {
		snapshot[k] = v
	}
	filePath := s.path
	s.mu.Unlock()

	s.persistOrdered(seq, filePath, persistedOverlayFile{
		Version: 1,
		Entries: snapshot,
	})
}

func (s *boundsStore) Delete(key string) {
	if s == nil || s.path == "" {
		return
	}
	s.mu.Lock()
	s.loadLocked()
	if _, ok := s.entries[key]; !ok {
		s.mu.Unlock()
		return
	}
	delete(s.entries, key)
	s.writeSeq++
	seq := s.writeSeq
	snapshot := make(map[string]persistedOverlayEntry, len(s.entries))
	for k, v := range s.entries {
		snapshot[k] = v
	}
	filePath := s.path
	s.mu.Unlock()

	s.persistOrdered(seq, filePath, persistedOverlayFile{
		Version: 1,
		Entries: snapshot,
	})
}

func (s *boundsStore) persistOrdered(seq uint64, filePath string, payload persistedOverlayFile) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if seq <= s.writtenSeq {
		return
	}
	writePersistedBoundsAtomic(filePath, payload)
	s.writtenSeq = seq
}

func (s *boundsStore) evictOldestLocked() {
	type pair struct {
		key string
		ts  int64
	}
	list := make([]pair, 0, len(s.entries))
	for k, v := range s.entries {
		list = append(list, pair{key: k, ts: v.UpdatedAt})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ts < list[j].ts })
	excess := len(list) - maxPersistedOverlayBounds
	for i := 0; i < excess; i++ {
		delete(s.entries, list[i].key)
	}
}

func writePersistedBoundsAtomic(filePath string, payload persistedOverlayFile) {
	dir := filepath.Dir(filePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".overlay-state-*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	_ = tmp.Chmod(0o600)
	_, wErr := tmp.Write(append(raw, '\n'))
	sErr := tmp.Sync()
	cErr := tmp.Close()
	if wErr != nil || sErr != nil || cErr != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, filePath); err != nil {
		_ = os.Remove(tmpPath)
	}
}
