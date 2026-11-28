package worktree

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Unlike a portable snapshot for a new worktree, a merge must not report
// success after dropping files because of an IO error or a capture budget.
func captureMergeUntrackedFiles(dir string) ([]PortableUntrackedFile, error) {
	repoRoot, err := runGit(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	entries, err := runGitRaw(repoRoot, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	if len(entries) >= maxGitCommandOutputBytes {
		return nil, fmt.Errorf("untracked file list exceeds merge budget")
	}
	if entries == "" {
		return nil, nil
	}
	root, err := os.OpenRoot(repoRoot)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var files []PortableUntrackedFile
	var total int64
	for rel := range strings.SplitSeq(strings.TrimSuffix(entries, "\x00"), "\x00") {
		if rel != "" && (strings.HasPrefix(rel, ".opencode/") || isIgnoredUntrackedWorktreePath(rel) || isRootEnvFile(rel)) {
			continue
		}
		if normalizeSnapshotRepoRelPath(repoRoot, rel) != rel || rel == "" || hasDotGitSegment(rel) {
			return nil, fmt.Errorf("unsupported untracked merge path %q", rel)
		}
		if len(files) == maxDiffUntrackedFiles {
			return nil, fmt.Errorf("too many untracked files to merge (limit %d); commit or stage them first", maxDiffUntrackedFiles)
		}
		file, err := readMergeUntrackedFile(root, rel, maxPortableUntrackedBytes-total)
		if err != nil {
			return nil, fmt.Errorf("untracked file %q: %w", rel, err)
		}
		total += int64(len(file.Data))
		files = append(files, file)
	}
	return files, nil
}

func readMergeUntrackedFile(root *os.Root, rel string, remaining int64) (PortableUntrackedFile, error) {
	name := filepath.FromSlash(rel)
	info, err := root.Lstat(name)
	if err != nil {
		return PortableUntrackedFile{}, err
	}
	if !info.Mode().IsRegular() {
		return PortableUntrackedFile{}, fmt.Errorf("not a regular file; commit or stage it before merging")
	}
	limit := min(int64(maxSnapshotUntrackedFileSize), remaining)
	if info.Size() > limit {
		return PortableUntrackedFile{}, fmt.Errorf("exceeds untracked merge budget; commit or stage it before merging")
	}
	f, err := root.Open(name)
	if err != nil {
		return PortableUntrackedFile{}, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return PortableUntrackedFile{}, err
	}
	if !os.SameFile(info, opened) {
		return PortableUntrackedFile{}, fmt.Errorf("changed while preparing merge")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return PortableUntrackedFile{}, err
	}
	if int64(len(data)) > limit {
		return PortableUntrackedFile{}, fmt.Errorf("exceeds untracked merge budget; commit or stage it before merging")
	}
	return PortableUntrackedFile{RelPath: rel, Mode: opened.Mode().Perm(), Data: data}, nil
}
