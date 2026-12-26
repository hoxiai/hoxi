package orchestration

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// lockPlanUpdates returns with Service.mu held. Append and retry save a private
// candidate outside that lock. Wait only for the affected plan, then re-read it
// under the lock. An empty id is reserved for cross-plan lifecycle operations.
func (s *Service) lockPlanUpdates(id string) {
	for {
		s.mu.Lock()
		var pending chan struct{}
		if id == "" {
			for _, run := range s.plans {
				if run != nil && run.commitDone != nil {
					pending = run.commitDone
					break
				}
			}
		} else if run := s.plans[id]; run != nil {
			pending = run.commitDone
		}
		if pending == nil {
			return
		}
		s.mu.Unlock()
		<-pending
	}
}

// sharedDirLocks serializes conflicting keys (exact match or overlapping
// parent/nested absolute directories) while honoring caller cancellation.
type sharedDirLocks struct {
	mu     sync.Mutex
	held   map[string]int
	notify chan struct{}
}

func (l *sharedDirLocks) conflictsLocked(key string) bool {
	for active, count := range l.held {
		if count > 0 && sameOrNestedLockKey(active, key) {
			return true
		}
	}
	return false
}

// acquire blocks until no conflicting key is held or ctx is cancelled. It
// reports false when the caller was cancelled before getting the lock.
func (l *sharedDirLocks) acquire(ctx context.Context, key string) (func(), bool) {
	for {
		if ctx.Err() != nil {
			return nil, false
		}
		l.mu.Lock()
		if !l.conflictsLocked(key) {
			if l.held == nil {
				l.held = make(map[string]int)
			}
			l.held[key]++
			l.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					l.mu.Lock()
					if l.held[key] <= 1 {
						delete(l.held, key)
					} else {
						l.held[key]--
					}
					if l.notify != nil {
						close(l.notify)
						l.notify = nil
					}
					l.mu.Unlock()
				})
			}, true
		}
		if l.notify == nil {
			l.notify = make(chan struct{})
		}
		waitCh := l.notify
		l.mu.Unlock()
		select {
		case <-waitCh:
		case <-ctx.Done():
			return nil, false
		}
	}
}

func sameOrNestedLockKey(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	if !filepath.IsAbs(a) || !filepath.IsAbs(b) {
		return false
	}
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	if isPathWithinOrSame(ca, cb) || isPathWithinOrSame(cb, ca) {
		return true
	}
	return isFilesystemAncestorOrSame(ca, cb) || isFilesystemAncestorOrSame(cb, ca)
}

func isPathWithinOrSame(parent, child string) bool {
	p, c := filepath.Clean(parent), filepath.Clean(child)
	if runtime.GOOS == "windows" {
		p, c = strings.ToLower(p), strings.ToLower(c)
	}
	if p == c {
		return true
	}
	rel, err := filepath.Rel(p, c)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// isFilesystemAncestorOrSame checks directory ancestry by real filesystem
// identity (os.SameFile), catching case-insensitive volumes (such as macOS
// APFS) and symlinked prefixes while preserving case-sensitive volume semantics.
func isFilesystemAncestorOrSame(parent, child string) bool {
	parentInfo, err := os.Stat(parent)
	if err != nil {
		return false
	}
	cur := filepath.Clean(child)
	for {
		if fi, statErr := os.Stat(cur); statErr == nil && os.SameFile(parentInfo, fi) {
			return true
		}
		next := filepath.Dir(cur)
		if next == cur {
			return false
		}
		cur = next
	}
}
