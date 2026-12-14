package sandbox

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

var bwrapSkipWalkDirs = map[string]bool{
	"node_modules": true,
	".venv":        true,
	"venv":         true,
	"__pycache__":  true,
	"target":       true,
	".next":        true,
	".nuxt":        true,
	".turbo":       true,
}

// bwrapProtectedParents are system root directories that must never be replaced
// with a tmpfs masked parent view.
var bwrapProtectedParents = map[string]bool{
	"/":                true,
	"/bin":             true,
	"/boot":            true,
	"/dev":             true,
	"/etc":             true,
	"/home":            true,
	"/lib":             true,
	"/lib64":           true,
	"/opt":             true,
	"/private":         true,
	"/private/etc":     true,
	"/private/tmp":     true,
	"/private/var":     true,
	"/private/var/run": true,
	"/proc":            true,
	"/run":             true,
	"/sbin":            true,
	"/sys":             true,
	"/tmp":             true,
	"/usr":             true,
	"/Users":           true,
	"/var":             true,
	"/var/run":         true,
}

type maskedParentPlan struct {
	parent         string
	blockedEntries map[string]bool
}

// discoverWritableTreeMatches scans all writable workspace roots (plus a
// shallow scan of ~/.hoxi/sandbox and immediate temp entries) so large package
// caches (~/.cache, ~/.npm, ~/go/pkg) are never crawled at launch time.
func discoverWritableTreeMatches(
	allowWrite []string,
	restrictions []resolvedWriteRestriction,
	denyNames map[string]bool,
	exemptions []string,
	denyReadRegex []*regexp.Regexp,
	denyWriteRegex []*regexp.Regexp,
) (readMatches, writeMatches []PathRule) {
	if len(denyNames) == 0 && len(denyReadRegex) == 0 && len(denyWriteRegex) == 0 {
		return nil, nil
	}
	skipRoots := make(map[string]bool)
	for _, dir := range append(buildCacheDirs(), os.TempDir(), "/tmp", "/private/tmp", "/private/var/folders") {
		if strings.TrimSpace(dir) != "" {
			skipRoots[resolvePathSymlinks(filepath.Clean(dir))] = true
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		home = resolvePathSymlinks(home)
		for _, sub := range []string{".claude", ".codex", ".codebuddy", ".qoder", ".gemini", ".antigravity"} {
			skipRoots[filepath.Join(home, sub)] = true
		}
	}
	hoxiHome := ""
	if h := strings.TrimSpace(hoxipaths.Home()); h != "" {
		hoxiHome = resolvePathSymlinks(h)
		skipRoots[hoxiHome] = true
		skipRoots[filepath.Join(hoxiHome, "runtime")] = true
		skipRoots[filepath.Join(hoxiHome, "sandbox")] = true
	}

	var walkRoots []string
	for _, wr := range restrictions {
		walkRoots = append(walkRoots, wr.allowWrite...)
	}
	for _, root := range allowWrite {
		if skipRoots[root] || isCoveredByWriteRestriction(root, restrictions) {
			continue
		}
		walkRoots = append(walkRoots, root)
	}
	for _, root := range dedupeStrings(walkRoots) {
		if skipRoots[root] {
			continue
		}
		st, err := os.Stat(root)
		if err != nil {
			continue
		}
		if !st.IsDir() {
			matchRulePath(root, false, denyNames, exemptions, denyReadRegex, denyWriteRegex, &readMatches, &writeMatches)
			continue
		}
		if matchRulePath(root, true, denyNames, exemptions, denyReadRegex, denyWriteRegex, &readMatches, &writeMatches) {
			continue
		}
		if filepath.Base(root) == ".git" {
			continue
		}
		walkSingleRoot(root, bwrapMaxWalkDepth, denyNames, exemptions, denyReadRegex, denyWriteRegex, &readMatches, &writeMatches)
	}

	// Shallow scan of ~/.hoxi/sandbox when ~/.hoxi or ~/.hoxi/sandbox is writable
	// (covers gemini-home-* / gemini-settings-* / session-mcp-* regex rules).
	if hoxiHome != "" && len(denyWriteRegex) > 0 {
		sandboxDir := filepath.Join(hoxiHome, "sandbox")
		if isEffectiveWritable(sandboxDir, allowWrite, restrictions) {
			if st, err := os.Stat(sandboxDir); err == nil && st.IsDir() {
				walkSingleRoot(sandboxDir, 3, nil, nil, nil, denyWriteRegex, &readMatches, &writeMatches)
			}
		}
	}

	// Scan immediate top-level entries of writable temp roots for
	// hoxi-opencode-plugin-* matches without recursing into shared /tmp.
	if len(denyWriteRegex) > 0 {
		for _, t := range dedupeStrings([]string{os.TempDir(), "/tmp"}) {
			t = resolvePathSymlinks(filepath.Clean(t))
			if !isEffectiveWritable(t, allowWrite, restrictions) {
				continue
			}
			entries, err := os.ReadDir(t)
			if err != nil {
				continue
			}
			for _, e := range entries {
				full := filepath.Join(t, e.Name())
				if matchesAnyRegex(full, denyWriteRegex) {
					kind := PathLiteral
					if e.IsDir() {
						kind = PathSubtree
					}
					writeMatches = append(writeMatches, PathRule{Path: full, Kind: kind})
				}
			}
		}
	}
	return readMatches, writeMatches
}

func matchRulePath(
	p string,
	isDir bool,
	denyNames map[string]bool,
	exemptions []string,
	denyReadRegex []*regexp.Regexp,
	denyWriteRegex []*regexp.Regexp,
	readMatches *[]PathRule,
	writeMatches *[]PathRule,
) bool {
	kind := PathLiteral
	if isDir {
		kind = PathSubtree
	}
	if matchesReadRegex(p, isDir, denyReadRegex) {
		*readMatches = append(*readMatches, PathRule{Path: p, Kind: kind})
		return true
	}
	if denyNames[filepath.Base(p)] && !isPathWithinAny(p, exemptions) {
		*writeMatches = append(*writeMatches, PathRule{Path: p, Kind: kind})
		return true
	}
	if matchesAnyRegex(p, denyWriteRegex) {
		*writeMatches = append(*writeMatches, PathRule{Path: p, Kind: kind})
		return true
	}
	return false
}

// resolveDiscoveredRules resolves symlinked paths returned by workspace walking
// to their real canonical targets before masked-parent planning and mount
// generation. Dangling symlinks and symlinks resolving into virtual/system
// pseudo-filesystems (/proc, /sys, /dev) or protected ancestor directories are
// skipped so bwrap never crashes following a symlink into a masked/unmounted
// destination.
func resolveDiscoveredRules(rules []PathRule, allowWrite []string) []PathRule {
	if len(rules) == 0 {
		return nil
	}
	out := make([]PathRule, 0, len(rules))
	for _, rule := range rules {
		target, isDir, ok := resolveBwrapMountTarget(rule.Path, allowWrite)
		if !ok {
			continue
		}
		kind := PathLiteral
		if isDir {
			kind = PathSubtree
		}
		out = append(out, PathRule{Path: target, Kind: kind})
	}
	return out
}

func resolveBwrapMountTarget(p string, allowWrite []string) (target string, isDir bool, ok bool) {
	lst, err := os.Lstat(p)
	if err != nil {
		return "", false, false
	}
	target = p
	info := lst
	isSymlink := lst.Mode()&os.ModeSymlink != 0
	if isSymlink {
		resolved, rErr := filepath.EvalSymlinks(p)
		if rErr != nil {
			return "", false, false
		}
		st, sErr := os.Stat(resolved)
		if sErr != nil {
			return "", false, false
		}
		target = filepath.Clean(resolved)
		info = st
	}
	if isUnsafeBwrapMountTarget(target, info.IsDir(), isSymlink, allowWrite) {
		return "", false, false
	}
	return target, info.IsDir(), true
}

func isUnsafeBwrapMountTarget(target string, isDir, fromSymlink bool, allowWrite []string) bool {
	if target == "" || target == "/" ||
		isPathWithinDir("/proc", target) ||
		isPathWithinDir("/sys", target) ||
		isPathWithinDir("/dev", target) {
		return true
	}
	if isDir && fromSymlink {
		if bwrapProtectedParents[target] {
			return true
		}
		for _, aw := range allowWrite {
			if isPathWithinDir(target, aw) {
				return true
			}
		}
	}
	return false
}

func walkSingleRoot(
	root string,
	maxDepth int,
	denyNames map[string]bool,
	exemptions []string,
	denyReadRegex []*regexp.Regexp,
	denyWriteRegex []*regexp.Regexp,
	readMatches *[]PathRule,
	writeMatches *[]PathRule,
) {
	visited := 0
	rootDepth := pathDepth(root)
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return nil
		}
		visited++
		if visited > bwrapMaxWalkEntries {
			return fs.SkipAll
		}
		name := d.Name()
		isDir := d.IsDir()
		kind := PathLiteral
		if isDir {
			kind = PathSubtree
		}
		if matchesReadRegex(p, isDir, denyReadRegex) {
			*readMatches = append(*readMatches, PathRule{Path: p, Kind: kind})
			if isDir {
				return filepath.SkipDir
			}
			return nil
		}
		if denyNames[name] && !isPathWithinAny(p, exemptions) {
			*writeMatches = append(*writeMatches, PathRule{Path: p, Kind: kind})
			if isDir {
				return filepath.SkipDir
			}
			return nil
		}
		if isDir && name == ".git" {
			return filepath.SkipDir
		}
		if matchesAnyRegex(p, denyWriteRegex) {
			*writeMatches = append(*writeMatches, PathRule{Path: p, Kind: kind})
			if isDir {
				return filepath.SkipDir
			}
			return nil
		}
		if isDir && (pathDepth(p)-rootDepth >= maxDepth || bwrapSkipWalkDirs[name]) {
			return filepath.SkipDir
		}
		return nil
	})
}

func matchesReadRegex(p string, isDir bool, rules []*regexp.Regexp) bool {
	// A Python environment directory is not a dotenv file. Continue the
	// walk so individual secret files inside it are still masked.
	if isDir && filepath.Base(p) == ".env" {
		for _, re := range rules {
			if !strings.HasSuffix(re.String(), `/(.*/)?\.env(\.(local|production|development))?$`) && re.MatchString(p) {
				return true
			}
		}
		return false
	}
	return matchesAnyRegex(p, rules)
}

func planMaskedParents(denyRead []PathRule, allowWrite []string, restrictions []resolvedWriteRestriction) []maskedParentPlan {
	byParent := make(map[string]map[string]bool)
	for _, rule := range denyRead {
		if _, err := os.Lstat(rule.Path); err == nil {
			continue
		}
		parent, childName := nearestExistingAncestorDir(rule.Path)
		if parent == "" || childName == "" || bwrapProtectedParents[parent] {
			continue
		}
		if isEffectiveWritable(parent, allowWrite, restrictions) {
			continue
		}
		entries, err := os.ReadDir(parent)
		if err != nil || len(entries) > bwrapMaxMaskedSiblings {
			continue
		}
		if byParent[parent] == nil {
			byParent[parent] = make(map[string]bool)
		}
		byParent[parent][childName] = true
	}
	if len(byParent) == 0 {
		return nil
	}
	parents := make([]string, 0, len(byParent))
	for parent := range byParent {
		parents = append(parents, parent)
	}
	parents = sortPathsByDepth(parents)
	plans := make([]maskedParentPlan, 0, len(parents))
	for _, parent := range parents {
		plans = append(plans, maskedParentPlan{parent: parent, blockedEntries: byParent[parent]})
	}
	return plans
}

func renderMaskedParentArgs(plan maskedParentPlan, denyRead []PathRule) ([]string, []string, error) {
	entries, err := os.ReadDir(plan.parent)
	if err != nil {
		return nil, nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	args := []string{"--tmpfs", plan.parent}
	var omitted []string
	for _, entry := range entries {
		name := entry.Name()
		full := filepath.Join(plan.parent, name)
		if plan.blockedEntries[name] || isDeniedByConcreteRules(full, denyRead) {
			omitted = append(omitted, full)
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			if resolved, rErr := filepath.EvalSymlinks(full); rErr == nil && isDeniedByConcreteRules(resolved, denyRead) {
				omitted = append(omitted, full)
				continue
			}
			target, lErr := os.Readlink(full)
			if lErr != nil {
				continue
			}
			args = append(args, "--symlink", target, full)
			continue
		}
		args = append(args, "--ro-bind", full, full)
	}
	args = append(args, "--remount-ro", plan.parent)
	return args, omitted, nil
}

func collectPinnedAncestors(
	roPins []string,
	denyReadPaths []string,
	boundRW map[string]bool,
	roPinSeen map[string]bool,
	denyReadSeen map[string]bool,
	allowWrite []string,
	restrictions []resolvedWriteRestriction,
) []string {
	seen := make(map[string]bool)
	var out []string
	visit := func(child string) {
		if !isEffectiveWritable(child, allowWrite, restrictions) {
			return
		}
		for cur := filepath.Dir(child); cur != "" && cur != "/"; cur = filepath.Dir(cur) {
			if !isEffectiveWritable(cur, allowWrite, restrictions) {
				break
			}
			if boundRW[cur] {
				break
			}
			if !seen[cur] && !roPinSeen[cur] && !denyReadSeen[cur] {
				if st, err := os.Lstat(cur); err == nil && st.Mode().IsDir() {
					seen[cur] = true
					out = append(out, cur)
				}
			}
			if filepath.Dir(cur) == cur {
				break
			}
		}
	}
	for _, p := range roPins {
		visit(p)
	}
	for _, p := range denyReadPaths {
		visit(p)
	}
	return out
}

func nearestExistingAncestorDir(target string) (parent, blockedChild string) {
	cur := filepath.Clean(target)
	for {
		dir := filepath.Dir(cur)
		base := filepath.Base(cur)
		if dir == cur || base == "" || base == "." || base == string(filepath.Separator) {
			return "", ""
		}
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			return dir, base
		}
		cur = dir
	}
}

func isCoveredByWriteRestriction(target string, restrictions []resolvedWriteRestriction) bool {
	for _, wr := range restrictions {
		if isPathWithinDir(wr.root, target) {
			return true
		}
	}
	return false
}

func isEffectiveWritable(target string, allowWrite []string, restrictions []resolvedWriteRestriction) bool {
	writable := false
	for _, root := range allowWrite {
		if isPathWithinDir(root, target) {
			writable = true
			break
		}
	}
	if !writable {
		return false
	}
	for _, wr := range restrictions {
		if isPathWithinDir(wr.root, target) {
			allowed := false
			for _, sub := range wr.allowWrite {
				if isPathWithinDir(sub, target) {
					allowed = true
					break
				}
			}
			if !allowed {
				return false
			}
		}
	}
	return true
}

func isDeniedByConcreteRules(target string, rules []PathRule) bool {
	for _, rule := range rules {
		if rule.Kind == PathLiteral {
			if target == rule.Path {
				return true
			}
			continue
		}
		if isPathWithinDir(rule.Path, target) {
			return true
		}
	}
	return false
}

func isPathWithinAny(target string, roots []string) bool {
	for _, root := range roots {
		if isPathWithinDir(root, target) {
			return true
		}
	}
	return false
}

func isUnderAnyPath(target string, roots map[string]bool) bool {
	for root := range roots {
		if isPathWithinDir(root, target) {
			return true
		}
	}
	return false
}

func matchesAnyRegex(target string, regexes []*regexp.Regexp) bool {
	for _, re := range regexes {
		if re.MatchString(target) {
			return true
		}
	}
	return false
}

func pathDepth(p string) int {
	clean := filepath.Clean(p)
	if clean == "/" {
		return 0
	}
	return strings.Count(filepath.ToSlash(strings.TrimPrefix(clean, "/")), "/") + 1
}

func comparePathDepth(a, b string) int {
	da, db := pathDepth(a), pathDepth(b)
	if da != db {
		if da < db {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

func sortPathsByDepth(paths []string) []string {
	out := dedupeStrings(paths)
	sort.Slice(out, func(i, j int) bool { return comparePathDepth(out[i], out[j]) < 0 })
	return out
}

func dedupeStrings(items []string) []string {
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}
