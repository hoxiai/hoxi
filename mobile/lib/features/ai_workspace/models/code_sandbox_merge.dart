/// Real worktree state from the desktop, including commits not in the target.
typedef CodeSandboxMergeStatus = ({
  SandboxMergeReview? review,
  bool reviewSupported,
  bool isolated,
  bool dirty,
  int files,
  int additions,
  int deletions,
  int ahead,
});

typedef SandboxMergeHead = ({String branch, String commit});
typedef SandboxMergeReview = ({
  SandboxMergeHead source,
  SandboxMergeHead target,
});

extension CodeSandboxMergeReadiness on CodeSandboxMergeStatus {
  bool get hasUnmergedWork => isolated && (dirty || files > 0 || ahead > 0);
  bool get canMerge => review != null && hasUnmergedWork;
}
