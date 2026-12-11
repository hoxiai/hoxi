package ocstate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

var errCorruptEngineAuth = errors.New("corrupt engine credentials JSON")

// engineAuthFileMu serializes all cross-package read-modify-write operations on
// Hoxi's engine-scoped OpenCode auth.json (shared by provider, handoff, and
// opencode daemon seeding) so concurrent OAuth token rotations never clobber
// each other.
var engineAuthFileMu sync.Mutex

// WithEngineAuthLock runs fn while holding the shared cross-package engine
// auth.json mutex, for callers that need custom byte-preserving atomic I/O.
func WithEngineAuthLock(fn func() error) error {
	engineAuthFileMu.Lock()
	defer engineAuthFileMu.Unlock()
	return fn()
}

// ReadEngineAuthMap reads an OpenCode auth.json file under the shared engine
// auth lock. Missing files return (nil, nil).
func ReadEngineAuthMap(path string) (map[string]any, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, nil
	}
	engineAuthFileMu.Lock()
	defer engineAuthFileMu.Unlock()
	doc, _, err := readAuthMapUnlocked(path)
	return doc, err
}

// UpdateEngineAuthMap performs a serialized atomic read-modify-write on an
// OpenCode auth.json file. When allowCorruptReset is true and the existing file
// contains unparseable JSON, the corrupt bytes are backed up before replacing
// the map; I/O read errors are always returned without touching disk.
func UpdateEngineAuthMap(path string, allowCorruptReset bool, fn func(merged map[string]any) (changed bool, err error)) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	engineAuthFileMu.Lock()
	defer engineAuthFileMu.Unlock()

	merged, rawCorrupt, err := readAuthMapUnlocked(path)
	if err != nil {
		if !allowCorruptReset || !errors.Is(err, errCorruptEngineAuth) {
			return err
		}
		if len(rawCorrupt) > 0 {
			backupPath := fmt.Sprintf("%s.corrupt.%d.bak", path, time.Now().UnixNano())
			if backupErr := hoxipaths.WriteFileAtomic(backupPath, rawCorrupt, 0o600); backupErr != nil {
				return fmt.Errorf("backup corrupt %s: %w", filepath.Base(path), backupErr)
			}
		}
		merged = map[string]any{}
	}
	if merged == nil {
		merged = map[string]any{}
	}
	changed, fnErr := fn(merged)
	if fnErr != nil || !changed {
		return fnErr
	}
	encoded, mErr := json.MarshalIndent(merged, "", "  ")
	if mErr != nil {
		return fmt.Errorf("encode %s: %w", filepath.Base(path), mErr)
	}
	return hoxipaths.WriteFileAtomic(path, append(encoded, '\n'), 0o600)
}

func readAuthMapUnlocked(path string) (map[string]any, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]any{}, nil, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, raw, fmt.Errorf("%w: %v", errCorruptEngineAuth, err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	return doc, nil, nil
}
