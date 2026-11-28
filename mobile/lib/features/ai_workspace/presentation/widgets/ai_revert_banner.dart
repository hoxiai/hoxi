import 'package:flutter/material.dart';

import '../../../../core/l10n/l10n.dart';
import '../../../../core/theme/app_theme.dart';

/// Banner shown when the current Hoxi session has an active turn revert
/// boundary (`session.revertMessageId.isNotEmpty`), matching desktop `RevertBanner`.
class AiRevertBanner extends StatelessWidget {
  const AiRevertBanner({
    super.key,
    required this.revertMessageId,
    required this.onUnrevert,
    required this.onFork,
    this.busy = false,
  });

  final String revertMessageId;
  final VoidCallback onUnrevert;
  final VoidCallback onFork;
  final bool busy;

  @override
  Widget build(BuildContext context) {
    final isZh = context.isChineseLocale;
    return Container(
      key: const ValueKey('ai_revert_banner'),
      width: double.infinity,
      padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
      decoration: BoxDecoration(
        color: AppTheme.warningSoft,
        border: Border(
          bottom: BorderSide(color: AppTheme.warning.withValues(alpha: 0.4)),
        ),
      ),
      child: Row(
        children: [
          const Icon(Icons.undo_rounded, size: 17, color: AppTheme.warning),
          const SizedBox(width: 8),
          Expanded(
            child: Text(
              isZh
                  ? '已回滚到历史节点，发送新消息将从此节点分支继续'
                  : 'Reverted to an earlier turn — sending continues from here',
              style: TextStyle(
                color: AppTheme.textPrimary,
                fontSize: 12,
                fontWeight: FontWeight.w600,
              ),
            ),
          ),
          const SizedBox(width: 6),
          TextButton(
            key: const ValueKey('ai_revert_banner_unrevert'),
            style: TextButton.styleFrom(
              visualDensity: VisualDensity.compact,
              padding: const EdgeInsets.symmetric(horizontal: 8),
            ),
            onPressed: busy ? null : onUnrevert,
            child: Text(isZh ? '恢复全部' : 'Restore'),
          ),
          TextButton(
            key: const ValueKey('ai_revert_banner_fork'),
            style: TextButton.styleFrom(
              visualDensity: VisualDensity.compact,
              padding: const EdgeInsets.symmetric(horizontal: 8),
            ),
            onPressed: busy ? null : onFork,
            child: Text(isZh ? '分叉会话' : 'Fork'),
          ),
        ],
      ),
    );
  }
}
