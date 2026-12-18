package gateway

import (
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/hoxiai/hoxi/internal/attachment"
)

const (
	defaultAssetListLimit = 200
	maxAssetListLimit     = 500
	maxAssetScanEntries   = 20000
	maxAssetScanDepth     = 8
)

type workspaceAssetItem struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Dir     string `json:"dir"`
	Zone    string `json:"zone"`
	Kind    string `json:"kind"`
	Mime    string `json:"mime"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"modTime"`
	URL     string `json:"url"`
}

type workspaceAssetFolder struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	FileCount int    `json:"fileCount"`
}

type workspaceAssetsCounts struct {
	All       int `json:"all"`
	Inputs    int `json:"inputs"`
	Outputs   int `json:"outputs"`
	Workspace int `json:"workspace"`
}

type workspaceAssetsResponse struct {
	Directory string                 `json:"directory"`
	Subpath   string                 `json:"subpath"`
	Truncated bool                   `json:"truncated"`
	Counts    workspaceAssetsCounts  `json:"counts"`
	Folders   []workspaceAssetFolder `json:"folders"`
	Assets    []workspaceAssetItem   `json:"assets"`
}

var validAssetKinds = map[string]bool{
	"image":       true,
	"video":       true,
	"audio":       true,
	"pdf":         true,
	"spreadsheet": true,
	"document":    true,
	"text":        true,
}

func skipWorkspaceAssetDir(name string) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "node_modules", "dist", "build", "target", "vendor",
		"coverage", "pods", "deriveddata", "go-build", "go-build-cache",
		"__pycache__", "venv":
		return true
	}
	return false
}

func skipWorkspaceAssetFile(name string) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "thumbs.db", "desktop.ini", "hoxi.json":
		return true
	}
	return false
}

func classifyWorkspaceAsset(name string) (kind string, mime string) {
	ext := strings.ToLower(filepath.Ext(name))
	if ext == "" {
		return "", ""
	}
	switch ext {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".tif", ".tiff", ".svg", ".heic", ".heif", ".avif":
		mime = attachment.DetectFileMimeType(name, nil)
		if mime == "application/octet-stream" {
			switch ext {
			case ".heic":
				mime = "image/heic"
			case ".heif":
				mime = "image/heif"
			case ".tif", ".tiff":
				mime = "image/tiff"
			default:
				mime = "image/png"
			}
		}
		return "image", mime
	case ".mp4", ".mov", ".webm", ".mkv", ".avi", ".m4v":
		return "video", attachment.DetectFileMimeType(name, nil)
	case ".mp3", ".wav", ".m4a", ".aac", ".ogg", ".oga", ".opus", ".flac":
		return "audio", attachment.DetectFileMimeType(name, nil)
	case ".pdf":
		return "pdf", "application/pdf"
	case ".xlsx", ".xls", ".ods", ".csv", ".tsv":
		return "spreadsheet", attachment.DetectFileMimeType(name, nil)
	case ".docx", ".doc", ".pptx", ".ppt", ".rtf":
		return "document", attachment.DetectFileMimeType(name, nil)
	case ".txt", ".md", ".markdown", ".mdx", ".json", ".jsonl", ".yaml", ".yml", ".toml", ".xml", ".srt", ".vtt", ".ass", ".log", ".ini", ".conf", ".html", ".css", ".sql":
		mime = attachment.DetectFileMimeType(name, nil)
		if mime == "application/octet-stream" {
			switch ext {
			case ".json", ".jsonl":
				mime = "application/json"
			case ".xml":
				mime = "application/xml"
			case ".html":
				mime = "text/html"
			case ".css":
				mime = "text/css"
			default:
				mime = "text/plain"
			}
		}
		return "text", mime
	default:
		return "", ""
	}
}

func workspaceAssetZone(relSlash string) string {
	switch {
	case relSlash == "inputs" || strings.HasPrefix(relSlash, "inputs/"):
		return "inputs"
	case relSlash == "outputs" || strings.HasPrefix(relSlash, "outputs/"):
		return "outputs"
	default:
		return "workspace"
	}
}

func parseAssetKindsParam(raw string) (map[string]bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return validAssetKinds, nil
	}
	out := make(map[string]bool)
	for _, part := range strings.Split(trimmed, ",") {
		k := strings.ToLower(strings.TrimSpace(part))
		if k == "" {
			continue
		}
		if !validAssetKinds[k] {
			return nil, errors.New("unsupported asset kind: " + k)
		}
		out[k] = true
	}
	if len(out) == 0 {
		return nil, errors.New("kinds parameter is empty")
	}
	return out, nil
}

func validateAssetSubpath(cDir, rawSubpath string) (cleanRel string, scanRoot string, exists bool, err error) {
	trimmed := strings.TrimSpace(rawSubpath)
	if trimmed == "" || trimmed == "." {
		return "", cDir, true, nil
	}
	if strings.Contains(trimmed, "\\") || strings.HasPrefix(trimmed, "/") || strings.HasSuffix(trimmed, "/") {
		return "", "", false, errors.New("invalid subpath")
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return "", "", false, errors.New("invalid subpath")
		}
	}
	parts := strings.Split(trimmed, "/")
	if len(parts) > maxAssetScanDepth {
		return "", "", false, errors.New("subpath exceeds maximum depth")
	}
	cur := cDir
	missing := false
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." || skipWorkspaceAssetDir(seg) {
			return "", "", false, errors.New("invalid subpath segment")
		}
		cur = filepath.Join(cur, seg)
		if !isPathWithinDir(cDir, cur) || isSensitiveCredentialPath(cur) {
			return "", "", false, errors.New("subpath escapes workspace")
		}
		if missing {
			continue
		}
		info, lstatErr := os.Lstat(cur)
		if lstatErr != nil {
			if os.IsNotExist(lstatErr) {
				missing = true
				continue
			}
			return "", "", false, lstatErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", "", false, errors.New("symlink subpath is forbidden")
		}
		if !info.IsDir() {
			return "", "", false, errors.New("subpath is not a directory")
		}
	}
	return strings.Join(parts, "/"), cur, !missing, nil
}

// handleFileAssets lists reusable non-sensitive files inside a registered
// desktop workspace so workflows can pick existing footage, audio, images,
// and documents without re-uploading duplicates into inputs/.
func (g *Gateway) handleFileAssets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	if isRemoteRequest(r) {
		writeJSONError(w, http.StatusForbidden, "workspace asset browsing is desktop-only")
		return
	}

	q := r.URL.Query()
	rawDir := strings.TrimSpace(q.Get("directory"))
	sessionID := strings.TrimSpace(q.Get("sessionID"))
	if rawDir == "" {
		if dirs := g.candidateBaseDirs("", sessionID); len(dirs) > 0 {
			rawDir = dirs[0]
		} else {
			rawDir = g.rootDir
		}
	}
	cDir, _, ok := g.isRegisteredWorkspaceOrSandbox(rawDir, g.allowedWorkspaceRoots())
	if !ok {
		writeJSONError(w, http.StatusForbidden, "directory is not a registered workspace")
		return
	}
	if isSensitiveCredentialPath(cDir) {
		writeJSONError(w, http.StatusForbidden, "access to sensitive directory is forbidden")
		return
	}

	allowedKinds, err := parseAssetKindsParam(q.Get("kinds"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	recursive := true
	if rawRec := strings.TrimSpace(q.Get("recursive")); rawRec != "" {
		switch rawRec {
		case "0", "false":
			recursive = false
		case "1", "true":
			recursive = true
		default:
			writeJSONError(w, http.StatusBadRequest, "invalid recursive parameter")
			return
		}
	}

	limit := defaultAssetListLimit
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		n, parseErr := strconv.Atoi(rawLimit)
		if parseErr != nil || n <= 0 || n > maxAssetListLimit {
			writeJSONError(w, http.StatusBadRequest, "invalid limit parameter")
			return
		}
		limit = n
	}

	cleanSubpath, scanRoot, exists, subErr := validateAssetSubpath(cDir, q.Get("subpath"))
	if subErr != nil {
		writeJSONError(w, http.StatusBadRequest, subErr.Error())
		return
	}

	resp := workspaceAssetsResponse{
		Directory: cDir,
		Subpath:   cleanSubpath,
		Folders:   []workspaceAssetFolder{},
		Assets:    []workspaceAssetItem{},
	}
	if !exists {
		writeJSON(w, http.StatusOK, resp)
		return
	}

	queryLower := strings.ToLower(strings.TrimSpace(q.Get("q")))
	folderMap := make(map[string]*workspaceAssetFolder)
	var matched []workspaceAssetItem

	addAsset := func(target string, info fs.FileInfo) {
		if !info.Mode().IsRegular() {
			return
		}
		name := info.Name()
		if skipWorkspaceAssetFile(name) || isSensitiveCredentialPath(target) || !isPathWithinDir(cDir, target) {
			return
		}
		kind, mimeType := classifyWorkspaceAsset(name)
		if kind == "" || !allowedKinds[kind] {
			return
		}
		rel, relErr := filepath.Rel(cDir, target)
		if relErr != nil || rel == "." || strings.HasPrefix(rel, "..") {
			return
		}
		relSlash := filepath.ToSlash(rel)
		if queryLower != "" &&
			!strings.Contains(strings.ToLower(name), queryLower) &&
			!strings.Contains(strings.ToLower(relSlash), queryLower) {
			return
		}

		zone := workspaceAssetZone(relSlash)
		resp.Counts.All++
		switch zone {
		case "inputs":
			resp.Counts.Inputs++
		case "outputs":
			resp.Counts.Outputs++
		default:
			resp.Counts.Workspace++
		}

		if subRel, err := filepath.Rel(scanRoot, target); err == nil {
			subSlash := filepath.ToSlash(subRel)
			if slashIdx := strings.IndexByte(subSlash, '/'); slashIdx > 0 {
				top := subSlash[:slashIdx]
				if folder, ok := folderMap[top]; ok {
					folder.FileCount++
				}
			}
		}

		parentDir := filepath.ToSlash(filepath.Dir(relSlash))
		if parentDir == "." {
			parentDir = ""
		}
		contentURL := "/api/hoxi/file/content?path=" + url.QueryEscape(relSlash) +
			"&directory=" + url.QueryEscape(cDir) + "&raw=1"
		matched = append(matched, workspaceAssetItem{
			Name:    name,
			Path:    relSlash,
			Dir:     parentDir,
			Zone:    zone,
			Kind:    kind,
			Mime:    mimeType,
			Size:    info.Size(),
			ModTime: info.ModTime().UnixMilli(),
			URL:     contentURL,
		})
	}

	if !recursive {
		entries, readErr := os.ReadDir(scanRoot)
		if readErr != nil {
			writeJSONError(w, http.StatusBadRequest, readErr.Error())
			return
		}
		for _, entry := range entries {
			if entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			name := entry.Name()
			target := filepath.Join(scanRoot, name)
			if !isPathWithinDir(cDir, target) || isSensitiveCredentialPath(target) {
				continue
			}
			if entry.IsDir() {
				if skipWorkspaceAssetDir(name) {
					continue
				}
				rel, relErr := filepath.Rel(cDir, target)
				if relErr == nil && rel != "." && !strings.HasPrefix(rel, "..") {
					folderMap[name] = &workspaceAssetFolder{
						Name: name,
						Path: filepath.ToSlash(rel),
					}
				}
				continue
			}
			info, infoErr := entry.Info()
			if infoErr != nil {
				continue
			}
			addAsset(target, info)
		}
	} else {
		scanned := 0
		walkErr := filepath.WalkDir(scanRoot, func(target string, entry fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if target == scanRoot {
				return nil
			}
			name := entry.Name()
			if entry.Type()&os.ModeSymlink != 0 {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !isPathWithinDir(cDir, target) || isSensitiveCredentialPath(target) {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.IsDir() {
				if skipWorkspaceAssetDir(name) {
					return filepath.SkipDir
				}
				subRel, subErr := filepath.Rel(scanRoot, target)
				if subErr != nil || subRel == "." || strings.HasPrefix(subRel, "..") {
					return filepath.SkipDir
				}
				depth := 1 + strings.Count(filepath.ToSlash(subRel), "/")
				if depth == 1 {
					if rel, relErr := filepath.Rel(cDir, target); relErr == nil && rel != "." && !strings.HasPrefix(rel, "..") {
						folderMap[name] = &workspaceAssetFolder{
							Name: name,
							Path: filepath.ToSlash(rel),
						}
					}
				}
				if depth >= maxAssetScanDepth {
					resp.Truncated = true
					return filepath.SkipDir
				}
				return nil
			}
			scanned++
			if scanned > maxAssetScanEntries {
				resp.Truncated = true
				return fs.SkipAll
			}
			info, infoErr := entry.Info()
			if infoErr != nil {
				return nil
			}
			addAsset(target, info)
			return nil
		})
		if walkErr != nil {
			writeJSONError(w, http.StatusInternalServerError, walkErr.Error())
			return
		}
	}

	folders := make([]workspaceAssetFolder, 0, len(folderMap))
	for _, f := range folderMap {
		folders = append(folders, *f)
	}
	sort.Slice(folders, func(i, j int) bool {
		return strings.ToLower(folders[i].Name) < strings.ToLower(folders[j].Name)
	})
	resp.Folders = folders

	sort.Slice(matched, func(i, j int) bool {
		if matched[i].ModTime != matched[j].ModTime {
			return matched[i].ModTime > matched[j].ModTime
		}
		return strings.ToLower(matched[i].Path) < strings.ToLower(matched[j].Path)
	})
	if len(matched) > limit {
		resp.Truncated = true
		matched = matched[:limit]
	}
	if matched != nil {
		resp.Assets = matched
	}

	writeJSON(w, http.StatusOK, resp)
}
