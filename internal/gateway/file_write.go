package gateway

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

// A caller-supplied directory is not a policy root. Inspect the actual path,
// including existing symlink ancestors. Only the built-in workspace prefix is
// exempt from the general rule protecting the application's state directory.
func protectedWorkspacePath(target string) bool {
	resolved := canonicalPath(target)
	if isSensitiveCredentialPath(resolved) || hoxipaths.IsProtectedWorkStatePath(resolved) {
		return true
	}
	if def := hoxipaths.DefaultWorkspaceDir(); def != "" {
		if rel, err := filepath.Rel(canonicalPath(def), resolved); err == nil && filepath.IsLocal(rel) {
			resolved = rel
		}
	}
	return hoxipaths.IsDeniedDocOrSpreadsheetPath(resolved)
}

// The caller owns and removes the staged file on every exit. A normal rename
// must never be used as a no-replace operation, even after a negative stat.
func linkOrCreateExclusive(root *os.Root, staged, name string) error {
	if err := root.Link(staged, name); err == nil {
		return nil
	} else if errors.Is(err, os.ErrExist) {
		return errUploadFileExists
	}
	src, err := root.Open(staged)
	if err != nil {
		return errors.New("failed to open staged file")
	}
	defer src.Close()
	return copyExclusive(root, src, name)
}

func copyExclusive(root *os.Root, src io.Reader, name string) error {
	dst, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return errUploadFileExists
	}
	if err != nil {
		return errors.New("failed to create destination file")
	}
	owned, err := dst.Stat()
	if err == nil {
		_, err = io.Copy(dst, src)
	}
	if err == nil {
		err = dst.Sync()
	}
	if closeErr := dst.Close(); err != nil || closeErr != nil {
		if current, statErr := root.Lstat(name); statErr == nil && owned != nil && os.SameFile(owned, current) {
			_ = root.Remove(name)
		}
		return errors.New("failed to save destination file")
	}
	return nil
}
