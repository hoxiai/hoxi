package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/hoxiai/hoxi/internal/subproc"
)

// ErrMergeConflict marks a MergeWorkingState call that could not combine the
// changes cleanly; the target directory is left as it was.
var ErrMergeConflict = errors.New("merge conflict")

type gitlinkPatchOp struct {
	relPath string
	oldMode string
	newMode string
	newSHA  string
}

type preparedMergeSource struct {
	srcDir         string
	diffBase       string
	patch          string
	hasGitlinks    bool
	untrackedFiles []PortableUntrackedFile
}

func prepareMergeWorkingSources(dstDir string, srcDirs ...string) ([]preparedMergeSource, []string, error) {
	var sources []preparedMergeSource
	var paths []string
	dstHead, _ := runGit(dstDir, "rev-parse", "--verify", "HEAD")
	dstHead = strings.TrimSpace(dstHead)
	for _, src := range srcDirs {
		src = strings.TrimSpace(src)
		if src == "" || filepath.Clean(src) == filepath.Clean(dstDir) {
			continue
		}
		diffBase := "HEAD"
		if dstHead != "" {
			if mb, err := runGit(src, "merge-base", "HEAD", dstHead); err == nil && strings.TrimSpace(mb) != "" {
				diffBase = strings.TrimSpace(mb)
			}
		}
		rawDiff, err := runGitRaw(src, "diff", "--raw", "--no-renames", "--no-abbrev", "-z", diffBase)
		if err != nil {
			return nil, nil, fmt.Errorf("read changes in %s: %w", src, err)
		}
		if len(rawDiff) >= maxGitCommandOutputBytes {
			return nil, nil, fmt.Errorf("read changes in %s: tracked path list exceeds merge budget", src)
		}
		hasGitlinks := false
		if rawDiff != "" {
			records := strings.Split(rawDiff, "\x00")
			for i := 0; i+1 < len(records); i += 2 {
				metaLine := strings.TrimPrefix(records[i], ":")
				relPath := records[i+1]
				if metaLine == "" || relPath == "" {
					continue
				}
				paths = append(paths, relPath)
				fields := strings.Fields(metaLine)
				if len(fields) >= 5 && (fields[0] == "160000" || fields[1] == "160000") {
					hasGitlinks = true
				}
			}
		}
		patch := ""
		if !hasGitlinks {
			patch, err = runGitRaw(src, "diff", "--binary", "--full-index", diffBase)
			if err != nil {
				return nil, nil, fmt.Errorf("read changes in %s: %w", src, err)
			}
			if len(patch) >= maxGitCommandOutputBytes {
				return nil, nil, fmt.Errorf("read changes in %s: tracked patch exceeds merge budget", src)
			}
		}
		untracked, err := captureMergeUntrackedFiles(src)
		if err != nil {
			return nil, nil, fmt.Errorf("read changes in %s: %w", src, err)
		}
		for _, uf := range untracked {
			paths = append(paths, uf.RelPath)
		}
		sources = append(sources, preparedMergeSource{
			srcDir:         src,
			diffBase:       diffBase,
			patch:          patch,
			hasGitlinks:    hasGitlinks,
			untrackedFiles: untracked,
		})
	}
	return sources, paths, nil
}

// WorkingStateMerge pairs one target working tree with the source worktrees
// from the same repository whose changes should be folded into it.
type WorkingStateMerge struct {
	DstDir  string
	SrcDirs []string
}

// MergeWorkingState folds the uncommitted changes of each source worktree into
// dstDir, in order. Sources and target must share history (sibling worktrees of
// one repository). Changes already present in the target, such as those a
// source inherited from an earlier source, merge cleanly through a three-way
// apply using an isolated scratch index so dstDir's real git staging area is
// never polluted. On any conflict the target is restored and ErrMergeConflict
// returned, unlike TransferWorkingState, which skips hunks that do not apply.
func MergeWorkingState(dstDir string, srcDirs ...string) error {
	return MergeWorkingStates([]WorkingStateMerge{{DstDir: dstDir, SrcDirs: srcDirs}})
}

// MergeWorkingStates applies one or more repository merges atomically: every
// target's sources are prepared before any working tree is modified, and if any
// target encounters a conflict or error every modified target is rolled back.
func MergeWorkingStates(merges []WorkingStateMerge) error {
	if len(merges) == 0 {
		return nil
	}
	type preparedTarget struct {
		dstDir       string
		sources      []preparedMergeSource
		touchedPaths []string
	}
	prepared := make([]preparedTarget, 0, len(merges))
	seenTargets := make(map[string]bool, len(merges))
	for _, entry := range merges {
		dstDir := strings.TrimSpace(entry.DstDir)
		if dstDir == "" {
			return errors.New("target directory is required")
		}
		key := filepath.Clean(dstDir)
		if resolved, err := filepath.EvalSymlinks(key); err == nil && resolved != "" {
			key = filepath.Clean(resolved)
		}
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if seenTargets[key] {
			return fmt.Errorf("duplicate merge target directory: %s", dstDir)
		}
		seenTargets[key] = true
		sources, touchedPaths, err := prepareMergeWorkingSources(dstDir, entry.SrcDirs...)
		if err != nil {
			return err
		}
		if len(sources) == 0 {
			continue
		}
		prepared = append(prepared, preparedTarget{
			dstDir:       dstDir,
			sources:      sources,
			touchedPaths: touchedPaths,
		})
	}
	if len(prepared) == 0 {
		return nil
	}

	txs := make([]*workingTreeTransaction, 0, len(prepared))
	defer func() {
		for _, tx := range txs {
			tx.Close()
		}
	}()
	rollbackAll := func(cause error) error {
		var restoreErrs []string
		for i := len(txs) - 1; i >= 0; i-- {
			if restoreErr := txs[i].Rollback(); restoreErr != nil {
				restoreErrs = append(restoreErrs, restoreErr.Error())
			}
		}
		if len(restoreErrs) > 0 {
			return fmt.Errorf("%w (restore failed: %s)", cause, strings.Join(restoreErrs, "; "))
		}
		return cause
	}

	for _, item := range prepared {
		tx, err := beginWorkingTreeTransaction(item.dstDir, item.touchedPaths)
		if err != nil {
			return rollbackAll(err)
		}
		txs = append(txs, tx)
		scratchIndex := filepath.Join(tx.tmpDir, "merge.index")
		if tx.indexExisted {
			if err := copyFileExact(tx.indexBackupPath, scratchIndex, 0o600); err != nil {
				return rollbackAll(fmt.Errorf("prepare scratch merge index: %w", err))
			}
		}
		for _, src := range item.sources {
			if err := applyPreparedMergeSource(src, item.dstDir, tx.repoRoot, scratchIndex); err != nil {
				return rollbackAll(err)
			}
		}
	}
	for _, item := range prepared {
		globalRepoDiffCache.invalidate(item.dstDir)
	}
	return nil
}

func propagateGitlinkOps(dstDir string, ops []gitlinkPatchOp) error {
	for _, op := range ops {
		var idxErr error
		if op.newMode == "160000" {
			_, idxErr = runGit(dstDir, "update-index", "--add", "--cacheinfo", fmt.Sprintf("160000,%s,%s", op.newSHA, op.relPath))
		} else if op.oldMode == "160000" && op.newMode == "000000" {
			_, idxErr = runGit(dstDir, "update-index", "--force-remove", "--", op.relPath)
		}
		if idxErr != nil {
			return fmt.Errorf("update submodule gitlink %s: %w", op.relPath, idxErr)
		}
	}
	return nil
}

func applyPreparedMergeSource(src preparedMergeSource, dstDir, dstRoot, scratchIndex string) error {
	patch := src.patch
	var excludeFromStage []string
	var gitlinks []gitlinkPatchOp
	if src.hasGitlinks {
		var touched []string
		var skippedSubmodules []string
		var err error
		touched, gitlinks, skippedSubmodules, err = planWorktreePatchPathsWithIndex(dstDir, scratchIndex, src.srcDir, src.diffBase)
		if err != nil {
			return fmt.Errorf("%w: %s: %v", ErrMergeConflict, filepath.Base(src.srcDir), err)
		}
		for _, op := range gitlinks {
			excludeFromStage = append(excludeFromStage, op.relPath)
		}
		excludeFromStage = append(excludeFromStage, skippedSubmodules...)
		if len(touched) > 0 {
			diffArgs := []string{"diff", "--binary", "--full-index", "--no-renames", src.diffBase}
			if len(skippedSubmodules) > 0 {
				diffArgs = append(diffArgs, "--", ".")
				for _, sub := range skippedSubmodules {
					diffArgs = append(diffArgs, ":(exclude,literal)"+sub)
				}
			}
			generated, genErr := runGitRaw(src.srcDir, diffArgs...)
			if genErr != nil {
				return fmt.Errorf("read changes in %s: %w", src.srcDir, genErr)
			}
			if len(generated) >= maxGitCommandOutputBytes {
				return fmt.Errorf("read changes in %s: tracked patch exceeds merge budget", src.srcDir)
			}
			patch = generated
		}
	}
	if strings.TrimSpace(patch) != "" {
		if err := applyThreeWayWithIndex(dstDir, scratchIndex, patch, excludeFromStage); err != nil {
			return fmt.Errorf("%w: %s: %v", ErrMergeConflict, filepath.Base(src.srcDir), err)
		}
	}
	if len(gitlinks) > 0 {
		if err := propagateGitlinkOps(dstDir, gitlinks); err != nil {
			return err
		}
	}
	for _, file := range src.untrackedFiles {
		target := filepath.Join(dstRoot, filepath.FromSlash(file.RelPath))
		if existing, readErr := os.ReadFile(target); readErr == nil {
			if !bytes.Equal(existing, file.Data) {
				return fmt.Errorf("%w: %s: both sides created %s", ErrMergeConflict, filepath.Base(src.srcDir), file.RelPath)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, file.Data, file.Mode.Perm()|0o600); err != nil {
			return err
		}
	}
	return nil
}

func gitEnvWithIndex(indexPath string) []string {
	base := nonInteractiveGitEnv()
	env := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if strings.HasPrefix(kv, "GIT_INDEX_FILE=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "GIT_INDEX_FILE="+indexPath)
}

// applyThreeWayWithIndex applies patch with --3way --index against an isolated
// temporary GIT_INDEX_FILE so the real staging area of dir is never modified.
// excludeFromStage omits submodule gitlink paths from `git add -u` so stale
// submodule working checkouts do not clobber gitlink commits recorded in the
// scratch index.
func applyThreeWayWithIndex(dir, scratchIndex, patch string, excludeFromStage []string) error {
	env := gitEnvWithIndex(scratchIndex)
	addCtx, addCancel := context.WithTimeout(context.Background(), gitCommandTimeout)
	defer addCancel()
	addArgs := []string{"-C", dir, "add", "-u"}
	if len(excludeFromStage) > 0 {
		addArgs = append(addArgs, "--", ".")
		for _, rel := range excludeFromStage {
			addArgs = append(addArgs, ":(exclude,literal)"+rel)
		}
	}
	addCmd := subproc.CommandContext(addCtx, "git", addArgs...)
	addCmd.Env = env
	if output, err := addCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w", strings.TrimSpace(string(output)), err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitCommandTimeout)
	defer cancel()
	cmd := subproc.CommandContext(ctx, "git", "-c", "core.autocrlf=false", "-C", dir, "apply", "--3way", "--index", "--whitespace=nowarn", "-")
	cmd.Env = env
	cmd.Stdin = strings.NewReader(patch)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w", strings.TrimSpace(string(output)), err)
	}
	return nil
}

// HasCommittedHead reports whether dir is itself the root of a git repository
// with at least one commit, the precondition for creating isolated worktrees.
// A subdirectory of a repository does not qualify: git worktree would check
// out the whole parent repository, so the session would silently work on a
// different project than the folder the user opened.
func HasCommittedHead(dir string) bool {
	return HeadCommit(dir) != ""
}

// HeadCommit returns the resolved HEAD commit SHA when dir is itself the root
// of a git repository with at least one commit, or "" otherwise.
func HeadCommit(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	topLevel, err := runGit(dir, "rev-parse", "--show-toplevel")
	if err != nil || strings.TrimSpace(topLevel) == "" {
		return ""
	}
	if !sameRootPath(topLevel, dir) {
		return ""
	}
	commit, err := runGit(dir, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(commit)
}

func isValidHexCommitRef(ref string) bool {
	if len(ref) < 7 || len(ref) > 64 {
		return false
	}
	for _, r := range ref {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
			continue
		}
		return false
	}
	return true
}

func resolvePinnedBaseCommit(repoRoot, baseCommit string) (string, error) {
	trimmed := strings.TrimSpace(baseCommit)
	if !isValidHexCommitRef(trimmed) {
		return "", fmt.Errorf("invalid base commit %q", trimmed)
	}
	resolved, err := runGit(repoRoot, "rev-parse", "--verify", "--quiet", trimmed+"^{commit}")
	if err != nil || strings.TrimSpace(resolved) == "" {
		return "", fmt.Errorf("base commit %q not found in repository", trimmed)
	}
	return strings.TrimSpace(resolved), nil
}

// sameRootPath compares two directories after resolving symlinks.
func sameRootPath(left, right string) bool {
	leftCanonical, leftErr := filepath.EvalSymlinks(left)
	rightCanonical, rightErr := filepath.EvalSymlinks(right)
	if leftErr != nil || rightErr != nil {
		return false
	}
	return filepath.Clean(leftCanonical) == filepath.Clean(rightCanonical)
}

func (m *worktreeManager) Apply(sessionID, mode string) error {
	return m.ApplyWithMessage(sessionID, mode, "")
}

func (m *worktreeManager) ApplyWithMessage(sessionID, mode, message string) error {
	return m.applyWithReview(sessionID, mode, message, nil)
}

func (m *worktreeManager) applyWithReview(sessionID, mode, message string, expected *mergeReview) error {
	return m.applyGuarded(sessionID, mode, message, expected, false)
}

// ApplyChangesWithMessage is for callers that record a delivery receipt: a
// clean worktree is not a successful delivery. Ordinary Apply stays idempotent.
func (m *worktreeManager) ApplyChangesWithMessage(sessionID, mode, message string) error {
	return m.applyGuarded(sessionID, mode, message, nil, true)
}

var ErrNoWorktreeChanges = errors.New("no worktree changes to apply")

func (m *worktreeManager) applyGuarded(sessionID, mode, message string, expected *mergeReview, requireChanges bool) error {
	sessionID = sanitizeSessionID(sessionID)
	m.roots.Lock()
	guard := m.roots.applyGuard
	m.roots.Unlock()
	apply := func() error { return m.apply(sessionID, mode, message, expected, requireChanges) }
	if guard != nil {
		return guard(sessionID, apply)
	}
	return apply()
}

func (m *worktreeManager) apply(sessionID, mode, message string, expected *mergeReview, requireChanges bool) error {
	m.ops.Lock()
	defer m.ops.Unlock()
	sessionID = sanitizeSessionID(sessionID)
	m.mu.RLock()
	meta, ok := m.sessions[sessionID]
	m.mu.RUnlock()
	if !ok {
		candidate := filepath.Join(m.rootDir, ".hoxi", "worktrees", sessionID)
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			br, _ := runGit(candidate, "rev-parse", "--abbrev-ref", "HEAD")
			if br == "" {
				br = "hoxi/" + sessionID
			}
			meta = worktreeMeta{
				SessionID: sessionID,
				Isolated:  true,
				Directory: candidate,
				Branch:    br,
			}
			ok = true
		}
	}
	if !ok || !meta.Isolated {
		return errors.New("session does not have an isolated worktree")
	}
	if branch, err := runGit(meta.Directory, "symbolic-ref", "--short", "HEAD"); err == nil {
		meta.Branch = branch
	}
	if expected != nil && !expected.matches(m.rootDir, meta.Directory) {
		return errMergeReviewChanged
	}

	snapshotMsg := ""
	if mode == "merge" {
		snapshotMsg = strings.TrimSpace(message)
		if snapshotMsg == "" {
			snapshotMsg = "Merge hoxi session " + sessionID
		}
	}
	if err := snapshotWorktreeWithMessage(meta.Directory, sessionID, snapshotMsg); err != nil {
		return err
	}
	defer func() {
		globalRepoDiffCache.invalidate(meta.Directory)
		globalRepoDiffCache.invalidate(m.rootDir)
	}()

	if mode == "merge" {
		if existingMergeHead, preErr := runGit(m.rootDir, "rev-parse", "--verify", "--quiet", "MERGE_HEAD"); preErr == nil && strings.TrimSpace(existingMergeHead) != "" {
			return fmt.Errorf("%w: another merge is already in progress in %s (MERGE_HEAD=%s)", ErrMergeConflict, m.rootDir, strings.TrimSpace(existingMergeHead))
		}
		if idxPath, idxErr := resolveGitIndexFile(m.rootDir); idxErr == nil {
			if _, lockErr := os.Lstat(idxPath + ".lock"); lockErr == nil {
				return fmt.Errorf("%w: git index.lock already exists in %s", ErrMergeConflict, m.rootDir)
			}
		}
		// Resolve attribution against the session worktree that produced the
		// change, not the project repo the merge commit lands in.
		mergeMsg := strings.TrimSpace(message)
		if mergeMsg == "" {
			mergeMsg = "Merge hoxi session " + sessionID
		}
		source := meta.Branch
		if expected != nil {
			var err error
			source, err = expected.sourceForMerge(m.rootDir, meta.Directory)
			if err != nil {
				return err
			}
		}
		var beforeHead, beforeTree string
		if requireChanges {
			paths, err := runGitRaw(m.rootDir, "diff", "--name-only", "-z", "HEAD..."+source, "--")
			if err != nil {
				return err
			}
			if paths == "" {
				return ErrNoWorktreeChanges
			}
			beforeHead, err = runGit(m.rootDir, "rev-parse", "--verify", "HEAD")
			if err != nil {
				return fmt.Errorf("read target HEAD before merge: %w", err)
			}
			beforeTree, err = runGit(m.rootDir, "rev-parse", "--verify", "HEAD^{tree}")
			if err != nil {
				return fmt.Errorf("read target tree before merge: %w", err)
			}
		}
		if _, err := runGit(m.rootDir, "merge", "--no-ff", "-m", appendHoxiCoAuthorFor(meta.Directory, mergeMsg), source); err != nil {
			if postMergeHead, postErr := runGit(m.rootDir, "rev-parse", "--verify", "--quiet", "MERGE_HEAD"); postErr == nil && strings.TrimSpace(postMergeHead) != "" {
				_, _ = runGit(m.rootDir, "merge", "--abort")
			}
			return fmt.Errorf("%w: %v", ErrMergeConflict, err)
		}
		if requireChanges {
			afterTree, err := runGit(m.rootDir, "rev-parse", "--verify", "HEAD^{tree}")
			if err != nil {
				return fmt.Errorf("read target tree after merge: %w", err)
			}
			if strings.TrimSpace(afterTree) == strings.TrimSpace(beforeTree) {
				if _, resetErr := runGit(m.rootDir, "reset", "--soft", strings.TrimSpace(beforeHead)); resetErr != nil {
					return fmt.Errorf("revert no-op delivery merge: %w", resetErr)
				}
				return ErrNoWorktreeChanges
			}
		}
		return nil
	}

	// Default mode: "patch" — applies changes cleanly onto main workspace without polluting commit history
	if idxPath, idxErr := resolveGitIndexFile(m.rootDir); idxErr == nil {
		if _, lockErr := os.Lstat(idxPath + ".lock"); lockErr == nil {
			return fmt.Errorf("%w: git index.lock already exists in %s", ErrMergeConflict, m.rootDir)
		}
	}
	base, err := runGit(m.rootDir, "merge-base", "HEAD", meta.Branch)
	if err != nil || strings.TrimSpace(base) == "" {
		return fmt.Errorf("resolve apply base: %v", err)
	}
	baseRef := strings.TrimSpace(base)
	touchedPaths, gitlinkOps, skippedSubmodules, err := planWorktreePatchPathsWithIndex(m.rootDir, "", meta.Directory, baseRef+"..HEAD")
	if err != nil {
		return fmt.Errorf("list worktree patch paths: %w", err)
	}
	if len(touchedPaths) == 0 {
		if requireChanges {
			return ErrNoWorktreeChanges
		}
		return nil
	}

	diffArgs := []string{"diff", "--binary", "--full-index", "--no-renames", baseRef + "..HEAD"}
	if len(skippedSubmodules) > 0 {
		diffArgs = append(diffArgs, "--", ".")
		for _, sub := range skippedSubmodules {
			diffArgs = append(diffArgs, ":(exclude,literal)"+sub)
		}
	}
	diffPatch, err := runGitRaw(meta.Directory, diffArgs...)
	if err != nil {
		return fmt.Errorf("generate worktree patch: %w", err)
	}
	if len(diffPatch) >= maxGitCommandOutputBytes {
		return fmt.Errorf("generate worktree patch: diff exceeds %d-byte budget", maxGitCommandOutputBytes)
	}
	if strings.TrimSpace(diffPatch) == "" {
		if requireChanges {
			return ErrNoWorktreeChanges
		}
		return nil
	}

	tx, err := beginWorkingTreeTransaction(m.rootDir, touchedPaths)
	if err != nil {
		return fmt.Errorf("prepare patch rollback: %w", err)
	}
	defer tx.Close()

	scratchIndex := filepath.Join(tx.tmpDir, "patch.index")
	if tx.indexExisted {
		if err := copyFileExact(tx.indexBackupPath, scratchIndex, 0o600); err != nil {
			return fmt.Errorf("prepare scratch patch index: %w", err)
		}
	}
	excludeFromStage := make([]string, 0, len(gitlinkOps)+len(skippedSubmodules))
	for _, op := range gitlinkOps {
		excludeFromStage = append(excludeFromStage, op.relPath)
	}
	excludeFromStage = append(excludeFromStage, skippedSubmodules...)
	if err := applyThreeWayWithIndex(m.rootDir, scratchIndex, diffPatch, excludeFromStage); err != nil {
		if restoreErr := tx.Rollback(); restoreErr != nil {
			return fmt.Errorf("%w: git apply --3way failed: %v (restore failed: %v)", ErrMergeConflict, err, restoreErr)
		}
		return fmt.Errorf("%w: git apply --3way failed: %v", ErrMergeConflict, err)
	}
	// Propagate explicit submodule gitlink pointer updates to the target repo's
	// real index without staging regular file modifications.
	if err := propagateGitlinkOps(m.rootDir, gitlinkOps); err != nil {
		if restoreErr := tx.Rollback(); restoreErr != nil {
			return fmt.Errorf("%v (restore failed: %v)", err, restoreErr)
		}
		return err
	}
	if requireChanges {
		changed, cmpErr := tx.hasFileChanges()
		if cmpErr != nil {
			if restoreErr := tx.Rollback(); restoreErr != nil {
				return fmt.Errorf("verify patch changes: %v (restore failed: %v)", cmpErr, restoreErr)
			}
			return fmt.Errorf("verify patch changes: %w", cmpErr)
		}
		if !changed {
			if restoreErr := tx.Rollback(); restoreErr != nil {
				return fmt.Errorf("%w (restore failed: %v)", ErrNoWorktreeChanges, restoreErr)
			}
			return ErrNoWorktreeChanges
		}
	}
	return nil
}

// planWorktreePatchPathsWithIndex inspects raw diff metadata for diffSpec in
// srcDir and filters out gitlink (160000 submodule) entries whose target index
// already matches the source commit (or where both sides already removed the
// submodule). Git's `apply --3way` cannot 3-way merge gitlinks and fails with a
// false conflict when target and source already point to the same commit.
func planWorktreePatchPathsWithIndex(dstRoot, indexPath, srcDir, diffSpec string) (touched []string, gitlinks []gitlinkPatchOp, skippedSubmodules []string, err error) {
	rawDiff, err := runGitRaw(srcDir, "diff", "--raw", "--no-renames", "--no-abbrev", "-z", diffSpec)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(rawDiff) >= maxGitCommandOutputBytes {
		return nil, nil, nil, fmt.Errorf("tracked path list exceeds %d-byte budget", maxGitCommandOutputBytes)
	}
	if rawDiff == "" {
		return nil, nil, nil, nil
	}
	records := strings.Split(rawDiff, "\x00")
	for i := 0; i+1 < len(records); i += 2 {
		metaLine := strings.TrimPrefix(records[i], ":")
		relPath := records[i+1]
		if metaLine == "" || relPath == "" {
			continue
		}
		fields := strings.Fields(metaLine)
		if len(fields) < 5 {
			touched = append(touched, relPath)
			continue
		}
		oldMode, newMode, newSHA := fields[0], fields[1], fields[3]
		if (oldMode == "160000" || oldMode == "000000") && newMode == "160000" {
			matched, idxErr := targetIndexHasExactGitlink(dstRoot, indexPath, relPath, newSHA)
			if idxErr != nil {
				return nil, nil, nil, idxErr
			}
			if matched {
				skippedSubmodules = append(skippedSubmodules, relPath)
				continue
			}
			gitlinks = append(gitlinks, gitlinkPatchOp{relPath: relPath, oldMode: oldMode, newMode: newMode, newSHA: newSHA})
		} else if oldMode == "160000" && newMode == "000000" {
			stageEntry, idxErr := readGitIndexStageEntryWithIndex(dstRoot, indexPath, relPath)
			if idxErr != nil {
				return nil, nil, nil, idxErr
			}
			if stageEntry == "" {
				skippedSubmodules = append(skippedSubmodules, relPath)
				continue
			}
			gitlinks = append(gitlinks, gitlinkPatchOp{relPath: relPath, oldMode: oldMode, newMode: newMode, newSHA: newSHA})
		}
		touched = append(touched, relPath)
	}
	return touched, gitlinks, skippedSubmodules, nil
}

func targetIndexHasExactGitlink(repoRoot, indexPath, rel, wantSHA string) (bool, error) {
	out, err := readGitIndexStageEntryWithIndex(repoRoot, indexPath, rel)
	if err != nil {
		return false, err
	}
	return out == fmt.Sprintf("160000 %s 0\t%s\x00", wantSHA, rel), nil
}
