import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../../core/theme/app_theme.dart';
import '../../../../shared/widgets/panel/panel_card.dart';
import '../../../../shared/models/task_attention.dart';
import '../controllers/ai_workspace_controller.dart';
import '../controllers/code_attention_controller.dart';
import '../controllers/workspace_screen_visibility.dart';
import '../widgets/code_attention_action_helper.dart';
import 'ai_chat_screen.dart';
import '../../../../core/l10n/l10n.dart';

class CodeAttentionScreen extends ConsumerStatefulWidget {
  const CodeAttentionScreen({super.key});

  @override
  ConsumerState<CodeAttentionScreen> createState() =>
      _CodeAttentionScreenState();
}

class _CodeAttentionScreenState extends ConsumerState<CodeAttentionScreen> {
  @override
  void initState() {
    super.initState();
    WorkspaceScreenVisibility.enterAttention(
      this,
      visible: () => mounted && ModalRoute.of(context)?.isCurrent != false,
    );
  }

  @override
  void dispose() {
    WorkspaceScreenVisibility.leaveAttention(this);
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final state = ref.watch(codeAttentionControllerProvider);
    return Scaffold(
      appBar: AppBar(
        title: Text(context.l10n.codeWsAttentionTitle),
        actions: [
          IconButton(
            tooltip: context.l10n.codeWsActionRefresh,
            onPressed: state.isLoading
                ? null
                : ref.read(codeAttentionControllerProvider.notifier).load,
            icon: const Icon(Icons.refresh_rounded),
          ),
        ],
      ),
      body: RefreshIndicator(
        onRefresh: ref.read(codeAttentionControllerProvider.notifier).load,
        child: _buildBody(context, ref, state),
      ),
    );
  }

  Widget _buildBody(
    BuildContext context,
    WidgetRef ref,
    CodeAttentionState state,
  ) {
    if (state.isLoading && state.items.isEmpty) {
      return ListView(
        physics: const AlwaysScrollableScrollPhysics(),
        children: const [
          SizedBox(height: 180),
          Center(child: CircularProgressIndicator()),
        ],
      );
    }
    if (state.errorMessage != null && state.items.isEmpty) {
      return ListView(
        physics: const AlwaysScrollableScrollPhysics(),
        padding: const EdgeInsets.all(20),
        children: [
          const SizedBox(height: 80),
          const Icon(Icons.cloud_off_outlined, size: 48),
          const SizedBox(height: 12),
          Text(
            context.l10n.codeWsAttentionLoadFailed,
            textAlign: TextAlign.center,
          ),
          const SizedBox(height: 8),
          Text(
            state.errorMessage!,
            textAlign: TextAlign.center,
            style:  TextStyle(color: AppTheme.textSecondary),
          ),
        ],
      );
    }
    if (state.items.isEmpty) {
      return ListView(
        physics: const AlwaysScrollableScrollPhysics(),
        children: [
          const SizedBox(height: 112),
          const Icon(
            Icons.verified_user_outlined,
            size: 48,
            color: AppTheme.success,
          ),
          const SizedBox(height: 12),
          Center(child: Text(context.l10n.codeWsAttentionEmpty)),
        ],
      );
    }

    return ListView.separated(
      physics: const AlwaysScrollableScrollPhysics(),
      padding: const EdgeInsets.all(16),
      itemCount: state.items.length,
      separatorBuilder: (_, _) => const SizedBox(height: 12),
      itemBuilder: (context, index) =>
          _itemCard(context, ref, state, state.items[index]),
    );
  }

  Widget _itemCard(
    BuildContext context,
    WidgetRef ref,
    CodeAttentionState state,
    TaskAttention attention,
  ) {
    final workspace = ref.watch(aiWorkspaceControllerProvider);
    final contextLabel = resolveCodeAttentionContextLabel(
      context,
      attention,
      workspace,
    );
    final reasonLabel = formatCodeAttentionReason(context, attention.reasonCode);
    final accent = attention.isCritical ? AppTheme.error : Colors.orange;
    return PanelCard(
      title: Text(attention.title),
      trailing: Icon(
        attention.isCritical
            ? Icons.error_outline_rounded
            : Icons.warning_amber_rounded,
        color: accent,
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          if (attention.isCritical || reasonLabel.isNotEmpty) ...[
            Wrap(
              spacing: 6,
              runSpacing: 6,
              children: [
                if (attention.isCritical)
                  Container(
                    padding: const EdgeInsets.symmetric(
                      horizontal: 7,
                      vertical: 2,
                    ),
                    decoration: BoxDecoration(
                      color: AppTheme.error.withValues(alpha: 0.12),
                      borderRadius: BorderRadius.circular(6),
                    ),
                    child: Text(
                      context.l10n.codeWsApprovalOverlayCriticalBadge,
                      style: const TextStyle(
                        color: AppTheme.error,
                        fontSize: 11,
                        fontWeight: FontWeight.w700,
                      ),
                    ),
                  ),
                if (reasonLabel.isNotEmpty)
                  Container(
                    padding: const EdgeInsets.symmetric(
                      horizontal: 7,
                      vertical: 2,
                    ),
                    decoration: BoxDecoration(
                      color: accent.withValues(alpha: 0.12),
                      borderRadius: BorderRadius.circular(6),
                    ),
                    child: Text(
                      reasonLabel,
                      style: TextStyle(
                        color: accent,
                        fontSize: 11,
                        fontWeight: FontWeight.w600,
                      ),
                    ),
                  ),
              ],
            ),
            const SizedBox(height: 8),
          ],
          if (attention.summary.isNotEmpty)
            Text(
              attention.summary,
              style: TextStyle(
                color: AppTheme.textSecondary,
                height: 1.45,
              ),
            ),
          const SizedBox(height: 12),
          Text(
            contextLabel.isNotEmpty
                ? contextLabel
                : context.l10n.codeWsAttentionSession(attention.sessionId),
            style: TextStyle(color: AppTheme.textLight, fontSize: 12),
          ),
          const SizedBox(height: 14),
          Wrap(
            spacing: 8,
            runSpacing: 8,
            children: attention.actions
                .map(
                  (action) => OutlinedButton.icon(
                    onPressed: state.actionKey == null
                        ? () => _handleAction(context, ref, attention, action)
                        : null,
                    icon: state.actionKey == '${attention.id}:${action.type}'
                        ? const SizedBox.square(
                            dimension: 15,
                            child: CircularProgressIndicator(strokeWidth: 2),
                          )
                        : Icon(_actionIcon(action.type), size: 18),
                    label: Text(action.label),
                  ),
                )
                .toList(),
          ),
        ],
      ),
    );
  }

  Future<void> _handleAction(
    BuildContext context,
    WidgetRef ref,
    TaskAttention attention,
    TaskAttentionAction action,
  ) async {
    if (action.type == 'open_session') {
      await _openSession(context, ref, attention.sessionId);
      return;
    }
    await executeCodeAttentionActionWithFeedback(
      context: context,
      ref: ref,
      attention: attention,
      action: action,
      requireConfirmOnCritical: true,
    );
  }

  Future<void> _openSession(
    BuildContext context,
    WidgetRef ref,
    int sessionId,
  ) async {
    try {
      final repository = ref.read(aiWorkspaceRepositoryProvider);
      final sessionState = await repository.getSessionState(sessionId);
      await ref
          .read(aiWorkspaceControllerProvider.notifier)
          .selectSession(sessionState.session);
      if (!context.mounted) return;
      await Navigator.of(
        context,
      ).push(MaterialPageRoute(builder: (_) => const AiChatScreen()));
    } catch (error) {
      if (!context.mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(
          content: Text(
            '${context.l10n.codeWsAttentionOpenFailed}：$error',
          ),
        ),
      );
    }
  }

  IconData _actionIcon(String type) => switch (type) {
    'approve' => Icons.check_rounded,
    'reject' => Icons.close_rounded,
    'retry_initialization' => Icons.refresh_rounded,
    _ => Icons.open_in_new_rounded,
  };
}
