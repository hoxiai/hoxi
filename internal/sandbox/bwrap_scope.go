package sandbox

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// A bind mount cannot deny creation of a filename that does not yet exist.
// Seal the parent and grant only existing, real child directories that were
// explicitly selected by the owner of the profile. Never create placeholders
// in the user's tree or follow a redirected installation/cache directory.
func restrictBwrapRoot(p *Profile, root string, children ...string) {
	if root == "" || root == "/" {
		return
	}
	root = resolvePathSymlinks(root)
	r := WriteScopeRestriction{Root: PathRule{Path: root, Kind: PathSubtree}}
	for _, child := range children {
		path := filepath.Join(root, child)
		if st, err := os.Lstat(path); err == nil && st.IsDir() && st.Mode()&os.ModeSymlink == 0 {
			r.AllowWrite = append(r.AllowWrite, PathRule{Path: path, Kind: PathSubtree})
		}
	}
	p.Filesystem.WriteRestrictions = append(p.Filesystem.WriteRestrictions, r)
}

// bwrap has no noexec bind option. Mask executable files in read-only trees
// rather than treating a read-only mount as an execution ban. Fail closed on
// incomplete enumeration; symlinks are not traversed to unrelated host trees.
func bwrapExecutableMasks(p Profile) ([]PathRule, error) {
	var masks []PathRule
	visited := 0
	for _, rule := range p.Filesystem.DenyExec {
		if rule.Kind == PathRegex {
			continue // nested rule names are handled by the scope's read-only root
		}
		root, err := validateConcretePath(rule.Path)
		if err != nil {
			return nil, err
		}
		if p.partition != nil && root == p.partition.root {
			root = p.partition.leaf // siblings are already hidden
		}
		if _, err := os.Lstat(root); os.IsNotExist(err) {
			continue
		}
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			visited++
			if visited > bwrapMaxWalkEntries || len(masks) > bwrapMaxMaskedSiblings {
				return fmt.Errorf("execution denial exceeds sandbox scan limit")
			}
			if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			st, err := d.Info()
			if err != nil {
				return err
			}
			if st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
				masks = append(masks, PathRule{Path: path, Kind: PathLiteral})
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("prepare execution denial: %w", err)
		}
	}
	return masks, nil
}
