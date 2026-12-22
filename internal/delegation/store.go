package delegation

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const maxDelegationFileSize = 1 << 20

// Store persists cross-workspace delegations as atomic JSON files under
// ~/.hoxi/delegations/. Each file carries user prompts and summaries, so mode
// 0600 is enforced.
type Store struct {
	dir string
	mu  sync.Mutex
}

func NewStore(dir string) *Store {
	return &Store{dir: strings.TrimSpace(dir)}
}

func validDelegationID(id string) bool {
	if !strings.HasPrefix(id, "del_") || len(id) < 8 || len(id) > 64 {
		return false
	}
	for _, r := range id[4:] {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func (s *Store) Save(d Delegation) error {
	if s == nil || s.dir == "" {
		return errors.New("delegation store is not configured")
	}
	if !validDelegationID(d.ID) {
		return errors.New("invalid delegation id")
	}
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return hoxipaths.WriteFileAtomic(s.path(d.ID), data, 0o600)
}

func (s *Store) Load() ([]Delegation, error) {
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
	out := make([]Delegation, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		fullPath := filepath.Join(s.dir, entry.Name())
		file, openErr := os.Open(fullPath)
		if openErr != nil {
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(file, maxDelegationFileSize+1))
		_ = file.Close()
		if readErr != nil || len(data) > maxDelegationFileSize {
			continue
		}
		var d Delegation
		if json.Unmarshal(data, &d) != nil || !validDelegationID(d.ID) {
			_ = os.Rename(fullPath, fullPath+".corrupt-"+strconv.FormatInt(time.Now().UnixMilli(), 10))
			continue
		}
		out = append(out, d)
	}
	return out, nil
}

func (s *Store) Delete(id string) error {
	if s == nil || s.dir == "" || !validDelegationID(id) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := os.Remove(s.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (s *Store) path(id string) string {
	return filepath.Join(s.dir, id+".json")
}
