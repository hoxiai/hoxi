import 'package:flutter/material.dart';

import '../../../../core/l10n/l10n.dart';
import '../../../../core/theme/app_theme.dart';
import '../../models/hoxi_pending_prompt_record.dart';

/// Recovery banner shown when an earlier `prompt_async` request lost connection
/// and its server admission status is still unknown (`outcome_unknown` / `admitted`).
///
/// Never auto-replays the interrupted command. The user can either re-check
/// `GET /api/hoxi/requests/<clientRequestId>` or explicitly confirm unlocking
/// the composer after verifying the session timeline.
class AiPendingRequestRecoveryBanner extends StatelessWidget {
  const AiPendingRequestRecoveryBanner({
    super.key,
    required this.record,
    required this.onRecheck,
    required this.onManualUnlock,
    this.busy = false,
  });

  final HoxiPendingPromptRecord record;
  final VoidCallback onRecheck;
  final VoidCallback onManualUnlock;
  final bool busy;

  Future<void> _confirmManualUnlock(BuildContext context) async {
    final isZh = context.isChineseLocale;
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(isZh ? '确认解除发送锁定？' : 'Confirm manual unlock?'),
        content: Text(
          isZh
              ? '系统未自动重放上次断线指令（请求号 ${record.clientRequestId}）。请先核对上方对话记录确认是否已入队，避免重复触发工具或修改。'
              : 'The interrupted request (${record.clientRequestId}) was never auto-replayed. Please verify the conversation history first to avoid duplicating actions.',
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialogContext).pop(false),
            child: Text(isZh ? '取消' : 'Cancel'),
          ),
          FilledButton(
            onPressed: () => Navigator.of(dialogContext).pop(true),
            child: Text(isZh ? '我已核对，解除锁定' : 'I verified, unlock'),
          ),
        ],
      ),
    );
    if (confirmed == true) {
      onManualUnlock();
    }
  }

  @override
  Widget build(BuildContext context) {
    final isZh = context.isChineseLocale;
    final isAdmitted = record.status == 'admitted';
    return Container(
      key: const ValueKey('ai_pending_request_recovery_banner'),
      width: double.infinity,
      margin: const EdgeInsets.fromLTRB(12, 0, 12, 6),
      padding: const EdgeInsets.all(11),
      decoration: BoxDecoration(
        color: AppTheme.warningSoft,
        borderRadius: BorderRadius.circular(14),
        border: Border.all(color: AppTheme.warning.withValues(alpha: 0.5)),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        mainAxisSize: MainAxisSize.min,
        children: [
          Row(
            children: [
              const Icon(
                Icons.sync_problem_rounded,
                size: 17,
                color: AppTheme.warning,
              ),
              const SizedBox(width: 7),
              Expanded(
                child: Text(
                  isAdmitted
                      ? (isZh
                            ? '上次指令已入队处理中（未自动重放）'
                            : 'Previous request admitted and processing (not replayed)')
                      : (isZh
                            ? '上次发送途中连接中断，已锁定发送防止重复执行'
                            : 'Last send interrupted — locked to prevent duplicate execution'),
                  style: TextStyle(
                    color: AppTheme.textPrimary,
                    fontSize: 12.5,
                    fontWeight: FontWeight.w700,
                  ),
                ),
              ),
            ],
          ),
          const SizedBox(height: 4),
          Text(
            'ID: ${record.clientRequestId}${record.lastError.isNotEmpty ? ' · ${record.lastError}' : ''}',
            maxLines: 2,
            overflow: TextOverflow.ellipsis,
            style: TextStyle(
              color: AppTheme.textSecondary,
              fontSize: 11,
              fontFamily: 'monospace',
            ),
          ),
          const SizedBox(height: 8),
          Row(
            children: [
              FilledButton.icon(
                key: const ValueKey('pending_recovery_recheck_btn'),
                style: FilledButton.styleFrom(
                  visualDensity: VisualDensity.compact,
                  padding: const EdgeInsets.symmetric(
                    horizontal: 10,
                    vertical: 5,
                  ),
                ),
                onPressed: busy ? null : onRecheck,
                icon: busy
                    ? const SizedBox.square(
                        dimension: 13,
                        child: CircularProgressIndicator(
                          strokeWidth: 2,
                          color: Colors.white,
                        ),
                      )
                    : const Icon(Icons.refresh_rounded, size: 15),
                label: Text(
                  isZh ? '重新核查状态' : 'Recheck Status',
                  style: const TextStyle(fontSize: 12),
                ),
              ),
              const SizedBox(width: 8),
              OutlinedButton(
                key: const ValueKey('pending_recovery_unlock_btn'),
                style: OutlinedButton.styleFrom(
                  visualDensity: VisualDensity.compact,
                  padding: const EdgeInsets.symmetric(
                    horizontal: 10,
                    vertical: 5,
                  ),
                ),
                onPressed: busy ? null : () => _confirmManualUnlock(context),
                child: Text(
                  isZh ? '人工核对后解除' : 'Unlock manually',
                  style: const TextStyle(fontSize: 12),
                ),
              ),
            ],
          ),
        ],
      ),
    );
  }
}
