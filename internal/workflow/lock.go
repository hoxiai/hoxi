package workflow

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

type storeLockEntry struct {
	token   string
	info    StoreLockInfo
	release chan struct{}
}

// StoreLockLease represents an owned (appId, storeId) mutual exclusion lease.
type StoreLockLease struct {
	mgr     *StoreLockManager
	key     string
	token   string
	once    sync.Once
	AppID   string
	StoreID string
}

// Release releases the held store lock if this lease is still the active owner.
func (l *StoreLockLease) Release() {
	if l == nil || l.mgr == nil {
		return
	}
	l.once.Do(func() {
		l.mgr.release(l.key, l.token)
	})
}

// StoreLockManager coordinates per-(appId, storeId) mutual exclusion locks so
// scheduled background jobs, durable workflows, and foreground user chats never
// concurrently drive the same isolated store browser profile or write stream.
type StoreLockManager struct {
	mu    sync.Mutex
	locks map[string]*storeLockEntry
	nowFn func() time.Time
}

// NewStoreLockManager creates a new (appId, storeId) lock coordinator.
func NewStoreLockManager() *StoreLockManager {
	return &StoreLockManager{
		locks: make(map[string]*storeLockEntry),
		nowFn: time.Now,
	}
}

func (m *StoreLockManager) nowMs() int64 {
	if m != nil && m.nowFn != nil {
		return m.nowFn().UnixMilli()
	}
	return time.Now().UnixMilli()
}

// TryAcquire attempts to acquire the (appId, storeId) lock immediately without
// waiting. On contention it returns (nil, currentHolder, false).
func (m *StoreLockManager) TryAcquire(appID, storeID, ownerID, kind, purpose string) (*StoreLockLease, *StoreLockInfo, bool) {
	if m == nil {
		return nil, nil, false
	}
	appID = strings.TrimSpace(appID)
	storeID = strings.TrimSpace(storeID)
	if appID == "" || storeID == "" {
		// Unscoped executions need no store lock.
		return &StoreLockLease{}, nil, true
	}
	key := normalizeStoreLockKey(appID, storeID)
	token := newRandomID("slk_")

	m.mu.Lock()
	defer m.mu.Unlock()
	if cur, busy := m.locks[key]; busy {
		cp := cur.info
		return nil, &cp, false
	}
	entry := &storeLockEntry{
		token: token,
		info: StoreLockInfo{
			AppID:      appID,
			StoreID:    storeID,
			OwnerID:    strings.TrimSpace(ownerID),
			Kind:       strings.TrimSpace(kind),
			Purpose:    strings.TrimSpace(purpose),
			AcquiredAt: m.nowMs(),
		},
		release: make(chan struct{}),
	}
	m.locks[key] = entry
	return &StoreLockLease{
		mgr:     m,
		key:     key,
		token:   token,
		AppID:   appID,
		StoreID: storeID,
	}, nil, true
}

// Acquire blocks until the (appId, storeId) lock is acquired or ctx is cancelled.
func (m *StoreLockManager) Acquire(ctx context.Context, appID, storeID, ownerID, kind, purpose string) (*StoreLockLease, error) {
	if m == nil {
		return nil, ErrStoreLockBusy
	}
	if ctx == nil {
		ctx = context.Background()
	}
	appID = strings.TrimSpace(appID)
	storeID = strings.TrimSpace(storeID)
	if appID == "" || storeID == "" {
		return &StoreLockLease{}, nil
	}
	key := normalizeStoreLockKey(appID, storeID)
	token := newRandomID("slk_")

	for {
		m.mu.Lock()
		cur, busy := m.locks[key]
		if !busy {
			entry := &storeLockEntry{
				token: token,
				info: StoreLockInfo{
					AppID:      appID,
					StoreID:    storeID,
					OwnerID:    strings.TrimSpace(ownerID),
					Kind:       strings.TrimSpace(kind),
					Purpose:    strings.TrimSpace(purpose),
					AcquiredAt: m.nowMs(),
				},
				release: make(chan struct{}),
			}
			m.locks[key] = entry
			m.mu.Unlock()
			return &StoreLockLease{
				mgr:     m,
				key:     key,
				token:   token,
				AppID:   appID,
				StoreID: storeID,
			}, nil
		}
		waitCh := cur.release
		holderOwner := cur.info.OwnerID
		m.mu.Unlock()

		select {
		case <-waitCh:
		case <-ctx.Done():
			return nil, fmt.Errorf("%w (%s/%s held by %s): %w", ErrStoreLockBusy, appID, storeID, holderOwner, ctx.Err())
		}
	}
}

func (m *StoreLockManager) release(key, token string) {
	m.mu.Lock()
	cur, ok := m.locks[key]
	if ok && cur.token == token {
		delete(m.locks, key)
		close(cur.release)
	}
	m.mu.Unlock()
}

// ForceRelease forcefully releases any held lock for (appId, storeId) (e.g. kill switch).
func (m *StoreLockManager) ForceRelease(appID, storeID string) bool {
	if m == nil {
		return false
	}
	key := normalizeStoreLockKey(appID, storeID)
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.locks[key]
	if !ok {
		return false
	}
	delete(m.locks, key)
	close(cur.release)
	return true
}

// ForceReleaseAll releases all held store locks (e.g. global kill switch).
func (m *StoreLockManager) ForceReleaseAll() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.locks)
	for key, cur := range m.locks {
		delete(m.locks, key)
		close(cur.release)
	}
	return n
}

// Holder inspects who currently holds the lock for (appId, storeId), if any.
func (m *StoreLockManager) Holder(appID, storeID string) (StoreLockInfo, bool) {
	if m == nil {
		return StoreLockInfo{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.locks[normalizeStoreLockKey(appID, storeID)]
	if !ok {
		return StoreLockInfo{}, false
	}
	return cur.info, true
}

// List returns a snapshot of all currently held (appId, storeId) locks.
func (m *StoreLockManager) List() []StoreLockInfo {
	if m == nil {
		return []StoreLockInfo{}
	}
	m.mu.Lock()
	out := make([]StoreLockInfo, 0, len(m.locks))
	for _, cur := range m.locks {
		out = append(out, cur.info)
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].AcquiredAt != out[j].AcquiredAt {
			return out[i].AcquiredAt < out[j].AcquiredAt
		}
		return out[i].AppID+out[i].StoreID < out[j].AppID+out[j].StoreID
	})
	return out
}
