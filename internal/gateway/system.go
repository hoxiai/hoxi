package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/attachment"
	"github.com/hoxiai/hoxi/internal/buildinfo"
	"github.com/hoxiai/hoxi/internal/opencode"
	"github.com/hoxiai/hoxi/internal/provider"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/subproc"
)

type systemRuntimeInfoResponse struct {
	AppVersion             string            `json:"appVersion"`
	NativeEngineReady      bool              `json:"nativeEngineReady"`
	ExecutablePath         string            `json:"executablePath"`
	OpenCodeBinPath        string            `json:"openCodeBinPath"`
	OpenCodeVersion        string            `json:"openCodeVersion"`
	OpenCodePort           int               `json:"openCodePort"`
	OpenCodeReady          bool              `json:"openCodeReady"`
	OpenCodeSource         string            `json:"openCodeSource"`
	WSBaseURL              string            `json:"wsBaseURL"`
	RootDir                string            `json:"rootDir"`
	UserConfigPath         string            `json:"userConfigPath"`
	WorkspaceConfigPath    string            `json:"workspaceConfigPath"`
	OS                     string            `json:"os"`
	Arch                   string            `json:"arch"`
	GoVersion              string            `json:"goVersion"`
	SystemUsername         string            `json:"systemUsername"`
	GitUserName            string            `json:"gitUserName"`
	GitUserEmail           string            `json:"gitUserEmail"`
	BrowserIdleMinutes     int               `json:"browserIdleMinutes"`
	BrowserDefaultMode     string            `json:"browserDefaultMode"`
	BrowserBackgroundScope string            `json:"browserBackgroundScope"`
	AutoArchiveDays        int               `json:"autoArchiveDays"`
	Status                 statusbar.Summary `json:"status"`
	GoMemory               goMemoryStats     `json:"goMemory"`
}

var (
	cachedUserIdentityOnce sync.Once
	cachedSystemUsername   string
	cachedGitUserName      string
	cachedGitUserEmail     string
	cachedExecutablePath   string
)

func resolveLocalUserIdentity() (sysUser, gitName, gitEmail, exePath string) {
	cachedUserIdentityOnce.Do(func() {
		if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
			if resolved, evalErr := filepath.EvalSymlinks(exe); evalErr == nil && strings.TrimSpace(resolved) != "" {
				cachedExecutablePath = filepath.Clean(resolved)
			} else {
				cachedExecutablePath = filepath.Clean(exe)
			}
		}
		if u, err := user.Current(); err == nil && u != nil {
			uname := strings.TrimSpace(u.Username)
			if idx := strings.LastIndex(uname, `\`); idx >= 0 && idx < len(uname)-1 {
				uname = uname[idx+1:]
			}
			cachedSystemUsername = uname
		}
		readGitGlobal := func(key string) string {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			cmd := subproc.CommandContext(ctx, "git", "config", "--global", key)
			cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")
			out, err := cmd.Output()
			if err != nil {
				return ""
			}
			return strings.TrimSpace(string(out))
		}
		cachedGitUserName = readGitGlobal("user.name")
		cachedGitUserEmail = readGitGlobal("user.email")
	})
	return cachedSystemUsername, cachedGitUserName, cachedGitUserEmail, cachedExecutablePath
}

func (g *Gateway) handleSystemRuntimeInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	binPath := opencode.FindBinary("opencode")
	ver := opencode.ResolveVersion(binPath)
	sysUser, gitName, gitEmail, exePath := resolveLocalUserIdentity()

	var st statusbar.Summary
	if g.status != nil {
		st = g.status.Snapshot()
	}

	var wsConfigPath string
	if g.providers != nil {
		wsConfigPath = g.providers.WorkspaceHoxiModelsPath()
	}

	writeJSON(w, http.StatusOK, systemRuntimeInfoResponse{
		AppVersion:             buildinfo.Version,
		NativeEngineReady:      g.runner != nil,
		ExecutablePath:         exePath,
		OpenCodeBinPath:        binPath,
		OpenCodeVersion:        ver,
		OpenCodePort:           g.openCodePort,
		OpenCodeReady:          g.engineReady(),
		OpenCodeSource:         openCodeBinarySource(binPath),
		WSBaseURL:              g.wsBaseURL,
		RootDir:                g.rootDir,
		UserConfigPath:         provider.UserHoxiModelsPath(),
		WorkspaceConfigPath:    wsConfigPath,
		OS:                     runtime.GOOS,
		Arch:                   runtime.GOARCH,
		GoVersion:              runtime.Version(),
		SystemUsername:         sysUser,
		GitUserName:            gitName,
		GitUserEmail:           gitEmail,
		BrowserIdleMinutes:     g.browserIdleMinutes(),
		BrowserDefaultMode:     g.browserDefaultMode(),
		BrowserBackgroundScope: g.browserBackgroundScope(),
		AutoArchiveDays:        g.autoArchiveDays(),
		Status:                 st,
		GoMemory:               readGoMemoryStats(),
	})
}

type clipboardImageItem struct {
	Filename string `json:"filename"`
	Mime     string `json:"mime"`
	DataURL  string `json:"dataUrl"`
}

const (
	maxClipboardImageBytes        = attachment.MaxAttachmentBytes
	maxClipboardImageRequestBytes = int64(maxClipboardImageBytes)*4/3 + 8192
)

var macWritePasteboardJXA = `
ObjC.import("AppKit");
ObjC.import("Foundation");
const path = ObjC.unwrap($.NSProcessInfo.processInfo.environment.objectForKey("HOXI_CLIP_IN"));
if (!path) throw new Error("missing image path");
const data = $.NSData.dataWithContentsOfFile(path);
if (!data || data.length === 0) throw new Error("failed to read image data");
const img = $.NSImage.alloc.initWithData(data);
if (!img || !img.isValid) throw new Error("invalid image data");
const pb = $.NSPasteboard.generalPasteboard;
if (!pb || pb.isNil()) throw new Error("pasteboard unavailable");
pb.clearContents;
const item = $.NSPasteboardItem.alloc.init;
let pngData = null;
const tiff = img.TIFFRepresentation;
if (tiff && tiff.length > 0) {
  item.setDataForType(tiff, "public.tiff");
  const rep = $.NSBitmapImageRep.imageRepWithData(tiff);
  if (rep) {
    pngData = rep.representationUsingTypeProperties($.NSBitmapImageFileTypePNG, $.NSDictionary.dictionary);
  }
}
if (pngData && pngData.length > 0) {
  item.setDataForType(pngData, "public.png");
} else {
  item.setDataForType(data, "public.png");
}
if (!pb.writeObjects($.NSArray.arrayWithObject(item))) {
  throw new Error("failed to write image to pasteboard");
}
"ok";
`

const winWritePasteboardPS = `
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
$bytes = [System.IO.File]::ReadAllBytes($env:HOXI_CLIP_IN)
$ms = New-Object System.IO.MemoryStream(,$bytes)
try {
  $img = [System.Drawing.Image]::FromStream($ms)
  try {
    $bmp = New-Object System.Drawing.Bitmap($img)
    try {
      [System.Windows.Forms.Clipboard]::SetImage($bmp)
    } finally {
      $bmp.Dispose()
    }
  } finally {
    $img.Dispose()
  }
} finally {
  $ms.Dispose()
}
`

var writeClipboardImageFn = writeImageFileToSystemClipboard

func writeImageFileToSystemClipboard(ctx context.Context, imagePath string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = subproc.CommandContext(ctx, "osascript", "-l", "JavaScript", "-e", macWritePasteboardJXA)
	case "windows":
		cmd = subproc.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-STA", "-WindowStyle", "Hidden", "-Command", winWritePasteboardPS)
	default:
		return os.ErrInvalid
	}
	cmd.Env = append(os.Environ(), "HOXI_CLIP_IN="+imagePath)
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

type clipboardWriteError struct {
	msg string
}

func (e *clipboardWriteError) Error() string {
	return e.msg
}

var macPasteboardJXA = `
ObjC.import("AppKit");
const pb = $.NSPasteboard.generalPasteboard;
const classes = $.NSArray.arrayWithObject($.NSURL.class);
const opts = $.NSDictionary.dictionaryWithObjectForKey(
  $.NSNumber.numberWithBool(true),
  $.NSPasteboardURLReadingFileURLsOnlyKey
);
const urls = pb.readObjectsForClassesOptions(classes, opts);
const files = [];
if (urls && urls.count > 0) {
  for (let i = 0; i < urls.count; i++) {
    const p = ObjC.unwrap(urls.objectAtIndex(i).path);
    if (p) files.push(p);
  }
}
let rawPngBase64 = "";
if (files.length === 0) {
  let pngData = pb.dataForType("public.png");
  if (!pngData || pngData.length === 0) {
    const img = $.NSImage.alloc.initWithPasteboard(pb);
    if (img && img.isValid) {
      const tiff = img.TIFFRepresentation;
      if (tiff) {
        const rep = $.NSBitmapImageRep.imageRepWithData(tiff);
        if (rep) {
          pngData = rep.representationUsingTypeProperties($.NSBitmapImageFileTypePNG, $.NSDictionary.dictionary);
        }
      }
    }
  }
  if (pngData && pngData.length > 0 && pngData.length <= ` + strconv.Itoa(maxClipboardImageBytes) + `) {
    rawPngBase64 = ObjC.unwrap(pngData.base64EncodedStringWithOptions(0));
  }
}
JSON.stringify({ files, rawPngBase64 });
`

var winPasteboardPS = `
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
$files = @()
if ([System.Windows.Forms.Clipboard]::ContainsFileDropList()) {
  foreach ($f in [System.Windows.Forms.Clipboard]::GetFileDropList()) {
    if ($f) { $files += [string]$f }
  }
}
$rawPngBase64 = ""
if ($files.Count -eq 0 -and [System.Windows.Forms.Clipboard]::ContainsImage()) {
  $img = [System.Windows.Forms.Clipboard]::GetImage()
  if ($img -ne $null) {
    try {
      $ms = New-Object System.IO.MemoryStream
      $img.Save($ms, [System.Drawing.Imaging.ImageFormat]::Png)
      $bytes = $ms.ToArray()
      if ($bytes.Length -gt 0 -and $bytes.Length -le ` + strconv.Itoa(maxClipboardImageBytes) + `) {
        $rawPngBase64 = [Convert]::ToBase64String($bytes)
      }
      $ms.Dispose()
    } finally {
      $img.Dispose()
    }
  }
}
@{ files = @($files); rawPngBase64 = $rawPngBase64 } | ConvertTo-Json -Compress
`

const winConvertImagePS = `
Add-Type -AssemblyName System.Drawing
$img = [System.Drawing.Image]::FromFile($env:HOXI_CLIP_IN)
try {
  $img.Save($env:HOXI_CLIP_OUT, [System.Drawing.Imaging.ImageFormat]::Png)
} finally {
  $img.Dispose()
}
`

func readClipboardImageFile(path string) (clipboardImageItem, bool) {
	baseName := filepath.Base(path)
	kind, directMime, err := attachment.ClassifyFile(baseName, "")
	if err != nil || kind == "" {
		return clipboardImageItem{}, false
	}
	ext := strings.ToLower(filepath.Ext(path))
	needsConvert := false
	switch ext {
	case ".bmp", ".tif", ".tiff", ".heic", ".heif", ".avif":
		needsConvert = true
	}

	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() <= 0 || info.Size() > maxClipboardImageBytes*2 {
		return clipboardImageItem{}, false
	}

	if needsConvert && (runtime.GOOS == "darwin" || runtime.GOOS == "windows") {
		tmpFile, err := os.CreateTemp("", "hoxi-clip-*.png")
		if err != nil {
			return clipboardImageItem{}, false
		}
		tmpPath := tmpFile.Name()
		_ = tmpFile.Close()
		defer os.Remove(tmpPath)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var cmd *exec.Cmd
		if runtime.GOOS == "darwin" {
			cmd = subproc.CommandContext(ctx, "sips", "-s", "format", "png", path, "--out", tmpPath)
		} else {
			cmd = subproc.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", winConvertImagePS)
			cmd.Env = append(os.Environ(), "HOXI_CLIP_IN="+path, "HOXI_CLIP_OUT="+tmpPath)
		}
		if cmd.Run() != nil {
			return clipboardImageItem{}, false
		}
		raw, err := os.ReadFile(tmpPath)
		if err != nil || len(raw) == 0 || len(raw) > maxClipboardImageBytes {
			return clipboardImageItem{}, false
		}
		stem := strings.TrimSuffix(baseName, filepath.Ext(baseName))
		return clipboardImageItem{
			Filename: stem + ".png",
			Mime:     "image/png",
			DataURL:  "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw),
		}, true
	}

	if directMime == "" {
		return clipboardImageItem{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 || len(raw) > maxClipboardImageBytes {
		return clipboardImageItem{}, false
	}
	return clipboardImageItem{
		Filename: baseName,
		Mime:     directMime,
		DataURL:  "data:" + directMime + ";base64," + base64.StdEncoding.EncodeToString(raw),
	}, true
}

func decodeClipboardFilesField(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return list
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil && single != "" {
		return []string{single}
	}
	return nil
}

func (g *Gateway) handleClipboardImages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	if err := g.verifyStrictDesktopTokenRequest("Clipboard image read")(r); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}
	filesOnly := r.URL.Query().Get("filesOnly") == "1"
	rawDir := strings.TrimSpace(r.URL.Query().Get("directory"))
	var stageDir string
	if rawDir != "" {
		if cDir, _, ok := g.isRegisteredWorkspaceOrSandbox(rawDir, g.allowedWorkspaceRoots()); ok && !isSensitiveCredentialPath(cDir) {
			stageDir = cDir
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	out, err := readClipboardPasteboard(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"images": []clipboardImageItem{}, "staged": []clipboardStagedItem{}})
		return
	}

	var parsed struct {
		Files        json.RawMessage `json:"files"`
		RawPngBase64 string          `json:"rawPngBase64"`
	}
	if json.Unmarshal(out, &parsed) != nil {
		writeJSON(w, http.StatusOK, map[string]any{"images": []clipboardImageItem{}, "staged": []clipboardStagedItem{}})
		return
	}

	files := decodeClipboardFilesField(parsed.Files)
	images := make([]clipboardImageItem, 0, maxClipboardFiles)
	staged := make([]clipboardStagedItem, 0, maxClipboardFiles)
	for _, f := range files {
		if len(images)+len(staged) >= maxClipboardFiles {
			break
		}
		if isClipboardSensitivePath(f) {
			continue
		}
		if info, statErr := os.Stat(f); statErr == nil && info.Mode().IsRegular() && info.Size() > 0 && shouldStageClipboardFile(f, info.Size()) {
			if stageDir != "" {
				if stagedItem, ok := stageLocalFileIntoWorkspace(stageDir, f, filepath.Base(f)); ok {
					staged = append(staged, stagedItem)
					continue
				}
			}
		}
		if item, ok := readClipboardImageFile(f); ok {
			images = append(images, item)
		}
	}
	if len(images) == 0 && len(staged) == 0 && !filesOnly && parsed.RawPngBase64 != "" {
		images = append(images, clipboardImageItem{
			Filename: "clipboard-image.png",
			Mime:     "image/png",
			DataURL:  "data:image/png;base64," + parsed.RawPngBase64,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"images": images, "staged": staged})
}

func clipboardImageTempExt(mimeType string) string {
	switch strings.ToLower(strings.TrimSpace(mimeType)) {
	case "image/jpeg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/bmp":
		return ".bmp"
	default:
		return ".png"
	}
}

func isAllowedClipboardImageSniff(sniffed string) bool {
	switch strings.ToLower(strings.TrimSpace(strings.Split(sniffed, ";")[0])) {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp", "image/x-icon":
		return true
	default:
		return false
	}
}

func (g *Gateway) handleClipboardImageWrite(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	if err := g.verifyStrictDesktopTokenRequest("Clipboard image write")(r); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}

	var body struct {
		DataURL string `json:"dataUrl"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxClipboardImageRequestBytes)).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	mimeType, raw, err := attachment.DecodeDataURL(body.DataURL, "")
	if err != nil || len(raw) == 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid image dataUrl")
		return
	}
	if len(raw) > maxClipboardImageBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "image exceeds clipboard size limit")
		return
	}
	if !attachment.IsBinaryImageMime(mimeType) || !isAllowedClipboardImageSniff(http.DetectContentType(raw)) {
		writeJSONError(w, http.StatusBadRequest, "unsupported clipboard image format")
		return
	}

	tmp, err := os.CreateTemp("", "hoxi-clip-*"+clipboardImageTempExt(mimeType))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to stage clipboard image")
		return
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		writeJSONError(w, http.StatusInternalServerError, "failed to write clipboard image")
		return
	}
	if err := tmp.Close(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to finalize clipboard image")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := writeClipboardImageFn(ctx, tmpPath); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to copy image to clipboard")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (g *Gateway) handleKeepAwake(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		var snap statusbar.Summary
		if g.status != nil {
			snap = g.status.Snapshot()
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled":   snap.KeepAwakeEnabled,
			"active":    snap.KeepAwakeActive,
			"supported": statusbar.KeepAwakeSupported(),
		})
	case http.MethodPost, http.MethodPut:
		var body struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if g.status != nil {
			g.status.SetKeepAwakeEnabled(body.Enabled)
		}
		var snap statusbar.Summary
		if g.status != nil {
			snap = g.status.Snapshot()
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"enabled":   snap.KeepAwakeEnabled,
			"active":    snap.KeepAwakeActive,
			"supported": statusbar.KeepAwakeSupported(),
		})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed")
	}
}
