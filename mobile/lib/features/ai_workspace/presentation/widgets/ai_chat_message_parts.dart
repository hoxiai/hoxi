import 'package:flutter/material.dart';

import '../../../../core/theme/app_theme.dart';
import '../../models/chat_message.dart';
import '../../models/code_convoy_plan.dart';
import '../../models/code_git_review.dart';
import '../../models/code_rich_view_spec.dart';
import '../../models/code_tool_step_detail.dart';
import '../../models/code_tool_step_summary.dart';
import 'ai_chat_markdown.dart';
import 'ai_structured_rich_view.dart';
import 'ai_tool_detail_sheet.dart';

typedef DescribedToolStep = ({
  IconData icon,
  String label,
  String detail,
  String path,
  int? subagentSessionId,
  bool isEdit,
  String readMeta,
  int additions,
  int deletions,
});

final RegExp _toolDiffStatPattern = RegExp(r'^\+(\d+)\s+-(\d+)$');

int? _resolveSubagentSessionId(
  List<CodeSubagentItem> subagents,
  String rawTarget,
) {
  if (subagents.isEmpty) return null;
  final target = rawTarget.trim();
  if (target.isEmpty) {
    return subagents.length == 1 ? subagents.single.sessionId : null;
  }
  for (final sub in subagents) {
    if (sub.sessionId <= 0) continue;
    if (sub.fullTitle == target ||
        sub.title == target ||
        sub.hoxiSessionId == target ||
        sub.convoyTaskId == target ||
        target.contains(sub.title) ||
        sub.fullTitle.contains(target)) {
      return sub.sessionId;
    }
  }
  return subagents.length == 1 ? subagents.single.sessionId : null;
}

String _normalizeOpenPath(String workDir, String raw) {
  var path = raw.replaceAll(r'\', '/').trim();
  final root = workDir.replaceAll(r'\', '/').replaceAll(RegExp(r'/+$'), '');
  if (root.isNotEmpty && path.startsWith('$root/')) {
    return path.substring(root.length + 1);
  }
  const worktreeMarker = '/.hoxi/worktrees/';
  final worktreeIdx = path.indexOf(worktreeMarker);
  if (worktreeIdx >= 0) {
    final after = path.substring(worktreeIdx + worktreeMarker.length);
    final slash = after.indexOf('/');
    if (slash >= 0) path = after.substring(slash + 1);
  }
  for (final marker in const [
    '/lib/', '/src/', '/internal/', '/web/', '/packages/',
    '/app/', '/test/', '/docs/', '/scripts/', '/cmd/', '/pkg/',
  ]) {
    final idx = path.indexOf(marker);
    if (idx > 0) return path.substring(idx + 1);
  }
  return path;
}

bool _looksLikeFilePath(String raw) {
  if (raw.isEmpty || raw.contains(' ')) return false;
  return raw.contains('/') || raw.contains('.');
}

String _fileName(String raw) {
  if (raw.isEmpty) return '';
  final slashIdx = raw.lastIndexOf('/');
  return slashIdx >= 0 ? raw.substring(slashIdx + 1) : raw;
}

String _compactStepDetail(String raw) {
  if (raw.isEmpty) return '';
  if (raw.contains('/') && !raw.contains(' ')) {
    final libIdx = raw.indexOf('/lib/');
    final normalized = libIdx >= 0 ? raw.substring(libIdx + 1) : raw;
    final parts = normalized.split('/').where((s) => s.isNotEmpty).toList(growable: false);
    if (parts.length > 3 && normalized.length > 42) {
      return '${parts.first}/…/${parts[parts.length - 2]}/${parts.last}';
    }
    return normalized;
  }
  return raw;
}

DescribedToolStep describeAiToolStep({
  required String step,
  required List<CodeGitFile> fileStats,
  required List<CodeSubagentItem> subagents,
  required String workDir,
}) {
  final parts = step.split(' · ').map((s) => s.trim()).toList(growable: false);
  final rawTool = parts.isNotEmpty ? parts.first : step.trim();
  final lower = rawTool.toLowerCase();
  final isRead = CodeToolStepSummary.isReadTool(lower);
  final isEdit = CodeToolStepSummary.isEditTool(lower);
  final isTaskTool = isTaskLikeToolName(lower) || lower == 'delegate_task' || lower == 'spawn_agent';
  final (icon, label) = switch (lower) {
    'read' || 'view' || 'read_file' || 'view_file' => (Icons.description_outlined, '读取'),
    'edit' || 'write' || 'patch' || 'multiedit' => (Icons.edit_note_rounded, '修改'),
    'edit_file' || 'write_file' || 'apply_patch' || 'replace_file_content' ||
    'multi_replace_file_content' || 'create_file' || 'write_to_file' ||
    'str_replace_based_edit_tool' || 'file_edit' => (Icons.edit_note_rounded, '修改'),
    'bash' || 'command' || 'sh' => (Icons.terminal_rounded, '命令'),
    'grep' || 'search' => (Icons.search_rounded, '搜索'),
    'glob' || 'list' || 'ls' => (Icons.folder_open_outlined, '查找'),
    'todowrite' => (Icons.checklist_rounded, '任务'),
    'task' || 'agent' || 'subagent' || 'delegate_task' || 'spawn_agent' => (Icons.account_tree_rounded, '子任务'),
    'skill' => (Icons.auto_awesome_outlined, '技能'),
    _ => (Icons.handyman_outlined, rawTool),
  };

  var rawTarget = parts.length > 1 ? parts[1] : '';
  var readMeta = '';
  var additions = 0, deletions = 0;

  if (isRead && parts.length > 2) {
    readMeta = parts.sublist(2).join(' · ');
  } else if (isEdit && parts.length > 2) {
    final m = _toolDiffStatPattern.firstMatch(parts.last);
    if (m != null) {
      additions = int.tryParse(m.group(1)!) ?? 0;
      deletions = int.tryParse(m.group(2)!) ?? 0;
      if (parts.length > 3) rawTarget = parts.sublist(1, parts.length - 1).join(' · ');
    } else {
      rawTarget = parts.sublist(1).join(' · ');
    }
  } else if (parts.length > 2) {
    rawTarget = parts.sublist(1).join(' · ');
  }

  final fullPath = _compactStepDetail(rawTarget);
  if (isEdit && additions == 0 && deletions == 0 && rawTarget.isNotEmpty && fileStats.isNotEmpty) {
    final stat = fileStats
        .where((item) => item.path == rawTarget || item.path == fullPath || rawTarget.endsWith('/${item.path}') || item.path.endsWith('/$fullPath'))
        .firstOrNull;
    if (stat != null) {
      additions = stat.additions;
      deletions = stat.deletions;
    }
  }

  final openPath = _normalizeOpenPath(workDir, rawTarget);
  final filePath = (isRead || isEdit) && _looksLikeFilePath(openPath) ? openPath : '';
  final subagentSid = isTaskTool ? _resolveSubagentSessionId(subagents, rawTarget) : null;
  if (subagentSid != null && additions == 0 && deletions == 0) {
    final matchedSub = subagents.where((s) => s.sessionId == subagentSid).firstOrNull;
    if (matchedSub != null) {
      additions = matchedSub.additions;
      deletions = matchedSub.deletions;
    }
  }
  return (
    icon: icon,
    label: label,
    detail: filePath.isEmpty ? fullPath : _fileName(filePath),
    path: filePath,
    subagentSessionId: subagentSid,
    isEdit: isEdit,
    readMeta: readMeta,
    additions: additions,
    deletions: deletions,
  );
}

/// Compact user-turn action bar (copy, edit, optional revert & fork).
class AiUserMessageActionRow extends StatelessWidget {
  const AiUserMessageActionRow({
    super.key,
    required this.message,
    required this.copied,
    required this.onCopy,
    this.onEditUserMessage,
    this.onRevertMessage,
    this.onForkMessage,
  });

  final ChatMessage message;
  final bool copied;
  final VoidCallback onCopy;
  final ValueChanged<String>? onEditUserMessage;
  final ValueChanged<String>? onRevertMessage;
  final ValueChanged<String>? onForkMessage;

  @override
  Widget build(BuildContext context) {
    final hoxiMsgId = message.hoxiMessageId.trim();
    final hasText = message.text.trim().isNotEmpty;
    if (!hasText && hoxiMsgId.isEmpty) return const SizedBox.shrink();
    return Padding(
      padding: const EdgeInsets.only(top: 3, right: 2),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          if (hasText)
            InkWell(
              borderRadius: BorderRadius.circular(6),
              onTap: onCopy,
              child: Padding(
                padding: const EdgeInsets.symmetric(horizontal: 5, vertical: 2),
                child: Icon(
                  copied ? Icons.check_rounded : Icons.copy_rounded,
                  size: 13,
                  color: copied ? AppTheme.success : AppTheme.textSecondary,
                ),
              ),
            ),
          if (hasText && onEditUserMessage != null)
            InkWell(
              key: ValueKey('user_msg_edit_${message.id}'),
              borderRadius: BorderRadius.circular(6),
              onTap: () => onEditUserMessage!(message.text),
              child: Padding(
                padding: const EdgeInsets.symmetric(horizontal: 5, vertical: 2),
                child: Icon(
                  Icons.edit_outlined,
                  size: 13.5,
                  color: AppTheme.textSecondary,
                ),
              ),
            ),
          if (hoxiMsgId.isNotEmpty && onRevertMessage != null)
            Tooltip(
              message: '回滚到此轮',
              child: InkWell(
                key: ValueKey('user_msg_revert_$hoxiMsgId'),
                borderRadius: BorderRadius.circular(6),
                onTap: () => onRevertMessage!(hoxiMsgId),
                child: Padding(
                  padding: const EdgeInsets.symmetric(
                    horizontal: 5,
                    vertical: 2,
                  ),
                  child: Icon(
                    Icons.undo_rounded,
                    size: 13.5,
                    color: AppTheme.textSecondary,
                  ),
                ),
              ),
            ),
          if (hoxiMsgId.isNotEmpty && onForkMessage != null)
            Tooltip(
              message: '从此轮分叉',
              child: InkWell(
                key: ValueKey('user_msg_fork_$hoxiMsgId'),
                borderRadius: BorderRadius.circular(6),
                onTap: () => onForkMessage!(hoxiMsgId),
                child: Padding(
                  padding: const EdgeInsets.symmetric(
                    horizontal: 5,
                    vertical: 2,
                  ),
                  child: Icon(
                    Icons.call_split_rounded,
                    size: 13.5,
                    color: AppTheme.textSecondary,
                  ),
                ),
              ),
            ),
        ],
      ),
    );
  }
}

/// Resolves the matching [CodeToolStepDetail] for the `toolIndex`-th non-note
/// tool step in [message], or builds a synthetic detail fallback so every tool
/// row can open [AiToolDetailSheet].
CodeToolStepDetail resolveToolDetailForStep({
  required ChatMessage message,
  required int nonNoteToolIndex,
  required String rawStep,
  required String fallbackToolLabel,
  required bool isRunning,
}) {
  if (nonNoteToolIndex >= 0 && nonNoteToolIndex < message.toolDetails.length) {
    final byIndex = message.toolDetails[nonNoteToolIndex];
    if (byIndex.summary == rawStep || byIndex.summary.isEmpty) return byIndex;
  }
  for (final d in message.toolDetails) {
    if (d.summary == rawStep) return d;
  }
  if (nonNoteToolIndex >= 0 && nonNoteToolIndex < message.toolDetails.length) {
    return message.toolDetails[nonNoteToolIndex];
  }
  return CodeToolStepDetail(
    tool: fallbackToolLabel,
    summary: rawStep,
    status: isRunning ? 'running' : 'completed',
    title: rawStep,
  );
}

/// Opens [AiToolDetailSheet] for a tool row, wiring `stop-tool`, optional
/// target navigation (file / diff / subagent), and Markdown image resolution.
void openToolStepDetailSheet(
  BuildContext context, {
  required CodeToolStepDetail detail,
  required bool isRunning,
  Future<bool> Function(CodeToolStepDetail detail)? onStopTool,
  VoidCallback? onOpenTarget,
  String? openTargetLabel,
  Future<String?> Function(String src)? onResolveImage,
}) {
  AiToolDetailSheet.show(
    context,
    detail: detail,
    isRunning: isRunning,
    onStopTool: onStopTool,
    onOpenTarget: onOpenTarget,
    openTargetLabel: openTargetLabel,
    onResolveImage: onResolveImage,
  );
}

/// Renders up to 2 promoted `hoxi.ui/v1` rich views (`promote: true`) attached
/// to completed tool outputs on an assistant turn.
class AiPromotedToolRichViews extends StatelessWidget {
  const AiPromotedToolRichViews({
    super.key,
    required this.toolDetails,
    this.onResolveImage,
  });

  final List<CodeToolStepDetail> toolDetails;
  final Future<String?> Function(String src)? onResolveImage;

  @override
  Widget build(BuildContext context) {
    final promoted = <CodeRichViewSpec>[];
    for (final detail in toolDetails) {
      if (detail.uiView == null) continue;
      final spec = CodeRichViewSpec.fromDynamic(detail.uiView);
      if (spec != null && spec.promote) {
        promoted.add(spec);
        if (promoted.length >= 2) break;
      }
    }
    if (promoted.isEmpty) return const SizedBox.shrink();
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        for (final spec in promoted)
          AiStructuredRichView(
            spec: spec,
            onResolveImage: onResolveImage,
            onOpenLink: openAiChatLink,
          ),
      ],
    );
  }
}
