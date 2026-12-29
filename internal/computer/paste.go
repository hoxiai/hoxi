package computer

import (
	"bytes"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const (
	maxPasteImagePathLen = 1024
	maxPasteImageBytes   = 20 << 20 // 20 MiB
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

// ResolvePasteImagePath validates and canonicalizes an image path for atomic
// clipboard paste. The resolved regular image file must stay strictly inside
// the authorized session worktree directory or Hoxi's attachments directory.
func ResolvePasteImagePath(worktreeDir, rawPath string) (string, error) {
	clean := strings.TrimSpace(rawPath)
	if err := validateImagePathSyntax(clean); err != nil {
		return "", err
	}
	if strings.TrimSpace(worktreeDir) == "" {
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
				allowed = true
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
	return resolvedTarget, nil
}
