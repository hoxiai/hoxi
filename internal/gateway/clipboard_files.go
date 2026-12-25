package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/attachment"
	"github.com/hoxiai/hoxi/internal/subproc"
)

const (
	maxClipboardFiles        = 6
	maxClipboardFilesReqSize = 64 << 10
)

type clipboardStagedItem struct {
	Filename string `json:"filename"`
	Mime     string `json:"mime"`
	URL      string `json:"url"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
}

type clipboardFileRef struct {
	URL       string `json:"url"`
	Filename  string `json:"filename,omitempty"`
	Directory string `json:"directory,omitempty"`
	SessionID string `json:"sessionID,omitempty"`
}

var macWriteFilesPasteboardJXA = `
ObjC.import("AppKit");
ObjC.import("Foundation");
const raw = ObjC.unwrap($.NSProcessInfo.processInfo.environment.objectForKey("HOXI_CLIP_FILES"));
if (!raw) throw new Error("missing file list");
const paths = JSON.parse(raw);
if (!Array.isArray(paths) || paths.length === 0) throw new Error("empty file list");
const pb = $.NSPasteboard.generalPasteboard;
if (!pb || pb.isNil()) throw new Error("pasteboard unavailable");
const urls = $.NSMutableArray.alloc.init;
for (let i = 0; i < paths.length; i++) {
  const p = String(paths[i] || "");
  if (!p) continue;
  urls.addObject($.NSURL.fileURLWithPath(p));
}
if (urls.count === 0) throw new Error("no valid file urls");
pb.clearContents;
if (!pb.writeObjects(urls)) throw new Error("failed to write files to pasteboard");
"ok";
`

const winWriteFilesPasteboardPS = `
Add-Type -AssemblyName System.Windows.Forms
$paths = ConvertFrom-Json $env:HOXI_CLIP_FILES
if ($paths -is [string]) { $paths = @($paths) }
$list = New-Object System.Collections.Specialized.StringCollection
foreach ($p in $paths) {
  if ($p) { [void]$list.Add([string]$p) }
}
if ($list.Count -eq 0) { throw "empty file list" }
[System.Windows.Forms.Clipboard]::SetFileDropList($list)
`

var (
	writeClipboardFilesFn   = writeFilePathsToSystemClipboard
	readClipboardPasteboard = readSystemPasteboardPayload
	clipboardTempMu         sync.Mutex
	lastClipboardTempDir    string
)

func writeFilePathsToSystemClipboard(ctx context.Context, paths []string) error {
	if len(paths) == 0 {
		return errors.New("no files to copy")
	}
	payload, err := json.Marshal(paths)
	if err != nil {
		return err
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = subproc.CommandContext(ctx, "osascript", "-l", "JavaScript", "-e", macWriteFilesPasteboardJXA)
	case "windows":
		cmd = subproc.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-STA", "-WindowStyle", "Hidden", "-Command", winWriteFilesPasteboardPS)
	default:
		return os.ErrInvalid
	}
	cmd.Env = append(os.Environ(), "HOXI_CLIP_FILES="+string(payload))
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return &os.PathError{Op: "clipboard", Path: runtime.GOOS, Err: &clipboardWriteError{msg: msg}}
		}
		return err
	}
	return nil
}

func readSystemPasteboardPayload(ctx context.Context) ([]byte, error) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = subproc.CommandContext(ctx, "osascript", "-l", "JavaScript", "-e", macPasteboardJXA)
	case "windows":
		cmd = subproc.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-STA", "-WindowStyle", "Hidden", "-Command", winPasteboardPS)
	default:
		return nil, os.ErrInvalid
	}
	return cmd.Output()
}

func shouldStageClipboardFile(path string, size int64) bool {
	if size > maxClipboardImageBytes {
		return true
	}
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(path)))
	switch ext {
	case ".mp4", ".mov", ".mkv", ".webm", ".avi", ".m4v",
		".mp3", ".wav", ".m4a", ".aac", ".flac", ".ogg", ".oga", ".opus",
		".srt", ".vtt", ".ass", ".zip", ".tar", ".gz":
		return true
	}
	return false
}

func isSecretEnvOrKeyFilename(name string) bool {
	base := strings.ToLower(strings.TrimSpace(name))
	if base == "" {
		return false
	}
	if base == ".env" || base == ".envrc" {
		return true
	}
	if strings.HasPrefix(base, ".env.") {
		switch base {
		case ".env.example", ".env.sample", ".env.template", ".env.dist":
			return false
		default:
			return true
		}
	}
	switch filepath.Ext(base) {
	case ".pem", ".key", ".p12", ".pfx", ".jks", ".keystore":
		return true
	}
	return base == "id_rsa" || base == "id_ed25519" || base == "id_ecdsa" || base == "id_dsa"
}

func isClipboardSensitivePath(targetPath string) bool {
	if isSensitiveCredentialPath(targetPath) || isSecretEnvOrKeyFilename(filepath.Base(targetPath)) {
		return true
	}
	if resolved, err := filepath.EvalSymlinks(targetPath); err == nil {
		if isSensitiveCredentialPath(resolved) || isSecretEnvOrKeyFilename(filepath.Base(resolved)) {
			return true
		}
	}
	return false
}

func isAllowedClipboardStagedPath(path string) bool {
	if strings.TrimSpace(path) == "" || isClipboardSensitivePath(path) {
		return false
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext != "" {
		if kind, _, err := attachment.ClassifyFile(filepath.Base(path), ""); err == nil && kind != "" {
			return true
		}
		switch ext {
		case ".srt", ".vtt", ".ass", ".zip", ".tar", ".gz":
			return true
		}
	}
	return false
}

func stageLocalFileIntoWorkspace(cDir, srcPath, preferredName string) (clipboardStagedItem, bool) {
	if cDir == "" || !isAllowedClipboardStagedPath(srcPath) {
		return clipboardStagedItem{}, false
	}
	info, err := os.Stat(srcPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxStageFileBytes {
		return clipboardStagedItem{}, false
	}

	inputsDir := filepath.Join(cDir, stageInputsSubdir)
	// Reuse zero-copy if the source file already lives directly in <cDir>/inputs/.
	if evalInputs, errI := filepath.EvalSymlinks(inputsDir); errI == nil {
		if evalSrc, errS := filepath.EvalSymlinks(srcPath); errS == nil {
			if rel, errR := filepath.Rel(evalInputs, evalSrc); errR == nil &&
				rel != "." && !strings.HasPrefix(rel, "..") && !strings.Contains(filepath.ToSlash(rel), "/") {
				relPath := stageInputsSubdir + "/" + rel
				mimeType := attachment.DetectFileMimeType(evalSrc, nil)
				mediaURL := "/api/hoxi/file/content?path=" + url.QueryEscape(relPath) + "&directory=" + url.QueryEscape(cDir) + "&raw=1"
				return clipboardStagedItem{
					Filename: rel,
					Mime:     mimeType,
					URL:      mediaURL,
					Path:     relPath,
					Size:     info.Size(),
				}, true
			}
		}
	}

	rawName := strings.TrimSpace(preferredName)
	if rawName == "" {
		rawName = filepath.Base(srcPath)
	}
	safeName, err := sanitizeStageFilename(rawName)
	if err != nil {
		return clipboardStagedItem{}, false
	}
	if err := os.MkdirAll(inputsDir, 0o755); err != nil || !isPathWithinDir(cDir, inputsDir) {
		return clipboardStagedItem{}, false
	}
	destPath, finalName, err := allocateUniqueStagePath(inputsDir, safeName)
	if err != nil || !isPathWithinDir(inputsDir, destPath) {
		return clipboardStagedItem{}, false
	}

	srcFile, err := os.Open(srcPath)
	if err != nil {
		return clipboardStagedItem{}, false
	}
	defer srcFile.Close()

	tmpFile, err := os.CreateTemp(inputsDir, ".stage-*.tmp")
	if err != nil {
		return clipboardStagedItem{}, false
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	written, copyErr := io.Copy(tmpFile, io.LimitReader(srcFile, maxStageFileBytes+1))
	closeErr := tmpFile.Close()
	if copyErr != nil || closeErr != nil || written <= 0 || written > maxStageFileBytes {
		return clipboardStagedItem{}, false
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return clipboardStagedItem{}, false
	}
	cleanupTmp = false

	relPath := stageInputsSubdir + "/" + finalName
	mimeType := attachment.DetectFileMimeType(destPath, nil)
	mediaURL := "/api/hoxi/file/content?path=" + url.QueryEscape(relPath) + "&directory=" + url.QueryEscape(cDir) + "&raw=1"
	return clipboardStagedItem{
		Filename: finalName,
		Mime:     mimeType,
		URL:      mediaURL,
		Path:     relPath,
		Size:     written,
	}, true
}

func isLocalClipboardURLOrigin(parsed *url.URL) bool {
	if parsed.Scheme == "" && parsed.Host == "" {
		return true
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func (g *Gateway) resolveClipboardFileRef(ref clipboardFileRef) (diskPath string, cleanName string, isAttachmentBlob bool, status int, errMsg string) {
	rawURL := strings.TrimSpace(ref.URL)
	if rawURL == "" {
		return "", "", false, http.StatusBadRequest, "file url is required"
	}

	if attID := attachment.ResolveRefID(rawURL); attID != "" {
		if g.runner == nil || g.runner.Attachments() == nil {
			return "", "", false, http.StatusNotFound, "attachment store unavailable"
		}
		meta, blobPath, err := g.runner.Attachments().Get(attID)
		if err != nil || strings.TrimSpace(blobPath) == "" {
			return "", "", false, http.StatusNotFound, "attachment not found"
		}
		name := strings.TrimSpace(ref.Filename)
		if name == "" {
			name = meta.Filename
		}
		safe, err := sanitizeStageFilename(name)
		if err != nil {
			safe = meta.Filename
		}
		return blobPath, safe, true, http.StatusOK, ""
	}

	parsed, err := url.Parse(rawURL)
	if err != nil || !isLocalClipboardURLOrigin(parsed) {
		return "", "", false, http.StatusBadRequest, "unsupported file url"
	}
	if parsed.Path != "/api/hoxi/file/content" && parsed.Path != "/file/content" && parsed.Path != "/api/file/content" {
		return "", "", false, http.StatusBadRequest, "unsupported file url"
	}

	relPath := strings.TrimSpace(parsed.Query().Get("path"))
	if relPath == "" {
		return "", "", false, http.StatusBadRequest, "file path is required"
	}
	rawDir := strings.TrimSpace(parsed.Query().Get("directory"))
	if rawDir == "" {
		rawDir = strings.TrimSpace(ref.Directory)
	}
	if rawDir == "" {
		rawDir = g.rootDir
	}
	cDir, _, ok := g.isRegisteredWorkspaceOrSandbox(rawDir, g.allowedWorkspaceRoots())
	if !ok {
		return "", "", false, http.StatusForbidden, "directory is not a registered workspace"
	}
	if isSensitiveCredentialPath(cDir) {
		return "", "", false, http.StatusForbidden, "access to sensitive directory is forbidden"
	}

	var candidate string
	if filepath.IsAbs(relPath) {
		candidate = filepath.Clean(relPath)
	} else {
		candidate = filepath.Join(cDir, filepath.FromSlash(relPath))
	}
	if !isPathWithinDir(cDir, candidate) {
		return "", "", false, http.StatusForbidden, "file escapes workspace"
	}
	evalDir, err := filepath.EvalSymlinks(cDir)
	if err != nil {
		evalDir = cDir
	}
	evalTarget, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", false, http.StatusNotFound, "file not found"
		}
		return "", "", false, http.StatusBadRequest, "invalid file path"
	}
	if !isPathWithinDir(evalDir, evalTarget) {
		return "", "", false, http.StatusForbidden, "file symlink escapes workspace"
	}
	if isClipboardSensitivePath(candidate) || isClipboardSensitivePath(evalTarget) {
		return "", "", false, http.StatusForbidden, "access to sensitive credential file is forbidden"
	}
	info, err := os.Stat(evalTarget)
	if err != nil || !info.Mode().IsRegular() {
		return "", "", false, http.StatusNotFound, "file not found"
	}
	return evalTarget, filepath.Base(evalTarget), false, http.StatusOK, ""
}

func materializeClipboardCleanAlias(batchDir, srcPath, preferredName string) (string, string, error) {
	safeName, err := sanitizeStageFilename(preferredName)
	if err != nil {
		safeName = "attachment"
	}
	destPath, finalName, err := allocateUniqueStagePath(batchDir, safeName)
	if err != nil {
		return "", "", err
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return "", "", err
	}
	defer src.Close()
	dst, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return "", "", err
	}
	written, copyErr := io.Copy(dst, io.LimitReader(src, maxStageFileBytes+1))
	closeErr := dst.Close()
	if copyErr != nil {
		_ = os.Remove(destPath)
		return "", "", copyErr
	}
	if closeErr != nil {
		_ = os.Remove(destPath)
		return "", "", closeErr
	}
	if written > maxStageFileBytes {
		_ = os.Remove(destPath)
		return "", "", errors.New("clipboard file exceeds size limit")
	}
	return destPath, finalName, nil
}

func createClipboardBatchDir() (string, error) {
	dir, err := os.MkdirTemp("", "hoxi-clip-*")
	if err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

func rotateClipboardBatchDir(nextDir string) {
	clipboardTempMu.Lock()
	prev := lastClipboardTempDir
	lastClipboardTempDir = nextDir
	clipboardTempMu.Unlock()
	if prev != "" && prev != nextDir {
		_ = os.RemoveAll(prev)
	}
}

func (g *Gateway) handleClipboardFilesWrite(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	if err := g.verifyStrictDesktopTokenRequest("Clipboard files write")(r); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}

	var body struct {
		Files []clipboardFileRef `json:"files"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxClipboardFilesReqSize)).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(body.Files) == 0 {
		writeJSONError(w, http.StatusBadRequest, "files list is required")
		return
	}
	if len(body.Files) > maxClipboardFiles {
		writeJSONError(w, http.StatusBadRequest, "too many clipboard files")
		return
	}

	var (
		paths     []string
		filenames []string
		batchDir  string
	)
	cleanupBatch := true
	defer func() {
		if cleanupBatch && batchDir != "" {
			_ = os.RemoveAll(batchDir)
		}
	}()

	for _, ref := range body.Files {
		diskPath, cleanName, isAttBlob, status, errMsg := g.resolveClipboardFileRef(ref)
		if status != http.StatusOK {
			writeJSONError(w, status, errMsg)
			return
		}
		if isAttBlob {
			if batchDir == "" {
				var err error
				batchDir, err = createClipboardBatchDir()
				if err != nil {
					writeJSONError(w, http.StatusInternalServerError, "failed to prepare clipboard file")
					return
				}
			}
			aliasPath, finalName, err := materializeClipboardCleanAlias(batchDir, diskPath, cleanName)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to prepare clipboard file")
				return
			}
			paths = append(paths, aliasPath)
			filenames = append(filenames, finalName)
		} else {
			paths = append(paths, diskPath)
			filenames = append(filenames, cleanName)
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := writeClipboardFilesFn(ctx, paths); err != nil {
		if errors.Is(err, os.ErrInvalid) {
			writeJSONError(w, http.StatusNotImplemented, "clipboard file copy is not supported on this platform")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to copy files to clipboard")
		return
	}

	cleanupBatch = false
	if batchDir != "" {
		rotateClipboardBatchDir(batchDir)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"filenames": filenames,
	})
}
