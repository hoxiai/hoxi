package browser

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

const (
	maxNetworkEntries     = 60
	maxNetworkBodies      = 5
	maxNetworkBodyBytes   = 4096
	maxDownloadPreviews   = 3
	maxDownloadPreviewLen = 16384
)

// NetworkEntry represents one sanitized XHR/Fetch/Document network exchange
// captured on a browser tab for agent debugging.
type NetworkEntry struct {
	ID            int64             `json:"id"`
	Method        string            `json:"method"`
	URL           string            `json:"url"`
	ResourceType  string            `json:"resourceType,omitempty"`
	Status        int               `json:"status,omitempty"`
	MimeType      string            `json:"mimeType,omitempty"`
	DurationMs    int64             `json:"durationMs,omitempty"`
	Failed        bool              `json:"failed,omitempty"`
	ErrorText     string            `json:"errorText,omitempty"`
	Time          int64             `json:"time"`
	BodyPreview   string            `json:"bodyPreview,omitempty"`
	BodyTruncated bool              `json:"bodyTruncated,omitempty"`
	cdpReqID      network.RequestID // unexported; used only for on-demand GetResponseBody
	startedAt     time.Time
}

var (
	sensitiveQueryKeyRe = regexp.MustCompile(`(?i)(token|key|secret|auth|sig|signature|code|passw|pwd|session|cookie|jwt|cred|nonce|csrf)`)
	sensitiveEndpointRe = regexp.MustCompile(`(?i)(/auth|/login|/signin|/oauth|/token|/session|/secret|/credential|/password|/cookie|/jwt)`)
	secretBodyTokenRe   = regexp.MustCompile(`(?i)(Bearer\s+[A-Za-z0-9._~+/-]+=*|sk-[A-Za-z0-9_-]{12,}|gh[pousr]_[A-Za-z0-9]{16,}|AKIA[0-9A-Z]{12,}|AIza[0-9A-Za-z_-]{20,}|xox[baprs]-[A-Za-z0-9-]{16,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}|-----BEGIN [A-Z ]+PRIVATE KEY-----[\s\S]*?-----END [A-Z ]+PRIVATE KEY-----)`)
	secretJSONFieldRe   = regexp.MustCompile(`(?i)("(?:token|auth_?token|access_?token|refresh_?token|id_?token|api_?key|secret|password|passwd|private_?key|client_?secret|session_?id|cookie|authorization)"\s*:\s*)"([^"\\]|\\.)*"`)
	sensitiveFileNameRe = regexp.MustCompile(`(?i)(^\.env|\.env\.|secret|private.?key|id_rsa|id_ed25519|credential|password|passwd|\.pem$|\.key$|\.p12$|\.pfx$)`)
)

func sanitizeNetworkURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	u.User = nil
	u.Fragment = ""
	u.RawFragment = ""
	if u.RawQuery != "" {
		q := u.Query()
		for k := range q {
			if sensitiveQueryKeyRe.MatchString(k) {
				q.Set(k, "[REDACTED]")
			}
		}
		u.RawQuery = q.Encode()
	}
	return clipped(u.String(), 1024)
}

func redactBodySecrets(raw string) string {
	s := secretBodyTokenRe.ReplaceAllString(raw, "[REDACTED]")
	s = secretJSONFieldRe.ReplaceAllString(s, `$1"[REDACTED]"`)
	return s
}

func isPreviewableMime(mimeType string) bool {
	m := strings.ToLower(strings.TrimSpace(mimeType))
	if idx := strings.IndexByte(m, ';'); idx >= 0 {
		m = strings.TrimSpace(m[:idx])
	}
	if strings.HasPrefix(m, "text/") {
		return true
	}
	switch m {
	case "application/json", "application/problem+json", "application/ld+json",
		"application/xml", "application/xhtml+xml", "application/javascript",
		"application/x-javascript", "application/graphql-response+json":
		return true
	default:
		return strings.HasSuffix(m, "+json") || strings.HasSuffix(m, "+xml")
	}
}

func isTrackedNetworkResourceType(rt network.ResourceType) bool {
	switch rt {
	case network.ResourceTypeXHR, network.ResourceTypeFetch, network.ResourceTypeDocument:
		return true
	default:
		return false
	}
}

func (d *diagnosticTracker) recordNetworkEvent(raw any) {
	now := time.Now()
	switch ev := raw.(type) {
	case *network.EventRequestWillBeSent:
		if !isTrackedNetworkResourceType(ev.Type) {
			return
		}
		cleanURL := sanitizeNetworkURL(ev.Request.URL)
		if cleanURL == "" {
			return
		}
		d.netNext++
		entry := NetworkEntry{
			ID:           d.netNext,
			Method:       strings.ToUpper(strings.TrimSpace(ev.Request.Method)),
			URL:          cleanURL,
			ResourceType: string(ev.Type),
			Time:         now.UnixMilli(),
			cdpReqID:     ev.RequestID,
			startedAt:    now,
		}
		d.netEntries = append(d.netEntries, entry)
		if len(d.netEntries) > maxNetworkEntries {
			d.netEntries = d.netEntries[len(d.netEntries)-maxNetworkEntries:]
		}
	case *network.EventResponseReceived:
		for i := len(d.netEntries) - 1; i >= 0; i-- {
			if d.netEntries[i].cdpReqID == ev.RequestID {
				d.netEntries[i].Status = int(ev.Response.Status)
				d.netEntries[i].MimeType = clipped(ev.Response.MimeType, 128)
				if ev.Response.Status >= 400 {
					d.netEntries[i].Failed = true
				}
				if !d.netEntries[i].startedAt.IsZero() {
					d.netEntries[i].DurationMs = max(0, now.Sub(d.netEntries[i].startedAt).Milliseconds())
				}
				break
			}
		}
	case *network.EventLoadingFinished:
		for i := len(d.netEntries) - 1; i >= 0; i-- {
			if d.netEntries[i].cdpReqID == ev.RequestID {
				if !d.netEntries[i].startedAt.IsZero() {
					d.netEntries[i].DurationMs = max(0, now.Sub(d.netEntries[i].startedAt).Milliseconds())
				}
				break
			}
		}
	case *network.EventLoadingFailed:
		for i := len(d.netEntries) - 1; i >= 0; i-- {
			if d.netEntries[i].cdpReqID == ev.RequestID {
				d.netEntries[i].Failed = true
				code := navigationErrorCode.FindString(ev.ErrorText)
				if code == "" {
					if ev.Canceled {
						code = "canceled"
					} else {
						code = "request_failed"
					}
				}
				d.netEntries[i].ErrorText = code
				if !d.netEntries[i].startedAt.IsZero() {
					d.netEntries[i].DurationMs = max(0, now.Sub(d.netEntries[i].startedAt).Milliseconds())
				}
				break
			}
		}
	}
}

func (d *diagnosticTracker) snapshotNetwork() []NetworkEntry {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]NetworkEntry, len(d.netEntries))
	copy(out, d.netEntries)
	return out
}

func matchesNetworkFilter(entry NetworkEntry, urlFilter, textFilter string) bool {
	if urlFilter != "" && !strings.Contains(strings.ToLower(entry.URL), strings.ToLower(urlFilter)) {
		return false
	}
	tf := strings.ToLower(strings.TrimSpace(textFilter))
	if tf == "" {
		return true
	}
	switch tf {
	case "error", "failed":
		return entry.Failed || entry.Status >= 400
	case "2xx":
		return entry.Status >= 200 && entry.Status < 300
	case "3xx":
		return entry.Status >= 300 && entry.Status < 400
	case "4xx":
		return entry.Status >= 400 && entry.Status < 500
	case "5xx":
		return entry.Status >= 500 && entry.Status < 600
	}
	if code, err := strconv.Atoi(tf); err == nil && code >= 100 && code < 600 {
		return entry.Status == code
	}
	return strings.EqualFold(entry.Method, tf) || strings.EqualFold(entry.ResourceType, tf)
}

func (sc *scope) performNetwork(ctx context.Context, a Action) map[string]any {
	var all []NetworkEntry
	if sc != nil && sc.diagnostics != nil {
		if d := sc.diagnostics[sc.tabID]; d != nil {
			all = d.snapshotNetwork()
		}
	}
	urlFilter := strings.TrimSpace(a.URL)
	textFilter := strings.TrimSpace(a.Text)
	filtered := make([]NetworkEntry, 0, len(all))
	for _, entry := range all {
		if matchesNetworkFilter(entry, urlFilter, textFilter) {
			filtered = append(filtered, entry)
		}
	}

	if a.IncludeBody && len(filtered) > 0 && sc != nil && sc.browser != nil {
		fetched := 0
		for i := len(filtered) - 1; i >= 0 && fetched < maxNetworkBodies; i-- {
			entry := &filtered[i]
			if entry.cdpReqID == "" || entry.Status == 0 || !isPreviewableMime(entry.MimeType) || sensitiveEndpointRe.MatchString(entry.URL) {
				continue
			}
			bodyCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			var rawBody []byte
			err := sc.withTab(bodyCtx, chromedp.ActionFunc(func(tctx context.Context) error {
				var bErr error
				rawBody, bErr = network.GetResponseBody(entry.cdpReqID).Do(tctx)
				return bErr
			}))
			cancel()
			if err != nil || len(rawBody) == 0 || !utf8.Valid(rawBody) {
				continue
			}
			fetched++
			truncated := len(rawBody) > maxNetworkBodyBytes
			slice := rawBody
			if truncated {
				slice = rawBody[:maxNetworkBodyBytes]
				for len(slice) > 0 && !utf8.Valid(slice) {
					slice = slice[:len(slice)-1]
				}
			}
			entry.BodyPreview = redactBodySecrets(string(slice))
			entry.BodyTruncated = truncated
		}
	}

	return map[string]any{
		"network":      filtered,
		"networkTotal": len(all),
	}
}

func isSafeTextDownloadExt(filename string) bool {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".txt", ".csv", ".tsv", ".json", ".jsonl", ".md", ".xml", ".yaml", ".yml", ".log", ".html", ".svg":
		return true
	default:
		return false
	}
}

func readSafeDownloadPreview(root, id, filename string) (string, bool, error) {
	if root == "" || !downloadID.MatchString(id) || sensitiveFileNameRe.MatchString(filename) || !isSafeTextDownloadExt(filename) {
		return "", false, nil
	}
	target := filepath.Join(root, id)
	info, err := os.Lstat(target)
	if err != nil || !info.Mode().IsRegular() {
		return "", false, err
	}
	f, err := os.Open(target)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	buf, err := io.ReadAll(io.LimitReader(f, maxDownloadPreviewLen+1))
	if err != nil {
		return "", false, err
	}
	if !utf8.Valid(buf) {
		return "", false, nil
	}
	truncated := len(buf) > maxDownloadPreviewLen
	if truncated {
		buf = buf[:maxDownloadPreviewLen]
		for len(buf) > 0 && !utf8.Valid(buf) {
			buf = buf[:len(buf)-1]
		}
	}
	return redactBodySecrets(string(buf)), truncated, nil
}

func (sc *scope) performDownloads(ctx context.Context, a Action) (map[string]any, error) {
	if sc == nil || sc.workflows == nil {
		return map[string]any{"downloads": []any{}}, nil
	}
	nameFilter := strings.ToLower(strings.TrimSpace(a.Text))
	matchDownloads := func() ([]Download, bool) {
		st := sc.workflows.snapshot(sc.tabID)
		matched := make([]Download, 0, len(st.Downloads))
		hasPending := false
		for _, d := range st.Downloads {
			if nameFilter != "" && !strings.Contains(strings.ToLower(d.Filename), nameFilter) {
				continue
			}
			matched = append(matched, d)
			if d.Status == "inProgress" {
				hasPending = true
			}
		}
		return matched, hasPending
	}

	if a.TimeoutMs > 0 {
		dur := time.Duration(min(max(a.TimeoutMs, 100), 30000)) * time.Millisecond
		deadline := time.Now().Add(dur)
		for time.Now().Before(deadline) {
			items, pending := matchDownloads()
			if len(items) > 0 && !pending {
				break
			}
			timer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			}
		}
	}

	items, _ := matchDownloads()
	sc.workflows.mu.Lock()
	root := sc.workflows.root
	sc.workflows.mu.Unlock()

	out := make([]map[string]any, 0, len(items))
	previews := 0
	for i, d := range items {
		row := map[string]any{
			"id":       d.ID,
			"filename": d.Filename,
			"status":   d.Status,
			"received": d.Received,
			"total":    d.Total,
		}
		if d.Saved != "" {
			row["saved"] = d.Saved
		}
		if d.Error != "" {
			row["error"] = d.Error
		}
		if a.IncludeBody && d.Status == "completed" && previews < maxDownloadPreviews && i >= len(items)-maxDownloadPreviews {
			if preview, trunc, err := readSafeDownloadPreview(root, d.ID, d.Filename); err == nil && preview != "" {
				row["preview"] = preview
				if trunc {
					row["previewTruncated"] = true
				}
				previews++
			}
		}
		out = append(out, row)
	}
	res := map[string]any{"downloads": out}
	if len(out) == 0 && nameFilter != "" {
		res["filter"] = fmt.Sprintf("no downloads matched %q", a.Text)
	}
	return res, nil
}
