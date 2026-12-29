package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const (
	autonomyLeasesFile         = "autonomy-leases.json"
	autonomyLeasesVersion      = 1
	maxAutonomyLeases          = 256
	maxAutonomyLeaseTTL        = 30 * 24 * time.Hour
	maxAutonomyItemsPerRun     = 1000
	maxAutonomyDailyWrites     = 10000
	maxTrackedAutonomyRunCount = 512
)

var (
	autonomyScopeIDRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	autonomyActionNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._:-]{0,127}$`)
)

// AutonomyPolicyLease represents a user-signed, bounded authorization lease for
// controlled autonomous writes scoped to a specific Work App, Store, allowed
// domains, allowed actions, per-run/daily quotas, and expiration timestamp.
// Hard redlines (money/ad spend, deletion, cross-store, cross-domain, quota
// exhaustion, and security-policy changes) can never be bypassed by a lease.
type AutonomyPolicyLease struct {
	ID              string   `json:"id"`
	AppID           string   `json:"appId"`
	StoreID         string   `json:"storeId"`
	AllowedDomains  []string `json:"allowedDomains"`
	AllowedActions  []string `json:"allowedActions"`
	MaxItemsPerRun  int      `json:"maxItemsPerRun"`
	MaxDailyWrites  int      `json:"maxDailyWrites"`
	ExpiresAt       int64    `json:"expiresAt"` // unix milliseconds
	SignedBy        string   `json:"signedBy"`  // must be "desktop"
	SignedAt        int64    `json:"signedAt"`
	Revoked         bool     `json:"revoked,omitempty"`
	RevokedAt       int64    `json:"revokedAt,omitempty"`
	RevokeReason    string   `json:"revokeReason,omitempty"`
	DailyUsageDate  string   `json:"dailyUsageDate,omitempty"`
	DailyWritesUsed int      `json:"dailyWritesUsed,omitempty"`
	Note            string   `json:"note,omitempty"`
}

// AutonomyLeaseInput is the request payload used by the desktop user to sign a
// new scoped autonomy lease.
type AutonomyLeaseInput struct {
	AppID          string   `json:"appId"`
	StoreID        string   `json:"storeId"`
	AllowedDomains []string `json:"allowedDomains"`
	AllowedActions []string `json:"allowedActions"`
	MaxItemsPerRun int      `json:"maxItemsPerRun"`
	MaxDailyWrites int      `json:"maxDailyWrites"`
	ExpiresAt      int64    `json:"expiresAt,omitempty"`
	TTLSeconds     int64    `json:"ttlSeconds,omitempty"`
	Note           string   `json:"note,omitempty"`
}

// AutonomyKillSwitchRecord captures a store-scoped or global emergency stop.
type AutonomyKillSwitchRecord struct {
	Engaged   bool   `json:"engaged"`
	AppID     string `json:"appId,omitempty"`
	StoreID   string `json:"storeId,omitempty"`
	Reason    string `json:"reason,omitempty"`
	UpdatedAt int64  `json:"updatedAt,omitempty"`
}

// AutonomyKillSwitchSnapshot exposes current global and per-store kill switches.
type AutonomyKillSwitchSnapshot struct {
	Global AutonomyKillSwitchRecord            `json:"global"`
	Stores map[string]AutonomyKillSwitchRecord `json:"stores"`
}

// AutonomySessionScope binds a conversation session to a Work App + Store scope
// (and optional pinned lease ID) for scoped autonomy evaluation.
type AutonomySessionScope struct {
	AppID   string `json:"appId"`
	StoreID string `json:"storeId"`
	LeaseID string `json:"leaseId,omitempty"`
}

type autonomyLeaseFileDoc struct {
	Version          int                                 `json:"version"`
	Leases           []AutonomyPolicyLease               `json:"leases"`
	GlobalKillSwitch AutonomyKillSwitchRecord            `json:"globalKillSwitch"`
	StoreKillSwitch  map[string]AutonomyKillSwitchRecord `json:"storeKillSwitch,omitempty"`
}

type autonomyLeaseStore struct {
	mu               sync.Mutex
	writeMu          sync.Mutex
	writeSeq         uint64
	persistedSeq     uint64
	path             string
	blocked          error
	leases           map[string]AutonomyPolicyLease
	globalKillSwitch AutonomyKillSwitchRecord
	storeKillSwitch  map[string]AutonomyKillSwitchRecord
	runUsage         map[string]int // leaseID\x00runID -> count
	runUsageOrder    []string
	sessionScopes    map[string]AutonomySessionScope
	nowFn            func() time.Time
}

type autonomyState struct {
	autonomyLeases        *autonomyLeaseStore
	autonomyAudit         *autonomyAuditStore
	onAutonomyKillSwitch  func(global bool, appID, storeID, reason string)
	browserDomainResolver func(sessionID, directory string) string
	autonomyRouteGuard    func(*http.Request) error
}

func (s *Service) initAutonomy(customStorePath string) {
	s.autonomyLeases = newAutonomyLeaseStore(customStorePath)
	s.autonomyAudit = newAutonomyAuditStore(customStorePath)
}

func newAutonomyLeaseStore(customStorePath string) *autonomyLeaseStore {
	path := hoxipaths.AutonomyLeasesPath()
	if trimmed := strings.TrimSpace(customStorePath); trimmed != "" {
		path = filepath.Join(filepath.Dir(filepath.Clean(trimmed)), autonomyLeasesFile)
	}
	st := &autonomyLeaseStore{
		path:            path,
		leases:          make(map[string]AutonomyPolicyLease),
		storeKillSwitch: make(map[string]AutonomyKillSwitchRecord),
		runUsage:        make(map[string]int),
		sessionScopes:   make(map[string]AutonomySessionScope),
		nowFn:           time.Now,
	}
	st.load()
	return st
}

func (s *autonomyLeaseStore) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func autonomyStoreKey(appID, storeID string) string {
	return strings.ToLower(strings.TrimSpace(appID)) + "\x00" + strings.ToLower(strings.TrimSpace(storeID))
}

func autonomyStoreDisplayKey(appID, storeID string) string {
	return strings.TrimSpace(appID) + "/" + strings.TrimSpace(storeID)
}

func (s *autonomyLeaseStore) load() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.blocked = fmt.Errorf("autonomy leases file is unreadable: %w", err)
		}
		return
	}
	var doc autonomyLeaseFileDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		backup := fmt.Sprintf("%s.corrupt-%s", s.path, time.Now().UTC().Format("20060102T150405.000000000"))
		if renameErr := os.Rename(s.path, backup); renameErr != nil {
			s.blocked = fmt.Errorf("autonomy leases file is corrupt and could not be backed up: %w", renameErr)
		} else {
			// Fail closed even after backup so a corrupted file cannot silently disarm
			// a previously engaged kill switch.
			s.blocked = fmt.Errorf("autonomy leases file was corrupt and backed up to %s: %w", backup, err)
		}
		return
	}
	for _, lease := range doc.Leases {
		id := strings.TrimSpace(lease.ID)
		if id == "" {
			continue
		}
		s.leases[id] = cloneAutonomyLease(lease)
	}
	s.globalKillSwitch = doc.GlobalKillSwitch
	for k, rec := range doc.StoreKillSwitch {
		if rec.Engaged {
			key := autonomyStoreKey(rec.AppID, rec.StoreID)
			if key == "\x00" {
				key = k
			}
			s.storeKillSwitch[key] = rec
		}
	}
}

func (s *autonomyLeaseStore) snapshotLocked() (uint64, autonomyLeaseFileDoc) {
	s.writeSeq++
	leases := make([]AutonomyPolicyLease, 0, len(s.leases))
	for _, l := range s.leases {
		leases = append(leases, cloneAutonomyLease(l))
	}
	sort.Slice(leases, func(i, j int) bool {
		if leases[i].SignedAt != leases[j].SignedAt {
			return leases[i].SignedAt > leases[j].SignedAt
		}
		return leases[i].ID < leases[j].ID
	})
	stores := make(map[string]AutonomyKillSwitchRecord, len(s.storeKillSwitch))
	for _, rec := range s.storeKillSwitch {
		if rec.Engaged {
			stores[autonomyStoreDisplayKey(rec.AppID, rec.StoreID)] = rec
		}
	}
	return s.writeSeq, autonomyLeaseFileDoc{
		Version:          autonomyLeasesVersion,
		Leases:           leases,
		GlobalKillSwitch: s.globalKillSwitch,
		StoreKillSwitch:  stores,
	}
}

func (s *autonomyLeaseStore) persistDoc(seq uint64, doc autonomyLeaseFileDoc) error {
	if s.path == "" {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if seq < s.persistedSeq {
		return nil
	}
	if err := hoxipaths.WriteJSONAtomic(s.path, doc, 0o600); err != nil {
		return err
	}
	s.persistedSeq = seq
	return nil
}

func cloneAutonomyLease(in AutonomyPolicyLease) AutonomyPolicyLease {
	out := in
	if in.AllowedDomains != nil {
		out.AllowedDomains = append([]string(nil), in.AllowedDomains...)
	}
	if in.AllowedActions != nil {
		out.AllowedActions = append([]string(nil), in.AllowedActions...)
	}
	return out
}

// SignAutonomyLease validates and persists a user-signed Policy Lease.
// Only local desktop confirmation may sign a lease; remote controllers and
// autonomous agents must never self-sign leases.
func (s *Service) SignAutonomyLease(in AutonomyLeaseInput, signedBy string) (AutonomyPolicyLease, error) {
	if s == nil || s.autonomyLeases == nil {
		return AutonomyPolicyLease{}, errors.New("autonomy lease store unavailable")
	}
	if strings.TrimSpace(signedBy) != "desktop" {
		return AutonomyPolicyLease{}, errors.New("autonomy policy lease requires explicit desktop signing")
	}
	st := s.autonomyLeases
	now := st.now()
	lease, err := validateAutonomyLeaseInput(in, now)
	if err != nil {
		return AutonomyPolicyLease{}, err
	}
	st.mu.Lock()
	if st.blocked != nil {
		bErr := st.blocked
		st.mu.Unlock()
		return AutonomyPolicyLease{}, bErr
	}
	if st.globalKillSwitch.Engaged {
		st.mu.Unlock()
		return AutonomyPolicyLease{}, errors.New("global emergency kill switch is engaged; reset it before signing new leases")
	}
	if ks, ok := st.storeKillSwitch[autonomyStoreKey(lease.AppID, lease.StoreID)]; ok && ks.Engaged {
		st.mu.Unlock()
		return AutonomyPolicyLease{}, errors.New("store emergency kill switch is engaged; reset it before signing a new lease for this store")
	}
	if len(st.leases) >= maxAutonomyLeases {
		st.pruneExpiredRevokedLocked(now.UnixMilli())
	}
	if len(st.leases) >= maxAutonomyLeases {
		st.mu.Unlock()
		return AutonomyPolicyLease{}, errors.New("maximum number of autonomy policy leases reached")
	}
	st.leases[lease.ID] = cloneAutonomyLease(lease)
	seq, doc := st.snapshotLocked()
	st.mu.Unlock()

	if err := st.persistDoc(seq, doc); err != nil {
		st.mu.Lock()
		delete(st.leases, lease.ID)
		st.mu.Unlock()
		return AutonomyPolicyLease{}, err
	}
	s.RecordAutonomyAudit(AutonomyAuditEntry{
		TraceID:     "lease-sign-" + lease.ID,
		AppID:       lease.AppID,
		StoreID:     lease.StoreID,
		Tool:        "autonomy_lease",
		Action:      "lease.sign",
		ArgsSummary: fmt.Sprintf("domains=%s actions=%s maxRun=%d maxDay=%d", strings.Join(lease.AllowedDomains, ","), strings.Join(lease.AllowedActions, ","), lease.MaxItemsPerRun, lease.MaxDailyWrites),
		LeaseID:     lease.ID,
		Decision:    "lease_signed",
	})
	return lease, nil
}

func (s *autonomyLeaseStore) pruneExpiredRevokedLocked(nowMs int64) {
	for id, l := range s.leases {
		if l.Revoked || (l.ExpiresAt > 0 && nowMs >= l.ExpiresAt) {
			delete(s.leases, id)
		}
	}
}

// ListAutonomyLeases returns leases filtered optionally by appID and storeID.
func (s *Service) ListAutonomyLeases(appID, storeID string, activeOnly bool) []AutonomyPolicyLease {
	if s == nil || s.autonomyLeases == nil {
		return []AutonomyPolicyLease{}
	}
	wantApp := strings.TrimSpace(appID)
	wantStore := strings.TrimSpace(storeID)
	st := s.autonomyLeases
	nowMs := st.now().UnixMilli()
	today := st.now().UTC().Format("2006-01-02")

	st.mu.Lock()
	out := make([]AutonomyPolicyLease, 0, len(st.leases))
	for _, l := range st.leases {
		if wantApp != "" && !strings.EqualFold(l.AppID, wantApp) {
			continue
		}
		if wantStore != "" && !strings.EqualFold(l.StoreID, wantStore) {
			continue
		}
		if activeOnly && (l.Revoked || nowMs >= l.ExpiresAt) {
			continue
		}
		cp := cloneAutonomyLease(l)
		if cp.DailyUsageDate != today {
			cp.DailyUsageDate = today
			cp.DailyWritesUsed = 0
		}
		out = append(out, cp)
	}
	st.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].SignedAt != out[j].SignedAt {
			return out[i].SignedAt > out[j].SignedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// RevokeAutonomyLease immediately revokes a single policy lease by ID.
func (s *Service) RevokeAutonomyLease(leaseID, reason string) (AutonomyPolicyLease, error) {
	if s == nil || s.autonomyLeases == nil {
		return AutonomyPolicyLease{}, errors.New("autonomy lease store unavailable")
	}
	id := strings.TrimSpace(leaseID)
	st := s.autonomyLeases
	nowMs := st.now().UnixMilli()

	st.mu.Lock()
	if st.blocked != nil {
		bErr := st.blocked
		st.mu.Unlock()
		return AutonomyPolicyLease{}, bErr
	}
	lease, ok := st.leases[id]
	if !ok {
		st.mu.Unlock()
		return AutonomyPolicyLease{}, errors.New("autonomy lease not found")
	}
	lease.Revoked = true
	lease.RevokedAt = nowMs
	lease.RevokeReason = firstNonEmptyStr(redactApprovalText(reason, 160), "revoked by user")
	st.leases[id] = lease
	seq, doc := st.snapshotLocked()
	st.mu.Unlock()

	if err := st.persistDoc(seq, doc); err != nil {
		return AutonomyPolicyLease{}, err
	}
	s.RecordAutonomyAudit(AutonomyAuditEntry{
		TraceID:     "lease-revoke-" + lease.ID,
		AppID:       lease.AppID,
		StoreID:     lease.StoreID,
		Tool:        "autonomy_lease",
		Action:      "lease.revoke",
		ArgsSummary: lease.RevokeReason,
		LeaseID:     lease.ID,
		Decision:    "lease_revoked",
	})
	return cloneAutonomyLease(lease), nil
}

// EngageAutonomyKillSwitch engages or resets the emergency kill switch either
// globally or for one (appId, storeId). Engaging immediately revokes all
// matching active leases and invokes the host abort callback to stop running tasks.
func (s *Service) EngageAutonomyKillSwitch(global bool, appID, storeID string, engaged bool, reason string) (AutonomyKillSwitchSnapshot, int, error) {
	if s == nil || s.autonomyLeases == nil {
		return AutonomyKillSwitchSnapshot{}, 0, errors.New("autonomy lease store unavailable")
	}
	appID = strings.TrimSpace(appID)
	storeID = strings.TrimSpace(storeID)
	if !global && (appID == "" || storeID == "") {
		return AutonomyKillSwitchSnapshot{}, 0, errors.New("appId and storeId are required for store kill switch")
	}
	reason = firstNonEmptyStr(redactApprovalText(reason, 200), "emergency kill switch triggered")
	st := s.autonomyLeases
	nowMs := st.now().UnixMilli()
	revokedCount := 0

	invokeKillSwitchHook := func() {
		if !engaged {
			return
		}
		s.mu.Lock()
		cb := s.onAutonomyKillSwitch
		s.mu.Unlock()
		if cb != nil {
			cb(global, appID, storeID, reason)
		}
	}

	st.mu.Lock()
	if st.blocked != nil {
		bErr := st.blocked
		st.mu.Unlock()
		invokeKillSwitchHook()
		return AutonomyKillSwitchSnapshot{}, 0, bErr
	}
	if global {
		st.globalKillSwitch = AutonomyKillSwitchRecord{
			Engaged:   engaged,
			Reason:    reason,
			UpdatedAt: nowMs,
		}
		if engaged {
			for id, l := range st.leases {
				if !l.Revoked {
					l.Revoked = true
					l.RevokedAt = nowMs
					l.RevokeReason = "kill_switch: " + reason
					st.leases[id] = l
					revokedCount++
				}
			}
		}
	} else {
		key := autonomyStoreKey(appID, storeID)
		if engaged {
			st.storeKillSwitch[key] = AutonomyKillSwitchRecord{
				Engaged:   true,
				AppID:     appID,
				StoreID:   storeID,
				Reason:    reason,
				UpdatedAt: nowMs,
			}
			for id, l := range st.leases {
				if !l.Revoked && autonomyStoreKey(l.AppID, l.StoreID) == key {
					l.Revoked = true
					l.RevokedAt = nowMs
					l.RevokeReason = "kill_switch: " + reason
					st.leases[id] = l
					revokedCount++
				}
			}
		} else {
			delete(st.storeKillSwitch, key)
		}
	}
	seq, doc := st.snapshotLocked()
	snap := AutonomyKillSwitchSnapshot{
		Global: st.globalKillSwitch,
		Stores: doc.StoreKillSwitch,
	}
	st.mu.Unlock()

	persistErr := st.persistDoc(seq, doc)
	s.RecordAutonomyAudit(AutonomyAuditEntry{
		TraceID:     "kill-switch-" + randomHex(6),
		AppID:       firstNonEmptyStr(appID, "*"),
		StoreID:     firstNonEmptyStr(storeID, "*"),
		Tool:        "autonomy_kill_switch",
		Action:      fmt.Sprintf("kill_switch.%t", engaged),
		ArgsSummary: fmt.Sprintf("global=%t revoked=%d reason=%s", global, revokedCount, reason),
		Decision:    "kill_switch",
		Reason:      reason,
	})
	// Always halt running tasks when engaging the emergency kill switch, even if
	// disk persistence failed.
	invokeKillSwitchHook()
	if persistErr != nil {
		return snap, revokedCount, persistErr
	}
	return snap, revokedCount, nil
}

// AutonomyKillSwitchStatus returns the current global and per-store kill switches.
func (s *Service) AutonomyKillSwitchStatus() AutonomyKillSwitchSnapshot {
	if s == nil || s.autonomyLeases == nil {
		return AutonomyKillSwitchSnapshot{Stores: map[string]AutonomyKillSwitchRecord{}}
	}
	st := s.autonomyLeases
	st.mu.Lock()
	stores := make(map[string]AutonomyKillSwitchRecord, len(st.storeKillSwitch))
	for _, rec := range st.storeKillSwitch {
		if rec.Engaged {
			stores[autonomyStoreDisplayKey(rec.AppID, rec.StoreID)] = rec
		}
	}
	snap := AutonomyKillSwitchSnapshot{
		Global: st.globalKillSwitch,
		Stores: stores,
	}
	st.mu.Unlock()
	return snap
}

// IsAutonomyKillSwitchEngaged reports whether autonomous writes are halted
// globally or for (appID, storeID).
func (s *Service) IsAutonomyKillSwitchEngaged(appID, storeID string) (bool, string) {
	if s == nil || s.autonomyLeases == nil {
		return false, ""
	}
	st := s.autonomyLeases
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.blocked != nil {
		return true, st.blocked.Error()
	}
	if st.globalKillSwitch.Engaged {
		return true, firstNonEmptyStr(st.globalKillSwitch.Reason, "global kill switch engaged")
	}
	if strings.TrimSpace(appID) != "" && strings.TrimSpace(storeID) != "" {
		if ks, ok := st.storeKillSwitch[autonomyStoreKey(appID, storeID)]; ok && ks.Engaged {
			return true, firstNonEmptyStr(ks.Reason, "store kill switch engaged")
		}
	}
	return false, ""
}

// SetAutonomyRouteGuard installs an optional host request guard (e.g. desktop
// gateway token verification) on /api/hoxi/permission/autonomy/* endpoints.
func (s *Service) SetAutonomyRouteGuard(fn func(*http.Request) error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.autonomyRouteGuard = fn
	s.mu.Unlock()
}

// SetAutonomyKillSwitchHook registers a host callback triggered whenever the
// emergency kill switch is engaged so in-flight workflows and browser tasks
// abort immediately.
func (s *Service) SetAutonomyKillSwitchHook(fn func(global bool, appID, storeID, reason string)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.onAutonomyKillSwitch = fn
	s.mu.Unlock()
}

// SetBrowserDomainResolver injects a read-only live browser URL/host resolver
// used to verify domain restrictions for scoped autonomy leases.
func (s *Service) SetBrowserDomainResolver(fn func(sessionID, directory string) string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.browserDomainResolver = fn
	s.mu.Unlock()
}

// BindSessionAutonomyScope associates a conversation session with an (appId, storeId)
// autonomy scope (and optional pinned leaseId).
func (s *Service) BindSessionAutonomyScope(sessionID string, scope AutonomySessionScope) error {
	if s == nil || s.autonomyLeases == nil {
		return errors.New("autonomy lease store unavailable")
	}
	sid := strings.TrimSpace(sessionID)
	scope.AppID = strings.TrimSpace(scope.AppID)
	scope.StoreID = strings.TrimSpace(scope.StoreID)
	scope.LeaseID = strings.TrimSpace(scope.LeaseID)
	if sid == "" || !autonomyScopeIDRe.MatchString(scope.AppID) || !autonomyScopeIDRe.MatchString(scope.StoreID) {
		return errors.New("valid sessionID, appId, and storeId are required")
	}
	s.autonomyLeases.mu.Lock()
	s.autonomyLeases.sessionScopes[sid] = scope
	s.autonomyLeases.mu.Unlock()
	return nil
}

// SessionAutonomyScope returns the active autonomy scope bound to sessionID, if any.
func (s *Service) SessionAutonomyScope(sessionID string) (AutonomySessionScope, bool) {
	if s == nil || s.autonomyLeases == nil || strings.TrimSpace(sessionID) == "" {
		return AutonomySessionScope{}, false
	}
	s.autonomyLeases.mu.Lock()
	scope, ok := s.autonomyLeases.sessionScopes[strings.TrimSpace(sessionID)]
	s.autonomyLeases.mu.Unlock()
	return scope, ok
}

// ClearSessionAutonomyScope removes any autonomy scope binding for sessionID.
func (s *Service) ClearSessionAutonomyScope(sessionID string) {
	if s == nil || s.autonomyLeases == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	s.autonomyLeases.mu.Lock()
	delete(s.autonomyLeases.sessionScopes, strings.TrimSpace(sessionID))
	s.autonomyLeases.mu.Unlock()
}

// ActiveAutonomyLeaseActions returns the sorted, deduplicated set of allowed
// actions granted by active desktop-signed Policy Leases for (appID, storeID).
func (s *Service) ActiveAutonomyLeaseActions(appID, storeID, leaseID string) []string {
	if s == nil || s.autonomyLeases == nil {
		return nil
	}
	appID = strings.TrimSpace(appID)
	storeID = strings.TrimSpace(storeID)
	leaseID = strings.TrimSpace(leaseID)
	if appID == "" || storeID == "" {
		return nil
	}
	if halted, _ := s.IsAutonomyKillSwitchEngaged(appID, storeID); halted {
		return nil
	}
	st := s.autonomyLeases
	nowMs := st.now().UnixMilli()
	wantKey := autonomyStoreKey(appID, storeID)
	seen := make(map[string]bool)
	st.mu.Lock()
	for _, l := range st.leases {
		if l.Revoked || nowMs >= l.ExpiresAt || strings.TrimSpace(l.SignedBy) != "desktop" {
			continue
		}
		if autonomyStoreKey(l.AppID, l.StoreID) != wantKey {
			continue
		}
		if leaseID != "" && l.ID != leaseID {
			continue
		}
		for _, act := range l.AllowedActions {
			norm := strings.ToLower(strings.TrimSpace(act))
			if norm != "" {
				seen[norm] = true
			}
		}
	}
	st.mu.Unlock()
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for act := range seen {
		out = append(out, act)
	}
	sort.Strings(out)
	return out
}
