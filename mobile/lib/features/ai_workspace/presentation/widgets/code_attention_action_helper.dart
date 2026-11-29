import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../../core/l10n/l10n.dart';
import '../../../../core/navigation/navigation_guard.dart';
import '../../../../core/theme/app_theme.dart';
import '../../../../shared/models/task_attention.dart';
import '../../models/ai_dev_session.dart';
import '../../models/session_context_label.dart';
import '../controllers/ai_workspace_controller.dart';
import '../controllers/code_attention_controller.dart';
import '../screens/ai_chat_screen.dart';
import '../screens/code_attention_screen.dart';

/// Formats a normalized approval `reasonCode` into a short user-facing badge.
String formatCodeAttentionReason(BuildContext context, String code) {
  final isZh = context.isChineseLocale;
  return switch (code.trim().toLowerCase()) {
    'destructive' => isZh ? '破坏性指令' : 'Destructive command',
    'doom_loop' => isZh ? '重复循环拦截' : 'Doom loop detected',
    'secret' || 'patch_secret' => isZh ? '涉及密钥/凭据' : 'Secrets / credentials',
    'protected' || 'patch_protected' => isZh ? '受保护配置路径' : 'Protected path',
    'external' || 'patch_external' => isZh ? '越界工作区路径' : 'Outside workspace',
    'patch_remove' => isZh ? '删除文件补丁' : 'Deletes files',
    'opaque' => isZh ? '不透明动态命令' : 'Opaque command',
    'network' => isZh ? '网络外发操作' : 'Network access',
    'plan_consent' => isZh ? '计划执行确认' : 'Plan consent',
    _ => '',
  };
}

/// Resolves a concise project + session context line for an attention item.
String resolveCodeAttentionContextLabel(
  BuildContext context,
  TaskAttention attention,
  AiWorkspaceState workspace,
) {
  AiDevSession? matched;
  for (final s in workspace.sessions) {
    if (s.id == attention.sessionId) {
      matched = s;
      break;
    }
    for (final sub in s.subagents) {
      if (sub.id == attention.sessionId) {
        matched = sub;
        break;
      }
    }
    if (matched != null) break;
  }
  if (matched == null && workspace.currentSession?.id == attention.sessionId) {
    matched = workspace.currentSession;
  }

  final projectName = attention.projectName.trim().isNotEmpty
      ? attention.projectName.trim()
      : (matched == null
            ? ''
            : resolveWorkspaceProjectName(
                projectId: matched.projectId,
                projects: workspace.projects,
                sourceWorkDir: matched.sourceWorkDir,
                workDir: matched.workDir,
              ));
  final rawSessionTitle = attention.sessionTitle.trim().isNotEmpty
      ? attention.sessionTitle.trim()
      : (matched?.title.trim() ?? '');
  final sessionLabel =
      rawSessionTitle.isNotEmpty && !isPlaceholderSessionTitle(rawSessionTitle)
      ? rawSessionTitle
      : (attention.sessionId > 0
            ? context.l10n.codeWsAttentionSession(attention.sessionId)
            : '');

  final parts = <String>[
    if (projectName.isNotEmpty) projectName,
    if (sessionLabel.isNotEmpty && sessionLabel != projectName) sessionLabel,
  ];
  return parts.join(' · ');
}

/// Shows an explicit confirmation dialog (including the full command preview)
/// before executing sensitive or server-flagged attention actions.
Future<bool> confirmCodeAttentionAction(
  BuildContext context,
  TaskAttention attention,
  TaskAttentionAction action, {
  bool requireConfirmOnCritical = false,
}) async {
  final isCriticalApprove =
      requireConfirmOnCritical &&
      attention.isCritical &&
      action.type == 'approve';
  if (!action.requiresConfirmation && !isCriticalApprove) {
    return true;
  }
  final l10n = context.l10n;
  final summary = attention.summary.trim();
  final confirmed = await showDialog<bool>(
    context: context,
    builder: (dialogCtx) => AlertDialog(
      title: Text(
        isCriticalApprove
            ? l10n.codeWsApprovalOverlayCriticalConfirmTitle
            : action.label,
      ),
      content: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(
            isCriticalApprove
                ? l10n.codeWsApprovalOverlayCriticalConfirmHint
                : dialogCtx.l10n.codeWsAttentionConfirmHint,
          ),
          if (summary.isNotEmpty) ...[
            const SizedBox(height: 10),
            Container(
              width: double.infinity,
              constraints: const BoxConstraints(maxHeight: 160),
              padding: const EdgeInsets.all(10),
              decoration: BoxDecoration(
                color: AppTheme.surfaceMuted,
                borderRadius: BorderRadius.circular(10),
                border: Border.all(
                  color: (isCriticalApprove ? AppTheme.error : AppTheme.border)
                      .withValues(alpha: 0.45),
                ),
              ),
              child: SingleChildScrollView(
                child: SelectableText(
                  summary,
                  style: TextStyle(
                    color: AppTheme.textPrimary,
                    fontFamily: 'monospace',
                    fontSize: 12,
                    height: 1.4,
                  ),
                ),
              ),
            ),
          ],
        ],
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(dialogCtx).pop(false),
          child: Text(dialogCtx.l10n.codeWsAttentionCancel),
        ),
        FilledButton(
          style: isCriticalApprove
              ? FilledButton.styleFrom(backgroundColor: AppTheme.error)
              : null,
          onPressed: () => Navigator.of(dialogCtx).pop(true),
          child: Text(dialogCtx.l10n.codeWsAttentionConfirm),
        ),
      ],
    ),
  );
  return confirmed == true;
}

/// Runs optional confirmation, executes the attention action, and surfaces a
/// concise snackbar result without assuming a specific host screen.
Future<bool> executeCodeAttentionActionWithFeedback({
  required BuildContext context,
  required WidgetRef ref,
  required TaskAttention attention,
  required TaskAttentionAction action,
  bool requireConfirmOnCritical = false,
  Future<bool> Function(TaskAttention, TaskAttentionAction)? executor,
}) async {
  final confirmed = await confirmCodeAttentionAction(
    context,
    attention,
    action,
    requireConfirmOnCritical: requireConfirmOnCritical,
  );
  if (!confirmed || !context.mounted) return false;
  final success = executor != null
      ? await executor(attention, action)
      : await ref
            .read(codeAttentionControllerProvider.notifier)
            .execute(attention, action);
  if (!context.mounted) return success;
  ScaffoldMessenger.maybeOf(context)?.showSnackBar(
    SnackBar(
      content: Text(
        success
            ? context.l10n.codeWsAttentionActionSuccess
            : context.l10n.codeWsAttentionActionFailed,
      ),
    ),
  );
  return success;
}

/// Opens the coding session associated with an attention item.
Future<void> openCodeAttentionSession(
  BuildContext context,
  WidgetRef ref,
  int sessionId,
) async {
  if (sessionId <= 0) return;
  AiDevSession? targetSession;
  await AppNavigationGuard.runAsync(context, () async {
    final sessions = ref.read(aiWorkspaceControllerProvider).sessions;
    AiDevSession? existing = sessions
        .where((s) => s.id == sessionId)
        .firstOrNull;
    if (existing == null) {
      for (final root in sessions) {
        final child = root.subagents
            .where((s) => s.id == sessionId)
            .firstOrNull;
        if (child != null) {
          existing = child;
          break;
        }
      }
    }
    if (existing != null) {
      targetSession = existing;
      return;
    }
    try {
      final sessionState = await ref
          .read(aiWorkspaceRepositoryProvider)
          .getSessionState(sessionId);
      targetSession = sessionState.session;
    } catch (error) {
      if (context.mounted) {
        ScaffoldMessenger.maybeOf(context)?.showSnackBar(
          SnackBar(
            content: Text(
              '${context.l10n.codeWsAttentionOpenFailed}：$error',
            ),
          ),
        );
      }
    }
  });
  if (targetSession == null || !context.mounted) return;
  final wsCtrl = ref.read(aiWorkspaceControllerProvider.notifier);
  if (ref.read(aiWorkspaceControllerProvider).currentSession?.id !=
      targetSession!.id) {
    unawaited(wsCtrl.selectSession(targetSession!));
  }
  await AppNavigationGuard.push<void>(
    context,
    MaterialPageRoute<void>(builder: (_) => const AiChatScreen()),
  );
  if (context.mounted) {
    unawaited(
      ref.read(codeAttentionControllerProvider.notifier).reloadSilently(),
    );
  }
}

/// Opens the full `CodeAttentionScreen` approval queue.
Future<void> openCodeAttentionList(BuildContext context, WidgetRef ref) async {
  await AppNavigationGuard.push<void>(
    context,
    MaterialPageRoute<void>(builder: (_) => const CodeAttentionScreen()),
  );
  if (context.mounted) {
    unawaited(
      ref.read(codeAttentionControllerProvider.notifier).reloadSilently(),
    );
  }
}
