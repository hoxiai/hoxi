package worktree

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const (
	maxSingleFilePatchBytes     = 256 * 1024
	maxGeneratedInlinePatchLen  = 64 * 1024
	maxTotalInlinePatchBytes    = 4 * 1024 * 1024
	maxTotalDiffFiles           = 1000
	maxDiffUntrackedFiles       = 256
	maxDiffUntrackedInlineFiles = 64
	maxUntrackedFilesPerDir     = 128
	maxUntrackedScanDirsPerDir  = 256
	maxCachedRepoDiffs          = 64
	maxCachedRepoStatuses       = 512
	maxFingerprintFiles         = 128
	maxGitCommandOutputBytes    = 16 * 1024 * 1024
)

type cappedGitOutputBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (w *cappedGitOutputBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	if w.limit > 0 {
		rem := w.limit - w.buf.Len()
		if rem <= 0 {
			return origLen, nil
		}
		if len(p) > rem {
			p = p[:rem]
		}
	}
	_, _ = w.buf.Write(p)
	return origLen, nil
}

func (w *cappedGitOutputBuffer) String() string {
	return w.buf.String()
}

var knownLockfileNames = map[string]struct{}{
	"package-lock.json":   {},
	"pnpm-lock.yaml":      {},
	"yarn.lock":           {},
	"bun.lock":            {},
	"bun.lockb":           {},
	"go.sum":              {},
	"cargo.lock":          {},
	"gemfile.lock":        {},
	"poetry.lock":         {},
	"uv.lock":             {},
	"composer.lock":       {},
	"podfile.lock":        {},
	"pubspec.lock":        {},
	"flake.lock":          {},
	"shrinkwrap.yaml":     {},
	"npm-shrinkwrap.json": {},
}

var generatedFileSuffixes = []string{
	".min.js",
	".min.css",
	".bundle.js",
	".js.map",
	".css.map",
	".d.ts.map",
	".pb.go",
	"_pb2.py",
	"_pb2_grpc.py",
	".g.dart",
	".freezed.dart",
	".generated.ts",
	".generated.go",
	".gen.ts",
	".gen.go",
}

// classifyGeneratedFile reports whether relPath is a lockfile, minified bundle,
// or code-generated artifact that should be marked as generatedLike in diffs.
func classifyGeneratedFile(relPath string) bool {
	norm := strings.ToLower(strings.Trim(filepath.ToSlash(strings.TrimSpace(relPath)), "/"))
	if norm == "" {
		return false
	}
	base := norm
	if idx := strings.LastIndexByte(norm, '/'); idx >= 0 {
		base = norm[idx+1:]
	}
	if _, ok := knownLockfileNames[base]; ok {
		return true
	}
	for _, suffix := range generatedFileSuffixes {
		if strings.HasSuffix(base, suffix) {
			return true
		}
	}
	for _, seg := range strings.Split(norm, "/") {
		switch seg {
		case "dist", "build", ".next", "coverage", "__generated__":
			return true
		}
	}
	return false
}

func statStampFromFileInfo(info os.FileInfo) string {
	if info == nil {
		return "missing"
	}
	return fmt.Sprintf("%d:%d:%d", info.Size(), info.ModTime().UnixNano(), info.Mode())
}

// fileStatStamp returns a lightweight size+mtime+mode stamp for a working tree
// file without reading its contents.
func fileStatStamp(repoDir, relPath string) string {
	full := filepath.Join(repoDir, filepath.FromSlash(relPath))
	info, err := os.Lstat(full)
	if err != nil {
		return "missing"
	}
	return statStampFromFileInfo(info)
}

func untrackedDirWithinLimit(absDir string, maxFiles, maxDirs int) bool {
	files, dirs := 0, 0
	var walk func(curr string) bool
	walk = func(curr string) bool {
		dirs++
		if dirs > maxDirs {
			return false
		}
		entries, err := os.ReadDir(curr)
		if err != nil {
			return true
		}
		for _, entry := range entries {
			name := entry.Name()
			if name == "" || name == ".git" || isIgnoredUntrackedWorktreePath(name) {
				continue
			}
			if entry.IsDir() {
				if shouldSkipNestedScanDir(name) {
					continue
				}
				child := filepath.Join(curr, name)
				if hasGitMarker(child) {
					continue
				}
				if !walk(child) {
					return false
				}
				continue
			}
			files++
			if files > maxFiles {
				return false
			}
		}
		return true
	}
	return walk(absDir)
}

// collectBoundedUntrackedFiles returns up to maxFiles untracked repo-relative
// slash paths, prioritizing direct untracked files in tracked directories and
// skipping untracked dump directories that exceed maxUntrackedFilesPerDir.
func collectBoundedUntrackedFiles(repoDir, porcelainZ string, nestedPrefixes map[string]struct{}, maxFiles int) []string {
	if maxFiles <= 0 {
		return nil
	}
	if porcelainZ == "" {
		porcelainZ, _ = runGitRaw(repoDir, "--no-optional-locks", "status", "--porcelain", "-b", "-z")
	}
	var out []string
	seen := make(map[string]struct{})
	addFile := func(rel string) {
		rel = strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "./")
		if rel == "" || strings.HasSuffix(rel, "/") || strings.HasPrefix(rel, ".hoxi/") || isIgnoredUntrackedWorktreePath(rel) {
			return
		}
		if len(nestedPrefixes) > 0 && isWithinNestedRepo(rel, nestedPrefixes) {
			return
		}
		if _, exists := seen[rel]; exists {
			return
		}
		seen[rel] = struct{}{}
		out = append(out, rel)
	}

	if porcelainZ != "" {
		var expandDirs []string
		entries := strings.Split(porcelainZ, "\x00")
		for i := 0; i < len(entries); i++ {
			rawLine := entries[i]
			if len(rawLine) < 4 || strings.HasPrefix(rawLine, "## ") {
				continue
			}
			x, y := rawLine[0], rawLine[1]
			if (x == 'R' || x == 'C' || y == 'R' || y == 'C') && i+1 < len(entries) {
				i++
				continue
			}
			if !strings.HasPrefix(rawLine, "?? ") {
				continue
			}
			rel := filepath.ToSlash(strings.TrimSpace(rawLine[3:]))
			if rel == "" || strings.HasPrefix(rel, ".hoxi/") || isIgnoredUntrackedWorktreePath(rel) {
				continue
			}
			if len(nestedPrefixes) > 0 && isWithinNestedRepo(strings.TrimSuffix(rel, "/"), nestedPrefixes) {
				continue
			}
			if strings.HasSuffix(rel, "/") {
				absDir := filepath.Join(repoDir, filepath.FromSlash(strings.TrimSuffix(rel, "/")))
				if untrackedDirWithinLimit(absDir, maxUntrackedFilesPerDir, maxUntrackedScanDirsPerDir) {
					expandDirs = append(expandDirs, rel)
				}
				continue
			}
			addFile(rel)
			if len(out) >= maxFiles {
				return out
			}
		}
		if len(expandDirs) > 0 && len(out) < maxFiles {
			args := append([]string{"ls-files", "--others", "--exclude-standard", "-z", "--"}, expandDirs...)
			if untrackedOut, err := runGitRaw(repoDir, args...); err == nil && untrackedOut != "" {
				for _, rel := range strings.Split(untrackedOut, "\x00") {
					addFile(rel)
					if len(out) >= maxFiles {
						break
					}
				}
			}
		}
		return out
	}

	untrackedOut, err := runGitRaw(repoDir, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil || untrackedOut == "" {
		return nil
	}
	for _, rel := range strings.Split(untrackedOut, "\x00") {
		addFile(rel)
		if len(out) >= maxFiles {
			break
		}
	}
	return out
}

// resolveGitDirFast resolves the repository's .git directory (including linked
// git worktrees where .git is a gitdir pointer file) without spawning git.
func resolveGitDirFast(repoDir string) string {
	dotGit := filepath.Join(repoDir, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil {
		return ""
	}
	if info.IsDir() {
		return dotGit
	}
	if info.Mode().IsRegular() {
		data, readErr := os.ReadFile(dotGit)
		if readErr == nil {
			line := strings.TrimSpace(string(data))
			if strings.HasPrefix(line, "gitdir:") {
				target := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
				if !filepath.IsAbs(target) {
					target = filepath.Clean(filepath.Join(repoDir, target))
				}
				return target
			}
		}
	}
	return ""
}

// resolveGitHeadFast reads the HEAD commit hash directly from the git directory
// when loose refs are available, falling back to git rev-parse HEAD only for packed refs.
func resolveGitHeadFast(repoDir, gitDir string) string {
	if gitDir != "" {
		if rawHead, err := os.ReadFile(filepath.Join(gitDir, "HEAD")); err == nil {
			headLine := strings.TrimSpace(string(rawHead))
			if !strings.HasPrefix(headLine, "ref:") && len(headLine) >= 40 {
				return headLine
			}
			if strings.HasPrefix(headLine, "ref:") {
				refRel := filepath.FromSlash(strings.TrimSpace(strings.TrimPrefix(headLine, "ref:")))
				if refBytes, refErr := os.ReadFile(filepath.Join(gitDir, refRel)); refErr == nil {
					if sha := strings.TrimSpace(string(refBytes)); len(sha) >= 40 {
						return sha
					}
				}
				if commonRaw, commonErr := os.ReadFile(filepath.Join(gitDir, "commondir")); commonErr == nil {
					commonRel := strings.TrimSpace(string(commonRaw))
					if commonRel != "" {
						commonDir := commonRel
						if !filepath.IsAbs(commonDir) {
							commonDir = filepath.Clean(filepath.Join(gitDir, commonDir))
						}
						if refBytes, refErr := os.ReadFile(filepath.Join(commonDir, refRel)); refErr == nil {
							if sha := strings.TrimSpace(string(refBytes)); len(sha) >= 40 {
								return sha
							}
						}
					}
				}
			}
		}
	}
	head, _ := runGit(repoDir, "rev-parse", "HEAD")
	return head
}

type repoFlightCall[T any] struct {
	wg  sync.WaitGroup
	val T
}

type repoFlightGroup[T any] struct {
	mu    sync.Mutex
	calls map[string]*repoFlightCall[T]
}

func (g *repoFlightGroup[T]) do(key string, fn func() T) T {
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[string]*repoFlightCall[T])
	}
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		c.wg.Wait()
		return c.val
	}
	c := &repoFlightCall[T]{}
	c.wg.Add(1)
	g.calls[key] = c
	g.mu.Unlock()

	defer func() {
		c.wg.Done()
		g.mu.Lock()
		delete(g.calls, key)
		g.mu.Unlock()
	}()
	c.val = fn()
	return c.val
}

type fingerprintResult struct {
	fingerprint string
	headSHA     string
	porcelainZ  string
	err         error
}

var (
	fingerprintFlightGroup repoFlightGroup[fingerprintResult]
	diffFlightGroup        repoFlightGroup[[]worktreeFileDiff]
	statusFlightGroup      repoFlightGroup[repoStatusSummary]
)

// computeRepoStateFingerprintWithPorcelain builds a deterministic fingerprint from git status,
// HEAD commit, git index stat, and the stat stamps of modified/untracked files.
// Concurrent in-flight calls for the same (repoDir, diffTarget) are coalesced.
func computeRepoStateFingerprintWithPorcelain(repoDir, diffTarget string) (string, string, string, error) {
	cleanDir := filepath.Clean(repoDir)
	res := fingerprintFlightGroup.do(cleanDir+"\x00"+diffTarget, func() fingerprintResult {
		porcelain, err := runGitRaw(cleanDir, "--no-optional-locks", "status", "--porcelain", "-b", "-z")
		if err != nil {
			return fingerprintResult{err: err}
		}

		gitDir := resolveGitDirFast(cleanDir)
		if gitDir == "" {
			if gd, gdErr := runGit(cleanDir, "rev-parse", "--git-dir"); gdErr == nil && gd != "" {
				if !filepath.IsAbs(gd) {
					gd = filepath.Join(cleanDir, gd)
				}
				gitDir = gd
			}
		}
		head := resolveGitHeadFast(cleanDir, gitDir)

		var b strings.Builder
		b.WriteString(diffTarget)
		b.WriteByte('|')
		b.WriteString(head)
		b.WriteByte('|')

		if gitDir != "" {
			if idxInfo, statErr := os.Stat(filepath.Join(gitDir, "index")); statErr == nil {
				fmt.Fprintf(&b, "idx:%d:%d|", idxInfo.Size(), idxInfo.ModTime().UnixNano())
			}
		}

		entries := strings.Split(porcelain, "\x00")
		if len(entries) > maxFingerprintFiles {
			sum := sha256.Sum256([]byte(porcelain))
			fmt.Fprintf(&b, "p:%x|", sum[:16])
		}
		statted := 0
		for i := 0; i < len(entries); i++ {
			entry := entries[i]
			if entry == "" {
				continue
			}
			if len(entries) <= maxFingerprintFiles {
				b.WriteString(entry)
				b.WriteByte(';')
			}
			if len(entry) > 3 && !strings.HasPrefix(entry, "## ") {
				x, y := entry[0], entry[1]
				rel := strings.TrimSpace(entry[3:])
				if (x == 'R' || x == 'C' || y == 'R' || y == 'C') && i+1 < len(entries) {
					i++
				}
				if rel != "" && !strings.HasPrefix(rel, ".hoxi/") && !strings.HasSuffix(rel, "/") && statted < maxFingerprintFiles {
					statted++
					b.WriteString(fileStatStamp(cleanDir, rel))
					b.WriteByte(';')
				}
			}
		}
		return fingerprintResult{
			fingerprint: b.String(),
			headSHA:     head,
			porcelainZ:  porcelain,
		}
	})
	return res.fingerprint, res.headSHA, res.porcelainZ, res.err
}

func computeRepoStateFingerprint(repoDir, diffTarget string) string {
	fp, _, _, _ := computeRepoStateFingerprintWithPorcelain(repoDir, diffTarget)
	return fp
}

type cachedRepoDiffEntry struct {
	fingerprint string
	diffs       []worktreeFileDiff
}

type repoDiffCache struct {
	mu      sync.RWMutex
	entries map[string]cachedRepoDiffEntry
	order   []string
}

var globalRepoDiffCache = &repoDiffCache{
	entries: make(map[string]cachedRepoDiffEntry),
}

type cachedRepoStatusEntry struct {
	fingerprint string
	summary     repoStatusSummary
}

type repoStatusCache struct {
	mu      sync.RWMutex
	entries map[string]cachedRepoStatusEntry
	order   []string
}

var globalRepoStatusCache = &repoStatusCache{
	entries: make(map[string]cachedRepoStatusEntry),
}

func (c *repoStatusCache) get(repoDir, diffTarget, fingerprint string) (repoStatusSummary, bool) {
	if fingerprint == "" {
		return repoStatusSummary{}, false
	}
	key := repoDir + "\x00" + diffTarget
	c.mu.RLock()
	entry, ok := c.entries[key]
	c.mu.RUnlock()
	if !ok || entry.fingerprint != fingerprint {
		return repoStatusSummary{}, false
	}
	return entry.summary, true
}

func (c *repoStatusCache) put(repoDir, diffTarget, fingerprint string, summary repoStatusSummary) {
	if fingerprint == "" {
		return
	}
	key := repoDir + "\x00" + diffTarget
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.entries[key]; !exists {
		if len(c.order) >= maxCachedRepoStatuses {
			evict := c.order[0]
			c.order = c.order[1:]
			delete(c.entries, evict)
		}
		c.order = append(c.order, key)
	}
	c.entries[key] = cachedRepoStatusEntry{
		fingerprint: fingerprint,
		summary:     summary,
	}
}

func (c *repoStatusCache) invalidate(repoDir string) {
	if strings.TrimSpace(repoDir) == "" {
		return
	}
	prefix := filepath.Clean(repoDir) + "\x00"
	c.mu.Lock()
	defer c.mu.Unlock()
	nextOrder := c.order[:0]
	for _, k := range c.order {
		if strings.HasPrefix(k, prefix) {
			delete(c.entries, k)
		} else {
			nextOrder = append(nextOrder, k)
		}
	}
	c.order = nextOrder
}

func diffCacheScopeKey(relPrefix, diffTarget string, nestedPrefixes map[string]struct{}) string {
	if len(nestedPrefixes) == 0 {
		return relPrefix + "\x00" + diffTarget
	}
	list := make([]string, 0, len(nestedPrefixes))
	for p := range nestedPrefixes {
		list = append(list, p)
	}
	sort.Strings(list)
	return relPrefix + "\x00" + diffTarget + "\x00" + strings.Join(list, "\x1f")
}

func (c *repoDiffCache) get(repoDir, diffScope, fingerprint string) ([]worktreeFileDiff, bool) {
	if fingerprint == "" {
		return nil, false
	}
	key := filepath.Clean(repoDir) + "\x00" + diffScope
	c.mu.RLock()
	entry, ok := c.entries[key]
	c.mu.RUnlock()
	if !ok || entry.fingerprint != fingerprint {
		return nil, false
	}
	out := make([]worktreeFileDiff, len(entry.diffs))
	copy(out, entry.diffs)
	return out, true
}

func (c *repoDiffCache) put(repoDir, diffScope, fingerprint string, diffs []worktreeFileDiff) {
	if fingerprint == "" {
		return
	}
	key := filepath.Clean(repoDir) + "\x00" + diffScope
	cloned := make([]worktreeFileDiff, len(diffs))
	copy(cloned, diffs)

	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.entries[key]; !exists {
		if len(c.order) >= maxCachedRepoDiffs {
			evict := c.order[0]
			c.order = c.order[1:]
			delete(c.entries, evict)
		}
		c.order = append(c.order, key)
	}
	c.entries[key] = cachedRepoDiffEntry{
		fingerprint: fingerprint,
		diffs:       cloned,
	}
}

func (c *repoDiffCache) invalidate(repoDir string) {
	invalidateDiscoveredRepos(repoDir)
	c.invalidateEntries(repoDir)
}

func (c *repoDiffCache) invalidateEntries(repoDir string) {
	globalRepoStatusCache.invalidate(repoDir)
	if strings.TrimSpace(repoDir) == "" {
		return
	}
	prefix := filepath.Clean(repoDir) + "\x00"
	c.mu.Lock()
	defer c.mu.Unlock()
	nextOrder := c.order[:0]
	for _, k := range c.order {
		if strings.HasPrefix(k, prefix) {
			delete(c.entries, k)
		} else {
			nextOrder = append(nextOrder, k)
		}
	}
	c.order = nextOrder
}
