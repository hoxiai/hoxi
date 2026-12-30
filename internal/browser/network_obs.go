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
)

const (
	maxNetworkEntries     = 200
	maxNetworkBodies      = 5
	maxNetworkBodyBytes   = 4096
	maxNetworkScanBytes   = maxNetworkBodyBytes * 4
	maxDownloadPreviews   = 3
	maxDownloadPreviewLen = 16384
	maxDownloadScanBytes  = maxDownloadPreviewLen * 2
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
	BodyBytes     int               `json:"bodyBytes,omitempty"` // decoded payload, never transfer size
	DurationMs    int64             `json:"durationMs,omitempty"`
	Failed        bool              `json:"failed,omitempty"`
	ErrorText     string            `json:"errorText,omitempty"`
	Time          int64             `json:"time"`
	BodyPreview   string            `json:"bodyPreview,omitempty"`
	BodyTruncated bool              `json:"bodyTruncated,omitempty"`
	cdpReqID      network.RequestID // unexported; used only for on-demand GetResponseBody
	startedAt     time.Time
	lengthHint    int // Content-Length only for identity encoding without decoded chunk events
}

const secretJSONFieldNames = `token|auth_?token|access_?token|refresh_?token|id_?token|csrf_?token|x-?csrf-?token|session_?token|api_?key|app_?key|access_?key|secret_?key|sign|signature|_?m_h5_tk|_?tb_token_?|secret|password|passwd|passphrase|private_?key|client_?secret|session_?id|set-?cookie|cookie|authorization`

var (
	sensitiveQueryKeyRe       = regexp.MustCompile(`(?i)(token|key|secret|auth|sig|signature|sign|code|passw|pwd|session|cookie|jwt|cred|nonce|csrf|_m_h5_tk|_tb_token_)`)
	sensitiveEndpointRe       = regexp.MustCompile(`(?i)(/auth|/login|/signin|/oauth|/token|/session|/secret|/credential|/password|/cookie|/jwt)`)
	secretBodyTokenRe         = regexp.MustCompile(`(?i)(Bearer\s+[A-Za-z0-9._~+/-]+=*|sk-[A-Za-z0-9_-]{12,}|gh[pousr]_[A-Za-z0-9]{16,}|AKIA[0-9A-Z]{12,}|AIza[0-9A-Za-z_-]{20,}|xox[baprs]-[A-Za-z0-9-]{16,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}|-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----)`)
	secretPEMTailRe           = regexp.MustCompile(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*$`)
	secretJWTTailRe           = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{4,}(?:\.[A-Za-z0-9_-]*)?$`)
	secretJSONFieldRe         = regexp.MustCompile(`(?i)("(?:` + secretJSONFieldNames + `)"\s*:\s*)"(?:[^"\\]|\\.)*"`)
	secretJSONFieldTailRe     = regexp.MustCompile(`(?i)("(?:` + secretJSONFieldNames + `)"\s*:\s*)"(?:[^"\\]|\\.)*$`)
	secretJSONUnquotedFieldRe = regexp.MustCompile(`(?i)("(?:app_?key|access_?key|secret_?key|api_?key|sign|signature|token|auth_?token|access_?token|session_?id)"\s*:\s*)(?:[0-9]+)`)
	secretQueryParamInBodyRe  = regexp.MustCompile(`(?i)([?&](?:app_?key|appkey|sign|signature|token|access_?token|auth_?token|api_?key|cookie|auth|secret|csrf|_m_h5_tk|_tb_token_)=)[^&\s"'<>\\}]+`)
	secretHeaderLineInBodyRe  = regexp.MustCompile(`(?im)^((?:set-)?cookie|authorization|x-csrf-token)\s*:\s*[^\r\n]+`)
	sensitiveFileNameRe       = regexp.MustCompile(`(?i)(^\.env|\.env\.|secret|private.?key|id_rsa|id_ed25519|credential|password|passwd|passphrase|token|auth|cookie|\.pem$|\.key$|\.p12$|\.pfx$)`)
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
	s = secretPEMTailRe.ReplaceAllString(s, "[REDACTED]")
	s = secretJWTTailRe.ReplaceAllString(s, "[REDACTED]")
	s = secretJSONFieldRe.ReplaceAllString(s, `$1"[REDACTED]"`)
	s = secretJSONFieldTailRe.ReplaceAllString(s, `$1"[REDACTED]"`)
	s = secretJSONUnquotedFieldRe.ReplaceAllString(s, `$1"[REDACTED]"`)
	s = secretQueryParamInBodyRe.ReplaceAllString(s, `${1}[REDACTED]`)
	s = secretHeaderLineInBodyRe.ReplaceAllString(s, `$1: [REDACTED]`)
	return s
}

func trimIncompleteUTF8Tail(b []byte) []byte {
	for i := 0; i < 3 && len(b) > 0 && !utf8.Valid(b); i++ {
		b = b[:len(b)-1]
	}
	return b
}

// redactAndTruncatePreview redacts secrets on a larger bounded buffer before
// slicing to preview length, then re-runs tail redaction so secrets spanning
// either the scan boundary or preview boundary cannot leak.
func redactAndTruncatePreview(raw []byte, maxPreviewBytes, maxScanBytes int) (string, bool, bool) {
	scanTruncated := len(raw) > maxScanBytes
	scan := raw
	if scanTruncated {
		scan = trimIncompleteUTF8Tail(raw[:maxScanBytes])
	}
	if !utf8.Valid(scan) {
		return "", false, false
	}
	redacted := redactBodySecrets(string(scan))
	sliced := redacted
	previewTruncated := len(redacted) > maxPreviewBytes
	if previewTruncated {
		b := trimIncompleteUTF8Tail([]byte(redacted[:maxPreviewBytes]))
		sliced = redactBodySecrets(string(b))
	}
	return sliced, scanTruncated || previewTruncated, true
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
				var length int
				var encoding string
				for k, v := range ev.Response.Headers {
					switch strings.ToLower(k) {
					case "content-length":
						length, _ = strconv.Atoi(strings.TrimSpace(fmt.Sprint(v)))
					case "content-encoding":
						encoding = strings.TrimSpace(fmt.Sprint(v))
					}
				}
				if length > 0 && (encoding == "" || strings.EqualFold(encoding, "identity")) &&
					d.netEntries[i].Method != "HEAD" && ev.Response.Status != 304 && ev.Response.Status != 204 {
					d.netEntries[i].lengthHint = length
				}
				if ev.Response.Status >= 400 {
					d.netEntries[i].Failed = true
				}
				if !d.netEntries[i].startedAt.IsZero() {
					d.netEntries[i].DurationMs = max(0, now.Sub(d.netEntries[i].startedAt).Milliseconds())
				}
				break
			}
		}
	case *network.EventDataReceived:
		// CDP reports the decoded size separately from the on-wire bytes.
		// Count chunks without loading or retaining the actual response body.
		for i := len(d.netEntries) - 1; i >= 0; i-- {
			if d.netEntries[i].cdpReqID == ev.RequestID {
				if ev.DataLength > 0 {
					d.netEntries[i].BodyBytes += int(ev.DataLength)
				}
				break
			}
		}
	case *network.EventLoadingFinished:
		for i := len(d.netEntries) - 1; i >= 0; i-- {
			if d.netEntries[i].cdpReqID == ev.RequestID {
				if d.netEntries[i].BodyBytes == 0 {
					d.netEntries[i].BodyBytes = d.netEntries[i].lengthHint
				}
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
	res, err := sc.performNetworkAction(ctx, sc.directory, a)
	if err != nil {
		return map[string]any{"network": []NetworkEntry{}, "networkTotal": 0, "error": err.Error()}
	}
	return res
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
	buf, err := io.ReadAll(io.LimitReader(f, maxDownloadScanBytes+1))
	if err != nil {
		return "", false, err
	}
	preview, truncated, ok := redactAndTruncatePreview(buf, maxDownloadPreviewLen, maxDownloadScanBytes)
	if !ok {
		return "", false, nil
	}
	return preview, truncated, nil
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
			if root == "" {
				row["previewUnavailable"] = "Desktop Window mode saves downloads directly via Chrome; use Background or Temporary mode for managed body previews"
			} else if preview, trunc, err := readSafeDownloadPreview(root, d.ID, d.Filename); err == nil && preview != "" {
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
