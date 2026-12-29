package runner

import (
	"sort"
	"strings"
)

// AutonomyPolicyStatus is a read-only, secret-free summary of the active
// desktop-signed Policy Lease governing a single (appId, storeId) scope.
// It never exposes credentials, keys, signatures, free-text notes, or file paths.
type AutonomyPolicyStatus struct {
	AppID                       string   `json:"appId"`
	StoreID                     string   `json:"storeId"`
	HasActiveLease              bool     `json:"hasActiveLease"`
	LeaseID                     string   `json:"leaseId"`
	ExpiresAt                   int64    `json:"expiresAt"`
	AllowedScopes               []string `json:"allowedScopes"`
	AllowedDomains              []string `json:"allowedDomains"`
	RemainingDailyQuota         int      `json:"remainingDailyQuota"`
	BrowserAutoSubmitAuthorized bool     `json:"browserAutoSubmitAuthorized"`
	KillSwitchEngaged           bool     `json:"killSwitchEngaged"`
}

// IsValidAutonomyScopeID reports whether id conforms to Hoxi's safe autonomy
// appId/storeId identifier grammar (preventing traversal, wildcards, or injection).
func IsValidAutonomyScopeID(id string) bool {
	return autonomyScopeIDRe.MatchString(strings.TrimSpace(id))
}

// AutonomyPolicyStatus returns the sanitized read-only status of any active
// desktop-signed Policy Lease for (appID, storeID), optionally narrowed to
// pinnedLeaseID.
func (s *Service) AutonomyPolicyStatus(appID, storeID, pinnedLeaseID string) AutonomyPolicyStatus {
	appID = strings.TrimSpace(appID)
	storeID = strings.TrimSpace(storeID)
	pinnedLeaseID = strings.TrimSpace(pinnedLeaseID)

	out := AutonomyPolicyStatus{
		AppID:          appID,
		StoreID:        storeID,
		AllowedScopes:  []string{},
		AllowedDomains: []string{},
	}
	if s == nil || s.autonomyLeases == nil || appID == "" || storeID == "" {
		return out
	}
	if halted, _ := s.IsAutonomyKillSwitchEngaged(appID, storeID); halted {
		out.KillSwitchEngaged = true
		return out
	}

	st := s.autonomyLeases
	now := st.now()
	nowMs := now.UnixMilli()
	today := now.UTC().Format("2006-01-02")
	wantKey := autonomyStoreKey(appID, storeID)

	type activeMatch struct {
		lease     AutonomyPolicyLease
		remaining int
	}

	st.mu.Lock()
	var matches []activeMatch
	for _, l := range st.leases {
		if l.Revoked || nowMs >= l.ExpiresAt || strings.TrimSpace(l.SignedBy) != "desktop" {
			continue
		}
		if autonomyStoreKey(l.AppID, l.StoreID) != wantKey {
			continue
		}
		if pinnedLeaseID != "" && l.ID != pinnedLeaseID {
			continue
		}
		used := l.DailyWritesUsed
		if l.DailyUsageDate != today {
			used = 0
		}
		rem := l.MaxDailyWrites - used
		if rem < 0 {
			rem = 0
		}
		matches = append(matches, activeMatch{
			lease:     cloneAutonomyLease(l),
			remaining: rem,
		})
	}
	st.mu.Unlock()

	if len(matches) == 0 {
		return out
	}

	// Prefer active leases with remaining daily quota, then most recently signed.
	sort.Slice(matches, func(i, j int) bool {
		iHasQuota := matches[i].remaining > 0
		jHasQuota := matches[j].remaining > 0
		if iHasQuota != jHasQuota {
			return iHasQuota
		}
		if matches[i].lease.SignedAt != matches[j].lease.SignedAt {
			return matches[i].lease.SignedAt > matches[j].lease.SignedAt
		}
		return matches[i].lease.ID < matches[j].lease.ID
	})

	primary := matches[0]
	scopeSet := make(map[string]bool)
	domainSet := make(map[string]bool)
	for _, m := range matches {
		for _, act := range m.lease.AllowedActions {
			if norm := strings.ToLower(strings.TrimSpace(act)); norm != "" {
				scopeSet[norm] = true
			}
		}
		for _, dom := range m.lease.AllowedDomains {
			if norm := strings.ToLower(strings.TrimSpace(dom)); norm != "" {
				domainSet[norm] = true
			}
		}
	}

	scopes := make([]string, 0, len(scopeSet))
	for sc := range scopeSet {
		scopes = append(scopes, sc)
	}
	sort.Strings(scopes)

	domains := make([]string, 0, len(domainSet))
	for d := range domainSet {
		domains = append(domains, d)
	}
	sort.Strings(domains)

	out.HasActiveLease = true
	out.LeaseID = primary.lease.ID
	out.ExpiresAt = primary.lease.ExpiresAt
	out.AllowedScopes = scopes
	out.AllowedDomains = domains
	out.RemainingDailyQuota = primary.remaining

	// Browser auto-submit requires an active lease with remaining daily quota,
	// non-empty domain allowlist, interactive policy mode (not unattended), and
	// explicit click/submit browser scope authorization.
	if out.RemainingDailyQuota > 0 && len(out.AllowedDomains) > 0 &&
		s.ApprovalPolicy().Mode != ApprovalModeUnattended &&
		(scopeSet["browser.click"] || scopeSet["browser.submit"]) {
		out.BrowserAutoSubmitAuthorized = true
	}
	return out
}
