package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxTrackedTSCCacheSessions = 128
	diagToolCooldownDuration   = 60 * time.Second
)

var (
	tscCacheMu       sync.Mutex
	tscCacheFiles    = make(map[string][]string)
	tscCacheOrder    []string
	diagCooldownMu   sync.Mutex
	diagToolCooldown = make(map[string]time.Time)
)

func isDiagToolCoolingDown(sessionID, extKey string) bool {
	if sessionID == "" || extKey == "" {
		return false
	}
	key := sessionID + "\x00" + extKey
	diagCooldownMu.Lock()
	defer diagCooldownMu.Unlock()
	until, ok := diagToolCooldown[key]
	if !ok {
		return false
	}
	if time.Now().After(until) {
		delete(diagToolCooldown, key)
		return false
	}
	return true
}

func noteDiagToolBudgetExceeded(sessionID, extKey string) {
	if sessionID == "" || extKey == "" {
		return
	}
	now := time.Now()
	diagCooldownMu.Lock()
	if len(diagToolCooldown) >= 256 {
		for k, until := range diagToolCooldown {
			if now.After(until) {
				delete(diagToolCooldown, k)
			}
		}
		for len(diagToolCooldown) >= 256 {
			var oldestKey string
			var oldestTime time.Time
			for k, until := range diagToolCooldown {
				if oldestKey == "" || until.Before(oldestTime) {
					oldestKey = k
					oldestTime = until
				}
			}
			if oldestKey == "" {
				break
			}
			delete(diagToolCooldown, oldestKey)
		}
	}
	diagToolCooldown[sessionID+"\x00"+extKey] = now.Add(diagToolCooldownDuration)
	diagCooldownMu.Unlock()
}

func clearDiagCooldownForSession(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	prefix := sid + "\x00"
	diagCooldownMu.Lock()
	for k := range diagToolCooldown {
		if strings.HasPrefix(k, prefix) {
			delete(diagToolCooldown, k)
		}
	}
	diagCooldownMu.Unlock()
}

func nativeTSCBuildInfoPath(sessionID, tsconfigPath string) string {
	tmpBase := strings.TrimSpace(os.TempDir())
	if tmpBase == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(tmpBase); err == nil && resolved != "" {
		tmpBase = resolved
	}
	cacheDir := filepath.Join(tmpBase, "hoxi-tsc-cache")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return ""
	}
	sid := strings.TrimSpace(sessionID)
	sum := sha256.Sum256([]byte(sid + "\x00" + filepath.Clean(tsconfigPath)))
	filePath := filepath.Join(cacheDir, hex.EncodeToString(sum[:12])+".tsbuildinfo")
	recordSessionTSCCacheFile(sid, filePath)
	return filePath
}

func recordSessionTSCCacheFile(sessionID, filePath string) {
	if sessionID == "" || filePath == "" {
		return
	}
	tscCacheMu.Lock()
	var evictedPaths []string
	if _, exists := tscCacheFiles[sessionID]; !exists {
		for len(tscCacheOrder) >= maxTrackedTSCCacheSessions {
			oldest := tscCacheOrder[0]
			tscCacheOrder = tscCacheOrder[1:]
			evictedPaths = append(evictedPaths, tscCacheFiles[oldest]...)
			delete(tscCacheFiles, oldest)
		}
		tscCacheOrder = append(tscCacheOrder, sessionID)
	}
	list := tscCacheFiles[sessionID]
	already := false
	for _, p := range list {
		if p == filePath {
			already = true
			break
		}
	}
	if !already && len(list) < 16 {
		tscCacheFiles[sessionID] = append(list, filePath)
	}
	tscCacheMu.Unlock()
	for _, p := range evictedPaths {
		_ = os.Remove(p)
	}
}

func cleanupSessionTSCCache(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	tscCacheMu.Lock()
	paths := tscCacheFiles[sid]
	delete(tscCacheFiles, sid)
	for i, k := range tscCacheOrder {
		if k == sid {
			tscCacheOrder = append(tscCacheOrder[:i], tscCacheOrder[i+1:]...)
			break
		}
	}
	tscCacheMu.Unlock()
	for _, p := range paths {
		_ = os.Remove(p)
	}
}
