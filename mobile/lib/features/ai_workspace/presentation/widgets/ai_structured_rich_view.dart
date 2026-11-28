import 'package:flutter/material.dart';

import '../../../../core/l10n/l10n.dart';
import '../../../../core/theme/app_theme.dart';
import '../../../../shared/widgets/chat_image_preview.dart';
import '../../models/code_rich_view_spec.dart';
import 'ai_markdown_image.dart';

/// Renders a validated `hoxi.ui/v1` [CodeRichViewSpec] (metrics strip, entity
/// cards collapsed after first 6, gallery with A/B compare trigger, and links).
class AiStructuredRichView extends StatefulWidget {
  const AiStructuredRichView({
    super.key,
    required this.spec,
    this.onResolveImage,
    this.onOpenLink,
    this.rawSource = '',
  });

  final CodeRichViewSpec spec;
  final Future<String?> Function(String src)? onResolveImage;
  final ValueChanged<String>? onOpenLink;
  final String rawSource;

  @override
  State<AiStructuredRichView> createState() => _AiStructuredRichViewState();
}

class _AiStructuredRichViewState extends State<AiStructuredRichView> {
  static const int _initialEntityLimit = 6;
  bool _expandedAll = false;
  bool _showRaw = false;

  Color _toneColor(String tone) => switch (tone) {
    'accent' => AppTheme.primaryBlue,
    'ok' => AppTheme.success,
    'warn' => AppTheme.warning,
    'danger' => AppTheme.error,
    _ => AppTheme.textSecondary,
  };

  @override
  Widget build(BuildContext context) {
    final spec = widget.spec;
    final isZh = context.isChineseLocale;
    final visibleEntities = _expandedAll
        ? spec.entities
        : spec.entities.take(_initialEntityLimit).toList(growable: false);
    final hiddenCount = spec.entities.length - visibleEntities.length;

    return Container(
      key: const ValueKey('ai_structured_rich_view'),
      width: double.infinity,
      margin: const EdgeInsets.symmetric(vertical: 6),
      padding: const EdgeInsets.all(12),
      decoration: BoxDecoration(
        color: AppTheme.surfaceMuted,
        borderRadius: BorderRadius.circular(14),
        border: Border.all(color: AppTheme.border),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          if (spec.title.isNotEmpty ||
              spec.badge.isNotEmpty ||
              widget.rawSource.isNotEmpty)
            Row(
              children: [
                if (spec.title.isNotEmpty)
                  Expanded(
                    child: Text(
                      spec.title,
                      style: TextStyle(
                        color: AppTheme.textPrimary,
                        fontSize: 13.5,
                        fontWeight: FontWeight.w700,
                      ),
                    ),
                  )
                else
                  const Spacer(),
                if (spec.badge.isNotEmpty) ...[
                  const SizedBox(width: 6),
                  _ToneBadge(
                    label: spec.badge,
                    color: _toneColor(spec.badgeTone),
                  ),
                ],
                if (widget.rawSource.isNotEmpty) ...[
                  const SizedBox(width: 6),
                  InkWell(
                    borderRadius: BorderRadius.circular(6),
                    onTap: () => setState(() => _showRaw = !_showRaw),
                    child: Padding(
                      padding: const EdgeInsets.symmetric(
                        horizontal: 5,
                        vertical: 2,
                      ),
                      child: Text(
                        _showRaw
                            ? (isZh ? '卡片' : 'Card')
                            : 'JSON',
                        style: TextStyle(
                          color: AppTheme.textSecondary,
                          fontSize: 10.5,
                          fontWeight: FontWeight.w600,
                        ),
                      ),
                    ),
                  ),
                ],
              ],
            ),
          if (spec.subtitle.isNotEmpty) ...[
            const SizedBox(height: 3),
            Text(
              spec.subtitle,
              style: TextStyle(color: AppTheme.textSecondary, fontSize: 12),
            ),
          ],
          if (_showRaw && widget.rawSource.isNotEmpty) ...[
            const SizedBox(height: 8),
            Container(
              width: double.infinity,
              padding: const EdgeInsets.all(8),
              decoration: BoxDecoration(
                color: AppTheme.surface,
                borderRadius: BorderRadius.circular(8),
                border: Border.all(color: AppTheme.border),
              ),
              child: SelectableText(
                widget.rawSource,
                style: TextStyle(
                  color: AppTheme.textPrimary,
                  fontFamily: 'monospace',
                  fontSize: 11.5,
                  height: 1.4,
                ),
              ),
            ),
          ] else ...[
            if (spec.metrics.isNotEmpty) ...[
              const SizedBox(height: 8),
              Wrap(
                spacing: 8,
                runSpacing: 8,
                children: [
                  for (final m in spec.metrics)
                    _MetricTile(metric: m, toneColor: _toneColor(m.tone)),
                ],
              ),
            ],
            if (visibleEntities.isNotEmpty) ...[
              const SizedBox(height: 8),
              for (final entity in visibleEntities)
                _EntityCard(
                  entity: entity,
                  toneColor: _toneColor,
                  onResolveImage: widget.onResolveImage,
                  onOpenLink: widget.onOpenLink,
                ),
              if (hiddenCount > 0 || (_expandedAll && spec.entities.length > _initialEntityLimit))
                Align(
                  alignment: Alignment.centerLeft,
                  child: TextButton.icon(
                    style: TextButton.styleFrom(
                      visualDensity: VisualDensity.compact,
                      padding: const EdgeInsets.symmetric(horizontal: 6),
                    ),
                    onPressed: () =>
                        setState(() => _expandedAll = !_expandedAll),
                    icon: Icon(
                      _expandedAll
                          ? Icons.expand_less_rounded
                          : Icons.expand_more_rounded,
                      size: 16,
                    ),
                    label: Text(
                      _expandedAll
                          ? (isZh ? '收起列表' : 'Collapse')
                          : (isZh
                                ? '展开剩余 $hiddenCount 项'
                                : 'Show $hiddenCount more'),
                      style: const TextStyle(fontSize: 12),
                    ),
                  ),
                ),
            ],
            if (spec.gallery.isNotEmpty) ...[
              const SizedBox(height: 8),
              Wrap(
                spacing: 8,
                runSpacing: 8,
                children: [
                  for (final img in spec.gallery)
                    SizedBox(
                      width: 132,
                      child: AiMarkdownImage(
                        src: img.src,
                        alt: img.alt.isNotEmpty ? img.alt : img.badge,
                        onResolveImage: widget.onResolveImage,
                      ),
                    ),
                ],
              ),
            ],
            if (spec.links.isNotEmpty) ...[
              const SizedBox(height: 8),
              Wrap(
                spacing: 8,
                runSpacing: 6,
                children: [
                  for (final link in spec.links)
                    ActionChip(
                      visualDensity: VisualDensity.compact,
                      avatar: Icon(
                        Icons.open_in_new_rounded,
                        size: 13,
                        color: _toneColor(link.tone),
                      ),
                      label: Text(
                        link.label,
                        style: const TextStyle(fontSize: 11.5),
                      ),
                      onPressed: widget.onOpenLink == null
                          ? null
                          : () => widget.onOpenLink!(link.url),
                    ),
                ],
              ),
            ],
            if (spec.note.isNotEmpty) ...[
              const SizedBox(height: 6),
              Text(
                spec.note,
                style: TextStyle(color: AppTheme.textLight, fontSize: 11),
              ),
            ],
          ],
        ],
      ),
    );
  }
}

class _ToneBadge extends StatelessWidget {
  const _ToneBadge({required this.label, required this.color});

  final String label;
  final Color color;

  @override
  Widget build(BuildContext context) {
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 7, vertical: 2),
      decoration: BoxDecoration(
        color: color.withValues(alpha: 0.14),
        borderRadius: BorderRadius.circular(99),
      ),
      child: Text(
        label,
        style: TextStyle(
          color: color,
          fontSize: 10.5,
          fontWeight: FontWeight.w700,
        ),
      ),
    );
  }
}

class _MetricTile extends StatelessWidget {
  const _MetricTile({required this.metric, required this.toneColor});

  final CodeRichMetric metric;
  final Color toneColor;

  @override
  Widget build(BuildContext context) {
    return Container(
      constraints: const BoxConstraints(minWidth: 96),
      padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 7),
      decoration: BoxDecoration(
        color: AppTheme.surface,
        borderRadius: BorderRadius.circular(10),
        border: Border.all(color: AppTheme.border),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        mainAxisSize: MainAxisSize.min,
        children: [
          Text(
            metric.label,
            style: TextStyle(color: AppTheme.textSecondary, fontSize: 10.5),
          ),
          const SizedBox(height: 2),
          Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              Text(
                metric.value,
                style: TextStyle(
                  color: AppTheme.textPrimary,
                  fontSize: 14,
                  fontWeight: FontWeight.w700,
                ),
              ),
              if (metric.delta.isNotEmpty) ...[
                const SizedBox(width: 5),
                Text(
                  metric.delta,
                  style: TextStyle(
                    color: toneColor,
                    fontSize: 11,
                    fontWeight: FontWeight.w600,
                  ),
                ),
              ],
            ],
          ),
        ],
      ),
    );
  }
}

class _EntityCard extends StatelessWidget {
  const _EntityCard({
    required this.entity,
    required this.toneColor,
    this.onResolveImage,
    this.onOpenLink,
  });

  final CodeRichEntity entity;
  final Color Function(String tone) toneColor;
  final Future<String?> Function(String src)? onResolveImage;
  final ValueChanged<String>? onOpenLink;

  @override
  Widget build(BuildContext context) {
    return Container(
      width: double.infinity,
      margin: const EdgeInsets.only(bottom: 7),
      padding: const EdgeInsets.all(10),
      decoration: BoxDecoration(
        color: AppTheme.surface,
        borderRadius: BorderRadius.circular(10),
        border: Border.all(color: AppTheme.border),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              if (entity.thumbnailUrl.isNotEmpty) ...[
                SizedBox(
                  width: 52,
                  height: 52,
                  child: ClipRRect(
                    borderRadius: BorderRadius.circular(8),
                    child: AiMarkdownImage(
                      src: entity.thumbnailUrl,
                      onResolveImage: onResolveImage,
                    ),
                  ),
                ),
                const SizedBox(width: 10),
              ],
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Row(
                      children: [
                        Expanded(
                          child: Text(
                            entity.title,
                            style: TextStyle(
                              color: AppTheme.textPrimary,
                              fontSize: 13,
                              fontWeight: FontWeight.w700,
                            ),
                          ),
                        ),
                        if (entity.badge.isNotEmpty) ...[
                          const SizedBox(width: 6),
                          _ToneBadge(
                            label: entity.badge,
                            color: toneColor(entity.badgeTone),
                          ),
                        ],
                      ],
                    ),
                    if (entity.subtitle.isNotEmpty) ...[
                      const SizedBox(height: 2),
                      Text(
                        entity.subtitle,
                        style: TextStyle(
                          color: AppTheme.textSecondary,
                          fontSize: 11.5,
                        ),
                      ),
                    ],
                  ],
                ),
              ),
              if (entity.url.isNotEmpty && onOpenLink != null)
                IconButton(
                  visualDensity: VisualDensity.compact,
                  padding: EdgeInsets.zero,
                  constraints: const BoxConstraints.tightFor(
                    width: 28,
                    height: 28,
                  ),
                  onPressed: () => onOpenLink!(entity.url),
                  icon: Icon(
                    Icons.open_in_new_rounded,
                    size: 15,
                    color: AppTheme.primaryBlueText,
                  ),
                ),
            ],
          ),
          if (entity.metrics.isNotEmpty) ...[
            const SizedBox(height: 6),
            Wrap(
              spacing: 10,
              runSpacing: 4,
              children: [
                for (final m in entity.metrics)
                  Text(
                    '${m.label}: ${m.value}',
                    style: TextStyle(
                      color: m.tone == 'neutral'
                          ? AppTheme.textPrimary
                          : toneColor(m.tone),
                      fontSize: 11.5,
                      fontWeight: FontWeight.w600,
                    ),
                  ),
              ],
            ),
          ],
          if (entity.tags.isNotEmpty) ...[
            const SizedBox(height: 6),
            Wrap(
              spacing: 5,
              runSpacing: 4,
              children: [
                for (final tag in entity.tags)
                  Container(
                    padding: const EdgeInsets.symmetric(
                      horizontal: 6,
                      vertical: 1.5,
                    ),
                    decoration: BoxDecoration(
                      color: AppTheme.surfaceMuted,
                      borderRadius: BorderRadius.circular(5),
                    ),
                    child: Text(
                      tag,
                      style: TextStyle(
                        color: AppTheme.textSecondary,
                        fontSize: 10.5,
                      ),
                    ),
                  ),
              ],
            ),
          ],
        ],
      ),
    );
  }
}

/// Interactive A/B image slider modal for comparing two generated or attached
/// images side-by-side (aligned with desktop `MediaGalleryView` A/B compare).
class AiImageCompareSheet extends StatefulWidget {
  const AiImageCompareSheet({
    super.key,
    required this.beforeUrl,
    required this.afterUrl,
  });

  final String beforeUrl;
  final String afterUrl;

  static Future<void> show(
    BuildContext context, {
    required String beforeUrl,
    required String afterUrl,
  }) {
    return showModalBottomSheet<void>(
      context: context,
      isScrollControlled: true,
      backgroundColor: AppTheme.surface,
      shape: const RoundedRectangleBorder(
        borderRadius: BorderRadius.vertical(top: Radius.circular(18)),
      ),
      builder: (_) =>
          AiImageCompareSheet(beforeUrl: beforeUrl, afterUrl: afterUrl),
    );
  }

  @override
  State<AiImageCompareSheet> createState() => _AiImageCompareSheetState();
}

class _AiImageCompareSheetState extends State<AiImageCompareSheet> {
  double _ratio = 0.5;

  @override
  Widget build(BuildContext context) {
    final isZh = context.isChineseLocale;
    return SafeArea(
      child: ConstrainedBox(
        constraints: BoxConstraints(
          maxHeight: MediaQuery.sizeOf(context).height * 0.85,
        ),
        child: SingleChildScrollView(
          padding: const EdgeInsets.fromLTRB(16, 10, 16, 16),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
            Container(
              width: 36,
              height: 4,
              decoration: BoxDecoration(
                color: AppTheme.border,
                borderRadius: BorderRadius.circular(99),
              ),
            ),
            const SizedBox(height: 12),
            Row(
              children: [
                const Icon(
                  Icons.compare_rounded,
                  size: 18,
                  color: AppTheme.primaryBlue,
                ),
                const SizedBox(width: 8),
                Expanded(
                  child: Text(
                    isZh ? 'A/B 滑块对比' : 'A/B Slider Compare',
                    style: TextStyle(
                      color: AppTheme.textPrimary,
                      fontSize: 15,
                      fontWeight: FontWeight.w700,
                    ),
                  ),
                ),
                Text(
                  '${(_ratio * 100).round()}%',
                  style: TextStyle(
                    color: AppTheme.textSecondary,
                    fontFamily: 'monospace',
                    fontSize: 12,
                  ),
                ),
              ],
            ),
            const SizedBox(height: 12),
            AspectRatio(
              aspectRatio: 4 / 3,
              child: LayoutBuilder(
                builder: (context, constraints) {
                  final width = constraints.maxWidth;
                  final dividerX = (width * _ratio).clamp(0.0, width);
                  return GestureDetector(
                    key: const ValueKey('ai_image_compare_surface'),
                    onHorizontalDragUpdate: (details) {
                      if (width <= 0) return;
                      setState(() {
                        _ratio = (details.localPosition.dx / width)
                            .clamp(0.05, 0.95);
                      });
                    },
                    child: ClipRRect(
                      borderRadius: BorderRadius.circular(12),
                      child: Stack(
                        fit: StackFit.expand,
                        children: [
                          ChatTappableImage(
                            imageDataUrl: widget.afterUrl,
                            fit: BoxFit.contain,
                          ),
                          ClipRect(
                            clipper: _WidthFractionClipper(_ratio),
                            child: ChatTappableImage(
                              imageDataUrl: widget.beforeUrl,
                              fit: BoxFit.contain,
                            ),
                          ),
                          Positioned(
                            left: dividerX - 1,
                            top: 0,
                            bottom: 0,
                            child: Container(width: 2, color: Colors.white),
                          ),
                          Positioned(
                            left: (dividerX - 14).clamp(0.0, width - 28),
                            top: constraints.maxHeight / 2 - 14,
                            child: Container(
                              width: 28,
                              height: 28,
                              decoration: BoxDecoration(
                                color: AppTheme.primaryBlue,
                                shape: BoxShape.circle,
                                border: Border.all(
                                  color: Colors.white,
                                  width: 2,
                                ),
                              ),
                              child: const Icon(
                                Icons.code_rounded,
                                size: 14,
                                color: Colors.white,
                              ),
                            ),
                          ),
                          Positioned(
                            left: 8,
                            top: 8,
                            child: _CompareTag(label: 'A'),
                          ),
                          Positioned(
                            right: 8,
                            top: 8,
                            child: _CompareTag(label: 'B'),
                          ),
                        ],
                      ),
                    ),
                  );
                },
              ),
            ),
            const SizedBox(height: 8),
            Slider(
              key: const ValueKey('ai_image_compare_slider'),
              value: _ratio,
              min: 0.05,
              max: 0.95,
              onChanged: (v) => setState(() => _ratio = v),
            ),
          ],
        ),
        ),
      ),
    );
  }
}

class _WidthFractionClipper extends CustomClipper<Rect> {
  final double fraction;
  const _WidthFractionClipper(this.fraction);

  @override
  Rect getClip(Size size) =>
      Rect.fromLTWH(0, 0, size.width * fraction.clamp(0.0, 1.0), size.height);

  @override
  bool shouldReclip(covariant _WidthFractionClipper oldClipper) =>
      oldClipper.fraction != fraction;
}

class _CompareTag extends StatelessWidget {
  const _CompareTag({required this.label});

  final String label;

  @override
  Widget build(BuildContext context) {
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 7, vertical: 2),
      decoration: BoxDecoration(
        color: Colors.black.withValues(alpha: 0.62),
        borderRadius: BorderRadius.circular(6),
      ),
      child: Text(
        label,
        style: const TextStyle(
          color: Colors.white,
          fontSize: 11,
          fontWeight: FontWeight.w700,
        ),
      ),
    );
  }
}
