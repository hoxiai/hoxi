import 'dart:async';

import 'package:flutter/material.dart';

import '../../../../core/l10n/l10n.dart';
import '../../../../core/theme/app_theme.dart';
import '../../../../shared/models/task_attention.dart';
import 'code_attention_action_helper.dart';

/// Non-blocking top heads-up confirmation card for incoming security approvals
/// and agent questions. Supports inline expansion for long commands, risk-tiered
/// actions, live expiry countdown, and one-tap jump to the session or full list.
class CodeApprovalFloatingCard extends StatefulWidget {
  const CodeApprovalFloatingCard({
    super.key,
    required this.attention,
    required this.contextLabel,
    required this.totalCount,
    required this.actionKey,
    required this.actionsArmed,
    required this.onExecuteAction,
    required this.onSelectQuestionOption,
    required this.onOpenSession,
    required this.onOpenList,
    required this.onMinimize,
  });

  final TaskAttention attention;
  final String contextLabel;
  final int totalCount;
  final String? actionKey;
  final bool actionsArmed;
  final ValueChanged<TaskAttentionAction> onExecuteAction;
  final ValueChanged<String> onSelectQuestionOption;
  final VoidCallback onOpenSession;
  final VoidCallback onOpenList;
  final VoidCallback onMinimize;

  @override
  State<CodeApprovalFloatingCard> createState() =>
      _CodeApprovalFloatingCardState();
}

class _CodeApprovalFloatingCardState extends State<CodeApprovalFloatingCard> {
  Timer? _countdownTimer;
  late bool _expanded;
  String? _selectedOptionInFlight;

  @override
  void initState() {
    super.initState();
    _expanded = widget.attention.isCritical;
    _syncCountdownTimer();
  }

  @override
  void didUpdateWidget(covariant CodeApprovalFloatingCard oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.attention.id != widget.attention.id) {
      _expanded = widget.attention.isCritical;
      _selectedOptionInFlight = null;
    }
    if (widget.actionKey == null && _selectedOptionInFlight != null) {
      _selectedOptionInFlight = null;
    }
    if (oldWidget.attention.id != widget.attention.id ||
        oldWidget.attention.expiresAt != widget.attention.expiresAt) {
      _syncCountdownTimer();
    }
  }

  @override
  void dispose() {
    _countdownTimer?.cancel();
    super.dispose();
  }

  void _syncCountdownTimer() {
    _countdownTimer?.cancel();
    _countdownTimer = null;
    if (widget.attention.expiresAt == null) return;
    _countdownTimer = Timer.periodic(const Duration(seconds: 1), (_) {
      if (!mounted) return;
      final remaining = widget.attention.expiresAt!.difference(DateTime.now());
      if (remaining.isNegative) {
        _countdownTimer?.cancel();
        _countdownTimer = null;
      }
      setState(() {});
    });
  }

  bool _isLongSummary(String text) =>
      text.length > 108 || '\n'.allMatches(text).length >= 3;

  Widget? _buildExpiryChip(BuildContext context) {
    final expiresAt = widget.attention.expiresAt;
    if (expiresAt == null) return null;
    final remaining = expiresAt.difference(DateTime.now());
    final expired = remaining.isNegative || remaining.inSeconds <= 0;
    final mins = (remaining.inSeconds ~/ 60).clamp(0, 999);
    final secs = (remaining.inSeconds % 60).clamp(0, 59);
    final label = expired
        ? context.l10n.codeWsApprovalOverlayTimedOut
        : '${mins.toString().padLeft(2, '0')}:${secs.toString().padLeft(2, '0')}';
    final urgent = expired || remaining.inSeconds <= 60;
    final color = urgent ? AppTheme.error : AppTheme.textSecondary;
    return Container(
      key: const ValueKey('approval_overlay_expiry_badge'),
      padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 2),
      decoration: BoxDecoration(
        color: color.withValues(alpha: 0.12),
        borderRadius: BorderRadius.circular(6),
      ),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          Icon(Icons.timer_outlined, size: 11.5, color: color),
          const SizedBox(width: 3),
          Text(
            label,
            style: TextStyle(
              color: color,
              fontSize: 10.5,
              fontFamily: 'monospace',
              fontWeight: FontWeight.w700,
            ),
          ),
        ],
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final attention = widget.attention;
    final isCritical = attention.isCritical;
    final isQuestion = attention.isQuestion;
    final accent = isCritical
        ? AppTheme.error
        : (isQuestion ? AppTheme.primaryBlue : AppTheme.warning);
    final reasonLabel = formatCodeAttentionReason(context, attention.reasonCode);
    final summary = attention.summary.trim();
    final isLong = _isLongSummary(summary);
    final showExpandedBody = isCritical || _expanded;

    return Material(
      color: Colors.transparent,
      child: Container(
        key: const ValueKey('approval_overlay_card'),
        decoration: BoxDecoration(
          color: AppTheme.surface,
          borderRadius: BorderRadius.circular(18),
          border: Border.all(
            color: accent.withValues(alpha: AppTheme.isDark ? 0.55 : 0.42),
            width: 1.2,
          ),
          boxShadow: [
            BoxShadow(
              color: accent.withValues(alpha: AppTheme.isDark ? 0.18 : 0.10),
              blurRadius: 20,
              offset: const Offset(0, 8),
            ),
            BoxShadow(
              color: Colors.black.withValues(
                alpha: AppTheme.isDark ? 0.36 : 0.10,
              ),
              blurRadius: 16,
              offset: const Offset(0, 4),
            ),
          ],
        ),
        clipBehavior: Clip.antiAlias,
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Padding(
              padding: const EdgeInsets.fromLTRB(14, 10, 10, 10),
              child: Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Row(
                    crossAxisAlignment: CrossAxisAlignment.center,
                    children: [
                      Container(
                        width: 28,
                        height: 28,
                        decoration: BoxDecoration(
                          color: accent.withValues(alpha: 0.14),
                          borderRadius: BorderRadius.circular(9),
                        ),
                        child: Icon(
                          isQuestion
                              ? Icons.help_outline_rounded
                              : Icons.gpp_maybe_rounded,
                          size: 17,
                          color: accent,
                        ),
                      ),
                      const SizedBox(width: 9),
                      Expanded(
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          mainAxisSize: MainAxisSize.min,
                          children: [
                            Text(
                              attention.title.isNotEmpty
                                  ? attention.title
                                  : l10n.codeWsAttentionTitle,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: TextStyle(
                                color: AppTheme.textPrimary,
                                fontSize: 13.5,
                                fontWeight: FontWeight.w800,
                                letterSpacing: -0.1,
                              ),
                            ),
                            if (widget.contextLabel.isNotEmpty) ...[
                              const SizedBox(height: 1.5),
                              InkWell(
                                borderRadius: BorderRadius.circular(4),
                                onTap: attention.sessionId > 0
                                    ? widget.onOpenSession
                                    : null,
                                child: Text(
                                  widget.contextLabel,
                                  maxLines: 1,
                                  overflow: TextOverflow.ellipsis,
                                  style: TextStyle(
                                    color: AppTheme.textSecondary,
                                    fontSize: 11.5,
                                    fontWeight: FontWeight.w500,
                                  ),
                                ),
                              ),
                            ],
                          ],
                        ),
                      ),
                      if (_buildExpiryChip(context) case final chip?) ...[
                        const SizedBox(width: 6),
                        chip,
                      ],
                      const SizedBox(width: 2),
                      Semantics(
                        label: l10n.codeWsApprovalOverlayMinimize,
                        button: true,
                        child: IconButton(
                          key: const ValueKey('approval_overlay_minimize_button'),
                          visualDensity: VisualDensity.compact,
                          padding: const EdgeInsets.all(4),
                          constraints: const BoxConstraints(
                            minWidth: 30,
                            minHeight: 30,
                          ),
                          onPressed: widget.onMinimize,
                          icon: Icon(
                            Icons.keyboard_arrow_up_rounded,
                            size: 20,
                            color: AppTheme.textSecondary,
                          ),
                        ),
                      ),
                    ],
                  ),
                  if (isCritical || reasonLabel.isNotEmpty) ...[
                    const SizedBox(height: 7),
                    Wrap(
                      spacing: 6,
                      runSpacing: 4,
                      children: [
                        if (isCritical)
                          _tagPill(
                            l10n.codeWsApprovalOverlayCriticalBadge,
                            AppTheme.error,
                          ),
                        if (reasonLabel.isNotEmpty)
                          _tagPill(reasonLabel, accent),
                      ],
                    ),
                  ],
                  if (summary.isNotEmpty) ...[
                    const SizedBox(height: 8),
                    Container(
                      width: double.infinity,
                      constraints: showExpandedBody
                          ? const BoxConstraints(maxHeight: 140)
                          : null,
                      padding: const EdgeInsets.symmetric(
                        horizontal: 10,
                        vertical: 8,
                      ),
                      decoration: BoxDecoration(
                        color: AppTheme.surfaceMuted,
                        borderRadius: BorderRadius.circular(10),
                        border: Border.all(
                          color: AppTheme.border.withValues(alpha: 0.55),
                        ),
                      ),
                      child: showExpandedBody
                          ? SingleChildScrollView(
                              child: Overlay.maybeOf(context) != null
                                  ? SelectableText(
                                      summary,
                                      style: TextStyle(
                                        color: AppTheme.textPrimary,
                                        fontFamily: isQuestion
                                            ? null
                                            : 'monospace',
                                        fontSize: 12,
                                        height: 1.4,
                                      ),
                                    )
                                  : Text(
                                      summary,
                                      style: TextStyle(
                                        color: AppTheme.textPrimary,
                                        fontFamily: isQuestion
                                            ? null
                                            : 'monospace',
                                        fontSize: 12,
                                        height: 1.4,
                                      ),
                                    ),
                            )
                          : Text(
                              summary,
                              maxLines: 3,
                              overflow: TextOverflow.ellipsis,
                              style: TextStyle(
                                color: AppTheme.textPrimary,
                                fontFamily: isQuestion ? null : 'monospace',
                                fontSize: 12,
                                height: 1.4,
                              ),
                            ),
                    ),
                    if (!isCritical && isLong)
                      Align(
                        alignment: Alignment.centerLeft,
                        child: TextButton.icon(
                          key: const ValueKey('approval_overlay_expand_toggle'),
                          style: TextButton.styleFrom(
                            visualDensity: VisualDensity.compact,
                            padding: const EdgeInsets.symmetric(
                              horizontal: 4,
                              vertical: 2,
                            ),
                            minimumSize: const Size(0, 26),
                            tapTargetSize: MaterialTapTargetSize.shrinkWrap,
                            foregroundColor: AppTheme.primaryBlue,
                          ),
                          onPressed: () =>
                              setState(() => _expanded = !_expanded),
                          icon: Icon(
                            _expanded
                                ? Icons.expand_less_rounded
                                : Icons.expand_more_rounded,
                            size: 15,
                          ),
                          label: Text(
                            _expanded
                                ? l10n.codeWsApprovalOverlayCollapse
                                : l10n.codeWsApprovalOverlayExpand,
                            style: const TextStyle(
                              fontSize: 11.5,
                              fontWeight: FontWeight.w600,
                            ),
                          ),
                        ),
                      ),
                  ],
                  const SizedBox(height: 10),
                  _buildActionRow(context, attention, accent),
                ],
              ),
            ),
            _buildFooterBar(context, l10n, attention),
          ],
        ),
      ),
    );
  }

  Widget _tagPill(String text, Color color) {
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 7, vertical: 2),
      decoration: BoxDecoration(
        color: color.withValues(alpha: 0.12),
        borderRadius: BorderRadius.circular(6),
      ),
      child: Text(
        text,
        style: TextStyle(
          color: color,
          fontSize: 10.5,
          fontWeight: FontWeight.w700,
        ),
      ),
    );
  }

  Widget _buildActionRow(
    BuildContext context,
    TaskAttention attention,
    Color accent,
  ) {
    final l10n = context.l10n;
    final approveAction = attention.actions
        .where((a) => a.type == 'approve')
        .firstOrNull;
    final rejectAction = attention.actions
        .where((a) => a.type == 'reject')
        .firstOrNull;
    final isBusy = widget.actionKey != null;

    void guarded(VoidCallback fn) {
      if (!widget.actionsArmed || isBusy) return;
      fn();
    }

    // 1. Patch reviews & complex questions / plan consents route to the session.
    if (attention.isPatch ||
        (attention.isQuestion && attention.requiresSessionReview)) {
      final isPatch = attention.isPatch;
      return Row(
        children: [
          if (rejectAction != null) ...[
            Expanded(
              child: _buildRejectButton(
                attention,
                rejectAction,
                isBusy: isBusy,
                onTap: () => guarded(() => widget.onExecuteAction(rejectAction)),
              ),
            ),
            const SizedBox(width: 8),
          ],
          Expanded(
            flex: 2,
            child: SizedBox(
              height: 36,
              child: FilledButton.icon(
                key: ValueKey(
                  isPatch
                      ? 'approval_overlay_review_patch_button'
                      : 'approval_overlay_answer_in_session_button',
                ),
                style: FilledButton.styleFrom(
                  backgroundColor: AppTheme.primaryBlue,
                  padding: const EdgeInsets.symmetric(horizontal: 12),
                  shape: RoundedRectangleBorder(
                    borderRadius: BorderRadius.circular(10),
                  ),
                ),
                onPressed: isBusy ? null : widget.onOpenSession,
                icon: Icon(
                  isPatch
                      ? Icons.difference_outlined
                      : Icons.chat_bubble_outline_rounded,
                  size: isPatch ? 16 : 15,
                ),
                label: Text(
                  isPatch
                      ? l10n.codeWsApprovalOverlayReviewPatch
                      : l10n.codeWsApprovalOverlayAnswerInSession,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: const TextStyle(
                    fontSize: 12.5,
                    fontWeight: FontWeight.w700,
                  ),
                ),
              ),
            ),
          ),
        ],
      );
    }

    // 3. Simple single-choice question (<= 3 concrete options): offer explicit options directly.
    if (attention.isQuestion &&
        approveAction != null &&
        attention.questionOptions.isNotEmpty) {
      final approveBusy = widget.actionKey == '${attention.id}:approve';
      return Wrap(
        spacing: 8,
        runSpacing: 8,
        children: [
          for (var i = 0; i < attention.questionOptions.length; i++)
            SizedBox(
              height: 34,
              child: FilledButton.tonal(
                key: ValueKey('approval_overlay_option_$i'),
                style: FilledButton.styleFrom(
                  backgroundColor: AppTheme.primaryBlueLight,
                  foregroundColor: AppTheme.primaryBlue,
                  padding: const EdgeInsets.symmetric(horizontal: 12),
                  shape: RoundedRectangleBorder(
                    borderRadius: BorderRadius.circular(10),
                  ),
                ),
                onPressed: isBusy
                    ? null
                    : () => guarded(() {
                        final opt = attention.questionOptions[i];
                        setState(() => _selectedOptionInFlight = opt);
                        widget.onSelectQuestionOption(opt);
                      }),
                child:
                    approveBusy &&
                        _selectedOptionInFlight == attention.questionOptions[i]
                    ? const SizedBox.square(
                        dimension: 13,
                        child: CircularProgressIndicator(strokeWidth: 2),
                      )
                    : Text(
                        attention.questionOptions[i],
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: const TextStyle(
                          fontSize: 12.5,
                          fontWeight: FontWeight.w700,
                        ),
                      ),
              ),
            ),
          if (rejectAction != null)
            SizedBox(
              height: 34,
              child: _buildRejectButton(
                attention,
                rejectAction,
                isBusy: isBusy,
                onTap: () => guarded(() => widget.onExecuteAction(rejectAction)),
              ),
            ),
        ],
      );
    }

    // 4. Standard / critical permission approval.
    if (approveAction != null || rejectAction != null) {
      final approveBusy =
          approveAction != null &&
          widget.actionKey == '${attention.id}:${approveAction.type}';
      return Row(
        children: [
          if (rejectAction != null) ...[
            Expanded(
              child: _buildRejectButton(
                attention,
                rejectAction,
                isBusy: isBusy,
                onTap: () => guarded(() => widget.onExecuteAction(rejectAction)),
              ),
            ),
            if (approveAction != null) const SizedBox(width: 8),
          ],
          if (approveAction != null)
            Expanded(
              child: SizedBox(
                height: 36,
                child: FilledButton.icon(
                  key: const ValueKey('approval_overlay_approve_button'),
                  style: FilledButton.styleFrom(
                    backgroundColor: attention.isCritical
                        ? AppTheme.error
                        : AppTheme.primaryBlue,
                    padding: const EdgeInsets.symmetric(horizontal: 12),
                    shape: RoundedRectangleBorder(
                      borderRadius: BorderRadius.circular(10),
                    ),
                  ),
                  onPressed: isBusy
                      ? null
                      : () => guarded(
                          () => widget.onExecuteAction(approveAction),
                        ),
                  icon: approveBusy
                      ? const SizedBox.square(
                          dimension: 14,
                          child: CircularProgressIndicator(
                            strokeWidth: 2,
                            color: Colors.white,
                          ),
                        )
                      : const Icon(Icons.check_rounded, size: 17),
                  label: Text(
                    approveAction.label,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: const TextStyle(
                      fontSize: 12.5,
                      fontWeight: FontWeight.w700,
                    ),
                  ),
                ),
              ),
            ),
        ],
      );
    }

    // Fallback when server provides only custom actions or open_session.
    return SizedBox(
      height: 36,
      child: FilledButton.icon(
        style: FilledButton.styleFrom(
          backgroundColor: accent,
          shape: RoundedRectangleBorder(
            borderRadius: BorderRadius.circular(10),
          ),
        ),
        onPressed: widget.onOpenSession,
        icon: const Icon(Icons.open_in_new_rounded, size: 16),
        label: Text(l10n.codeWsApprovalOverlayOpenSession),
      ),
    );
  }

  Widget _buildRejectButton(
    TaskAttention attention,
    TaskAttentionAction rejectAction, {
    required bool isBusy,
    required VoidCallback onTap,
  }) {
    final busy = widget.actionKey == '${attention.id}:${rejectAction.type}';
    return SizedBox(
      height: 36,
      child: OutlinedButton.icon(
        key: const ValueKey('approval_overlay_reject_button'),
        style: OutlinedButton.styleFrom(
          foregroundColor: AppTheme.error,
          side: BorderSide(color: AppTheme.error.withValues(alpha: 0.45)),
          padding: const EdgeInsets.symmetric(horizontal: 12),
          shape: RoundedRectangleBorder(
            borderRadius: BorderRadius.circular(10),
          ),
        ),
        onPressed: isBusy ? null : onTap,
        icon: busy
            ? const SizedBox.square(
                dimension: 13,
                child: CircularProgressIndicator(
                  strokeWidth: 2,
                  color: AppTheme.error,
                ),
              )
            : const Icon(Icons.close_rounded, size: 16),
        label: Text(
          rejectAction.label,
          maxLines: 1,
          overflow: TextOverflow.ellipsis,
          style: const TextStyle(fontSize: 12.5, fontWeight: FontWeight.w700),
        ),
      ),
    );
  }

  Widget _buildFooterBar(
    BuildContext context,
    AppLocalizations l10n,
    TaskAttention attention,
  ) {
    final hasMore = widget.totalCount > 1;
    return Container(
      decoration: BoxDecoration(
        color: AppTheme.surfaceMuted.withValues(alpha: 0.65),
        border: Border(
          top: BorderSide(color: AppTheme.border.withValues(alpha: 0.55)),
        ),
      ),
      padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 6),
      child: Row(
        mainAxisAlignment: attention.sessionId > 0
            ? MainAxisAlignment.spaceBetween
            : MainAxisAlignment.end,
        children: [
          if (attention.sessionId > 0) ...[
            Flexible(
              child: InkWell(
                key: const ValueKey('approval_overlay_open_session_button'),
                borderRadius: BorderRadius.circular(8),
                onTap: widget.onOpenSession,
                child: Padding(
                  padding: const EdgeInsets.symmetric(
                    horizontal: 4,
                    vertical: 3,
                  ),
                  child: Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Icon(
                        Icons.terminal_rounded,
                        size: 13.5,
                        color: AppTheme.textSecondary,
                      ),
                      const SizedBox(width: 4),
                      Flexible(
                        child: Text(
                          l10n.codeWsApprovalOverlayOpenSession,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: TextStyle(
                            color: AppTheme.textSecondary,
                            fontSize: 11.5,
                            fontWeight: FontWeight.w600,
                          ),
                        ),
                      ),
                    ],
                  ),
                ),
              ),
            ),
            const SizedBox(width: 8),
          ],
          Flexible(
            flex: 2,
            child: InkWell(
              key: const ValueKey('approval_overlay_view_all_button'),
              borderRadius: BorderRadius.circular(8),
              onTap: widget.onOpenList,
              child: Padding(
                padding: const EdgeInsets.symmetric(horizontal: 4, vertical: 3),
                child: Row(
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    if (hasMore) ...[
                      Container(
                        padding: const EdgeInsets.symmetric(
                          horizontal: 6,
                          vertical: 1,
                        ),
                        decoration: BoxDecoration(
                          color: AppTheme.warningSoft,
                          borderRadius: BorderRadius.circular(999),
                        ),
                        child: Text(
                          l10n.codeWsApprovalOverlayMoreCount(
                            widget.totalCount - 1,
                          ),
                          style: const TextStyle(
                            color: AppTheme.warning,
                            fontSize: 10.5,
                            fontWeight: FontWeight.w700,
                          ),
                        ),
                      ),
                      const SizedBox(width: 6),
                    ],
                    Flexible(
                      child: Text(
                        hasMore
                            ? l10n.codeWsApprovalOverlayViewAll(
                                widget.totalCount,
                              )
                            : l10n.codeWsApprovalOverlayList,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: const TextStyle(
                          color: AppTheme.primaryBlue,
                          fontSize: 12,
                          fontWeight: FontWeight.w700,
                        ),
                      ),
                    ),
                    const SizedBox(width: 1),
                    const Icon(
                      Icons.chevron_right_rounded,
                      size: 15,
                      color: AppTheme.primaryBlue,
                    ),
                  ],
                ),
              ),
            ),
          ),
        ],
      ),
    );
  }
}
