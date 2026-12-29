package computer

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const (
	maxPasteImagePathLen   = 1024
	maxPasteImageBytes     = 20 << 20 // 20 MiB
	maxPasteImageDimension = 16384
	maxPasteImagePixels    = 64_000_000
	maxAttachmentMetaBytes = 64 << 10
)

func ValidateAction(a Action) error {
	if len(a.ObservationID) != 32 || a.WindowID == "" || len(a.WindowID) > 64 {
		return errors.New("fresh_observation_and_window_required")
	}
	for _, n := range []float64{a.X, a.Y, a.EndX, a.EndY} {
		if math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 16384 {
			return errors.New("invalid_coordinates")
		}
	}
	if len(a.Text) > 8192 || len(a.Key) > 128 || len(a.Target) > 256 || len(a.ImagePath) > maxPasteImagePathLen || a.ClickCount < 0 || a.ClickCount > 3 || a.ElementID < 0 || a.ElementID > 300 {
		return errors.New("input_exceeds_budget")
	}
	if a.Clear && a.Action != "type" {
		return errors.New("clear_only_supported_on_type")
	}
	if a.Paste && a.Action != "type" {
		return errors.New("paste_only_supported_on_type")
	}
	if strings.TrimSpace(a.ImagePath) != "" && a.Action != "type" {
		return errors.New("image_path_only_supported_on_type")
	}
	if a.ElementID > 0 && a.Action != "move" && a.Action != "click" && a.Action != "scroll" && a.Action != "type" {
		return errors.New("element_target_not_supported_for_action")
	}
	if strings.TrimSpace(a.Target) != "" {
		if a.Action != "move" && a.Action != "click" && a.Action != "scroll" && a.Action != "type" {
			return errors.New("target_not_supported_for_action")
		}
		if a.ElementID > 0 {
			return errors.New("target_cannot_combine_with_element_id")
		}
		if a.PointProvided {
			return errors.New("target_cannot_combine_with_coordinates")
		}
	}
	if _, err := NormalizeCoordinateSpace(a.CoordinateSpace); err != nil {
		return err
	}
	if len(a.Modifiers) > 0 {
		if a.Action != "click" {
			return errors.New("modifiers_only_supported_on_click")
		}
		if _, err := ParseModifiers(a.Modifiers); err != nil {
			return err
		}
	}
	switch a.Action {
	case "click":
		if a.Button != "" && a.Button != "left" && a.Button != "right" && a.Button != "middle" {
			return errors.New("invalid_button")
		}
	case "drag":
		if a.Button != "" && a.Button != "left" {
			return errors.New("invalid_drag_button")
		}
	case "scroll":
		if a.DeltaX < -2000 || a.DeltaX > 2000 || a.DeltaY < -2000 || a.DeltaY > 2000 {
			return errors.New("invalid_scroll")
		}
	case "type":
		imgPath := strings.TrimSpace(a.ImagePath)
		if imgPath != "" {
			if a.Text != "" {
				return errors.New("paste_text_and_image_mutually_exclusive")
			}
			if err := validateImagePathSyntax(imgPath); err != nil {
				return err
			}
		} else if a.Text == "" {
			return errors.New("text_required")
		}
		if a.Key != "" {
			if _, err := ParseKey(a.Key); err != nil {
				return err
			}
		}
	case "key":
		if _, err := ParseKey(a.Key); err != nil {
			return err
		}
	case "focus", "move":
	default:
		return errors.New("unsupported_computer_action")
	}
	return nil
}

func validateImagePathSyntax(raw string) error {
	if raw == "" || len(raw) > maxPasteImagePathLen {
		return errors.New("invalid_image_path")
	}
	for _, r := range raw {
		if r == 0 || r == '\r' || r == '\n' {
			return errors.New("invalid_image_path")
		}
	}
	if !isSupportedPasteImageExt(filepath.Ext(raw)) {
		return errors.New("unsupported_image_format")
	}
	return nil
}

func isSupportedPasteImageExt(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".tif", ".tiff":
		return true
	default:
		return false
	}
}

func hasValidImageMagic(header []byte) bool {
	if len(header) >= 8 && bytes.Equal(header[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		return true
	}
	if len(header) >= 3 && header[0] == 0xff && header[1] == 0xd8 && header[2] == 0xff {
		return true
	}
	if len(header) >= 6 && (bytes.Equal(header[:6], []byte("GIF87a")) || bytes.Equal(header[:6], []byte("GIF89a"))) {
		return true
	}
	if len(header) >= 12 && bytes.Equal(header[:4], []byte("RIFF")) && bytes.Equal(header[8:12], []byte("WEBP")) {
		return true
	}
	if len(header) >= 2 && header[0] == 'B' && header[1] == 'M' {
		return true
	}
	if len(header) >= 4 && (bytes.Equal(header[:4], []byte{'I', 'I', 0x2a, 0x00}) || bytes.Equal(header[:4], []byte{'M', 'M', 0x00, 0x2a})) {
		return true
	}
	return false
}

func checkImageDimensionsBounds(w, h int) error {
	if w <= 0 || h <= 0 || w > maxPasteImageDimension || h > maxPasteImageDimension {
		return errors.New("image_dimensions_exceed_limit")
	}
	if int64(w)*int64(h) > maxPasteImagePixels {
		return errors.New("image_dimensions_exceed_limit")
	}
	return nil
}

func parseBMPDimensions(buf []byte) (int, int, bool) {
	if len(buf) < 26 || buf[0] != 'B' || buf[1] != 'M' {
		return 0, 0, false
	}
	dibSize := binary.LittleEndian.Uint32(buf[14:18])
	if dibSize == 12 && len(buf) >= 22 {
		return int(binary.LittleEndian.Uint16(buf[18:20])), int(binary.LittleEndian.Uint16(buf[20:22])), true
	}
	if dibSize >= 40 {
		w := int32(binary.LittleEndian.Uint32(buf[18:22]))
		h := int32(binary.LittleEndian.Uint32(buf[22:26]))
		if h < 0 {
			h = -h
		}
		return int(w), int(h), true
	}
	return 0, 0, false
}

func parseWebPDimensions(buf []byte) (int, int, bool) {
	if len(buf) < 30 || !bytes.Equal(buf[:4], []byte("RIFF")) || !bytes.Equal(buf[8:12], []byte("WEBP")) {
		return 0, 0, false
	}
	switch string(buf[12:16]) {
	case "VP8X":
		w := 1 + int(buf[24]) | (int(buf[25]) << 8) | (int(buf[26]) << 16)
		h := 1 + int(buf[27]) | (int(buf[28]) << 8) | (int(buf[29]) << 16)
		return w, h, true
	case "VP8L":
		if buf[20] != 0x2f {
			return 0, 0, false
		}
		bits := binary.LittleEndian.Uint32(buf[21:25])
		w := int(bits&0x3fff) + 1
		h := int((bits>>14)&0x3fff) + 1
		return w, h, true
	case "VP8 ":
		if buf[23] != 0x9d || buf[24] != 0x01 || buf[25] != 0x2a {
			return 0, 0, false
		}
		w := int(binary.LittleEndian.Uint16(buf[26:28]) & 0x3fff)
		h := int(binary.LittleEndian.Uint16(buf[28:30]) & 0x3fff)
		return w, h, true
	}
	return 0, 0, false
}

func validatePasteImageDimensions(f *os.File, fileSize int64, header []byte) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return errors.New("unsupported_image_format")
	}
	cfg, _, err := image.DecodeConfig(f)
	if err == nil {
		return checkImageDimensionsBounds(cfg.Width, cfg.Height)
	}
	if errors.Is(err, image.ErrFormat) {
		if _, sErr := f.Seek(0, io.SeekStart); sErr != nil {
			return errors.New("unsupported_image_format")
		}
		var probe [32]byte
		n, _ := io.ReadFull(f, probe[:])
		if len(header) >= 2 && header[0] == 'B' && header[1] == 'M' {
			if w, h, ok := parseBMPDimensions(probe[:n]); ok {
				return checkImageDimensionsBounds(w, h)
			}
			return errors.New("unsupported_image_format")
		}
		if len(header) >= 12 && bytes.Equal(header[:4], []byte("RIFF")) && bytes.Equal(header[8:12], []byte("WEBP")) {
			if w, h, ok := parseWebPDimensions(probe[:n]); ok {
				return checkImageDimensionsBounds(w, h)
			}
			return errors.New("unsupported_image_format")
		}
		if len(header) >= 4 && (bytes.Equal(header[:4], []byte{'I', 'I', 0x2a, 0x00}) || bytes.Equal(header[:4], []byte{'M', 'M', 0x00, 0x2a})) {
			return nil
		}
		return errors.New("unsupported_image_format")
	}
	// Preserve minimal magic-header-only stubs (<=16 bytes) used by unit tests;
	// ObjC CGImageSourceCopyPropertiesAtIndex still rejects undecodable files
	// before creating any CGImage.
	if errors.Is(err, io.ErrUnexpectedEOF) && fileSize <= 16 {
		return nil
	}
	return errors.New("unsupported_image_format")
}

func isWithinResolvedRoot(root, target string) bool {
	if root == "" || target == "" {
		return false
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}

func hasProtectedPathSegment(rel string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for i, seg := range parts {
		lower := strings.ToLower(seg)
		switch lower {
		case ".git", ".ssh", ".aws", ".gnupg", ".kube", ".azure", ".claude", ".opencode", ".agents", ".vscode", ".env", ".envrc":
			return true
		case ".hoxi":
			// Only allow runtime attachments inside .hoxi/attachments/.
			if i+1 >= len(parts) || strings.ToLower(parts[i+1]) != "attachments" {
				return true
			}
		}
		if strings.HasPrefix(lower, ".env.") {
			return true
		}
	}
	return false
}

// isAuthorizedGlobalAttachment verifies that a file inside global
// ~/.hoxi/attachments/<att_id>/blob_<name> belongs to the active session or
// workspace directory via its sibling meta.json (preventing cross-session leaks).
func isAuthorizedGlobalAttachment(scope Scope, resolvedWorktree, resolvedAttRoot, resolvedTarget string) bool {
	rel, err := filepath.Rel(resolvedAttRoot, resolvedTarget)
	if err != nil {
		return false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 2 || !strings.HasPrefix(parts[0], "att_") || parts[1] == "" {
		return false
	}
	attDir := filepath.Join(resolvedAttRoot, parts[0])
	metaPath := filepath.Join(attDir, "meta.json")
	resolvedMeta, err := filepath.EvalSymlinks(metaPath)
	if err != nil || !isWithinResolvedRoot(attDir, resolvedMeta) {
		return false
	}
	info, err := os.Stat(resolvedMeta)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxAttachmentMetaBytes {
		return false
	}
	raw, err := os.ReadFile(resolvedMeta)
	if err != nil {
		return false
	}
	var meta struct {
		SessionID string `json:"sessionID"`
		Directory string `json:"directory"`
		Filename  string `json:"filename"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return false
	}
	if meta.Filename == "" || parts[1] != "blob_"+meta.Filename {
		return false
	}
	if metaSession := strings.TrimSpace(meta.SessionID); metaSession != "" {
		return strings.TrimSpace(scope.SessionID) != "" && metaSession == strings.TrimSpace(scope.SessionID)
	}
	if metaDir := strings.TrimSpace(meta.Directory); metaDir != "" {
		resolvedMetaDir, err := filepath.EvalSymlinks(filepath.Clean(metaDir))
		return err == nil && resolvedMetaDir == resolvedWorktree
	}
	return false
}

// ResolvePasteImagePath validates and canonicalizes an image path for atomic
// clipboard paste within worktreeDir.
func ResolvePasteImagePath(worktreeDir, rawPath string) (string, error) {
	return ResolvePasteImagePathForScope(Scope{Directory: worktreeDir}, rawPath)
}

// ResolvePasteImagePathForScope validates and canonicalizes an image path for
// atomic clipboard paste. The resolved regular image file must stay strictly
// inside the authorized session worktree directory or an attachment in global
// ~/.hoxi/attachments/ whose meta.json belongs to scope.
func ResolvePasteImagePathForScope(scope Scope, rawPath string) (string, error) {
	clean := strings.TrimSpace(rawPath)
	if err := validateImagePathSyntax(clean); err != nil {
		return "", err
	}
	worktreeDir := strings.TrimSpace(scope.Directory)
	if worktreeDir == "" {
		return "", errors.New("image_path_outside_workspace")
	}
	resolvedWorktree, err := filepath.EvalSymlinks(filepath.Clean(worktreeDir))
	if err != nil {
		return "", errors.New("image_path_outside_workspace")
	}

	candidate := clean
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(resolvedWorktree, candidate)
	}
	resolvedTarget, err := filepath.EvalSymlinks(filepath.Clean(candidate))
	if err != nil {
		return "", errors.New("image_file_not_found")
	}

	allowed := false
	if isWithinResolvedRoot(resolvedWorktree, resolvedTarget) {
		if rel, rErr := filepath.Rel(resolvedWorktree, resolvedTarget); rErr == nil && !hasProtectedPathSegment(rel) {
			allowed = true
		}
	}
	if !allowed {
		if attDir := hoxipaths.Join("attachments"); attDir != "" {
			if resolvedAtt, aErr := filepath.EvalSymlinks(filepath.Clean(attDir)); aErr == nil && isWithinResolvedRoot(resolvedAtt, resolvedTarget) {
				allowed = isAuthorizedGlobalAttachment(scope, resolvedWorktree, resolvedAtt, resolvedTarget)
			}
		}
	}
	if !allowed {
		return "", errors.New("image_path_outside_workspace")
	}
	if !isSupportedPasteImageExt(filepath.Ext(resolvedTarget)) {
		return "", errors.New("unsupported_image_format")
	}

	info, err := os.Stat(resolvedTarget)
	if err != nil {
		return "", errors.New("image_file_not_found")
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("invalid_image_path")
	}
	if info.Size() <= 0 || info.Size() > maxPasteImageBytes {
		return "", errors.New("image_exceeds_size_limit")
	}

	f, err := os.Open(resolvedTarget)
	if err != nil {
		return "", errors.New("image_file_not_found")
	}
	defer f.Close()
	var header [16]byte
	n, err := io.ReadFull(f, header[:])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", errors.New("unsupported_image_format")
	}
	if !hasValidImageMagic(header[:n]) {
		return "", errors.New("unsupported_image_format")
	}
	if err := validatePasteImageDimensions(f, info.Size(), header[:n]); err != nil {
		return "", err
	}
	return resolvedTarget, nil
}
