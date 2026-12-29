package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	sessionMCPDefaultMaxAge   = 7 * 24 * time.Hour
	sessionMCPOrphanGraceAge  = 10 * time.Minute
	sessionMCPActiveFileGrace = 5 * time.Minute
	sessionMCPGCInterval      = 6 * time.Hour
)

type sessionMCPGCState struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func (s *Service) startSessionMCPGC() {
	if s == nil {
		return
	}
	s.sessionMCPGC.mu.Lock()
	if s.sessionMCPGC.cancel != nil {
		s.sessionMCPGC.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.sessionMCPGC.cancel = cancel
	s.sessionMCPGC.wg.Add(1)
	s.sessionMCPGC.mu.Unlock()

	go func() {
		defer s.sessionMCPGC.wg.Done()
		// Run an initial non-blocking sweep shortly after startup, then periodically.
		initTimer := time.NewTimer(5 * time.Second)
		select {
		case <-ctx.Done():
			initTimer.Stop()
			return
		case <-initTimer.C:
		}
		s.GCExpiredSessionMCPDirs(sessionMCPDefaultMaxAge)

		ticker := time.NewTicker(sessionMCPGCInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.GCExpiredSessionMCPDirs(sessionMCPDefaultMaxAge)
			}
		}
	}()
}

func (s *Service) stopSessionMCPGC() {
	if s == nil {
		return
	}
	s.sessionMCPGC.mu.Lock()
	cancel := s.sessionMCPGC.cancel
	s.sessionMCPGC.cancel = nil
	s.sessionMCPGC.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.sessionMCPGC.wg.Wait()
}

// GCExpiredSessionMCPDirs safely reclaims ~/.hoxi/sandbox/session-mcp-*
// directories belonging to deleted sessions or idle sessions inactive for at
// least maxAge (default 7 days), never touching busy/running sessions,
// freshly active configs, or symlinks.
func (s *Service) GCExpiredSessionMCPDirs(maxAge time.Duration) int {
	if s == nil {
		return 0
	}
	if maxAge <= 0 {
		maxAge = sessionMCPDefaultMaxAge
	}
	return s.gcExpiredSessionMCPDirs(sessionMCPSandboxBaseDir(), time.Now(), maxAge, sessionMCPOrphanGraceAge)
}

func (s *Service) gcExpiredSessionMCPDirs(baseDir string, now time.Time, maxAge, orphanGrace time.Duration) int {
	baseDir = filepath.Clean(strings.TrimSpace(baseDir))
	if baseDir == "" {
		return 0
	}
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return 0
	}

	knownTokens := make(map[string]string) // sanitized token -> sessionID
	busyTokens := make(map[string]bool)
	if s.store != nil {
		for _, info := range s.store.List("") {
			tok := sanitizeSessionMCPPathToken(info.ID, "session")
			knownTokens[tok] = info.ID
			if s.IsSessionBusy(info.ID) {
				busyTokens[tok] = true
			}
		}
	}
	s.mu.Lock()
	for sid := range s.procs {
		tok := sanitizeSessionMCPPathToken(sid, "session")
		knownTokens[tok] = sid
		busyTokens[tok] = true
	}
	for sid, busy := range s.childBusy {
		if busy {
			tok := sanitizeSessionMCPPathToken(sid, "session")
			knownTokens[tok] = sid
			busyTokens[tok] = true
		}
	}
	s.mu.Unlock()

	removed := 0
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "session-mcp-") {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		dirPath := filepath.Join(baseDir, name)
		if filepath.Dir(dirPath) != baseDir {
			continue
		}
		rest := strings.TrimPrefix(name, "session-mcp-")
		if rest == "" {
			continue
		}

		// Match either canonical `session-mcp-<tok>` or legacy `session-mcp-<tok>-*`.
		matchedToken := ""
		if _, ok := knownTokens[rest]; ok {
			matchedToken = rest
		} else {
			for tok := range knownTokens {
				if strings.HasPrefix(rest, tok+"-") {
					matchedToken = tok
					break
				}
			}
		}
		if matchedToken != "" && busyTokens[matchedToken] {
			continue
		}

		// Protect directories currently carrying a freshly-written active MCP config
		// (e.g. another Hoxi instance or turn mid-flight).
		if hasActiveSessionMCPConfig(dirPath, now) {
			continue
		}

		lastMod := newestSessionMCPDirModTime(dirPath)
		if lastMod.IsZero() {
			continue
		}
		age := now.Sub(lastMod)
		shouldDelete := false
		if matchedToken == "" {
			// Orphaned/deleted session directory.
			shouldDelete = age >= orphanGrace
		} else if maxAge > 0 && age >= maxAge {
			// Known idle session inactive beyond maxAge.
			shouldDelete = true
		}
		if !shouldDelete {
			continue
		}
		if err := os.RemoveAll(dirPath); err == nil {
			removed++
		}
	}
	return removed
}

func hasActiveSessionMCPConfig(dirPath string, now time.Time) bool {
	for _, rel := range []string{
		filepath.Join(".agents", "mcp_config.json"),
		"mcp.json",
		"settings.json",
	} {
		st, err := os.Lstat(filepath.Join(dirPath, rel))
		if err != nil || st.IsDir() {
			continue
		}
		if now.Sub(st.ModTime()) < sessionMCPActiveFileGrace {
			return true
		}
	}
	return false
}

func newestSessionMCPDirModTime(dirPath string) time.Time {
	st, err := os.Lstat(dirPath)
	if err != nil {
		return time.Time{}
	}
	newest := st.ModTime()
	checkDir := func(sub string) {
		entries, err := os.ReadDir(sub)
		if err != nil {
			return
		}
		if subSt, err := os.Lstat(sub); err == nil && subSt.ModTime().After(newest) {
			newest = subSt.ModTime()
		}
		for _, e := range entries {
			if e.Type()&os.ModeSymlink != 0 {
				continue
			}
			if info, err := e.Info(); err == nil && info.ModTime().After(newest) {
				newest = info.ModTime()
			}
		}
	}
	checkDir(dirPath)
	checkDir(filepath.Join(dirPath, "shared"))
	checkDir(filepath.Join(dirPath, ".agents"))
	return newest
}
