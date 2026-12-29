package runner

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

func validateAutonomyDomainPattern(raw string) (string, error) {
	dom := strings.ToLower(strings.TrimSpace(raw))
	if dom == "" {
		return "", errors.New("allowedDomains contains an empty domain")
	}
	if strings.ContainsAny(dom, " \t\r\n/:?#@\\") {
		return "", fmt.Errorf("invalid domain pattern %q: must be a bare host or wildcard subdomain", raw)
	}
	if dom == "*" || dom == "*." {
		return "", errors.New("wildcard '*' is forbidden in allowedDomains")
	}
	if strings.HasPrefix(dom, "*.") {
		base := strings.TrimPrefix(dom, "*.")
		if base == "" || strings.Contains(base, "*") || strings.HasPrefix(base, ".") || strings.HasSuffix(base, ".") {
			return "", fmt.Errorf("invalid wildcard domain %q", raw)
		}
		labels := strings.Split(base, ".")
		if len(labels) < 2 {
			return "", fmt.Errorf("wildcard domain %q must specify at least a second-level domain (e.g. *.example.com)", raw)
		}
		for _, lbl := range labels {
			if lbl == "" {
				return "", fmt.Errorf("invalid wildcard domain %q", raw)
			}
		}
		return dom, nil
	}
	if strings.Contains(dom, "*") {
		return "", fmt.Errorf("invalid wildcard placement in domain %q", raw)
	}
	if strings.HasPrefix(dom, ".") || strings.HasSuffix(dom, ".") || !strings.Contains(dom, ".") {
		return "", fmt.Errorf("domain %q must be a valid hostname", raw)
	}
	return dom, nil
}

func validateAutonomyActionPattern(raw string) (string, error) {
	act := strings.ToLower(strings.TrimSpace(raw))
	if act == "" || strings.Contains(act, "*") {
		return "", fmt.Errorf("invalid allowedAction %q: wildcards and empty actions are forbidden", raw)
	}
	if !autonomyActionNameRe.MatchString(act) {
		return "", fmt.Errorf("invalid allowedAction %q", raw)
	}
	if blocked, reason := ClassifyAutonomyHardRedline(act, act, nil, false); blocked {
		return "", fmt.Errorf("allowedAction %q violates hard redline (%s) and cannot be leased", raw, reason)
	}
	return act, nil
}

func validateAutonomyLeaseInput(in AutonomyLeaseInput, now time.Time) (AutonomyPolicyLease, error) {
	appID := strings.TrimSpace(in.AppID)
	storeID := strings.TrimSpace(in.StoreID)
	if !autonomyScopeIDRe.MatchString(appID) {
		return AutonomyPolicyLease{}, errors.New("valid appId is required")
	}
	if !autonomyScopeIDRe.MatchString(storeID) {
		return AutonomyPolicyLease{}, errors.New("valid storeId is required")
	}
	if len(in.AllowedDomains) == 0 {
		return AutonomyPolicyLease{}, errors.New("at least one allowedDomains entry is required")
	}
	domSeen := make(map[string]bool, len(in.AllowedDomains))
	domains := make([]string, 0, len(in.AllowedDomains))
	for _, rawDom := range in.AllowedDomains {
		norm, err := validateAutonomyDomainPattern(rawDom)
		if err != nil {
			return AutonomyPolicyLease{}, err
		}
		if !domSeen[norm] {
			domSeen[norm] = true
			domains = append(domains, norm)
		}
	}
	if len(in.AllowedActions) == 0 {
		return AutonomyPolicyLease{}, errors.New("at least one allowedActions entry is required")
	}
	actSeen := make(map[string]bool, len(in.AllowedActions))
	actions := make([]string, 0, len(in.AllowedActions))
	for _, rawAct := range in.AllowedActions {
		norm, err := validateAutonomyActionPattern(rawAct)
		if err != nil {
			return AutonomyPolicyLease{}, err
		}
		if !actSeen[norm] {
			actSeen[norm] = true
			actions = append(actions, norm)
		}
	}
	if in.MaxItemsPerRun <= 0 || in.MaxItemsPerRun > maxAutonomyItemsPerRun {
		return AutonomyPolicyLease{}, fmt.Errorf("maxItemsPerRun must be between 1 and %d", maxAutonomyItemsPerRun)
	}
	if in.MaxDailyWrites <= 0 || in.MaxDailyWrites > maxAutonomyDailyWrites {
		return AutonomyPolicyLease{}, fmt.Errorf("maxDailyWrites must be between 1 and %d", maxAutonomyDailyWrites)
	}
	nowMs := now.UnixMilli()
	expiresAt := in.ExpiresAt
	if expiresAt <= 0 && in.TTLSeconds > 0 {
		expiresAt = now.Add(time.Duration(in.TTLSeconds) * time.Second).UnixMilli()
	}
	if expiresAt <= nowMs {
		return AutonomyPolicyLease{}, errors.New("expiresAt must be in the future")
	}
	maxExp := now.Add(maxAutonomyLeaseTTL).UnixMilli()
	if expiresAt > maxExp {
		return AutonomyPolicyLease{}, errors.New("lease duration cannot exceed 30 days")
	}
	return AutonomyPolicyLease{
		ID:             "lease_" + randomHex(8),
		AppID:          appID,
		StoreID:        storeID,
		AllowedDomains: domains,
		AllowedActions: actions,
		MaxItemsPerRun: in.MaxItemsPerRun,
		MaxDailyWrites: in.MaxDailyWrites,
		ExpiresAt:      expiresAt,
		SignedBy:       "desktop",
		SignedAt:       nowMs,
		DailyUsageDate: now.UTC().Format("2006-01-02"),
		Note:           redactApprovalText(in.Note, 200),
	}, nil
}
