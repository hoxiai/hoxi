package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/hoxiai/hoxi/internal/attachment"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

func (g *Gateway) handleFileContent(w http.ResponseWriter, r *http.Request) {
	remote := isRemoteRequest(r)
	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) || rawPath == "" {
		// Remote requests never fall through to the OpenCode proxy.
		if remote {
			writeJSONError(w, http.StatusForbidden, "route is not available for remote controllers")
			return
		}
		g.proxy.ServeHTTP(w, r)
		return
	}
	if r.Method == http.MethodHead && r.URL.Query().Get("raw") != "1" {
		writeJSONError(w, http.StatusMethodNotAllowed, "HEAD is only supported for raw file previews")
		return
	}
	rawDir := strings.TrimSpace(r.URL.Query().Get("directory"))
	sessionID := strings.TrimSpace(r.URL.Query().Get("sessionID"))
	preview := r.URL.Query().Get("preview")
	summary := preview == "summary"
	exact := summary || preview == "exact"

	cleanedPreview, _ := cleanRequestedFilePath(rawPath)
	// Passive result cards must never search for a same-named file, prompt for
	// credentials, materialize an attachment, or read outside their session.
	if summary && (remote || rawDir == "" || sessionID == "" || !filepath.IsLocal(cleanedPreview) || r.URL.Query().Get("raw") == "1") {
		writeJSONError(w, http.StatusForbidden, "file summary unavailable")
		return
	}
	// Remote controllers keep the hard 403 and are never offered a dialog.
	if remote && cleanedPreview != "" && isSensitiveCredentialPath(cleanedPreview) {
		writeJSONError(w, http.StatusForbidden, "access to sensitive credential file is forbidden")
		return
	}

	targetPath, info, outsideWorkspace, err := g.resolveLocalFileTarget(rawPath, rawDir, sessionID, !exact)
	// Absolute links to a retired worktree normally follow its parent repo.
	// An explicit result belongs to that worktree, not the parent's copy.
	if exact && filepath.IsAbs(cleanedPreview) && targetPath != filepath.Clean(cleanedPreview) {
		targetPath, info, outsideWorkspace, err = cleanedPreview, nil, true, os.ErrNotExist
	}
	sensitiveTarget := cleanedPreview != "" && isSensitiveCredentialPath(cleanedPreview)
	if targetPath != "" && isSensitiveCredentialPath(targetPath) {
		sensitiveTarget = true
	}
	if summary && (outsideWorkspace || sensitiveTarget) {
		writeJSONError(w, http.StatusForbidden, "file summary unavailable")
		return
	}
	if sensitiveTarget {
		confirmPath := targetPath
		if confirmPath == "" {
			confirmPath = cleanedPreview
		}
		if !g.confirmSensitiveFileAccess(r, confirmPath, "read", fileAccessLocale(r)) {
			writeJSONError(w, http.StatusForbidden, "access to sensitive credential file is forbidden")
			return
		}
	}
	// outsideWorkspace is judged against request-supplied directories too, so
	// remote reads must also land inside a registered workspace or worktree.
	// Checked before existence so the tunnel cannot probe arbitrary paths.
	if remote && (outsideWorkspace || !g.tunnelFilePathAllowed(targetPath, sessionID)) {
		writeJSONError(w, http.StatusForbidden, "path is outside the workspace")
		return
	}
	if !exact && err != nil && os.IsNotExist(err) && !outsideWorkspace {
		if matPath, matInfo, ok := g.tryMaterializePreviewAttachment(targetPath); ok {
			targetPath = matPath
			info = matInfo
			err = nil
		}
	}
	if err != nil {
		if os.IsNotExist(err) {
			writeJSONError(w, http.StatusNotFound, "file not found: "+rawPath)
			return
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if info.IsDir() {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error":            "path is a directory: " + rawPath,
			"isDirectory":      true,
			"resolvedPath":     targetPath,
			"outsideWorkspace": outsideWorkspace,
		})
		return
	}

	// Non-images and oversized images are stat-only, never parse a document
	// just because its row scrolled into view.
	const maxSummaryImageBytes = 4 << 20
	if summary {
		mime := attachment.DetectFileMimeType(targetPath, nil)
		if !info.Mode().IsRegular() || info.Size() > maxSummaryImageBytes || !strings.HasPrefix(mime, "image/") {
			writeJSON(w, http.StatusOK, map[string]any{"size": info.Size(), "content": ""})
			return
		}
	}
	f, err := os.Open(targetPath)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	defer f.Close()
	if openedInfo, statErr := f.Stat(); statErr != nil || openedInfo.IsDir() || !os.SameFile(info, openedInfo) {
		writeJSONError(w, http.StatusBadRequest, "file target changed during open")
		return
	} else {
		info = openedInfo
	}

	if summary {
		data, err := io.ReadAll(io.LimitReader(f, maxSummaryImageBytes+1))
		if err != nil || len(data) > maxSummaryImageBytes {
			writeJSONError(w, http.StatusBadRequest, "image summary unavailable")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"size": info.Size(), "type": "binary", "encoding": "base64",
			"mimeType": attachment.DetectFileMimeType(targetPath, data), "content": data,
		})
		return
	}
	if r.URL.Query().Get("raw") == "1" {
		var head [512]byte
		n, _ := f.Read(head[:])
		_, _ = f.Seek(0, io.SeekStart)
		mimeType := attachment.DetectFileMimeType(targetPath, head[:n])
		if mimeType != "" {
			w.Header().Set("Content-Type", mimeType)
		}
		w.Header().Set("Cache-Control", "private, max-age=60")
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
		return
	}

	data, err := io.ReadAll(io.LimitReader(f, maxLocalFilePreviewBytes))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	ext := strings.ToLower(filepath.Ext(targetPath))
	mimeType := attachment.DetectFileMimeType(targetPath, data)

	var sheets []attachment.SpreadsheetSheet
	var extractedText string
	if attachment.IsSpreadsheetExt(ext) {
		if parsed, sErr := attachment.ParseSpreadsheetFile(targetPath, 500); sErr == nil && len(parsed) > 0 {
			sheets = parsed
			if ext != ".csv" && ext != ".tsv" {
				extractedText = attachment.FormatSpreadsheetSheets(parsed)
			}
		}
	} else if attachment.IsExtractableDocExt(ext) {
		extractedText = attachment.ExtractFileText(targetPath, 64000)
	}

	if attachment.IsBinaryImageMime(mimeType) || bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		resp := map[string]any{
			"type":             "binary",
			"content":          base64.StdEncoding.EncodeToString(data),
			"encoding":         "base64",
			"mimeType":         mimeType,
			"resolvedPath":     targetPath,
			"outsideWorkspace": outsideWorkspace,
			"size":             info.Size(),
		}
		if len(sheets) > 0 {
			resp["sheets"] = sheets
		}
		if extractedText != "" {
			resp["extractedText"] = extractedText
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}

	resp := map[string]any{
		"type":             "text",
		"content":          string(data),
		"mimeType":         mimeType,
		"resolvedPath":     targetPath,
		"outsideWorkspace": outsideWorkspace,
		"size":             info.Size(),
	}
	if len(sheets) > 0 {
		resp["sheets"] = sheets
	}
	if extractedText != "" {
		resp["extractedText"] = extractedText
	}
	writeJSON(w, http.StatusOK, resp)
}

func (g *Gateway) tryMaterializePreviewAttachment(targetPath string) (string, os.FileInfo, bool) {
	if g == nil || g.runner == nil || targetPath == "" {
		return "", nil, false
	}
	attDir := filepath.Dir(targetPath)
	dotHoxiDir := filepath.Dir(attDir)
	if filepath.Base(attDir) != "attachments" || filepath.Base(dotHoxiDir) != ".hoxi" {
		return "", nil, false
	}
	base := filepath.Base(targetPath)
	if !strings.HasPrefix(base, "att_") {
		return "", nil, false
	}
	attID := base
	if idx := strings.IndexByte(base[4:], '_'); idx > 0 {
		attID = base[:4+idx]
	}
	worktreeRoot := filepath.Dir(dotHoxiDir)
	dst, err := g.runner.MaterializeAttachmentToDir(attID, worktreeRoot)
	if err != nil || dst == "" {
		return "", nil, false
	}
	info, err := os.Stat(dst)
	if err != nil || info.IsDir() {
		return "", nil, false
	}
	return dst, info, true
}

func isProtectedSpreadsheetWriteTarget(targetPath string) bool {
	return hoxipaths.IsDeniedDocOrSpreadsheetPath(targetPath)
}

func (g *Gateway) handleFileSpreadsheetEdit(w http.ResponseWriter, r *http.Request) {
	if isRemoteRequest(r) {
		writeJSONError(w, http.StatusForbidden, "route is not available for remote controllers")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		Path      string            `json:"path"`
		Directory string            `json:"directory"`
		SessionID string            `json:"sessionID"`
		Sheet     string            `json:"sheet"`
		Edits     map[string]string `json:"edits"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	rawPath := strings.TrimSpace(body.Path)
	if rawPath == "" || len(body.Edits) == 0 {
		writeJSONError(w, http.StatusBadRequest, "path and edits are required")
		return
	}

	targetPath, info, outsideWorkspace, err := g.resolveLocalFileTarget(rawPath, body.Directory, body.SessionID, false)
	if err != nil && os.IsNotExist(err) && !outsideWorkspace {
		if matPath, matInfo, ok := g.tryMaterializePreviewAttachment(targetPath); ok {
			targetPath = matPath
			info = matInfo
			err = nil
		}
	}
	if outsideWorkspace {
		writeJSONError(w, http.StatusForbidden, "cannot edit spreadsheet outside the workspace")
		return
	}
	if isSensitiveCredentialPath(targetPath) || isProtectedSpreadsheetWriteTarget(targetPath) {
		writeJSONError(w, http.StatusForbidden, "access to protected or credential file is forbidden")
		return
	}
	if err != nil || info == nil || info.IsDir() {
		writeJSONError(w, http.StatusNotFound, "file not found: "+rawPath)
		return
	}

	ext := strings.ToLower(filepath.Ext(targetPath))
	if ext != ".xlsx" && ext != ".csv" && ext != ".tsv" {
		writeJSONError(w, http.StatusBadRequest, "inline editing is supported for .xlsx, .csv, and .tsv files")
		return
	}

	if _, err := attachment.ApplySpreadsheetEdits(targetPath, targetPath, body.Sheet, body.Edits, nil); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	sheets, _ := attachment.ParseSpreadsheetFile(targetPath, 500)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"resolvedPath": targetPath,
		"sheets":       sheets,
	})
}
