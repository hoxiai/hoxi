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

	syncMu         sync.Mutex              // order document notifications on the wire
	openDocs       map[string]openDocState // guarded by diagMu
	nextDocVersion int

	diagMu           sync.Mutex
	diagsByURI       map[string][]Diagnostic
	diagChanged      chan struct{}
	supportsPullDiag bool

	closed   chan struct{}
	closeErr error
	closeMu  sync.Mutex
	closing  bool

	lastUsed atomic.Int64
	started  time.Time
}

func startLSPClient(ctx context.Context, spec serverSpec, binPath string, args []string, projectRoot, worktreeRoot string) (*lspClient, error) {
	cmd := subproc.Command(binPath, args...)
	subproc.SetProcessGroup(cmd)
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
		diagChanged: make(chan struct{}),
		closed:      make(chan struct{}),
		started:     time.Now(),
	}
	c.touch()

	go c.readLoop(stdout)

	initCtx, cancel := context.WithTimeout(ctx, lspInitTimeout)
	defer cancel()
	initOpts := resolveServerInitOptions(spec, binPath, projectRoot, worktreeRoot)
	if err := c.initialize(initCtx, initOpts); err != nil {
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
	c.diagMu.Lock()
	defer c.diagMu.Unlock()
	return len(c.openDocs)
}

func (c *lspClient) initialize(ctx context.Context, initOpts map[string]any) error {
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
					"versionSupport":     true,
				},
				"diagnostic": map[string]any{
					"relatedDocumentSupport": true,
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
	if len(initOpts) > 0 {
		params["initializationOptions"] = initOpts
	}
	rawInit, err := c.call(ctx, "initialize", params)
	if err != nil {
		return err
	}
	var initResp struct {
		Capabilities struct {
			DiagnosticProvider json.RawMessage `json:"diagnosticProvider"`
		} `json:"capabilities"`
	}
	if json.Unmarshal(rawInit, &initResp) == nil {
		dp := strings.TrimSpace(string(initResp.Capabilities.DiagnosticProvider))
		if dp != "" && dp != "null" && dp != "false" {
			c.supportsPullDiag = true
		}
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
		// Close stdin (without taking writeMu, so a blocked writeMessage on a
		// full pipe is unblocked rather than deadlocking cleanup) and terminate
		// the server process group if readLoop exits (e.g. framing error or
		// oversized payload) before calling cmd.Wait, otherwise Wait() can hang
		// forever on a still-running language server.
		if c.stdin != nil {
			_ = c.stdin.Close()
		}
		if c.cmd != nil {
			waitDone := make(chan struct{})
			go func() {
				_ = c.cmd.Wait()
				close(waitDone)
			}()
			select {
			case <-waitDone:
			case <-time.After(300 * time.Millisecond):
				_ = subproc.KillProcessGroup(c.cmd)
				select {
				case <-waitDone:
				case <-time.After(500 * time.Millisecond):
				}
			}
		}
		c.pendingMu.Lock()
		for id, ch := range c.pending {
			delete(c.pending, id)
			close(ch)
		}
		c.pendingMu.Unlock()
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
				Items []struct {
					Section string `json:"section"`
				} `json:"items"`
			}
			_ = json.Unmarshal(env.Params, &req)
			arr := make([]any, len(req.Items))
			for i, item := range req.Items {
				sec := strings.ToLower(strings.TrimSpace(item.Section))
				if c.serverID == "pyright" && (sec == "basedpyright.analysis" || sec == "python.analysis") {
					arr[i] = map[string]any{"typeCheckingMode": "standard"}
				}
			}
			result = arr
		}
		// Reply asynchronously so readLoop never blocks on writeMu while a
		// concurrent caller is writing a large didOpen/didChange to stdin
		// (breaking the bidirectional stdio pipe deadlock).
		reply := map[string]any{
			"jsonrpc": "2.0",
			"id":      env.ID,
			"result":  result,
		}
		go func() { _ = c.writeMessage(reply) }()
		return
	}

	// Server notification (method without id).
	if env.Method != "" {
		if env.Method == "textDocument/publishDiagnostics" {
			var note struct {
				URI         string       `json:"uri"`
				Diagnostics []Diagnostic `json:"diagnostics"`
				Version     *int         `json:"version"`
			}
			if json.Unmarshal(env.Params, &note) == nil && note.URI != "" && note.Diagnostics != nil {
				c.recordDiagnostics(note.URI, note.Diagnostics, note.Version)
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

func (c *lspClient) signalDiagnosticsLocked() {
	close(c.diagChanged)
	c.diagChanged = make(chan struct{})
}

func (c *lspClient) recordDiagnostics(uri string, diags []Diagnostic, version *int) {
	uri = normalizeDiagURI(uri)
	c.diagMu.Lock()
	defer c.diagMu.Unlock()
	doc, open := c.openDocs[uri]
	// Unversioned workspace reports may describe closed files. Only accept
	// an exact revision for an open document, including explicit clean reports.
	if open && (version == nil || doc.Version != *version) || !open && version != nil {
		return
	}
	// A present empty slice is an explicit clean report. A missing key is pending.
	if !open && len(diags) == 0 {
		delete(c.diagsByURI, uri)
	} else {
		c.diagsByURI[uri] = diags
	}
	c.signalDiagnosticsLocked()
}

func normalizeDiagURI(rawURI string) string {
	if p := URIToPath(rawURI); p != "" {
		return PathToURI(p)
	}
	return rawURI
}

// syncFile returns the exact revision sent to the server.
func (c *lspClient) syncFile(filePath, languageID string) (string, int, bool, error) {
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return "", 0, false, err
	}
	if len(raw) > maxLSPDocBytes {
		return "", 0, false, fmt.Errorf("file exceeds LSP size cap")
	}
	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:])
	uri := PathToURI(filePath)
	text := string(raw)

	c.diagMu.Lock()
	prev, exists := c.openDocs[uri]
	if exists && prev.Hash == hash {
		c.diagMu.Unlock()
		return uri, prev.Version, false, nil
	}
	c.nextDocVersion++
	nextVer := c.nextDocVersion
	delete(c.diagsByURI, uri)
	c.signalDiagnosticsLocked()
	c.openDocs[uri] = openDocState{
		URI:        uri,
		LanguageID: languageID,
		Version:    nextVer,
		Hash:       hash,
	}
	c.diagMu.Unlock()

	if !exists {
		if err := c.notify("textDocument/didOpen", map[string]any{
			"textDocument": map[string]any{
				"uri":        uri,
				"languageId": languageID,
				"version":    nextVer,
				"text":       text,
			},
		}); err != nil {
			c.diagMu.Lock()
			delete(c.openDocs, uri)
			c.diagMu.Unlock()
			return uri, nextVer, true, err
		}
		return uri, nextVer, true, nil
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
		c.diagMu.Lock()
		c.openDocs[uri] = prev
		c.diagMu.Unlock()
		return uri, nextVer, false, err
	}
	_ = c.notify("textDocument/didSave", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"text":         text,
	})
	return uri, nextVer, false, nil
}

func (c *lspClient) closeFile(filePath string) {
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	uri := PathToURI(filePath)
	c.diagMu.Lock()
	_, exists := c.openDocs[uri]
	delete(c.openDocs, uri)
	delete(c.diagsByURI, uri)
	c.signalDiagnosticsLocked()
	c.diagMu.Unlock()
	if exists && c.isAlive() {
		_ = c.notify("textDocument/didClose", map[string]any{
			"textDocument": map[string]any{"uri": uri},
		})
	}
}

func (c *lspClient) diagnoseFile(ctx context.Context, worktreeRoot, filePath, languageID string) (map[string][]Diagnostic, error) {
	uri, version, firstOpen, err := c.syncFile(filePath, languageID)
	if err != nil {
		return nil, err
	}
	if c.supportsPullDiag {
		// A failed pull can still be served by a versioned push.
		_ = c.pullDocumentDiagnostics(ctx, uri, version)
	}
	wait := 2500 * time.Millisecond
	if firstOpen && time.Since(c.started) < 15*time.Second {
		wait = 5 * time.Second
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var waitedForPush bool
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c.diagMu.Lock()
		if c.openDocs[uri].Version != version {
			c.diagMu.Unlock()
			return nil, errors.New("document changed during diagnostics")
		}
		if _, ready := c.diagsByURI[uri]; ready {
			if waitedForPush {
				// Allow follow-up diagnostics for other files in the same batch.
				waitedForPush = false
				c.diagMu.Unlock()
				select {
				case <-time.After(120 * time.Millisecond):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				continue
			}
			byPath := c.snapshotWorkspaceDiagnosticsLocked(worktreeRoot)
			c.diagMu.Unlock()
			return byPath, nil
		}
		changed := c.diagChanged
		c.diagMu.Unlock()
		select {
		case <-changed:
			waitedForPush = true
		case <-timer.C:
			return nil, errors.New("no current document diagnostics")
		case <-c.closed:
			return nil, errors.New("lsp server exited during diagnostics")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (c *lspClient) snapshotWorkspaceDiagnosticsLocked(worktreeRoot string) map[string][]Diagnostic {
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
	return out
}

func (c *lspClient) pullDocumentDiagnostics(ctx context.Context, uri string, version int) error {
	qCtx, cancel := context.WithTimeout(ctx, lspQueryTimeout)
	defer cancel()
	raw, err := c.call(qCtx, "textDocument/diagnostic", map[string]any{
		"textDocument": map[string]any{"uri": uri},
	})
	if err != nil {
		return err
	}
	var report struct {
		Kind             string       `json:"kind"`
		Items            []Diagnostic `json:"items"`
		RelatedDocuments map[string]struct {
			Kind  string       `json:"kind"`
			Items []Diagnostic `json:"items"`
		} `json:"relatedDocuments"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		return err
	}
	if report.Kind != "full" || report.Items == nil {
		return errors.New("missing full document diagnostic report")
	}
	c.recordDiagnostics(uri, report.Items, &version)
	for relURI, sub := range report.RelatedDocuments {
		if sub.Kind == "full" && sub.Items != nil {
			c.recordDiagnostics(relURI, sub.Items, nil)
		}
	}
	return nil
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
		sdDone := make(chan struct{})
		go func() {
			defer close(sdDone)
			_, _ = c.call(sdCtx, "shutdown", nil)
			_ = c.notify("exit", nil)
		}()
		select {
		case <-sdDone:
		case <-sdCtx.Done():
		}
		cancel()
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
		_ = subproc.KillProcessGroup(c.cmd)
	}
	select {
	case <-c.closed:
	case <-time.After(500 * time.Millisecond):
	}
}
