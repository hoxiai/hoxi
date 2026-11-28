import 'dart:convert';

/// Bounded parser & validator for Hoxi `hoxi.ui/v1` structured rich views
/// (`docs/chat-rich-views.md`), covering both tool `uiView` metadata and
/// declarative `hoxi-cards` / `cards` / `hoxi-metrics` / `metrics` Markdown
/// fenced code blocks.
class CodeRichMetric {
  final String label;
  final String value;
  final String delta;
  final String tone;

  const CodeRichMetric({
    required this.label,
    required this.value,
    this.delta = '',
    this.tone = 'neutral',
  });
}

class CodeRichEntity {
  final String id;
  final String title;
  final String subtitle;
  final String badge;
  final String badgeTone;
  final String thumbnailUrl;
  final String url;
  final List<CodeRichMetric> metrics;
  final List<String> tags;

  const CodeRichEntity({
    required this.id,
    required this.title,
    this.subtitle = '',
    this.badge = '',
    this.badgeTone = 'neutral',
    this.thumbnailUrl = '',
    this.url = '',
    this.metrics = const [],
    this.tags = const [],
  });
}

class CodeRichGalleryItem {
  final String src;
  final String alt;
  final String badge;

  const CodeRichGalleryItem({
    required this.src,
    this.alt = '',
    this.badge = '',
  });
}

class CodeRichLink {
  final String label;
  final String url;
  final String tone;

  const CodeRichLink({
    required this.label,
    required this.url,
    this.tone = 'neutral',
  });
}

class CodeRichViewSpec {
  static const int maxMetrics = 12;
  static const int maxEntities = 24;
  static const int maxGallery = 24;
  static const int maxLinks = 6;

  final String title;
  final String subtitle;
  final String badge;
  final String badgeTone;
  final String note;
  final bool promote;
  final List<CodeRichMetric> metrics;
  final List<CodeRichEntity> entities;
  final List<CodeRichGalleryItem> gallery;
  final List<CodeRichLink> links;

  const CodeRichViewSpec({
    this.title = '',
    this.subtitle = '',
    this.badge = '',
    this.badgeTone = 'neutral',
    this.note = '',
    this.promote = false,
    this.metrics = const [],
    this.entities = const [],
    this.gallery = const [],
    this.links = const [],
  });

  bool get isEmpty =>
      metrics.isEmpty && entities.isEmpty && gallery.isEmpty && links.isEmpty;

  static String normalizeTone(dynamic raw) {
    final lower = (raw ?? '').toString().trim().toLowerCase();
    return switch (lower) {
      'accent' || 'primary' || 'info' => 'accent',
      'ok' || 'success' || 'positive' => 'ok',
      'warn' || 'warning' => 'warn',
      'danger' || 'error' || 'negative' || 'critical' => 'danger',
      _ => 'neutral',
    };
  }

  static String sanitizeHttpUrl(dynamic raw) {
    final s = (raw ?? '').toString().trim();
    if (s.isEmpty) return '';
    final uri = Uri.tryParse(s);
    if (uri == null || (uri.scheme != 'http' && uri.scheme != 'https')) {
      return '';
    }
    return s;
  }

  static String sanitizeImageSrc(dynamic raw) {
    final s = (raw ?? '').toString().trim();
    if (s.isEmpty) return '';
    final lower = s.toLowerCase();
    if (lower.startsWith('javascript:') ||
        lower.startsWith('vbscript:') ||
        lower.startsWith('file:') ||
        lower.startsWith('data:image/svg')) {
      return '';
    }
    if (lower.startsWith('data:image/')) return s;
    final uri = Uri.tryParse(s);
    if (uri != null && (uri.scheme == 'http' || uri.scheme == 'https')) {
      return s;
    }
    if (s.startsWith('/api/hoxi/attachments/') ||
        s.startsWith('/api/hoxi/file/content') ||
        s.startsWith('/api/hoxi/intake/portal/attachments/')) {
      return s.contains('..') ? '' : s;
    }
    if (!s.contains(':') && !s.startsWith('/') && !s.contains(r'\')) {
      final segments = s.split('/');
      if (segments.any((seg) => seg == '..')) return '';
      return s;
    }
    return '';
  }

  static CodeRichViewSpec? fromDynamic(
    dynamic raw, {
    String? blockHint,
  }) {
    if (raw == null) return null;
    if (raw is List) {
      if (blockHint == 'metrics') {
        final metrics = _parseMetrics(raw);
        if (metrics.isEmpty) return null;
        return CodeRichViewSpec(metrics: metrics);
      }
      final entities = _parseEntities(raw);
      if (entities.isNotEmpty) return CodeRichViewSpec(entities: entities);
      final metrics = _parseMetrics(raw);
      if (metrics.isNotEmpty) return CodeRichViewSpec(metrics: metrics);
      return null;
    }
    if (raw is! Map) return null;
    final map = raw.cast<String, dynamic>();
    final nested = map['uiView'];
    if (nested is Map) {
      return fromDynamic(nested, blockHint: blockHint);
    }
    final metrics = _parseMetrics(map['metrics']);
    final entities = _parseEntities(map['entities'] ?? map['items'] ?? map['cards']);
    final gallery = _parseGallery(map['gallery'] ?? map['images']);
    final links = _parseLinks(map['links']);
    final spec = CodeRichViewSpec(
      title: (map['title'] ?? '').toString().trim(),
      subtitle: (map['subtitle'] ?? '').toString().trim(),
      badge: (map['badge'] ?? '').toString().trim(),
      badgeTone: normalizeTone(map['badgeTone']),
      note: (map['note'] ?? '').toString().trim(),
      promote: map['promote'] == true,
      metrics: metrics,
      entities: entities,
      gallery: gallery,
      links: links,
    );
    return spec.isEmpty ? null : spec;
  }

  static List<CodeRichMetric> _parseMetrics(dynamic raw) {
    if (raw is! List) return const [];
    final out = <CodeRichMetric>[];
    for (final item in raw.whereType<Map>()) {
      if (out.length >= maxMetrics) break;
      final m = item.cast<String, dynamic>();
      final label = (m['label'] ?? m['name'] ?? '').toString().trim();
      final value = (m['value'] ?? '').toString().trim();
      if (label.isEmpty || value.isEmpty) continue;
      out.add(
        CodeRichMetric(
          label: label,
          value: value,
          delta: (m['delta'] ?? '').toString().trim(),
          tone: normalizeTone(m['tone']),
        ),
      );
    }
    return out;
  }

  static List<CodeRichEntity> _parseEntities(dynamic raw) {
    if (raw is! List) return const [];
    final out = <CodeRichEntity>[];
    for (final item in raw.whereType<Map>()) {
      if (out.length >= maxEntities) break;
      final m = item.cast<String, dynamic>();
      final title = (m['title'] ?? m['name'] ?? '').toString().trim();
      if (title.isEmpty) continue;
      final tags = (m['tags'] is List ? m['tags'] as List : const [])
          .map((e) => e.toString().trim())
          .where((s) => s.isNotEmpty)
          .take(6)
          .toList();
      out.add(
        CodeRichEntity(
          id: (m['id'] ?? '${out.length}').toString().trim(),
          title: title,
          subtitle: (m['subtitle'] ?? m['description'] ?? '').toString().trim(),
          badge: (m['badge'] ?? '').toString().trim(),
          badgeTone: normalizeTone(m['badgeTone']),
          thumbnailUrl: sanitizeImageSrc(m['thumbnailUrl'] ?? m['image']),
          url: sanitizeHttpUrl(m['url']),
          metrics: _parseMetrics(m['metrics']).take(6).toList(),
          tags: tags,
        ),
      );
    }
    return out;
  }

  static List<CodeRichGalleryItem> _parseGallery(dynamic raw) {
    if (raw is! List) return const [];
    final out = <CodeRichGalleryItem>[];
    for (final item in raw.whereType<Map>()) {
      if (out.length >= maxGallery) break;
      final m = item.cast<String, dynamic>();
      final src = sanitizeImageSrc(m['src'] ?? m['url']);
      if (src.isEmpty) continue;
      out.add(
        CodeRichGalleryItem(
          src: src,
          alt: (m['alt'] ?? m['caption'] ?? '').toString().trim(),
          badge: (m['badge'] ?? '').toString().trim(),
        ),
      );
    }
    return out;
  }

  static List<CodeRichLink> _parseLinks(dynamic raw) {
    if (raw is! List) return const [];
    final out = <CodeRichLink>[];
    for (final item in raw.whereType<Map>()) {
      if (out.length >= maxLinks) break;
      final m = item.cast<String, dynamic>();
      final label = (m['label'] ?? m['title'] ?? '').toString().trim();
      final url = sanitizeHttpUrl(m['url'] ?? m['href']);
      if (label.isEmpty || url.isEmpty) continue;
      out.add(
        CodeRichLink(
          label: label,
          url: url,
          tone: normalizeTone(m['tone']),
        ),
      );
    }
    return out;
  }
}

class MarkdownRichSegment {
  final String? markdown;
  final CodeRichViewSpec? richView;
  final String rawFenceSource;

  const MarkdownRichSegment.markdown(this.markdown)
    : richView = null,
      rawFenceSource = '';

  const MarkdownRichSegment.richView(this.richView, this.rawFenceSource)
    : markdown = null;
}

final RegExp _richFenceRe = RegExp(
  r'```(hoxi-cards|cards|hoxi-metrics|metrics)[ \t]*\r?\n([\s\S]*?)```',
  multiLine: true,
);

/// Splits Markdown text into alternating markdown and declarative `hoxi-cards`
/// / `hoxi-metrics` segments. Malformed JSON falls back to raw Markdown cleanly.
List<MarkdownRichSegment> splitMarkdownWithRichBlocks(String text) {
  if (!text.contains('```')) {
    return [MarkdownRichSegment.markdown(text)];
  }
  final matches = _richFenceRe.allMatches(text).toList();
  if (matches.isEmpty) {
    return [MarkdownRichSegment.markdown(text)];
  }
  final out = <MarkdownRichSegment>[];
  var cursor = 0;
  for (final m in matches) {
    final lang = (m.group(1) ?? '').trim().toLowerCase();
    final body = (m.group(2) ?? '').trim();
    CodeRichViewSpec? spec;
    if (body.isNotEmpty) {
      try {
        final decoded = jsonDecode(body);
        spec = CodeRichViewSpec.fromDynamic(
          decoded,
          blockHint: lang.endsWith('metrics') ? 'metrics' : 'cards',
        );
      } catch (_) {
        spec = null;
      }
    }
    if (spec == null) continue;
    if (m.start > cursor) {
      out.add(MarkdownRichSegment.markdown(text.substring(cursor, m.start)));
    }
    out.add(MarkdownRichSegment.richView(spec, body));
    cursor = m.end;
  }
  if (out.isEmpty) {
    return [MarkdownRichSegment.markdown(text)];
  }
  if (cursor < text.length) {
    out.add(MarkdownRichSegment.markdown(text.substring(cursor)));
  }
  return out;
}
