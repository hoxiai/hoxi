import 'package:flutter/material.dart';

import '../../../../core/l10n/l10n.dart';
import '../../../../core/theme/app_theme.dart';

/// Compact floating pill displayed at the top safe area when pending approvals
/// are minimized or carried over from cold-start backlog.
class CodeApprovalCollapsedPill extends StatelessWidget {
  const CodeApprovalCollapsedPill({
    super.key,
    required this.count,
    required this.hasCritical,
    required this.onExpand,
    required this.onOpenList,
  });

  final int count;
  final bool hasCritical;
  final VoidCallback onExpand;
  final VoidCallback onOpenList;

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final accent = hasCritical ? AppTheme.error : AppTheme.warning;
    return Material(
      color: Colors.transparent,
      child: Container(
        key: const ValueKey('approval_overlay_collapsed_pill'),
        decoration: BoxDecoration(
          color: AppTheme.surface.withValues(alpha: 0.96),
          borderRadius: BorderRadius.circular(999),
          border: Border.all(
            color: accent.withValues(alpha: AppTheme.isDark ? 0.55 : 0.45),
            width: 1.1,
          ),
          boxShadow: [
            BoxShadow(
              color: accent.withValues(alpha: 0.14),
              blurRadius: 14,
              offset: const Offset(0, 4),
            ),
            BoxShadow(
              color: Colors.black.withValues(
                alpha: AppTheme.isDark ? 0.30 : 0.08,
              ),
              blurRadius: 10,
              offset: const Offset(0, 3),
            ),
          ],
        ),
        padding: const EdgeInsets.fromLTRB(10, 5, 6, 5),
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            Flexible(
              child: InkWell(
                key: const ValueKey('approval_overlay_pill_expand_button'),
                borderRadius: BorderRadius.circular(999),
                onTap: onExpand,
                child: Row(
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    Icon(Icons.gpp_maybe_rounded, size: 16, color: accent),
                    const SizedBox(width: 6),
                    Flexible(
                      child: Text(
                        l10n.codeWsApprovalOverlayPill(count),
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: TextStyle(
                          color: AppTheme.textPrimary,
                          fontSize: 12,
                          fontWeight: FontWeight.w700,
                        ),
                      ),
                    ),
                    const SizedBox(width: 8),
                    Container(
                      padding: const EdgeInsets.symmetric(
                        horizontal: 9,
                        vertical: 3,
                      ),
                      decoration: BoxDecoration(
                        color: accent,
                        borderRadius: BorderRadius.circular(999),
                      ),
                      child: Text(
                        l10n.codeWsApprovalOverlayPillAction,
                        style: const TextStyle(
                          color: Colors.white,
                          fontSize: 11,
                          fontWeight: FontWeight.w700,
                        ),
                      ),
                    ),
                  ],
                ),
              ),
            ),
            Container(
              width: 1,
              height: 16,
              margin: const EdgeInsets.symmetric(horizontal: 6),
              color: AppTheme.border.withValues(alpha: 0.7),
            ),
            InkWell(
              key: const ValueKey('approval_overlay_pill_list_button'),
              borderRadius: BorderRadius.circular(999),
              onTap: onOpenList,
              child: Padding(
                padding: const EdgeInsets.symmetric(horizontal: 4, vertical: 2),
                child: Icon(
                  Icons.chevron_right_rounded,
                  size: 18,
                  color: AppTheme.textSecondary,
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }
}
