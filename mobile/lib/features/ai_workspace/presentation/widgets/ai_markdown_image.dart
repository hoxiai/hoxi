import 'dart:async';

import 'package:flutter/material.dart';

import '../../../../core/theme/app_theme.dart';
import '../../../../shared/widgets/chat_image_preview.dart';

/// Resolves and renders an inline Markdown image (`![alt](src)`).
///
/// Direct `http(s)://` and raster `data:image/*` URLs render immediately with
/// full-screen zoom preview; workspace-relative paths and `/api/hoxi/*` asset
/// URLs are fetched through [onResolveImage] so LAN/GoPanel auth and E2EE
/// decryption work seamlessly.
class AiMarkdownImage extends StatefulWidget {
  const AiMarkdownImage({
    super.key,
    required this.src,
    this.alt = '',
    this.onResolveImage,
  });

  final String src;
  final String alt;
  final Future<String?> Function(String src)? onResolveImage;

  @override
  State<AiMarkdownImage> createState() => _AiMarkdownImageState();
}

class _AiMarkdownImageState extends State<AiMarkdownImage> {
  String? _resolved;
  bool _loading = false;
  bool _failed = false;
  bool _externalConsent = false;

  @override
  void initState() {
    super.initState();
    _resolve();
  }

  @override
  void didUpdateWidget(covariant AiMarkdownImage oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.src != widget.src ||
        oldWidget.onResolveImage != widget.onResolveImage) {
      _externalConsent = false;
      _resolve();
    }
  }

  static bool _isInlineDataImage(String raw) {
    final lower = raw.trim().toLowerCase();
    return lower.startsWith('data:image/') &&
        !lower.startsWith('data:image/svg');
  }

  static bool _isExternalHttpUrl(String raw) {
    final uri = Uri.tryParse(raw.trim());
    return uri != null && (uri.scheme == 'http' || uri.scheme == 'https');
  }

  void _resolve() {
    final trimmed = widget.src.trim();
    if (trimmed.isEmpty) {
      setState(() {
        _resolved = null;
        _loading = false;
        _failed = true;
      });
      return;
    }
    if (_isInlineDataImage(trimmed)) {
      setState(() {
        _resolved = trimmed;
        _loading = false;
        _failed = false;
      });
      return;
    }
    if (_isExternalHttpUrl(trimmed)) {
      // Do not auto-load arbitrary external http(s) URLs (prevents tracking
      // pixels); user can explicitly tap to load.
      setState(() {
        _resolved = _externalConsent ? trimmed : null;
        _loading = false;
        _failed = false;
      });
      return;
    }
    final resolver = widget.onResolveImage;
    if (resolver == null) {
      setState(() {
        _resolved = null;
        _loading = false;
        _failed = true;
      });
      return;
    }
    setState(() {
      _resolved = null;
      _loading = true;
      _failed = false;
    });
    final targetSrc = trimmed;
    unawaited(
      resolver(targetSrc).then((url) {
        if (!mounted || widget.src.trim() != targetSrc) return;
        setState(() {
          _resolved = (url != null && url.trim().isNotEmpty) ? url.trim() : null;
          _loading = false;
          _failed = _resolved == null;
        });
      }).catchError((_) {
        if (!mounted || widget.src.trim() != targetSrc) return;
        setState(() {
          _resolved = null;
          _loading = false;
          _failed = true;
        });
      }),
    );
  }

  @override
  Widget build(BuildContext context) {
    final label = widget.alt.trim().isNotEmpty ? widget.alt.trim() : widget.src;
    if (_isExternalHttpUrl(widget.src) && !_externalConsent) {
      return Padding(
        padding: const EdgeInsets.symmetric(vertical: 4),
        child: InkWell(
          key: ValueKey('ai_md_ext_img_${widget.src.hashCode}'),
          borderRadius: BorderRadius.circular(8),
          onTap: () {
            setState(() {
              _externalConsent = true;
              _resolved = widget.src.trim();
            });
          },
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              Icon(
                Icons.image_outlined,
                size: 16,
                color: AppTheme.textSecondary,
              ),
              const SizedBox(width: 4),
              Flexible(
                child: Text(
                  label,
                  maxLines: 2,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(
                    color: AppTheme.textSecondary,
                    fontSize: 13,
                    decoration: TextDecoration.underline,
                  ),
                ),
              ),
            ],
          ),
        ),
      );
    }
    if (_loading) {
      return Container(
        margin: const EdgeInsets.symmetric(vertical: 6),
        padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
        decoration: BoxDecoration(
          color: AppTheme.surfaceMuted,
          borderRadius: BorderRadius.circular(12),
          border: Border.all(color: AppTheme.border),
        ),
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            const SizedBox.square(
              dimension: 14,
              child: CircularProgressIndicator(strokeWidth: 1.8),
            ),
            const SizedBox(width: 8),
            Flexible(
              child: Text(
                label,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(color: AppTheme.textSecondary, fontSize: 12),
              ),
            ),
          ],
        ),
      );
    }
    if (_failed || _resolved == null) {
      return Padding(
        padding: const EdgeInsets.symmetric(vertical: 4),
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            Icon(
              Icons.image_not_supported_outlined,
              size: 16,
              color: AppTheme.textSecondary,
            ),
            const SizedBox(width: 4),
            Flexible(
              child: Text(
                label,
                maxLines: 2,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(color: AppTheme.textSecondary, fontSize: 12.5),
              ),
            ),
          ],
        ),
      );
    }
    return Padding(
      padding: const EdgeInsets.symmetric(vertical: 6),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        mainAxisSize: MainAxisSize.min,
        children: [
          ConstrainedBox(
            constraints: const BoxConstraints(maxWidth: 320, maxHeight: 280),
            child: ChatTappableImage(
              imageDataUrl: _resolved!,
              fit: BoxFit.contain,
              borderRadius: BorderRadius.circular(12),
            ),
          ),
          if (widget.alt.trim().isNotEmpty)
            Padding(
              padding: const EdgeInsets.only(top: 4),
              child: Text(
                widget.alt.trim(),
                maxLines: 2,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(color: AppTheme.textSecondary, fontSize: 11.5),
              ),
            ),
        ],
      ),
    );
  }
}

/// Renders one or more image attachments inside a user or assistant turn.
///
/// Single image renders as a tappable preview; 2+ images render as a compact
/// 2-column grid with an optional A/B comparison trigger when 2+ images exist.
class AiMessageImagesView extends StatelessWidget {
  const AiMessageImagesView({
    super.key,
    required this.images,
    this.maxSingleWidth = 260,
    this.onComparePair,
  });

  final List<String> images;
  final double maxSingleWidth;
  final void Function(String beforeUrl, String afterUrl)? onComparePair;

  @override
  Widget build(BuildContext context) {
    if (images.isEmpty) return const SizedBox.shrink();
    if (images.length == 1) {
      return ChatTappableImage(
        key: const ValueKey('ai_message_single_image'),
        imageDataUrl: images.first,
        width: maxSingleWidth,
        fit: BoxFit.cover,
        borderRadius: BorderRadius.circular(12),
      );
    }
    final shown = images.take(12).toList(growable: false);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      mainAxisSize: MainAxisSize.min,
      children: [
        Wrap(
          key: const ValueKey('ai_message_image_gallery'),
          spacing: 8,
          runSpacing: 8,
          children: [
            for (var i = 0; i < shown.length; i++)
              SizedBox(
                width: 126,
                height: 110,
                child: Stack(
                  fit: StackFit.expand,
                  children: [
                    ChatTappableImage(
                      imageDataUrl: shown[i],
                      width: 126,
                      height: 110,
                      fit: BoxFit.cover,
                      borderRadius: BorderRadius.circular(10),
                    ),
                    Positioned(
                      left: 6,
                      top: 6,
                      child: Container(
                        padding: const EdgeInsets.symmetric(
                          horizontal: 5,
                          vertical: 1.5,
                        ),
                        decoration: BoxDecoration(
                          color: Colors.black.withValues(alpha: 0.58),
                          borderRadius: BorderRadius.circular(6),
                        ),
                        child: Text(
                          '${i + 1}/${shown.length}',
                          style: const TextStyle(
                            color: Colors.white,
                            fontSize: 10,
                            fontWeight: FontWeight.w600,
                          ),
                        ),
                      ),
                    ),
                  ],
                ),
              ),
          ],
        ),
        if (onComparePair != null && shown.length >= 2)
          Padding(
            padding: const EdgeInsets.only(top: 6),
            child: InkWell(
              key: const ValueKey('ai_message_compare_ab_btn'),
              borderRadius: BorderRadius.circular(8),
              onTap: () => onComparePair!(shown[0], shown[1]),
              child: Container(
                padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
                decoration: BoxDecoration(
                  color: AppTheme.primaryBlueLight,
                  borderRadius: BorderRadius.circular(8),
                  border: Border.all(color: AppTheme.primaryBlueBorder),
                ),
                child: Row(
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    const Icon(
                      Icons.compare_rounded,
                      size: 13.5,
                      color: AppTheme.primaryBlue,
                    ),
                    const SizedBox(width: 4),
                    Text(
                      'A/B 对比',
                      style: TextStyle(
                        color: AppTheme.primaryBlueText,
                        fontSize: 11.5,
                        fontWeight: FontWeight.w600,
                      ),
                    ),
                  ],
                ),
              ),
            ),
          ),
      ],
    );
  }
}
