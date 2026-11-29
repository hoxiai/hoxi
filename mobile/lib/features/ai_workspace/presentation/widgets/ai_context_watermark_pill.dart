import 'package:flutter/material.dart';

import '../../../../core/l10n/l10n.dart';
import '../../../../core/theme/app_theme.dart';

/// Compact token watermark indicator aligned with desktop `ContextProgressPill`.
///
/// Displays latest context tokens and cache-read hit ratio in a lightweight
/// borderless badge; tapping opens a bottom sheet with input, cache-read, and
/// output breakdown.
class AiContextWatermarkPill extends StatelessWidget {
  const AiContextWatermarkPill({
    super.key,
    required this.inputTokens,
    required this.cachedTokens,
    required this.outputTokens,
    required this.totalTokens,
  });

  final int inputTokens;
  final int cachedTokens;
  final int outputTokens;
  final int totalTokens;

  static String formatCompact(int n) {
    if (n >= 1000000) return '${(n / 1000000).toStringAsFixed(1)}M';
    if (n >= 1000) return '${(n / 1000).toStringAsFixed(1)}k';
    return '$n';
  }

  int get _cacheHitPercent {
    final denom = inputTokens + cachedTokens;
    if (denom <= 0 || cachedTokens <= 0) return 0;
    return ((cachedTokens * 100) / denom).round().clamp(0, 100);
  }

  void _showBreakdown(BuildContext context) {
    final isZh = context.isChineseLocale;
    final cachePct = _cacheHitPercent;
    showModalBottomSheet<void>(
      context: context,
      backgroundColor: AppTheme.surface,
      shape: const RoundedRectangleBorder(
        borderRadius: BorderRadius.vertical(top: Radius.circular(18)),
      ),
      builder: (_) => SafeArea(
        child: Padding(
          padding: const EdgeInsets.fromLTRB(18, 12, 18, 20),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Center(
                child: Container(
                  width: 36,
                  height: 4,
                  decoration: BoxDecoration(
                    color: AppTheme.border,
                    borderRadius: BorderRadius.circular(99),
                  ),
                ),
              ),
              const SizedBox(height: 14),
              Text(
                isZh ? '上下文 Token 用量' : 'Context Token Usage',
                style: TextStyle(
                  color: AppTheme.textPrimary,
                  fontSize: 15,
                  fontWeight: FontWeight.w700,
                ),
              ),
              const SizedBox(height: 12),
              _MetricRow(
                label: isZh ? '总计 (Total)' : 'Total',
                value: formatCompact(totalTokens),
              ),
              _MetricRow(
                label: isZh ? '输入 (Input)' : 'Input',
                value: formatCompact(inputTokens),
              ),
              _MetricRow(
                label: isZh ? '缓存命中 (Cache Read)' : 'Cache Read',
                value: cachePct > 0
                    ? '${formatCompact(cachedTokens)} ($cachePct%)'
                    : formatCompact(cachedTokens),
              ),
              _MetricRow(
                label: isZh ? '输出 (Output)' : 'Output',
                value: formatCompact(outputTokens),
              ),
            ],
          ),
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    if (totalTokens <= 0) return const SizedBox.shrink();
    final isZh = context.isChineseLocale;
    final cachePct = _cacheHitPercent;
    final label = cachePct > 0
        ? '${formatCompact(totalTokens)} · $cachePct%'
        : formatCompact(totalTokens);
    return Tooltip(
      message: isZh
          ? '上下文 Token 与缓存命中率（点击查看明细）'
          : 'Context tokens & cache hit rate (tap for details)',
      child: InkWell(
        key: const ValueKey('ai_context_watermark_pill'),
        borderRadius: BorderRadius.circular(99),
        onTap: () => _showBreakdown(context),
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 5, vertical: 3),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              Icon(
                Icons.donut_large_rounded,
                size: 11.5,
                color: AppTheme.textSecondary,
              ),
              const SizedBox(width: 3),
              Text(
                label,
                style: TextStyle(
                  color: AppTheme.textSecondary,
                  fontSize: 10.5,
                  fontFamily: 'monospace',
                  fontWeight: FontWeight.w600,
                  height: 1.2,
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

class _MetricRow extends StatelessWidget {
  const _MetricRow({required this.label, required this.value});

  final String label;
  final String value;

  @override
  Widget build(BuildContext context) {
    return Padding(
      padding: const EdgeInsets.symmetric(vertical: 5),
      child: Row(
        children: [
          Expanded(
            child: Text(
              label,
              style: TextStyle(color: AppTheme.textSecondary, fontSize: 13),
            ),
          ),
          Text(
            value,
            style: TextStyle(
              color: AppTheme.textPrimary,
              fontFamily: 'monospace',
              fontSize: 13,
              fontWeight: FontWeight.w700,
            ),
          ),
        ],
      ),
    );
  }
}
