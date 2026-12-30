package gateway

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/diagnostics"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/opencode"
	"github.com/hoxiai/hoxi/internal/opencode/ocstate"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/worktree"
)

const (
	// autoCleanDBThresholdBytes triggers the background event-table purge when
	// ~/.hoxi/hoxi.db grows past 512 MB. VACUUM then runs only if the free list
	// is worth a rewrite (ocstate.VacuumWorthwhile), not merely because the
	// database is large.
	autoCleanDBThresholdBytes = 512 << 20
	// initialStorageMaintenanceDelay defers post-boot disk and SQLite cleanup
	// well past startup and the user's initial prompt.
	initialStorageMaintenanceDelay = 10 * time.Minute
	// autoCleanLogMaxAge is the retention window for background log/tool-output pruning.
	autoCleanLogMaxAge = 7 * 24 * time.Hour
	// autoCleanBrowserBackgroundMaxAge retains per-session background Chrome profiles for 7 days.
	autoCleanBrowserBackgroundMaxAge = 7 * 24 * time.Hour
	// autoCleanBrowserBackgroundMaxBytes caps cumulative per-session background Chrome profiles (LRU eviction for profiles idle >= 24h).
	autoCleanBrowserBackgroundMaxBytes = 2 << 30
	// autoCleanRootTempMaxAge removes abandoned atomic-write tempfiles in ~/.hoxi older than 24h.
	autoCleanRootTempMaxAge = 24 * time.Hour
	// busyCleanProtectionWindow protects recently written logs/packs while a session is active.
	busyCleanProtectionWindow = 5 * time.Minute
)

// SystemStorageStats summarizes disk space used by Hoxi's local data plane.
type SystemStorageStats struct {
	TotalBytes      int64  `json:"totalBytes"`
	DatabaseBytes   int64  `json:"databaseBytes"`
	SessionsBytes   int64  `json:"sessionsBytes"`
	EngineLogsBytes int64  `json:"engineLogsBytes"`
	CacheIndexBytes int64  `json:"cacheIndexBytes"`
	BrowserBytes    int64  `json:"browserBytes"`
	DataDir         string `json:"dataDir"`
}

// SystemStorageCleanResult reports space reclaimed by a cleanup pass and the updated breakdown.
type SystemStorageCleanResult struct {
	FreedBytes        int64              `json:"freedBytes"`
	CompactedSessions int                `json:"compactedSessions"`
	PrunedFiles       int                `json:"prunedFiles"`
	Storage           SystemStorageStats `json:"storage"`
}

func (g *Gateway) handleSystemStorage(w http.ResponseWriter, r *http.Request) {
	if isRemoteRequest(r) {
		writeJSONError(w, http.StatusForbidden, "system storage inspection is only available on the desktop")
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	writeJSON(w, http.StatusOK, g.InspectStorage())
}

func (g *Gateway) handleSystemStorageClean(w http.ResponseWriter, r *http.Request) {
	if isRemoteRequest(r) {
		writeJSONError(w, http.StatusForbidden, "system storage cleanup is only available on the desktop")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, g.CleanStorage(ctx))
}

// StartLegacySessionImport imports legacy OpenCode sessions in the background.
// It used to run synchronously inside gateway.New, which blocked desktop window
// creation for minutes on large profiles.
func (g *Gateway) StartLegacySessionImport() {
	if g.runner != nil {
		g.runner.StartBackgroundOpenCodeMigration()
	}
}

// StartStorageMaintenance runs periodic background cleanup of transient engine
// logs, stale git pack tempfiles, redundant session JSONL lines, and oversized
// SQLite event logs until ctx is cancelled.
func (g *Gateway) StartStorageMaintenance(ctx context.Context) {
	if g.runner != nil && g.runner.Store() != nil {
		g.runner.Store().StartPersistence(ctx)
	}
	g.startAutoArchiveLoop(ctx)
	go func() {
		timer := time.NewTimer(initialStorageMaintenanceDelay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			g.runBackgroundStorageMaintenance(ctx)
		}

		ticker := time.NewTicker(6 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				g.runBackgroundStorageMaintenance(ctx)
			}
		}
	}()
}

func (g *Gateway) runBackgroundStorageMaintenance(ctx context.Context) {
	if g.isAnySessionBusy() {
		return
	}
	g.storageCleanMu.Lock()
	defer g.storageCleanMu.Unlock()

	_, _ = opencode.PruneEngineLogDirs(autoCleanLogMaxAge)
	_, _ = worktree.PruneTempPacks(g.knownWorkspaceDirs(), time.Hour)
	_, _ = pruneStaleRootTempFiles(hoxipaths.Home(), autoCleanRootTempMaxAge)
	if g.isAnySessionBusy() {
		return
	}
	if g.browser != nil {
		_, _ = g.browser.ClearProfileCaches()
		_, _ = g.browser.PruneStaleBackgroundProfiles(
			g.knownSessionIDs(),
			autoCleanBrowserBackgroundMaxAge,
			autoCleanBrowserBackgroundMaxBytes,
		)
	}
	if g.isAnySessionBusy() {
		return
	}
	if g.runner != nil && g.runner.Store() != nil {
		g.evictColdTranscripts()
		_, _, _ = g.runner.Store().CleanStorage(time.Hour)
	}
	if g.isAnySessionBusy() {
		return
	}
	if dbPath := hoxipaths.DBPath(); dbPath != "" {
		_ = ocstate.PruneOversizedMessageDiffs(ctx, dbPath)
		if ocstate.MeasureDatabaseBytes(dbPath) >= autoCleanDBThresholdBytes {
			if err := ocstate.CleanDatabaseEventLog(ctx, dbPath); err != nil {
				diagnostics.Record(diagnostics.Entry{
					Kind:    "system",
					Level:   "warn",
					Source:  "storage",
					Message: err.Error(),
				})
			}
		}
	}
}

// InspectStorage calculates the current storage footprint across Hoxi's four
// primary storage categories.
func (g *Gateway) InspectStorage() SystemStorageStats {
	dbBytes := ocstate.MeasureDatabaseBytes(hoxipaths.DBPath())
	var sessionsBytes int64
	if g.runner != nil && g.runner.Store() != nil {
		sessionsBytes = g.runner.Store().StorageBytes()
	} else {
		sessionsBytes = runner.MeasureDirBytes(hoxipaths.Join("sessions"))
	}
	engineLogsBytes := opencode.MeasureEngineLogsBytes()
	var codeIndexBytes int64
	if g.codeIndex != nil {
		codeIndexBytes = g.codeIndex.StorageBytes()
	} else {
		codeIndexBytes = runner.MeasureDirBytes(hoxipaths.Join("code-index"))
	}
	cacheIndexBytes := codeIndexBytes + worktree.MeasureTempPacksBytes(g.knownWorkspaceDirs())
	var browserBytes int64
	if g.browser != nil {
		browserBytes = g.browser.ProfileStorageBytes()
	}
	total := dbBytes + sessionsBytes + engineLogsBytes + cacheIndexBytes + browserBytes
	return SystemStorageStats{
		TotalBytes:      total,
		DatabaseBytes:   dbBytes,
		SessionsBytes:   sessionsBytes,
		EngineLogsBytes: engineLogsBytes,
		CacheIndexBytes: cacheIndexBytes,
		BrowserBytes:    browserBytes,
		DataDir:         hoxipaths.Home(),
	}
}

// CleanStorage performs an on-demand cleanup across all four storage categories
// while preserving conversations, messages, workspaces, providers, and credentials.
func (g *Gateway) CleanStorage(ctx context.Context) SystemStorageCleanResult {
	g.storageCleanMu.Lock()
	defer g.storageCleanMu.Unlock()

	before := g.InspectStorage()
	minAge := time.Duration(0)
	if g.isAnySessionBusy() {
		minAge = busyCleanProtectionWindow
	}

	var explicitFreed int64
	var compacted int
	var prunedFiles int

	if dbPath := hoxipaths.DBPath(); dbPath != "" {
		dbBefore := ocstate.MeasureDatabaseBytes(dbPath)
		if err := ocstate.CleanDatabaseEventLog(ctx, dbPath); err != nil {
			diagnostics.Record(diagnostics.Entry{
				Kind:    "system",
				Level:   "warn",
				Source:  "storage",
				Message: err.Error(),
			})
		}
		if dbAfter := ocstate.MeasureDatabaseBytes(dbPath); dbBefore > dbAfter {
			explicitFreed += dbBefore - dbAfter
		}
	}

	if g.runner != nil && g.runner.Store() != nil {
		c, files, freed := g.runner.Store().CleanStorage(minAge)
		compacted += c
		prunedFiles += files
		explicitFreed += freed
	} else if sDir := hoxipaths.Join("sessions"); sDir != "" {
		files, freed := runner.PruneTempFiles(sDir, minAge)
		prunedFiles += files
		explicitFreed += freed
	}

	if files, freed := opencode.PruneEngineLogDirs(minAge); files > 0 || freed > 0 {
		prunedFiles += files
		explicitFreed += freed
	}

	if g.codeIndex != nil {
		explicitFreed += g.codeIndex.ClearCache()
	}

	// Chrome regenerates its caches; running profiles are left alone.
	if g.browser != nil {
		freedCache, _ := g.browser.ClearProfileCaches()
		explicitFreed += freedCache
		prunedBG, freedBG := g.browser.PruneStaleBackgroundProfiles(
			g.knownSessionIDs(),
			autoCleanBrowserBackgroundMaxAge,
			autoCleanBrowserBackgroundMaxBytes,
		)
		prunedFiles += prunedBG
		explicitFreed += freedBG
	}

	if files, freed := pruneStaleRootTempFiles(hoxipaths.Home(), autoCleanRootTempMaxAge); files > 0 || freed > 0 {
		prunedFiles += files
		explicitFreed += freed
	}

	if files, freed := worktree.PruneTempPacks(g.knownWorkspaceDirs(), minAge); files > 0 || freed > 0 {
		prunedFiles += files
		explicitFreed += freed
	}

	after := g.InspectStorage()
	freed := before.TotalBytes - after.TotalBytes
	if explicitFreed > freed {
		freed = explicitFreed
	}
	if freed < 0 {
		freed = 0
	}

	return SystemStorageCleanResult{
		FreedBytes:        freed,
		CompactedSessions: compacted,
		PrunedFiles:       prunedFiles,
		Storage:           after,
	}
}

func (g *Gateway) knownWorkspaceDirs() []string {
	seen := make(map[string]bool)
	var dirs []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if !seen[clean] {
			seen[clean] = true
			dirs = append(dirs, clean)
		}
	}
	add(g.rootDir)
	if g.workspaces != nil {
		for _, root := range g.workspaces.AllProjectRoots() {
			add(root)
		}
	}
	return dirs
}

func (g *Gateway) knownSessionIDs() map[string]bool {
	if g == nil || g.runner == nil || g.runner.Store() == nil {
		return nil
	}
	list := g.runner.Store().List("")
	out := make(map[string]bool, len(list))
	for _, info := range list {
		if id := strings.TrimSpace(info.ID); id != "" {
			out[id] = true
		}
	}
	return out
}

func pruneStaleRootTempFiles(homeDir string, maxAge time.Duration) (pruned int, freed int64) {
	homeDir = strings.TrimSpace(homeDir)
	if homeDir == "" || maxAge <= 0 {
		return 0, 0
	}
	entries, err := os.ReadDir(homeDir)
	if err != nil {
		return 0, 0
	}
	cutoff := time.Now().Add(-maxAge)
	for _, e := range entries {
		if e.IsDir() || !strings.Contains(e.Name(), ".tmp-") {
			continue
		}
		path := filepath.Join(homeDir, e.Name())
		info, lErr := os.Lstat(path)
		if lErr != nil || !info.Mode().IsRegular() || info.ModTime().After(cutoff) {
			continue
		}
		if os.Remove(path) == nil {
			pruned++
			freed += info.Size()
		}
	}
	return pruned, freed
}
