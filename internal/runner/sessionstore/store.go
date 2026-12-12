package sessionstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

// Store is Hoxi's own conversation store. Metadata for every session stays in
// memory; transcripts are read from disk the first time a session is opened.
type Store struct {
	// mu protects the registry and immutable metadata/cache summaries only.
	// Never acquire a session mutex or perform disk I/O while holding mu.
	mu                 sync.RWMutex
	cacheMu            sync.Mutex
	dir                string
	records            map[string]*storedSession
	clock              uint64
	cacheMaxSessions   int
	cacheMaxBytes      int64
	cachedSessions     int
	cachedBytes        int64
	summaryMaxSessions int
	summarySessions    int
	// mutations counts transcript and metadata writes (not cache loads), so
	// readers can tell whether derived views are still current.
	mutations     atomic.Uint64
	editMutations atomic.Uint64
	persistSlots  chan struct{}
	persistCtx    context.Context
	persistCancel context.CancelFunc
	persistDone   chan struct{}
	// canonicalProject maps a stored project ID to its live project (see
	// ProjectResolver); nil treats every ID as live. Protected by mu.
	canonicalProject func(projectID string) (string, bool)
	nowFn            func() time.Time
}

// DefaultColdTranscriptIdle is the inactivity window after which an idle
// session's in-memory transcript and summary cache are flushed and dropped even
// when total cache occupancy is below the 12-session / 32 MiB LRU ceiling.
const DefaultColdTranscriptIdle = 24 * time.Hour

func (s *Store) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

type storedSession struct {
	mu               sync.Mutex
	diskMu           sync.Mutex
	rec              SessionRecord
	meta             SessionRecord        // protected by Store.mu; no transcript references
	cache            transcriptCacheEntry // protected by Store.mu
	summaryAccess    uint64               // protected by Store.mu; >0 when a cold summary is cached
	summaryTurns     []MessageTurn
	usageTurns       []TurnUsageSummary
	usageCached      bool
	turnsLoaded      bool
	turnsIncomplete  bool // partial replay may be displayed, but cannot supply usage rollups
	hasRevertedTurns bool
	active           bool
	logLines         int
	liveLines        int
	rev              int64
	metaDirty        bool
	dirty            map[partKey]struct{}
	deltas           map[partKey]*strings.Builder
	pending          []turnLogEntry
	index            transcriptIndex
	bodyBytes        int64
	edits            *transcriptEdits
	dirtyInfos       map[string]struct{}
	persistJob       *persistJob
	persistRequested bool
	persistResult    *persistResult
	appendLog        os.FileInfo // diskMu; last validated append end
	needsSync        bool        // diskMu; an append since the last durable barrier
}

type partKey = PartKey

func defaultStoreDir() (dir, legacy string) {
	if custom := strings.TrimSpace(os.Getenv("HOXI_SESSION_STORE_DIR")); custom != "" {
		return filepath.Clean(custom), ""
	}
	if hoxi := hoxipaths.Home(); hoxi != "" {
		return filepath.Join(hoxi, "sessions"), filepath.Join(hoxi, legacyStoreFile)
	}
	return filepath.Join(os.TempDir(), "hoxi-sessions"), ""
}

// NewStore opens the store rooted at customDir, or ~/.hoxi/sessions when empty.
// The default store also imports the legacy ~/.hoxi/runner-sessions.json once.
func NewStore(customDir string) *Store {
	dir, legacy := strings.TrimSpace(customDir), ""
	if dir == "" {
		dir, legacy = defaultStoreDir()
	}
	s := &Store{
		dir:                filepath.Clean(dir),
		records:            make(map[string]*storedSession),
		cacheMaxSessions:   12,
		cacheMaxBytes:      32 << 20,
		summaryMaxSessions: 64,
		persistSlots:       make(chan struct{}, 4),
	}
	s.loadAllMeta()
	if legacy != "" {
		s.migrateLegacy(legacy)
	}
	s.trimCache()
	return s
}

func GenerateRunnerSessionID(rt string) string {
	prefix := "ses_agy"
	switch rt {
	case string(RuntimeClaudeCode):
		prefix = "ses_cld"
	case string(RuntimeGeminiCLI):
		prefix = "ses_gem"
	case string(RuntimeCodeBuddy):
		prefix = "ses_cbd"
	case string(RuntimeQoder):
		prefix = "ses_qdr"
	case string(RuntimeCodex):
		prefix = "ses_cdx"
	case string(RuntimeNative):
		prefix = "ses_nat"
	case "opencode":
		prefix = "ses_hoxi"
	}
	buf := make([]byte, 6)
	_, _ = rand.Read(buf)
	return fmt.Sprintf("%s_%d_%s", prefix, time.Now().UnixMilli(), hex.EncodeToString(buf))
}

func IsRunnerSessionID(sessionID string) bool {
	s := strings.TrimSpace(sessionID)
	return strings.HasPrefix(s, "ses_agy_") ||
		strings.HasPrefix(s, "ses_cld_") ||
		strings.HasPrefix(s, "ses_gem_") ||
		strings.HasPrefix(s, "ses_cbd_") ||
		strings.HasPrefix(s, "ses_qdr_") ||
		strings.HasPrefix(s, "ses_cdx_") ||
		strings.HasPrefix(s, "ses_nat_") ||
		strings.HasPrefix(s, "ses_hoxi_")
}

// Each caller holds only this session's lock, including during disk I/O.
func (s *Store) ensureTurnsLocked(ss *storedSession) {
	if ss.turnsLoaded {
		return
	}
	ss.rec.Turns, ss.logLines, ss.turnsIncomplete = s.readTurnsWithStatus(ss.rec.ID)
	editsHydrated := hydrateEditParts(ss.rec.ExternalID, ss.rec.Turns)
	tokensHydrated := hydrateTurnTokens(ss.rec.ExternalID, ss.rec.Turns)
	if !ss.turnsIncomplete && (editsHydrated || tokensHydrated) {
		if editsHydrated {
			s.editMutations.Add(1)
		}
		ss.diskMu.Lock()
		s.applyPersistResultLocked(ss)
		if n, err := s.rewriteTurns(ss.rec.ID, ss.rec.Turns); err == nil {
			ss.logLines = n
		}
		ss.diskMu.Unlock()
	}
	if ss.hasRevertedTurns {
		raw, err := os.ReadFile(filepath.Join(s.sessionDir(ss.rec.ID), sessionMetaFile))
		if err == nil {
			var meta SessionRecord
			if json.Unmarshal(raw, &meta) == nil {
				ss.rec.RevertedTurns = meta.RevertedTurns
			}
		}
	}
	ss.turnsLoaded = true
	ss.summaryTurns = nil
	ss.usageTurns, ss.usageCached = nil, false
	ss.deltas = nil
	ss.index.rebuild(ss.rec.Turns)
	ss.bodyBytes = estimateTurnsBytes(ss.rec.Turns) + estimateTurnsBytes(ss.rec.RevertedTurns)
	ss.rev++
}

func (s *Store) commitLocked(next SessionRecord, ss *storedSession) error {
	ss.diskMu.Lock()
	defer ss.diskMu.Unlock()
	s.applyPersistResultLocked(ss)
	if !validStoreID(next.ID) {
		return errInvalidSessionID
	}
	turnsChanged := !ss.turnsLoaded || !reflect.DeepEqual(ss.rec.Turns, next.Turns)
	lines := ss.logLines
	if turnsChanged {
		n, err := s.rewriteTurns(next.ID, next.Turns)
		if err != nil {
			return err
		}
		lines = n
	} else {
		entries := pendingEntriesLocked(ss)
		if err := s.appendTurnEntries(ss, entries); err != nil {
			return err
		}
		lines += len(entries)
	}
	if err := s.writeMeta(next); err != nil {
		if turnsChanged && ss.turnsLoaded {
			_, _ = s.rewriteTurns(next.ID, ss.rec.Turns)
		}
		return err
	}
	ss.rec, ss.turnsLoaded, ss.logLines = next, true, lines
	if turnsChanged {
		ss.turnsIncomplete = false
	}
	ss.edits = nil
	ss.summaryTurns = nil
	ss.usageTurns, ss.usageCached = nil, false
	ss.metaDirty, ss.dirty, ss.deltas, ss.pending = false, nil, nil, nil
	ss.dirtyInfos = nil
	s.cancelPersistLocked(ss)
	ss.hasRevertedTurns = len(next.RevertedTurns) > 0
	ss.index.rebuild(next.Turns)
	ss.bodyBytes = estimateTurnsBytes(next.Turns) + estimateTurnsBytes(next.RevertedTurns)
	ss.rev++
	s.mutations.Add(1)
	s.editMutations.Add(1)
	return nil
}

// Revision changes whenever any session is written or deleted. Loading or
// evicting a cached transcript leaves it unchanged.
func (s *Store) Revision() uint64 {
	return s.mutations.Load()
}

func (s *Store) Put(rec SessionRecord) error {
	if !validStoreID(rec.ID) {
		return errInvalidSessionID
	}
	ss := s.lockSession(rec.ID, true)
	defer s.finishSession(ss)
	if ss.meta.ID != "" {
		s.ensureTurnsLocked(ss)
	}
	if err := s.commitLocked(cloneRecord(rec), ss); err != nil {
		if ss.meta.ID == "" {
			s.mu.Lock()
			delete(s.records, rec.ID)
			s.mu.Unlock()
		}
		return err
	}
	return nil
}

func (s *Store) Get(sessionID string) (SessionRecord, bool) {
	ss := s.lockSession(sessionID, false)
	if ss == nil {
		return SessionRecord{}, false
	}
	defer s.finishSession(ss)
	s.ensureTurnsLocked(ss)
	return cloneRecord(ss.rec), true
}

// VisitTurns supplies a read-only record under its session lock. The callback
// must not mutate the record or call Store methods for this same session.
func (s *Store) VisitTurns(sessionID string, fn func(rec SessionRecord)) bool {
	ss := s.lockSession(sessionID, false)
	if ss == nil {
		return false
	}
	defer s.finishSession(ss)
	s.ensureTurnsLocked(ss)
	fn(ss.rec)
	return true
}

// VisitTurnsTransient reads turns for telemetry, history, or recall without
// pinning or evicting the in-memory LRU transcript cache when the session is
// not already loaded.
func (s *Store) VisitTurnsTransient(sessionID string, fn func(rec SessionRecord)) bool {
	ss := s.lockSession(sessionID, false)
	if ss == nil {
		return false
	}
	defer ss.mu.Unlock()
	if ss.turnsLoaded {
		fn(ss.rec)
		return true
	}
	rec := ss.rec
	rec.Turns, _ = s.readTurns(ss.rec.ID)
	hydrateEditParts(rec.ExternalID, rec.Turns)
	hydrateTurnTokens(rec.ExternalID, rec.Turns)
	fn(rec)
	return true
}

func compactSummaryTurns(turns []MessageTurn) []MessageTurn {
	if len(turns) == 0 {
		return []MessageTurn{}
	}
	out := make([]MessageTurn, len(turns))
	for i, t := range turns {
		var parts []MessagePart
		if len(t.Parts) > 0 {
			parts = make([]MessagePart, len(t.Parts))
			for j, p := range t.Parts {
				sp := MessagePart{
					ID:        p.ID,
					SessionID: p.SessionID,
					MessageID: p.MessageID,
					Type:      p.Type,
					Tool:      p.Tool,
					CallID:    p.CallID,
				}
				if p.Time != nil {
					tm := *p.Time
					sp.Time = &tm
				}
				if p.State != nil {
					st := ToolState{Status: p.State.Status, Title: p.State.Title}
					if p.State.Time != nil {
						tm := *p.State.Time
						st.Time = &tm
					}
					sp.State = &st
				}
				parts[j] = sp
			}
		}
		out[i] = MessageTurn{
			Info:  cloneMessageInfo(t.Info),
			Parts: parts,
		}
	}
	return out
}

// VisitTurnsSummary reads turn metadata and tool statuses for usage rollups and
// request logs, caching a stripped summary in memory when a session's full
// transcript is cold on disk so repeated pulse/history/log queries avoid
// re-reading turns.jsonl.
func (s *Store) VisitTurnsSummary(sessionID string, fn func(rec SessionRecord)) bool {
	ss := s.lockSession(sessionID, false)
	if ss == nil {
		return false
	}
	if ss.turnsLoaded {
		fn(ss.rec)
		ss.mu.Unlock()
		return true
	}
	loaded := false
	if ss.summaryTurns == nil {
		turns, _ := s.readTurns(ss.rec.ID)
		hydrateTurnTokens(ss.rec.ExternalID, turns)
		ss.summaryTurns = compactSummaryTurns(turns)
		loaded = true
	}
	s.mu.Lock()
	s.accountSummaryLocked(ss)
	s.mu.Unlock()
	rec := ss.rec
	rec.Turns = ss.summaryTurns
	fn(rec)
	ss.mu.Unlock()
	if loaded {
		s.trimSummaryCache()
	}
	return true
}

// Dir returns the root directory of the session store.
func (s *Store) Dir() string {
	return s.dir
}

// EditMutations returns the monotonic counter for transcript file/child link changes.
func (s *Store) EditMutations() uint64 {
	return s.editMutations.Load()
}

// SetCanonicalProject registers the optional project canonicalizer callback.
func (s *Store) SetCanonicalProject(fn func(string) (string, bool)) {
	s.mu.Lock()
	s.canonicalProject = fn
	s.mu.Unlock()
}

// IsActive reports whether sessionID is currently pinned as active.
func (s *Store) IsActive(sessionID string) bool {
	ss := s.lockSession(sessionID, false)
	if ss == nil {
		return false
	}
	active := ss.active
	ss.mu.Unlock()
	return active
}

// IsTurnsLoaded reports whether sessionID currently holds hydrated turns in memory.
func (s *Store) IsTurnsLoaded(sessionID string) bool {
	ss := s.lockSession(sessionID, false)
	if ss == nil {
		return false
	}
	loaded := ss.turnsLoaded
	ss.mu.Unlock()
	return loaded
}

func (s *Store) Meta(sessionID string) (SessionRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ss := s.records[strings.TrimSpace(sessionID)]
	if ss == nil || ss.meta.ID == "" {
		return SessionRecord{}, false
	}
	return cloneRecord(ss.meta), true
}

func (s *Store) Update(sessionID string, fn func(*SessionRecord)) (SessionRecord, bool, error) {
	ss := s.lockSession(sessionID, false)
	if ss == nil {
		return SessionRecord{}, false, nil
	}
	defer s.finishSession(ss)
	s.ensureTurnsLocked(ss)
	updated := cloneRecord(ss.rec)
	fn(&updated)
	updated.UpdatedAt = time.Now().UnixMilli()
	if err := s.commitLocked(updated, ss); err != nil {
		return cloneRecord(ss.rec), true, err
	}
	return cloneRecord(updated), true, nil
}

// UpdateWithoutActivity commits fn without touching activity timestamps.
func (s *Store) UpdateWithoutActivity(sessionID string, fn func(*SessionRecord)) (SessionRecord, bool, error) {
	ss := s.lockSession(sessionID, false)
	if ss == nil {
		return SessionRecord{}, false, nil
	}
	defer s.finishSession(ss)
	s.ensureTurnsLocked(ss)
	updated := cloneRecord(ss.rec)
	fn(&updated)
	if err := s.commitLocked(updated, ss); err != nil {
		return cloneRecord(ss.rec), true, err
	}
	return cloneRecord(updated), true, nil
}

// SetProjectID assigns attribution without touching activity timestamps.
// Startup backfill must not reorder the sidebar or reset history collapsing.
func (s *Store) SetProjectID(sessionID, projectID string) error {
	_, _, err := s.updateMetadata(sessionID, false, func(r *SessionMetadata) {
		r.ProjectID = projectID
	})
	return err
}

// RelinkSession moves a conversation to a new project root without changing
// its activity timestamp. Engine resume handles belong to the old directory,
// so they are cleared and the next turn rehydrates context in the new root.
// A non-empty sandboxMode replaces the record's mode, e.g. when the new root
// cannot host an isolated worktree.
func (s *Store) RelinkSession(sessionID, projectDir, worktreePath, branch, baseCommit, sandboxMode string) (SessionRecord, bool, error) {
	return s.UpdateWithoutActivity(sessionID, func(r *SessionRecord) {
		if sandboxMode != "" {
			r.SandboxMode = sandboxMode
		}
		r.ProjectDir = projectDir
		r.WorktreePath = worktreePath
		r.Branch, r.BaseCommit = branch, baseCommit
		r.ExternalID = ""
		r.OpenCodeIDs = nil
		r.OpenCodeChildIDs = nil
		r.OpenCodeDirectories = nil
		r.ContextPending = len(r.Turns) > 0
		r.ContextTurnCount = len(r.Turns)
	})
}

func (s *Store) Delete(sessionID string) error {
	ss := s.lockSession(sessionID, false)
	if ss == nil {
		return nil
	}
	defer ss.mu.Unlock()
	s.cancelPersistLocked(ss)
	ss.diskMu.Lock()
	defer ss.diskMu.Unlock()
	s.applyPersistResultLocked(ss)
	// Keep the record registered until removal completes so a concurrent Put
	// of the same ID cannot have its files removed by this deletion.
	if err := os.RemoveAll(s.sessionDir(ss.rec.ID)); err != nil {
		return err
	}
	ss.summaryTurns = nil
	ss.usageTurns, ss.usageCached = nil, false
	s.mu.Lock()
	if ss.cache.loaded {
		s.cachedSessions--
		s.cachedBytes -= ss.cache.bytes
	}
	if ss.summaryAccess > 0 {
		ss.summaryAccess = 0
		s.summarySessions--
	}
	delete(s.records, ss.rec.ID)
	s.mu.Unlock()
	s.mutations.Add(1)
	s.editMutations.Add(1)
	return nil
}

func (s *Store) List(directory string) []SessionInfo {
	return s.ListProject("", directory)
}

// ListProject lists sessions owned by projectID. A record whose ID is an
// alias of projectID (a merged hidden project) belongs to it too. Records
// without an ID, or whose ID no longer names a live project (removed
// workspace), still match by their strict directory scope; directory is only
// a fallback, never a second ownership source for a live project.
func (s *Store) ListProject(projectID, directory string) []SessionInfo {
	records := s.ListProjectRecords(projectID, directory)
	out := make([]SessionInfo, len(records))
	for i := range records {
		out[i] = records[i].ToSessionInfo()
	}
	return out
}

func (s *Store) SnapshotMetas() ([]SessionRecord, func(string) (string, bool)) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	canonical := s.canonicalProject
	metas := make([]SessionRecord, 0, len(s.records))
	for _, ss := range s.records {
		if ss.meta.ID != "" {
			metas = append(metas, ss.meta)
		}
	}
	return metas, canonical
}

func (s *Store) EachMeta(fn func(SessionRecord)) {
	metas, _ := s.SnapshotMetas()
	for _, rec := range metas {
		fn(rec)
	}
}

func (s *Store) ListProjectRecords(projectID, directory string) []SessionRecord {
	metas, canonical := s.SnapshotMetas()
	out := filterProjectRecords(projectID, directory, metas, canonical)
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	return out
}

// ProjectRecordsForIDs applies the same ownership rules as ListProjectRecords
// to a small candidate set, without copying or sorting the whole registry.
func (s *Store) ProjectRecordsForIDs(projectID, directory string, ids map[string]bool) []SessionRecord {
	if len(ids) == 0 {
		return nil
	}
	metas := make([]SessionRecord, 0, len(ids))
	s.mu.RLock()
	canonical := s.canonicalProject
	for id := range ids {
		if ss := s.records[id]; ss != nil && ss.meta.ID != "" {
			metas = append(metas, ss.meta)
		}
	}
	s.mu.RUnlock()
	// Path normalization and the project resolver must run outside the lock.
	return filterProjectRecords(projectID, directory, metas, canonical)
}

func filterProjectRecords(projectID, directory string, metas []SessionRecord, canonical func(string) (string, bool)) []SessionRecord {
	projectID = strings.TrimSpace(projectID)
	normFilter := normalizeComparePath(directory)
	type resolvedOwner struct {
		id   string
		live bool
	}
	owners := make(map[string]resolvedOwner)
	resolve := func(id string) resolvedOwner {
		if canonical == nil {
			return resolvedOwner{id: id, live: true}
		}
		if owner, ok := owners[id]; ok {
			return owner
		}
		live, ok := canonical(id)
		owner := resolvedOwner{id: live, live: ok}
		owners[id] = owner
		return owner
	}
	var out []SessionRecord
	for _, rec := range metas {
		if projectID != "" {
			if rec.ProjectID != projectID {
				fallback := rec.ProjectID == ""
				if !fallback {
					owner := resolve(rec.ProjectID)
					if owner.live && owner.id == projectID {
						out = append(out, rec)
						continue
					}
					fallback = !owner.live
				}
				if !fallback || normFilter == "" || !SessionMatchesDirectory(rec, normFilter) {
					continue
				}
			}
		} else if normFilter != "" && !SessionMatchesDirectory(rec, normFilter) {
			continue
		}
		out = append(out, rec)
	}
	return out
}

// SessionMatchesDirectory reports whether rec belongs to the workspace rooted
// at the already-normalized directory. A session belongs to exactly one
// project root, which also owns the isolated worktrees it provisions under
// .hoxi/worktrees. Nested projects stay separate workspaces even though one
// path is a prefix of the other.
func SessionMatchesDirectory(rec SessionRecord, normFilter string) bool {
	normProj := normalizeComparePath(rec.ProjectDir)
	normWt := normalizeComparePath(rec.WorktreePath)
	if normFilter == normProj || normFilter == normWt {
		return true
	}
	prefix := normFilter + "/.hoxi/worktrees/"
	if !strings.HasPrefix(normWt, prefix) {
		return false
	}
	id := strings.TrimPrefix(normWt, prefix)
	return id != "" && !strings.Contains(id, "/")
}

func (s *Store) ChildSessionIDs(parentID string) ([]string, int64) {
	parentID = strings.TrimSpace(parentID)
	if parentID == "" {
		return nil, 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var ids []string
	var stamp int64
	if root := s.records[parentID]; root != nil {
		stamp = root.cache.stamp
	}
	for id, ss := range s.records {
		if ss.meta.ParentID == parentID {
			ids = append(ids, id)
			stamp += ss.cache.stamp
		}
	}
	return ids, stamp
}

// SubagentChildByExternalID returns the subagent child session of parentID
// bound to the runtime conversation externalID.
func (s *Store) SubagentChildByExternalID(parentID, externalID string) (string, bool) {
	parentID, externalID = strings.TrimSpace(parentID), strings.TrimSpace(externalID)
	if parentID == "" || externalID == "" {
		return "", false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for id, ss := range s.records {
		if ss.meta.Subagent && ss.meta.ParentID == parentID && ss.meta.ExternalID == externalID {
			return id, true
		}
	}
	return "", false
}
