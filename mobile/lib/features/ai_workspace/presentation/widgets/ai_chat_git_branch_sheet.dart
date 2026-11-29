import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../../core/l10n/l10n.dart';
import '../../../../core/storage/node_request_guard.dart';
import '../../../../core/theme/app_theme.dart';
import '../../models/ai_dev_session.dart';
import '../../models/code_sandbox_merge.dart';
import '../../models/code_session_git_info.dart';
import '../controllers/ai_workspace_controller.dart';
import 'ai_chat_state_widgets.dart';

/// Bottom sheet showing full Git branch, workspace isolation, and diff summary.
class AiChatGitBranchSheet extends ConsumerStatefulWidget {
  const AiChatGitBranchSheet({
    super.key,
    required this.session,
    required this.projectName,
    required this.initialInfo,
    this.mergeStatus,
    this.onOpenGitReview,
  });

  final AiDevSession session;
  final String projectName;
  final CodeSessionGitInfo initialInfo;
  final CodeSandboxMergeStatus? mergeStatus;
  final VoidCallback? onOpenGitReview;

  static Future<void> show(
    BuildContext context, {
    required AiDevSession session,
    required String projectName,
    required CodeSessionGitInfo initialInfo,
    CodeSandboxMergeStatus? mergeStatus,
    VoidCallback? onOpenGitReview,
  }) {
    return showModalBottomSheet<void>(
      context: context,
      isScrollControlled: true,
      showDragHandle: true,
      backgroundColor: AppTheme.surface,
      builder: (_) => AiChatGitBranchSheet(
        session: session,
        projectName: projectName,
        initialInfo: initialInfo,
        mergeStatus: mergeStatus,
        onOpenGitReview: onOpenGitReview,
      ),
    );
  }

  @override
  ConsumerState<AiChatGitBranchSheet> createState() =>
      _AiChatGitBranchSheetState();
}

class _AiChatGitBranchSheetState extends ConsumerState<AiChatGitBranchSheet> {
  late CodeSessionGitInfo _info;
  bool _refreshing = false;
  String? _refreshError;

  @override
  void initState() {
    super.initState();
    _info = widget.initialInfo;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) unawaited(_refresh(silent: true));
    });
  }

  Future<void> _refresh({bool silent = false}) async {
    if (_refreshing) return;
    final repo = ref.read(aiWorkspaceRepositoryProvider);
    final guard = NodeRequestGuard(repo);
    setState(() {
      _refreshing = true;
      if (!silent) _refreshError = null;
    });
    try {
      final fetched = await guard.repository.getSessionGitInfo(
        widget.session.id,
      );
      if (!mounted ||
          !guard.isCurrent(ref.read(aiWorkspaceRepositoryProvider))) {
        return;
      }
      if (fetched != null) {
        final wsState = ref.read(aiWorkspaceControllerProvider);
        final merged = CodeSessionGitInfo.fromSessionContext(
          session: widget.session,
          liveInfo: fetched,
          mergeStatus: widget.mergeStatus,
          changedFiles: wsState.changedFiles,
          diffAdditions: wsState.diffAdditions,
          diffDeletions: wsState.diffDeletions,
          preferLiveInfo: true,
        );
        setState(() {
          _info = merged;
          _refreshError = null;
        });
        ref
            .read(aiWorkspaceControllerProvider.notifier)
            .updateCurrentSessionGitInfo(widget.session.id, merged);
      }
    } catch (_) {
      if (!mounted || silent) return;
      setState(() => _refreshError = context.l10n.gitReviewLoadFailed);
    } finally {
      if (mounted) setState(() => _refreshing = false);
    }
  }

  Future<void> _copyText(String value, String toast) async {
    final trimmed = value.trim();
    if (trimmed.isEmpty) return;
    await Clipboard.setData(ClipboardData(text: trimmed));
    if (!mounted) return;
    ScaffoldMessenger.of(context).showSnackBar(
      SnackBar(content: Text(toast), duration: const Duration(seconds: 2)),
    );
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final info = _info;
    final branchTitle = info.hasBranch
        ? info.branch
        : info.detached
        ? l10n.gitReviewDetached
        : l10n.codeWsGitStatusUnavailable;
    final workDir = widget.session.workDir.trim();
    final sourceDir = widget.session.sourceWorkDir.trim();
    final showSourceDir = sourceDir.isNotEmpty && sourceDir != workDir;
    final statusBadge = _statusPresentation(context, info);

    return SafeArea(
      top: false,
      child: SingleChildScrollView(
        padding: const EdgeInsets.fromLTRB(20, 0, 20, 20),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Row(
              children: [
                Icon(
                  Icons.fork_right_rounded,
                  size: 20,
                  color: AppTheme.primaryBlue,
                ),
                const SizedBox(width: 8),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        l10n.codeWsGitBranchSheetTitle,
                        style: TextStyle(
                          color: AppTheme.textPrimary,
                          fontSize: 16,
                          fontWeight: FontWeight.w700,
                        ),
                      ),
                      if (widget.projectName.trim().isNotEmpty)
                        Text(
                          widget.projectName.trim(),
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: TextStyle(
                            color: AppTheme.textSecondary,
                            fontSize: 12,
                          ),
                        ),
                    ],
                  ),
                ),
                IconButton(
                  key: const ValueKey('ai_chat_git_sheet_refresh_btn'),
                  tooltip: l10n.codeWsGitRefreshStatus,
                  onPressed: _refreshing ? null : () => _refresh(silent: false),
                  icon: _refreshing
                      ? const SizedBox.square(
                          dimension: 16,
                          child: CircularProgressIndicator(strokeWidth: 2),
                        )
                      : const Icon(Icons.refresh_rounded, size: 20),
                ),
              ],
            ),
            if (_refreshError != null) ...[
              const SizedBox(height: 6),
              Text(
                _refreshError!,
                style: const TextStyle(color: AppTheme.error, fontSize: 12),
              ),
            ],
            const SizedBox(height: 12),
            Container(
              width: double.infinity,
              padding: const EdgeInsets.all(14),
              decoration: BoxDecoration(
                color: AppTheme.surfaceMuted,
                borderRadius: BorderRadius.circular(14),
                border: Border.all(color: AppTheme.border),
              ),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Row(
                    children: [
                      Text(
                        l10n.codeWsGitBranchLabel,
                        style: TextStyle(
                          color: AppTheme.textSecondary,
                          fontSize: 12,
                          fontWeight: FontWeight.w500,
                        ),
                      ),
                      const Spacer(),
                      _GitTagPill(
                        label: info.isolated
                            ? l10n.codeWsGitModeWorktree
                            : l10n.codeWsGitModeLocal,
                        color: info.isolated
                            ? AppTheme.primaryBlue
                            : AppTheme.textSecondary,
                      ),
                    ],
                  ),
                  const SizedBox(height: 6),
                  Row(
                    crossAxisAlignment: CrossAxisAlignment.center,
                    children: [
                      Expanded(
                        child: Text(
                          branchTitle,
                          key: const ValueKey('ai_chat_git_sheet_branch_name'),
                          style: TextStyle(
                            color: AppTheme.textPrimary,
                            fontSize: 15,
                            fontWeight: FontWeight.w700,
                            fontFamily: 'monospace',
                          ),
                        ),
                      ),
                      if (info.hasBranch)
                        IconButton(
                          key: const ValueKey('ai_chat_git_sheet_copy_branch'),
                          visualDensity: VisualDensity.compact,
                          tooltip: l10n.codeWsGitBranchCopy,
                          onPressed: () =>
                              _copyText(info.branch, l10n.codeWsGitBranchCopied),
                          icon: Icon(
                            Icons.copy_rounded,
                            size: 16,
                            color: AppTheme.textSecondary,
                          ),
                        ),
                    ],
                  ),
                  if (info.shortHeadCommit.isNotEmpty ||
                      info.targetBranch.isNotEmpty ||
                      info.hasAheadOrBehind ||
                      info.savedCommits > 0) ...[
                    const SizedBox(height: 10),
                    Wrap(
                      spacing: 8,
                      runSpacing: 6,
                      children: [
                        if (info.shortHeadCommit.isNotEmpty)
                          _GitTagPill(
                            label:
                                '${l10n.codeWsGitHeadCommit} ${info.shortHeadCommit}',
                            color: AppTheme.textSecondary,
                          ),
                        if (info.targetBranch.isNotEmpty)
                          _GitTagPill(
                            label:
                                '${l10n.codeWsGitTargetBranch}: ${info.targetBranch}',
                            color: AppTheme.primaryBlue,
                          ),
                        if (info.aheadCount > 0)
                          _GitTagPill(
                            label: l10n.codeWsGitCommitsAhead(info.aheadCount),
                            color: AppTheme.success,
                          ),
                        if (info.behindCount > 0)
                          _GitTagPill(
                            label: l10n.codeWsGitCommitsBehind(info.behindCount),
                            color: AppTheme.warning,
                          ),
                        if (info.savedCommits > 0)
                          _GitTagPill(
                            label: l10n.gitReviewSavedCommits(
                              info.savedCommits,
                            ),
                            color: AppTheme.success,
                          ),
                      ],
                    ),
                  ],
                ],
              ),
            ),
            const SizedBox(height: 12),
            Container(
              width: double.infinity,
              padding: const EdgeInsets.all(14),
              decoration: BoxDecoration(
                color: AppTheme.surfaceMuted.withValues(alpha: 0.6),
                borderRadius: BorderRadius.circular(14),
                border: Border.all(color: AppTheme.border),
              ),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Row(
                    children: [
                      Text(
                        l10n.codeWsGitStatusLabel,
                        style: TextStyle(
                          color: AppTheme.textSecondary,
                          fontSize: 12,
                          fontWeight: FontWeight.w500,
                        ),
                      ),
                      const Spacer(),
                      _GitTagPill(label: statusBadge.$2, color: statusBadge.$1),
                    ],
                  ),
                  if (info.changedFiles > 0 ||
                      info.hasDiffStats ||
                      info.stagedCount > 0 ||
                      info.unstagedCount > 0 ||
                      info.untrackedCount > 0) ...[
                    const SizedBox(height: 10),
                    Wrap(
                      spacing: 8,
                      runSpacing: 6,
                      crossAxisAlignment: WrapCrossAlignment.center,
                      children: [
                        if (info.changedFiles > 0)
                          Text(
                            l10n.gitReviewSummary(info.changedFiles),
                            style: TextStyle(
                              color: AppTheme.textPrimary,
                              fontSize: 13,
                              fontWeight: FontWeight.w700,
                            ),
                          ),
                        if (info.hasDiffStats)
                          AiDiffStatBadges(
                            additions: info.additions,
                            deletions: info.deletions,
                            fontSize: 12,
                          ),
                        if (info.stagedCount > 0)
                          _GitTagPill(
                            label: '${l10n.gitReviewStaged} ${info.stagedCount}',
                            color: AppTheme.primaryBlue,
                          ),
                        if (info.unstagedCount > 0)
                          _GitTagPill(
                            label:
                                '${l10n.gitReviewChanged} ${info.unstagedCount}',
                            color: AppTheme.warning,
                          ),
                        if (info.untrackedCount > 0)
                          _GitTagPill(
                            label:
                                '${l10n.gitReviewUntracked} ${info.untrackedCount}',
                            color: Colors.purple,
                          ),
                      ],
                    ),
                  ],
                ],
              ),
            ),
            if (info.repositories.length > 1) ...[
              const SizedBox(height: 12),
              Text(
                l10n.codeWsGitRepositories,
                style: TextStyle(
                  color: AppTheme.textSecondary,
                  fontSize: 12,
                  fontWeight: FontWeight.w600,
                ),
              ),
              const SizedBox(height: 6),
              for (final repo in info.repositories)
                Padding(
                  padding: const EdgeInsets.only(bottom: 6),
                  child: Row(
                    children: [
                      Expanded(
                        child: Text(
                          repo.name,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: TextStyle(
                            color: AppTheme.textPrimary,
                            fontSize: 12.5,
                            fontWeight: FontWeight.w600,
                          ),
                        ),
                      ),
                      const SizedBox(width: 8),
                      Text(
                        repo.branch.isEmpty
                            ? l10n.gitReviewDetached
                            : repo.branch,
                        style: TextStyle(
                          color: AppTheme.textSecondary,
                          fontSize: 12,
                          fontFamily: 'monospace',
                        ),
                      ),
                    ],
                  ),
                ),
            ],
            if (workDir.isNotEmpty || showSourceDir) ...[
              const SizedBox(height: 12),
              if (workDir.isNotEmpty)
                _GitPathRow(
                  label: l10n.codeWsGitWorkDir,
                  path: workDir,
                  onCopy: () => _copyText(workDir, l10n.codeWsGitPathCopied),
                ),
              if (showSourceDir) ...[
                const SizedBox(height: 6),
                _GitPathRow(
                  label: l10n.codeWsGitSourceDir,
                  path: sourceDir,
                  onCopy: () => _copyText(sourceDir, l10n.codeWsGitPathCopied),
                ),
              ],
            ],
            if (widget.onOpenGitReview != null) ...[
              const SizedBox(height: 16),
              SizedBox(
                width: double.infinity,
                child: FilledButton.icon(
                  key: const ValueKey('ai_chat_git_sheet_open_review_btn'),
                  onPressed: () {
                    Navigator.of(context).pop();
                    widget.onOpenGitReview!();
                  },
                  icon: const Icon(Icons.source_outlined, size: 18),
                  label: Text(l10n.codeWsGitOpenReview),
                ),
              ),
            ],
          ],
        ),
      ),
    );
  }

  (Color, String) _statusPresentation(
    BuildContext context,
    CodeSessionGitInfo info,
  ) {
    final l10n = context.l10n;
    if (info.hasChanges) {
      return (AppTheme.warning, l10n.codeWsGitStatusDirty);
    }
    if (info.dirty == false) {
      return (AppTheme.success, l10n.codeWsGitStatusClean);
    }
    return (AppTheme.textSecondary, l10n.codeWsGitStatusUnavailable);
  }
}

class _GitTagPill extends StatelessWidget {
  const _GitTagPill({required this.label, required this.color});

  final String label;
  final Color color;

  @override
  Widget build(BuildContext context) {
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 3),
      decoration: BoxDecoration(
        color: color.withValues(alpha: 0.12),
        borderRadius: BorderRadius.circular(999),
      ),
      child: Text(
        label,
        style: TextStyle(
          color: color,
          fontSize: 11,
          fontWeight: FontWeight.w600,
        ),
      ),
    );
  }
}

class _GitPathRow extends StatelessWidget {
  const _GitPathRow({
    required this.label,
    required this.path,
    required this.onCopy,
  });

  final String label;
  final String path;
  final VoidCallback onCopy;

  @override
  Widget build(BuildContext context) {
    return Row(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        SizedBox(
          width: 72,
          child: Text(
            label,
            style: TextStyle(color: AppTheme.textSecondary, fontSize: 12),
          ),
        ),
        const SizedBox(width: 8),
        Expanded(
          child: Text(
            path,
            maxLines: 2,
            overflow: TextOverflow.ellipsis,
            style: TextStyle(
              color: AppTheme.textPrimary,
              fontSize: 12,
              fontFamily: 'monospace',
              height: 1.35,
            ),
          ),
        ),
        InkWell(
          borderRadius: BorderRadius.circular(6),
          onTap: onCopy,
          child: Padding(
            padding: const EdgeInsets.all(4),
            child: Icon(
              Icons.copy_rounded,
              size: 14,
              color: AppTheme.textSecondary,
            ),
          ),
        ),
      ],
    );
  }
}
