package lsp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	defaultMaxActiveServers = 4
	defaultServerIdleTTL    = 10 * time.Minute
	serverFailureCooldown   = 45 * time.Second
)

type serverKey struct {
	sessionScope string
	serverID     string
	projectRoot  string
}

type startFlight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	aborted bool
	client  *lspClient
	err     error
}

// Manager coordinates bounded, lazy-started persistent LSP servers across
// workspaces with idle reaping, crash backoff, and strict session/worktree confinement.
type Manager struct {
	mu           sync.Mutex
	clients      map[serverKey]*lspClient
	inflight     map[serverKey]*startFlight
	failedUntil  map[serverKey]time.Time
	maxServers   int
	idleTTL      time.Duration
	specs        []serverSpec
	confiner     ProcessConfiner
	rootCtx      context.Context
	rootCancel   context.CancelFunc
	stopReaperCh chan struct{}
	closed       bool
}

// NewManager creates a Manager with default built-in language server specs and
// starts the periodic idle server reaper.
func NewManager(opts ...ManagerOption) *Manager {
	rootCtx, rootCancel := context.WithCancel(context.Background())
	m := &Manager{
		clients:      make(map[serverKey]*lspClient),
		inflight:     make(map[serverKey]*startFlight),
		failedUntil:  make(map[serverKey]time.Time),
		maxServers:   defaultMaxActiveServers,
		idleTTL:      defaultServerIdleTTL,
		specs:        append([]serverSpec(nil), builtinServerSpecs...),
		rootCtx:      rootCtx,
		rootCancel:   rootCancel,
		stopReaperCh: make(chan struct{}),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	go m.reapLoop()
	return m
}

func (m *Manager) reapLoop() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopReaperCh:
			return
		case <-ticker.C:
			m.reapIdle()
		}
	}
}

func (m *Manager) reapIdle() {
	now := time.Now()
	var toClose []*lspClient
	m.mu.Lock()
	for k, c := range m.clients {
		if !c.isAlive() || now.Sub(c.lastUsedTime()) > m.idleTTL {
			delete(m.clients, k)
			toClose = append(toClose, c)
		}
	}
	m.mu.Unlock()
	for _, c := range toClose {
		c.Close()
	}
}

func waitAbortedFlights(flights []*startFlight) {
	for _, f := range flights {
		if f != nil && f.cancel != nil {
			f.cancel()
		}
	}
	if len(flights) == 0 {
		return
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for _, f := range flights {
		if f == nil || f.done == nil {
			continue
		}
		select {
		case <-f.done:
		case <-timer.C:
			return
		}
	}
}

func isSubWorktreeOutsideRoot(cleanDir, projectRoot string) bool {
	rel, ok := relWithin(cleanDir, projectRoot)
	if !ok {
		return false
	}
	lower := strings.ToLower(rel)
	return lower == ".hoxi/worktrees" || strings.HasPrefix(lower, ".hoxi/worktrees/")
}

// Close shuts down all running LSP servers and stops the idle reaper.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	if m.rootCancel != nil {
		m.rootCancel()
	}
	close(m.stopReaperCh)
	toClose := make([]*lspClient, 0, len(m.clients))
	for k, c := range m.clients {
		delete(m.clients, k)
		toClose = append(toClose, c)
	}
	flights := make([]*startFlight, 0, len(m.inflight))
	for k, f := range m.inflight {
		f.aborted = true
		flights = append(flights, f)
		delete(m.inflight, k)
	}
	m.mu.Unlock()
	waitAbortedFlights(flights)
	for _, c := range toClose {
		c.Close()
	}
}

// ForgetWorkspace shuts down any LSP servers rooted under worktreeDir.
func (m *Manager) ForgetWorkspace(worktreeDir string) {
	if m == nil || strings.TrimSpace(worktreeDir) == "" {
		return
	}
	var toClose []*lspClient
	var flights []*startFlight
	m.mu.Lock()
	for k, c := range m.clients {
		if pathWithin(worktreeDir, k.projectRoot) {
			delete(m.clients, k)
			toClose = append(toClose, c)
		}
	}
	for k, f := range m.inflight {
		if pathWithin(worktreeDir, k.projectRoot) {
			f.aborted = true
			flights = append(flights, f)
			delete(m.inflight, k)
		}
	}
	for k := range m.failedUntil {
		if pathWithin(worktreeDir, k.projectRoot) {
			delete(m.failedUntil, k)
		}
	}
	m.mu.Unlock()
	waitAbortedFlights(flights)
	for _, c := range toClose {
		c.Close()
	}
}

// ForgetSession shuts down every LSP server scoped to sessionID (whether in
// local mode or inside an isolated worktree <project>/.hoxi/worktrees/<sessionID>).
func (m *Manager) ForgetSession(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if m == nil || sid == "" {
		return
	}
	marker := "/.hoxi/worktrees/" + sid
	matches := func(k serverKey) bool {
		if k.sessionScope == sid {
			return true
		}
		slash := filepath.ToSlash(k.projectRoot)
		return strings.HasSuffix(slash, marker) || strings.Contains(slash, marker+"/")
	}
	var toClose []*lspClient
	var flights []*startFlight
	m.mu.Lock()
	for k, c := range m.clients {
		if matches(k) {
			delete(m.clients, k)
			toClose = append(toClose, c)
		}
	}
	for k, f := range m.inflight {
		if matches(k) {
			f.aborted = true
			flights = append(flights, f)
			delete(m.inflight, k)
		}
	}
	for k := range m.failedUntil {
		if matches(k) {
			delete(m.failedUntil, k)
		}
	}
	m.mu.Unlock()
	waitAbortedFlights(flights)
	for _, c := range toClose {
		c.Close()
	}
}

// ForgetSessionWorktree shuts down any LSP server owned by sessionID.
func (m *Manager) ForgetSessionWorktree(sessionID string) {
	m.ForgetSession(sessionID)
}

// Status reports language server readiness and active process status for worktreeDir.
func (m *Manager) Status(worktreeDir string) []ServerStatus {
	cleanDir := filepath.Clean(strings.TrimSpace(worktreeDir))
	if cleanDir == "" || cleanDir == "." {
		return []ServerStatus{}
	}

	m.mu.Lock()
	activeByKey := make(map[serverKey]*lspClient, len(m.clients))
	for k, c := range m.clients {
		if c.isAlive() {
			activeByKey[k] = c
		}
	}
	specs := append([]serverSpec(nil), m.specs...)
	m.mu.Unlock()

	fallbackCLIs := map[string]string{
		"gopls":         "go",
		"typescript":    "tsc",
		"pyright":       "ruff",
		"rust-analyzer": "cargo",
		"dart":          "dart",
		"intelephense":  "php",
	}

	out := make([]ServerStatus, 0, len(specs))
	for _, spec := range specs {
		projRoot, ok := detectProjectMarkerForWorkspace(cleanDir, spec.Markers)
		if !ok {
			continue
		}
		var activeClient *lspClient
		for k, c := range activeByKey {
			if k.serverID == spec.ID && pathWithin(cleanDir, k.projectRoot) && !isSubWorktreeOutsideRoot(cleanDir, k.projectRoot) {
				activeClient = c
				projRoot = k.projectRoot
				break
			}
		}
		if activeClient != nil {
			binName := filepath.Base(activeClient.binaryPath)
			out = append(out, ServerStatus{
				ID:      spec.ID,
				Name:    spec.DisplayName + " (" + binName + " LSP)",
				Root:    projRoot,
				Status:  "connected",
				Active:  true,
				Mode:    "lsp",
				Binary:  binName,
				OpenDoc: activeClient.openDocCount(),
			})
			continue
		}
		if binPath, _, found := resolveServerCommand(spec, projRoot, cleanDir); found {
			binName := filepath.Base(binPath)
			out = append(out, ServerStatus{
				ID:     spec.ID,
				Name:   spec.DisplayName + " (" + binName + " LSP)",
				Root:   projRoot,
				Status: "connected",
				Active: false,
				Mode:   "lsp",
				Binary: binName,
			})
			continue
		}
		if fb, hasFB := fallbackCLIs[spec.ID]; hasFB {
			if found, err := exec.LookPath(fb); err == nil && found != "" {
				binName := filepath.Base(found)
				out = append(out, ServerStatus{
					ID:     spec.ID,
					Name:   spec.DisplayName + " (" + binName + ")",
					Root:   projRoot,
					Status: "connected",
					Active: false,
					Mode:   "cli_fallback",
					Binary: binName,
				})
				continue
			}
		}
		out = append(out, ServerStatus{
			ID:     spec.ID,
			Name:   spec.DisplayName,
			Root:   projRoot,
			Status: "disconnected",
			Active: false,
		})
	}
	return out
}

func (m *Manager) getOrStartClient(ctx context.Context, worktreeDir, filePath string) (*lspClient, string, error) {
	if m == nil {
		return nil, "", fmt.Errorf("lsp manager unavailable")
	}
	if !pathWithin(worktreeDir, filePath) || isSensitivePathInRoot(worktreeDir, filePath) {
		return nil, "", fmt.Errorf("file outside allowed workspace boundary")
	}
	sessionID := SessionScopeFromContext(ctx)
	if m.confiner != nil && sessionID == "" {
		return nil, "", errors.New("lsp session scope is required")
	}
	spec, langID, ok := m.specForFile(filePath)
	if !ok {
		return nil, "", nil
	}
	projRoot := findProjectRoot(filePath, worktreeDir, spec.Markers)
	client, err := m.getOrStartClientForSpec(ctx, worktreeDir, projRoot, sessionID, spec)
	return client, langID, err
}

func (m *Manager) getOrStartClientForSpec(ctx context.Context, worktreeDir, projRoot, sessionID string, spec serverSpec) (*lspClient, error) {
	key := serverKey{sessionScope: sessionID, serverID: spec.ID, projectRoot: projRoot}

	for {
		m.mu.Lock()
		if err := ctx.Err(); err != nil {
			m.mu.Unlock()
			return nil, err
		}
		if m.closed {
			m.mu.Unlock()
			return nil, fmt.Errorf("lsp manager closed")
		}
		if existing, ok := m.clients[key]; ok {
			if existing.isAlive() {
				existing.touch()
				m.mu.Unlock()
				return existing, nil
			}
			delete(m.clients, key)
		}
		if until, cooled := m.failedUntil[key]; cooled && time.Now().Before(until) {
			m.mu.Unlock()
			return nil, nil
		}
		if flight, running := m.inflight[key]; running {
			m.mu.Unlock()
			select {
			case <-flight.done:
				if flight.err != nil {
					return nil, flight.err
				}
				return flight.client, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		binPath, args, found := resolveServerCommand(spec, projRoot, worktreeDir)
		if !found {
			m.mu.Unlock()
			return nil, nil
		}
		confiner := m.confiner
		startCtx, startCancel := context.WithCancel(m.rootCtx)
		flight := &startFlight{done: make(chan struct{}), cancel: startCancel}
		m.inflight[key] = flight
		m.mu.Unlock()

		launch := LaunchSpec{
			SessionID:   sessionID,
			ServerID:    spec.ID,
			WorktreeDir: worktreeDir,
			ProjectRoot: projRoot,
			BinaryPath:  binPath,
			Args:        args,
			BaseEnv:     sanitizedLSPEnv(),
		}

		// Run startup in a manager-scoped goroutine so a short caller deadline
		// falls back to CLI diagnostics immediately while the LSP finishes
		// warming up for subsequent edits (and Close() still cancels cleanly).
		go func() {
			defer startCancel()
			client, err := startLSPClient(startCtx, spec, launch, confiner)

			var evicted *lspClient
			m.mu.Lock()
			if m.inflight[key] == flight {
				delete(m.inflight, key)
			}
			if err != nil || m.closed || flight.aborted {
				if err != nil && startCtx.Err() == nil && !flight.aborted {
					m.failedUntil[key] = time.Now().Add(serverFailureCooldown)
				}
				if err == nil {
					if m.closed {
						err = errors.New("lsp manager closed")
					} else {
						err = errors.New("lsp workspace forgotten")
					}
				}
				flight.err = err
				close(flight.done)
				m.mu.Unlock()
				if client != nil {
					client.Close()
				}
				return
			}
			delete(m.failedUntil, key)
			if len(m.clients) >= m.maxServers {
				evicted = m.evictLRUServerLocked()
			}
			m.clients[key] = client
			flight.client = client
			close(flight.done)
			m.mu.Unlock()

			if evicted != nil {
				evicted.Close()
			}
		}()

		select {
		case <-flight.done:
			if flight.err != nil {
				return nil, flight.err
			}
			return flight.client, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (m *Manager) specForFile(filePath string) (serverSpec, string, bool) {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filePath)))
	m.mu.Lock()
	specs := m.specs
	m.mu.Unlock()
	for _, spec := range specs {
		if langID, ok := spec.LanguageIDs[ext]; ok {
			return spec, langID, true
		}
	}
	return serverSpec{}, "", false
}

func (m *Manager) evictLRUServerLocked() *lspClient {
	var oldestKey serverKey
	var oldest *lspClient
	for k, c := range m.clients {
		if oldest == nil || c.lastUsedTime().Before(oldest.lastUsedTime()) {
			oldest = c
			oldestKey = k
		}
	}
	if oldest != nil {
		delete(m.clients, oldestKey)
	}
	return oldest
}

// DiagnoseFile queries the persistent LSP server for filePath and returns
// (formattedReport, true) when an LSP server handled the check, or ("", false)
// when no LSP server is available so the caller can fall back to CLI checkers.
func (m *Manager) DiagnoseFile(ctx context.Context, worktreeDir, filePath string) (string, bool) {
	if m == nil {
		return "", false
	}
	client, langID, err := m.getOrStartClient(ctx, worktreeDir, filePath)
	if err != nil || client == nil {
		return "", false
	}
	byPath, dErr := client.diagnoseFile(ctx, worktreeDir, filePath, langID)
	if dErr != nil {
		return "", false
	}
	return FormatDiagnostics(client.serverID, worktreeDir, filePath, byPath, 25), true
}

// NotifyFileChanged syncs an edited or removed file into any already-active
// LSP server without cold-starting a new server.
func (m *Manager) NotifyFileChanged(worktreeDir, filePath string) {
	m.NotifyFileChangedContext(context.Background(), worktreeDir, filePath)
}

// NotifyFileChangedContext syncs an edited or removed file into matching active
// LSP server(s) under ctx (scoped to SessionScopeFromContext(ctx) when present)
// with a bounded write timeout so a stalled server cannot hang edit callbacks.
func (m *Manager) NotifyFileChangedContext(ctx context.Context, worktreeDir, filePath string) {
	if m == nil || isSensitivePath(filePath) {
		return
	}
	spec, langID, ok := m.specForFile(filePath)
	if !ok {
		return
	}
	_, statErr := os.Stat(filePath)
	removed := os.IsNotExist(statErr)
	if removed {
		rel, rErr := filepath.Rel(filepath.Clean(worktreeDir), filepath.Clean(filePath))
		if rErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return
		}
	} else if !pathWithin(worktreeDir, filePath) {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sessionScope := SessionScopeFromContext(ctx)
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
	}
	projRoot := findProjectRoot(filePath, worktreeDir, spec.Markers)
	key := serverKey{sessionScope: sessionScope, serverID: spec.ID, projectRoot: projRoot}
	m.mu.Lock()
	client := m.clients[key]
	m.mu.Unlock()
	if client != nil && client.isAlive() {
		if removed {
			client.closeFile(ctx, filePath)
			return
		}
		_, _, _, _ = client.syncFile(ctx, filePath, langID)
	}
}

// Definition resolves exact symbol definitions via LSP.
func (m *Manager) Definition(ctx context.Context, worktreeDir, filePath string, line1, col1 int, symbol string) ([]Location, string, error) {
	return m.runLocationQuery(ctx, "textDocument/definition", worktreeDir, filePath, line1, col1, symbol, false, 20)
}

// References resolves exact cross-package references/callers via LSP.
func (m *Manager) References(ctx context.Context, worktreeDir, filePath string, line1, col1 int, symbol string, limit int) ([]Location, string, error) {
	return m.runLocationQuery(ctx, "textDocument/references", worktreeDir, filePath, line1, col1, symbol, false, limit)
}

// Implementations resolves interface/trait implementations via LSP.
func (m *Manager) Implementations(ctx context.Context, worktreeDir, filePath string, line1, col1 int, symbol string, limit int) ([]Location, string, error) {
	return m.runLocationQuery(ctx, "textDocument/implementation", worktreeDir, filePath, line1, col1, symbol, false, limit)
}

// Hover fetches exact resolved type signatures and documentation via LSP.
func (m *Manager) Hover(ctx context.Context, worktreeDir, filePath string, line1, col1 int, symbol string) (string, string, error) {
	client, langID, err := m.getOrStartClient(ctx, worktreeDir, filePath)
	if err != nil {
		return "", "", err
	}
	if client == nil {
		return "", "", nil
	}
	pos, ok := ResolveSymbolPosition(filePath, line1, col1, symbol)
	if !ok {
		return "", client.serverID, fmt.Errorf("could not resolve symbol position in %s", filepath.Base(filePath))
	}
	text, err := client.queryHover(ctx, filePath, langID, pos)
	return text, client.serverID, err
}

func (m *Manager) runLocationQuery(
	ctx context.Context,
	method, worktreeDir, filePath string,
	line1, col1 int,
	symbol string,
	includeDecl bool,
	limit int,
) ([]Location, string, error) {
	client, langID, err := m.getOrStartClient(ctx, worktreeDir, filePath)
	if err != nil {
		return nil, "", err
	}
	if client == nil {
		return nil, "", nil
	}
	pos, ok := ResolveSymbolPosition(filePath, line1, col1, symbol)
	if !ok {
		return nil, client.serverID, fmt.Errorf("could not resolve symbol position in %s", filepath.Base(filePath))
	}
	locs, err := client.queryLocations(ctx, method, worktreeDir, filePath, langID, pos, includeDecl)
	if err != nil {
		return nil, client.serverID, err
	}
	sort.SliceStable(locs, func(i, j int) bool {
		if locs[i].RelPath != locs[j].RelPath {
			return locs[i].RelPath < locs[j].RelPath
		}
		return locs[i].Range.Start.Line < locs[j].Range.Start.Line
	})
	if limit > 0 && len(locs) > limit {
		locs = locs[:limit]
	}
	return locs, client.serverID, nil
}
