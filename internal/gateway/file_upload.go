package gateway

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/attachment"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const (
	maxWorkspaceUploadBytes     = 15 << 20 // 15 MiB decoded file size ceiling
	maxWorkspaceUploadJSONBytes = 22 << 20 // 15 MiB base64-encoded JSON + metadata headroom
	// The encrypted JSON body is itself base64 encoded in the envelope.
	maxWorkspaceUploadEnvelopeBytes = (maxWorkspaceUploadJSONBytes+2)/3*4 + (4 << 10)
)

var (
	errUploadFileTooLarge = errors.New("file exceeds 15 MB upload limit")
	errUploadFileExists   = errors.New("file already exists")
)

type workspaceUploadRequest struct {
	Directory string
	SessionID string
	RelDir    string
	Filename  string
	Mime      string
	Conflict  string
	Data      []byte
}

// handleFileUpload writes a user-uploaded file into an existing directory inside
// a registered workspace or session worktree. Supports both multipart/form-data
// (direct LAN/non-E2EE) and application/json with base64/dataUrl (required when
// hoxi-e2ee-v1 encrypts the request body).
func (g *Gateway) handleFileUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}

	req, status, err := parseWorkspaceUploadRequest(w, r)
	if err != nil {
		writeJSONError(w, status, err.Error())
		return
	}

	dirs := g.candidateBaseDirs(req.Directory, req.SessionID)
	if len(dirs) == 0 || strings.TrimSpace(dirs[0]) == "" {
		writeJSONError(w, http.StatusForbidden, "workspace directory is unavailable")
		return
	}
	baseDir := dirs[0]
	if !g.tunnelFilePathAllowed(baseDir, req.SessionID) {
		writeJSONError(w, http.StatusForbidden, "path is outside the workspace")
		return
	}
	if protectedWorkspacePath(baseDir) {
		writeJSONError(w, http.StatusForbidden, "uploading into a sensitive directory is forbidden")
		return
	}

	cleanRelDir, err := parseWorkspaceUploadRelDir(req.RelDir)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	safeName, err := sanitizeWorkspaceUploadFilename(req.Filename)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	targetDir := baseDir
	if cleanRelDir != "" {
		targetDir = filepath.Join(baseDir, filepath.FromSlash(cleanRelDir))
	}
	if !isPathWithinDir(baseDir, targetDir) || !g.tunnelFilePathAllowed(targetDir, req.SessionID) {
		writeJSONError(w, http.StatusForbidden, "path is outside the workspace")
		return
	}
	if protectedWorkspacePath(targetDir) ||
		(cleanRelDir != "" && hoxipaths.IsDeniedDocOrSpreadsheetPath(cleanRelDir)) {
		writeJSONError(w, http.StatusForbidden, "uploading into a protected directory is forbidden")
		return
	}
	targetInfo, err := os.Stat(targetDir)
	if err != nil {
		if os.IsNotExist(err) {
			writeJSONError(w, http.StatusNotFound, "target directory not found")
			return
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !targetInfo.IsDir() {
		writeJSONError(w, http.StatusBadRequest, "target path is not a directory")
		return
	}

	initialRelPath := safeName
	if cleanRelDir != "" {
		initialRelPath = path.Join(cleanRelDir, safeName)
	}
	initialDestPath := filepath.Join(targetDir, safeName)
	if err := g.validateWorkspaceUploadDestination(baseDir, targetDir, initialDestPath, initialRelPath, req.SessionID); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}

	if existingInfo, statErr := os.Lstat(initialDestPath); statErr == nil {
		if existingInfo.IsDir() || existingInfo.Mode()&os.ModeSymlink != 0 {
			if req.Conflict != "rename" {
				writeJSON(w, http.StatusConflict, map[string]any{
					"error": "a directory or symlink already exists at this path",
					"code":  "file_exists",
					"path":  initialRelPath,
				})
				return
			}
		} else if req.Conflict == "fail" {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": errUploadFileExists.Error(),
				"code":  "file_exists",
				"path":  initialRelPath,
			})
			return
		}
	}

	finalName, renamed, err := g.commitWorkspaceUploadFile(
		baseDir, targetDir, cleanRelDir, safeName, req.SessionID, req.Conflict, req.Data,
	)
	if err != nil {
		if errors.Is(err, errUploadFileExists) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": errUploadFileExists.Error(),
				"code":  "file_exists",
				"path":  initialRelPath,
			})
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	finalRelPath := finalName
	if cleanRelDir != "" {
		finalRelPath = path.Join(cleanRelDir, finalName)
	}
	finalAbsPath := filepath.Join(targetDir, finalName)
	detectedMime := strings.TrimSpace(req.Mime)
	if detectedMime == "" || strings.EqualFold(detectedMime, "application/octet-stream") {
		head := req.Data
		if len(head) > 512 {
			head = head[:512]
		}
		detectedMime = attachment.DetectFileMimeType(finalAbsPath, head)
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(finalName)), ".")

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"name":      finalName,
		"path":      finalRelPath,
		"size":      len(req.Data),
		"mime":      detectedMime,
		"extension": ext,
		"renamed":   renamed,
	})
}

func (g *Gateway) validateWorkspaceUploadDestination(baseDir, targetDir, destPath, relPath, sessionID string) error {
	if !isPathWithinDir(targetDir, destPath) || !isPathWithinDir(baseDir, destPath) || !g.tunnelFilePathAllowed(destPath, sessionID) {
		return errors.New("path is outside the workspace")
	}
	if protectedWorkspacePath(destPath) || isProtectedDroppedFile(destPath, baseDir) || hoxipaths.IsDeniedDocOrSpreadsheetPath(relPath) {
		return errors.New("uploading to a protected file path is forbidden")
	}
	return nil
}

func (g *Gateway) commitWorkspaceUploadFile(
	baseDir, targetDir, cleanRelDir, safeName, sessionID, conflict string,
	data []byte,
) (string, bool, error) {
	// Pin the directory across staging and publication, including the fallback
	// for volumes without hard links. Only single-component names reach Root.
	root, err := os.OpenRoot(targetDir)
	if err != nil {
		return "", false, errors.New("failed to open upload directory")
	}
	defer root.Close()
	pinned, err := root.Stat(".")
	if err != nil || protectedWorkspacePath(targetDir) || !isPathWithinDir(baseDir, targetDir) || !g.tunnelFilePathAllowed(targetDir, sessionID) {
		return "", false, errors.New("upload directory unavailable")
	}
	if current, err := os.Stat(targetDir); err != nil || !os.SameFile(pinned, current) {
		return "", false, errors.New("upload directory changed")
	}
	tmpPath := ".hoxi-upload-" + rand.Text() + ".tmp"
	tmpFile, err := root.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", false, errors.New("failed to create temporary upload file")
	}
	defer root.Remove(tmpPath)
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return "", false, errors.New("failed to write uploaded file")
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return "", false, errors.New("failed to flush uploaded file")
	}
	if err := tmpFile.Close(); err != nil {
		return "", false, errors.New("failed to finalize uploaded file")
	}

	if conflict == "overwrite" {
		if info, statErr := root.Lstat(safeName); statErr == nil && !info.Mode().IsRegular() {
			return "", false, errUploadFileExists
		} else if statErr != nil && !os.IsNotExist(statErr) {
			return "", false, errors.New("failed to inspect upload destination")
		}
		if err := root.Rename(tmpPath, safeName); err != nil {
			return "", false, errors.New("failed to save uploaded file")
		}
		return safeName, false, nil
	}

	if conflict == "fail" {
		if err := linkOrCreateExclusive(root, tmpPath, safeName); err != nil {
			return "", false, err
		}
		return safeName, false, nil
	}

	// conflict == "rename"
	ext := filepath.Ext(safeName)
	stem := strings.TrimSuffix(safeName, ext)
	for i := 1; i <= 9999; i++ {
		candName := safeName
		if i > 1 {
			candName = fmt.Sprintf("%s_%d%s", stem, i, ext)
		}
		candRel := candName
		if cleanRelDir != "" {
			candRel = path.Join(cleanRelDir, candName)
		}
		candPath := filepath.Join(targetDir, candName)
		if err := g.validateWorkspaceUploadDestination(baseDir, targetDir, candPath, candRel, sessionID); err != nil {
			return "", false, err
		}
		err := linkOrCreateExclusive(root, tmpPath, candName)
		if err == nil {
			return candName, i > 1, nil
		}
		if errors.Is(err, errUploadFileExists) {
			continue
		}
		return "", false, err
	}
	return "", false, errors.New("too many files with the same name in directory")
}

func parseWorkspaceUploadRequest(w http.ResponseWriter, r *http.Request) (workspaceUploadRequest, int, error) {
	q := r.URL.Query()
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	var req workspaceUploadRequest

	if strings.HasPrefix(ct, "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, maxWorkspaceUploadBytes+(1<<20))
		if err := r.ParseMultipartForm(maxWorkspaceUploadBytes + (1 << 20)); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				return req, http.StatusRequestEntityTooLarge, errUploadFileTooLarge
			}
			return req, http.StatusBadRequest, errors.New("failed to parse multipart upload: " + err.Error())
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		file, hdr, err := r.FormFile("file")
		if err != nil {
			return req, http.StatusBadRequest, errors.New("file field is required")
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, maxWorkspaceUploadBytes+1))
		if err != nil {
			return req, http.StatusBadRequest, errors.New("failed to read uploaded file")
		}
		if len(data) > maxWorkspaceUploadBytes {
			return req, http.StatusRequestEntityTooLarge, errUploadFileTooLarge
		}
		if len(data) == 0 {
			return req, http.StatusBadRequest, errors.New("empty file upload")
		}
		req = workspaceUploadRequest{
			Directory: firstNonEmptyUploadField(r.FormValue("directory"), q.Get("directory")),
			SessionID: firstNonEmptyUploadField(r.FormValue("sessionID"), q.Get("sessionID")),
			RelDir:    firstNonEmptyUploadField(r.FormValue("path"), q.Get("path")),
			Filename:  firstNonEmptyUploadField(r.FormValue("filename"), hdr.Filename),
			Mime:      firstNonEmptyUploadField(r.FormValue("mime"), hdr.Header.Get("Content-Type")),
			Conflict:  firstNonEmptyUploadField(r.FormValue("conflict"), q.Get("conflict")),
			Data:      data,
		}
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, maxWorkspaceUploadJSONBytes)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				return req, http.StatusRequestEntityTooLarge, errUploadFileTooLarge
			}
			return req, http.StatusBadRequest, errors.New("failed to read upload request body")
		}
		var payload struct {
			Directory     string `json:"directory"`
			SessionID     string `json:"sessionID"`
			Path          string `json:"path"`
			Filename      string `json:"filename"`
			Mime          string `json:"mime"`
			Conflict      string `json:"conflict"`
			ContentBase64 string `json:"contentBase64"`
			DataURL       string `json:"dataUrl"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return req, http.StatusBadRequest, errors.New("invalid JSON upload payload")
		}
		data, mimeFromDataURL, status, decErr := decodeWorkspaceUploadBytes(payload.ContentBase64, payload.DataURL)
		if decErr != nil {
			return req, status, decErr
		}
		req = workspaceUploadRequest{
			Directory: firstNonEmptyUploadField(payload.Directory, q.Get("directory")),
			SessionID: firstNonEmptyUploadField(payload.SessionID, q.Get("sessionID")),
			RelDir:    firstNonEmptyUploadField(payload.Path, q.Get("path")),
			Filename:  payload.Filename,
			Mime:      firstNonEmptyUploadField(payload.Mime, mimeFromDataURL),
			Conflict:  firstNonEmptyUploadField(payload.Conflict, q.Get("conflict")),
			Data:      data,
		}
	}

	conflict, err := normalizeUploadConflictPolicy(req.Conflict)
	if err != nil {
		return req, http.StatusBadRequest, err
	}
	req.Conflict = conflict
	return req, http.StatusOK, nil
}

func decodeWorkspaceUploadBytes(contentBase64, dataURL string) ([]byte, string, int, error) {
	b64 := strings.TrimSpace(contentBase64)
	mimeType := ""
	if rawURL := strings.TrimSpace(dataURL); rawURL != "" {
		if !strings.HasPrefix(strings.ToLower(rawURL), "data:") {
			return nil, "", http.StatusBadRequest, errors.New("invalid dataUrl format")
		}
		comma := strings.IndexByte(rawURL, ',')
		if comma < 0 {
			return nil, "", http.StatusBadRequest, errors.New("invalid dataUrl format")
		}
		meta := rawURL[5:comma]
		if !strings.Contains(strings.ToLower(meta), ";base64") {
			return nil, "", http.StatusBadRequest, errors.New("dataUrl must be base64-encoded")
		}
		if semi := strings.IndexByte(meta, ';'); semi > 0 {
			mimeType = strings.TrimSpace(meta[:semi])
		}
		b64 = strings.TrimSpace(rawURL[comma+1:])
	}
	if b64 == "" {
		return nil, "", http.StatusBadRequest, errors.New("empty file upload: contentBase64 or dataUrl is required")
	}
	cleaned := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, b64)
	if base64.StdEncoding.DecodedLen(len(cleaned)) > maxWorkspaceUploadBytes+4 {
		return nil, "", http.StatusRequestEntityTooLarge, errUploadFileTooLarge
	}
	decoded, err := base64.StdEncoding.DecodeString(cleaned)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(cleaned)
		if err != nil {
			return nil, "", http.StatusBadRequest, errors.New("invalid base64 file content")
		}
	}
	if len(decoded) == 0 {
		return nil, "", http.StatusBadRequest, errors.New("empty file upload")
	}
	if len(decoded) > maxWorkspaceUploadBytes {
		return nil, "", http.StatusRequestEntityTooLarge, errUploadFileTooLarge
	}
	return decoded, mimeType, http.StatusOK, nil
}

func normalizeUploadConflictPolicy(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "fail":
		return "fail", nil
	case "rename":
		return "rename", nil
	case "overwrite":
		return "overwrite", nil
	default:
		return "", errors.New("invalid conflict policy: must be fail, rename, or overwrite")
	}
}

func parseWorkspaceUploadRelDir(raw string) (string, error) {
	s := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if s == "" || s == "." {
		return "", nil
	}
	if strings.ContainsRune(s, 0) || strings.HasPrefix(s, "/") || filepath.IsAbs(s) {
		return "", errors.New("invalid upload directory path")
	}
	if len(s) >= 2 && s[1] == ':' && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) {
		return "", errors.New("invalid upload directory path")
	}
	trimmed := strings.TrimSuffix(s, "/")
	if trimmed == "" || trimmed == "." {
		return "", nil
	}
	parts := strings.Split(trimmed, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return "", errors.New("invalid upload directory path")
		}
	}
	return strings.Join(parts, "/"), nil
}

func sanitizeWorkspaceUploadFilename(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "." || trimmed == ".." {
		return "", errors.New("filename is required")
	}
	if strings.ContainsAny(trimmed, "/\\\x00") {
		return "", errors.New("invalid filename")
	}
	var b strings.Builder
	for _, r := range trimmed {
		switch {
		case r < 0x20 || r == 0x7f:
			continue
		case r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimRight(strings.TrimSpace(b.String()), ". ")
	if out == "" || out == "." || out == ".." {
		return "", errors.New("invalid filename")
	}
	runes := []rune(out)
	if len(runes) > 200 {
		ext := filepath.Ext(out)
		extRunes := []rune(ext)
		if len(extRunes) > 24 {
			ext = ""
			extRunes = nil
		}
		stem := strings.TrimSuffix(out, ext)
		stemRunes := []rune(stem)
		maxStem := 200 - len(extRunes)
		if maxStem < 1 {
			maxStem = 1
		}
		if len(stemRunes) > maxStem {
			stem = string(stemRunes[:maxStem])
		}
		out = strings.TrimRight(stem, ". ") + ext
	}
	if out == "" || out == "." || out == ".." {
		return "", errors.New("invalid filename")
	}
	return out, nil
}

func firstNonEmptyUploadField(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
