import 'package:flutter/material.dart';

import '../../../../core/l10n/l10n.dart';
import '../../../../core/theme/app_theme.dart';
import '../../../../shared/widgets/chat_keyboard_dismiss.dart';
import '../../models/ai_session_state_info.dart';
import '../../models/code_git_review.dart';
import '../controllers/ai_workspace_state.dart';
import 'ai_chat_state_widgets.dart';
import 'ai_context_watermark_pill.dart';

/// Compact status metadata rendered inside the top edge of
/// [CodeInstructionComposer], unifying active-turn code diffs, todo progress,
/// and context token / cache metrics into a single low-profile strip.
class AiComposerStatusData {
  const AiComposerStatusData({
    this.changedFiles = const [],
    this.changedFileStats = const [],
    this.diffAdditions = 0,
    this.diffDeletions = 0,
    this.todos = const [],
    this.onOpenGitReview,
    this.onOpenFileDiff,
    this.contextInputTokens = 0,
    this.contextCachedTokens = 0,
    this.contextOutputTokens = 0,
    this.contextTotalTokens = 0,
  });

  static AiComposerStatusData? fromWorkspace(
    AiWorkspaceState state, {
    required bool isHoxi,
    VoidCallback? onOpenGitReview,
    ValueChanged<String>? onOpenFileDiff,
  }) {
    final hasSession = state.currentSession != null;
    final showDiff =
        hasSession &&
        state.isAiThinking &&
        (state.activeTurnChangedFiles.isNotEmpty ||
            state.activeTurnTodos.isNotEmpty);
    final showTokens = isHoxi && hasSession && state.contextTotalTokens > 0;
    if (!showDiff && !showTokens) return null;
    return AiComposerStatusData(
      changedFiles: showDiff ? state.activeTurnChangedFiles : const [],
      changedFileStats: showDiff ? state.activeTurnChangedFileStats : const [],
      diffAdditions: showDiff ? state.activeTurnDiffAdditions : 0,
      diffDeletions: showDiff ? state.activeTurnDiffDeletions : 0,
      todos: showDiff ? state.activeTurnTodos : const [],
      onOpenGitReview: showDiff ? onOpenGitReview : null,
      onOpenFileDiff: showDiff ? onOpenFileDiff : null,
      contextInputTokens: showTokens ? state.contextInputTokens : 0,
      contextCachedTokens: showTokens ? state.contextCachedTokens : 0,
      contextOutputTokens: showTokens ? state.contextOutputTokens : 0,
      contextTotalTokens: showTokens ? state.contextTotalTokens : 0,
    );
  }

  final List<String> changedFiles;
  final List<CodeGitFile> changedFileStats;
  final int diffAdditions;
  final int diffDeletions;
  final List<CodeTodoItem> todos;
  final VoidCallback? onOpenGitReview;
  final ValueChanged<String>? onOpenFileDiff;
  final int contextInputTokens;
  final int contextCachedTokens;
  final int contextOutputTokens;
  final int contextTotalTokens;

  bool get hasFiles => changedFiles.isNotEmpty;
  bool get hasTodos => todos.isNotEmpty;
  bool get hasShelfItems => hasFiles || hasTodos;
  bool get hasTokens => contextTotalTokens > 0;
}

/// Unified compact top eyebrow embedded inside [CodeInstructionComposer].
///
/// Combines code-change count (`3 +12 -4`), todo progress (`2/4`), context
/// token/cache indicator (`16.2k · 31%`), and keyboard dismiss action onto a
/// single ~22px row, expanding the file or todo drawer upward only on tap.
class AiComposerStatusBar extends StatefulWidget {
  const AiComposerStatusBar({
    super.key,
    required this.data,
    required this.isKeyboardVisible,
    required this.showTokensInBar,
  });

  final AiComposerStatusData data;
  final bool isKeyboardVisible;
  final bool showTokensInBar;

  @override
  State<AiComposerStatusBar> createState() => _AiComposerStatusBarState();
}

class _AiComposerStatusBarState extends State<AiComposerStatusBar> {
  String? _expandedSection; // 'files' | 'todos'

  @override
  void didUpdateWidget(covariant AiComposerStatusBar oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (_expandedSection == 'files' && !widget.data.hasFiles) {
      _expandedSection = null;
    } else if (_expandedSection == 'todos' && !widget.data.hasTodos) {
      _expandedSection = null;
    }
  }

  void _toggleSection(String section) {
    setState(() {
      _expandedSection = _expandedSection == section ? null : section;
    });
  }

  Widget _buildTokenPill() {
    return AiContextWatermarkPill(
      inputTokens: widget.data.contextInputTokens,
      cachedTokens: widget.data.contextCachedTokens,
      outputTokens: widget.data.contextOutputTokens,
      totalTokens: widget.data.contextTotalTokens,
    );
  }

  Widget _buildFilesDrawer(BuildContext context) {
    final data = widget.data;
    final statsByPath = <String, CodeGitFile>{
      for (final item in data.changedFileStats) item.path: item,
    };
    return Column(
      mainAxisSize: MainAxisSize.min,
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(2, 0, 2, 4),
          child: Row(
            children: [
              Text(
                context.l10n.gitReviewSummary(data.changedFiles.length),
                style: TextStyle(
                  color: AppTheme.textSecondary,
                  fontSize: 11,
                  fontWeight: FontWeight.w600,
                ),
              ),
              if (data.diffAdditions > 0 || data.diffDeletions > 0) ...[
                const SizedBox(width: 6),
                AiDiffStatBadges(
                  additions: data.diffAdditions,
                  deletions: data.diffDeletions,
                  fontSize: 10.5,
                ),
              ],
              const Spacer(),
              if (data.onOpenGitReview != null)
                InkWell(
                  key: const ValueKey('ai_composer_open_git_review'),
                  borderRadius: BorderRadius.circular(99),
                  onTap: data.onOpenGitReview,
                  child: Padding(
                    padding: const EdgeInsets.symmetric(
                      horizontal: 4,
                      vertical: 1,
                    ),
                    child: Row(
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        Text(
                          context.l10n.codeWsChatGitReview,
                          style: TextStyle(
                            color: AppTheme.primaryBlueText,
                            fontSize: 11,
                            fontWeight: FontWeight.w600,
                          ),
                        ),
                        Icon(
                          Icons.chevron_right_rounded,
                          size: 13.5,
                          color: AppTheme.primaryBlueText,
                        ),
                      ],
                    ),
                  ),
                ),
            ],
          ),
        ),
        ConstrainedBox(
          constraints: const BoxConstraints(maxHeight: 148),
          child: ListView.builder(
            shrinkWrap: true,
            padding: const EdgeInsets.only(bottom: 4),
            itemCount: data.changedFiles.length,
            itemBuilder: (context, idx) {
              final path = data.changedFiles[idx];
              final stat = statsByPath[path];
              final normalized = path.replaceAll(r'\', '/');
              final slashIdx = normalized.lastIndexOf('/');
              final name = slashIdx >= 0
                  ? normalized.substring(slashIdx + 1)
                  : normalized;
              return Tooltip(
                message: path,
                child: InkWell(
                  borderRadius: BorderRadius.circular(6),
                  onTap: data.onOpenFileDiff != null
                      ? () => data.onOpenFileDiff!(path)
                      : data.onOpenGitReview,
                  child: Padding(
                    padding: const EdgeInsets.symmetric(
                      horizontal: 2,
                      vertical: 3.5,
                    ),
                    child: Row(
                      children: [
                        Icon(
                          Icons.insert_drive_file_outlined,
                          size: 12.5,
                          color: AppTheme.textSecondary,
                        ),
                        const SizedBox(width: 5),
                        Expanded(
                          child: Text(
                            name,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: TextStyle(
                              color: AppTheme.textPrimary,
                              fontSize: 11,
                              fontWeight: FontWeight.w600,
                              fontFamily: 'monospace',
                            ),
                          ),
                        ),
                        if (stat != null) ...[
                          const SizedBox(width: 6),
                          AiDiffStatBadges(
                            additions: stat.additions,
                            deletions: stat.deletions,
                            fontSize: 10.5,
                          ),
                        ],
                        const SizedBox(width: 2),
                        Icon(
                          Icons.chevron_right_rounded,
                          size: 14,
                          color: AppTheme.textSecondary,
                        ),
                      ],
                    ),
                  ),
                ),
              );
            },
          ),
        ),
      ],
    );
  }

  Widget _buildTodosDrawer() {
    final todos = widget.data.todos;
    return ConstrainedBox(
      constraints: const BoxConstraints(maxHeight: 148),
      child: ListView.builder(
        shrinkWrap: true,
        padding: const EdgeInsets.only(bottom: 4),
        itemCount: todos.length,
        itemBuilder: (context, idx) {
          final todo = todos[idx];
          final iconColor = todo.isCompleted
              ? const Color(0xFF10B981)
              : todo.isInProgress
              ? AppTheme.primaryBlue
              : AppTheme.textSecondary;
          final iconData = todo.isCompleted
              ? Icons.check_circle_outline_rounded
              : todo.isInProgress
              ? Icons.autorenew_rounded
              : todo.isCancelled
              ? Icons.remove_circle_outline_rounded
              : Icons.radio_button_unchecked_rounded;
          return Padding(
            padding: const EdgeInsets.symmetric(horizontal: 2, vertical: 3.5),
            child: Row(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Padding(
                  padding: const EdgeInsets.only(top: 1.5),
                  child: Icon(iconData, size: 13, color: iconColor),
                ),
                const SizedBox(width: 6),
                Expanded(
                  child: Text(
                    todo.content,
                    style: TextStyle(
                      color: (todo.isCompleted || todo.isCancelled)
                          ? AppTheme.textSecondary
                          : AppTheme.textPrimary,
                      fontSize: 11.5,
                      fontWeight: todo.isInProgress
                          ? FontWeight.w600
                          : FontWeight.w400,
                      decoration: (todo.isCompleted || todo.isCancelled)
                          ? TextDecoration.lineThrough
                          : null,
                      height: 1.35,
                    ),
                  ),
                ),
              ],
            ),
          );
        },
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final data = widget.data;
    final hasFiles = data.hasFiles;
    final hasTodos = data.hasTodos;
    final hasShelfItems = data.hasShelfItems;
    final hasTokens = data.hasTokens && widget.showTokensInBar;
    final showBar = hasShelfItems || widget.isKeyboardVisible || hasTokens;
    if (!showBar) return const SizedBox.shrink();

    final completedTodos = data.todos.where((t) => t.isCompleted).length;
    final hasInProgressTodo = data.todos.any((t) => t.isInProgress);
    final showTokenOnLeft =
        widget.isKeyboardVisible && !hasShelfItems && hasTokens;
    final showTokenOnRight = !widget.isKeyboardVisible && hasTokens;

    return Column(
      key: const ValueKey('ai_composer_status_bar'),
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        if (_expandedSection == 'files' && hasFiles)
          _DrawerShell(child: _buildFilesDrawer(context)),
        if (_expandedSection == 'todos' && hasTodos)
          _DrawerShell(child: _buildTodosDrawer()),
        Padding(
          padding: const EdgeInsets.only(bottom: 3),
          child: Row(
            children: [
              Expanded(
                child: SingleChildScrollView(
                  scrollDirection: Axis.horizontal,
                  child: Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      if (hasFiles)
                        InkWell(
                          key: const ValueKey('ai_composer_diff_chip'),
                          borderRadius: BorderRadius.circular(99),
                          onTap: () => _toggleSection('files'),
                          child: Padding(
                            padding: const EdgeInsets.symmetric(
                              horizontal: 3,
                              vertical: 1.5,
                            ),
                            child: Row(
                              mainAxisSize: MainAxisSize.min,
                              children: [
                                Icon(
                                  Icons.difference_outlined,
                                  size: 12.5,
                                  color: AppTheme.primaryBlueText,
                                ),
                                const SizedBox(width: 3),
                                Text(
                                  '${data.changedFiles.length}',
                                  style: TextStyle(
                                    color: AppTheme.textPrimary,
                                    fontSize: 11,
                                    fontFamily: 'monospace',
                                    fontWeight: FontWeight.w700,
                                  ),
                                ),
                                if (data.diffAdditions > 0 ||
                                    data.diffDeletions > 0) ...[
                                  const SizedBox(width: 4),
                                  AiDiffStatBadges(
                                    additions: data.diffAdditions,
                                    deletions: data.diffDeletions,
                                    fontSize: 10.5,
                                  ),
                                ],
                                const SizedBox(width: 1),
                                Icon(
                                  _expandedSection == 'files'
                                      ? Icons.keyboard_arrow_down_rounded
                                      : Icons.keyboard_arrow_up_rounded,
                                  size: 13.5,
                                  color: AppTheme.textSecondary,
                                ),
                              ],
                            ),
                          ),
                        ),
                      if (hasFiles && hasTodos) const SizedBox(width: 6),
                      if (hasTodos)
                        InkWell(
                          key: const ValueKey('ai_composer_todo_chip'),
                          borderRadius: BorderRadius.circular(99),
                          onTap: () => _toggleSection('todos'),
                          child: Padding(
                            padding: const EdgeInsets.symmetric(
                              horizontal: 3,
                              vertical: 1.5,
                            ),
                            child: Row(
                              mainAxisSize: MainAxisSize.min,
                              children: [
                                Icon(
                                  completedTodos == data.todos.length
                                      ? Icons.check_circle_outline_rounded
                                      : hasInProgressTodo
                                      ? Icons.autorenew_rounded
                                      : Icons.checklist_rounded,
                                  size: 12.5,
                                  color: completedTodos == data.todos.length
                                      ? const Color(0xFF10B981)
                                      : AppTheme.primaryBlueText,
                                ),
                                const SizedBox(width: 3),
                                Text(
                                  '$completedTodos/${data.todos.length}',
                                  style: TextStyle(
                                    color: AppTheme.textPrimary,
                                    fontSize: 11,
                                    fontFamily: 'monospace',
                                    fontWeight: FontWeight.w600,
                                  ),
                                ),
                                const SizedBox(width: 1),
                                Icon(
                                  _expandedSection == 'todos'
                                      ? Icons.keyboard_arrow_down_rounded
                                      : Icons.keyboard_arrow_up_rounded,
                                  size: 13.5,
                                  color: AppTheme.textSecondary,
                                ),
                              ],
                            ),
                          ),
                        ),
                      if (showTokenOnLeft) _buildTokenPill(),
                    ],
                  ),
                ),
              ),
              if (showTokenOnRight) ...[
                const SizedBox(width: 6),
                _buildTokenPill(),
              ],
              if (widget.isKeyboardVisible) ...[
                const SizedBox(width: 6),
                InkWell(
                  key: const ValueKey('code_composer_hide_keyboard_button'),
                  borderRadius: BorderRadius.circular(99),
                  onTap: () => dismissChatKeyboard(context),
                  child: Padding(
                    padding: const EdgeInsets.symmetric(
                      horizontal: 4,
                      vertical: 1.5,
                    ),
                    child: Row(
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        Icon(
                          Icons.keyboard_hide_rounded,
                          size: 14,
                          color: AppTheme.primaryBlueText,
                        ),
                        const SizedBox(width: 3),
                        Text(
                          context.l10n.chatHideKeyboard,
                          style: TextStyle(
                            color: AppTheme.primaryBlueText,
                            fontSize: 11,
                            fontWeight: FontWeight.w600,
                          ),
                        ),
                      ],
                    ),
                  ),
                ),
              ],
            ],
          ),
        ),
        Divider(
          height: 1,
          thickness: 0.7,
          color: AppTheme.border.withValues(alpha: 0.55),
        ),
        const SizedBox(height: 2),
      ],
    );
  }
}

class _DrawerShell extends StatelessWidget {
  const _DrawerShell({required this.child});

  final Widget child;

  @override
  Widget build(BuildContext context) {
    return Container(
      margin: const EdgeInsets.only(bottom: 4),
      padding: const EdgeInsets.fromLTRB(8, 6, 8, 2),
      decoration: BoxDecoration(
        color: AppTheme.surface.withValues(alpha: 0.72),
        borderRadius: BorderRadius.circular(10),
        border: Border.all(color: AppTheme.border.withValues(alpha: 0.6)),
      ),
      child: child,
    );
  }
}
