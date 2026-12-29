package worktree

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/subproc"
)

type txFileEntry struct {
	rel        string
	existed    bool
	indexEntry string
	isSymlink  bool
	linkTarget string
	offset     int64
	size       int64
	mode       os.FileMode
}

type txIndexEntry struct {
	rel        string
	stageEntry string
}

type workingTreeTransaction struct {
	repoRoot        string
	tmpDir          string
	indexPath       string
	indexExisted    bool
	indexMode       os.FileMode
	indexBackupPath string
	packPath        string
	files           []txFileEntry
	indexEntries    []txIndexEntry
}

func readGitIndexStageEntry(repoRoot, rel string) (string, error) {
	out, err := runGitRaw(repoRoot, "ls-files", "--stage", "-z", "--", rel)
	if err != nil {
		return "", fmt.Errorf("read git index entry for %s: %w", rel, err)
	}
	return out, nil
}

func readGitIndexStageEntryWithIndex(repoRoot, indexPath, rel string) (string, error) {
	if strings.TrimSpace(indexPath) == "" {
		return readGitIndexStageEntry(repoRoot, rel)
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitCommandTimeout)
	defer cancel()
	cmd := subproc.CommandContext(ctx, "git", "-C", repoRoot, "ls-files", "--stage", "-z", "--", rel)
	cmd.Env = gitEnvWithIndex(indexPath)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("read git index entry for %s: %w", rel, err)
	}
	return string(out), nil
}

func resolveGitIndexFile(repoRoot string) (string, error) {
	out, err := runGit(repoRoot, "rev-parse", "--git-path", "index")
	if err != nil || strings.TrimSpace(out) == "" {
		return "", fmt.Errorf("resolve git index path: %w", err)
	}
	idxPath := strings.TrimSpace(out)
	if !filepath.IsAbs(idxPath) {
		idxPath = filepath.Join(repoRoot, idxPath)
	}
	return filepath.Clean(idxPath), nil
}

func writeReaderAtomic(r io.Reader, dst string, mode os.FileMode, syncFile bool) error {
	return writeReaderAtomicWithModTime(r, dst, mode, syncFile, time.Time{})
}

func writeReaderAtomicWithModTime(r io.Reader, dst string, mode os.FileMode, syncFile bool, modTime time.Time) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	out, err := os.CreateTemp(dir, "."+filepath.Base(dst)+".hoxi-tx-*")
	if err != nil {
		return err
	}
	tmpDst := out.Name()
	perm := mode.Perm()
	if perm == 0 {
		perm = 0o600
	}
	if err := out.Chmod(perm); err != nil {
		_ = out.Close()
		_ = os.Remove(tmpDst)
		return err
	}
	if _, err := io.Copy(out, r); err != nil {
		_ = out.Close()
		_ = os.Remove(tmpDst)
		return err
	}
	if syncFile {
		if err := out.Sync(); err != nil {
			_ = out.Close()
			_ = os.Remove(tmpDst)
			return err
		}
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpDst)
		return err
	}
	if !modTime.IsZero() {
		_ = os.Chtimes(tmpDst, modTime, modTime)
	}
	if err := os.Rename(tmpDst, dst); err != nil {
		_ = os.Remove(tmpDst)
		return err
	}
	return nil
}

func copyFileExact(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	var modTime time.Time
	if info, statErr := in.Stat(); statErr == nil {
		modTime = info.ModTime()
	}
	return writeReaderAtomicWithModTime(in, dst, mode, false, modTime)
}

func copyFileDurable(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	var modTime time.Time
	if info, statErr := in.Stat(); statErr == nil {
		modTime = info.ModTime()
	}
	return writeReaderAtomicWithModTime(in, dst, mode, true, modTime)
}

func hasDotGitSegment(rel string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == ".git" {
			return true
		}
	}
	return false
}

func beginWorkingTreeTransaction(dir string, rawPaths []string) (*workingTreeTransaction, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("directory is required")
	}
	topLevel, err := runGit(dir, "rev-parse", "--show-toplevel")
	if err != nil || strings.TrimSpace(topLevel) == "" {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	repoRoot := filepath.Clean(strings.TrimSpace(topLevel))
	indexPath, err := resolveGitIndexFile(repoRoot)
	if err != nil {
		return nil, err
	}
	tmpDir, err := os.MkdirTemp("", "hoxi-merge-tx-*")
	if err != nil {
		return nil, err
	}
	tx := &workingTreeTransaction{
		repoRoot:  repoRoot,
		tmpDir:    tmpDir,
		indexPath: indexPath,
	}
	var packFile *os.File
	var packWriter *bufio.Writer
	var copyBuf []byte
	var packOffset int64
	cleanupOnErr := func(retErr error) (*workingTreeTransaction, error) {
		if packFile != nil {
			_ = packFile.Close()
		}
		_ = os.RemoveAll(tmpDir)
		return nil, retErr
	}

	if _, lockErr := os.Lstat(indexPath + ".lock"); lockErr == nil {
		return cleanupOnErr(fmt.Errorf("git index is locked by another process: %s.lock", indexPath))
	} else if !os.IsNotExist(lockErr) {
		return cleanupOnErr(fmt.Errorf("stat git index lock: %w", lockErr))
	}

	if idxInfo, err := os.Lstat(indexPath); err == nil {
		tx.indexExisted = true
		tx.indexMode = idxInfo.Mode().Perm()
		if tx.indexMode == 0 {
			tx.indexMode = 0o600
		}
		tx.indexBackupPath = filepath.Join(tmpDir, "index.bak")
		if err := copyFileExact(indexPath, tx.indexBackupPath, 0o600); err != nil {
			return cleanupOnErr(fmt.Errorf("backup git index: %w", err))
		}
	} else if !os.IsNotExist(err) {
		return cleanupOnErr(fmt.Errorf("stat git index: %w", err))
	}

	seen := make(map[string]struct{}, len(rawPaths))
	for _, raw := range rawPaths {
		if raw == "" {
			continue
		}
		rel := normalizeSnapshotRepoRelPath(repoRoot, raw)
		if rel == "" || hasDotGitSegment(rel) {
			return cleanupOnErr(fmt.Errorf("invalid or protected path in merge transaction: %q", raw))
		}
		if _, ok := seen[rel]; ok {
			continue
		}
		seen[rel] = struct{}{}

		absPath := filepath.Join(repoRoot, filepath.FromSlash(rel))
		info, err := os.Lstat(absPath)
		if os.IsNotExist(err) {
			stageEntry, idxErr := readGitIndexStageEntry(repoRoot, rel)
			if idxErr != nil {
				return cleanupOnErr(idxErr)
			}
			tx.files = append(tx.files, txFileEntry{rel: rel, existed: false, indexEntry: stageEntry})
			continue
		}
		if err != nil {
			return cleanupOnErr(fmt.Errorf("inspect %s before merge: %w", rel, err))
		}
		if info.IsDir() {
			stageEntry, idxErr := readGitIndexStageEntry(repoRoot, rel)
			if idxErr != nil {
				return cleanupOnErr(idxErr)
			}
			tx.indexEntries = append(tx.indexEntries, txIndexEntry{rel: rel, stageEntry: stageEntry})
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, linkErr := os.Readlink(absPath)
			if linkErr != nil {
				return cleanupOnErr(fmt.Errorf("read symlink %s before merge: %w", rel, linkErr))
			}
			tx.files = append(tx.files, txFileEntry{
				rel:        rel,
				existed:    true,
				isSymlink:  true,
				linkTarget: linkTarget,
				mode:       info.Mode(),
			})
			continue
		}
		if !info.Mode().IsRegular() {
			return cleanupOnErr(fmt.Errorf("unsupported file mode on %s", rel))
		}
		if packFile == nil {
			tx.packPath = filepath.Join(tmpDir, "backup.pack")
			packFile, err = os.OpenFile(tx.packPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
			if err != nil {
				return cleanupOnErr(fmt.Errorf("create backup pack: %w", err))
			}
			packWriter = bufio.NewWriterSize(packFile, 256*1024)
			copyBuf = make([]byte, 32*1024)
		}
		in, openErr := os.Open(absPath)
		if openErr != nil {
			return cleanupOnErr(fmt.Errorf("open %s before merge: %w", rel, openErr))
		}
		written, copyErr := io.CopyBuffer(packWriter, in, copyBuf)
		_ = in.Close()
		if copyErr != nil {
			return cleanupOnErr(fmt.Errorf("backup %s before merge: %w", rel, copyErr))
		}
		perm := info.Mode().Perm()
		if perm == 0 {
			perm = 0o644
		}
		tx.files = append(tx.files, txFileEntry{
			rel:     rel,
			existed: true,
			offset:  packOffset,
			size:    written,
			mode:    perm,
		})
		packOffset += written
	}
	if packFile != nil {
		if err := packWriter.Flush(); err != nil {
			return cleanupOnErr(fmt.Errorf("flush backup pack: %w", err))
		}
		if err := packFile.Close(); err != nil {
			packFile = nil
			return cleanupOnErr(fmt.Errorf("close backup pack: %w", err))
		}
	}
	return tx, nil
}

func fileMatchesSection(path string, expected *io.SectionReader) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	bufA := make([]byte, 32*1024)
	bufB := make([]byte, 32*1024)
	for {
		nA, errA := io.ReadFull(f, bufA)
		nB, errB := io.ReadFull(expected, bufB)
		if nA != nB || !bytes.Equal(bufA[:nA], bufB[:nB]) {
			return false, nil
		}
		eofA := errA == io.EOF || errA == io.ErrUnexpectedEOF
		eofB := errB == io.EOF || errB == io.ErrUnexpectedEOF
		if errA != nil && !eofA {
			return false, errA
		}
		if errB != nil && !eofB {
			return false, errB
		}
		if eofA || eofB {
			return eofA && eofB, nil
		}
	}
}

func (tx *workingTreeTransaction) hasFileChanges() (bool, error) {
	if tx == nil {
		return false, nil
	}
	for _, entry := range tx.indexEntries {
		after, err := readGitIndexStageEntry(tx.repoRoot, entry.rel)
		if err != nil {
			return false, err
		}
		if after != entry.stageEntry {
			return true, nil
		}
	}
	if len(tx.files) == 0 {
		return false, nil
	}
	var packIn *os.File
	if tx.packPath != "" {
		f, err := os.Open(tx.packPath)
		if err != nil {
			return false, fmt.Errorf("open backup pack: %w", err)
		}
		packIn = f
		defer packIn.Close()
	}
	for _, entry := range tx.files {
		absPath := filepath.Join(tx.repoRoot, filepath.FromSlash(entry.rel))
		info, err := os.Lstat(absPath)
		if !entry.existed {
			if os.IsNotExist(err) {
				after, idxErr := readGitIndexStageEntry(tx.repoRoot, entry.rel)
				if idxErr != nil {
					return false, idxErr
				}
				if after != entry.indexEntry {
					return true, nil
				}
				continue
			}
			if err != nil {
				return false, fmt.Errorf("inspect %s after apply: %w", entry.rel, err)
			}
			return true, nil
		}
		if os.IsNotExist(err) {
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("inspect %s after apply: %w", entry.rel, err)
		}
		if entry.isSymlink {
			if info.Mode()&os.ModeSymlink == 0 {
				return true, nil
			}
			target, linkErr := os.Readlink(absPath)
			if linkErr != nil {
				return false, fmt.Errorf("read symlink %s after apply: %w", entry.rel, linkErr)
			}
			if target != entry.linkTarget {
				return true, nil
			}
			continue
		}
		if !info.Mode().IsRegular() || info.Size() != entry.size {
			return true, nil
		}
		if (info.Mode().Perm() & 0o111) != (entry.mode.Perm() & 0o111) {
			return true, nil
		}
		if entry.size == 0 {
			continue
		}
		if packIn == nil {
			return false, fmt.Errorf("compare %s: backup pack unavailable", entry.rel)
		}
		same, cmpErr := fileMatchesSection(absPath, io.NewSectionReader(packIn, entry.offset, entry.size))
		if cmpErr != nil {
			return false, fmt.Errorf("compare %s after apply: %w", entry.rel, cmpErr)
		}
		if !same {
			return true, nil
		}
	}
	return false, nil
}

func (tx *workingTreeTransaction) Close() {
	if tx != nil && tx.tmpDir != "" {
		_ = os.RemoveAll(tx.tmpDir)
	}
}

func (tx *workingTreeTransaction) Rollback() error {
	if tx == nil {
		return nil
	}
	var errs []error
	var packIn *os.File
	if tx.packPath != "" {
		f, err := os.Open(tx.packPath)
		if err != nil {
			errs = append(errs, fmt.Errorf("open backup pack: %w", err))
		} else {
			packIn = f
			defer packIn.Close()
		}
	}
	// Phase 1: Remove newly created paths deepest-first before restoring pre-existing
	// entries so dir<->file replacements never collide on ENOTDIR.
	var toRemove []txFileEntry
	var toRestore []txFileEntry
	for _, entry := range tx.files {
		if !entry.existed {
			toRemove = append(toRemove, entry)
		} else {
			toRestore = append(toRestore, entry)
		}
	}
	sort.Slice(toRemove, func(i, j int) bool {
		return len(toRemove[i].rel) > len(toRemove[j].rel)
	})
	for _, entry := range toRemove {
		absPath := filepath.Join(tx.repoRoot, filepath.FromSlash(entry.rel))
		if info, statErr := os.Lstat(absPath); statErr == nil && info.IsDir() {
			if err := os.RemoveAll(absPath); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("remove %s: %w", entry.rel, err))
			}
		} else if err := os.Remove(absPath); err != nil && !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("remove %s: %w", entry.rel, err))
		}
		pruneEmptyParents(tx.repoRoot, filepath.Dir(absPath))
	}
	for _, dirEntry := range tx.indexEntries {
		absPath := filepath.Join(tx.repoRoot, filepath.FromSlash(dirEntry.rel))
		if info, statErr := os.Lstat(absPath); statErr == nil && !info.IsDir() {
			if err := os.Remove(absPath); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("remove file replacing directory %s: %w", dirEntry.rel, err))
			}
		}
	}
	// Phase 2: Restore pre-existing symlinks and regular files.
	for _, entry := range toRestore {
		absPath := filepath.Join(tx.repoRoot, filepath.FromSlash(entry.rel))
		if err := clearNonDirAncestors(tx.repoRoot, entry.rel); err != nil {
			errs = append(errs, fmt.Errorf("clear non-dir ancestor for %s: %w", entry.rel, err))
			continue
		}
		if entry.isSymlink {
			if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
				errs = append(errs, fmt.Errorf("mkdir %s: %w", entry.rel, err))
				continue
			}
			_ = os.RemoveAll(absPath)
			if err := os.Symlink(entry.linkTarget, absPath); err != nil {
				errs = append(errs, fmt.Errorf("restore symlink %s: %w", entry.rel, err))
			}
			continue
		}
		if packIn == nil {
			errs = append(errs, fmt.Errorf("restore %s: backup pack unavailable", entry.rel))
			continue
		}
		if info, statErr := os.Lstat(absPath); statErr == nil && info.IsDir() {
			_ = os.RemoveAll(absPath)
		}
		section := io.NewSectionReader(packIn, entry.offset, entry.size)
		if err := writeReaderAtomic(section, absPath, entry.mode, false); err != nil {
			errs = append(errs, fmt.Errorf("restore %s: %w", entry.rel, err))
		}
	}
	// Phase 3: Recreate pre-existing directories (e.g. uninitialized submodule dirs) deleted by the failed apply.
	for _, dirEntry := range tx.indexEntries {
		absPath := filepath.Join(tx.repoRoot, filepath.FromSlash(dirEntry.rel))
		if _, statErr := os.Lstat(absPath); os.IsNotExist(statErr) {
			if err := os.MkdirAll(absPath, 0o755); err != nil {
				errs = append(errs, fmt.Errorf("restore directory %s: %w", dirEntry.rel, err))
			}
		}
	}

	if _, lockErr := os.Lstat(tx.indexPath + ".lock"); os.IsNotExist(lockErr) {
		if !tx.indexExisted {
			if err := os.Remove(tx.indexPath); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("remove index: %w", err))
			}
		} else {
			if err := copyFileDurable(tx.indexBackupPath, tx.indexPath, tx.indexMode); err != nil {
				errs = append(errs, fmt.Errorf("restore git index: %w", err))
			} else if len(tx.files) > 0 {
				// Atomic file restoration replaces inodes/mtimes; refresh git's
				// stat cache so a subsequent `git apply --3way` does not see
				// stale stat metadata as "does not match index".
				_, _ = runGit(tx.repoRoot, "update-index", "-q", "--refresh")
			}
		}
	} else if lockErr == nil {
		errs = append(errs, fmt.Errorf("restore git index blocked by lock file: %s.lock", tx.indexPath))
	} else {
		errs = append(errs, fmt.Errorf("stat git index lock during rollback: %w", lockErr))
	}
	globalRepoDiffCache.invalidate(tx.repoRoot)
	return errors.Join(errs...)
}

func clearNonDirAncestors(repoRoot, relSlash string) error {
	parts := strings.Split(relSlash, "/")
	if len(parts) <= 1 {
		return nil
	}
	cur := filepath.Clean(repoRoot)
	for _, seg := range parts[:len(parts)-1] {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		cur = filepath.Join(cur, seg)
		info, err := os.Lstat(cur)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			if rmErr := os.Remove(cur); rmErr != nil && !os.IsNotExist(rmErr) {
				return rmErr
			}
			return nil
		}
	}
	return nil
}

func pruneEmptyParents(repoRoot, dir string) {
	cleanRoot := filepath.Clean(repoRoot)
	cur := filepath.Clean(dir)
	for cur != cleanRoot && strings.HasPrefix(cur, cleanRoot+string(filepath.Separator)) {
		if err := os.Remove(cur); err != nil {
			return
		}
		cur = filepath.Dir(cur)
	}
}
