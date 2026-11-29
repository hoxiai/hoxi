import 'dart:async';

import 'package:flutter/material.dart';

import '../../../../core/l10n/l10n.dart';
import '../../../../core/theme/app_theme.dart';
import '../../../../shared/widgets/chat_keyboard_dismiss.dart';
import '../../models/ai_dev_session.dart';
import '../../models/code_sandbox_merge.dart';
import '../../models/code_session_git_info.dart';
import '../../models/session_context_label.dart';
import '../controllers/ai_workspace_controller.dart';
import 'ai_chat_git_branch_sheet.dart';

/// Builds the inline header subtitle widget with a bounded clickable Git branch
/// chip placed right after the project name, or `null` when no Git branch info
/// should be displayed (e.g. Work App mode or non-Git directory).
Widget? buildAiChatHeaderSubtitleWidget(
  BuildContext context, {
  required AiDevSession? session,
  required bool isWorkAppMode,
  required String projectName,
  required String nodeName,
  required AiWorkspaceState workspaceState,
  required CodeSandboxMergeStatus? mergeStatus,
  required VoidCallback onOpenGitReview,
}) {
  if (session == null || isWorkAppMode) return null;
  final gitInfo = CodeSessionGitInfo.fromSessionContext(
    session: session,
    liveInfo: workspaceState.sessionGitInfo,
    mergeStatus: mergeStatus,
    changedFiles: workspaceState.changedFiles,
    diffAdditions: workspaceState.diffAdditions,
    diffDeletions: workspaceState.diffDeletions,
  );
  if (!gitInfo.hasBranch && !gitInfo.detached && !gitInfo.isolated) {
    return null;
  }
  return AiChatHeaderContextSubtitle(
    projectName: projectName,
    nodeName: nodeName,
    gitInfo: gitInfo,
    onTapBranch: () {
      dismissChatKeyboard(context);
      unawaited(
        AiChatGitBranchSheet.show(
          context,
          session: session,
          projectName: projectName,
          initialInfo: gitInfo,
          mergeStatus: mergeStatus,
          onOpenGitReview: onOpenGitReview,
        ),
      );
    },
  );
}

/// Header subtitle row: `项目名 [⎇ branch] · 节点名`.
/// Keeps zero extra vertical height while capping the inline branch pill width.
class AiChatHeaderContextSubtitle extends StatelessWidget {
  const AiChatHeaderContextSubtitle({
    super.key,
    required this.projectName,
    required this.nodeName,
    required this.gitInfo,
    this.onTapBranch,
    this.branchMaxWidth = 92,
  });

  final String projectName;
  final String nodeName;
  final CodeSessionGitInfo? gitInfo;
  final VoidCallback? onTapBranch;
  final double branchMaxWidth;

  @override
  Widget build(BuildContext context) {
    final p = projectName.trim();
    final n = nodeName.trim();
    final info = gitInfo;
    final showBranch =
        info != null && (info.hasBranch || info.detached || info.isolated);
    final subStyle = TextStyle(
      color: AppTheme.textSecondary,
      fontSize: 11.5,
      fontWeight: FontWeight.w500,
      height: 1.2,
    );

    if (!showBranch) {
      final subtitle = composeTaskContextSubtitle(projectName: p, nodeName: n);
      if (subtitle.isEmpty) return const SizedBox.shrink();
      return Text(
        subtitle,
        key: const ValueKey('ai_chat_context_subtitle'),
        maxLines: 1,
        overflow: TextOverflow.ellipsis,
        style: subStyle,
      );
    }

    final showNode = n.isNotEmpty && n != p;
    final branchLabel = info.hasBranch
        ? info.branch
        : info.detached
        ? (info.shortHeadCommit.isNotEmpty
              ? info.shortHeadCommit
              : context.l10n.gitReviewDetached)
        : 'Worktree';

    return Row(
      key: const ValueKey('ai_chat_context_subtitle'),
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.center,
      children: [
        if (p.isNotEmpty) ...[
          Flexible(
            flex: 2,
            fit: FlexFit.loose,
            child: Text(
              p,
              key: const ValueKey('ai_chat_context_project'),
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: subStyle,
            ),
          ),
          const SizedBox(width: 5),
        ],
        Flexible(
          flex: 3,
          fit: FlexFit.loose,
          child: ConstrainedBox(
            constraints: BoxConstraints(maxWidth: branchMaxWidth),
            child: AiChatHeaderBranchChip(
              branchLabel: branchLabel,
              isolated: info.isolated,
              hasChanges: info.hasChanges,
              onTap: onTapBranch,
            ),
          ),
        ),
        if (showNode) ...[
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: 4),
            child: Text('·', style: subStyle),
          ),
          Flexible(
            flex: 2,
            fit: FlexFit.loose,
            child: Text(
              n,
              key: const ValueKey('ai_chat_context_node'),
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: subStyle,
            ),
          ),
        ],
      ],
    );
  }
}

/// Compact clickable Git branch chip placed inline after the project name.
class AiChatHeaderBranchChip extends StatelessWidget {
  const AiChatHeaderBranchChip({
    super.key,
    required this.branchLabel,
    this.isolated = false,
    this.hasChanges = false,
    this.onTap,
  });

  final String branchLabel;
  final bool isolated;
  final bool hasChanges;
  final VoidCallback? onTap;

  @override
  Widget build(BuildContext context) {
    final bgColor = isolated
        ? (AppTheme.isDark
              ? AppTheme.primaryBlue.withValues(alpha: 0.18)
              : AppTheme.primaryBlueLight)
        : AppTheme.surfaceMuted;
    final borderColor = isolated
        ? AppTheme.primaryBlue.withValues(alpha: 0.28)
        : AppTheme.border;
    final fgColor = isolated
        ? AppTheme.primaryBlueText
        : AppTheme.textSecondary;

    return Tooltip(
      message: context.l10n.codeWsGitBranchTooltip,
      child: Material(
        color: bgColor,
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(5),
          side: BorderSide(color: borderColor, width: 0.8),
        ),
        clipBehavior: Clip.antiAlias,
        child: InkWell(
          key: const ValueKey('ai_chat_branch_chip'),
          onTap: onTap,
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 5, vertical: 1.5),
            child: Row(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.center,
              children: [
                Icon(Icons.fork_right_rounded, size: 11.5, color: fgColor),
                const SizedBox(width: 2),
                Flexible(
                  child: Text(
                    branchLabel,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(
                      color: fgColor,
                      fontSize: 10.5,
                      fontWeight: FontWeight.w600,
                      height: 1.2,
                    ),
                  ),
                ),
                if (hasChanges) ...[
                  const SizedBox(width: 3),
                  Container(
                    key: const ValueKey('ai_chat_branch_dirty_dot'),
                    width: 4.5,
                    height: 4.5,
                    decoration: const BoxDecoration(
                      color: AppTheme.warning,
                      shape: BoxShape.circle,
                    ),
                  ),
                ],
              ],
            ),
          ),
        ),
      ),
    );
  }
}
