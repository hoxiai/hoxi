package intake

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	maxIntakeScopePaths      = 64
	maxIntakeScopePathLength = 256
)

func resolveExistingAncestorSymlinks(p string) string {
	cleaned := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return resolved
	}
	cur := cleaned
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleaned
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved
		}
	}
}

func normalizeIntakeScopePaths(projectDir string, raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	canonRoot := filepath.Clean(projectDir)
	if resolved, err := filepath.EvalSymlinks(canonRoot); err == nil && resolved != "" {
		canonRoot = resolved
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		if len(trimmed) > maxIntakeScopePathLength {
			return nil, fmt.Errorf("path %q exceeds maximum length (%d)", trimmed, maxIntakeScopePathLength)
		}
		for _, r := range trimmed {
			if r < 0x20 || r == 0x7f {
				return nil, fmt.Errorf("path %q contains a control character", trimmed)
			}
		}
		if strings.ContainsAny(trimmed, "*?[\"'`") {
			return nil, fmt.Errorf("path %q must be a literal relative path without wildcards or quotes", trimmed)
		}
		slashed := strings.ReplaceAll(trimmed, `\`, "/")
		if strings.HasPrefix(slashed, "/") || strings.HasPrefix(slashed, "~") {
			return nil, fmt.Errorf("path %q must be relative to the project root", trimmed)
		}
		if len(slashed) >= 2 && ((slashed[0] >= 'a' && slashed[0] <= 'z') || (slashed[0] >= 'A' && slashed[0] <= 'Z')) && slashed[1] == ':' {
			return nil, fmt.Errorf("path %q must be relative to the project root", trimmed)
		}
		for _, seg := range strings.Split(slashed, "/") {
			if seg == ".." {
				return nil, fmt.Errorf("path %q cannot traverse outside the project root", trimmed)
			}
		}
		cleaned := strings.TrimPrefix(path.Clean(slashed), "./")
		cleaned = strings.Trim(cleaned, "/")
		if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
			return nil, fmt.Errorf("path %q must name a subdirectory or file inside the project", trimmed)
		}
		if canonRoot != "" {
			joined := filepath.Join(canonRoot, filepath.FromSlash(cleaned))
			resolved := resolveExistingAncestorSymlinks(joined)
			rel, err := filepath.Rel(canonRoot, resolved)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return nil, fmt.Errorf("path %q resolves outside the project root", trimmed)
			}
			// Guard against broken symlinks pointing outside the project.
			if info, lErr := os.Lstat(joined); lErr == nil && info.Mode()&os.ModeSymlink != 0 {
				if linkTarget, rErr := os.Readlink(joined); rErr == nil {
					if !filepath.IsAbs(linkTarget) {
						linkTarget = filepath.Join(filepath.Dir(joined), linkTarget)
					}
					linkResolved := resolveExistingAncestorSymlinks(linkTarget)
					lRel, relErr := filepath.Rel(canonRoot, linkResolved)
					if relErr != nil || lRel == ".." || strings.HasPrefix(lRel, ".."+string(filepath.Separator)) {
						return nil, fmt.Errorf("path %q resolves outside the project root", trimmed)
					}
				}
			}
		}
		if seen[cleaned] {
			continue
		}
		if len(out) >= maxIntakeScopePaths {
			return nil, fmt.Errorf("at most %d scoped paths are allowed", maxIntakeScopePaths)
		}
		seen[cleaned] = true
		out = append(out, cleaned)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// SetOnLinksChanged registers a callback invoked after an intake link is
// created or deleted so relay routers can refresh their hashed routing tables.
func (s *Service) SetOnLinksChanged(fn func()) {
	s.mu.Lock()
	s.onLinksChanged = fn
	s.mu.Unlock()
}

func (s *Service) notifyLinksChanged() {
	s.mu.Lock()
	fn := s.onLinksChanged
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// SetOnTasksChanged registers a callback invoked after persisted intake task
// state changes so desktop SSE subscribers can refresh without background polling.
func (s *Service) SetOnTasksChanged(fn func(directory, taskID string)) {
	s.mu.Lock()
	s.onTasksChanged = fn
	s.mu.Unlock()
}

func (s *Service) notifyTasksChanged(directory, taskID string) {
	s.mu.Lock()
	fn := s.onTasksChanged
	s.mu.Unlock()
	if fn != nil {
		fn(directory, taskID)
	}
}

// ActiveTokenHashes returns sorted SHA-256 hex digests of all active,
// non-expired intake portal tokens. Raw tokens are never exposed.
func (s *Service) ActiveTokenHashes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.links))
	for id := range s.links {
		l, active := s.activeLinkLocked(id)
		if !active || !IsValidPortalTokenFormat(l.Token) {
			continue
		}
		sum := sha256.Sum256([]byte(l.Token))
		out = append(out, hex.EncodeToString(sum[:]))
	}
	sort.Strings(out)
	return out
}

func (s *Service) toPublicLink(l Link) PublicLink {
	portalPath := "/qa/" + l.Token
	pub := PublicLink{
		ID:            l.ID,
		Directory:     l.Directory,
		ProjectName:   l.ProjectName,
		Label:         l.Label,
		ReadOnlyPaths: cloneStringSlice(l.ReadOnlyPaths),
		WritablePaths: cloneStringSlice(l.WritablePaths),
		Enabled:       l.Enabled,
		PortalPath:    portalPath,
		CreatedAt:     l.CreatedAt,
		UpdatedAt:     l.UpdatedAt,
		ExpiresAt:     l.ExpiresAt,
	}
	if s.endpoints != nil {
		ep := s.endpoints()
		if base := strings.TrimRight(strings.TrimSpace(ep.LocalBaseURL), "/"); base != "" {
			pub.LocalURL = base + portalPath
		}
		if base := strings.TrimRight(strings.TrimSpace(ep.LANBaseURL), "/"); base != "" {
			pub.LANURL = base + portalPath
		}
		if base := strings.TrimRight(strings.TrimSpace(ep.RelayBaseURL), "/"); base != "" {
			pub.RelayURL = base + portalPath
		}
	}
	return pub
}

// A request can outlive the token check (upload, JSON decoding, SSE). Resolve
// the live link under the same lock as the operation, never a stale snapshot.
func (s *Service) activeLinkLocked(id string) (Link, bool) {
	l, ok := s.links[id]
	return l, ok && id != "" && l.ID == id && !s.closed && s.loadErr == nil && l.Enabled &&
		(l.ExpiresAt == 0 || s.now().UnixMilli() < l.ExpiresAt)
}

func (s *Service) currentPortalLinkLocked(link Link) (Link, bool) {
	l, ok := s.activeLinkLocked(link.ID)
	return l, ok && l.Token != "" && subtle.ConstantTimeCompare([]byte(l.Token), []byte(link.Token)) == 1
}

// AuthorizePortalToken performs constant-time lookup of an active, non-expired link.
func (s *Service) AuthorizePortalToken(rawToken string) (Link, error) {
	tok := strings.TrimSpace(rawToken)
	if !IsValidPortalTokenFormat(tok) {
		return Link{}, ErrUnauthorizedToken
	}
	tokBytes := []byte(tok)

	s.mu.Lock()
	defer s.mu.Unlock()
	var matched string
	for id, l := range s.links {
		cand := []byte(l.Token)
		if len(cand) == len(tokBytes) && subtle.ConstantTimeCompare(cand, tokBytes) == 1 {
			matched = id
		}
	}
	link, ok := s.activeLinkLocked(matched)
	if matched == "" || !ok {
		return Link{}, ErrUnauthorizedToken
	}
	return link, nil
}

// CreateLink creates a new project-scoped tester intake link.
func (s *Service) CreateLink(in CreateLinkInput) (PublicLink, error) {
	dir, err := canonicalProjectDirectory(in.Directory)
	if err != nil {
		return PublicLink{}, errors.New("valid project directory is required")
	}
	tok, err := randomToken()
	if err != nil {
		return PublicLink{}, err
	}
	label := strings.TrimSpace(in.Label)
	if label == "" {
		label = "兼职测试"
	}
	label = truncateRunes(label, 64)
	projName := strings.TrimSpace(in.ProjectName)
	if projName == "" {
		projName = filepath.Base(dir)
	}
	readOnlyPaths, err := normalizeIntakeScopePaths(dir, in.ReadOnlyPaths)
	if err != nil {
		return PublicLink{}, fmt.Errorf("readOnlyPaths: %w", err)
	}
	writablePaths, err := normalizeIntakeScopePaths(dir, in.WritablePaths)
	if err != nil {
		return PublicLink{}, fmt.Errorf("writablePaths: %w", err)
	}

	s.mu.Lock()
	if s.loadErr != nil {
		s.mu.Unlock()
		return PublicLink{}, s.loadErr
	}
	now := s.now().UnixMilli()
	var expiresAt int64
	if in.ExpiresInHr > 0 {
		expiresAt = now + int64(in.ExpiresInHr)*int64(time.Hour/time.Millisecond)
	}
	link := Link{
		ID:            randomID("lnk_", 6),
		Token:         tok,
		Directory:     dir,
		ProjectName:   projName,
		Label:         label,
		ReadOnlyPaths: readOnlyPaths,
		WritablePaths: writablePaths,
		Enabled:       true,
		CreatedAt:     now,
		UpdatedAt:     now,
		ExpiresAt:     expiresAt,
	}
	s.links[link.ID] = link
	seq, snap := s.snapshotLocked()
	s.mu.Unlock()

	if err := s.store.saveSnapshot(seq, snap); err != nil {
		s.mu.Lock()
		delete(s.links, link.ID)
		s.mu.Unlock()
		return PublicLink{}, err
	}
	s.notifyLinksChanged()
	return s.toPublicLink(link), nil
}

// UpdateLink updates editable desktop-managed properties (label, readOnlyPaths,
// writablePaths) of an existing intake link without rotating its portal URL.
func (s *Service) UpdateLink(in UpdateLinkInput) (PublicLink, error) {
	id := strings.TrimSpace(in.ID)
	if id == "" {
		return PublicLink{}, ErrLinkNotFound
	}
	s.mu.Lock()
	if s.loadErr != nil {
		s.mu.Unlock()
		return PublicLink{}, s.loadErr
	}
	cur, ok := s.links[id]
	if !ok {
		s.mu.Unlock()
		return PublicLink{}, ErrLinkNotFound
	}
	dir := cur.Directory
	s.mu.Unlock()

	readOnlyPaths, err := normalizeIntakeScopePaths(dir, in.ReadOnlyPaths)
	if err != nil {
		return PublicLink{}, fmt.Errorf("readOnlyPaths: %w", err)
	}
	writablePaths, err := normalizeIntakeScopePaths(dir, in.WritablePaths)
	if err != nil {
		return PublicLink{}, fmt.Errorf("writablePaths: %w", err)
	}

	s.mu.Lock()
	if s.loadErr != nil {
		s.mu.Unlock()
		return PublicLink{}, s.loadErr
	}
	cur, ok = s.links[id]
	if !ok {
		s.mu.Unlock()
		return PublicLink{}, ErrLinkNotFound
	}
	prev := cloneLink(cur)
	if in.Label != nil {
		label := strings.TrimSpace(*in.Label)
		if label == "" {
			label = "兼职测试"
		}
		label = truncateRunes(label, 64)
		cur.Label = label
	}
	cur.ReadOnlyPaths = readOnlyPaths
	cur.WritablePaths = writablePaths
	cur.UpdatedAt = s.now().UnixMilli()
	if cur.UpdatedAt <= prev.UpdatedAt {
		cur.UpdatedAt = prev.UpdatedAt + 1
	}
	s.links[id] = cur
	pub := s.toPublicLink(cur)
	seq, snap := s.snapshotLocked()
	s.mu.Unlock()

	if err := s.store.saveSnapshot(seq, snap); err != nil {
		s.mu.Lock()
		if latest, exists := s.links[id]; exists && latest.UpdatedAt == cur.UpdatedAt {
			s.links[id] = prev
		}
		s.mu.Unlock()
		return PublicLink{}, err
	}
	return pub, nil
}

// ListLinks lists intake links for directory (or all links when directory is empty).
func (s *Service) ListLinks(directory string) []PublicLink {
	canon := ""
	if strings.TrimSpace(directory) != "" {
		if c, err := canonicalProjectDirectory(directory); err == nil {
			canon = c
		} else {
			canon = filepath.Clean(strings.TrimSpace(directory))
		}
	}
	s.mu.Lock()
	out := make([]PublicLink, 0, len(s.links))
	for _, l := range s.links {
		if canon != "" && l.Directory != canon {
			continue
		}
		out = append(out, s.toPublicLink(l))
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

// DeleteLink permanently revokes and deletes an intake link by ID and sweeps its unreferenced orphan attachments.
func (s *Service) DeleteLink(id string) error {
	id = strings.TrimSpace(id)
	s.mu.Lock()
	if s.loadErr != nil {
		s.mu.Unlock()
		return s.loadErr
	}
	prevLink, ok := s.links[id]
	if !ok {
		s.mu.Unlock()
		return ErrLinkNotFound
	}
	referenced, _ := s.referencedAttachmentIDsLocked()
	var orphanIDs []string
	prevOrphanTimes := make(map[string]int64)
	for attID, owner := range s.attachmentLink {
		if owner == id && !referenced[attID] {
			orphanIDs = append(orphanIDs, attID)
			prevOrphanTimes[attID] = s.attachmentUploadedAt[attID]
			delete(s.attachmentLink, attID)
			delete(s.attachmentUploadedAt, attID)
		}
	}
	delete(s.links, id)
	seq, snap := s.snapshotLocked()
	s.mu.Unlock()

	if err := s.store.saveSnapshot(seq, snap); err != nil {
		s.mu.Lock()
		s.links[id] = prevLink
		for _, attID := range orphanIDs {
			s.attachmentLink[attID] = id
			if ts := prevOrphanTimes[attID]; ts > 0 {
				s.attachmentUploadedAt[attID] = ts
			}
		}
		s.mu.Unlock()
		return err
	}
	// Only announce a terminal revocation once the deletion is durable. No
	// task data can be sent while the link is absent during persistence.
	s.mu.Lock()
	s.closePortalStreamsLocked(id)
	delete(s.uploadHistory, id)
	s.mu.Unlock()
	s.deleteAttachmentBlobs(orphanIDs)
	s.notifyLinksChanged()
	return nil
}

func truncateRunes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max])
}
