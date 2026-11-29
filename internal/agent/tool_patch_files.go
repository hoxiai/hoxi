package agent

import (
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Bind the directory entry, not just its spelling. For new subdirectories hold
// the closest existing ancestor until approval; never create anything to ask.
type patchFile struct {
	root              *os.Root
	anchor, canonical string
	dirs              []string
	name              string
	initial           os.FileInfo
}

type patchFiles map[string]*patchFile

func (files patchFiles) close() {
	for _, f := range files {
		f.root.Close()
	}
}

func bindPatchFiles(targets []string) (patchFiles, []string, error) {
	files := patchFiles{}
	var real []string
	for _, path := range targets {
		if files[path] == nil {
			f, err := bindPatchFile(path)
			if err != nil {
				files.close()
				return nil, nil, err
			}
			files[path] = f
		}
		f := files[path]
		real = append(real, filepath.Join(f.canonical, filepath.Join(f.dirs...), f.name))
	}
	return files, real, nil
}

func openPatchDir(root *os.Root, name string) (*os.Root, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("patch parent %q is not a plain directory", name)
	}
	child, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := child.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		child.Close()
		return nil, fmt.Errorf("patch parent %q changed", name)
	}
	return child, nil
}

func bindPatchFile(path string) (*patchFile, error) {
	if !filepath.IsAbs(path) || filepath.Dir(path) == path {
		return nil, fmt.Errorf("invalid patch file %q", path)
	}
	anchor := filepath.Dir(path)
	for {
		_, err := os.Lstat(anchor)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) || filepath.Dir(anchor) == anchor {
			return nil, err
		}
		anchor = filepath.Dir(anchor)
	}
	canonical, err := filepath.EvalSymlinks(anchor)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(canonical)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("patch parent %q is not a plain directory", canonical)
	}
	root, err := os.OpenRoot(canonical)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		root.Close()
		return nil, fmt.Errorf("patch parent %q changed", canonical)
	}
	f := &patchFile{root: root, name: filepath.Base(path), anchor: anchor, canonical: canonical}
	rel, err := filepath.Rel(anchor, filepath.Dir(path))
	if err != nil {
		root.Close()
		return nil, err
	}
	if rel != "." {
		f.dirs = strings.Split(rel, string(filepath.Separator))
	}
	if err := f.verifyAnchor(); err != nil {
		root.Close()
		return nil, err
	}
	if len(f.dirs) == 0 {
		f.initial, err = f.statLeaf(root)
		if err != nil && !os.IsNotExist(err) {
			root.Close()
			return nil, err
		}
	}
	return f, nil
}

func (f *patchFile) verifyAnchor() error {
	real, err := filepath.EvalSymlinks(f.anchor)
	if err != nil || real != f.canonical {
		return fmt.Errorf("patch directory changed: %s", f.anchor)
	}
	current, err := os.Stat(f.anchor)
	if err != nil {
		return err
	}
	pinned, err := f.root.Stat(".")
	if err != nil || !os.SameFile(current, pinned) {
		return fmt.Errorf("patch directory replaced: %s", f.anchor)
	}
	return nil
}

// Descend one component per handle. A relative symlink into a different
// directory under the same ancestor is not an approved parent either.
func (f *patchFile) parent(create bool) (*os.Root, error) {
	if err := f.verifyAnchor(); err != nil {
		return nil, err
	}
	for len(f.dirs) > 0 {
		name := f.dirs[0]
		next, err := openPatchDir(f.root, name)
		if os.IsNotExist(err) && create {
			if err = f.root.Mkdir(name, 0755); err != nil && !os.IsExist(err) {
				return nil, err
			}
			next, err = openPatchDir(f.root, name)
		}
		if err != nil {
			return nil, err
		}
		f.root.Close()
		f.root = next
		f.dirs = f.dirs[1:]
		f.anchor = filepath.Join(f.anchor, name)
		f.canonical = filepath.Join(f.canonical, name)
	}
	return f.root, nil
}

func (f *patchFile) statLeaf(parent *os.Root) (os.FileInfo, error) {
	st, err := parent.Lstat(f.name)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("patch target %q is not a regular file", f.name)
	}
	return st, nil
}

func (f *patchFile) check(parent *os.Root) (os.FileInfo, error) {
	st, err := f.statLeaf(parent)
	if err != nil && (!os.IsNotExist(err) || f.initial == nil) {
		return nil, err
	}
	if st == nil || f.initial == nil || !os.SameFile(f.initial, st) {
		return nil, fmt.Errorf("patch target %q changed since approval", f.name)
	}
	return st, nil
}

func (f *patchFile) stat() (os.FileInfo, error) {
	p, err := f.parent(false)
	if err != nil {
		return nil, err
	}
	return f.check(p)
}

func (f *patchFile) read() ([]byte, error) {
	p, err := f.parent(false)
	if err != nil {
		return nil, err
	}
	st, err := f.check(p)
	if err != nil {
		return nil, err
	}
	file, err := p.Open(f.name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(st, opened) {
		return nil, fmt.Errorf("patch target changed while opening %q", f.name)
	}
	return io.ReadAll(file)
}

func (f *patchFile) remove() error {
	p, err := f.parent(false)
	if err != nil {
		return err
	}
	if _, err = f.check(p); err != nil {
		return err
	}
	err = p.Remove(f.name)
	if err == nil {
		f.initial = nil
	}
	return err
}

func (f *patchFile) write(data []byte, mode os.FileMode) error {
	p, err := f.parent(true)
	if err != nil {
		return err
	}
	st, err := f.check(p)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if mode == 0 {
		mode = 0644
		if st != nil {
			mode = st.Mode().Perm()
		}
	}
	name := ".hoxi-edit-" + rand.Text()
	tmp, err := p.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	installed := false
	defer func() {
		if !installed {
			_ = p.Remove(name)
		}
	}()
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Chmod(mode.Perm())
	}
	if err == nil {
		err = tmp.Sync()
	}
	written, statErr := tmp.Stat()
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if statErr != nil {
		return statErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err = f.verifyAnchor(); err != nil {
		return err
	}
	if _, err = f.check(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err = p.Rename(name, f.name); err != nil {
		return err
	}
	installed = true
	f.initial = written
	return nil
}
