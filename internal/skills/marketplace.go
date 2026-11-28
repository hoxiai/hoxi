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
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/buildinfo"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

// The hoxi.ai skills catalog publishes metadata only. Skill bodies are
// downloaded on explicit user action and written to ~/.hoxi/skills/<slug>/,
// after the SHA-256 digest from the catalog has been verified. Nothing is
// installed automatically and no catalog entry can execute code on its own.

const (
	marketplacePath     = "/api/hoxi/skills"
	marketplaceCacheTTL = 5 * time.Minute
	maxMarketplaceBytes = 1 << 20
	maxSkillBodyBytes   = 512 << 10
	marketplaceTimeout  = 10 * time.Second
)

var (
	ErrMarketplaceUnavailable = errors.New("skills marketplace unavailable")
	ErrInvalidSkillSlug       = errors.New("invalid skill slug")
	ErrSkillAlreadyInstalled  = errors.New("skill already installed")
	ErrSkillDigestMismatch    = errors.New("skill content digest mismatch")
	ErrSkillContentInvalid    = errors.New("skill content is not a valid SKILL.md")
)

// marketplaceSkillSlug mirrors the Agent Skills spec: lowercase alphanumerics
// and single hyphens, at most 64 characters.
var marketplaceSkillSlug = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// extraMarketplaceHosts are the only non-catalog hosts a skill body may be
// fetched from. The catalog host itself is always allowed; everything else is
// rejected so a compromised entry cannot turn install into an SSRF primitive.
var extraMarketplaceHosts = map[string]bool{
	"github.com":                true,
	"raw.githubusercontent.com": true,
	"cdn.jsdelivr.net":          true,
}

type MarketplaceSkill struct {
	Slug            string   `json:"slug"`
	Name            string   `json:"name"`
	Description     string   `json:"description,omitempty"`
	Category        string   `json:"category,omitempty"`
	CategoryLabel   string   `json:"categoryLabel,omitempty"`
	Author          string   `json:"author,omitempty"`
	Version         string   `json:"version,omitempty"`
	Runtime         string   `json:"runtime,omitempty"`
	ContentURL      string   `json:"contentUrl"`
	ContentSHA256   string   `json:"contentSha256"`
	HomepageURL     string   `json:"homepageUrl,omitempty"`
	RepoURL         string   `json:"repoUrl,omitempty"`
	Badge           string   `json:"badge,omitempty"`
	BadgeTone       string   `json:"badgeTone,omitempty"`
	Icon            string   `json:"icon,omitempty"`
	Compatibility   string   `json:"compatibility,omitempty"`
	Highlights      []string `json:"highlights,omitempty"`
	Order           int      `json:"order,omitempty"`
	Installed       bool     `json:"installed"`
	InstalledDigest string   `json:"installedDigest,omitempty"`
	UpdateAvailable bool     `json:"updateAvailable,omitempty"`
}

type MarketplaceResponse struct {
	Skills    []MarketplaceSkill `json:"skills"`
	Source    string             `json:"source"`
	CacheHint string             `json:"cacheHint,omitempty"`
}

type marketplacePayload struct {
	Data struct {
		Items []MarketplaceSkill `json:"items"`
	} `json:"data"`
}

type marketplaceCache struct {
	fetchedAt time.Time
	skills    []MarketplaceSkill
}

// MarketplaceService lists and installs skills published by the Hoxi server.
type MarketplaceService struct {
	baseURL string
	client  *http.Client
	root    func() string

	mu    sync.Mutex
	cache marketplaceCache
}

func NewMarketplaceService(baseURL string, client *http.Client) *MarketplaceService {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		baseURL = hoxipaths.ServerBaseURL()
	}
	if client == nil {
		client = &http.Client{Timeout: marketplaceTimeout}
	} else {
		copied := *client
		client = &copied
	}
	prevRedirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("%w: too many redirects", ErrMarketplaceUnavailable)
		}
		if err := validateMarketplaceDownloadURL(req.URL, baseURL); err != nil {
			return err
		}
		if prevRedirect != nil {
			return prevRedirect(req, via)
		}
		return nil
	}
	return &MarketplaceService{
		baseURL: baseURL,
		client:  client,
		root:    DefaultUserDir,
	}
}

// List returns the remote catalog annotated with local install state.
func (s *MarketplaceService) List(ctx context.Context, forceRefresh bool) (MarketplaceResponse, error) {
	if hoxipaths.AuxiliaryNetworkDisabled() {
		return MarketplaceResponse{Skills: []MarketplaceSkill{}}, nil
	}
	skills, err := s.catalog(ctx, forceRefresh)
	if err != nil {
		return MarketplaceResponse{}, err
	}
	installed := installedSkillDigests(s.root())
	out := make([]MarketplaceSkill, 0, len(skills))
	for _, item := range skills {
		entry := item
		if digest, ok := installed[item.Slug]; ok {
			entry.Installed = true
			entry.InstalledDigest = digest
			entry.UpdateAvailable = !strings.EqualFold(digest, item.ContentSHA256)
		}
		out = append(out, entry)
	}
	sourceHost := "hoxi.ai"
	if parsed, parseErr := url.Parse(s.baseURL); parseErr == nil && parsed.Hostname() != "" {
		sourceHost = parsed.Hostname()
	}
	return MarketplaceResponse{
		Skills: out,
		Source: s.baseURL,
		CacheHint: "The catalog is metadata published by " + sourceHost + ". " +
			"Installing downloads SKILL.md, verifies its SHA-256 digest and writes it to ~/.hoxi/skills.",
	}, nil
}

// Install downloads the catalog entry for slug, verifies the digest and writes
// it under ~/.hoxi/skills/<slug>/SKILL.md. overwrite must be set explicitly to
// replace an existing file that differs from the published digest.
func (s *MarketplaceService) Install(ctx context.Context, slug string, overwrite bool) (MarketplaceSkill, error) {
	if hoxipaths.AuxiliaryNetworkDisabled() {
		return MarketplaceSkill{}, fmt.Errorf("%w: silent offline mode is enabled", ErrMarketplaceUnavailable)
	}
	slug = strings.TrimSpace(slug)
	if !marketplaceSkillSlug.MatchString(slug) || len(slug) > 64 {
		return MarketplaceSkill{}, fmt.Errorf("%w: %q", ErrInvalidSkillSlug, slug)
	}
	skills, err := s.catalog(ctx, false)
	if err != nil {
		return MarketplaceSkill{}, err
	}
	var (
		entry MarketplaceSkill
		found bool
	)
	for i := range skills {
		if skills[i].Slug == slug {
			entry = skills[i]
			found = true
			break
		}
	}
	if !found {
		return MarketplaceSkill{}, fmt.Errorf("%w: skill %q is not in the catalog", ErrNotFound, slug)
	}

	root := s.root()
	if root == "" {
		return MarketplaceSkill{}, fmt.Errorf("%w: ~/.hoxi is unavailable", ErrBadRequest)
	}
	target := filepath.Join(root, slug, "SKILL.md")
	if existing, err := os.ReadFile(target); err == nil {
		sum := sha256.Sum256(existing)
		digest := hex.EncodeToString(sum[:])
		if strings.EqualFold(digest, entry.ContentSHA256) {
			entry.Installed = true
			entry.InstalledDigest = digest
			entry.UpdateAvailable = false
			return entry, nil
		}
		if !overwrite {
			return MarketplaceSkill{}, fmt.Errorf("%w: %s exists with different content", ErrSkillAlreadyInstalled, slug)
		}
	} else if !os.IsNotExist(err) {
		return MarketplaceSkill{}, err
	}

	body, err := s.download(ctx, entry.ContentURL)
	if err != nil {
		return MarketplaceSkill{}, err
	}
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	if !strings.EqualFold(digest, entry.ContentSHA256) {
		return MarketplaceSkill{}, fmt.Errorf("%w: expected %s, got %s", ErrSkillDigestMismatch, entry.ContentSHA256, digest)
	}
	if name := frontmatterName(body); name != slug {
		return MarketplaceSkill{}, fmt.Errorf("%w: frontmatter name %q does not match %q", ErrSkillContentInvalid, name, slug)
	}
	if err := writeSkillFile(target, body); err != nil {
		return MarketplaceSkill{}, err
	}

	entry.Installed = true
	entry.InstalledDigest = digest
	entry.UpdateAvailable = false
	return entry, nil
}

func (s *MarketplaceService) catalog(ctx context.Context, forceRefresh bool) ([]MarketplaceSkill, error) {
	s.mu.Lock()
	cached := s.cache
	s.mu.Unlock()
	if !forceRefresh && len(cached.skills) > 0 && time.Since(cached.fetchedAt) < marketplaceCacheTTL {
		return cached.skills, nil
	}

	endpoint := s.baseURL + marketplacePath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrMarketplaceUnavailable, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", buildinfo.UserAgent())

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrMarketplaceUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: HTTP %d", ErrMarketplaceUnavailable, resp.StatusCode)
	}

	var payload marketplacePayload
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMarketplaceBytes)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrMarketplaceUnavailable, err)
	}

	skills := make([]MarketplaceSkill, 0, len(payload.Data.Items))
	for _, item := range payload.Data.Items {
		clean, err := sanitizeMarketplaceSkillForBase(item, s.baseURL)
		if err != nil {
			continue
		}
		skills = append(skills, clean)
	}

	s.mu.Lock()
	s.cache = marketplaceCache{fetchedAt: time.Now(), skills: skills}
	s.mu.Unlock()
	return skills, nil
}

// sanitizeMarketplaceSkill drops entries whose slug or URL would let the
// catalog write outside ~/.hoxi/skills or fetch from an unapproved host.
func sanitizeMarketplaceSkill(item MarketplaceSkill) (MarketplaceSkill, error) {
	return sanitizeMarketplaceSkillForBase(item, "")
}

func sanitizeMarketplaceSkillForBase(item MarketplaceSkill, baseURL string) (MarketplaceSkill, error) {
	slug := strings.TrimSpace(item.Slug)
	if !marketplaceSkillSlug.MatchString(slug) || len(slug) > 64 {
		return MarketplaceSkill{}, fmt.Errorf("%w: %q", ErrInvalidSkillSlug, slug)
	}
	raw := strings.TrimSpace(item.ContentURL)
	parsed, err := url.Parse(raw)
	if err != nil {
		return MarketplaceSkill{}, fmt.Errorf("%w: invalid contentUrl", ErrBadRequest)
	}
	if err := validateMarketplaceDownloadURL(parsed, baseURL); err != nil {
		return MarketplaceSkill{}, err
	}
	if len(item.ContentSHA256) != 64 {
		return MarketplaceSkill{}, fmt.Errorf("%w: invalid contentSha256", ErrBadRequest)
	}
	if _, err := hex.DecodeString(item.ContentSHA256); err != nil {
		return MarketplaceSkill{}, fmt.Errorf("%w: invalid contentSha256", ErrBadRequest)
	}
	item.Slug = slug
	item.Name = strings.TrimSpace(item.Name)
	if item.Name == "" {
		item.Name = slug
	}
	item.ContentURL = parsed.String()
	item.ContentSHA256 = strings.ToLower(item.ContentSHA256)
	item.RepoURL = sanitizeSafeWebURL(item.RepoURL)
	item.HomepageURL = sanitizeSafeWebURL(item.HomepageURL)
	return item, nil
}

func validateMarketplaceDownloadURL(parsed *url.URL, baseURL string) error {
	if parsed == nil || parsed.Host == "" {
		return fmt.Errorf("%w: invalid contentUrl", ErrBadRequest)
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return fmt.Errorf("%w: unsupported scheme %q", ErrBadRequest, parsed.Scheme)
	}
	if parsed.Scheme == "http" && !isLoopbackHost(parsed.Hostname()) {
		return fmt.Errorf("%w: plain http is only allowed for loopback", ErrBadRequest)
	}
	if !marketplaceHostAllowed(parsed.Hostname(), baseURL) {
		return fmt.Errorf("%w: host %q is not approved for skill downloads", ErrBadRequest, parsed.Hostname())
	}
	return nil
}

func sanitizeSafeWebURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return ""
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return ""
	}
	return u.String()
}

func marketplaceHostAllowed(host, baseURL string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	if extraMarketplaceHosts[host] {
		return true
	}
	if isLoopbackHost(host) {
		return true
	}
	if hoxipaths.IsOfficialServerBaseURL("https://" + host) {
		return true
	}
	candidates := append([]string{baseURL, hoxipaths.ServerBaseURL(), hoxipaths.AuthBaseURL()}, hoxipaths.OfficialServerBaseURLs()...)
	for _, candidate := range candidates {
		raw := strings.TrimSpace(candidate)
		if raw == "" {
			continue
		}
		if base, err := url.Parse(raw); err == nil && strings.EqualFold(base.Hostname(), host) {
			return true
		}
	}
	return false
}

func isLoopbackHost(host string) bool {
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

func (s *MarketplaceService) download(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrMarketplaceUnavailable, err)
	}
	req.Header.Set("Accept", "text/markdown, text/plain")
	req.Header.Set("User-Agent", buildinfo.UserAgent())

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrMarketplaceUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: HTTP %d", ErrMarketplaceUnavailable, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSkillBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrMarketplaceUnavailable, err)
	}
	if len(body) > maxSkillBodyBytes {
		return nil, fmt.Errorf("%w: skill body exceeds %d bytes", ErrSkillContentInvalid, maxSkillBodyBytes)
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("%w: empty skill body", ErrSkillContentInvalid)
	}
	return body, nil
}

func installedSkillDigests(root string) map[string]string {
	out := make(map[string]string)
	if root == "" {
		return out
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if !entry.IsDir() || !marketplaceSkillSlug.MatchString(entry.Name()) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, entry.Name(), "SKILL.md"))
		if err != nil {
			continue
		}
		sum := sha256.Sum256(data)
		out[entry.Name()] = hex.EncodeToString(sum[:])
	}
	return out
}

func frontmatterName(body []byte) string {
	text := string(body)
	if !strings.HasPrefix(text, "---\n") && !strings.HasPrefix(text, "---\r\n") {
		return ""
	}
	rest := text[strings.Index(text, "\n")+1:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return ""
	}
	for _, line := range strings.Split(rest[:end], "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if !strings.HasPrefix(line, "name:") {
			continue
		}
		return strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "name:")), `"'`)
	}
	return ""
}

// writeSkillFile replaces target atomically so an interrupted install cannot
// leave a half-written SKILL.md that the engine would then load.
func writeSkillFile(target string, data []byte) error {
	return hoxipaths.WriteFileAtomic(target, data, 0o644)
}
