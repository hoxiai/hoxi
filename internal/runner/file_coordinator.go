package runner

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	maxRecentCoordinatedFiles   = 4096
	defaultFileLeaseMaxWait     = 60 * time.Second
	defaultHookFileLeaseMaxWait = defaultFileLeaseMaxWait
)

// NativeFileEditCoordination transfers cross-session lease and peer-edit state
// across the narrow runner -> gateway -> agent boundary.
type NativeFileEditCoordination struct {
	Release        func()
	Waited         bool
	ModifiedByPeer map[string]bool
}

const maxCoordHashFileSize = 2 << 20

type diskFileStamp struct {
	exists      bool
	size        int64
	modTimeNano int64
	hashed      bool
	sha256      [32]byte
}

func probeDiskFileStamp(path string) diskFileStamp {
	info, err := os.Stat(path)
	if err != nil {
		return diskFileStamp{}
	}
	if !info.Mode().IsRegular() || info.Size() > maxCoordHashFileSize {
		return diskFileStamp{
			exists:      true,
			size:        info.Size(),
			modTimeNano: info.ModTime().UnixNano(),
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return diskFileStamp{}
	}
	return diskFileStamp{
		exists: true,
		size:   int64(len(raw)),
		hashed: true,
		sha256: sha256.Sum256(raw),
	}
}

type ownerLeaseGroup struct {
	ownerID     string
	done        chan struct{}
	paths       map[string]struct{}
	initialDisk map[string]diskFileStamp
	rawPaths    map[string]string
}

type recentCoordEdit struct {
	ownerID string
	seq     uint64
}

type coordPathMutex struct {
	mu   sync.Mutex
	refs int
}

// fileEditCoordinator serializes concurrent file edits across multiple active
// sessions sharing the same working directory (such as two local-mode tasks on
// the main branch) while keeping unrelated files 100% parallel.
type fileEditCoordinator struct {
	mu                    sync.Mutex
	maxWait               time.Duration
	hookMaxWait           time.Duration
	isOwnerActive         func(ownerID string) bool
	sharesLeaseWith       func(requesterID, holderID string) bool
	describeOwner         func(ownerID string) string
	trackReleaseMutations bool

	seq          uint64
	turnStartSeq map[string]uint64
	ownerTurns   map[string]*ownerLeaseGroup
	leases       map[string]*ownerLeaseGroup
	waitingOn    map[string]map[string]int
	timedOutOn   map[string]map[string]*ownerLeaseGroup
	recentEdits  map[string]recentCoordEdit
	recentOrder  []string

	pathMu    sync.Mutex
	pathLocks map[string]*coordPathMutex
}

func newFileEditCoordinator(isOwnerActive func(string) bool) *fileEditCoordinator {
	return &fileEditCoordinator{
		maxWait:       defaultFileLeaseMaxWait,
		hookMaxWait:   defaultHookFileLeaseMaxWait,
		isOwnerActive: isOwnerActive,
		turnStartSeq:  make(map[string]uint64),
		ownerTurns:    make(map[string]*ownerLeaseGroup),
		leases:        make(map[string]*ownerLeaseGroup),
		waitingOn:     make(map[string]map[string]int),
		timedOutOn:    make(map[string]map[string]*ownerLeaseGroup),
		recentEdits:   make(map[string]recentCoordEdit),
		pathLocks:     make(map[string]*coordPathMutex),
	}
}

func canonicalCoordFileKey(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(trimmed); err == nil && real != "" {
		return filepath.Clean(real)
	}
	abs := trimmed
	if a, err := filepath.Abs(trimmed); err == nil && a != "" {
		abs = a
	}
	cleanAbs := filepath.Clean(abs)
	cur := cleanAbs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if realCur, err := filepath.EvalSymlinks(cur); err == nil && realCur != "" {
			for i := len(tail) - 1; i >= 0; i-- {
				realCur = filepath.Join(realCur, tail[i])
			}
			return filepath.Clean(realCur)
		}
	}
	return cleanAbs
}

func (c *fileEditCoordinator) BeginTurn(ownerID string) {
	ownerID = strings.TrimSpace(ownerID)
	if c == nil || ownerID == "" {
		return
	}
	c.mu.Lock()
	if _, exists := c.turnStartSeq[ownerID]; !exists {
		c.turnStartSeq[ownerID] = c.seq
	}
	c.mu.Unlock()
}

func (c *fileEditCoordinator) ReleaseTurn(ownerID string) {
	ownerID = strings.TrimSpace(ownerID)
	if c == nil || ownerID == "" {
		return
	}
	c.mu.Lock()
	c.releaseTurnLocked(ownerID)
	c.mu.Unlock()
}

func (c *fileEditCoordinator) ForgetSession(ownerID string) {
	c.ReleaseTurn(ownerID)
}

func (c *fileEditCoordinator) releaseTurnLocked(ownerID string) {
	delete(c.turnStartSeq, ownerID)
	delete(c.waitingOn, ownerID)
	delete(c.timedOutOn, ownerID)
	grp := c.ownerTurns[ownerID]
	for waiter, holders := range c.timedOutOn {
		if prev, ok := holders[ownerID]; ok && (grp == nil || prev == grp) {
			delete(holders, ownerID)
			if len(holders) == 0 {
				delete(c.timedOutOn, waiter)
			}
		}
	}
	if grp == nil {
		return
	}
	if c.trackReleaseMutations && len(grp.paths) > 0 {
		bumped := false
		for k := range grp.paths {
			rawPath := grp.rawPaths[k]
			if rawPath == "" {
				continue
			}
			if initStamp, hasInit := grp.initialDisk[k]; hasInit && probeDiskFileStamp(rawPath) != initStamp {
				if !bumped {
					c.seq++
					bumped = true
				}
				c.storeRecentLocked(k, recentCoordEdit{ownerID: ownerID, seq: c.seq})
			}
		}
	}
	for k := range grp.paths {
		if c.leases[k] == grp {
			delete(c.leases, k)
		}
	}
	delete(c.ownerTurns, ownerID)
	close(grp.done)
}

// TransferOwner moves an active lease group from oldOwnerID (for example, a
// pre-record synthetic subagent key) onto newOwnerID without waking waiters.
func (c *fileEditCoordinator) TransferOwner(oldOwnerID, newOwnerID string) {
	oldOwnerID = strings.TrimSpace(oldOwnerID)
	newOwnerID = strings.TrimSpace(newOwnerID)
	if c == nil || oldOwnerID == "" || newOwnerID == "" || oldOwnerID == newOwnerID {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	oldGrp := c.ownerTurns[oldOwnerID]
	if oldGrp == nil {
		return
	}
	if seq, ok := c.turnStartSeq[oldOwnerID]; ok {
		if cur, exists := c.turnStartSeq[newOwnerID]; !exists || seq < cur {
			c.turnStartSeq[newOwnerID] = seq
		}
		delete(c.turnStartSeq, oldOwnerID)
	}
	newGrp := c.ownerTurns[newOwnerID]
	if newGrp == nil {
		oldGrp.ownerID = newOwnerID
		c.ownerTurns[newOwnerID] = oldGrp
		delete(c.ownerTurns, oldOwnerID)
		for _, holders := range c.waitingOn {
			if cnt := holders[oldOwnerID]; cnt > 0 {
				delete(holders, oldOwnerID)
				holders[newOwnerID] += cnt
			}
		}
		for _, holders := range c.timedOutOn {
			if prev, ok := holders[oldOwnerID]; ok && prev == oldGrp {
				delete(holders, oldOwnerID)
				holders[newOwnerID] = oldGrp
			}
		}
	} else {
		for k := range oldGrp.paths {
			if _, exists := newGrp.paths[k]; !exists {
				newGrp.paths[k] = struct{}{}
				if st, ok := oldGrp.initialDisk[k]; ok {
					newGrp.initialDisk[k] = st
				}
				if rp, ok := oldGrp.rawPaths[k]; ok {
					newGrp.rawPaths[k] = rp
				}
			}
			if c.leases[k] == oldGrp {
				c.leases[k] = newGrp
			}
		}
		delete(c.ownerTurns, oldOwnerID)
		close(oldGrp.done)
	}
}

func (c *fileEditCoordinator) WaitingHolders(ownerID string) []string {
	ownerID = strings.TrimSpace(ownerID)
	if c == nil || ownerID == "" {
		return nil
	}
	c.mu.Lock()
	holders := c.waitingOn[ownerID]
	if len(holders) == 0 {
		c.mu.Unlock()
		return nil
	}
	out := make([]string, 0, len(holders))
	for h := range holders {
		if h != "" {
			out = append(out, h)
		}
	}
	c.mu.Unlock()
	sort.Strings(out)
	return out
}

func (c *fileEditCoordinator) WaitingHolder(ownerID string) (string, bool) {
	holders := c.WaitingHolders(ownerID)
	if len(holders) == 0 {
		return "", false
	}
	return holders[0], true
}

func (c *fileEditCoordinator) addWaitLocked(ownerID, holderID string) {
	if ownerID == "" || holderID == "" {
		return
	}
	holders := c.waitingOn[ownerID]
	if holders == nil {
		holders = make(map[string]int)
		c.waitingOn[ownerID] = holders
	}
	holders[holderID]++
}

func (c *fileEditCoordinator) removeWaitLocked(ownerID, holderID string) {
	holders := c.waitingOn[ownerID]
	if holders == nil {
		return
	}
	if holders[holderID] > 1 {
		holders[holderID]--
		return
	}
	delete(holders, holderID)
	if len(holders) == 0 {
		delete(c.waitingOn, ownerID)
	}
}

func (c *fileEditCoordinator) recordTimedOutLocked(ownerID, holderID string, grp *ownerLeaseGroup) {
	if ownerID == "" || holderID == "" || grp == nil {
		return
	}
	holders := c.timedOutOn[ownerID]
	if holders == nil {
		holders = make(map[string]*ownerLeaseGroup)
		c.timedOutOn[ownerID] = holders
	}
	holders[holderID] = grp
}

func (c *fileEditCoordinator) formatHolderSuffix(holderID string) string {
	if c == nil || c.describeOwner == nil || strings.TrimSpace(holderID) == "" {
		return ""
	}
	if desc := strings.TrimSpace(c.describeOwner(holderID)); desc != "" {
		return " (" + desc + ")"
	}
	return ""
}

func (c *fileEditCoordinator) hasWaitPathLocked(startOwner, targetOwner string) bool {
	if startOwner == "" || targetOwner == "" {
		return false
	}
	if startOwner == targetOwner {
		return true
	}
	visited := map[string]bool{startOwner: true}
	queue := []string{startOwner}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for next := range c.waitingOn[cur] {
			if next == targetOwner {
				return true
			}
			if !visited[next] {
				visited[next] = true
				queue = append(queue, next)
			}
		}
	}
	return false
}

func (c *fileEditCoordinator) claimKeyLocked(ownerID, key, rawPath string) {
	if ownerID == "" || key == "" {
		return
	}
	if c.isOwnerActive != nil && !c.isOwnerActive(ownerID) {
		return
	}
	grp := c.ownerTurns[ownerID]
	if grp == nil {
		grp = &ownerLeaseGroup{
			ownerID:     ownerID,
			done:        make(chan struct{}),
			paths:       make(map[string]struct{}),
			initialDisk: make(map[string]diskFileStamp),
			rawPaths:    make(map[string]string),
		}
		c.ownerTurns[ownerID] = grp
	}
	if _, already := grp.paths[key]; !already {
		grp.paths[key] = struct{}{}
		if rawPath != "" {
			grp.initialDisk[key] = probeDiskFileStamp(rawPath)
			grp.rawPaths[key] = rawPath
		}
	}
	c.leases[key] = grp
}

func (c *fileEditCoordinator) storeRecentLocked(key string, rec recentCoordEdit) {
	if _, exists := c.recentEdits[key]; !exists {
		for len(c.recentOrder) >= maxRecentCoordinatedFiles {
			oldest := c.recentOrder[0]
			c.recentOrder = c.recentOrder[1:]
			delete(c.recentEdits, oldest)
		}
		c.recentOrder = append(c.recentOrder, key)
	}
	c.recentEdits[key] = rec
}

func (c *fileEditCoordinator) RecordModified(ownerID string, rawPaths []string) {
	ownerID = strings.TrimSpace(ownerID)
	if c == nil || len(rawPaths) == 0 {
		return
	}
	c.mu.Lock()
	c.seq++
	seq := c.seq
	for _, raw := range rawPaths {
		k := canonicalCoordFileKey(raw)
		if k == "" {
			continue
		}
		if ownerID != "" && (c.leases[k] == nil || c.leases[k].ownerID == ownerID) {
			c.claimKeyLocked(ownerID, k, raw)
		}
		if ownerID != "" {
			c.storeRecentLocked(k, recentCoordEdit{ownerID: ownerID, seq: seq})
		}
	}
	c.mu.Unlock()
}

func (c *fileEditCoordinator) lockSortedKeys(keys []string) func() {
	if c == nil || len(keys) == 0 {
		return func() {}
	}
	entries := make([]*coordPathMutex, len(keys))
	c.pathMu.Lock()
	for i, k := range keys {
		e := c.pathLocks[k]
		if e == nil {
			e = &coordPathMutex{}
			c.pathLocks[k] = e
		}
		e.refs++
		entries[i] = e
	}
	c.pathMu.Unlock()

	for _, e := range entries {
		e.mu.Lock()
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			for i := len(entries) - 1; i >= 0; i-- {
				entries[i].mu.Unlock()
			}
			c.pathMu.Lock()
			for i, k := range keys {
				entries[i].refs--
				if entries[i].refs <= 0 && c.pathLocks[k] == entries[i] {
					delete(c.pathLocks, k)
				}
			}
			c.pathMu.Unlock()
		})
	}
}

func (c *fileEditCoordinator) AcquireAndLock(
	ctx context.Context,
	ownerID string,
	rawPaths []string,
	waitLimit time.Duration,
	onWait func(waitedPath string),
) (func(), bool, map[string]bool, error) {
	ownerID = strings.TrimSpace(ownerID)
	if c == nil || len(rawPaths) == 0 {
		return func() {}, false, nil, nil
	}
	rawByKey := make(map[string]string, len(rawPaths))
	keys := make([]string, 0, len(rawPaths))
	for _, raw := range rawPaths {
		k := canonicalCoordFileKey(raw)
		if k == "" {
			continue
		}
		if _, dup := rawByKey[k]; !dup {
			rawByKey[k] = raw
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return func() {}, false, nil, nil
	}
	sort.Strings(keys)
	if ownerID == "" {
		return c.lockSortedKeys(keys), false, nil, nil
	}
	if waitLimit <= 0 {
		c.mu.Lock()
		waitLimit = c.maxWait
		c.mu.Unlock()
	}

	var (
		waited        bool
		notifiedWait  = make(map[string]bool)
		baselineDisk  = make(map[string]diskFileStamp)
		deadlineTimer *time.Timer
		deadlineCh    <-chan time.Time
	)
	defer func() {
		if deadlineTimer != nil {
			deadlineTimer.Stop()
		}
	}()

	var modifiedByPeer map[string]bool
	for {
		if err := ctx.Err(); err != nil {
			return nil, waited, nil, err
		}

		c.mu.Lock()
		ownerActive := c.isOwnerActive == nil || c.isOwnerActive(ownerID)
		startSeq, hasStartSeq := c.turnStartSeq[ownerID]
		if !hasStartSeq {
			startSeq = c.seq
			if ownerActive {
				c.turnStartSeq[ownerID] = startSeq
			}
		}

		var (
			conflictKey string
			conflictGrp *ownerLeaseGroup
		)
		for _, k := range keys {
			grp := c.leases[k]
			if grp == nil || grp.ownerID == ownerID {
				continue
			}
			if c.sharesLeaseWith != nil && c.sharesLeaseWith(ownerID, grp.ownerID) {
				continue
			}
			if c.isOwnerActive != nil && !c.isOwnerActive(grp.ownerID) {
				c.releaseTurnLocked(grp.ownerID)
				continue
			}
			if _, recorded := baselineDisk[k]; !recorded {
				if initStamp, ok := grp.initialDisk[k]; ok {
					baselineDisk[k] = initStamp
				} else {
					baselineDisk[k] = probeDiskFileStamp(rawByKey[k])
				}
			}
			conflictKey = k
			conflictGrp = grp
			break
		}

		if conflictGrp == nil {
			for _, k := range keys {
				if existing := c.leases[k]; existing != nil && existing.ownerID != ownerID &&
					c.sharesLeaseWith != nil && c.sharesLeaseWith(ownerID, existing.ownerID) {
					continue
				}
				c.claimKeyLocked(ownerID, k, rawByKey[k])
			}
			for _, k := range keys {
				peerChanged := false
				if rec, ok := c.recentEdits[k]; ok && rec.ownerID != ownerID && rec.seq > startSeq {
					peerChanged = true
				} else if waited {
					if base, ok := baselineDisk[k]; ok && probeDiskFileStamp(rawByKey[k]) != base {
						peerChanged = true
					}
				}
				if peerChanged {
					if modifiedByPeer == nil {
						modifiedByPeer = make(map[string]bool)
					}
					modifiedByPeer[k] = true
					modifiedByPeer[rawByKey[k]] = true
				}
			}
			c.mu.Unlock()
			break
		}

		holderID := conflictGrp.ownerID
		if c.hasWaitPathLocked(holderID, ownerID) {
			c.mu.Unlock()
			holderSuffix := c.formatHolderSuffix(holderID)
			return nil, waited, nil, fmt.Errorf(
				"concurrent file edit conflict on %q: another active session in this workspace%s is waiting on a file modified by this session; read or retry after the other task finishes",
				filepath.Base(rawByKey[conflictKey]),
				holderSuffix,
			)
		}
		if prev := c.timedOutOn[ownerID]; prev != nil && prev[holderID] == conflictGrp {
			c.mu.Unlock()
			holderSuffix := c.formatHolderSuffix(holderID)
			return nil, waited, nil, fmt.Errorf(
				"timed out waiting for another active session in this workspace%s to finish modifying %q (that session is still holding workspace file leases; edit non-overlapping files or retry after it finishes)",
				holderSuffix,
				filepath.Base(rawByKey[conflictKey]),
			)
		}

		c.addWaitLocked(ownerID, holderID)
		waitCh := conflictGrp.done
		c.mu.Unlock()

		noticeKey := conflictKey + "\x00" + holderID
		if onWait != nil && !notifiedWait[noticeKey] {
			notifiedWait[noticeKey] = true
			onWait(rawByKey[conflictKey])
		}
		if deadlineTimer == nil && waitLimit > 0 {
			deadlineTimer = time.NewTimer(waitLimit)
			deadlineCh = deadlineTimer.C
		}

		var (
			waitErr  error
			timedOut bool
		)
		select {
		case <-waitCh:
			waited = true
		case <-ctx.Done():
			waitErr = ctx.Err()
		case <-deadlineCh:
			timedOut = true
		}

		c.mu.Lock()
		c.removeWaitLocked(ownerID, conflictGrp.ownerID)
		if timedOut && c.leases[conflictKey] == conflictGrp {
			c.recordTimedOutLocked(ownerID, conflictGrp.ownerID, conflictGrp)
		}
		c.mu.Unlock()

		if timedOut {
			holderSuffix := c.formatHolderSuffix(holderID)
			waitErr = fmt.Errorf(
				"timed out waiting for another active session in this workspace%s to finish modifying %q; edit non-overlapping files or retry after that session finishes",
				holderSuffix,
				filepath.Base(rawByKey[conflictKey]),
			)
		}

		if waitErr != nil {
			return nil, waited, nil, waitErr
		}
	}

	release := c.lockSortedKeys(keys)
	return release, waited, modifiedByPeer, nil
}

// WaitUntilAvailable blocks until no active lease holder owns any path in
// rawPaths without claiming a lease itself (used when a parent session edits a
// file while an active subagent child holds a sibling sub-lease).
func (c *fileEditCoordinator) WaitUntilAvailable(ctx context.Context, rawPaths []string, waitLimit time.Duration, onWait func(waitedPath string)) (bool, error) {
	if c == nil || len(rawPaths) == 0 {
		return false, nil
	}
	rawByKey := make(map[string]string, len(rawPaths))
	keys := make([]string, 0, len(rawPaths))
	for _, raw := range rawPaths {
		if k := canonicalCoordFileKey(raw); k != "" {
			if _, dup := rawByKey[k]; !dup {
				rawByKey[k] = raw
				keys = append(keys, k)
			}
		}
	}
	if len(keys) == 0 {
		return false, nil
	}
	sort.Strings(keys)
	if waitLimit <= 0 {
		c.mu.Lock()
		waitLimit = c.maxWait
		c.mu.Unlock()
	}
	var (
		waited        bool
		notifiedWait  = make(map[string]bool)
		deadlineTimer *time.Timer
		deadlineCh    <-chan time.Time
	)
	defer func() {
		if deadlineTimer != nil {
			deadlineTimer.Stop()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return waited, err
		}
		c.mu.Lock()
		var conflictKey string
		var conflictGrp *ownerLeaseGroup
		for _, k := range keys {
			grp := c.leases[k]
			if grp == nil {
				continue
			}
			if c.isOwnerActive != nil && !c.isOwnerActive(grp.ownerID) {
				c.releaseTurnLocked(grp.ownerID)
				continue
			}
			conflictKey, conflictGrp = k, grp
			break
		}
		if conflictGrp == nil {
			c.mu.Unlock()
			return waited, nil
		}
		waitCh, holderID := conflictGrp.done, conflictGrp.ownerID
		c.mu.Unlock()
		if noticeKey := conflictKey + "\x00" + holderID; onWait != nil && !notifiedWait[noticeKey] {
			notifiedWait[noticeKey] = true
			onWait(rawByKey[conflictKey])
		}
		if deadlineTimer == nil && waitLimit > 0 {
			deadlineTimer = time.NewTimer(waitLimit)
			deadlineCh = deadlineTimer.C
		}
		select {
		case <-waitCh:
			waited = true
		case <-ctx.Done():
			return waited, ctx.Err()
		case <-deadlineCh:
			return waited, fmt.Errorf("timed out waiting for another active subagent in this session to finish modifying %q", filepath.Base(rawByKey[conflictKey]))
		}
	}
}
