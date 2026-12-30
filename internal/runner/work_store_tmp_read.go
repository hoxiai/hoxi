package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

func workStoreHash(storeID string) string {
	sum := sha256.Sum256([]byte(storeID))
	return hex.EncodeToString(sum[:])
}

func isValidBoundWorkStoreID(raw string) bool {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return false
	}
	if strings.EqualFold(raw, "unbound") {
		return false
	}
	if strings.Contains(raw, "..") || strings.ContainsAny(raw, `/\`) {
		return false
	}
	return autonomyScopeIDRe.MatchString(raw)
}

func isBoundWorkStoreTmpReadTool(tool string) bool {
	switch strings.ToLower(strings.TrimSpace(tool)) {
	case "read_file", "view_file", "read", "read_many_files", "notebookread":
		return true
	default:
		return false
	}
}

// sessionBoundWorkStore resolves the single authoritative Work App (appId, storeId)
// currently bound to rec's session via either explicit SessionAutonomyScope,
// extension-mounted work-local-<appId> MCP config, or sanitized SessionBundleSpec
// metadata. Unbound, archived, isolated, or ambiguous multi-app sessions fail closed.
func (s *Service) sessionBoundWorkStore(rec SessionRecord) (appID, storeID string, ok bool) {
	if s == nil {
		return "", "", false
	}
	sid := strings.TrimSpace(rec.ID)
	if sid == "" || rec.ArchivedAt > 0 || s.IsSessionRuntimeIsolated(sid) {
		return "", "", false
	}

	if scope, bound := s.SessionAutonomyScope(sid); bound {
		validApp, err := hoxipaths.ValidateWorkAppID(strings.TrimSpace(scope.AppID))
		validStore := strings.TrimSpace(scope.StoreID)
		if err == nil && isValidBoundWorkStoreID(validStore) {
			return validApp, validStore, true
		}
		return "", "", false
	}

	baseDir := firstNonEmptyStr(strings.TrimSpace(rec.WorktreePath), strings.TrimSpace(rec.ProjectDir))
	if servers := s.resolveSessionMCPServers(sid, baseDir); len(servers) > 0 {
		names := make([]string, 0, len(servers))
		for name := range servers {
			names = append(names, name)
		}
		sort.Strings(names)
		var foundApp, foundStore string
		matches := 0
		for _, name := range names {
			if !strings.HasPrefix(name, "work-local-") {
				continue
			}
			cfg, isMap := servers[name].(map[string]any)
			if !isMap || len(cfg) == 0 {
				continue
			}
			if enabled, has := cfg["enabled"].(bool); has && !enabled {
				continue
			}
			if disabled, has := cfg["disabled"].(bool); has && disabled {
				continue
			}
			rawApp := strings.TrimSpace(strings.TrimPrefix(name, "work-local-"))
			rawStore := ""
			if rawURL, _ := cfg["url"].(string); strings.TrimSpace(rawURL) != "" {
				u, err := url.Parse(strings.TrimSpace(rawURL))
				if err != nil {
					return "", "", false
				}
				if qSess := strings.TrimSpace(u.Query().Get("sessionID")); qSess != "" && qSess != sid {
					return "", "", false
				}
				rawStore = strings.TrimSpace(u.Query().Get("storeId"))
			}
			if rawStore == "" {
				if envMap := extractStringMap(cfg["environment"]); len(envMap) > 0 {
					rawStore = strings.TrimSpace(envMap["HOXI_WORK_STORE_ID"])
				}
			}
			if rawStore == "" {
				if envMap := extractStringMap(cfg["env"]); len(envMap) > 0 {
					rawStore = strings.TrimSpace(envMap["HOXI_WORK_STORE_ID"])
				}
			}
			matches++
			if matches > 1 {
				return "", "", false
			}
			foundApp = rawApp
			foundStore = rawStore
		}
		if matches == 1 {
			validApp, err := hoxipaths.ValidateWorkAppID(foundApp)
			if err == nil && isValidBoundWorkStoreID(foundStore) {
				return validApp, foundStore, true
			}
			return "", "", false
		}
	}

	s.sessionHooks.mu.RLock()
	hasBundle := s.sessionHooks.bundle != nil
	s.sessionHooks.mu.RUnlock()
	if hasBundle {
		if bundle, err := s.ResolveSessionBundle(sid, baseDir); err == nil && len(bundle.ExtraEnv) > 0 {
			validApp, err := hoxipaths.ValidateWorkAppID(strings.TrimSpace(bundle.ExtraEnv["HOXI_WORK_APP_ID"]))
			validStore := strings.TrimSpace(bundle.ExtraEnv["HOXI_WORK_STORE_ID"])
			if err == nil && isValidBoundWorkStoreID(validStore) {
				return validApp, validStore, true
			}
		}
	}
	return "", "", false
}

// boundWorkStoreTmpDir returns the canonical, symlink-free
// ~/.hoxi/work/stores/<appId>/<boundStoreHash>/.hoxi/tmp directory for rec's
// bound Work App store. Every intermediate segment under ~/.hoxi must exist as
// a real (non-symlink) directory.
func (s *Service) boundWorkStoreTmpDir(rec SessionRecord) (string, bool) {
	appID, storeID, ok := s.sessionBoundWorkStore(rec)
	if !ok {
		return "", false
	}
	rawHome := strings.TrimSpace(hoxipaths.Home())
	if rawHome == "" || !filepath.IsAbs(rawHome) {
		return "", false
	}
	realHome, err := filepath.EvalSymlinks(filepath.Clean(rawHome))
	if err != nil || realHome == "" {
		return "", false
	}
	cur := filepath.Clean(realHome)
	storeHash := workStoreHash(storeID)
	for _, seg := range []string{
		hoxipaths.WorkDirName,
		hoxipaths.WorkStoresDirName,
		appID,
		storeHash,
		".hoxi",
		"tmp",
	} {
		cur = filepath.Join(cur, seg)
		fi, lErr := os.Lstat(cur)
		if lErr != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			return "", false
		}
	}
	realTmp, err := filepath.EvalSymlinks(cur)
	if err != nil || !isBundleSamePath(cur, realTmp) {
		return "", false
	}
	return filepath.Clean(realTmp), true
}

func isSafeBoundWorkStoreTmpTarget(allowedTmpRoot, rawPath string) bool {
	if allowedTmpRoot == "" {
		return false
	}
	trimmed := strings.TrimSpace(stripAgyFileURLPrefix(rawPath))
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n") {
		return false
	}
	for _, seg := range strings.FieldsFunc(trimmed, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return false
		}
	}
	expanded := trimmed
	if expanded == "~" || strings.HasPrefix(expanded, "~/") || strings.HasPrefix(expanded, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return false
		}
		expanded = filepath.Join(home, strings.TrimLeft(expanded[1:], `/\`))
	} else if strings.HasPrefix(expanded, "~") {
		return false
	}
	if !filepath.IsAbs(expanded) {
		return false
	}

	rawHome := strings.TrimSpace(hoxipaths.Home())
	realHome := resolveExistingAncestors(rawHome)
	canonicalRaw := canonicalizeAboveHoxiHome(expanded, rawHome, realHome)
	if !isBundleStrictSubpath(allowedTmpRoot, canonicalRaw) {
		return false
	}
	relRaw, err := filepath.Rel(allowedTmpRoot, canonicalRaw)
	if err != nil || relRaw == "" || relRaw == "." || relRaw == ".." || strings.HasPrefix(relRaw, ".."+string(filepath.Separator)) {
		return false
	}

	cur := allowedTmpRoot
	for _, seg := range strings.Split(filepath.ToSlash(relRaw), "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		cur = filepath.Join(cur, seg)
		if fi, lErr := os.Lstat(cur); lErr == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				return false
			}
		} else if !os.IsNotExist(lErr) {
			return false
		}
	}

	realTarget, ok := resolvePathWithSymlinks(expanded, 0)
	if !ok || realTarget == "" || !isBundleStrictSubpath(allowedTmpRoot, realTarget) {
		return false
	}
	relReal, err := filepath.Rel(allowedTmpRoot, realTarget)
	if err != nil || relReal == "" || relReal == "." || relReal == ".." || strings.HasPrefix(relReal, ".."+string(filepath.Separator)) {
		return false
	}

	slashRel := filepath.ToSlash(relReal)
	if hoxipaths.IsDeniedDocOrSpreadsheetPath(slashRel) ||
		isSecretFilePath(slashRel) ||
		isSensitiveExternalReadPath(slashRel) ||
		isProtectedRelPath(slashRel) {
		return false
	}
	for _, seg := range strings.Split(slashRel, "/") {
		if seg == "" || seg == "." || seg == ".." || hoxipaths.IsProtectedStateFile(seg) {
			return false
		}
	}
	return true
}

// isReadToolAllowedInBoundWorkStoreTmp reports whether a strict read-only file
// read tool targets files strictly inside rec's bound Work App store
// ~/.hoxi/work/stores/<appId>/<boundStoreHash>/.hoxi/tmp/ subtree (or a safe
// mix of workspace readRoots and that .hoxi/tmp/ subtree for multi-file reads),
// with zero ".." traversal, zero symlink escapes, and no secret/config files.
func (s *Service) isReadToolAllowedInBoundWorkStoreTmp(
	rec SessionRecord,
	baseDir string,
	readRoots []string,
	tool string,
	args map[string]interface{},
) bool {
	if s == nil {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(tool))
	if !isBoundWorkStoreTmpReadTool(lower) || hasRiskySearchSelector(lower, args) {
		return false
	}
	rawPaths := allHookToolPaths(args)
	if len(rawPaths) == 0 {
		return false
	}
	allowedTmpRoot, ok := s.boundWorkStoreTmpDir(rec)
	if !ok {
		return false
	}
	for _, raw := range rawPaths {
		if isSafeBoundWorkStoreTmpTarget(allowedTmpRoot, raw) {
			continue
		}
		if len(readRoots) > 0 {
			resolved := resolveCanonicalReadPath(baseDir, raw)
			if _, inRoot := isResolvedReadPathSafeInRoots(readRoots, raw, resolved); inRoot {
				continue
			}
		}
		return false
	}
	return true
}

func (s *Service) isOpenCodeReadAllowedInBoundWorkStoreTmp(sessionID string, item map[string]interface{}) bool {
	if s == nil || strings.TrimSpace(sessionID) == "" || len(item) == 0 {
		return false
	}
	perm := permissionName(item)
	meta := itemMetadata(item)
	if meta["destructive"] == true || firstString(meta["command"]) != "" {
		return false
	}
	tool := strings.ToLower(strings.TrimSpace(firstString(meta["tool"])))
	if tool == "" && perm == "tool" {
		if pats := stringList(item["patterns"]); len(pats) > 0 {
			tool = strings.ToLower(strings.TrimSpace(pats[0]))
		}
	}
	switch perm {
	case "read":
		// Native OpenCode file-read permission.
	case "tool", "external_directory":
		if !isBoundWorkStoreTmpReadTool(tool) {
			return false
		}
	default:
		return false
	}

	var parsedArgs map[string]interface{}
	if rawArgs, exists := meta["args"]; exists && rawArgs != nil {
		switch v := rawArgs.(type) {
		case map[string]interface{}:
			parsedArgs = v
		case string:
			if strings.TrimSpace(v) != "" {
				var err error
				parsedArgs, err = decodeNativePermissionArgs(json.RawMessage(v))
				if err != nil {
					return false
				}
			}
		default:
			return false
		}
	}
	if hasRiskySearchSelector(tool, parsedArgs) {
		return false
	}

	rec, ok := s.effectiveSessionRecord(sessionID)
	if !ok && s.store != nil {
		rec, ok = s.store.Meta(sessionID)
	}
	if !ok {
		return false
	}
	allowedTmpRoot, ok := s.boundWorkStoreTmpDir(rec)
	if !ok {
		return false
	}

	var targets []string
	addTarget := func(p string) {
		p = strings.TrimSpace(p)
		if p != "" {
			targets = append(targets, p)
		}
	}
	for _, listVal := range []interface{}{item["patterns"], item["pattern"], item["always"]} {
		for _, p := range stringList(listVal) {
			if perm == "tool" && tool != "" && strings.EqualFold(strings.TrimSpace(p), tool) {
				continue
			}
			addTarget(p)
		}
	}
	for _, key := range []string{"filepath", "filePath", "path", "target"} {
		for _, p := range stringList(meta[key]) {
			addTarget(p)
		}
	}
	for _, p := range allHookToolPaths(parsedArgs) {
		addTarget(p)
	}
	if len(targets) == 0 {
		return false
	}
	for _, p := range targets {
		if !isSafeBoundWorkStoreTmpTarget(allowedTmpRoot, p) {
			return false
		}
	}
	return true
}
