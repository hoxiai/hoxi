package lsp

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hoxiai/hoxi/internal/subproc"
)

const (
	maxLSPMessageBytes = 16 << 20
	maxLSPDocBytes     = 4 << 20
	lspInitTimeout     = 10 * time.Second
	lspQueryTimeout    = 5 * time.Second
	lspShutdownTimeout = 1200 * time.Millisecond
)

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("LSP error %d: %s", e.Code, e.Message)
}

type openDocState struct {
	URI        string
	LanguageID string
	Version    int
	Hash       string
}

type diagWaiter struct {
	uri string
	ch  chan struct{}
}

type lspClient struct {
	serverID    string
	binaryPath  string
	projectRoot string
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	writeMu     sync.Mutex

	nextID    atomic.Int64
	pendingMu sync.Mutex
	pending   map[int64]chan rpcEnvelope

	docMu    sync.Mutex
	openDocs map[string]openDocState

	diagMu     sync.Mutex
	diagsByURI map[string][]Diagnostic
	diagGen    map[string]uint64
	waiters    map[*diagWaiter]struct{}

	closed   chan struct{}
	closeErr error
	closeMu  sync.Mutex
	closing  bool

	lastUsed atomic.Int64
	started  time.Time
}

func startLSPClient(ctx context.Context, spec serverSpec, binPath string, args []string, projectRoot string) (*lspClient, error) {
	cmd := subproc.Command(binPath, args...)
	cmd.Dir = projectRoot
	cmd.Env = sanitizedLSPEnv()
	cmd.Stderr = io.Discard

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("lsp stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("lsp stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start %s: %w", spec.ID, err)
	}

	c := &lspClient{
		serverID:    spec.ID,
		binaryPath:  binPath,
		projectRoot: projectRoot,
		cmd:         cmd,
		stdin:       stdin,
		pending:     make(map[int64]chan rpcEnvelope),
		openDocs:    make(map[string]openDocState),
		diagsByURI:  make(map[string][]Diagnostic),
		diagGen:     make(map[string]uint64),
		waiters:     make(map[*diagWaiter]struct{}),
		closed:      make(chan struct{}),
		started:     time.Now(),
	}
	c.touch()

	go c.readLoop(stdout)

	initCtx, cancel := context.WithTimeout(ctx, lspInitTimeout)
	defer cancel()
	if err := c.initialize(initCtx, spec); err != nil {
		c.Close()
		return nil, fmt.Errorf("initialize %s: %w", spec.ID, err)
	}
	return c, nil
}

func sanitizedLSPEnv() []string {
	env := os.Environ()
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		upper := strings.ToUpper(kv)
		if strings.HasPrefix(upper, "GIT_ASKPASS=") || strings.HasPrefix(upper, "SSH_ASKPASS=") {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")
	return out
}

func (c *lspClient) touch() {
	c.lastUsed.Store(time.Now().UnixNano())
}

func (c *lspClient) lastUsedTime() time.Time {
	return time.Unix(0, c.lastUsed.Load())
}

func (c *lspClient) isAlive() bool {
	select {
	case <-c.closed:
		return false
	default:
		return true
	}
}

func (c *lspClient) openDocCount() int {
	c.docMu.Lock()
	defer c.docMu.Unlock()
	return len(c.openDocs)
}

func (c *lspClient) initialize(ctx context.Context, spec serverSpec) error {
	rootURI := PathToURI(c.projectRoot)
	params := map[string]any{
		"processId": os.Getpid(),
		"clientInfo": map[string]any{
			"name":    "Hoxi",
			"version": "1.0",
		},
		"rootUri": rootURI,
		"workspaceFolders": []map[string]any{
			{"uri": rootURI, "name": filepath.Base(c.projectRoot)},
		},
		"capabilities": map[string]any{
			"textDocument": map[string]any{
				"synchronization": map[string]any{
					"didSave": true,
				},
				"publishDiagnostics": map[string]any{
					"relatedInformation": true,
				},
				"definition":     map[string]any{"linkSupport": true},
				"implementation": map[string]any{"linkSupport": true},
				"references":     map[string]any{},
				"hover": map[string]any{
					"contentFormat": []string{"markdown", "plaintext"},
				},
			},
			"workspace": map[string]any{
				"workspaceFolders": true,
				"configuration":    true,
			},
		},
	}
	if len(spec.InitOptions) > 0 {
		params["initializationOptions"] = spec.InitOptions
	}
	if _, err := c.call(ctx, "initialize", params); err != nil {
		return err
	}
	return c.notify("initialized", map[string]any{})
}

func (c *lspClient) writeMessage(payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := io.WriteString(c.stdin, header); err != nil {
		return err
	}
	_, err = c.stdin.Write(body)
	return err
}

func (c *lspClient) notify(method string, params any) error {
	c.touch()
	return c.writeMessage(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (c *lspClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.touch()
	if !c.isAlive() {
		return nil, errors.New("lsp server closed")
	}
	id := c.nextID.Add(1)
	ch := make(chan rpcEnvelope, 1)
	c.pendingMu.Lock()
	c.pending[id] = ch
	c.pendingMu.Unlock()

	cleanup := func() {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
	}

	if err := c.writeMessage(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}); err != nil {
		cleanup()
		return nil, err
	}

	select {
	case resp := <-ch:
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	case <-c.closed:
		cleanup()
		return nil, errors.New("lsp server exited")
	case <-ctx.Done():
		cleanup()
		return nil, ctx.Err()
	}
}

func (c *lspClient) readLoop(stdout io.ReadCloser) {
	defer func() {
		_ = stdout.Close()
		if c.cmd != nil {
			_ = c.cmd.Wait()
		}
		c.pendingMu.Lock()
		for id, ch := range c.pending {
			delete(c.pending, id)
			close(ch)
		}
		c.pendingMu.Unlock()
		c.diagMu.Lock()
		for w := range c.waiters {
			delete(c.waiters, w)
			close(w.ch)
		}
		c.diagMu.Unlock()
		close(c.closed)
	}()

	r := bufio.NewReaderSize(stdout, 64*1024)
	for {
		contentLen := -1
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				c.closeMu.Lock()
				c.closeErr = err
				c.closeMu.Unlock()
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				break
			}
			if strings.HasPrefix(strings.ToLower(line), "content-length:") {
				val := strings.TrimSpace(line[len("content-length:"):])
				if n, pErr := strconv.Atoi(val); pErr == nil && n >= 0 {
					contentLen = n
				}
			}
		}
		if contentLen <= 0 || contentLen > maxLSPMessageBytes {
			return
		}
		buf := make([]byte, contentLen)
		if _, err := io.ReadFull(r, buf); err != nil {
			return
		}
		var env rpcEnvelope
		if err := json.Unmarshal(buf, &env); err != nil {
			continue
		}
		c.handleIncoming(env)
	}
}

func (c *lspClient) handleIncoming(env rpcEnvelope) {
	// Server-initiated request (has both method and id): respond immediately so
	// language servers never stall waiting for client capability/config acks.
	if env.Method != "" && len(env.ID) > 0 && string(env.ID) != "null" {
		var result any = nil
		if env.Method == "workspace/configuration" {
			var req struct {
				Items []any `json:"items"`
			}
			_ = json.Unmarshal(env.Params, &req)
			arr := make([]any, len(req.Items))
			result = arr
		}
		_ = c.writeMessage(map[string]any{
			"jsonrpc": "2.0",
			"id":      env.ID,
			"result":  result,
		})
		return
	}

	// Server notification (method without id).
	if env.Method != "" {
		if env.Method == "textDocument/publishDiagnostics" {
			var note struct {
				URI         string       `json:"uri"`
				Diagnostics []Diagnostic `json:"diagnostics"`
			}
			if json.Unmarshal(env.Params, &note) == nil && note.URI != "" {
				c.recordDiagnostics(note.URI, note.Diagnostics)
			}
		}
		return
	}

	// Response to a client request.
	if len(env.ID) > 0 {
		var id int64
		if json.Unmarshal(env.ID, &id) == nil {
			c.pendingMu.Lock()
			ch, ok := c.pending[id]
			if ok {
				delete(c.pending, id)
			}
			c.pendingMu.Unlock()
			if ok {
				ch <- env
			}
		}
	}
}

func (c *lspClient) recordDiagnostics(uri string, diags []Diagnostic) {
	normURI := normalizeDiagURI(uri)
	c.diagMu.Lock()
	if len(diags) == 0 {
		delete(c.diagsByURI, normURI)
	} else {
		copied := make([]Diagnostic, len(diags))
		copy(copied, diags)
		c.diagsByURI[normURI] = copied
	}
	c.diagGen[normURI]++
	for w := range c.waiters {
		if w.uri == "" || w.uri == normURI {
			select {
			case w.ch <- struct{}{}:
			default:
			}
		}
	}
	c.diagMu.Unlock()
}

func normalizeDiagURI(rawURI string) string {
	if p := URIToPath(rawURI); p != "" {
		return PathToURI(p)
	}
	return rawURI
}

// syncFile opens or updates filePath in the language server. Returns
// (uri, firstOpen, changed, err).
func (c *lspClient) syncFile(filePath, languageID string) (string, bool, bool, error) {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return "", false, false, err
	}
	if len(raw) > maxLSPDocBytes {
		return "", false, false, fmt.Errorf("file exceeds LSP size cap")
	}
	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:])
	uri := PathToURI(filePath)
	text := string(raw)

	c.docMu.Lock()
	prev, exists := c.openDocs[uri]
	if exists && prev.Hash == hash {
		c.docMu.Unlock()
		return uri, false, false, nil
	}
	nextVer := 1
	if exists {
		nextVer = prev.Version + 1
	}
	c.openDocs[uri] = openDocState{
		URI:        uri,
		LanguageID: languageID,
		Version:    nextVer,
		Hash:       hash,
	}
	c.docMu.Unlock()

	if !exists {
		if err := c.notify("textDocument/didOpen", map[string]any{
			"textDocument": map[string]any{
				"uri":        uri,
				"languageId": languageID,
				"version":    nextVer,
				"text":       text,
			},
		}); err != nil {
			c.docMu.Lock()
			delete(c.openDocs, uri)
			c.docMu.Unlock()
			return uri, true, true, err
		}
		return uri, true, true, nil
	}

	if err := c.notify("textDocument/didChange", map[string]any{
		"textDocument": map[string]any{
			"uri":     uri,
			"version": nextVer,
		},
		"contentChanges": []map[string]any{
			{"text": text},
		},
	}); err != nil {
		c.docMu.Lock()
		c.openDocs[uri] = prev
		c.docMu.Unlock()
		return uri, false, true, err
	}
	_ = c.notify("textDocument/didSave", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"text":         text,
	})
	return uri, false, true, nil
}

func (c *lspClient) closeFile(filePath string) {
	uri := PathToURI(filePath)
	c.docMu.Lock()
	_, exists := c.openDocs[uri]
	delete(c.openDocs, uri)
	c.docMu.Unlock()
	c.diagMu.Lock()
	delete(c.diagsByURI, uri)
	c.diagMu.Unlock()
	if exists && c.isAlive() {
		_ = c.notify("textDocument/didClose", map[string]any{
			"textDocument": map[string]any{"uri": uri},
		})
	}
}

func (c *lspClient) diagnoseFile(ctx context.Context, worktreeRoot, filePath, languageID string) (map[string][]Diagnostic, error) {
	uri := PathToURI(filePath)
	w := &diagWaiter{uri: uri, ch: make(chan struct{}, 1)}

	c.diagMu.Lock()
	prevGen := c.diagGen[uri]
	hadPriorDiags := len(c.diagsByURI[uri]) > 0
	c.waiters[w] = struct{}{}
	c.diagMu.Unlock()
	defer func() {
		c.diagMu.Lock()
		delete(c.waiters, w)
		c.diagMu.Unlock()
	}()

	_, firstOpen, changed, err := c.syncFile(filePath, languageID)
	if err != nil {
		return nil, err
	}

	// Wait for fresh publishDiagnostics whenever the file was newly opened or edited.
	if firstOpen || changed || prevGen == 0 {
		waitDur := 2500 * time.Millisecond
		if firstOpen && time.Since(c.started) < 15*time.Second {
			waitDur = 5000 * time.Millisecond
		} else if !firstOpen && prevGen > 0 && !hadPriorDiags {
			// Warm server on a previously clean file: some servers skip re-publishing
			// an unchanged empty diagnostics slice, so use a shorter settle cap.
			waitDur = 1200 * time.Millisecond
		}
		timer := time.NewTimer(waitDur)
		defer timer.Stop()
		select {
		case <-w.ch:
			// Brief settle window so cross-file diagnostics published right after
			// the primary file arrive in the same snapshot.
			settle := time.NewTimer(120 * time.Millisecond)
			select {
			case <-settle.C:
			case <-ctx.Done():
				settle.Stop()
			}
		case <-timer.C:
		case <-c.closed:
			return nil, errors.New("lsp server exited during diagnostics")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	c.diagMu.Lock()
	defer c.diagMu.Unlock()
	out := make(map[string][]Diagnostic, len(c.diagsByURI))
	for dURI, list := range c.diagsByURI {
		p := URIToPath(dURI)
		if p == "" || !pathWithin(worktreeRoot, p) {
			continue
		}
		copied := make([]Diagnostic, len(list))
		copy(copied, list)
		out[p] = copied
	}
	return out, nil
}

func (c *lspClient) queryLocations(ctx context.Context, method, worktreeRoot, filePath, languageID string, pos Position, includeDecl bool) ([]Location, error) {
	uri, _, _, err := c.syncFile(filePath, languageID)
	if err != nil {
		return nil, err
	}
	params := map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     pos,
	}
	if method == "textDocument/references" {
		params["context"] = map[string]any{"includeDeclaration": includeDecl}
	}
	qCtx, cancel := context.WithTimeout(ctx, lspQueryTimeout)
	defer cancel()
	raw, err := c.call(qCtx, method, params)
	if err != nil {
		return nil, err
	}
	return parseLocations(raw, worktreeRoot, c.serverID), nil
}

func (c *lspClient) queryHover(ctx context.Context, filePath, languageID string, pos Position) (string, error) {
	uri, _, _, err := c.syncFile(filePath, languageID)
	if err != nil {
		return "", err
	}
	qCtx, cancel := context.WithTimeout(ctx, lspQueryTimeout)
	defer cancel()
	raw, err := c.call(qCtx, "textDocument/hover", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     pos,
	})
	if err != nil {
		return "", err
	}
	return parseHoverText(raw), nil
}

func parseLocations(raw json.RawMessage, worktreeRoot, serverID string) []Location {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	type rawLoc struct {
		URI            string `json:"uri"`
		Range          Range  `json:"range"`
		TargetURI      string `json:"targetUri"`
		TargetRange    Range  `json:"targetRange"`
		TargetSelRange Range  `json:"targetSelectionRange"`
	}
	var items []rawLoc
	if strings.HasPrefix(trimmed, "[") {
		_ = json.Unmarshal(raw, &items)
	} else {
		var single rawLoc
		if json.Unmarshal(raw, &single) == nil {
			items = []rawLoc{single}
		}
	}
	out := make([]Location, 0, len(items))
	seen := make(map[string]bool)
	for _, it := range items {
		uri := it.URI
		rng := it.Range
		if uri == "" && it.TargetURI != "" {
			uri = it.TargetURI
			rng = it.TargetSelRange
			if rng.Start.Line == 0 && rng.End.Line == 0 && it.TargetRange.End.Line > 0 {
				rng = it.TargetRange
			}
		}
		p := URIToPath(uri)
		if p == "" || isSensitivePath(p) {
			continue
		}
		key := fmt.Sprintf("%s:%d:%d", p, rng.Start.Line, rng.Start.Character)
		if seen[key] {
			continue
		}
		seen[key] = true
		rel := p
		if worktreeRoot != "" && pathWithin(worktreeRoot, p) {
			if r, err := filepath.Rel(worktreeRoot, p); err == nil && !strings.HasPrefix(r, "..") {
				rel = filepath.ToSlash(r)
			}
		}
		out = append(out, Location{
			URI:      uri,
			Path:     p,
			RelPath:  rel,
			Range:    rng,
			Preview:  readLinePreview(p, rng.Start.Line),
			ServerID: serverID,
		})
	}
	return out
}

func parseHoverText(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var hover struct {
		Contents json.RawMessage `json:"contents"`
	}
	if json.Unmarshal(raw, &hover) != nil || len(hover.Contents) == 0 {
		return ""
	}
	c := strings.TrimSpace(string(hover.Contents))
	var asStr string
	if json.Unmarshal(hover.Contents, &asStr) == nil {
		return strings.TrimSpace(asStr)
	}
	var markup struct {
		Kind  string `json:"kind"`
		Value string `json:"value"`
	}
	if json.Unmarshal(hover.Contents, &markup) == nil && strings.TrimSpace(markup.Value) != "" {
		return strings.TrimSpace(markup.Value)
	}
	var arr []json.RawMessage
	if json.Unmarshal(hover.Contents, &arr) == nil {
		var parts []string
		for _, item := range arr {
			var s string
			if json.Unmarshal(item, &s) == nil && strings.TrimSpace(s) != "" {
				parts = append(parts, strings.TrimSpace(s))
				continue
			}
			var obj struct {
				Language string `json:"language"`
				Value    string `json:"value"`
			}
			if json.Unmarshal(item, &obj) == nil && strings.TrimSpace(obj.Value) != "" {
				parts = append(parts, strings.TrimSpace(obj.Value))
			}
		}
		return strings.Join(parts, "\n\n")
	}
	_ = c
	return ""
}

func (c *lspClient) Close() {
	if c == nil {
		return
	}
	c.closeMu.Lock()
	if c.closing {
		c.closeMu.Unlock()
		return
	}
	c.closing = true
	c.closeMu.Unlock()

	if c.isAlive() {
		sdCtx, cancel := context.WithTimeout(context.Background(), lspShutdownTimeout)
		_, _ = c.call(sdCtx, "shutdown", nil)
		cancel()
		_ = c.notify("exit", nil)
	}
	if c.stdin != nil {
		_ = c.stdin.Close()
	}
	select {
	case <-c.closed:
		return
	case <-time.After(500 * time.Millisecond):
	}
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	select {
	case <-c.closed:
	case <-time.After(500 * time.Millisecond):
	}
}
