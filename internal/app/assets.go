package app

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/gateway"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

var bypassLoopbackProxyOnce sync.Once

func init() {
	// Configure loopback proxy bypass once at process init before any goroutines
	// or HTTP servers start reading http.DefaultTransport.Proxy concurrently.
	ensureLoopbackBypassesDefaultProxy()
}

func ensureLoopbackBypassesDefaultProxy() {
	bypassLoopbackProxyOnce.Do(func() {
		tr, ok := http.DefaultTransport.(*http.Transport)
		if !ok || tr == nil {
			return
		}
		origProxy := tr.Proxy
		if origProxy == nil {
			return
		}
		tr.Proxy = func(req *http.Request) (*url.URL, error) {
			if req != nil && req.URL != nil && isLoopbackHost(req.URL.Hostname()) {
				return nil, nil
			}
			return origProxy(req)
		}
	})
}

func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(strings.ToLower(host))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// sanitizeFrontendDevServerEnv checks whether a Wails `frontenddevserverurl`
// environment variable points to a live dev server. When `wails dev`'s Vite
// process has exited, leaving `frontenddevserverurl` set causes Wails to block
// startup for 60 seconds and then proxy every WebView request to the dead port
// (returning 502 Bad Gateway / a blank white window). Clearing the unreachable
// variable lets Wails fall back immediately to `assetdir` / embedded `distFS`.
func sanitizeFrontendDevServerEnv(logger *slog.Logger, timeout time.Duration) {
	ensureLoopbackBypassesDefaultProxy()

	if assetDir := strings.TrimSpace(os.Getenv("assetdir")); assetDir != "" {
		if info, err := os.Stat(filepath.Join(assetDir, "index.html")); err != nil || info.IsDir() {
			if logger != nil {
				logger.Warn("assetdir missing index.html; falling back to embedded assets", "assetdir", assetDir)
			}
			_ = os.Unsetenv("assetdir")
		}
	}

	raw := strings.TrimSpace(os.Getenv("frontenddevserverurl"))
	if raw == "" {
		return
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || !probeFrontendDevServer(parsed.Host, timeout) {
		if logger != nil {
			logger.Warn("frontend dev server unreachable; falling back to local assets", "url", raw)
		}
		_ = os.Unsetenv("frontenddevserverurl")
	}
}

func probeFrontendDevServer(hostPort string, timeout time.Duration) bool {
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false
		}
		step := 250 * time.Millisecond
		if remaining < step {
			step = remaining
		}
		conn, err := net.DialTimeout("tcp", hostPort, step)
		if err == nil {
			_ = conn.Close()
			return true
		}
		if time.Now().Add(50 * time.Millisecond).After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// assetServerMiddleware routes `/api/*` directly to the in-process gateway,
// normalizes WebView request bodies so Windows WebView2 COM IStream EOF reads
// (`S_OK` with `0` bytes) terminate cleanly as `io.EOF`, and falls back to the
// gateway's embedded/disk assets if the external frontend dev server proxy
// returns 502 Bad Gateway mid-session.
func assetServerMiddleware(gw http.Handler) assetserver.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				normalizeWebViewRequestBody(r)
				gw.ServeHTTP(w, gateway.WithAppProtocolDesktop(r))
				return
			}
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				normalizeWebViewRequestBody(r)
				next.ServeHTTP(w, r)
				return
			}
			origHost := r.Host
			origURL := *r.URL
			origHeader := w.Header().Clone()
			immutableAsset := isImmutableHashedAssetPath(r.URL.Path)
			fbw := &badGatewayFallbackWriter{
				ResponseWriter: w,
				header:         origHeader.Clone(),
				immutableAsset: immutableAsset,
			}
			next.ServeHTTP(fbw, r)
			if fbw.badGateway {
				r.Host = origHost
				*r.URL = origURL
				replaceHeaders(w.Header(), origHeader)
				if immutableAsset {
					gw.ServeHTTP(&immutableCacheResponseWriter{ResponseWriter: w}, r)
				} else {
					gw.ServeHTTP(w, r)
				}
				return
			}
			if !fbw.wroteHeader {
				fbw.copyHeaders()
			}
		})
	}
}

type immutableCacheResponseWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *immutableCacheResponseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	if code == http.StatusOK && w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", immutableAssetCacheControl)
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *immutableCacheResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		if w.Header().Get("Content-Type") == "" && len(p) > 0 {
			w.Header().Set("Content-Type", http.DetectContentType(p))
		}
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

const immutableAssetCacheControl = "public, max-age=31536000, immutable"

// isImmutableHashedAssetPath matches Vite/Rollup's content-hashed build outputs
// under `/assets/<name>-<hash>.<ext>` (including 8-character base64url hashes
// that may contain `-` or `_`) so WKWebView caches static bundles and sprites
// across re-mounts instead of re-fetching them through the custom URL scheme.
func isImmutableHashedAssetPath(urlPath string) bool {
	if !strings.HasPrefix(urlPath, "/assets/") {
		return false
	}
	base := urlPath[len("/assets/"):]
	if base == "" || strings.Contains(base, "/") {
		return false
	}
	dot := strings.LastIndexByte(base, '.')
	if dot <= 0 || dot == len(base)-1 {
		return false
	}
	stem := base[:dot]
	// Vite/Rollup default: `<name>-<8 base64url chars>` (where hash itself may contain '-').
	if len(stem) >= 10 && stem[len(stem)-9] == '-' && isHashLikeToken(stem[len(stem)-8:], true) {
		return true
	}
	// Longer hex/alphanumeric hashes without interior hyphens.
	dash := strings.LastIndexByte(stem, '-')
	if dash <= 0 {
		return false
	}
	hash := stem[dash+1:]
	return len(hash) >= 8 && isHashLikeToken(hash, false)
}

func isHashLikeToken(s string, allowDash bool) bool {
	if len(s) == 0 {
		return false
	}
	hasDigitOrUpper := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9', c >= 'A' && c <= 'Z':
			hasDigitOrUpper = true
		case c >= 'a' && c <= 'z', c == '_':
		case allowDash && c == '-':
		default:
			return false
		}
	}
	return hasDigitOrUpper
}

func replaceHeaders(dst, src http.Header) {
	for k := range dst {
		delete(dst, k)
	}
	for k, vals := range src {
		dst[k] = append([]string(nil), vals...)
	}
}

type badGatewayFallbackWriter struct {
	http.ResponseWriter
	header         http.Header
	immutableAsset bool
	wroteHeader    bool
	badGateway     bool
}

func (w *badGatewayFallbackWriter) Header() http.Header {
	return w.header
}

func (w *badGatewayFallbackWriter) copyHeaders() {
	replaceHeaders(w.ResponseWriter.Header(), w.header)
}

func (w *badGatewayFallbackWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	if code == http.StatusBadGateway {
		w.badGateway = true
		return
	}
	if w.immutableAsset && code == http.StatusOK && w.header.Get("Cache-Control") == "" {
		w.header.Set("Cache-Control", immutableAssetCacheControl)
	}
	w.copyHeaders()
	w.ResponseWriter.WriteHeader(code)
}

func (w *badGatewayFallbackWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		if w.header.Get("Content-Type") == "" && len(p) > 0 {
			w.header.Set("Content-Type", http.DetectContentType(p))
		}
		w.WriteHeader(http.StatusOK)
	}
	if w.badGateway {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

// normalizeWebViewRequestBody wraps non-empty Wails WebView request bodies so a
// zero-byte nil-error Read on a non-empty buffer terminates with io.EOF.
// On Windows, github.com/wailsapp/go-webview2/pkg/edge/IStream.Read maps COM
// S_OK directly to (n, nil) without checking n == 0, while WebView2's COM
// IStream::Read may signal EOF with (S_OK, pcbRead == 0). Without this guard,
// io.ReadAll, io.Copy, and outbound http.Client.Do calls hang until timeout.
func normalizeWebViewRequestBody(r *http.Request) {
	if r == nil || r.Body == nil || r.Body == http.NoBody {
		return
	}
	if _, ok := r.Body.(*eofOnZeroReadCloser); ok {
		return
	}
	r.Body = &eofOnZeroReadCloser{rc: r.Body}
}

type eofOnZeroReadCloser struct {
	rc io.ReadCloser
}

func (r *eofOnZeroReadCloser) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n, err := r.rc.Read(p)
	if n == 0 && err == nil {
		return 0, io.EOF
	}
	return n, err
}

func (r *eofOnZeroReadCloser) Close() error {
	return r.rc.Close()
}
