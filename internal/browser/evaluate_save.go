package browser

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// resolveSafeEvaluateSavePath validates that rawSaveTo is a workspace-relative
// path strictly inside <worktreeDir>/.hoxi/tmp/ with no ".." traversal,
// symlink escape, or non-regular target file.
func resolveSafeEvaluateSavePath(worktreeDir, rawSaveTo string) (absPath, relSlash string, err error) {
	root := strings.TrimSpace(worktreeDir)
	if root == "" || !filepath.IsAbs(root) {
		return "", "", actionConflictError{msg: "valid workspace directory is required for evaluate saveTo"}
	}
	realRoot, err := filepath.EvalSymlinks(filepath.Clean(root))
	if err != nil {
		return "", "", actionConflictError{msg: "workspace directory does not exist"}
	}
	rootInfo, err := os.Stat(realRoot)
	if err != nil || !rootInfo.IsDir() {
		return "", "", actionConflictError{msg: "workspace directory is invalid"}
	}

	p := strings.TrimSpace(rawSaveTo)
	if p == "" || len(p) > 512 {
		return "", "", actionConflictError{msg: "saveTo must be a non-empty workspace-relative path under .hoxi/tmp/"}
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return "", "", actionConflictError{msg: "saveTo contains invalid control characters"}
		}
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") || strings.HasPrefix(p, "~") || (len(p) >= 2 && p[1] == ':') {
		return "", "", actionConflictError{msg: fmt.Sprintf("saveTo path %q must be a relative path under .hoxi/tmp/", rawSaveTo)}
	}
	slashRaw := strings.ReplaceAll(p, "\\", "/")
	for _, seg := range strings.Split(slashRaw, "/") {
		if seg == ".." {
			return "", "", actionConflictError{msg: fmt.Sprintf("saveTo path %q must not contain '..' traversal", rawSaveTo)}
		}
	}
	cleaned := path.Clean(slashRaw)
	if !strings.HasPrefix(cleaned, ".hoxi/tmp/") {
		return "", "", actionConflictError{msg: fmt.Sprintf("saveTo path %q must be inside .hoxi/tmp/", rawSaveTo)}
	}
	insideTmp := strings.TrimPrefix(cleaned, ".hoxi/tmp/")
	if insideTmp == "" || insideTmp == "." || insideTmp == ".." || strings.HasPrefix(insideTmp, "../") {
		return "", "", actionConflictError{msg: fmt.Sprintf("saveTo path %q must specify a file inside .hoxi/tmp/", rawSaveTo)}
	}
	parts := strings.Split(cleaned, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return "", "", actionConflictError{msg: fmt.Sprintf("saveTo path %q is invalid", rawSaveTo)}
		}
	}

	// Verify no existing ancestor or target component is a symlink or wrong type.
	cur := realRoot
	for i, seg := range parts {
		cur = filepath.Join(cur, seg)
		isLeaf := i == len(parts)-1
		info, lErr := os.Lstat(cur)
		if lErr != nil {
			if errors.Is(lErr, os.ErrNotExist) {
				continue
			}
			return "", "", actionConflictError{msg: fmt.Sprintf("cannot inspect saveTo path %q: %v", rawSaveTo, lErr)}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", "", actionConflictError{msg: fmt.Sprintf("saveTo path %q traverses or targets a symlink, which is forbidden", rawSaveTo)}
		}
		if isLeaf {
			if !info.Mode().IsRegular() {
				return "", "", actionConflictError{msg: fmt.Sprintf("saveTo path %q must target a regular file", rawSaveTo)}
			}
		} else if !info.IsDir() {
			return "", "", actionConflictError{msg: fmt.Sprintf("saveTo parent path for %q is not a directory", rawSaveTo)}
		}
	}

	targetAbs := filepath.Join(realRoot, filepath.FromSlash(cleaned))
	tmpRoot := filepath.Join(realRoot, ".hoxi", "tmp")
	relToTmp, err := filepath.Rel(tmpRoot, targetAbs)
	if err != nil || relToTmp == "." || relToTmp == ".." || strings.HasPrefix(relToTmp, ".."+string(filepath.Separator)) || filepath.IsAbs(relToTmp) {
		return "", "", actionConflictError{msg: fmt.Sprintf("saveTo path %q escapes .hoxi/tmp/", rawSaveTo)}
	}
	return targetAbs, cleaned, nil
}

func writeEvaluateSaveFile(worktreeDir, rawSaveTo string, data []byte) (string, error) {
	if len(data) > maxEvaluateSaveToBytes {
		return "", actionConflictError{msg: fmt.Sprintf("evaluate result exceeds %d byte saveTo limit", maxEvaluateSaveToBytes)}
	}
	absPath, relSlash, err := resolveSafeEvaluateSavePath(worktreeDir, rawSaveTo)
	if err != nil {
		return "", err
	}
	realRoot, err := filepath.EvalSymlinks(filepath.Clean(strings.TrimSpace(worktreeDir)))
	if err != nil {
		return "", actionConflictError{msg: "workspace directory does not exist"}
	}
	parts := strings.Split(relSlash, "/")
	cur := realRoot
	for i := 0; i < len(parts)-1; i++ {
		cur = filepath.Join(cur, parts[i])
		info, lErr := os.Lstat(cur)
		if lErr != nil {
			if errors.Is(lErr, os.ErrNotExist) {
				if mkErr := os.Mkdir(cur, 0o755); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
					return "", mkErr
				}
				info, lErr = os.Lstat(cur)
			}
			if lErr != nil {
				return "", lErr
			}
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", actionConflictError{msg: fmt.Sprintf("saveTo path %q traverses a non-directory or symlink", rawSaveTo)}
		}
	}

	parentDir := filepath.Dir(absPath)
	realTmpRoot, err := filepath.EvalSymlinks(filepath.Join(realRoot, ".hoxi", "tmp"))
	if err != nil {
		return "", err
	}
	realParent, err := filepath.EvalSymlinks(parentDir)
	if err != nil {
		return "", err
	}
	relParent, err := filepath.Rel(realTmpRoot, realParent)
	if err != nil || relParent == ".." || strings.HasPrefix(relParent, ".."+string(filepath.Separator)) || filepath.IsAbs(relParent) {
		return "", actionConflictError{msg: fmt.Sprintf("saveTo path %q resolves outside .hoxi/tmp/", rawSaveTo)}
	}

	tmpFile, err := os.CreateTemp(realParent, ".hoxi-eval-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return "", err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return "", err
	}
	if err := tmpFile.Close(); err != nil {
		return "", err
	}
	// Re-verify the target path did not become a symlink before rename.
	if info, lErr := os.Lstat(absPath); lErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", actionConflictError{msg: fmt.Sprintf("saveTo path %q targets a symlink or non-regular file", rawSaveTo)}
		}
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return "", lErr
	}
	if err := os.Rename(tmpPath, absPath); err != nil {
		return "", err
	}
	cleanupTmp = false
	return relSlash, nil
}

func finalizeEvaluateSaveTo(worktreeDir, saveTo, result, frameURL, frameID string) (map[string]any, error) {
	data := []byte(result)
	savedRel, err := writeEvaluateSaveFile(worktreeDir, saveTo, data)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"ok":      true,
		"savedTo": savedRel,
		"bytes":   len(data),
		"preview": buildEvaluatePreview(result, evaluatePreviewRunes),
	}
	if arrCount, isArr := jsonArrayItemCount(data); isArr {
		out["itemCount"] = arrCount
	}
	if frameURL != "" {
		out["frameUrl"] = frameURL
	}
	if frameID != "" {
		out["frameId"] = frameID
	}
	return out, nil
}

func jsonArrayItemCount(data []byte) (int, bool) {
	trimmed := strings.TrimSpace(string(data))
	if !strings.HasPrefix(trimmed, "[") {
		return 0, false
	}
	var items []json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
		return 0, false
	}
	return len(items), true
}

func buildEvaluatePreview(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return truncateRunes(s, maxRunes) + "..."
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if len(s) <= maxRunes {
		return s
	}
	n := 0
	for idx := range s {
		if n == maxRunes {
			return s[:idx]
		}
		n++
	}
	return s
}
