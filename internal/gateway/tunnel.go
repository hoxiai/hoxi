package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/tunnel"
)

// remoteSourceKey marks a request as coming from a paired remote controller and
// records which transport it arrived on. The GoPanel tunnel and the LAN pairing
// listener share the same route allow-list and file-root confinement; only the
// transport and the approval-source label differ.
type remoteSourceKey struct{}

const (
	remoteSourceTunnel = "tunnel"
	remoteSourceLAN    = "lan"
	remoteSourceRelay  = "relay"
)

// tunnelRoute is one (method, path pattern) the mobile app may reach through
// the GoPanel tunnel. Patterns match segment by segment; "*" matches exactly
// one non-empty segment. Nothing is matched by prefix, so a route added to a
// domain package stays desktop-only until it is listed here (and in
// docs/gopanel-hoxi-remote-tunnel.md).
type tunnelRoute struct {
	method  string
	pattern string
}

// Everything not listed (tunnel and account management, provider config and
// keys, browser, clipboard, dialogs, updater, file open/validate, worktree
// command execution, raw OpenCode passthrough, legacy runner routes, runner
// hooks) is answered with 403.
var tunnelRoutes = []tunnelRoute{
	{http.MethodGet, "/healthz"},
	{http.MethodGet, "/api/hoxi/bootstrap"},
	{http.MethodGet, "/api/hoxi/system-info"},
	// Sanitized model ids/names only; models-config and the other provider
	// routes carry keys and stay desktop-only.
	{http.MethodGet, "/api/hoxi/provider/models"},
	{http.MethodGet, "/api/hoxi/runner/antigravity/models"},
	{http.MethodGet, "/api/hoxi/runner/claude-code/models"},
	{http.MethodGet, "/api/hoxi/runner/gemini-cli/models"},
	{http.MethodGet, "/api/hoxi/runner/codebuddy/models"},
	{http.MethodGet, "/api/hoxi/runner/qoder/models"},
	{http.MethodGet, "/api/hoxi/runner/codex/models"},

	// Session plane. Steering is a prompt sent while the session is busy.
	// PATCH is restricted to title updates and clearing awaitingReply (see tunnelBodyAllowed).
	{http.MethodGet, "/api/hoxi/sessions"},
	{http.MethodPost, "/api/hoxi/sessions"},
	{http.MethodGet, "/api/hoxi/sessions/status"},
	{http.MethodGet, "/api/hoxi/sessions/*"},
	{http.MethodPatch, "/api/hoxi/sessions/*"},
	{http.MethodGet, "/api/hoxi/sessions/*/message"},
	{http.MethodGet, "/api/hoxi/sessions/*/diff"},
	{http.MethodPost, "/api/hoxi/sessions/*/prompt"},
	{http.MethodPost, "/api/hoxi/sessions/*/prompt_async"},
	{http.MethodPost, "/api/hoxi/sessions/*/runtime"},
	{http.MethodPost, "/api/hoxi/sessions/*/abort"},
	{http.MethodPost, "/api/hoxi/sessions/*/stop-tool"},
	{http.MethodPost, "/api/hoxi/sessions/*/recall-steer"},
	{http.MethodPost, "/api/hoxi/sessions/*/revert"},
	{http.MethodPost, "/api/hoxi/sessions/*/unrevert"},
	{http.MethodPost, "/api/hoxi/sessions/*/fork"},

	// Event, approval, question and request-outcome inspection planes.
	{http.MethodGet, "/api/hoxi/event"},
	{http.MethodGet, "/api/hoxi/requests/*"},
	{http.MethodGet, "/api/hoxi/permission"},
	{http.MethodPost, "/api/hoxi/permission/*/reply"},
	{http.MethodGet, "/api/hoxi/question"},
	{http.MethodPost, "/api/hoxi/question/*/reply"},
	{http.MethodPost, "/api/hoxi/question/*/reject"},

	// Worktree review. commit is accepted only with push=false (see
	// tunnelBodyAllowed); push, checkout, verify-*, setup-retry, prune and
	// delete stay desktop-only.
	{http.MethodGet, "/api/hoxi/worktree/status"},
	{http.MethodGet, "/api/hoxi/worktree/diff"},
	{http.MethodGet, "/api/hoxi/worktree/branches"},
	{http.MethodGet, "/api/hoxi/worktree/verify-status"},
	{http.MethodPost, "/api/hoxi/worktree/commit"},
	{http.MethodPost, "/api/hoxi/worktree/apply"},

	{http.MethodPost, "/api/hoxi/attachments"},
	{http.MethodGet, "/api/hoxi/attachments/*"},
	{http.MethodGet, "/api/hoxi/attachments/*/content"},
	{http.MethodGet, "/api/hoxi/skills/list"},
	// Marketplace catalog is published metadata only; installing writes
	// ~/.hoxi and stays desktop-only.
	{http.MethodGet, "/api/hoxi/skills/marketplace"},
	{http.MethodGet, "/api/hoxi/workspaces"},
	{http.MethodGet, workAppRegistryPath},
	{http.MethodGet, workAppOverviewPath},
	{http.MethodGet, workPackageSessionsPattern},
	{http.MethodPost, workPackageSessionsPattern},

	// Local file reads and controlled uploads, confined to workspace folders
	// and session worktrees for tunnel requests (see tunnelFilePathAllowed).
	// The content routes also require ?path= so nothing falls through to the
	// OpenCode proxy.
	{http.MethodGet, "/file/content"},
	{http.MethodGet, "/api/file/content"},
	{http.MethodGet, "/api/hoxi/file/content"},
	{http.MethodGet, "/api/hoxi/file/list"},
	{http.MethodGet, "/api/hoxi/file/search"},
	{http.MethodPost, "/api/hoxi/file/upload"},
}

var tunnelFileContentRoutes = map[string]bool{
	"/file/content":          true,
	"/api/file/content":      true,
	"/api/hoxi/file/content": true,
}

func tunnelPatternMatch(pattern, requestPath string) bool {
	want := strings.Split(pattern, "/")
	got := strings.Split(requestPath, "/")
	if len(want) != len(got) {
		return false
	}
	for i := range want {
		if want[i] == "*" {
			if got[i] == "" {
				return false
			}
			continue
		}
		if want[i] != got[i] {
			return false
		}
	}
	return true
}

// tunnelRouteAllowed reports whether method + path is on the remote allow-list.
// The path must already be in path.Clean form so "..", "//" and trailing
// slashes cannot reach a different handler than the one that was checked.
func tunnelRouteAllowed(method, requestPath string) bool {
	if requestPath == "" || path.Clean(requestPath) != requestPath {
		return false
	}
	for _, route := range tunnelRoutes {
		if route.method == method && tunnelPatternMatch(route.pattern, requestPath) {
			return true
		}
	}
	return false
}

// tunnelRequestAllowed applies the route table plus the per-route query rules.
func tunnelRequestAllowed(r *http.Request) bool {
	// Encoded separators ("%2F") would let the mux and the allow-list see
	// different paths; no legitimate mobile route needs them.
	if r.URL.RawPath != "" {
		return false
	}
	if !tunnelRouteAllowed(r.Method, r.URL.Path) {
		return false
	}
	if r.Method == http.MethodPatch && r.URL.Path == "/api/hoxi/sessions/status" {
		return false
	}
	if (r.URL.Path == workAppRegistryPath || r.URL.Path == workAppOverviewPath || strings.HasPrefix(r.URL.Path, workPackageSessionsPrefix)) && r.URL.RawQuery != "" {
		return false
	}
	if tunnelFileContentRoutes[r.URL.Path] && strings.TrimSpace(r.URL.Query().Get("path")) == "" {
		return false
	}
	return true
}

const (
	maxTunnelInspectedBody     = 16 << 20
	maxRemoteSessionPatchBytes = 4 << 10
	maxRemoteSessionTitleRunes = 200
)

// tunnelMultipartBodyRoute reports whether path is one of the explicit routes
// that parses a multipart request body. Anything else is JSON, so the directory
// guard must inspect it even when a caller labels the request multipart/form-data.
func tunnelMultipartBodyRoute(path string) bool {
	return path == "/api/hoxi/attachments" || path == "/api/hoxi/file/upload"
}

// multipartDirectoryFields extracts the directory and sessionID form fields
// from a buffered multipart body without consuming the original request.
func multipartDirectoryFields(raw []byte, contentType string) (sessionID, directory string, ok bool) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return "", "", false
	}
	reader := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", "", false
		}
		name := strings.TrimSpace(part.FormName())
		if part.FileName() != "" || (name != "directory" && name != "sessionID") {
			_, _ = io.Copy(io.Discard, io.LimitReader(part, maxTunnelInspectedBody+1))
			continue
		}
		value, err := io.ReadAll(io.LimitReader(part, 4096))
		if err != nil {
			return "", "", false
		}
		if name == "directory" && directory == "" {
			directory = strings.TrimSpace(string(value))
		}
		if name == "sessionID" && sessionID == "" {
			sessionID = strings.TrimSpace(string(value))
		}
	}
	return sessionID, directory, true
}

type bufferedTunnelBody struct {
	*bytes.Reader
	raw []byte
}

func (b *bufferedTunnelBody) Close() error { return nil }

func readTunnelRequestBody(r *http.Request) ([]byte, bool) {
	if b, ok := r.Body.(*bufferedTunnelBody); ok {
		b.Reader.Reset(b.raw)
		return b.raw, true
	}
	limit := maxTunnelInspectedBody
	if r.Method == http.MethodPost && r.URL.Path == "/api/hoxi/file/upload" && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))), "multipart/") {
		limit = maxWorkspaceUploadJSONBytes
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
	_ = r.Body.Close()
	if err != nil || len(raw) > limit {
		return nil, false
	}
	r.Body = &bufferedTunnelBody{Reader: bytes.NewReader(raw), raw: raw}
	r.ContentLength = int64(len(raw))
	return raw, true
}

// tunnelBodyAllowed rejects request bodies that would turn an allowed route
// into a desktop-only operation. The body is restored for the real handler.
func tunnelBodyAllowed(r *http.Request) bool {
	if r.Method == http.MethodPatch && tunnelPatternMatch("/api/hoxi/sessions/*", r.URL.Path) {
		return tunnelSessionPatchBodyAllowed(r)
	}
	if r.Method != http.MethodPost {
		return true
	}
	isCommit := r.URL.Path == "/api/hoxi/worktree/commit"
	isPermReply := tunnelPatternMatch("/api/hoxi/permission/*/reply", r.URL.Path)
	if !isCommit && !isPermReply {
		return true
	}
	if r.Body == nil || r.Body == http.NoBody {
		return isCommit
	}
	raw, ok := readTunnelRequestBody(r)
	if !ok {
		return false
	}
	if isPermReply {
		var body struct {
			Reply      string `json:"reply"`
			GrantClass bool   `json:"grantClass"`
		}
		if json.Unmarshal(raw, &body) != nil {
			return false
		}
		return (body.Reply == "once" || body.Reply == "reject") && !body.GrantClass
	}
	var body struct {
		Push bool `json:"push"`
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return true
	}
	if json.Unmarshal(raw, &body) != nil {
		return false
	}
	return !body.Push
}

// tunnelSessionPatchBodyAllowed restricts remote PATCH /api/hoxi/sessions/* to
// single-field title updates or clearing awaitingReply (false), blocking
// sandboxMode, commandSandbox, archived, awaitingReply=true, and any unknown
// or duplicate fields, and re-encodes a sanitized body.
func tunnelSessionPatchBodyAllowed(r *http.Request) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return false
	}
	raw, ok := readTunnelRequestBody(r)
	if !ok {
		return false
	}
	sanitized, ok := parseRemoteSessionPatch(raw)
	if !ok {
		return false
	}
	r.Body = &bufferedTunnelBody{Reader: bytes.NewReader(sanitized), raw: sanitized}
	r.ContentLength = int64(len(sanitized))
	return true
}

func parseRemoteSessionPatch(raw []byte) ([]byte, bool) {
	if len(raw) == 0 || len(raw) > maxRemoteSessionPatchBytes {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, false
	}
	seenKey := ""
	var title string
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, ok := keyTok.(string)
		if !ok || seenKey != "" {
			return nil, false
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, false
		}
		switch key {
		case "title":
			if len(val) == 0 || val[0] != '"' {
				return nil, false
			}
			if err := json.Unmarshal(val, &title); err != nil {
				return nil, false
			}
		case "awaitingReply":
			if !bytes.Equal(bytes.TrimSpace(val), []byte("false")) {
				return nil, false
			}
		default:
			return nil, false
		}
		seenKey = key
	}
	endTok, err := dec.Token()
	if err != nil || endTok != json.Delim('}') {
		return nil, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	switch seenKey {
	case "title":
		title = strings.TrimSpace(title)
		if title == "" || utf8.RuneCountInString(title) > maxRemoteSessionTitleRunes {
			return nil, false
		}
		for _, r := range title {
			if r < 0x20 || r == 0x7f {
				return nil, false
			}
		}
		sanitized, err := json.Marshal(struct {
			Title string `json:"title"`
		}{Title: title})
		if err != nil {
			return nil, false
		}
		return sanitized, true
	case "awaitingReply":
		return []byte(`{"awaitingReply":false}`), true
	default:
		return nil, false
	}
}

func remoteSource(r *http.Request) string {
	source, _ := r.Context().Value(remoteSourceKey{}).(string)
	return source
}

// isRemoteRequest reports whether the request arrived from a paired remote
// controller (GoPanel tunnel or LAN pairing), not a local desktop caller.
func isRemoteRequest(r *http.Request) bool { return remoteSource(r) != "" }

// serveTunnelRequest is the handler the tunnel manager calls in-process. The
// tunnel package already rewrote Host to loopback and dropped Origin, cookies
// and credentials; this layer applies the route allow-list. The loopback
// gateway token is never attached to tunnel requests, so the token-guarded
// raw OpenCode passthrough stays unreachable even if a route slipped through.
func (g *Gateway) serveTunnelRequest(w http.ResponseWriter, r *http.Request) {
	if denyRemoteAppProtocol(w, r.URL.Path) {
		return
	}
	source := remoteSourceTunnel
	if strings.TrimSpace(r.Header.Get("X-Hoxi-Relay-Auth")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Hoxi-Relay-Token")) != "" ||
		(g.tunnel != nil && g.tunnel.RequiresPairingToken()) {
		if g.pairing == nil || !g.pairing.AuthorizeTokenValue(r.Header.Get("X-Hoxi-Relay-Token")) {
			writeJSONError(w, http.StatusUnauthorized, "invalid pairing token")
			return
		}
		source = remoteSourceRelay
	}
	g.serveRemoteRequest(w, r, source)
}

// droppedRemoteHeader reports whether an incoming header must be stripped on
// remote controller paths (tunnel, LAN pairing, reverse-proxy ingress) before
// reaching the loopback gateway and downstream handlers.
func droppedRemoteHeader(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	switch lower {
	case "origin", "referer", "cookie", "authorization", "x-auth", "x-hoxi-token", "x-hoxi-relay-token", "x-hoxi-relay-auth", "x-hoxi-device-id":
		return true
	}
	return strings.HasPrefix(lower, "sec-") ||
		strings.HasPrefix(lower, "x-forwarded-") ||
		strings.HasPrefix(lower, "x-gopanel-")
}

func sanitizeRemoteRequest(r *http.Request) {
	r.Host = "127.0.0.1"
	for key := range r.Header {
		if droppedRemoteHeader(key) {
			delete(r.Header, key)
		}
	}
	stripGatewayTokenFromRequest(r)
}

// serveRemoteRequest unwraps optional end-to-end encryption, applies the
// paired-controller route allow-list and file confinement, tags the request
// with its transport source for the approval audit, and serves it in-process.
func (g *Gateway) serveRemoteRequest(w http.ResponseWriter, r *http.Request, source string) {
	if denyRemoteAppProtocol(w, r.URL.Path) {
		return
	}
	if !tunnelRequestAllowed(r) {
		writeJSONError(w, http.StatusForbidden, "route is not available for remote controllers")
		return
	}
	wrappedW, finalizeE2EE, ok := g.unwrapRemoteE2EERequest(w, r)
	if !ok {
		return
	}
	defer finalizeE2EE()
	w = wrappedW
	if !tunnelBodyAllowed(r) {
		writeJSONError(w, http.StatusForbidden, "route is not available for remote controllers")
		return
	}
	if !g.tunnelRequestDirectoriesAllowed(r) {
		writeJSONError(w, http.StatusForbidden, "path is outside the workspace")
		return
	}
	r = r.WithContext(context.WithValue(r.Context(), remoteSourceKey{}, source))
	sanitizeRemoteRequest(r)
	if r.URL.Path == "/api/hoxi/file/search" && !g.tunnelSearchRootAllowed(r) {
		writeJSONError(w, http.StatusForbidden, "path is outside the workspace")
		return
	}
	g.normalizeRemoteLegacyCoreRuntime(r)
	bootW, finalizeBoot := g.wrapRemoteBootstrap(w, r)
	defer finalizeBoot()
	g.ServeHTTP(bootW, r)
}

func isRemoteSessionRuntimeRoute(method, path string) bool {
	if method != http.MethodPost {
		return false
	}
	return path == "/api/hoxi/sessions" ||
		tunnelPatternMatch(workPackageSessionsPattern, path) ||
		tunnelPatternMatch("/api/hoxi/sessions/*/runtime", path) ||
		tunnelPatternMatch("/api/hoxi/sessions/*/prompt", path) ||
		tunnelPatternMatch("/api/hoxi/sessions/*/prompt_async", path)
}

// normalizeRemoteLegacyCoreRuntime maps legacy mobile requests that still send
// runtime:"opencode" onto Hoxi's in-process "native" engine whenever this host
// runs without an OpenCode daemon. Standalone OpenCode CLI is not exposed in
// tunnelRoutes, so older mobile builds (<= v0.7.5) continuing a native session
// would otherwise switch it to external `opencode run` and fail with OpenCodeCLIError.
func (g *Gateway) normalizeRemoteLegacyCoreRuntime(r *http.Request) {
	if g == nil || (g.openCode != nil && g.openCode.Available()) {
		return
	}
	if !isRemoteSessionRuntimeRoute(r.Method, r.URL.Path) || r.Body == nil || r.Body == http.NoBody {
		return
	}
	raw, ok := readTunnelRequestBody(r)
	if !ok || len(bytes.TrimSpace(raw)) == 0 {
		return
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return
	}
	rawRT, exists := obj["runtime"]
	if !exists {
		return
	}
	var rt string
	if json.Unmarshal(rawRT, &rt) != nil || strings.TrimSpace(rt) != "opencode" {
		return
	}
	obj["runtime"] = json.RawMessage(`"native"`)
	updated, err := json.Marshal(obj)
	if err != nil {
		return
	}
	r.Body = &bufferedTunnelBody{Reader: bytes.NewReader(updated), raw: updated}
	r.ContentLength = int64(len(updated))
}

func worktreeParentRepo(dir string) string {
	slash := filepath.ToSlash(filepath.Clean(strings.TrimSpace(dir)))
	if idx := strings.Index(slash, "/.hoxi/worktrees/"); idx > 0 {
		return filepath.FromSlash(slash[:idx])
	}
	return ""
}

func remoteSessionPathID(requestPath string) string {
	if sid, ok := sessionPathID(requestPath); ok {
		return sid
	}
	if strings.HasPrefix(requestPath, "/api/hoxi/sessions/") {
		parts := strings.Split(strings.TrimPrefix(requestPath, "/api/hoxi/sessions/"), "/")
		if len(parts) > 0 && parts[0] != "" && parts[0] != "status" {
			return parts[0]
		}
	}
	return ""
}

func (g *Gateway) tunnelRequestDirectoriesAllowed(r *http.Request) bool {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["directory"]) > 1 {
		return false
	}
	sessionID := strings.TrimSpace(q.Get("sessionID"))
	if sessionID == "" {
		sessionID = remoteSessionPathID(r.URL.Path)
	}
	if strings.HasPrefix(r.URL.Path, "/api/hoxi/requests/") {
		reqKind := strings.TrimSpace(q.Get("kind"))
		reqScope := strings.TrimSpace(q.Get("scope"))
		if strings.HasPrefix(reqScope, "dir:") {
			if !g.tunnelFilePathAllowed(strings.TrimPrefix(reqScope, "dir:"), sessionID) {
				return false
			}
		} else if sessionID == "" && reqScope != "" && (reqKind == "prompt" || reqKind == "worktree_commit") {
			sessionID = reqScope
		}
	}
	var dirs []string
	for _, d := range q["directory"] {
		if strings.TrimSpace(d) != "" {
			dirs = append(dirs, strings.TrimSpace(d))
		}
	}
	for _, d := range r.Header.Values(sessionDirectoryHeader) {
		if strings.TrimSpace(d) != "" {
			dirs = append(dirs, strings.TrimSpace(d))
		}
	}
	if r.Method == http.MethodPost && r.Body != nil && r.Body != http.NoBody {
		raw, ok := readTunnelRequestBody(r)
		if !ok {
			return false
		}
		contentType := strings.TrimSpace(r.Header.Get("Content-Type"))
		if strings.HasPrefix(strings.ToLower(contentType), "multipart/") {
			// A multipart body is only legitimate on the one route that parses
			// it. Everywhere else the handler still decodes JSON, so a
			// multipart label must not skip the directory guard.
			if !tunnelMultipartBodyRoute(r.URL.Path) {
				return false
			}
			mpSession, mpDir, ok := multipartDirectoryFields(raw, contentType)
			if !ok {
				return false
			}
			if sessionID == "" && mpSession != "" {
				sessionID = mpSession
			}
			if mpDir != "" {
				dirs = append(dirs, mpDir)
			}
		} else {
			var body struct {
				SessionID string `json:"sessionID"`
				Directory string `json:"directory"`
			}
			if len(bytes.TrimSpace(raw)) > 0 && json.Unmarshal(raw, &body) == nil {
				if sessionID == "" && strings.TrimSpace(body.SessionID) != "" {
					sessionID = strings.TrimSpace(body.SessionID)
				}
				if strings.TrimSpace(body.Directory) != "" {
					dirs = append(dirs, strings.TrimSpace(body.Directory))
				}
			}
		}
	}
	if sessionID != "" && sessionID != "__root__" && g.worktrees != nil {
		binding, known, bindErr := g.worktrees.BindingForSession(sessionID)
		if bindErr != nil {
			return false
		}
		if known && binding.Directory != "" {
			parent := worktreeParentRepo(binding.Directory)
			for _, d := range dirs {
				if !sameDirectory(d, binding.Directory) && (parent == "" || !sameDirectory(d, parent)) {
					return false
				}
			}
		}
	}
	for _, d := range dirs {
		if !g.tunnelFilePathAllowed(d, sessionID) {
			return false
		}
	}
	for _, extraRaw := range q["extraDir"] {
		for _, part := range strings.Split(extraRaw, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" && !g.tunnelFilePathAllowed(trimmed, sessionID) {
				return false
			}
		}
	}
	return true
}

// tunnelAllowedRoots lists the directories a tunnel request may read: the
// gateway root, every registered workspace folder and, when known, the
// session's bound worktree. Request-supplied directories are deliberately not
// trusted here.
func (g *Gateway) tunnelAllowedRoots(sessionID string) []string {
	var roots []string
	if g.rootDir != "" {
		roots = append(roots, g.rootDir)
	}
	if g.workspaces != nil {
		for _, ws := range g.workspaces.List() {
			for _, folder := range ws.Folders {
				if strings.TrimSpace(folder.Path) != "" {
					roots = append(roots, folder.Path)
				}
			}
		}
	}
	if defDir := strings.TrimSpace(hoxipaths.DefaultWorkspaceDir()); defDir != "" {
		roots = append(roots, defDir)
	}
	if sessionID = strings.TrimSpace(sessionID); sessionID != "" && g.worktrees != nil {
		if binding, known, err := g.worktrees.BindingForSession(sessionID); err == nil && known && binding.Directory != "" {
			roots = append(roots, binding.Directory)
		}
	}
	return roots
}

// tunnelFilePathAllowed reports whether target lies inside a workspace folder
// or session worktree. Symlinks are resolved by isPathWithinDir.
func (g *Gateway) tunnelFilePathAllowed(target, sessionID string) bool {
	if strings.TrimSpace(target) == "" {
		return false
	}
	for _, root := range g.tunnelAllowedRoots(sessionID) {
		if isPathWithinDir(root, target) {
			return true
		}
	}
	return false
}

// tunnelSearchRootAllowed mirrors handleFileSearch's base directory choice.
func (g *Gateway) tunnelSearchRootAllowed(r *http.Request) bool {
	q := r.URL.Query()
	sessionID := strings.TrimSpace(q.Get("sessionID"))
	baseDir := g.rootDir
	if dirs := g.candidateBaseDirs(strings.TrimSpace(q.Get("directory")), sessionID); len(dirs) > 0 {
		baseDir = dirs[0]
	}
	if strings.TrimSpace(baseDir) == "" {
		return true // handler returns an empty result without touching disk
	}
	return g.tunnelFilePathAllowed(baseDir, sessionID)
}

// StartRemoteTunnel enables GoPanel pairing with the credential at configPath
// and reconnects if this desktop is already paired. targetPort is the loopback
// bridge port reported to GoPanel for display.
//
// Pure open-source builds do not auto-register against any remote controller
// unless HOXI_DEFAULT_RELAY_URL is explicitly configured; optional host
// extensions may supply a default relay policy for commercial distributions.
func (g *Gateway) StartRemoteTunnel(configPath string, targetPort int) {
	g.tunnel.Configure(tunnel.NewStore(configPath), targetPort)
	if strings.TrimSpace(os.Getenv("HOXI_DISABLE_AUTO_RELAY")) != "1" && !hoxipaths.AuxiliaryNetworkDisabled() {
		relayController := strings.TrimSpace(os.Getenv("HOXI_DEFAULT_RELAY_URL"))
		if relayController == "" && flag.Lookup("test.v") == nil {
			relayController = g.extensionDefaultTunnelRelayURL()
		}
		if relayController != "" {
			g.tunnel.SetDefaultRelayURL(relayController)
		}
		if retired := g.extensionRetiredAutoRelayURLs(); len(retired) > 0 {
			g.tunnel.SetRetiredAutoRelayURLs(retired)
		}
	}
	if g.status != nil {
		// Pending approvals and agent questions become phone pushes via GoPanel.
		// The notice holds ids only, never command text (see statusbar.ApprovalNotice).
		g.status.SetApprovalListener(func(n statusbar.ApprovalNotice) {
			_ = g.tunnel.Notify(n)
		})
	}
	g.tunnel.Start()
}

func (g *Gateway) StopRemoteTunnel() { g.tunnel.Stop() }

// SetSummaryNotifier delivers the end-of-turn count line. The body holds
// counts only, never a command, path or session title.
func (g *Gateway) SetSummaryNotifier(fn func(sessionID, body string)) {
	if g != nil && g.runner != nil {
		g.runner.SetSummaryNotifier(fn)
	}
}
