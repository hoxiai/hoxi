package runner

import (
	"fmt"
	"net/url"
	"strings"
)

// AutonomyActionRequest describes one concrete write/interaction attempt to be
// checked against a user-signed Scoped Autonomy Policy Lease.
type AutonomyActionRequest struct {
	SessionID       string
	Directory       string
	RunID           string
	TraceID         string
	AppID           string
	StoreID         string
	LeaseID         string // optional pinned lease ID
	Domain          string // verified host or URL (for browser/web actions)
	Tool            string
	Action          string // optional canonical action override
	Arguments       map[string]any
	DestructiveHint bool
	BeforeSnapshot  map[string]any
	ConsumeQuota    bool // true when executing; false for dry-run inspection
}

// AutonomyDecision captures the verdict of scoped autonomy lease evaluation.
type AutonomyDecision struct {
	Allowed         bool   `json:"allowed"`
	LeaseMatched    bool   `json:"leaseMatched"`
	LeaseID         string `json:"leaseId,omitempty"`
	Action          string `json:"action,omitempty"`
	Domain          string `json:"domain,omitempty"`
	RedlineReason   string `json:"redlineReason,omitempty"` // non-empty when hard redline or lease boundary forces approval
	Reason          string `json:"reason,omitempty"`
	RunWritesUsed   int    `json:"runWritesUsed,omitempty"`
	DailyWritesUsed int    `json:"dailyWritesUsed,omitempty"`
}

// NormalizeDomainHost extracts a clean lowercase hostname from a URL or bare host.
func NormalizeDomainHost(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return ""
		}
		if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
			return ""
		}
		return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u.Hostname()), "."))
	}
	if strings.ContainsAny(trimmed, "/\\?#@ ") {
		return ""
	}
	u, err := url.Parse("https://" + trimmed)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u.Hostname()), "."))
}

// MatchesAllowedDomain strictly checks whether host matches at least one
// allowed domain pattern (exact host or wildcard subdomain `*.example.com`).
func MatchesAllowedDomain(rawHostOrURL string, patterns []string) bool {
	host := NormalizeDomainHost(rawHostOrURL)
	if host == "" || len(patterns) == 0 {
		return false
	}
	for _, pat := range patterns {
		p := strings.ToLower(strings.TrimSpace(pat))
		if p == "" {
			continue
		}
		if strings.HasPrefix(p, "*.") {
			suffix := strings.TrimPrefix(p, "*.")
			if suffix == "" || !strings.Contains(suffix, ".") {
				continue
			}
			// Must be a strict subdomain (<sub.><suffix>) or exact apex when dot-bounded;
			// reject suffix lookalikes such as evilexample.com or example.com.evil.com.
			if host == suffix || strings.HasSuffix(host, "."+suffix) {
				return true
			}
			continue
		}
		if host == p {
			return true
		}
	}
	return false
}

// ClassifyAutonomyHardRedline enforces hard security redlines that NO Policy
// Lease may ever bypass. Matching actions always require explicit user approval.
func ClassifyAutonomyHardRedline(tool, action string, args map[string]any, destructiveHint bool) (bool, string) {
	lowerTool := strings.ToLower(strings.TrimSpace(tool))
	lowerAction := strings.ToLower(strings.TrimSpace(action))

	// 1. Shell execution, OS control, arbitrary browser JS eval, and policy self-modification.
	switch lowerTool {
	case "bash", "run_command", "shell", "exec", "terminal", "computer", "hoxi_computer",
		"hoxi_schedule", "autonomy_lease", "autonomy_kill_switch", "approval_policy":
		return true, "policy_or_exec_redline"
	}
	if lowerAction == "browser.evaluate" || lowerAction == "evaluate" {
		return true, "policy_or_exec_redline"
	}
	if strings.HasPrefix(lowerAction, "policy.") || strings.HasPrefix(lowerAction, "security.") ||
		strings.HasPrefix(lowerAction, "lease.") || strings.HasPrefix(lowerAction, "kill_switch.") {
		return true, "policy_modification"
	}
	if lowerTool == BuiltInBrowserMCPToolName {
		if hasFoldedKeyCollision(args, "action") {
			return true, "policy_or_exec_redline"
		}
		act := strings.ToLower(strings.TrimSpace(foldedStringArg(args, "action")))
		if act == "evaluate" {
			return true, "policy_or_exec_redline"
		}
		if act == "batch" {
			if _, ok := extractSafeBrowserBatchActions(args); !ok {
				return true, "policy_or_exec_redline"
			}
		}
	}

	// 2. Money / billing / advertising / promotion spend verbs.
	moneyVerbs := []string{
		"charge", "payout", "refund", "transfer", "billing", "payment", "pay",
		"ad_spend", "promote_spend", "promo_spend", "campaign_spend", "budget",
		"recharge", "withdraw", "purchase", "buy", "settle", "capture", "bid",
	}
	for _, verb := range moneyVerbs {
		if hasToolVerbToken(lowerTool, verb) || hasToolVerbToken(lowerAction, verb) {
			return true, "money_spend"
		}
	}
	if args != nil {
		for _, k := range []string{"spend", "adSpend", "ad_spend", "budget", "paymentAmount", "chargeAmount", "amountCents"} {
			if hasFoldedKeyCollision(args, k) {
				return true, "money_spend"
			}
			if raw, ok := foldedArg(args, k); ok && isPositiveNumericValue(raw) {
				return true, "money_spend"
			}
		}
		for _, rk := range []string{"risk", "riskLevel", "risk_level"} {
			if hasFoldedKeyCollision(args, rk) {
				return true, "high_risk_operation"
			}
		}
		if risk := strings.ToLower(strings.TrimSpace(foldedStringArg(args, "risk", "riskLevel", "risk_level"))); risk == "high" || risk == "critical" {
			return true, "high_risk_operation"
		}
	}

	// 3. Destructive deletion verbs.
	deleteVerbs := []string{"delete", "remove", "destroy", "drop", "purge", "wipe"}
	for _, verb := range deleteVerbs {
		if hasToolVerbToken(lowerTool, verb) || hasToolVerbToken(lowerAction, verb) {
			return true, "delete_operation"
		}
	}

	// 4. Security / credentials / policy modification verbs.
	securityVerbs := []string{
		"approval_policy", "policy_lease", "autonomy_lease", "kill_switch",
		"api_key", "secret", "credential", "password", "rotate_secret", "revoke", "grant",
		"execute_sql", "run_sql", "sql",
	}
	for _, verb := range securityVerbs {
		if hasToolVerbToken(lowerTool, verb) || hasToolVerbToken(lowerAction, verb) {
			return true, "policy_modification"
		}
	}
	if destructiveHint {
		return true, "destructive_operation"
	}
	return false, ""
}

func isPositiveNumericValue(v any) bool {
	switch n := v.(type) {
	case int:
		return n > 0
	case int64:
		return n > 0
	case float64:
		return n > 0
	default:
		return false
	}
}

// CanonicalAutonomyActions maps a tool + args into canonical candidate action
// identifiers that a signed Policy Lease may list in AllowedActions.
func CanonicalAutonomyActions(tool string, args map[string]any) []string {
	lowerTool := strings.ToLower(strings.TrimSpace(tool))
	if lowerTool == "" {
		return nil
	}
	if lowerTool == BuiltInBrowserMCPToolName {
		if hasFoldedKeyCollision(args, "action") {
			return nil
		}
		act := strings.ToLower(strings.TrimSpace(foldedStringArg(args, "action")))
		if act == "" {
			return nil
		}
		return []string{"browser." + act}
	}
	out := []string{lowerTool}
	switch lowerTool {
	case "hoxi_image":
		out = append(out, "media.image")
	case "hoxi_video":
		out = append(out, "media.video")
	case "hoxi_speech":
		out = append(out, "media.speech")
	}
	if hasToolVerbToken(lowerTool, "publish") {
		if !hasFoldedKeyCollision(args, "action") && !hasFoldedKeyCollision(args, "risk") &&
			!hasFoldedKeyCollision(args, "riskLevel") && !hasFoldedKeyCollision(args, "risk_level") {
			act := strings.ToLower(strings.TrimSpace(foldedStringArg(args, "action")))
			risk := strings.ToLower(strings.TrimSpace(foldedStringArg(args, "risk", "riskLevel", "risk_level")))
			// Publish is only eligible for catalog.publish.low_risk for publish/execute actions
			// (never repost/expire) when NOT flagged high/critical and NOT carrying money/delete parameters.
			if (act == "" || act == "publish" || act == "execute") && (risk == "" || risk == "low" || risk == "low_risk") {
				out = append(out, "catalog.publish.low_risk")
			}
		}
	}
	return out
}

func actionListContainsAny(allowedActions, candidates []string) (string, bool) {
	if len(allowedActions) == 0 || len(candidates) == 0 {
		return "", false
	}
	allowedSet := make(map[string]bool, len(allowedActions))
	for _, a := range allowedActions {
		allowedSet[strings.ToLower(strings.TrimSpace(a))] = true
	}
	for _, cand := range candidates {
		c := strings.ToLower(strings.TrimSpace(cand))
		if c != "" && allowedSet[c] {
			return c, true
		}
	}
	return "", false
}

// resolveLiveAutonomyDomain returns the verified target domain for a tool call.
// For browser actions, URL arguments take precedence on navigate/tab_new;
// otherwise the live active browser tab host is queried from the browser service.
func (s *Service) resolveLiveAutonomyDomain(req AutonomyActionRequest) string {
	lowerTool := strings.ToLower(strings.TrimSpace(req.Tool))
	if lowerTool == BuiltInBrowserMCPToolName {
		if hasFoldedKeyCollision(req.Arguments, "action") || hasFoldedKeyCollision(req.Arguments, "url") {
			return ""
		}
		act := strings.ToLower(strings.TrimSpace(foldedStringArg(req.Arguments, "action")))
		if (act == "navigate" || act == "tab_new") && req.Arguments != nil {
			if rawURL := strings.TrimSpace(foldedStringArg(req.Arguments, "url")); rawURL != "" {
				return NormalizeDomainHost(rawURL)
			}
		}
		if host := NormalizeDomainHost(req.Domain); host != "" {
			return host
		}
		s.mu.Lock()
		resolver := s.browserDomainResolver
		s.mu.Unlock()
		if resolver != nil && strings.TrimSpace(req.SessionID) != "" {
			return NormalizeDomainHost(resolver(req.SessionID, req.Directory))
		}
		return ""
	}
	if host := NormalizeDomainHost(req.Domain); host != "" {
		return host
	}
	if req.Arguments != nil {
		for _, k := range []string{"domain", "url", "targetUrl", "siteUrl"} {
			if hasFoldedKeyCollision(req.Arguments, k) {
				return ""
			}
			if raw := strings.TrimSpace(foldedStringArg(req.Arguments, k)); raw != "" {
				if host := NormalizeDomainHost(raw); host != "" {
					return host
				}
			}
		}
	}
	return ""
}

// EvaluateAutonomyAction evaluates (and optionally consumes quota on) a signed
// Scoped Autonomy Policy Lease. It enforces all hard redlines, kill switches,
// store/domain matching, expiration, and atomic per-run / daily quotas.
func (s *Service) EvaluateAutonomyAction(req AutonomyActionRequest) AutonomyDecision {
	if s == nil || s.autonomyLeases == nil {
		return AutonomyDecision{Allowed: false, Reason: "autonomy policy engine unavailable"}
	}
	appID := strings.TrimSpace(req.AppID)
	storeID := strings.TrimSpace(req.StoreID)
	leaseID := strings.TrimSpace(req.LeaseID)
	if (appID == "" || storeID == "") && strings.TrimSpace(req.SessionID) != "" {
		if scope, ok := s.SessionAutonomyScope(req.SessionID); ok {
			if appID == "" {
				appID = scope.AppID
			}
			if storeID == "" {
				storeID = scope.StoreID
			}
			if leaseID == "" {
				leaseID = scope.LeaseID
			}
		}
	}
	if appID == "" || storeID == "" {
		return AutonomyDecision{Allowed: false, Reason: "no active app/store autonomy scope"}
	}

	candidates := CanonicalAutonomyActions(req.Tool, req.Arguments)
	if strings.TrimSpace(req.Action) != "" {
		candidates = append([]string{strings.ToLower(strings.TrimSpace(req.Action))}, candidates...)
	}
	primaryAction := strings.ToLower(strings.TrimSpace(req.Tool))
	if len(candidates) > 0 {
		primaryAction = candidates[0]
	}

	// 1. Kill switch always wins first.
	if halted, ksReason := s.IsAutonomyKillSwitchEngaged(appID, storeID); halted {
		return AutonomyDecision{
			Allowed:       false,
			Action:        primaryAction,
			RedlineReason: "kill_switch_active",
			Reason:        "emergency kill switch is engaged: " + ksReason,
		}
	}

	// 2. Hard redlines can never be bypassed by any policy lease.
	if isRedline, redlineCode := ClassifyAutonomyHardRedline(req.Tool, primaryAction, req.Arguments, req.DestructiveHint); isRedline {
		return AutonomyDecision{
			Allowed:       false,
			Action:        primaryAction,
			RedlineReason: redlineCode,
			Reason:        fmt.Sprintf("action %q hits hard redline (%s) and always requires explicit approval", primaryAction, redlineCode),
		}
	}

	// 2b. Fail closed on case-colliding domain/URL parameters across all tools.
	for _, dk := range []string{"url", "domain", "targetUrl", "siteUrl"} {
		if hasFoldedKeyCollision(req.Arguments, dk) {
			return AutonomyDecision{
				Allowed:       false,
				Action:        primaryAction,
				RedlineReason: "cross_domain",
				Reason:        fmt.Sprintf("ambiguous colliding %q argument fails closed and requires explicit approval", dk),
			}
		}
	}

	// 3. Browser file upload must never upload secret, protected, or out-of-workspace files.
	if isHoxiBrowserUploadCall(req.Tool, req.Arguments) {
		_, _, destructive, externalDir := s.inspectHookToolRiskIn(req.SessionID, req.Tool, req.Directory, req.Arguments)
		if destructive || externalDir {
			return AutonomyDecision{
				Allowed:       false,
				Action:        primaryAction,
				RedlineReason: "secret_or_external_upload",
				Reason:        "browser upload targets a secret, protected, or out-of-workspace path and always requires explicit approval",
			}
		}
	}

	domain := s.resolveLiveAutonomyDomain(req)
	isBrowserAction := strings.EqualFold(strings.TrimSpace(req.Tool), BuiltInBrowserMCPToolName)
	var batchStepActions []string
	writeCost := 1
	if isBrowserAction && primaryAction == "browser.batch" {
		steps, ok := extractSafeBrowserBatchActions(req.Arguments)
		if !ok {
			return AutonomyDecision{
				Allowed:       false,
				Action:        primaryAction,
				Domain:        domain,
				RedlineReason: "policy_or_exec_redline",
				Reason:        "invalid browser batch steps always require explicit approval",
			}
		}
		batchStepActions = steps
		mutating := 0
		for _, sa := range steps {
			if sa != "wait" {
				mutating++
			}
		}
		if mutating > 0 {
			writeCost = mutating
		}
	}

	st := s.autonomyLeases
	now := st.now()
	nowMs := now.UnixMilli()
	today := now.UTC().Format("2006-01-02")

	st.mu.Lock()
	// Check if a pinned lease exists and check cross-store explicitly.
	var matchedLeases []AutonomyPolicyLease
	if leaseID != "" {
		if l, ok := st.leases[leaseID]; ok {
			if autonomyStoreKey(l.AppID, l.StoreID) != autonomyStoreKey(appID, storeID) {
				st.mu.Unlock()
				return AutonomyDecision{
					Allowed:       false,
					LeaseID:       l.ID,
					Action:        primaryAction,
					Domain:        domain,
					RedlineReason: "cross_store",
					Reason:        fmt.Sprintf("cross-store operation denied: lease %s is scoped to %s/%s, not %s/%s", l.ID, l.AppID, l.StoreID, appID, storeID),
				}
			}
			matchedLeases = []AutonomyPolicyLease{l}
		}
	} else {
		wantKey := autonomyStoreKey(appID, storeID)
		for _, l := range st.leases {
			if autonomyStoreKey(l.AppID, l.StoreID) == wantKey {
				matchedLeases = append(matchedLeases, l)
			}
		}
	}

	if len(matchedLeases) == 0 {
		// Detect explicit cross-store attempt when another store of the same app has an active lease.
		hasOtherStoreLease := false
		for _, l := range st.leases {
			if strings.EqualFold(l.AppID, appID) && !l.Revoked && nowMs < l.ExpiresAt {
				hasOtherStoreLease = true
				break
			}
		}
		st.mu.Unlock()
		if hasOtherStoreLease {
			return AutonomyDecision{
				Allowed:       false,
				Action:        primaryAction,
				Domain:        domain,
				RedlineReason: "cross_store",
				Reason:        fmt.Sprintf("cross-store operation: no signed policy lease covers %s/%s", appID, storeID),
			}
		}
		return AutonomyDecision{
			Allowed: false,
			Action:  primaryAction,
			Domain:  domain,
			Reason:  fmt.Sprintf("no signed policy lease for %s/%s", appID, storeID),
		}
	}

	// Evaluate candidate leases; prefer active matching leases and record most
	// specific boundary violation if none authorizes the request.
	bestReject := AutonomyDecision{
		Allowed: false,
		Action:  primaryAction,
		Domain:  domain,
	}
	var chosen *AutonomyPolicyLease
	var chosenAction string

	for i := range matchedLeases {
		l := matchedLeases[i]
		if l.Revoked {
			if bestReject.RedlineReason == "" {
				bestReject.LeaseID = l.ID
				bestReject.RedlineReason = "lease_revoked"
				bestReject.Reason = fmt.Sprintf("policy lease %s was revoked", l.ID)
			}
			continue
		}
		if nowMs >= l.ExpiresAt {
			if bestReject.RedlineReason == "" {
				bestReject.LeaseID = l.ID
				bestReject.RedlineReason = "lease_expired"
				bestReject.Reason = fmt.Sprintf("policy lease %s has expired", l.ID)
			}
			continue
		}
		if strings.TrimSpace(l.SignedBy) != "desktop" {
			continue
		}
		matchedAct, okAct := actionListContainsAny(l.AllowedActions, candidates)
		if len(batchStepActions) > 0 {
			allAllowed := true
			hasMutating := false
			for _, sa := range batchStepActions {
				if sa == "wait" {
					continue
				}
				hasMutating = true
				if _, stepOK := actionListContainsAny(l.AllowedActions, []string{"browser." + sa}); !stepOK {
					allAllowed = false
					break
				}
			}
			if !hasMutating {
				_, allAllowed = actionListContainsAny(l.AllowedActions, []string{"browser.wait", "browser.batch"})
			}
			if allAllowed {
				matchedAct = "browser.batch"
				okAct = true
			} else {
				okAct = false
			}
		}
		if !okAct {
			bestReject.LeaseMatched = true
			bestReject.LeaseID = l.ID
			bestReject.RedlineReason = "action_not_allowed"
			bestReject.Reason = fmt.Sprintf("action %q is not included in lease %s allowedActions", primaryAction, l.ID)
			continue
		}
		// Domain check: mandatory for all browser actions and any request carrying a domain/URL.
		if isBrowserAction || domain != "" {
			if domain == "" || !MatchesAllowedDomain(domain, l.AllowedDomains) {
				bestReject.LeaseMatched = true
				bestReject.LeaseID = l.ID
				bestReject.Action = matchedAct
				bestReject.RedlineReason = "cross_domain"
				bestReject.Reason = fmt.Sprintf("cross-domain operation blocked: host %q is outside lease %s allowedDomains %v", domain, l.ID, l.AllowedDomains)
				continue
			}
		}
		// Daily & per-run quota check.
		dailyUsed := l.DailyWritesUsed
		if l.DailyUsageDate != today {
			dailyUsed = 0
		}
		if dailyUsed+writeCost > l.MaxDailyWrites {
			bestReject.LeaseMatched = true
			bestReject.LeaseID = l.ID
			bestReject.Action = matchedAct
			bestReject.DailyWritesUsed = dailyUsed
			bestReject.RedlineReason = "quota_exceeded"
			bestReject.Reason = fmt.Sprintf("daily write quota exceeded for lease %s (%d/%d)", l.ID, dailyUsed, l.MaxDailyWrites)
			continue
		}
		runKey := ""
		runUsed := 0
		if rid := strings.TrimSpace(req.RunID); rid != "" {
			runKey = l.ID + "\x00" + rid
			runUsed = st.runUsage[runKey]
			if runUsed+writeCost > l.MaxItemsPerRun {
				bestReject.LeaseMatched = true
				bestReject.LeaseID = l.ID
				bestReject.Action = matchedAct
				bestReject.RunWritesUsed = runUsed
				bestReject.DailyWritesUsed = dailyUsed
				bestReject.RedlineReason = "quota_exceeded"
				bestReject.Reason = fmt.Sprintf("per-run quota exceeded for lease %s (%d/%d)", l.ID, runUsed, l.MaxItemsPerRun)
				continue
			}
		}
		cp := cloneAutonomyLease(l)
		chosen = &cp
		chosenAction = matchedAct
		break
	}

	if chosen == nil {
		st.mu.Unlock()
		return bestReject
	}

	// Atomically consume quotas when executing.
	dailyUsed := chosen.DailyWritesUsed
	if chosen.DailyUsageDate != today {
		chosen.DailyUsageDate = today
		dailyUsed = 0
	}
	runUsed := 0
	runKey := ""
	if rid := strings.TrimSpace(req.RunID); rid != "" {
		runKey = chosen.ID + "\x00" + rid
		runUsed = st.runUsage[runKey]
	}
	var persistSeq uint64
	var docToPersist *autonomyLeaseFileDoc
	if req.ConsumeQuota {
		dailyUsed += writeCost
		chosen.DailyWritesUsed = dailyUsed
		st.leases[chosen.ID] = *chosen
		if runKey != "" {
			if _, exists := st.runUsage[runKey]; !exists {
				st.runUsageOrder = append(st.runUsageOrder, runKey)
				if len(st.runUsageOrder) > maxTrackedAutonomyRunCount {
					oldest := st.runUsageOrder[0]
					st.runUsageOrder = st.runUsageOrder[1:]
					delete(st.runUsage, oldest)
				}
			}
			runUsed += writeCost
			st.runUsage[runKey] = runUsed
		}
		seq, doc := st.snapshotLocked()
		persistSeq = seq
		docToPersist = &doc
	}
	st.mu.Unlock()

	if docToPersist != nil {
		_ = st.persistDoc(persistSeq, *docToPersist)
	}
	return AutonomyDecision{
		Allowed:         true,
		LeaseMatched:    true,
		LeaseID:         chosen.ID,
		Action:          chosenAction,
		Domain:          domain,
		RunWritesUsed:   runUsed,
		DailyWritesUsed: dailyUsed,
	}
}
