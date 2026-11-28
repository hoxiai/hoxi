package worktree

import (
	"errors"
	"strconv"
	"strings"
)

var errMergeReviewChanged = errors.New("sandbox or target branch changed; review the merge again")

type mergeHead struct {
	Branch string `json:"branch"`
	Commit string `json:"commit"`
}

type mergeReview struct {
	Source mergeHead `json:"source"`
	Target mergeHead `json:"target"`
}

func readMergeHead(dir string) mergeHead {
	ref, err := runGit(dir, "symbolic-ref", "--quiet", "HEAD")
	if err != nil || !strings.HasPrefix(ref, "refs/heads/") {
		return mergeHead{}
	}
	commit, err := runGit(dir, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return mergeHead{}
	}
	return mergeHead{Branch: strings.TrimPrefix(ref, "refs/heads/"), Commit: commit}
}

func (m *worktreeManager) describeMerge(st worktreeStatus) (*mergeReview, int) {
	if !st.Isolated {
		return nil, 0
	}
	source, target := readMergeHead(st.Directory), readMergeHead(m.rootDir)
	if source.Commit == "" || target.Commit == "" || source.Branch == target.Branch {
		return nil, 0
	}
	count, err := runGit(st.Directory, "rev-list", "--count", target.Commit+".."+source.Commit)
	if err != nil {
		return nil, 0
	}
	ahead, err := strconv.Atoi(count)
	if err != nil {
		return nil, 0
	}
	return &mergeReview{Source: source, Target: target}, ahead
}

func (review mergeReview) valid() bool {
	return review.Source.Branch != "" && review.Target.Branch != "" &&
		review.Source.Branch != review.Target.Branch && review.Source.Commit != "" && review.Target.Commit != ""
}

func (review mergeReview) matches(root, sandbox string) bool {
	return review.valid() && readMergeHead(root) == review.Target && readMergeHead(sandbox) == review.Source
}

// Snapshot creation can run Git hooks. Recheck the target afterwards and use
// the resolved source commit rather than resolving the branch again in merge.
func (review mergeReview) sourceForMerge(root, sandbox string) (string, error) {
	source := readMergeHead(sandbox)
	if source.Commit == "" || source.Branch != review.Source.Branch || readMergeHead(root) != review.Target {
		return "", errMergeReviewChanged
	}
	return source.Commit, nil
}
