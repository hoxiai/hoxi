import 'package:flutter/material.dart';

import '../../../../core/l10n/l10n.dart';
import '../../../../core/theme/app_theme.dart';

/// Banner shown when the current Hoxi session ended with an explicit
/// confirmation prompt (`session.awaitingReply == true`), synced with desktop.
class AiAwaitingReplyBanner extends StatelessWidget {
  const AiAwaitingReplyBanner({
    super.key,
    required this.onDismiss,
    this.busy = false,
  });

  final VoidCallback onDismiss;
  final bool busy;

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return Container(
      key: const ValueKey('ai_awaiting_reply_banner'),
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
          const Icon(
            Icons.help_outline_rounded,
            size: 17,
            color: AppTheme.warning,
          ),
          const SizedBox(width: 8),
          Expanded(
            child: Text(
              l10n.codeWsAwaitingReplyBanner,
              style: TextStyle(
                color: AppTheme.textPrimary,
                fontSize: 12,
                fontWeight: FontWeight.w600,
              ),
            ),
          ),
          const SizedBox(width: 6),
          TextButton(
            key: const ValueKey('ai_awaiting_reply_banner_dismiss'),
            style: TextButton.styleFrom(
              visualDensity: VisualDensity.compact,
              padding: const EdgeInsets.symmetric(horizontal: 8),
            ),
            onPressed: busy ? null : onDismiss,
            child: Text(l10n.codeWsAwaitingReplyDismiss),
          ),
        ],
      ),
    );
  }
}
