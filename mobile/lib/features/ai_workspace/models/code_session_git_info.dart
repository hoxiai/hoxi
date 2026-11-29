import 'ai_dev_session.dart';
import 'code_git_review.dart';
import 'code_sandbox_merge.dart';

/// Read-only Git branch and workspace status snapshot for an active coding session.
class CodeSessionGitInfo {
  final bool available;
  final String branch;
  final String headCommit;
  final String targetBranch;
  final String targetCommit;
  final bool isolated;
  final bool detached;
  final bool? dirty;
  final int changedFiles;
  final int additions;
  final int deletions;
  final int stagedCount;
  final int unstagedCount;
  final int untrackedCount;
  final int aheadCount;
  final int behindCount;
  final int savedCommits;
  final String reason;
  final List<CodeGitRepositoryStatus> repositories;

  const CodeSessionGitInfo({
    this.available = true,
    this.branch = '',
    this.headCommit = '',
    this.targetBranch = '',
    this.targetCommit = '',
    this.isolated = false,
    this.detached = false,
    this.dirty,
    this.changedFiles = 0,
    this.additions = 0,
    this.deletions = 0,
    this.stagedCount = 0,
    this.unstagedCount = 0,
    this.untrackedCount = 0,
    this.aheadCount = 0,
    this.behindCount = 0,
    this.savedCommits = 0,
    this.reason = '',
    this.repositories = const [],
  });

  bool get hasBranch => branch.trim().isNotEmpty;
  bool get hasChanges =>
      dirty == true ||
      changedFiles > 0 ||
      stagedCount > 0 ||
      unstagedCount > 0 ||
      untrackedCount > 0;
  bool get hasAheadOrBehind => aheadCount > 0 || behindCount > 0;
  bool get hasDiffStats => additions > 0 || deletions > 0;

  String get shortHeadCommit => formatShortGitCommit(headCommit);
  String get shortTargetCommit => formatShortGitCommit(targetCommit);

  static String formatShortGitCommit(String raw) {
    final trimmed = raw.trim();
    if (trimmed.length <= 7) return trimmed;
    return trimmed.substring(0, 7);
  }

  static bool isSessionIsolated(AiDevSession session) {
    if (session.isolationMode == 'worktree' ||
        session.isolationMode == 'multi_worktree') {
      return true;
    }
    final norm = session.workDir.replaceAll(r'\', '/');
    return norm.contains('/.hoxi/worktrees/') ||
        norm.contains('/.gopanel/worktrees/') ||
        norm.contains('/.worktree');
  }

  static String _normalizeBranch(Object? raw) {
    final value = (raw ?? '').toString().trim();
    if (value.isEmpty || value == 'HEAD') return '';
    return value;
  }

  static bool _isDetachedValue(Object? raw) =>
      (raw ?? '').toString().trim() == 'HEAD';

  factory CodeSessionGitInfo.fromHoxiWorktreeStatus(
    Map<String, dynamic> data, {
    String fallbackBranch = '',
    bool fallbackIsolated = false,
  }) {
    final mergeReview = data['mergeReview'] is Map
        ? (data['mergeReview'] as Map).cast<String, dynamic>()
        : null;
    final source = mergeReview?['source'] is Map
        ? (mergeReview!['source'] as Map).cast<String, dynamic>()
        : null;
    final target = mergeReview?['target'] is Map
        ? (mergeReview!['target'] as Map).cast<String, dynamic>()
        : null;

    final rawBranch =
        data['branch'] ??
        data['currentBranch'] ??
        data['worktreeBranch'] ??
        source?['branch'] ??
        fallbackBranch;
    final branch = _normalizeBranch(rawBranch);
    final detached =
        data['detached'] == true ||
        (branch.isEmpty && _isDetachedValue(rawBranch));

    final headCommit =
        (data['commit'] ?? data['headCommit'] ?? source?['commit'] ?? '')
            .toString()
            .trim();
    final targetBranch = _normalizeBranch(
      target?['branch'] ?? data['targetBranch'] ?? data['baseBranch'],
    );
    final targetCommit =
        (target?['commit'] ?? data['targetCommit'] ?? '').toString().trim();
    final isolated = data['isolated'] is bool
        ? data['isolated'] as bool
        : fallbackIsolated;
    final dirty = data['dirty'] is bool ? data['dirty'] as bool : null;
    final changedFiles = (data['changedFiles'] as num?)?.toInt() ?? 0;
    final additions = (data['additions'] as num?)?.toInt() ?? 0;
    final deletions = (data['deletions'] as num?)?.toInt() ?? 0;
    final ahead =
        ((data.containsKey('mergeReview')
                    ? (data['mergeAhead'] ?? data['aheadCount'])
                    : (data['aheadCount'] ?? data['mergeAhead'])) ??
                data['ahead'] ??
                0)
            as num;
    final behind = ((data['behindCount'] ?? data['behind'] ?? 0) as num);
    final reason = (data['reason'] ?? '').toString().trim();
    final explicitlyUnavailable =
        data['available'] == false ||
        data['isGit'] == false ||
        reason == 'not_git';
    final hasAnySignal =
        branch.isNotEmpty ||
        detached ||
        headCommit.isNotEmpty ||
        targetBranch.isNotEmpty ||
        data['isolated'] is bool ||
        dirty != null ||
        changedFiles > 0;

    return CodeSessionGitInfo(
      available: !explicitlyUnavailable && hasAnySignal,
      branch: branch,
      headCommit: headCommit,
      targetBranch: targetBranch,
      targetCommit: targetCommit,
      isolated: isolated,
      detached: detached,
      dirty: dirty,
      changedFiles: changedFiles,
      additions: additions,
      deletions: deletions,
      aheadCount: ahead.toInt(),
      behindCount: behind.toInt(),
      reason: reason,
    );
  }

  factory CodeSessionGitInfo.fromCodeGitStatus(
    CodeGitStatus status, {
    String fallbackBranch = '',
    bool fallbackIsolated = false,
  }) {
    final primary = status.repositories.firstOrNull;
    final rawBranch = primary != null && primary.branch.trim().isNotEmpty
        ? primary.branch.trim()
        : fallbackBranch.trim();
    final branch = _normalizeBranch(rawBranch);
    final detached =
        status.available &&
        branch.isEmpty &&
        (primary != null || _isDetachedValue(rawBranch));
    final savedCommits = status.repositories.fold<int>(
      0,
      (sum, repo) => sum + repo.savedCommits,
    );
    return CodeSessionGitInfo(
      available: status.available,
      branch: branch,
      headCommit: primary?.headCommit.trim() ?? '',
      isolated: primary?.isolated ?? fallbackIsolated,
      detached: detached,
      dirty: status.available ? status.hasChanges : null,
      changedFiles: status.files,
      additions: status.totalAdditions,
      deletions: status.totalDeletions,
      stagedCount: status.staged,
      unstagedCount: status.changed,
      untrackedCount: status.untracked,
      savedCommits: savedCommits,
      reason: status.reason,
      repositories: status.repositories,
    );
  }

  /// Combines session metadata, state diffs, sandbox merge status, and any
  /// live Git probe into the best available snapshot without inventing data.
  /// When [preferLiveInfo] is true (e.g. right after an explicit refresh),
  /// live fields take precedence over older [mergeStatus] and cached diffs,
  /// and an authoritative clean status (`dirty == false`) clears stale counts.
  factory CodeSessionGitInfo.fromSessionContext({
    required AiDevSession session,
    CodeSessionGitInfo? liveInfo,
    CodeSandboxMergeStatus? mergeStatus,
    List<String> changedFiles = const [],
    int diffAdditions = 0,
    int diffDeletions = 0,
    bool preferLiveInfo = false,
  }) {
    final fallbackIsolated = isSessionIsolated(session);
    final liveBranch = _normalizeBranch(liveInfo?.branch);
    final mergeBranch = _normalizeBranch(mergeStatus?.review?.source.branch);
    final sessionBranch = _normalizeBranch(session.worktreeBranch);
    final branch = liveBranch.isNotEmpty
        ? liveBranch
        : (mergeBranch.isNotEmpty ? mergeBranch : sessionBranch);
    final detached =
        branch.isEmpty &&
        (liveInfo?.detached == true ||
            _isDetachedValue(session.worktreeBranch));
    final isolated =
        liveInfo?.isolated ?? mergeStatus?.isolated ?? fallbackIsolated;

    final liveTargetBranch = _normalizeBranch(liveInfo?.targetBranch);
    final mergeTargetBranch = _normalizeBranch(mergeStatus?.review?.target.branch);
    final targetBranch = preferLiveInfo
        ? (liveTargetBranch.isNotEmpty ? liveTargetBranch : mergeTargetBranch)
        : (mergeTargetBranch.isNotEmpty ? mergeTargetBranch : liveTargetBranch);

    final liveTargetCommit = (liveInfo?.targetCommit ?? '').trim();
    final mergeTargetCommit = (mergeStatus?.review?.target.commit ?? '').trim();
    final targetCommit = preferLiveInfo
        ? (liveTargetCommit.isNotEmpty ? liveTargetCommit : mergeTargetCommit)
        : (mergeTargetCommit.isNotEmpty ? mergeTargetCommit : liveTargetCommit);

    final liveHeadCommit = (liveInfo?.headCommit ?? '').trim();
    final mergeHeadCommit = (mergeStatus?.review?.source.commit ?? '').trim();
    final headCommit = preferLiveInfo
        ? (liveHeadCommit.isNotEmpty ? liveHeadCommit : mergeHeadCommit)
        : (mergeHeadCommit.isNotEmpty ? mergeHeadCommit : liveHeadCommit);

    final liveClean =
        liveInfo != null &&
        liveInfo.available &&
        liveInfo.dirty == false &&
        (preferLiveInfo || mergeStatus == null);

    final int effectiveFiles;
    final int effectiveAdditions;
    final int effectiveDeletions;
    if (liveClean) {
      effectiveFiles = 0;
      effectiveAdditions = 0;
      effectiveDeletions = 0;
    } else if (preferLiveInfo && liveInfo != null && liveInfo.available) {
      effectiveFiles = liveInfo.changedFiles > 0
          ? liveInfo.changedFiles
          : (liveInfo.dirty == true ? changedFiles.length : 0);
      effectiveAdditions = liveInfo.additions > 0
          ? liveInfo.additions
          : (liveInfo.dirty == true ? diffAdditions : 0);
      effectiveDeletions = liveInfo.deletions > 0
          ? liveInfo.deletions
          : (liveInfo.dirty == true ? diffDeletions : 0);
    } else {
      effectiveFiles = liveInfo != null && liveInfo.changedFiles > 0
          ? liveInfo.changedFiles
          : (mergeStatus != null && mergeStatus.files > 0
                ? mergeStatus.files
                : changedFiles.length);
      effectiveAdditions = liveInfo != null && liveInfo.additions > 0
          ? liveInfo.additions
          : (mergeStatus != null && mergeStatus.additions > 0
                ? mergeStatus.additions
                : diffAdditions);
      effectiveDeletions = liveInfo != null && liveInfo.deletions > 0
          ? liveInfo.deletions
          : (mergeStatus != null && mergeStatus.deletions > 0
                ? mergeStatus.deletions
                : diffDeletions);
    }

    final effectiveDirty = preferLiveInfo
        ? (liveInfo?.dirty ??
              mergeStatus?.dirty ??
              (effectiveFiles > 0 ? true : null))
        : (mergeStatus?.dirty ??
              liveInfo?.dirty ??
              (effectiveFiles > 0 ? true : null));
    final effectiveAhead = preferLiveInfo && liveInfo != null && liveInfo.available
        ? liveInfo.aheadCount
        : (mergeStatus != null && mergeStatus.ahead > 0
              ? mergeStatus.ahead
              : (liveInfo?.aheadCount ?? 0));
    final available =
        (liveInfo?.available ?? false) ||
        mergeStatus != null ||
        branch.isNotEmpty ||
        detached ||
        isolated;

    return CodeSessionGitInfo(
      available: available,
      branch: branch,
      headCommit: headCommit,
      targetBranch: targetBranch,
      targetCommit: targetCommit,
      isolated: isolated,
      detached: detached,
      dirty: effectiveDirty,
      changedFiles: effectiveFiles,
      additions: effectiveAdditions,
      deletions: effectiveDeletions,
      stagedCount: liveClean ? 0 : (liveInfo?.stagedCount ?? 0),
      unstagedCount: liveClean ? 0 : (liveInfo?.unstagedCount ?? 0),
      untrackedCount: liveClean ? 0 : (liveInfo?.untrackedCount ?? 0),
      aheadCount: effectiveAhead,
      behindCount: liveInfo?.behindCount ?? 0,
      savedCommits: liveInfo?.savedCommits ?? 0,
      reason: liveInfo?.reason ?? '',
      repositories: liveInfo?.repositories ?? const [],
    );
  }
}
