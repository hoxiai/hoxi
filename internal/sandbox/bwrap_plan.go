package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	bwrapPlanVersion       = 1
	bwrapMaxWalkDepth      = 10
	bwrapMaxWalkEntries    = 10000
	bwrapMaxMaskedSiblings = 1024
)

// BwrapPlan is the serialized on-demand bubblewrap argument specification stored
// on disk on Linux so Hoxi can verify its SHA-256 digest before execution.
type BwrapPlan struct {
	Version int      `json:"version"`
	Args    []string `json:"args"`
}

// BuildBwrapArgs compiles a platform-independent Profile into Linux bubblewrap
// (bwrap) arguments (excluding the trailing "-- <bin> <args...>").
//
// Mount ordering guarantees:
//  1. Base read-only rootfs (--ro-bind / / --proc /proc --dev /dev) and
//     namespace isolation (--die-with-parent --new-session --unshare-pid, plus
//     --unshare-net for deny/local network modes).
//  2. Masked parent views for missing DenyRead/DenySockets paths under
//     read-only ancestors (--tmpfs <parent>, re-bind existing non-denied
//     siblings, --remount-ro <parent>) so credentials created later on the host
//     cannot become visible inside the sandbox.
//  3. AllowWrite paths bound read-write shallowest-first (skipping subpaths
//     managed by WriteRestrictions).
//  4. WriteRestrictions re-pin their root read-only and re-bind only their
//     explicitly allowed subtrees read-write.
//  5. DenyWrite paths (concrete rules, discovered DenyNames, and discovered
//     workspace regex matches) re-pinned read-only (--ro-bind).
//  6. Remaining existing DenyRead/DenySockets paths masked (--tmpfs +
//     --remount-ro for directories, --ro-bind /dev/null for files/sockets).
//
// Semantic limits relative to macOS Seatbelt: bwrap enforces mount namespaces
// rather than per-syscall path regex filters, so it protects all existing files
// matching workspace regex/name rules and all missing concrete credential paths
// under read-only ancestors, while relying on Hoxi's approval plane for newly
// created nested secret filenames and noexec enforcement.
func BuildBwrapArgs(profile Profile) ([]string, error) {
	if len(profile.Filesystem.AllowWrite) == 0 {
		return nil, errors.New("sandbox profile requires at least one writable path")
	}
	mode := profile.Network.Mode
	if mode == "" {
		mode = NetworkDeny
	}
	switch mode {
	case NetworkAllow, NetworkDeny, NetworkLocal:
	default:
		return nil, fmt.Errorf("unsupported sandbox network mode: %s", mode)
	}

	allowWrite, err := collectExistingWritablePaths(profile.Filesystem.AllowWrite)
	if err != nil {
		return nil, err
	}
	if len(allowWrite) == 0 {
		return nil, errors.New("sandbox profile has no existing writable paths")
	}
	writeRestrictions, err := collectWriteRestrictions(profile.Filesystem.WriteRestrictions)
	if err != nil {
		return nil, err
	}
	denyReadConcrete, denyReadRegex, err := splitConcreteAndRegexRules(
		append(append([]PathRule(nil), profile.Filesystem.DenyRead...), profile.Network.DenySockets...),
	)
	if err != nil {
		return nil, err
	}
	denyWriteConcrete, denyWriteRegex, err := splitConcreteAndRegexRules(profile.Filesystem.DenyWrite)
	if err != nil {
		return nil, err
	}
	exemptions := collectConcreteSubtrees(profile.Filesystem.NameDenyExemptions)
	denyNames := make(map[string]bool, len(profile.Filesystem.DenyNames))
	for _, name := range profile.Filesystem.DenyNames {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			denyNames[trimmed] = true
		}
	}

	discoveredDenyRead, discoveredDenyWrite := discoverWritableTreeMatches(
		allowWrite,
		writeRestrictions,
		denyNames,
		exemptions,
		denyReadRegex,
		denyWriteRegex,
	)
	discoveredDenyRead = resolveDiscoveredRules(discoveredDenyRead, allowWrite)
	discoveredDenyWrite = resolveDiscoveredRules(discoveredDenyWrite, allowWrite)
	execMasks, err := bwrapExecutableMasks(profile)
	if err != nil {
		return nil, err
	}
	allDenyRead := mergeConcreteRules(denyReadConcrete, append(discoveredDenyRead, execMasks...))
	allDenyWrite := mergeConcreteRules(denyWriteConcrete, discoveredDenyWrite)
	maskedParents := planMaskedParents(allDenyRead, allowWrite, writeRestrictions)

	if view := profile.partition; view != nil && view.listenPort != 0 && (mode == NetworkDeny || mode == NetworkLocal) {
		return nil, errors.New("bubblewrap cannot expose a single host loopback listener port under isolated network mode")
	}
	args := []string{"--die-with-parent", "--new-session", "--unshare-pid"}
	if mode == NetworkDeny || mode == NetworkLocal {
		// In NetworkLocal, --unshare-net gives the sandbox an isolated netns
		// with a private lo interface: local servers started inside the sandbox
		// work while host ports, proxies, and external networks stay unreachable.
		args = append(args, "--unshare-net")
	}
	args = append(args, "--ro-bind", "/", "/", "--proc", "/proc", "--dev", "/dev")
	if mode == NetworkLocal && profile.partition == nil {
		args = append(args, "--tmpfs", "/tmp", "--setenv", "TMPDIR", "/tmp")
	}

	// A bind replaces all mounts below it. Emit every tree in ancestor order,
	// including masked views beneath read-only checkout and state roots.
	mounts := make(map[string][]string)
	omittedSubtrees := make(map[string]bool)
	for _, mp := range maskedParents {
		if isUnderAnyPath(mp.parent, omittedSubtrees) {
			continue
		}
		mpArgs, omitted, err := renderMaskedParentArgs(mp, allDenyRead)
		if err != nil {
			return nil, fmt.Errorf("mask protected directory: %w", err)
		}
		mounts[mp.parent] = mpArgs
		for _, p := range omitted {
			omittedSubtrees[p] = true
		}
	}

	// Hide even future siblings. The ordinary AllowWrite bind below exposes
	// only the selected leaf, before applying nested credential masks.
	if view := profile.partition; view != nil {
		mounts[view.root] = []string{"--tmpfs", view.root, "--dir", view.leaf, "--remount-ro", view.root}
	}
	// Collect grants before emitting mounts. An ancestor pin mounted after a
	// read-only checkout would replace the entire subtree with a writable view.
	boundRW := make(map[string]bool)
	for _, p := range allowWrite {
		if isDeniedByConcreteRules(p, allDenyRead) || isDeniedByConcreteRules(p, allDenyWrite) || isUnderAnyPath(p, omittedSubtrees) {
			continue
		}
		if isCoveredByWriteRestriction(p, writeRestrictions) {
			continue
		}
		mounts[p] = []string{"--bind", p, p}
		boundRW[p] = true
	}

	for _, wr := range writeRestrictions {
		if isUnderAnyPath(wr.root, omittedSubtrees) {
			continue
		}
		if _, err := os.Stat(wr.root); err != nil {
			continue
		}
		if mounts[wr.root] == nil {
			mounts[wr.root] = []string{"--ro-bind", wr.root, wr.root}
		}
		for _, allowed := range sortPathsByDepth(wr.allowWrite) {
			if !isPathWithinDir(wr.root, allowed) || !isEffectiveWritable(allowed, allowWrite, writeRestrictions) ||
				isDeniedByConcreteRules(allowed, allDenyRead) || isDeniedByConcreteRules(allowed, allDenyWrite) || isUnderAnyPath(allowed, omittedSubtrees) {
				continue
			}
			if _, err := os.Stat(allowed); err != nil {
				continue
			}
			mounts[allowed] = []string{"--bind", allowed, allowed}
			boundRW[allowed] = true
		}
	}

	// Collect existing DenyWrite targets inside writable trees and existing
	// DenyRead targets not already omitted from a read-only masked parent.
	// Symlinks are resolved to their real canonical targets so bwrap never
	// fails trying to mount onto a symlink whose destination was omitted or
	// masked inside a read-only tmpfs.
	var roPins []string
	roPinSeen := make(map[string]bool)
	for _, rule := range allDenyWrite {
		p, _, ok := resolveBwrapMountTarget(rule.Path, allowWrite)
		if !ok || roPinSeen[p] || isDeniedByConcreteRules(p, allDenyRead) || isUnderAnyPath(p, omittedSubtrees) {
			continue
		}
		if !isEffectiveWritable(p, allowWrite, writeRestrictions) {
			continue
		}
		roPinSeen[p] = true
		roPins = append(roPins, p)
	}

	var denyReadPaths []string
	denyReadSeen := make(map[string]bool)
	denyReadIsDir := make(map[string]bool)
	for _, rule := range allDenyRead {
		p, isDir, ok := resolveBwrapMountTarget(rule.Path, allowWrite)
		if !ok || denyReadSeen[p] || isUnderAnyPath(p, omittedSubtrees) {
			continue
		}
		denyReadSeen[p] = true
		denyReadIsDir[p] = isDir
		denyReadPaths = append(denyReadPaths, p)
	}

	// Pin every writable intermediate ancestor between a writable root and a
	// protected/masked child mount as its own bind mountpoint so a sandboxed
	// command cannot rename an intermediate parent directory (e.g. `mv sub old`)
	// to move the protected mount aside and recreate the path writable.
	pinnedAncestors := collectPinnedAncestors(roPins, denyReadPaths, boundRW, roPinSeen, denyReadSeen, allowWrite, writeRestrictions)
	for _, dir := range pinnedAncestors {
		if mounts[dir] == nil && !isDeniedByConcreteRules(dir, allDenyWrite) && !isUnderAnyPath(dir, omittedSubtrees) {
			mounts[dir] = []string{"--bind", dir, dir}
		}
	}
	for _, p := range roPins {
		if mounts[p] == nil || mounts[p][0] == "--bind" {
			mounts[p] = []string{"--ro-bind", p, p}
		}
	}
	paths := make([]string, 0, len(mounts))
	for path := range mounts {
		paths = append(paths, path)
	}
	for _, path := range sortPathsByDepth(paths) {
		args = append(args, mounts[path]...)
	}

	// Mask existing DenyRead / DenySockets paths.
	maskedDirs := make(map[string]bool)
	for _, p := range sortPathsByDepth(denyReadPaths) {
		if isUnderAnyPath(p, maskedDirs) {
			continue
		}
		if denyReadIsDir[p] {
			args = append(args, "--tmpfs", p, "--remount-ro", p)
			maskedDirs[p] = true
			continue
		}
		args = append(args, "--ro-bind", "/dev/null", p)
	}
	return args, nil
}

// RenderBwrapPlanJSON builds and serializes a deterministic BwrapPlan JSON
// document for on-demand profile storage.
func RenderBwrapPlanJSON(profile Profile) (string, error) {
	args, err := BuildBwrapArgs(profile)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(BwrapPlan{Version: bwrapPlanVersion, Args: args})
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// ParseBwrapPlanJSON validates and decodes a stored BwrapPlan JSON document.
func ParseBwrapPlanJSON(raw []byte) (BwrapPlan, error) {
	var plan BwrapPlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		return BwrapPlan{}, fmt.Errorf("invalid bwrap sandbox profile: %w", err)
	}
	if plan.Version != bwrapPlanVersion || len(plan.Args) == 0 {
		return BwrapPlan{}, errors.New("unsupported or empty bwrap sandbox profile")
	}
	for _, arg := range plan.Args {
		if strings.ContainsRune(arg, 0) {
			return BwrapPlan{}, errors.New("bwrap sandbox profile contains NUL byte")
		}
	}
	return plan, nil
}

type resolvedWriteRestriction struct {
	root       string
	allowWrite []string
}

func validateConcretePath(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", errors.New("sandbox path is empty")
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("sandbox path contains a control character: %q", p)
		}
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("sandbox path must be absolute: %q", p)
	}
	return resolvePathSymlinks(filepath.Clean(p)), nil
}

func collectExistingWritablePaths(rules []PathRule) ([]string, error) {
	var out []string
	seen := make(map[string]bool)
	for _, rule := range rules {
		if rule.Kind == PathRegex {
			continue
		}
		p, err := validateConcretePath(rule.Path)
		if err != nil {
			return nil, err
		}
		if p == "/" || p == "/dev" || p == "/proc" || p == "/sys" || seen[p] {
			continue
		}
		if _, err := os.Stat(p); err != nil {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out, nil
}

func collectWriteRestrictions(restrictions []WriteScopeRestriction) ([]resolvedWriteRestriction, error) {
	var out []resolvedWriteRestriction
	for _, r := range restrictions {
		if r.Root.Kind == PathRegex {
			continue
		}
		root, err := validateConcretePath(r.Root.Path)
		if err != nil {
			return nil, err
		}
		var allowed []string
		seen := make(map[string]bool)
		for _, a := range r.AllowWrite {
			if a.Kind == PathRegex {
				continue
			}
			ap, err := validateConcretePath(a.Path)
			if err != nil {
				return nil, err
			}
			if !seen[ap] {
				seen[ap] = true
				allowed = append(allowed, ap)
			}
		}
		out = append(out, resolvedWriteRestriction{root: root, allowWrite: allowed})
	}
	return out, nil
}

func splitConcreteAndRegexRules(rules []PathRule) ([]PathRule, []*regexp.Regexp, error) {
	var concrete []PathRule
	var regexes []*regexp.Regexp
	seenConcrete := make(map[string]int)
	seenRegex := make(map[string]bool)
	for _, rule := range rules {
		if rule.Kind == PathRegex {
			pat := strings.TrimSpace(rule.Path)
			if pat == "" || strings.ContainsAny(pat, "\"\n\r\x00") {
				return nil, nil, errors.New("sandbox path regex is empty or unquotable")
			}
			if seenRegex[pat] {
				continue
			}
			re, err := regexp.Compile(pat)
			if err != nil {
				return nil, nil, fmt.Errorf("invalid sandbox path regex %q: %w", pat, err)
			}
			seenRegex[pat] = true
			regexes = append(regexes, re)
			continue
		}
		p, err := validateConcretePath(rule.Path)
		if err != nil {
			return nil, nil, err
		}
		kind := rule.Kind
		if kind == "" {
			kind = PathSubtree
		}
		if idx, exists := seenConcrete[p]; exists {
			if kind == PathSubtree {
				concrete[idx].Kind = PathSubtree
			}
			continue
		}
		seenConcrete[p] = len(concrete)
		concrete = append(concrete, PathRule{Path: p, Kind: kind})
	}
	return concrete, regexes, nil
}

func collectConcreteSubtrees(rules []PathRule) []string {
	var out []string
	seen := make(map[string]bool)
	for _, r := range rules {
		if r.Kind == PathRegex {
			continue
		}
		p, err := validateConcretePath(r.Path)
		if err != nil || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

func mergeConcreteRules(base, extra []PathRule) []PathRule {
	out := make([]PathRule, 0, len(base)+len(extra))
	seen := make(map[string]int, len(base)+len(extra))
	add := func(rule PathRule) {
		kind := rule.Kind
		if kind == "" {
			kind = PathSubtree
		}
		if idx, ok := seen[rule.Path]; ok {
			if kind == PathSubtree {
				out[idx].Kind = PathSubtree
			}
			return
		}
		seen[rule.Path] = len(out)
		out = append(out, PathRule{Path: rule.Path, Kind: kind})
	}
	for _, r := range base {
		add(r)
	}
	for _, r := range extra {
		add(r)
	}
	return out
}
