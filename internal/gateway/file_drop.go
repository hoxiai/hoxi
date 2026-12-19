package gateway

import (
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxDroppedInspectPaths   = 32
	maxDroppedInspectFiles   = 500
	maxDroppedInspectEntries = 2000
	maxDroppedInspectDepth   = 4
	droppedInspectBudget     = 150 * time.Millisecond
)

type droppedPathInspection struct {
	Path         string `json:"path"`
	Name         string `json:"name"`
	InputName    string `json:"inputName,omitempty"`
	Kind         string `json:"kind"` // "directory" | "file" | "missing"
	Scope        string `json:"scope,omitempty"`
	RelativePath string `json:"relativePath,omitempty"`
	FileCount    int    `json:"fileCount,omitempty"`
	Truncated    bool   `json:"truncated,omitempty"`
	Blocked      bool   `json:"blocked,omitempty"`
	BlockReason  string `json:"blockReason,omitempty"` // "sensitive" | "protected" | "root" | "symlink" | "not_found" | "invalid"
}

// handleFileInspectDropped inspects local filesystem paths dropped onto the
// desktop Composer so directories can be referenced by path without copying or
// bulk-uploading their contents. Strictly desktop-only (never tunnel-exposed)
// and never relaxes sandbox or approval boundaries for external paths.
func (g *Gateway) handleFileInspectDropped(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	if err := g.verifyStrictDesktopTokenRequest("Dropped file inspection")(r); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}

	var body struct {
		Directory        string   `json:"directory"`
		SessionID        string   `json:"sessionID"`
		WorkspaceFolders []string `json:"workspaceFolders"`
		Paths            []string `json:"paths"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(body.Paths) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"items": []droppedPathInspection{}})
		return
	}

	paths := body.Paths
	if len(paths) > maxDroppedInspectPaths {
		paths = paths[:maxDroppedInspectPaths]
	}

	primaryDir := ""
	if strings.TrimSpace(body.Directory) != "" || strings.TrimSpace(body.SessionID) != "" {
		primaryDirs := g.candidateBaseDirs(body.Directory, body.SessionID)
		if len(primaryDirs) > 0 {
			primaryDir = primaryDirs[0]
		}
	}
	secondaryDirs := normalizeSecondaryWorkspaceDirs(primaryDir, body.WorkspaceFolders)

	items := make([]droppedPathInspection, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, raw := range paths {
		cleaned, ok := cleanDroppedPath(raw)
		if !ok {
			if strings.TrimSpace(raw) == "" {
				continue
			}
			items = append(items, droppedPathInspection{
				Path:        strings.TrimSpace(raw),
				Name:        filepath.Base(strings.TrimSpace(raw)),
				Kind:        "missing",
				Blocked:     true,
				BlockReason: "invalid",
			})
			continue
		}
		dedupeKey := strings.ToLower(filepath.ToSlash(cleaned))
		if _, exists := seen[dedupeKey]; exists {
			continue
		}
		seen[dedupeKey] = struct{}{}
		items = append(items, inspectOneDroppedPath(cleaned, primaryDir, secondaryDirs))
	}

	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func cleanDroppedPath(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		if u, err := url.Parse(s); err == nil && u.Path != "" {
			decoded := u.Path
			if unescaped, uErr := url.PathUnescape(u.Path); uErr == nil {
				decoded = unescaped
			}
			if len(decoded) >= 4 && decoded[0] == '/' && decoded[2] == ':' &&
				((decoded[1] >= 'A' && decoded[1] <= 'Z') || (decoded[1] >= 'a' && decoded[1] <= 'z')) {
				decoded = decoded[1:]
			}
			s = decoded
		} else {
			s = strings.TrimSpace(s[len("file://"):])
			if unescaped, uErr := url.PathUnescape(s); uErr == nil {
				s = unescaped
			}
		}
	}
	s = strings.TrimSpace(expandUserPath(s))
	if s == "" || !filepath.IsAbs(s) {
		return "", false
	}
	return filepath.Clean(s), true
}

func normalizeSecondaryWorkspaceDirs(primaryDir string, rawDirs []string) []string {
	out := make([]string, 0, len(rawDirs))
	seen := make(map[string]struct{}, len(rawDirs)+1)
	if primaryDir != "" {
		seen[strings.ToLower(filepath.ToSlash(canonicalPath(primaryDir)))] = struct{}{}
	}
	for _, raw := range rawDirs {
		cleaned, ok := cleanDroppedPath(raw)
		if !ok {
			continue
		}
		key := strings.ToLower(filepath.ToSlash(canonicalPath(cleaned)))
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, cleaned)
	}
	return out
}

func inspectOneDroppedPath(cleaned, primaryDir string, secondaryDirs []string) droppedPathInspection {
	name := filepath.Base(cleaned)
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = cleaned
	}

	linfo, err := os.Lstat(cleaned)
	if err != nil {
		return droppedPathInspection{
			Path:        cleaned,
			Name:        name,
			Kind:        "missing",
			Blocked:     true,
			BlockReason: "not_found",
		}
	}

	effectivePath := cleaned
	statInfo := linfo
	isSymlink := linfo.Mode()&os.ModeSymlink != 0
	if isSymlink {
		resolved, symErr := filepath.EvalSymlinks(cleaned)
		if symErr != nil || strings.TrimSpace(resolved) == "" {
			return droppedPathInspection{
				Path:        cleaned,
				Name:        name,
				Kind:        "missing",
				Blocked:     true,
				BlockReason: "symlink",
			}
		}
		effectivePath = filepath.Clean(resolved)
		st, statErr := os.Stat(effectivePath)
		if statErr != nil {
			return droppedPathInspection{
				Path:        cleaned,
				Name:        name,
				Kind:        "missing",
				Blocked:     true,
				BlockReason: "symlink",
			}
		}
		statInfo = st
	}

	kind := "file"
	if statInfo.IsDir() {
		kind = "directory"
	}

	resolvedName := filepath.Base(effectivePath)
	inputName := ""
	if !strings.EqualFold(name, resolvedName) {
		inputName = name
	}

	if reason := droppedPathBlockReason(cleaned, effectivePath, primaryDir, kind == "directory"); reason != "" {
		return droppedPathInspection{
			Path:        effectivePath,
			Name:        resolvedName,
			InputName:   inputName,
			Kind:        kind,
			Blocked:     true,
			BlockReason: reason,
		}
	}

	scope, relPath := classifyDroppedScope(effectivePath, primaryDir, secondaryDirs)
	out := droppedPathInspection{
		Path:         effectivePath,
		Name:         resolvedName,
		InputName:    inputName,
		Kind:         kind,
		Scope:        scope,
		RelativePath: relPath,
	}
	if kind == "directory" {
		out.FileCount, out.Truncated = countVisibleDirectoryFiles(effectivePath, maxDroppedInspectFiles, maxDroppedInspectEntries, maxDroppedInspectDepth, droppedInspectBudget)
	}
	return out
}

func droppedPathBlockReason(rawPath, resolvedPath, primaryDir string, isDir bool) string {
	candidates := []string{rawPath}
	if resolvedPath != "" && resolvedPath != rawPath {
		candidates = append(candidates, resolvedPath)
	}
	for _, cand := range candidates {
		if isSensitiveCredentialPath(cand) {
			return "sensitive"
		}
	}
	if !isDir {
		for _, cand := range candidates {
			if isProtectedEnvFilename(filepath.Base(cand)) {
				return "sensitive"
			}
			if isProtectedDroppedFile(cand, primaryDir) {
				return "protected"
			}
		}
		return ""
	}
	for _, cand := range candidates {
		if filepath.Dir(cand) == cand {
			return "root"
		}
		if isProtectedPickedDirectory(cand) {
			return "sensitive"
		}
		if hasProtectedInternalDirSegment(cand, primaryDir) {
			return "protected"
		}
	}
	return ""
}

func isProtectedSegmentName(seg string) bool {
	switch strings.ToLower(strings.TrimSpace(seg)) {
	case ".git", ".hoxi", ".opencode", ".claude", ".agents":
		return true
	default:
		return false
	}
}

func hasProtectedInternalDirSegment(targetPath, primaryDir string) bool {
	// If targetPath is inside the active primaryDir (which may itself live under
	// <repo>/.hoxi/worktrees/<id>), only inspect segments relative to primaryDir
	// so legitimate folders inside an isolated worktree are allowed while
	// <worktree>/.git or <worktree>/.hoxi stay blocked.
	if primaryDir != "" && isPathWithinDir(primaryDir, targetPath) {
		cleanBase, baseOK := resolveGatewayPathWithSymlinks(primaryDir, 0)
		cleanTarget, targetOK := resolveGatewayPathWithSymlinks(targetPath, 0)
		if baseOK && targetOK {
			if rel, err := filepath.Rel(cleanBase, cleanTarget); err == nil {
				if rel == "." {
					return false
				}
				for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
					if isProtectedSegmentName(seg) {
						return true
					}
				}
				return false
			}
		}
	}
	for _, seg := range strings.Split(filepath.ToSlash(canonicalPath(targetPath)), "/") {
		if isProtectedSegmentName(seg) {
			return true
		}
	}
	return false
}

func isProtectedEnvFilename(base string) bool {
	lower := strings.ToLower(strings.TrimSpace(base))
	if lower == ".env" {
		return true
	}
	if !strings.HasPrefix(lower, ".env.") {
		return false
	}
	suffix := strings.TrimPrefix(lower, ".env.")
	switch suffix {
	case "example", "sample", "template", "dist", "defaults", "schema":
		return false
	}
	for _, safeEnd := range []string{".example", ".sample", ".template"} {
		if strings.HasSuffix(suffix, safeEnd) {
			return false
		}
	}
	return true
}

func isProtectedDroppedFile(targetPath, primaryDir string) bool {
	base := strings.ToLower(filepath.Base(targetPath))
	if base == "hoxi.json" || base == ".envrc" {
		return true
	}
	slash := strings.ToLower(filepath.ToSlash(canonicalPath(targetPath)))
	if strings.HasSuffix(slash, "/.vscode/settings.json") {
		return true
	}
	return hasProtectedInternalDirSegment(filepath.Dir(targetPath), primaryDir)
}

func classifyDroppedScope(targetPath, primaryDir string, secondaryDirs []string) (scope string, relPath string) {
	if primaryDir != "" && isPathWithinDir(primaryDir, targetPath) {
		cleanBase, baseOK := resolveGatewayPathWithSymlinks(primaryDir, 0)
		cleanTarget, targetOK := resolveGatewayPathWithSymlinks(targetPath, 0)
		if baseOK && targetOK {
			if rel, err := filepath.Rel(cleanBase, cleanTarget); err == nil {
				return "inside", filepath.ToSlash(rel)
			}
		}
		return "inside", ""
	}
	for _, sec := range secondaryDirs {
		if isPathWithinDir(sec, targetPath) {
			return "workspace", ""
		}
	}
	return "outside", ""
}

func countVisibleDirectoryFiles(root string, maxFiles, maxEntries, maxDepth int, budget time.Duration) (int, bool) {
	deadline := time.Now().Add(budget)
	files := 0
	entries := 0
	truncated := false
	baseClean := filepath.Clean(root)

	_ = filepath.WalkDir(baseClean, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if p == baseClean {
			return nil
		}
		entries++
		if entries > maxEntries || time.Now().After(deadline) {
			truncated = true
			return filepath.SkipAll
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(baseClean, p)
		if err != nil {
			return nil
		}
		depth := strings.Count(filepath.ToSlash(rel), "/") + 1
		if d.IsDir() {
			if skipWorkspaceAssetDir(d.Name()) || isProtectedSegmentName(d.Name()) || isSensitiveCredentialPath(p) {
				return filepath.SkipDir
			}
			if depth > maxDepth {
				truncated = true
				return filepath.SkipDir
			}
			return nil
		}
		if skipWorkspaceAssetFile(d.Name()) || isSensitiveCredentialPath(p) {
			return nil
		}
		files++
		if files >= maxFiles {
			truncated = true
			return filepath.SkipAll
		}
		return nil
	})
	return files, truncated
}
