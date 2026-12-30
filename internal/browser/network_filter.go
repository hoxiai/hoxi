package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

const (
	maxNetworkSaveBodies    = 50
	maxNetworkSaveBodyBytes = 512 << 10
	maxNetworkSaveScanBytes = 1 << 20
	maxNetworkExcludeURLLen = 1024
)

func normalizeNetworkResourceTypes(raw []string) (map[string]bool, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > 3 {
		return nil, errors.New("resourceTypes accepts at most 3 items (XHR, Fetch, Document)")
	}
	allowed := make(map[string]bool, len(raw))
	for _, item := range raw {
		switch strings.ToLower(strings.TrimSpace(item)) {
		case "xhr":
			allowed["xhr"] = true
		case "fetch":
			allowed["fetch"] = true
		case "document":
			allowed["document"] = true
		default:
			return nil, fmt.Errorf("invalid resourceType %q (expected XHR, Fetch, or Document)", item)
		}
	}
	return allowed, nil
}

func looksLikeRegexPattern(s string) bool {
	return strings.ContainsAny(s, "|()[]\\^$") || strings.Contains(s, ".*") || strings.Contains(s, ".+")
}

// compileExcludeURLMatcher parses excludeUrl as either an explicit /regex/i
// literal, a RE2 regex expression (when containing regex operators without
// top-level commas), or a comma-separated list of case-insensitive URL
// substrings (e.g. "mtop.cbu.national.exchange,.js,.css,beacon").
func compileExcludeURLMatcher(raw string) (func(string) bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	if len(trimmed) > maxNetworkExcludeURLLen {
		return nil, fmt.Errorf("excludeUrl must be at most %d characters", maxNetworkExcludeURLLen)
	}
	// Explicit /pattern/ or /pattern/i regex literal.
	if strings.HasPrefix(trimmed, "/") && len(trimmed) >= 2 {
		pat := ""
		flags := ""
		if strings.HasSuffix(trimmed, "/i") && len(trimmed) >= 3 {
			pat = trimmed[1 : len(trimmed)-2]
			flags = "(?i)"
		} else if strings.HasSuffix(trimmed, "/") {
			pat = trimmed[1 : len(trimmed)-1]
		}
		if pat != "" {
			re, err := regexp.Compile(flags + pat)
			if err != nil {
				return nil, fmt.Errorf("invalid excludeUrl regex: %w", err)
			}
			return func(u string) bool { return re.MatchString(u) }, nil
		}
	}

	// Whole-string regex when no comma or when grouping syntax is used.
	if (!strings.Contains(trimmed, ",") && looksLikeRegexPattern(trimmed)) ||
		strings.ContainsAny(trimmed, "()[]{}") {
		re, err := regexp.Compile("(?i)" + trimmed)
		if err != nil {
			return nil, fmt.Errorf("invalid excludeUrl regex: %w", err)
		}
		return func(u string) bool { return re.MatchString(u) }, nil
	}

	parts := strings.Split(trimmed, ",")
	var subs []string
	var regexes []*regexp.Regexp
	for _, p := range parts {
		tok := strings.TrimSpace(p)
		if tok == "" {
			continue
		}
		if looksLikeRegexPattern(tok) {
			re, err := regexp.Compile("(?i)" + tok)
			if err != nil {
				return nil, fmt.Errorf("invalid excludeUrl regex segment %q: %w", tok, err)
			}
			regexes = append(regexes, re)
		} else {
			subs = append(subs, strings.ToLower(tok))
		}
	}
	if len(subs) == 0 && len(regexes) == 0 {
		return nil, errors.New("excludeUrl must contain at least one pattern or substring")
	}
	return func(u string) bool {
		lower := strings.ToLower(u)
		for _, sub := range subs {
			if strings.Contains(lower, sub) {
				return true
			}
		}
		for _, re := range regexes {
			if re.MatchString(u) {
				return true
			}
		}
		return false
	}, nil
}

func effectiveNetworkBodyBytes(e NetworkEntry) int {
	if e.BodyBytes > 0 {
		return e.BodyBytes
	}
	return len(e.BodyPreview)
}

func sanitizeNetworkEntryForOutput(e NetworkEntry) NetworkEntry {
	e.URL = sanitizeNetworkURL(e.URL)
	e.ErrorText = redactBodySecrets(e.ErrorText)
	if e.URL == "" || sensitiveEndpointRe.MatchString(e.URL) {
		e.BodyPreview = ""
		e.BodyTruncated = false
		return e
	}
	if e.BodyPreview != "" {
		e.BodyPreview = redactBodySecrets(e.BodyPreview)
	}
	return e
}

func (sc *scope) performNetworkAction(ctx context.Context, callerDir string, a Action) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	saveTo := strings.TrimSpace(a.SaveTo)
	worktreeDir := strings.TrimSpace(callerDir)
	if worktreeDir == "" && sc != nil {
		worktreeDir = strings.TrimSpace(sc.directory)
	}
	if saveTo != "" {
		if _, _, err := resolveSafeEvaluateSavePath(worktreeDir, saveTo); err != nil {
			return nil, err
		}
	}
	resTypes, err := normalizeNetworkResourceTypes(a.ResourceTypes)
	if err != nil {
		return nil, actionConflictError{msg: err.Error()}
	}
	excludeMatch, err := compileExcludeURLMatcher(a.ExcludeURL)
	if err != nil {
		return nil, actionConflictError{msg: err.Error()}
	}

	var all []NetworkEntry
	if sc != nil && sc.diagnostics != nil {
		if d := sc.diagnostics[sc.tabID]; d != nil {
			all = d.snapshotNetwork()
		}
	}

	urlFilter := strings.TrimSpace(a.URL)
	textFilter := strings.TrimSpace(a.Text)
	candidates := make([]NetworkEntry, 0, len(all))
	for _, entry := range all {
		if !matchesNetworkFilter(entry, urlFilter, textFilter) {
			continue
		}
		if len(resTypes) > 0 && !resTypes[strings.ToLower(strings.TrimSpace(entry.ResourceType))] {
			continue
		}
		if excludeMatch != nil && excludeMatch(entry.URL) {
			continue
		}
		if a.MinBodyBytes > 0 && entry.BodyBytes > 0 && entry.BodyBytes < a.MinBodyBytes {
			continue
		}
		candidates = append(candidates, entry)
	}

	wantBodies := a.IncludeBody || saveTo != ""
	probeLimitReached := false
	if (wantBodies || a.MinBodyBytes > 0) && len(candidates) > 0 && sc != nil && sc.browser != nil {
		maxBodies := maxNetworkBodies
		maxPreview := maxNetworkBodyBytes
		maxScan := maxNetworkScanBytes
		budget := 5 * time.Second
		if saveTo != "" {
			maxBodies = maxNetworkSaveBodies
			maxPreview = maxNetworkSaveBodyBytes
			maxScan = maxNetworkSaveScanBytes
			budget = 10 * time.Second
		}
		probeCtx, stop := context.WithTimeout(ctx, budget)
		defer stop()
		// Bound attempts too: failed and empty responses don't count as previews.
		attempts, fetched := 0, 0
		for i := len(candidates) - 1; i >= 0; i-- {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			entry := &candidates[i]
			if entry.cdpReqID == "" || entry.Status == 0 || !isPreviewableMime(entry.MimeType) || sensitiveEndpointRe.MatchString(entry.URL) {
				continue
			}
			needSize := a.MinBodyBytes > 0 && entry.BodyBytes == 0
			if !needSize && (!wantBodies || fetched >= maxBodies) {
				continue
			}
			if attempts >= maxBodies+maxNetworkBodies || probeCtx.Err() != nil {
				probeLimitReached = true
				break
			}
			attempts++
			bodyCtx, cancel := context.WithTimeout(probeCtx, 1500*time.Millisecond)
			var rawBody []byte
			bErr := sc.withTab(bodyCtx, chromedp.ActionFunc(func(tctx context.Context) error {
				var getErr error
				rawBody, getErr = network.GetResponseBody(entry.cdpReqID).Do(tctx)
				return getErr
			}))
			cancel()
			if bErr != nil || len(rawBody) == 0 {
				continue
			}
			entry.BodyBytes = len(rawBody)
			if a.MinBodyBytes > 0 && entry.BodyBytes < a.MinBodyBytes {
				continue
			}
			if wantBodies && fetched < maxBodies {
				preview, truncated, ok := redactAndTruncatePreview(rawBody, maxPreview, maxScan)
				if !ok {
					continue
				}
				fetched++
				entry.BodyPreview = preview
				entry.BodyTruncated = truncated
			}
		}
	}

	filtered := make([]NetworkEntry, 0, len(candidates))
	for _, entry := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entry = sanitizeNetworkEntryForOutput(entry)
		if a.MinBodyBytes > 0 && effectiveNetworkBodyBytes(entry) < a.MinBodyBytes {
			continue
		}
		if !wantBodies {
			entry.BodyPreview = ""
			entry.BodyTruncated = false
		}
		filtered = append(filtered, entry)
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if saveTo != "" {
		dump := map[string]any{
			"capturedAt":   time.Now().UnixMilli(),
			"matchedCount": len(filtered),
			"networkTotal": len(all),
			"entries":      filtered,
		}
		if probeLimitReached {
			dump["bodyProbeLimitReached"] = true
		}
		data, mErr := json.MarshalIndent(dump, "", "  ")
		if mErr != nil {
			return nil, mErr
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		savedRel, wErr := writeEvaluateSaveFile(worktreeDir, saveTo, data)
		if wErr != nil {
			return nil, wErr
		}
		summary := make([]map[string]any, 0, len(filtered))
		for _, e := range filtered {
			row := map[string]any{
				"id":           e.ID,
				"method":       e.Method,
				"url":          e.URL,
				"resourceType": e.ResourceType,
				"status":       e.Status,
				"mimeType":     e.MimeType,
				"bodyBytes":    effectiveNetworkBodyBytes(e),
				"durationMs":   e.DurationMs,
			}
			if e.BodyTruncated {
				row["bodyTruncated"] = true
			}
			if e.Failed {
				row["failed"] = true
			}
			if e.ErrorText != "" {
				row["errorText"] = e.ErrorText
			}
			summary = append(summary, row)
		}
		out := map[string]any{
			"ok":             true,
			"savedTo":        savedRel,
			"matchedCount":   len(filtered),
			"bytes":          len(data),
			"entriesSummary": summary,
			"networkTotal":   len(all),
		}
		if probeLimitReached {
			out["bodyProbeLimitReached"] = true
		}
		return out, nil
	}

	out := map[string]any{
		"network":      filtered,
		"networkTotal": len(all),
	}
	if probeLimitReached {
		out["bodyProbeLimitReached"] = true
	}
	return out, nil
}
