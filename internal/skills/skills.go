package skills

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxiconfig"
	"github.com/hoxiai/hoxi/internal/opencode/ocapi"
)

const (
	maxUpstreamSkillBytes = 8 << 20
	builtinLocationToken  = "<built-in>"
	defaultCacheHint      = "Refreshing synchronizes Hoxi with the engine's current catalog. Newly added files on disk may require reloading the workspace."
)

var (
	ErrBadRequest  = errors.New("bad request")
	ErrForbidden   = errors.New("forbidden")
	ErrNotFound    = errors.New("not found")
	ErrUnsupported = errors.New("unsupported runtime")
)

type OpenCodeSkillInfo struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Location    string `json:"location"`
	Content     string `json:"content"`
}

type SkillDescriptor struct {
	Key             string `json:"key"`
	Name            string `json:"name"`
	Description     string `json:"description,omitempty"`
	Runtime         string `json:"runtime"`
	Source          string `json:"source"` // "builtin" | "project" | "user" | "external"
	SourceLabel     string `json:"sourceLabel"`
	CanOpenLocation bool   `json:"canOpenLocation"`
	ContentDigest   string `json:"contentDigest,omitempty"`
	// Exposure is how the model sees the skill: auto, on-demand or unavailable.
	Exposure       string   `json:"exposure"`
	ExposureReason string   `json:"exposureReason,omitempty"`
	MissingTools   []string `json:"missingTools,omitempty"`
}

type SkillDetail struct {
	SkillDescriptor
	Content  string `json:"content"`
	Location string `json:"location,omitempty"`
}

type SkillSelection struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Runtime string `json:"runtime,omitempty"`
}

type ListResponse struct {
	Runtime           string            `json:"runtime"`
	Supported         bool              `json:"supported"`
	Directory         string            `json:"directory"`
	SessionID         string            `json:"sessionID,omitempty"`
	Skills            []SkillDescriptor `json:"skills"`
	UnsupportedReason string            `json:"unsupportedReason,omitempty"`
	CacheHint         string            `json:"cacheHint,omitempty"`
}

type RequestContext struct {
	SessionID       string
	Runtime         string
	Directory       string
	ProjectRoot     string
	AllowedRoots    []string
	ExtraSkillDirs  []string
	ExtraMCPServers []string
	CloudTools      bool // Set by the host, never by project configuration.
	// Surface is "work" for Work workspaces, where Hoxi-managed workflow
	// skills stay in the automatic catalog; anything else is a code project.
	Surface string
}

type ContextResolver func(ctx context.Context, directory, sessionID, requestedRuntime string) (RequestContext, error)

type cachedSkillEntry struct {
	detail       SkillDetail
	resolvedPath string
}

type cachedCatalog struct {
	updatedAt time.Time
	entries   []cachedSkillEntry
}

type Service struct {
	openCode    *ocapi.Client
	resolver    ContextResolver
	marketplace *MarketplaceService

	mu    sync.RWMutex
	cache map[string]cachedCatalog
}

// upstreamSkillTimeout bounds one engine /skill listing.
const upstreamSkillTimeout = 15 * time.Second

func NewService(openCodeURL, password string, resolver ContextResolver) *Service {
	return &Service{
		openCode: ocapi.New(openCodeURL, password),
		resolver: resolver,
		cache:    make(map[string]cachedCatalog),
	}
}

// SetMarketplace attaches the hoxi.ai catalog client. Without it the
// marketplace routes answer 503 and the local catalog keeps working.
func (s *Service) SetMarketplace(m *MarketplaceService) {
	s.marketplace = m
}

func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/hoxi/skills/list", s.handleList)
	mux.HandleFunc("/api/hoxi/skills/detail", s.handleDetail)
	mux.HandleFunc("/api/hoxi/skills/marketplace", s.handleMarketplaceList)
	mux.HandleFunc("/api/hoxi/skills/marketplace/install", s.handleMarketplaceInstall)
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	q := r.URL.Query()
	rawDir := strings.TrimSpace(q.Get("directory"))
	sessionID := strings.TrimSpace(q.Get("sessionID"))
	reqRuntime := strings.TrimSpace(q.Get("runtime"))

	rc, err := s.resolveContext(r.Context(), rawDir, sessionID, reqRuntime)
	if err != nil {
		writeErrorResponse(w, err)
		return
	}

	entries, err := s.loadOpenCodeCatalog(r.Context(), rc, true)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, hoxiconfig.ErrInvalidConfig) {
			status = http.StatusBadRequest
		}
		writeJSONError(w, status, "failed to load skills: "+err.Error())
		return
	}

	descriptors := make([]SkillDescriptor, 0, len(entries))
	for _, e := range entries {
		descriptors = append(descriptors, e.detail.SkillDescriptor)
	}

	writeJSON(w, http.StatusOK, ListResponse{
		Runtime:   rc.Runtime,
		Supported: true,
		Directory: rc.Directory,
		SessionID: rc.SessionID,
		Skills:    descriptors,
		CacheHint: defaultCacheHint,
	})
}

func (s *Service) handleDetail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	q := r.URL.Query()
	key := strings.TrimSpace(q.Get("key"))
	if key == "" || !strings.HasPrefix(key, "skl_") {
		writeJSONError(w, http.StatusBadRequest, "valid skill key is required")
		return
	}
	rawDir := strings.TrimSpace(q.Get("directory"))
	sessionID := strings.TrimSpace(q.Get("sessionID"))
	reqRuntime := strings.TrimSpace(q.Get("runtime"))

	rc, err := s.resolveContext(r.Context(), rawDir, sessionID, reqRuntime)
	if err != nil {
		writeErrorResponse(w, err)
		return
	}
	entries, err := s.loadOpenCodeCatalog(r.Context(), rc, false)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "failed to load skill detail: "+err.Error())
		return
	}
	for _, entry := range entries {
		if entry.detail.Key == key {
			writeJSON(w, http.StatusOK, entry.detail)
			return
		}
	}

	// Retry once against upstream in case the catalog has not been refreshed yet.
	entries, err = s.loadOpenCodeCatalog(r.Context(), rc, true)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "failed to load skill detail: "+err.Error())
		return
	}
	for _, entry := range entries {
		if entry.detail.Key == key {
			writeJSON(w, http.StatusOK, entry.detail)
			return
		}
	}

	writeJSONError(w, http.StatusNotFound, "skill not found in active directory")
}

func (s *Service) handleMarketplaceList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	if s.marketplace == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "skills marketplace is not configured")
		return
	}
	forceRefresh := r.URL.Query().Get("refresh") == "1" || r.URL.Query().Get("refresh") == "true"
	res, err := s.marketplace.List(r.Context(), forceRefresh)
	if err != nil {
		writeErrorResponse(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleMarketplaceInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	if s.marketplace == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "skills marketplace is not configured")
		return
	}
	var body struct {
		Slug      string `json:"slug"`
		Overwrite bool   `json:"overwrite"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	installed, err := s.marketplace.Install(r.Context(), body.Slug, body.Overwrite)
	if err != nil {
		writeErrorResponse(w, err)
		return
	}
	// The engine only rescans on dispose, so the caller is told to refresh.
	s.mu.Lock()
	s.cache = make(map[string]cachedCatalog)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":     true,
		"skill":  installed,
		"reload": true,
	})
}

// ResolveSelection checks that sel.Key and sel.Name match an active skill in the
// session's effective directory and returns its content for inline delivery.
func (s *Service) ResolveSelection(ctx context.Context, directory, sessionID string, sel SkillSelection) (SkillDetail, error) {
	key := strings.TrimSpace(sel.Key)
	name := strings.TrimSpace(sel.Name)
	if key == "" || name == "" || !strings.HasPrefix(key, "skl_") {
		return SkillDetail{}, fmt.Errorf("%w: invalid skill selection", ErrBadRequest)
	}
	rc, err := s.resolveContext(ctx, directory, sessionID, sel.Runtime)
	if err != nil {
		return SkillDetail{}, err
	}
	entries, err := s.loadOpenCodeCatalog(ctx, rc, true)
	if err != nil {
		return SkillDetail{}, err
	}
	for _, entry := range entries {
		if entry.detail.Name == name && entry.detail.Key == key {
			if entry.detail.Exposure == ExposureUnavailable {
				return SkillDetail{}, fmt.Errorf("%w: %s", ErrUnsupported, unavailableMessage(entry.detail.SkillDescriptor))
			}
			return entry.detail, nil
		}
	}
	if strings.TrimSpace(sel.Runtime) != "" {
		if fallbackRC, fbErr := s.resolveContext(ctx, directory, sessionID, ""); fbErr == nil && fallbackRC.Runtime != rc.Runtime {
			if fbEntries, fbLoadErr := s.loadOpenCodeCatalog(ctx, fallbackRC, false); fbLoadErr == nil {
				for _, entry := range fbEntries {
					if entry.detail.Name == name && entry.detail.Key == key {
						if entry.detail.Exposure == ExposureUnavailable {
							return SkillDetail{}, fmt.Errorf("%w: %s", ErrUnsupported, unavailableMessage(entry.detail.SkillDescriptor))
						}
						return entry.detail, nil
					}
				}
			}
		}
	}
	for _, entry := range entries {
		if entry.detail.Name == name {
			return SkillDetail{}, fmt.Errorf("%w: skill %q source changed in the active directory; please re-select the skill", ErrForbidden, name)
		}
	}
	return SkillDetail{}, fmt.Errorf("%w: skill %q is not available in the active directory", ErrNotFound, name)
}

// VerifySelection validates a skill selection without loading its content.
func (s *Service) VerifySelection(ctx context.Context, directory, sessionID string, sel SkillSelection) (SkillDescriptor, error) {
	detail, err := s.ResolveSelection(ctx, directory, sessionID, sel)
	if err != nil {
		return SkillDescriptor{}, err
	}
	return detail.SkillDescriptor, nil
}

// ResolveByNameOrKey resolves a skill in directory by canonical key (skl_...)
// and/or skill name so callers such as scheduled tasks always persist and pass
// a verified key+name pair.
func (s *Service) ResolveByNameOrKey(ctx context.Context, directory, sessionID, runtime, key, name string) (SkillDescriptor, error) {
	key = strings.TrimSpace(key)
	name = strings.TrimSpace(name)
	if key == "" && name == "" {
		return SkillDescriptor{}, fmt.Errorf("%w: skill key or name is required", ErrBadRequest)
	}
	rc, err := s.resolveContext(ctx, directory, sessionID, runtime)
	if err != nil {
		return SkillDescriptor{}, err
	}
	entries, err := s.loadOpenCodeCatalog(ctx, rc, true)
	if err != nil {
		return SkillDescriptor{}, err
	}
	checkAvailable := func(desc SkillDescriptor) (SkillDescriptor, error) {
		if desc.Exposure == ExposureUnavailable {
			return SkillDescriptor{}, fmt.Errorf("%w: %s", ErrUnsupported, unavailableMessage(desc))
		}
		return desc, nil
	}
	if key != "" {
		for _, entry := range entries {
			if entry.detail.Key == key && (name == "" || strings.EqualFold(entry.detail.Name, name)) {
				return checkAvailable(entry.detail.SkillDescriptor)
			}
		}
	}
	if name != "" {
		for _, entry := range entries {
			if entry.detail.Name == name {
				return checkAvailable(entry.detail.SkillDescriptor)
			}
		}
		for _, entry := range entries {
			if strings.EqualFold(entry.detail.Name, name) {
				return checkAvailable(entry.detail.SkillDescriptor)
			}
		}
	}
	label := firstNonEmptySkillStr(name, key)
	return SkillDescriptor{}, fmt.Errorf("%w: skill %q is not available in the active directory", ErrNotFound, label)
}

func firstNonEmptySkillStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func (s *Service) resolveContext(ctx context.Context, directory, sessionID, requestedRuntime string) (RequestContext, error) {
	if s.resolver == nil {
		return RequestContext{}, fmt.Errorf("%w: skill context resolver is not configured", ErrBadRequest)
	}
	rc, err := s.resolver(ctx, directory, sessionID, requestedRuntime)
	if err != nil {
		return RequestContext{}, err
	}
	rc.Directory = canonicalizeDir(rc.Directory)
	rc.ProjectRoot = canonicalizeDir(rc.ProjectRoot)
	if rc.Directory == "" {
		return RequestContext{}, fmt.Errorf("%w: valid workspace directory is required", ErrBadRequest)
	}
	if rc.Runtime == "" {
		rc.Runtime = "native"
	}
	return rc, nil
}

func catalogCacheKey(rc RequestContext) string {
	return fmt.Sprintf("%t\x00", rc.CloudTools) + rc.Runtime + "\x00" + rc.Directory + "\x00" + rc.SessionID + "\x00" + rc.Surface + "\x00" + strings.Join(rc.ExtraSkillDirs, "\x1f") + "\x00" + strings.Join(rc.ExtraMCPServers, "\x1f")
}

func (s *Service) loadOpenCodeCatalog(ctx context.Context, rc RequestContext, forceRefresh bool) ([]cachedSkillEntry, error) {
	project, err := hoxiconfig.Load(rc.Directory)
	if err != nil {
		return nil, err
	}
	cKey := catalogCacheKey(rc)
	if !forceRefresh && rc.Runtime != "native" {
		s.mu.RLock()
		cached, ok := s.cache[cKey]
		s.mu.RUnlock()
		if ok && time.Since(cached.updatedAt) < 30*time.Second {
			return cached.entries, nil
		}
	}

	var rawItems []OpenCodeSkillInfo
	if rc.Runtime != "native" {
		rawItems, err = s.fetchOpenCodeSkills(ctx, rc.Directory)
	}
	if rc.Runtime == "native" || err != nil {
		rawItems, err = scanLocalSkills(rc.Directory, rc.ProjectRoot, rc.ExtraSkillDirs...)
		if err != nil {
			return nil, err
		}
	} else if len(rc.ExtraSkillDirs) > 0 {
		if extraItems, extraErr := scanExtraSkillRoots(rc.ExtraSkillDirs); extraErr == nil && len(extraItems) > 0 {
			rawItems = append(extraItems, rawItems...)
		}
	}

	engineCfg := engineSkillConfig{}
	if rc.Runtime == "native" {
		engineCfg = loadOfflineHoxiSkillConfig(rc.Directory, rc.Directory)
	} else {
		engineCfg = s.fetchEngineSkillConfig(ctx, rc.Directory, rc.ProjectRoot)
	}
	localSkillRules := append([]skillRule(nil), engineCfg.rules...)
	if project != nil {
		raw, _ := json.Marshal(project)
		layer, err := parseEngineSkillConfig(raw)
		if err != nil {
			return nil, err
		}
		for name, enabled := range layer.mcpServers {
			engineCfg.mcpServers[name] = enabled
		}
		engineCfg.rules = append(engineCfg.rules, layer.rules...)
	}
	if len(rc.ExtraMCPServers) > 0 {
		if engineCfg.mcpServers == nil {
			engineCfg.mcpServers = make(map[string]bool, len(rc.ExtraMCPServers))
		}
		for _, srv := range rc.ExtraMCPServers {
			if key := strings.ToLower(strings.TrimSpace(srv)); key != "" {
				engineCfg.mcpServers[key] = true
			}
		}
	}
	hoxiDir := canonicalizeDir(DefaultUserDir())
	entries := make([]cachedSkillEntry, 0, len(rawItems))
	seenNames := make(map[string]bool, len(rawItems))
	for _, item := range rawItems {
		name := strings.TrimSpace(item.Name)
		if name == "" || seenNames[name] {
			continue
		}
		seenNames[name] = true
		entry := buildSkillEntry(rc, item)
		decision := classifyExposure(engineCfg, hoxiDir, rc.Surface, name, entry.resolvedPath, item.Content)
		if !rc.CloudTools && isBundledToolsSkill(hoxiDir, entry.resolvedPath, name, item.Content) {
			decision = exposureDecision{exposure: ExposureUnavailable, reason: reasonMissingTools, missingTools: []string{"hoxi_tools"}}
		}
		if action, _ := (engineSkillConfig{rules: localSkillRules}).ruleFor(name); action == "deny" {
			decision = exposureDecision{exposure: ExposureUnavailable, reason: reasonConfigDenied}
		}
		entry.detail.Exposure = decision.exposure
		entry.detail.ExposureReason = decision.reason
		entry.detail.MissingTools = decision.missingTools
		entries = append(entries, entry)
	}
	applyGlobalSkillExposureBudget(entries, rc, hoxiDir)

	s.mu.Lock()
	s.cache[cKey] = cachedCatalog{
		updatedAt: time.Now(),
		entries:   entries,
	}
	s.mu.Unlock()
	return entries, nil
}

func (s *Service) fetchOpenCodeSkills(ctx context.Context, directory string) ([]OpenCodeSkillInfo, error) {
	if !s.openCode.Available() {
		return nil, errors.New("OpenCode endpoint is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, upstreamSkillTimeout)
	defer cancel()
	status, body, err := s.openCode.Raw(ctx, http.MethodGet, "/skill", url.Values{"directory": {directory}}, nil)
	if err != nil {
		return nil, err
	}
	if len(body) > maxUpstreamSkillBytes {
		return nil, fmt.Errorf("OpenCode skill catalog exceeds %d bytes", maxUpstreamSkillBytes)
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", status, strings.TrimSpace(string(body)))
	}

	var items []OpenCodeSkillInfo
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func buildSkillEntry(rc RequestContext, item OpenCodeSkillInfo) cachedSkillEntry {
	name := strings.TrimSpace(item.Name)
	desc := strings.TrimSpace(item.Description)
	rawLoc := strings.TrimSpace(item.Location)

	source, sourceLabel, resolvedPath, canOpen := classifySkillLocation(rc, rawLoc)
	locIdentity := rawLoc
	if resolvedPath != "" {
		locIdentity = resolvedPath
	}

	keySum := sha256.Sum256([]byte(rc.Runtime + "\x00" + rc.Directory + "\x00" + name + "\x00" + locIdentity))
	key := "skl_" + hex.EncodeToString(keySum[:10])

	var digest string
	if item.Content != "" {
		cSum := sha256.Sum256([]byte(item.Content))
		digest = "sha256:" + hex.EncodeToString(cSum[:8])
	}

	descriptor := SkillDescriptor{
		Key:             key,
		Name:            name,
		Description:     desc,
		Runtime:         rc.Runtime,
		Source:          source,
		SourceLabel:     sourceLabel,
		CanOpenLocation: canOpen,
		ContentDigest:   digest,
	}

	detailLoc := ""
	if source == "builtin" {
		detailLoc = builtinLocationToken
	} else if canOpen && resolvedPath != "" {
		detailLoc = resolvedPath
	}

	return cachedSkillEntry{
		detail: SkillDetail{
			SkillDescriptor: descriptor,
			Content:         item.Content,
			Location:        detailLoc,
		},
		resolvedPath: resolvedPath,
	}
}

func classifySkillLocation(rc RequestContext, rawLocation string) (source, sourceLabel, resolvedPath string, canOpen bool) {
	if rawLocation == "" || rawLocation == builtinLocationToken || strings.HasPrefix(rawLocation, "<") {
		return "builtin", builtinLocationToken, "", false
	}

	cleaned := filepath.Clean(rawLocation)
	if !filepath.IsAbs(cleaned) {
		cleaned = filepath.Join(rc.Directory, cleaned)
	}
	resolved := canonicalizeFilePath(cleaned)
	if resolved == "" {
		resolved = cleaned
	}

	fileExists := false
	if fi, err := os.Stat(resolved); err == nil && !fi.IsDir() {
		fileExists = true
	}

	// 1. Project-scoped skill (inside effective session directory or project root)
	if isWithinDir(rc.Directory, resolved) {
		rel, err := filepath.Rel(rc.Directory, resolved)
		if err != nil || rel == "." {
			rel = filepath.Base(resolved)
		}
		return "project", filepath.ToSlash(rel), resolved, fileExists
	}
	if rc.ProjectRoot != "" && isWithinDir(rc.ProjectRoot, resolved) {
		rel, err := filepath.Rel(rc.ProjectRoot, resolved)
		if err != nil || rel == "." {
			rel = filepath.Base(resolved)
		}
		return "project", filepath.ToSlash(rel), resolved, fileExists
	}

	// 2. User-level skill (inside home config roots or XDG config roots)
	for _, root := range userSkillRoots() {
		if isWithinDir(root.dir, resolved) {
			rel, err := filepath.Rel(root.dir, resolved)
			label := root.label
			if err == nil && rel != "." {
				label = root.label + "/" + filepath.ToSlash(rel)
			}
			return "user", label, resolved, fileExists
		}
	}

	// 3. Additional allowed workspace roots
	for _, allowed := range rc.AllowedRoots {
		if isWithinDir(allowed, resolved) {
			rel, err := filepath.Rel(allowed, resolved)
			if err == nil && rel != "." {
				return "external", filepath.ToSlash(rel), resolved, fileExists
			}
			return "external", filepath.Base(resolved), resolved, fileExists
		}
	}

	return "external", filepath.Base(resolved), resolved, false
}

type labeledRoot struct {
	dir   string
	label string
}

func userSkillRoots() []labeledRoot {
	var roots []labeledRoot
	seen := make(map[string]bool)
	add := func(dir, label string) {
		c := canonicalizeDir(dir)
		if c == "" || seen[c] {
			return
		}
		seen[c] = true
		roots = append(roots, labeledRoot{dir: c, label: label})
	}

	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		add(filepath.Join(xdg, "opencode"), "$XDG_CONFIG_HOME/opencode")
		add(filepath.Join(xdg, "agents"), "$XDG_CONFIG_HOME/agents")
		add(filepath.Join(xdg, "claude"), "$XDG_CONFIG_HOME/claude")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		add(filepath.Join(home, ".config", "opencode"), "~/.config/opencode")
		add(filepath.Join(home, ".opencode"), "~/.opencode")
		add(filepath.Join(home, ".claude"), "~/.claude")
		add(filepath.Join(home, ".agents"), "~/.agents")
		if dir := DefaultUserDir(); dir != "" {
			add(dir, "~/.hoxi/skills")
		}
		add(filepath.Join(home, ".gemini"), "~/.gemini")
	}
	return roots
}

func canonicalizeDir(dir string) string {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(trimmed); err == nil {
		if abs, err := filepath.Abs(resolved); err == nil {
			return filepath.Clean(abs)
		}
		return filepath.Clean(resolved)
	}
	if abs, err := filepath.Abs(trimmed); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(trimmed)
}

func canonicalizeFilePath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(trimmed); err == nil {
		if abs, err := filepath.Abs(resolved); err == nil {
			return filepath.Clean(abs)
		}
		return filepath.Clean(resolved)
	}
	if abs, err := filepath.Abs(trimmed); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(trimmed)
}

func isWithinDir(baseDir, targetPath string) bool {
	base := canonicalizeDir(baseDir)
	target := canonicalizeFilePath(targetPath)
	if base == "" || target == "" {
		return false
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

func writeErrorResponse(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrForbidden):
		writeJSONError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, ErrNotFound):
		writeJSONError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrUnsupported), errors.Is(err, ErrSkillAlreadyInstalled):
		writeJSONError(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrMarketplaceUnavailable):
		writeJSONError(w, http.StatusBadGateway, err.Error())
	case errors.Is(err, ErrSkillDigestMismatch), errors.Is(err, ErrSkillContentInvalid):
		writeJSONError(w, http.StatusBadGateway, err.Error())
	default:
		writeJSONError(w, http.StatusBadRequest, err.Error())
	}
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]interface{}{"error": msg})
}
